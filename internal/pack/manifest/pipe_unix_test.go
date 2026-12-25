//go:build unix

package manifest

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// returns calls f and fails the test when it does not come back: opening a pipe waits for a writer.
func returns(t *testing.T, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("끝나지 않는다")
		return nil
	}
}

func TestRead_설명_파일이_이름_있는_파이프면_멈추지_않고_오류다(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pack.json"), 0o600); err != nil {
		t.Skip(err)
	}
	if err := returns(t, func() error { _, err := Read(dir); return err }); err == nil {
		t.Error("오류가 없다")
	}
}

func TestPack_폴더_자리가_이름_있는_파이프면_멈추지_않고_오류다(t *testing.T) {
	_, m := testPack(t)
	dir := filepath.Join(t.TempDir(), "pack")
	if err := syscall.Mkfifo(dir, 0o600); err != nil {
		t.Skip(err)
	}
	for name, f := range map[string]func() error{
		"Read":   func() error { _, err := Read(dir); return err },
		"Sizes":  func() error { return m.Sizes(dir) },
		"Verify": func() error { return m.Verify(dir) },
	} {
		if err := returns(t, f); err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("%s: 폴더 경로가 든 오류가 아니다: %v", name, err)
		}
	}
}
