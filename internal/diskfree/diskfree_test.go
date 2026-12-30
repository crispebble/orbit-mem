package diskfree

import (
	"path/filepath"
	"testing"
)

func TestOf_이_컴퓨터의_빈자리를_읽고_없는_폴더는_오류다(t *testing.T) {
	dir := t.TempDir()
	if n, err := Of(dir); err != nil || n <= 0 {
		t.Error(n, err)
	}
	if n, err := Of(filepath.Join(dir, "없음")); err == nil {
		t.Error("없는 폴더의 빈자리", n)
	}
}
