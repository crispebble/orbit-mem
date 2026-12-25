//go:build unix

package manifest

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestRead_설명_파일이_이름_있는_파이프면_멈추지_않고_오류다(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pack.json"), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Read(dir)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("오류가 없다")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read가 끝나지 않는다")
	}
}
