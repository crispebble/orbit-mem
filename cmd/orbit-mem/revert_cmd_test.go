package main

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 명세 8절 명령: revert <변경>, restore <기억> <판>, history [기억|--session], stale은 remove의 별칭, core --pin은 --quote 없이.
func TestRevertCmd_변경을_되돌리고_history가_그_변경을_보인다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "원래 제목")
	title := "바뀐 제목"
	_, rep, err := s.UpdateWith(memory.UpdateInput{ID: m.ID, Title: &title, Who: memory.Who{Actor: memory.ActorAI, Session: "sess-r"}})
	if err != nil || rep.ChangeID == "" {
		t.Fatal(err, rep)
	}
	if out, _, code := run(t, "", "history", m.ID); code != 0 || !strings.Contains(out, rep.ChangeID) {
		t.Fatalf("history %d %q", code, out)
	}
	if out, _, code := run(t, "", "history", "--session", "sess-r"); code != 0 || !strings.Contains(out, rep.ChangeID) {
		t.Fatalf("history --session %d %q", code, out)
	}
	if out, errOut, code := run(t, "", "revert", rep.ChangeID); code != 0 || !strings.Contains(out, rep.ChangeID) {
		t.Fatalf("revert %d %q %q", code, out, errOut)
	}
	if got, _ := s.Get(m.ID); got.Title != "원래 제목" {
		t.Fatalf("제목 %q", got.Title)
	}
	if _, _, code := run(t, "", "revert"); code != 2 {
		t.Fatalf("인자 없는 revert code %d", code)
	}
}

func TestRestoreCmd_판을_새_판으로_되살리고_stale은_remove_별칭이다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "원래 제목")
	if _, errOut, code := run(t, "", "stale", m.ID); code != 0 {
		t.Fatalf("stale %d %q", code, errOut)
	}
	if got, _ := s.Get(m.ID); got.State != memory.StateRemoved {
		t.Fatalf("상태 %q", got.State)
	}
	if out, errOut, code := run(t, "", "restore", m.ID, "1"); code != 0 || !strings.Contains(out, m.ID) {
		t.Fatalf("restore %d %q %q", code, out, errOut)
	}
	if got, _ := s.Get(m.ID); got.State != memory.StateCurrent || got.Version != 3 {
		t.Fatalf("복원 뒤 %q 판 %d", got.State, got.Version)
	}
	if _, _, code := run(t, "", "remove", m.ID); code != 0 {
		t.Fatalf("remove code %d", code)
	}
}

func TestCoreCmd_pin은_사용자_말_인자_없이_된다(t *testing.T) {
	home(t)
	s := seed(t)
	m, err := s.Save(memory.SaveInput{Kind: "rule", Title: "늘 존댓말", Topic: "말투", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: "quote", Excerpt: "늘 존댓말"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := run(t, "", "core", "--pin", m.ID); code != 0 {
		t.Fatalf("pin %d %q", code, errOut)
	}
	if got, _ := s.Get(m.ID); !got.Pinned {
		t.Fatal("pin이 안 됐다")
	}
	if _, _, code := run(t, "", "core", "--pin", m.ID, "--quote", "x"); code == 0 {
		t.Fatalf("--quote를 받았다: code %d", code)
	}
}
