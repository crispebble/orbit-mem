//go:build !windows

package hostbridge

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// N-9: 파일을 열 때 링크는 따르지 않고 일반 파일이 아니면 읽지 않는다(이름 확인 뒤 바꿔치기 대비). FIFO를 열다 멈추지 않는다.
func TestReadFile_링크와_FIFO는_읽지_않고_멈추지_않는다(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.md")
	os.WriteFile(real, []byte("# 진짜\n본문\n"), 0o600)
	link := filepath.Join(dir, "link.md")
	os.Symlink(real, link)
	fifo := filepath.Join(dir, "fifo.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(real); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := readFile(link); err == nil {
			t.Error("followed a link")
		}
		if _, err := readFile(fifo); err == nil {
			t.Error("read a fifo")
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("readFile blocked on a fifo")
	}
}
