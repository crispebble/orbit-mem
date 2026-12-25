package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/ort"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
)

// fakeEngine stands in for the native library and writes down what is done with it.
type fakeEngine struct {
	dir    string
	events []string
	failAt string // the event that is an error

	output string       // of the last run
	inputs []ort.Tensor // of the last run
	result ort.Output
}

var errFake = errors.New("고장")

func (f *fakeEngine) event(format string, a ...any) error {
	e := fmt.Sprintf(format, a...)
	f.events = append(f.events, e)
	if strings.HasPrefix(e, f.failAt) && f.failAt != "" {
		return errFake
	}
	return nil
}

func (f *fakeEngine) file(name string) string {
	rel, err := filepath.Rel(f.dir, name)
	if err != nil {
		return name
	}
	return filepath.ToSlash(rel)
}

func (f *fakeEngine) open(library string) (engine, error) {
	if err := f.event("open %s", f.file(library)); err != nil {
		return engine{}, err
	}
	return engine{f.load, func() { f.event("close engine") }}, nil
}

func (f *fakeEngine) load(model string, threads int) (session, error) {
	name := f.file(model)
	if err := f.event("load %s threads=%d", name, threads); err != nil {
		return session{}, err
	}
	return session{
		run: func(output string, inputs ...ort.Tensor) (ort.Output, error) {
			f.output, f.inputs = output, inputs
			return f.result, f.event("run %s", name)
		},
		close: func() { f.event("close %s", name) },
	}, nil
}

// openFake opens a pack with a fakeEngine. The library is the one of this platform.
func openFake(t *testing.T, failAt string) (*model, *fakeEngine, string, error) {
	t.Helper()
	library, err := libraryFile(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	f := &fakeEngine{dir: testPack(t), failAt: failAt}
	m, err := openModel(f.dir, f.open)
	return m, f, library, err
}

func TestOpenModel_몸통과_머리를_열고_거꾸로_닫는다(t *testing.T) {
	m, f, library, err := openFake(t, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	m.Close()
	threads := min(4, runtime.NumCPU())
	want := []string{
		"open " + library, fmt.Sprintf("load body.onnx threads=%d", threads), fmt.Sprintf("load head.onnx threads=%d", threads),
		"close head.onnx", "close body.onnx", "close engine",
	}
	if !slices.Equal(f.events, want) {
		t.Errorf("%q\nwant %q", f.events, want)
	}
	if m.encoder.maxTokens != 512 || m.encoder.scale != 3.52 || m.encoder.vocab == nil {
		t.Errorf("설명 파일의 값이 아니다: %+v", m.encoder)
	}
}

func TestOpenModel_중간에_실패하면_연_것을_닫는다(t *testing.T) {
	for _, c := range []struct {
		failAt string
		want   []string // closed
	}{
		{"open", nil},
		{"load " + manifest.BodyFile, []string{"close engine"}},
		{"load " + manifest.HeadFile, []string{"close body.onnx", "close engine"}},
	} {
		m, f, _, err := openFake(t, c.failAt)
		if !errors.Is(err, errFake) || m != nil {
			t.Errorf("%s: %v, %v", c.failAt, m, err)
		}
		var closed []string
		for _, e := range f.events {
			if strings.HasPrefix(e, "close") {
				closed = append(closed, e)
			}
		}
		if !slices.Equal(closed, c.want) {
			t.Errorf("%s: 닫은 것 %q, want %q", c.failAt, closed, c.want)
		}
	}
}

func TestOpenModel_몸통에는_번호와_모두_1인_mask를_넣는다(t *testing.T) {
	m, f, _, err := openFake(t, "")
	if err != nil {
		t.Fatal(err)
	}
	f.result = ort.Output{Shape: []int64{1, 3, 2}, Values: []float32{1, 2, 3, 4, 5, 6}}
	rows, width, err := m.encoder.body([]int64{1, 3, 5})
	if err != nil || width != 2 || !slices.Equal(rows, f.result.Values) {
		t.Errorf("%v, %d, %v", rows, width, err)
	}
	want := []ort.Tensor{
		ort.Int64s("input_ids", []int64{1, 3}, []int64{1, 3, 5}),
		ort.Int64s("attention_mask", []int64{1, 3}, []int64{1, 1, 1}),
	}
	if f.output != "hidden" || !reflect.DeepEqual(f.inputs, want) || f.events[len(f.events)-1] != "run body.onnx" {
		t.Errorf("%s: %v -> %s, want %v -> hidden", f.events[len(f.events)-1], f.inputs, f.output, want)
	}
}

func TestOpenModel_머리에는_자리마다_한_줄을_넣는다(t *testing.T) {
	m, f, _, err := openFake(t, "")
	if err != nil {
		t.Fatal(err)
	}
	f.result = ort.Output{Shape: []int64{4}, Values: []float32{0, 1, 2, 3}}
	rows := []float32{1, 2, 3, 4, 5, 6}
	terms, err := m.encoder.head(rows, 2)
	if err != nil || !slices.Equal(terms, f.result.Values) {
		t.Errorf("%v, %v", terms, err)
	}
	want := []ort.Tensor{ort.Float32s("hidden", []int64{3, 2}, rows)}
	if f.output != "terms" || !reflect.DeepEqual(f.inputs, want) || f.events[len(f.events)-1] != "run head.onnx" {
		t.Errorf("%s: %v -> %s, want %v -> terms", f.events[len(f.events)-1], f.inputs, f.output, want)
	}
}

func TestOpenModel_모양이_다른_결과와_모델의_오류는_오류다(t *testing.T) {
	m, f, _, err := openFake(t, "")
	if err != nil {
		t.Fatal(err)
	}
	// 값의 수는 모두 맞다: 모양을 보지 않으면 다른 토큰의 값을 읽는다.
	for _, shape := range [][]int64{{3, 4}, {2, 3, 2}, {3, 1, 4}, {1, 4, 3}, {1, 3, 2, 2}, nil} {
		f.result = ort.Output{Shape: shape, Values: make([]float32, 12)}
		if rows, _, err := m.encoder.body([]int64{1, 3, 5}); err == nil || rows != nil {
			t.Errorf("몸통 %v: 오류가 없다", shape)
		}
	}
	for _, shape := range [][]int64{{1, 12}, {3, 4}, nil} {
		f.result = ort.Output{Shape: shape, Values: make([]float32, 12)}
		if terms, err := m.encoder.head(make([]float32, 6), 2); err == nil || terms != nil {
			t.Errorf("머리 %v: 오류가 없다", shape)
		}
	}
	f.failAt = "run"
	if _, _, err := m.encoder.body([]int64{1}); !errors.Is(err, errFake) {
		t.Errorf("몸통: %v", err)
	}
	if _, err := m.encoder.head([]float32{1}, 1); !errors.Is(err, errFake) {
		t.Errorf("머리: %v", err)
	}
}
