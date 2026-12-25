// Package ort runs models with ONNX Runtime through its C interface, without cgo. It knows version
// 32 of that interface, the one of ONNX Runtime 1.32; a later library has it too. Only the encoder
// of a search model pack uses it.
//
// Nothing here is safe for use by several goroutines at once.
package ort

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"github.com/ebitengine/purego"
)

// apiVersion is the version of the function table that the numbers below belong to.
const apiVersion = 32

// function is one entry of the function table (struct OrtApi in onnxruntime_c_api.h).
type function struct {
	index int
	name  string
}

// 번호는 헤더의 구조체에서 그 함수가 놓인 자리다. 한 판의 자리는 뒤 판에서도 바뀌지 않는다.
var (
	getErrorMessage       = function{2, "GetErrorMessage"}
	createEnv             = function{3, "CreateEnv"}
	disableTelemetry      = function{6, "DisableTelemetryEvents"}
	createSession         = function{7, "CreateSession"}
	runSession            = function{9, "Run"}
	createSessionOptions  = function{10, "CreateSessionOptions"}
	disableCPUMemArena    = function{19, "DisableCpuMemArena"}
	setIntraOpNumThreads  = function{24, "SetIntraOpNumThreads"}
	createTensorWithData  = function{49, "CreateTensorWithDataAsOrtValue"}
	getTensorMutableData  = function{51, "GetTensorMutableData"}
	getTensorElementType  = function{60, "GetTensorElementType"}
	getDimensionsCount    = function{61, "GetDimensionsCount"}
	getDimensions         = function{62, "GetDimensions"}
	getTensorTypeAndShape = function{65, "GetTensorTypeAndShape"}
	createCPUMemoryInfo   = function{69, "CreateCpuMemoryInfo"}
	releaseEnv            = function{92, "ReleaseEnv"}
	releaseStatus         = function{93, "ReleaseStatus"}
	releaseMemoryInfo     = function{94, "ReleaseMemoryInfo"}
	releaseSession        = function{95, "ReleaseSession"}
	releaseValue          = function{96, "ReleaseValue"}
	releaseTypeAndShape   = function{99, "ReleaseTensorTypeAndShapeInfo"}
	releaseSessionOptions = function{100, "ReleaseSessionOptions"}
	addSessionConfigEntry = function{130, "AddSessionConfigEntry"}
)

const tableLen = 131

// Values of the enumerations of the C interface.
const (
	logError       = 3 // ORT_LOGGING_LEVEL_ERROR
	arenaAllocator = 1 // OrtArenaAllocator
	memDefault     = 0 // OrtMemTypeDefault
	elementFloat32 = 1 // ONNX_TENSOR_ELEMENT_DATA_TYPE_FLOAT
	elementInt64   = 7 // ONNX_TENSOR_ELEMENT_DATA_TYPE_INT64
)

// sessionConfig are the settings of every session that have no function of their own.
var sessionConfig = [][2]string{
	// 일이 없는 스레드가 돌며 기다리면, 글과 글 사이에도 CPU를 쓴다.
	{"session.intra_op.allow_spinning", "0"},
	// SME가 있는 칩에서 ONNX Runtime 1.32의 KleidiAI 커널이 도는 중에 신호가 오면 계산이 오류 없이 틀린다. Go 런타임은
	// 스레드를 멈추려고 신호를 보내므로, 밖에서 신호가 오지 않아도 걸린다. 이 설정을 빼면 같은 글의 벡터가 때때로 달라진다.
	{"mlas.disable_kleidiai", "1"},
}

// table is the function table of a loaded library.
//
// C에 넘기는 주소는 모두 hold로 묶은 힙 메모리다: 스택은 부르는 사이에 옮겨질 수 있고, uintptr만으로는 Go가 그 메모리를
// 쓰는 줄 모른다.
type table [tableLen]uintptr

// hold keeps *p, which must be on the heap, alive and in place until pin is unpinned, and returns
// its address.
func hold[T any](pin *runtime.Pinner, p *T) uintptr {
	pin.Pin(p)
	return uintptr(unsafe.Pointer(p))
}

// at turns an address that C gave into a pointer.
func at(address uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&address))
}

// call calls a function that returns a status, and releases the status.
func (t *table) call(f function, args ...uintptr) error {
	status, _, _ := purego.SyscallN(t[f.index], args...)
	if status == 0 {
		return nil
	}
	defer t.release(releaseStatus, status)
	message, _, _ := purego.SyscallN(t[getErrorMessage.index], status)
	return fmt.Errorf("ort: %s: %s", f.name, goString(message))
}

// create calls a function whose last argument is the place for its result, and returns the result.
func (t *table) create(f function, args ...uintptr) (uintptr, error) {
	var pin runtime.Pinner
	defer pin.Unpin()
	out := new(uintptr)
	if err := t.call(f, append(args, hold(&pin, out))...); err != nil {
		return 0, err
	}
	return *out, nil
}

// release calls a function that releases an object and returns nothing.
func (t *table) release(f function, object uintptr) {
	purego.SyscallN(t[f.index], object)
}

// goString copies a text that ends in NUL.
func goString(address uintptr) string {
	if address == 0 {
		return ""
	}
	var b []byte
	for p := at(address); *(*byte)(p) != 0; p = unsafe.Add(p, 1) {
		b = append(b, *(*byte)(p))
	}
	return string(b)
}

// cString copies s with a NUL at its end and holds the copy.
func cString(pin *runtime.Pinner, s string) (uintptr, error) {
	if strings.IndexByte(s, 0) >= 0 {
		return 0, fmt.Errorf("ort: %q has a NUL", s)
	}
	return hold(pin, &append([]byte(s), 0)[0]), nil
}

// Runtime is a loaded ONNX Runtime library.
type Runtime struct {
	table       *table
	env, memory uintptr
}

// Open loads the ONNX Runtime library at the path library. It is an error when the library cannot
// be loaded or does not have the version of the interface that this package knows. The library
// writes its log, errors only, to the standard error output. Its telemetry is turned off; that it
// cannot be is an error too. Close the Runtime when it is no longer used.
func Open(library string) (*Runtime, error) {
	// 폴더가 없는 이름은 시스템이 제 폴더들에서 찾아 다른 라이브러리를 연다.
	path, err := filepath.Abs(library)
	if err != nil {
		return nil, fmt.Errorf("ort: %w", err)
	}
	getBase, err := loadLibrary(path)
	if err != nil {
		return nil, fmt.Errorf("ort: load %s: %w", path, err)
	}
	return newRuntime(getBase)
}

// newRuntime starts the library whose OrtGetApiBase is at getBase.
func newRuntime(getBase uintptr) (*Runtime, error) {
	base, _, _ := purego.SyscallN(getBase)
	if base == 0 {
		return nil, errors.New("ort: the library has no function table")
	}
	// struct OrtApiBase: GetApi, GetVersionString.
	functions := *(*[2]uintptr)(at(base))
	api, _, _ := purego.SyscallN(functions[0], apiVersion)
	if api == 0 {
		version, _, _ := purego.SyscallN(functions[1])
		return nil, fmt.Errorf("ort: ONNX Runtime %s does not have version %d of the interface", goString(version), apiVersion)
	}
	t := *(*table)(at(api))
	r := &Runtime{table: &t}

	var pin runtime.Pinner
	defer pin.Unpin()
	id, err := cString(&pin, "orbit-mem")
	if err != nil {
		return nil, err
	}
	if r.env, err = r.table.create(createEnv, logError, id); err != nil {
		return nil, err
	}
	// 라이브러리의 원격 측정은 켜진 것이 기본이다. 실행기는 사용자의 기억을 읽으므로 그와 관련된 어떤 것도 밖으로 나가면 안
	// 된다. 그래서 모델을 열기 전에 끄고, 끄지 못하면 쓰지 않는다.
	if err := r.table.call(disableTelemetry, r.env); err != nil {
		r.Close()
		return nil, err
	}
	if r.memory, err = r.table.create(createCPUMemoryInfo, arenaAllocator, memDefault); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// Close releases what r holds. Sessions of r must be closed before it. Closing twice does nothing.
//
// The library stays loaded until the program ends.
func (r *Runtime) Close() {
	if r.memory != 0 {
		r.table.release(releaseMemoryInfo, r.memory)
		r.memory = 0
	}
	if r.env != 0 {
		r.table.release(releaseEnv, r.env)
		r.env = 0
	}
}

// Session is a model that is ready to run.
type Session struct {
	runtime *Runtime
	session uintptr
}

// Load opens the model file at the path model. One run of the model uses up to threads threads.
// Close the Session before its Runtime.
func (r *Runtime) Load(model string, threads int) (*Session, error) {
	if r.env == 0 {
		return nil, errors.New("ort: the runtime is closed")
	}
	var pin runtime.Pinner
	defer pin.Unpin()
	path, err := nativePath(&pin, model)
	if err != nil {
		return nil, err
	}
	options, err := r.table.create(createSessionOptions)
	if err != nil {
		return nil, err
	}
	defer r.table.release(releaseSessionOptions, options)
	if err := r.table.call(setIntraOpNumThreads, options, uintptr(threads)); err != nil {
		return nil, err
	}
	// 아레나는 가장 긴 글에 쓴 메모리를 끝까지 돌려주지 않는다.
	if err := r.table.call(disableCPUMemArena, options); err != nil {
		return nil, err
	}
	for _, c := range sessionConfig {
		key, err := cString(&pin, c[0])
		if err != nil {
			return nil, err
		}
		value, err := cString(&pin, c[1])
		if err != nil {
			return nil, err
		}
		if err := r.table.call(addSessionConfigEntry, options, key, value); err != nil {
			return nil, err
		}
	}
	session, err := r.table.create(createSession, r.env, path, options)
	if err != nil {
		return nil, err
	}
	return &Session{runtime: r, session: session}, nil
}

// Close releases the model. Closing twice does nothing.
func (s *Session) Close() {
	if s.session != 0 {
		s.runtime.table.release(releaseSession, s.session)
		s.session = 0
	}
}

// Tensor is one named input of a model, made by Int64s or Float32s.
type Tensor struct {
	name   string
	shape  []int64
	values any // []int64 or []float32
}

// Int64s is an input of 64 bit integers. The values are in row order, and their number must be the
// product of shape. They are read, not copied, while the model runs.
func Int64s(name string, shape []int64, values []int64) Tensor {
	return Tensor{name, shape, values}
}

// Float32s is an input of 32 bit floating point numbers. For the rest it is like Int64s.
func Float32s(name string, shape []int64, values []float32) Tensor {
	return Tensor{name, shape, values}
}

// data holds the values and returns their address, their size in bytes and their type.
func (in Tensor) data(pin *runtime.Pinner) (address, size, element uintptr, err error) {
	count := 0
	switch v := in.values.(type) {
	case []int64:
		if count = len(v); count > 0 {
			address, size, element = hold(pin, &v[0]), uintptr(count)*8, elementInt64
		}
	case []float32:
		if count = len(v); count > 0 {
			address, size, element = hold(pin, &v[0]), uintptr(count)*4, elementFloat32
		}
	}
	if n, ok := elements(in.shape); !ok || len(in.shape) == 0 || count == 0 || n != count {
		return 0, 0, 0, fmt.Errorf("ort: input %q has %d values for the shape %v", in.name, count, in.shape)
	}
	return address, size, element, nil
}

// Output is a result of a model. The values are in row order.
type Output struct {
	Shape  []int64
	Values []float32
}

// elements returns the product of shape, and false when it is not a number of values that can be in
// memory.
func elements(shape []int64) (int, bool) {
	n := int64(1)
	for _, d := range shape {
		if d < 0 || d > 0 && n > math.MaxInt32/d {
			return 0, false
		}
		n *= d
	}
	return int(n), true
}

// Run runs the model on inputs and returns a copy of its output called output, which must consist of
// 32 bit floating point numbers. An input without values, or with another number of values than its
// shape says, is an error.
func (s *Session) Run(output string, inputs ...Tensor) (Output, error) {
	if s.session == 0 {
		return Output{}, errors.New("ort: the session is closed")
	}
	if len(inputs) == 0 {
		return Output{}, errors.New("ort: no input")
	}
	t := s.runtime.table
	var pin runtime.Pinner
	defer pin.Unpin()

	names := make([]uintptr, len(inputs))
	values := make([]uintptr, len(inputs))
	for i, in := range inputs {
		data, size, element, err := in.data(&pin)
		if err != nil {
			return Output{}, err
		}
		if names[i], err = cString(&pin, in.name); err != nil {
			return Output{}, err
		}
		// 모양은 부르는 쪽의 배열이라 스택에 있을 수 있다.
		shape := slices.Clone(in.shape)
		values[i], err = t.create(createTensorWithData, s.runtime.memory, data, size, hold(&pin, &shape[0]),
			uintptr(len(shape)), element)
		if err != nil {
			return Output{}, err
		}
		defer t.release(releaseValue, values[i])
	}
	name, err := cString(&pin, output)
	if err != nil {
		return Output{}, err
	}
	result, err := t.create(runSession, s.session, 0, hold(&pin, &names[0]), hold(&pin, &values[0]), uintptr(len(inputs)),
		hold(&pin, &[]uintptr{name}[0]), 1)
	if err != nil {
		return Output{}, err
	}
	defer t.release(releaseValue, result)
	return t.read(output, result)
}

// read copies the tensor value.
func (t *table) read(name string, value uintptr) (Output, error) {
	info, err := t.create(getTensorTypeAndShape, value)
	if err != nil {
		return Output{}, err
	}
	defer t.release(releaseTypeAndShape, info)
	element, err := t.create(getTensorElementType, info)
	if err != nil {
		return Output{}, err
	}
	if element != elementFloat32 {
		return Output{}, fmt.Errorf("ort: output %q is of type %d, not float32", name, element)
	}
	rank, err := t.create(getDimensionsCount, info)
	if err != nil {
		return Output{}, err
	}
	var pin runtime.Pinner
	defer pin.Unpin()
	shape := make([]int64, rank)
	if rank > 0 {
		if err := t.call(getDimensions, info, hold(&pin, &shape[0]), rank); err != nil {
			return Output{}, err
		}
	}
	n, ok := elements(shape)
	if !ok {
		return Output{}, fmt.Errorf("ort: output %q has the shape %v", name, shape)
	}
	if n == 0 {
		return Output{Shape: shape}, nil
	}
	data, err := t.create(getTensorMutableData, value)
	if err != nil {
		return Output{}, err
	}
	if data == 0 {
		return Output{}, fmt.Errorf("ort: output %q has no data", name)
	}
	return Output{shape, slices.Clone(unsafe.Slice((*float32)(at(data)), n))}, nil
}
