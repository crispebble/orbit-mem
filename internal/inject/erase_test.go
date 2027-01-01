package inject

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// textLeft는 글이 바이트로 남은 DB 파일들이다.
func textLeft(t *testing.T, path, text string) (files []string) {
	t.Helper()
	for _, end := range []string{"", "-wal", "-shm"} {
		raw, err := os.ReadFile(path + end)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), text) {
			files = append(files, "memory.db"+end)
		}
	}
	return files
}

// 묶음에는 핵심이 아닌 기억의 제목도 든다. 그 기억은 묶음의 기억 목록(memory_ids)에 없다.
func TestForget_묶음의_알림_줄에만_든_제목도_묶음이_없어지면_파일에서_비운다(t *testing.T) {
	const title = "쀍쓩뙗 포트는 9321로 연다"
	for name, show := range map[string]func(s *memory.Store, x memory.Memory){
		"바뀐 것": func(s *memory.Store, x memory.Memory) { editAs(t, s, x.ID, "고친 본문", aiB) },
		"어긋나는 새 사실": func(s *memory.Store, x memory.Memory) {
			core := quoteRule(t, s, "늘 지키는 규칙", "늘 지키는 것")
			if _, err := s.Pin(core.ID, memory.Who{Actor: memory.ActorUser}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FlagConflict(x.ID, core.ID, "", memory.Who{}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, cfg := store(t), config.Default()
			x := quoteRule(t, s, title, "포트")
			SessionBundle(s, cfg, folder(here), "claude", "A")
			show(s, x)
			c := SessionBundle(s, cfg, folder(here), "claude", "C")
			if _, ids, _ := s.SessionBundle("claude", "C"); !strings.Contains(c.Text, title) || strings.Contains(strings.Join(ids, " "), x.ID) {
				t.Fatalf("준비: 제목이 알림 줄에만 있어야 한다: %q\n%s", ids, c.Text)
			}
			if _, err := s.Forget(memory.ForgetInput{IDs: []string{x.ID}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
				t.Fatal(err)
			}
			if len(textLeft(t, s.Path(), title)) == 0 {
				t.Fatal("준비: 진행 중인 세션의 묶음에 제목이 없다")
			}
			for _, session := range []string{"C", "A"} {
				ResetSession(s, "claude", session)
			}
			if err := s.EraseLeft(); err != nil {
				t.Fatal(err)
			}
			if files := textLeft(t, s.Path(), title); len(files) > 0 {
				t.Errorf("지운 기억의 제목이 %q에 남았다", files)
			}
		})
	}
}
