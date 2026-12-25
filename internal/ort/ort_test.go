package ort

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
)

// 시험용 함수 표다. 번호와 인자 차례는 onnxruntime_c_api.h 1.32.0에서 따로 옮겨 적었다: 제품 코드의 상수를 쓰면 틀린
// 번호를 잡지 못한다.
const fakeTableLen = 400

var fakeNames = map[int]string{
	2: "GetErrorMessage", 3: "CreateEnv", 6: "DisableTelemetryEvents", 7: "CreateSession", 9: "Run", 10: "CreateSessionOptions",
	19: "DisableCpuMemArena", 24: "SetIntraOpNumThreads", 49: "CreateTensorWithDataAsOrtValue",
	51: "GetTensorMutableData", 60: "GetTensorElementType", 61: "GetDimensionsCount", 62: "GetDimensions",
	65: "GetTensorTypeAndShape", 69: "CreateCpuMemoryInfo", 92: "ReleaseEnv", 93: "ReleaseStatus",
	94: "ReleaseMemoryInfo", 95: "ReleaseSession", 96: "ReleaseValue", 99: "ReleaseTensorTypeAndShapeInfo",
	100: "ReleaseSessionOptions", 130: "AddSessionConfigEntry",
}

// fake answers the calls of one test. Objects are numbers, as C hands them out as opaque pointers.
type fake struct {
	calls []string // what was called, with the arguments that matter
	bad   []string // calls that the real library would not survive

	next uintptr
	live map[uintptr]string // objects not released yet, and their kinds

	failAt   string // the function that answers with an error
	failNth  int    // at which call of it, from 0
	messages map[uintptr][]byte

	noAPI    bool
	inputs   map[uintptr]fakeInput
	outType  int32
	outShape []int64
	out      []float32

	pin runtime.Pinner
}

type fakeInput struct {
	data, size uintptr
	shape      []int64
	kind       uintptr
}

func ptr(a uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&a)) }

func text(a uintptr) string {
	var b []byte
	for p := ptr(a); *(*byte)(p) != 0; p = unsafe.Add(p, 1) {
		b = append(b, *(*byte)(p))
	}
	return string(b)
}

// path reads a path as the library takes it: UTF-16 on Windows, bytes elsewhere.
func path(a uintptr) string {
	if runtime.GOOS != "windows" {
		return text(a)
	}
	var b []uint16
	for p := ptr(a); *(*uint16)(p) != 0; p = unsafe.Add(p, 2) {
		b = append(b, *(*uint16)(p))
	}
	return string(utf16.Decode(b))
}

func (f *fake) make(kind string, out uintptr) {
	f.next++
	f.live[f.next] = kind
	*(*uintptr)(ptr(out)) = f.next
}

func (f *fake) want(kind string, object uintptr) {
	if f.live[object] != kind {
		f.bad = append(f.bad, fmt.Sprintf("%#x is %q, not a live %s", object, f.live[object], kind))
	}
}

func (f *fake) release(kind string, object uintptr) uintptr {
	f.want(kind, object)
	delete(f.live, object)
	return 0xbad // 돌려주는 것이 없는 함수라 이 값은 아무 뜻이 없다
}

func (f *fake) log(format string, a ...any) { f.calls = append(f.calls, fmt.Sprintf(format, a...)) }

func (f *fake) call(i int, a [8]uintptr) uintptr {
	name, known := fakeNames[i]
	if !known {
		f.bad = append(f.bad, fmt.Sprintf("function %d was called", i))
		return 0
	}
	if name == f.failAt {
		if f.failNth == 0 {
			f.next++
			status := f.next
			f.live[status] = "status"
			f.messages[status] = []byte(name + " went wrong: 까닭\x00")
			f.failAt = ""
			return status
		}
		f.failNth--
	}
	switch name {
	case "GetErrorMessage":
		f.want("status", a[0])
		b := f.messages[a[0]]
		f.pin.Pin(&b[0])
		return uintptr(unsafe.Pointer(&b[0]))
	case "ReleaseStatus":
		return f.release("status", a[0])
	case "CreateEnv":
		f.log("CreateEnv level=%d id=%s", int32(a[0]), text(a[1]))
		f.make("env", a[2])
	case "DisableTelemetryEvents":
		f.want("env", a[0])
		f.log("no telemetry")
	case "ReleaseEnv":
		return f.release("env", a[0])
	case "CreateCpuMemoryInfo":
		f.make("memory", a[2])
	case "ReleaseMemoryInfo":
		return f.release("memory", a[0])
	case "CreateSessionOptions":
		f.make("options", a[0])
	case "ReleaseSessionOptions":
		return f.release("options", a[0])
	case "SetIntraOpNumThreads":
		f.want("options", a[0])
		f.log("threads=%d", int32(a[1]))
	case "DisableCpuMemArena":
		f.want("options", a[0])
		f.log("no arena")
	case "AddSessionConfigEntry":
		f.want("options", a[0])
		f.log("%s=%s", text(a[1]), text(a[2]))
	case "CreateSession":
		f.want("env", a[0])
		f.want("options", a[2])
		f.log("CreateSession %s", path(a[1]))
		f.make("session", a[3])
	case "ReleaseSession":
		return f.release("session", a[0])
	case "CreateTensorWithDataAsOrtValue":
		f.want("memory", a[0])
		shape := slices.Clone(unsafe.Slice((*int64)(ptr(a[3])), int(a[4])))
		f.make("value", a[6])
		f.inputs[*(*uintptr)(ptr(a[6]))] = fakeInput{a[1], a[2], shape, a[5]}
	case "Run":
		f.want("session", a[0])
		if a[1] != 0 || a[6] != 1 {
			f.bad = append(f.bad, "Run: wrong run options or number of outputs")
		}
		// 넘긴 메모리를 Go가 치우지 않는지 보려고 읽기 전에 모은다.
		runtime.GC()
		runtime.GC()
		names := unsafe.Slice((*uintptr)(ptr(a[2])), int(a[4]))
		for i, v := range unsafe.Slice((*uintptr)(ptr(a[3])), int(a[4])) {
			f.want("value", v)
			in := f.inputs[v]
			switch in.kind {
			case 7:
				f.log("%s %v %v", text(names[i]), in.shape, slices.Clone(unsafe.Slice((*int64)(ptr(in.data)), int(in.size/8))))
			case 1:
				f.log("%s %v %v", text(names[i]), in.shape, slices.Clone(unsafe.Slice((*float32)(ptr(in.data)), int(in.size/4))))
			default:
				f.bad = append(f.bad, fmt.Sprintf("input of type %d", in.kind))
			}
		}
		f.log("-> %s", text(*(*uintptr)(ptr(a[5]))))
		if *(*uintptr)(ptr(a[7])) != 0 {
			f.bad = append(f.bad, "Run: the output place is not empty")
		}
		f.make("value", a[7])
	case "ReleaseValue":
		return f.release("value", a[0])
	case "GetTensorTypeAndShape":
		f.want("value", a[0])
		f.make("info", a[1])
	case "ReleaseTensorTypeAndShapeInfo":
		return f.release("info", a[0])
	case "GetTensorElementType":
		f.want("info", a[0])
		*(*int32)(ptr(a[1])) = f.outType
	case "GetDimensionsCount":
		f.want("info", a[0])
		*(*uintptr)(ptr(a[1])) = uintptr(len(f.outShape))
	case "GetDimensions":
		f.want("info", a[0])
		copy(unsafe.Slice((*int64)(ptr(a[1])), int(a[2])), f.outShape)
	case "GetTensorMutableData":
		f.want("value", a[0])
		*(*uintptr)(ptr(a[1])) = 0
		if len(f.out) > 0 {
			f.pin.Pin(&f.out[0])
			*(*uintptr)(ptr(a[1])) = uintptr(unsafe.Pointer(&f.out[0]))
		}
	}
	return 0
}

var (
	current *fake
	// 콜백은 프로세스에 2,000개까지만 만들 수 있고 없어지지 않으므로 한 번만 만든다.
	fakeBase = sync.OnceValue(func() uintptr {
		table := new([fakeTableLen]uintptr)
		for i := range table {
			table[i] = purego.NewCallback(func(a, b, c, d, e, f, g, h uintptr) uintptr {
				return current.call(i, [8]uintptr{a, b, c, d, e, f, g, h})
			})
		}
		version := []byte("1.99.0\x00")
		base := &[2]uintptr{
			purego.NewCallback(func(version uint32) uintptr {
				if version != 32 || current.noAPI {
					return 0
				}
				return uintptr(unsafe.Pointer(table))
			}),
			purego.NewCallback(func() uintptr { return uintptr(unsafe.Pointer(&version[0])) }),
		}
		forever.Pin(table)
		forever.Pin(base)
		forever.Pin(&version[0])
		return purego.NewCallback(func() uintptr { return uintptr(unsafe.Pointer(base)) })
	})
	forever runtime.Pinner
)

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{live: map[uintptr]string{}, messages: map[uintptr][]byte{}, inputs: map[uintptr]fakeInput{},
		next: 0x1000, outType: 1, outShape: []int64{2, 2}, out: []float32{1, 2, 3, 4}}
	current = f
	t.Cleanup(func() {
		f.pin.Unpin()
		for _, b := range f.bad {
			t.Error(b)
		}
		if len(f.live) > 0 {
			t.Errorf("풀지 않은 것이 있다: %v", f.live)
		}
	})
	return f
}

// use opens, loads, runs and closes, the whole life of a model.
func use(inputs ...Tensor) (Output, error) {
	r, err := newRuntime(fakeBase())
	if err != nil {
		return Output{}, err
	}
	defer r.Close()
	s, err := r.Load("/팩/body.onnx", 3)
	if err != nil {
		return Output{}, err
	}
	defer s.Close()
	return s.Run("hidden", inputs...)
}

func TestRun_함수_표에_차례대로_넘기고_결과를_베껴_온다(t *testing.T) {
	f := newFake(t)
	got, err := use(Int64s("input_ids", []int64{1, 3}, []int64{5, 6, 7}), Float32s("mask", []int64{2}, []float32{0.5, 1}))
	if err != nil {
		t.Fatal(err)
	}
	f.out[0] = 100 // 라이브러리의 메모리를 그대로 준 것이면 결과도 바뀐다
	if !slices.Equal(got.Shape, []int64{2, 2}) || !slices.Equal(got.Values, []float32{1, 2, 3, 4}) {
		t.Errorf("Run = %v", got)
	}
	want := []string{
		"CreateEnv level=3 id=orbit-mem", "no telemetry",
		"threads=3", "no arena", "session.intra_op.allow_spinning=0", "mlas.disable_kleidiai=1",
		"CreateSession /팩/body.onnx",
		"input_ids [1 3] [5 6 7]", "mask [2] [0.5 1]", "-> hidden",
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("부른 것:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestRun_어느_함수가_실패해도_이름과_까닭을_말하고_모두_푼다(t *testing.T) {
	for _, c := range []struct {
		name string
		nth  int
	}{
		{"CreateEnv", 0}, {"DisableTelemetryEvents", 0}, {"CreateCpuMemoryInfo", 0}, {"CreateSessionOptions", 0}, {"SetIntraOpNumThreads", 0},
		{"DisableCpuMemArena", 0}, {"AddSessionConfigEntry", 0}, {"AddSessionConfigEntry", 1}, {"CreateSession", 0},
		{"CreateTensorWithDataAsOrtValue", 0}, {"CreateTensorWithDataAsOrtValue", 1}, {"Run", 0},
		{"GetTensorTypeAndShape", 0}, {"GetTensorElementType", 0}, {"GetDimensionsCount", 0}, {"GetDimensions", 0},
		{"GetTensorMutableData", 0},
	} {
		t.Run(fmt.Sprintf("%s_%d", c.name, c.nth), func(t *testing.T) {
			f := newFake(t)
			f.failAt, f.failNth = c.name, c.nth
			out, err := use(Int64s("a", []int64{1}, []int64{1}), Int64s("b", []int64{1}, []int64{1}))
			if err == nil || !strings.Contains(err.Error(), c.name+": ") || !strings.Contains(err.Error(), "went wrong: 까닭") {
				t.Errorf("err = %v", err)
			}
			if out.Values != nil {
				t.Errorf("오류인데 결과가 있다: %v", out)
			}
		})
	}
}

func TestRun_뜻이_맞지_않는_입력은_넘기지_않는다(t *testing.T) {
	for name, in := range map[string]Tensor{
		"모양보다 값이 적다":     Int64s("a", []int64{1, 3}, []int64{1, 2}),
		"모양보다 값이 많다":     Float32s("a", []int64{1}, []float32{1, 2}),
		"값이 없다":          Int64s("a", []int64{0}, nil),
		"모양이 없다":         Int64s("a", nil, []int64{1}),
		"음수 모양":          Int64s("a", []int64{-1, -2}, []int64{1, 2}),
		"곱이 넘친다":         Int64s("a", []int64{1 << 32, 1 << 32, 1}, []int64{1}),
		"이름에 NUL이 있다":    Int64s("a\x00b", []int64{1}, []int64{1}),
		"아무것도 아닌 Tensor": {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			if _, err := use(in); err == nil {
				t.Error("오류가 없다")
			}
			if slices.Contains(f.calls, "-> hidden") {
				t.Error("모델을 돌렸다")
			}
		})
	}
}

func TestRun_입력이_없으면_오류다(t *testing.T) {
	newFake(t)
	if _, err := use(); err == nil {
		t.Error("오류가 없다")
	}
}

func TestRun_알_수_없는_결과는_읽지_않는다(t *testing.T) {
	in := Int64s("a", []int64{1}, []int64{1})
	for name, set := range map[string]func(*fake){
		"float32가 아니다": func(f *fake) { f.outType = 11 },
		"음수 모양":        func(f *fake) { f.outShape = []int64{-1, 4} },
		"곱이 넘친다":       func(f *fake) { f.outShape = []int64{math.MaxInt64, 4} },
		"메모리가 없다":      func(f *fake) { f.out = nil },
	} {
		t.Run(name, func(t *testing.T) {
			set(newFake(t))
			if got, err := use(in); err == nil {
				t.Errorf("오류가 없다: %v", got)
			}
		})
	}
	t.Run("빈 결과는 오류가 아니다", func(t *testing.T) {
		f := newFake(t)
		f.outShape, f.out = []int64{1, 0, 4}, nil
		if got, err := use(in); err != nil || len(got.Values) != 0 || !slices.Equal(got.Shape, f.outShape) {
			t.Errorf("%v, %v", got, err)
		}
	})
}

func TestNewRuntime_판이_다르면_그_판을_말한다(t *testing.T) {
	f := newFake(t)
	f.noAPI = true
	if _, err := newRuntime(fakeBase()); err == nil || !strings.Contains(err.Error(), "1.99.0") || !strings.Contains(err.Error(), "32") {
		t.Errorf("err = %v", err)
	}
	if _, err := newRuntime(purego.NewCallback(func() uintptr { return 0 })); err == nil {
		t.Error("표가 없는데 오류가 없다")
	}
}

func TestClose_두_번_불러도_되고_닫은_뒤에는_쓰지_못한다(t *testing.T) {
	newFake(t)
	r, err := newRuntime(fakeBase())
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Load("m", 1)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s.Close()
	if _, err := s.Run("hidden", Int64s("a", []int64{1}, []int64{1})); err == nil {
		t.Error("닫은 Session이 돌았다")
	}
	r.Close()
	r.Close()
	if _, err := r.Load("m", 1); err == nil {
		t.Error("닫은 Runtime이 모델을 열었다")
	}
}

func TestLoad_경로에_NUL이_있으면_오류다(t *testing.T) {
	newFake(t)
	r, err := newRuntime(fakeBase())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Load("a\x00b", 1); err == nil {
		t.Error("오류가 없다")
	}
}

func TestOpen_라이브러리가_없거나_라이브러리가_아니면_경로를_말한다(t *testing.T) {
	junk := filepath.Join(t.TempDir(), "libonnxruntime.dylib")
	if err := os.WriteFile(junk, []byte("라이브러리가 아니다"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{junk, filepath.Join(t.TempDir(), "libonnxruntime.none")} {
		if _, err := Open(name); err == nil || !strings.Contains(err.Error(), filepath.Base(name)) {
			t.Errorf("Open(%s) = %v", name, err)
		}
	}
}
