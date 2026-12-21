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
}

// 검토 M-5: audit revert와 revert는 --note 이유를 되돌리기 줄에 남기고, 제안 id(p-…)도 받고, 결정 사건을 남긴다.
func TestRevertCmd_note와_제안_id와_결정_사건(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "원래 제목")
	for i, args := range [][]string{{"audit", "revert"}, {"revert"}} {
		title := "바뀐 제목 " + string(rune('A'+i))
		_, rep, err := s.UpdateWith(memory.UpdateInput{ID: m.ID, Title: &title, Who: memory.Who{Actor: memory.ActorAI}})
		if err != nil {
			t.Fatal(err)
		}
		ref := rep.ChangeID
		if i == 1 { // 제안 id로 가리킨다
			if _, err := s.DB().Exec(`UPDATE ledger SET proposal_id='p-test1' WHERE id=?`, rep.ChangeID); err != nil {
				t.Fatal(err)
			}
			ref = "p-test1"
		}
		out, errOut, code := run(t, "", append(args, ref, "--note", "틀림 "+title)...)
		if code != 0 {
			t.Fatalf("%v: %d %q %q", args, code, out, errOut)
		}
		var basis string
		_ = s.DB().QueryRow(`SELECT basis FROM ledger WHERE revert_of=?`, rep.ChangeID).Scan(&basis)
		if !strings.Contains(basis, "틀림 "+title) {
			t.Fatalf("%v: 되돌리기 줄에 이유가 없다: %q", args, basis)
		}
	}
	var n int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, memory.EventProposalDecided).Scan(&n)
	if n != 2 {
		t.Fatalf("결정 사건 %d, want 2", n)
	}
}

// 검토 L-1: revert --session의 되돌리기 줄에는 되돌린 세션 id를 달지 않는다. restore는 늘 새 판이다.
func TestRevertCmd_session_되돌리기_줄은_세션을_달지_않는다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "원래 제목")
	title := "바뀐 제목"
	if _, _, err := s.UpdateWith(memory.UpdateInput{ID: m.ID, Title: &title, Who: memory.Who{Actor: memory.ActorAI, Session: "sess-x"}}); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := run(t, "", "revert", "--session", "sess-x"); code != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	var n int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM ledger WHERE session='sess-x' AND revert_of<>''`).Scan(&n)
	if n != 0 {
		t.Fatalf("되돌리기 줄 %d개가 세션 sess-x를 달았다", n)
	}
	if got, _ := s.Get(m.ID); got.Title != "원래 제목" {
		t.Fatalf("제목 %q", got.Title)
	}
}

// 검토 L-2: core --pin --quote는 받되 무시하고 경고 한 줄을 낸다.
func TestCoreCmd_quote는_무시하고_경고한다(t *testing.T) {
	home(t)
	s := seed(t)
	m, _ := s.Save(memory.SaveInput{Kind: "rule", Title: "늘 존댓말", Topic: "말투", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: "quote", Excerpt: "늘 존댓말"}})
	_, errOut, code := run(t, "", "core", "--pin", m.ID, "--quote", "x")
	if code != 0 || !strings.Contains(errOut, "--quote") {
		t.Fatalf("code %d err %q", code, errOut)
	}
	if got, _ := s.Get(m.ID); !got.Pinned {
		t.Fatal("pin이 안 됐다")
	}
}

// 검토 R-3: --session은 되돌리기 줄마다 이유를 남기지 않으므로 --note와 함께 쓰면 거절하고 아무것도 되돌리지 않는다.
func TestRevertCmd_session과_note는_함께_못_쓴다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "원래 제목")
	title := "바뀐 제목"
	if _, _, err := s.UpdateWith(memory.UpdateInput{ID: m.ID, Title: &title, Who: memory.Who{Actor: memory.ActorAI, Session: "sess-n"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, code := run(t, "", "revert", "--session", "sess-n", "--note", "이유"); code != 2 {
		t.Fatalf("code %d, want 2", code)
	}
	if got, _ := s.Get(m.ID); got.Title != "바뀐 제목" {
		t.Fatalf("되돌려졌다: %q", got.Title)
	}
}
