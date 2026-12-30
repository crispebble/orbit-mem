package main

import (
	"os"
	"testing"
)

// 물음 앞에서는 터미널에 남은 입력, Enter를 누르지 않은 글자까지 버린다.
func TestTyped_묻기_전에_터미널의_입력을_비운다(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(); r.Close() })
	var flushed []*os.File
	old := flushInput
	t.Cleanup(func() { flushInput = old })
	flushInput = func(f *os.File) { flushed = append(flushed, f) }
	k := newTyped(r)
	t.Cleanup(k.close)
	k.drop()
	if len(flushed) != 1 || flushed[0] != r {
		t.Errorf("%v", flushed)
	}
}
