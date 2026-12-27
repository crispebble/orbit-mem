//go:build unix

package transcript

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 기록 경로가 FIFO(일반 파일이 아님)면 열지 않고 건너뛴다(검토 L1): 읽기 전용으로 여는 것만으로 쓰는 쪽이 올 때까지 막혀 요청 훅이
// 한도를 다 쓴다. 읽기와 요약 모두 2초 안에 빈 결과로 돌아와야 한다.
func TestTranscriptRead_FIFO는_열지_않고_건너뛴다(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "s-1.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	s := testStore(t)
	cursorAt(t, s, "s-2", fifo) // 요약이 찾는 경로가 FIFO인 세션
	done := make(chan string, 2)
	go func() {
		res, err := Reader{}.Read(s, host, "s-1", fifo)
		if err != nil || res.Applied || res.Heard != 0 {
			done <- "read: unexpected result"
			return
		}
		done <- ""
	}()
	go func() {
		d, err := Reader{}.Digest(s, host, "s-2", memory.LearnWindow{})
		if err != nil || len(d.Turns) != 0 || d.Readable {
			done <- "digest: unexpected result"
			return
		}
		done <- ""
	}()
	timeout := time.After(2 * time.Second)
	for range 2 {
		select {
		case msg := <-done:
			if msg != "" {
				t.Fatal(msg)
			}
		case <-timeout:
			t.Fatal("blocked on a FIFO")
		}
	}
}
