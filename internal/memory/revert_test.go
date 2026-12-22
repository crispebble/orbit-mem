package memory

// 명세 · orbit-mem 2판 10절 「되돌리기」, 19절 AC-1·10~17·39(계획 T3). 모든 기억 변경은 원장 한 줄이고, 그 줄로 누구나
// (정책 표가 허락한 통로) 되돌리며, 되돌리기도 변경이라 다시 되돌린다. 판으로 복원(restore)은 늘 새 판이다.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func aiIn(session string) Who { return Who{Actor: ActorAI, Session: session, Host: "claude-code"} }

func ledgerLines(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustLine(t *testing.T, s *Store, id string) LedgerEntry {
	t.Helper()
	if id == "" {
		t.Fatal("변경 id가 비었다")
	}
	e, err := s.LedgerEntry(id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustRevert(t *testing.T, s *Store, change string, w Who) RevertResult {
	t.Helper()
	r, err := s.Revert(change, w)
	if err != nil {
		t.Fatalf("revert %s: %v", change, err)
	}
	if r.ChangeID == "" {
		t.Fatalf("revert %s: 변경 id 없음", change)
	}
	return r
}

// AC-1(저장소 부분)·AC-10: 사용자 말 규칙을 AI가 말 없이 고치면 변경 id가 생기고, 그 고침을 되돌리고 그 되돌리기를 다시 되돌린다.
func TestRevert_본문_고침을_되돌리고_그_되돌리기를_다시_되돌린다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로 한다", "말투"))
	old := mustGet(t, s, m.ID).Body
	body := "답은 짧게 한다"
	got, rep, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: aiIn("s-1")})
	if err != nil || got.Body != body || got.Version != 2 {
		t.Fatalf("AI 고침: %+v %v", got, err)
	}
	e := mustLine(t, s, rep.ChangeID)
	if e.Actor != ActorAI || e.Channel != ChannelConversation || e.Session != "s-1" || e.Host != "claude-code" || e.Connection != ConnectionLocal ||
		!slices.Contains(e.Targets, m.ID) || e.ProposalID != "" {
		t.Fatalf("고침 줄 %+v", e)
	}
	r1 := mustRevert(t, s, rep.ChangeID, aiIn("s-1"))
	if b := mustGet(t, s, m.ID).Body; b != old {
		t.Fatalf("되돌린 본문 %q", b)
	}
	if !slices.Contains(r1.Reverted, rep.ChangeID) || !slices.Contains(r1.Changed, m.ID) {
		t.Fatalf("되돌림 결과 %+v", r1)
	}
	r2 := mustRevert(t, s, r1.ChangeID, aiIn("s-1"))
	if b := mustGet(t, s, m.ID).Body; b != body {
		t.Fatalf("되돌리기를 되돌린 본문 %q", b)
	}
	if l := mustLine(t, s, r2.ChangeID); l.RevertOf != r1.ChangeID {
		t.Fatalf("다시 되돌린 줄 %+v", l)
	}
	if l := mustLine(t, s, r1.ChangeID); l.RevertOf != rep.ChangeID || l.RevertedBy != r2.ChangeID {
		t.Fatalf("되돌린 줄 %+v", l)
	}
}

// AC-11: 대체를 되돌리면 옛 기억이 현재값, 새 기억이 대체됨이고 pin도 옛 기억으로 돌아온다.
func TestRevert_대체를_되돌리면_옛_기억이_현재값이고_pin도_옛_기억으로_돌아온다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userSays(KindRule, "배포는 금요일에 한다", "배포"))
	if _, err := s.Pin(old.ID, aiIn("s-1")); err != nil {
		t.Fatal(err)
	}
	nw, rep := mustSave(t, s, aiLearns(KindRule, "배포는 목요일에 한다", "배포"))
	if !slices.Contains(rep.Superseded, old.ID) || !nw.Pinned || rep.ChangeID == "" {
		t.Fatalf("대체: %+v pinned=%v", rep, nw.Pinned)
	}
	if e := mustLine(t, s, rep.ChangeID); !slices.Contains(e.Targets, old.ID) || !slices.Contains(e.Targets, nw.ID) {
		t.Fatalf("대체 줄의 대상 %v", e.Targets)
	}
	mustRevert(t, s, rep.ChangeID, aiIn("s-2"))
	o, n := mustGet(t, s, old.ID), mustGet(t, s, nw.ID)
	if o.State != StateCurrent || !o.Pinned || n.State != StateSuperseded || n.SupersededBy != old.ID || n.Pinned {
		t.Fatalf("되돌린 뒤 옛 %s pinned=%v, 새 %s→%s pinned=%v", o.State, o.Pinned, n.State, n.SupersededBy, n.Pinned)
	}
	core, _ := s.Core(ScopeGlobal)
	if len(core) != 1 || core[0].ID != old.ID {
		t.Fatalf("상시 핵심 %v", core)
	}
}

// AC-15: 되돌릴 변경 뒤에 대상이 다시 바뀌었으면 거절하고 지금 판·대상 판·뒤 변경 id를 보이며, restore로 그 판이 새 판으로 온다.
func TestRevert_뒤에_다시_바뀐_기억은_거절하고_restore로_그_판을_새_판으로_복원한다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, aiLearns(KindFact, "빌드는 make로 한다", "빌드"))
	first := mustGet(t, s, m.ID)
	b1, b2 := "빌드는 just로 한다", "빌드는 task로 한다"
	_, rep1, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &b1, Who: aiIn("s-1")})
	if err != nil {
		t.Fatal(err)
	}
	_, rep2, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &b2, Who: aiIn("s-2")})
	if err != nil {
		t.Fatal(err)
	}
	lines := ledgerLines(t, s)
	_, err = s.Revert(rep1.ChangeID, aiIn("s-3"))
	var c *RevertConflict
	if !errors.As(err, &c) || !errors.Is(err, ErrMemoryChanged) {
		t.Fatalf("거절되지 않았다: %v", err)
	}
	if c.Change != rep1.ChangeID || c.Memory != m.ID || c.Now != 3 || c.Target != first.Version || !slices.Contains(c.Later, rep2.ChangeID) {
		t.Fatalf("거절 내용 %+v", c)
	}
	for _, want := range []string{m.ID, rep2.ChangeID} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("거절 글에 %s가 없다: %v", want, err)
		}
	}
	if got := mustGet(t, s, m.ID); got.Version != 3 || got.Body != b2 || ledgerLines(t, s) != lines {
		t.Fatalf("거절했는데 바뀌었다: v%d %q", got.Version, got.Body)
	}
	rr, err := s.RestoreVersion(m.ID, c.Target, aiIn("s-3"))
	if err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, m.ID); got.Version != 4 || got.Body != first.Body || got.State != StateCurrent || rr.Memory.ID != m.ID {
		t.Fatalf("복원 v%d %q %s", got.Version, got.Body, got.State)
	}
	if e := mustLine(t, s, rr.ChangeID); e.ProposalKind != ChangeRestore || !slices.Contains(e.Targets, m.ID) {
		t.Fatalf("복원 줄 %+v", e)
	}
}

// AC-14: 세션 되돌리기는 그 세션의 변경을 최신부터 모두 되돌리고, 하나라도 뒤에 다시 바뀌었으면 아무것도 바꾸지 않는다.
func TestRevertSession_세션의_변경을_모두_되돌리고_하나라도_막히면_아무것도_안_한다(t *testing.T) {
	s := supStore(t)
	keep, _ := mustSave(t, s, aiLearns(KindFact, "다른 세션의 사실", "다른"))
	in := aiLearns(KindFact, "세션 가의 사실", "가")
	in.Who = aiIn("s-a")
	a, _ := mustSave(t, s, in)
	body := "세션 가가 고친 본문"
	if _, err := s.Update(UpdateInput{ID: a.ID, Body: &body, Who: aiIn("s-a")}); err != nil {
		t.Fatal(err)
	}
	in2 := aiLearns(KindLesson, "세션 가의 교훈", "")
	in2.Who = aiIn("s-a")
	b, _ := mustSave(t, s, in2)
	r, err := s.RevertSession("s-a", aiIn("s-z"))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Reverted) != 3 {
		t.Fatalf("되돌린 변경 %v", r.Reverted)
	}
	if stateNow(t, s, a.ID) != StateRemoved || stateNow(t, s, b.ID) != StateRemoved || stateNow(t, s, keep.ID) != StateCurrent {
		t.Fatalf("세션 되돌린 뒤 a=%s b=%s keep=%s", stateNow(t, s, a.ID), stateNow(t, s, b.ID), stateNow(t, s, keep.ID))
	}

	// 막히는 경우: 세션 나의 기억을 다른 세션이 뒤에 고쳤다.
	in3 := aiLearns(KindFact, "세션 나의 사실", "나")
	in3.Who = aiIn("s-b")
	c, _ := mustSave(t, s, in3)
	in4 := aiLearns(KindFact, "세션 나의 둘째 사실", "나둘")
	in4.Who = aiIn("s-b")
	d, _ := mustSave(t, s, in4)
	other := "다른 세션이 고침"
	_, late, err := s.UpdateWith(UpdateInput{ID: c.ID, Body: &other, Who: aiIn("s-c")})
	if err != nil {
		t.Fatal(err)
	}
	lines := ledgerLines(t, s)
	_, err = s.RevertSession("s-b", aiIn("s-z"))
	var conflict *RevertConflict
	if !errors.As(err, &conflict) || conflict.Memory != c.ID || !slices.Contains(conflict.Later, late.ChangeID) {
		t.Fatalf("세션 되돌리기가 막히지 않았다: %v", err)
	}
	if stateNow(t, s, d.ID) != StateCurrent || mustGet(t, s, c.ID).Body != other || ledgerLines(t, s) != lines {
		t.Fatal("하나가 막혔는데 다른 변경을 되돌렸다")
	}
}

// AC-16: 치운 기억은 restore로 되살아나고, pin 한도를 넘으면 pin 없이 복원되며 결과와 원장에 그 사실이 남는다.
func TestRestore_치운_기억을_되살리고_pin_한도를_넘으면_pin_없이_복원한다(t *testing.T) {
	s := supStore(t)
	in := userSays(KindRule, "커밋 메시지는 한글 본문", "커밋")
	in.Body = strings.Repeat("라", 900)
	m, _ := mustSave(t, s, in)
	pm, err := s.Pin(m.ID, aiIn("s-1"))
	if err != nil {
		t.Fatal(err)
	}
	removed := StateRemoved
	if _, err := s.Update(UpdateInput{ID: m.ID, State: &removed, Who: aiIn("s-1")}); err != nil {
		t.Fatal(err)
	}
	rr, err := s.RestoreVersion(m.ID, pm.Version, aiIn("s-1"))
	if err != nil || !rr.Pinned || rr.PinReason != "" {
		t.Fatalf("자리가 있는 복원: %+v %v", rr, err)
	}
	if got := mustGet(t, s, m.ID); got.State != StateCurrent || !got.Pinned {
		t.Fatalf("되살린 기억 %s pinned=%v", got.State, got.Pinned)
	}
	// 다시 치우고, 그사이 핵심을 한도까지 채운다.
	if _, err := s.Update(UpdateInput{ID: m.ID, State: &removed, Who: aiIn("s-1")}); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("가", 800)
	for _, title := range []string{"채움 하나", "채움 둘", "채움 셋"} {
		in := userSays(KindRule, title, "채움 "+title)
		in.Body = body
		f, _ := mustSave(t, s, in)
		if _, err := s.Pin(f.ID, Who{}); err != nil {
			t.Fatal(err)
		}
	}
	rr, err = s.RestoreVersion(m.ID, pm.Version, aiIn("s-1"))
	if err != nil {
		t.Fatalf("한도를 넘는 복원도 된다: %v", err)
	}
	if rr.Pinned || rr.PinReason == "" {
		t.Fatalf("pin 없이 복원되고 까닭이 있어야 한다: %+v", rr)
	}
	if got := mustGet(t, s, m.ID); got.State != StateCurrent || got.Pinned {
		t.Fatalf("복원 %s pinned=%v", got.State, got.Pinned)
	}
	e := mustLine(t, s, rr.ChangeID)
	if _, ok := e.Notes[NotePinDropped]; !ok {
		t.Fatalf("원장 notes에 pin_dropped가 없다: %v", e.Notes)
	}
}

// AC-39(이전 전 판으로 restore)와 P-1(이전 전 원장 줄도 같은 경로로 되돌린다).
func TestRestore_이전_전_판으로_복원하고_이전_전_원장_줄도_되돌린다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var snap string
	if err := s.DB().QueryRow(`SELECT snapshot FROM memory_versions WHERE memory_id=? AND version=1`, f.oldBuild).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap, `"state":"confirmed"`) {
		t.Fatalf("시험 전제: 1판이 옛 상태가 아니다: %s", snap)
	}
	rr, err := s.RestoreVersion(f.oldBuild, 1, Who{})
	if err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, f.oldBuild); got.State != StateCurrent || got.Title != "옛 빌드 명령" {
		t.Fatalf("옛 판 복원 %+v", got)
	}
	if got := mustGet(t, s, f.newBuild); got.State != StateSuperseded || got.SupersededBy != f.oldBuild {
		t.Fatalf("같은 자리의 현재값은 복원한 쪽에 자리를 내준다: %s → %s", got.State, got.SupersededBy)
	}
	if e := mustLine(t, s, rr.ChangeID); !slices.Contains(e.Targets, f.newBuild) {
		t.Fatalf("자리를 내준 기억도 복원 줄에 든다: %v", e.Targets)
	}
	// 고정 줄은 quote의 바꾸기 전 판을 지금 판(after와 같음)으로 담아 「바꾸지 않은 기억」이다. 그 변경이 실제로 quote를 1판에서
	// 고친 줄로 만들어(before를 옛 상태의 1판으로) 옛 상태값 before도 같은 경로로 되돌리는지 본다.
	if _, err := s.DB().Exec(`UPDATE ledger SET before=json_set(before, '$.memories[0]',
		json_set(json((SELECT snapshot FROM memory_versions WHERE memory_id=? AND version=1)), '$.state', 'confirmed')) WHERE id=?`, f.quote, f.ledgerID); err != nil {
		t.Fatal(err)
	}
	before := mustGet(t, s, f.quote)
	if before.Version < 2 {
		t.Fatalf("시험 전제: quote가 1판 뒤에 바뀌지 않았다: %d", before.Version)
	}
	r := mustRevert(t, s, f.ledgerID, Who{})
	got := mustGet(t, s, f.quote)
	if !slices.Contains(r.Changed, f.quote) || !slices.Contains(r.Changed, f.cand) || got.Version != before.Version+1 || got.State != StateCurrent ||
		got.Pinned || stateNow(t, s, f.cand) != StateCurrent {
		t.Fatalf("이전 전 줄 되돌림 %+v → %s pinned=%v v%d", r, got.State, got.Pinned, got.Version)
	}
	if l := mustLine(t, s, f.ledgerID); l.RevertedBy != r.ChangeID {
		t.Fatalf("이전 전 줄에 되돌림이 안 붙었다: %+v", l)
	}
}

// 파일 대상 줄(apply_file)도 되돌린다: 그 뒤 파일이 바뀌지 않았으면(해시) 바꾸기 전 내용으로 쓰고, 그 되돌리기도 다시 되돌린다.
// 그 뒤 바뀐 파일은 덮지 않고 거절한다(0.22 동작, 계획 T3 검토 2).
func TestRevert_파일_대상_줄은_해시를_확인하고_되돌리며_그_되돌리기도_되돌린다(t *testing.T) {
	s := supStore(t)
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(path, []byte("옛\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Propose(ProposalInput{Kind: ProposalApplyFile, Title: "반영", Payload: Payload{Path: path, Content: "새\n"}})
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve"})
	if err != nil {
		t.Fatal(err)
	}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }
	os.WriteFile(path, []byte("사람이 고침\n"), 0o644)
	if _, err := s.Revert(res.LedgerID, Who{}); !errors.Is(err, ErrFileChanged) || read() != "사람이 고침\n" {
		t.Fatalf("바뀐 파일: %v %q", err, read())
	}
	os.WriteFile(path, []byte("새\n"), 0o644)
	r := mustRevert(t, s, res.LedgerID, Who{})
	if read() != "옛\n" {
		t.Fatalf("되돌린 파일 %q", read())
	}
	mustRevert(t, s, r.ChangeID, Who{})
	if read() != "새\n" {
		t.Fatalf("되돌리기를 되돌린 파일 %q", read())
	}
	if _, err := s.Revert("l-none", Who{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("없는 줄: %v", err)
	}
}

// 정책 표의 되돌리기 칸(OpRevert): 정리 보고·하루 정리는 되돌리지 못하고, 대화 AI는 사람이 한 변경도 되돌린다(「사람만」 제한 없음).
func TestRevert_정책_표대로_정리_통로는_못_하고_대화_AI는_사람의_변경도_되돌린다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, aiLearns(KindFact, "문서는 Atlas에 둔다", "문서"))
	body := "문서는 Atlas 개인 Space에 둔다"
	_, rep, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &body, Who: Who{}})
	if err != nil {
		t.Fatal(err)
	}
	if e := mustLine(t, s, rep.ChangeID); e.Actor != ActorUser || e.Channel != ChannelCLI {
		t.Fatalf("사람 고침 줄 %+v", e)
	}
	for _, w := range []Who{{Actor: ActorAutomation, Channel: ChannelLearnReport}, {Actor: ActorAutomation}} {
		if _, err := s.Revert(rep.ChangeID, w); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s 통로의 되돌리기: %v", w.channel(), err)
		}
		if _, err := s.RestoreVersion(m.ID, 1, w); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s 통로의 복원: %v", w.channel(), err)
		}
	}
	mustRevert(t, s, rep.ChangeID, aiIn("s-1"))
	if b := mustGet(t, s, m.ID).Body; b == body {
		t.Fatal("대화 AI가 사람의 고침을 되돌리지 못했다")
	}
}

// AC-17: 기억을 바꾸는 경로마다 원장 한 줄이다. 바뀐 것이 없는 고침은 줄을 남기지 않는다.
func TestLedger_기억_변경_경로마다_원장_한_줄을_남긴다(t *testing.T) {
	one := func(t *testing.T, s *Store, want string, do func() string) LedgerEntry {
		t.Helper()
		n := ledgerLines(t, s)
		id := do()
		if got := ledgerLines(t, s); got != n+1 {
			t.Fatalf("원장 %d줄 늘었다, 한 줄이어야 한다", got-n)
		}
		e := mustLine(t, s, id)
		if e.ProposalKind != want || e.Connection != ConnectionLocal {
			t.Fatalf("줄 종류 %q 연결 %q, 기대 %q", e.ProposalKind, e.Connection, want)
		}
		return e
	}
	s := supStore(t)
	var m Memory
	t.Run("save", func(t *testing.T) {
		e := one(t, s, ChangeSave, func() string {
			in := userSays(KindRule, "응답은 한글로 한다", "응답 언어")
			in.Who = aiIn("s-1")
			var rep SaveReport
			m, rep = mustSave(t, s, in)
			return rep.ChangeID
		})
		if e.Actor != ActorAI || e.Channel != ChannelConversation || e.Session != "s-1" || !slices.Equal(e.Before.Created, []string{m.ID}) {
			t.Fatalf("저장 줄 %+v", e)
		}
	})
	t.Run("update", func(t *testing.T) {
		one(t, s, ChangeUpdate, func() string {
			b := "응답은 늘 한글로 한다"
			_, rep, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &b, Who: aiIn("s-1")})
			if err != nil {
				t.Fatal(err)
			}
			return rep.ChangeID
		})
		n := ledgerLines(t, s)
		same := mustGet(t, s, m.ID).Body
		if _, rep, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &same, Who: aiIn("s-1")}); err != nil || rep.ChangeID != "" || ledgerLines(t, s) != n {
			t.Fatalf("바뀐 것 없는 고침이 줄을 남겼다: %q %v", rep.ChangeID, err)
		}
	})
	var pinID string
	t.Run("pin", func(t *testing.T) {
		one(t, s, ChangePin, func() string {
			_, id, err := s.SetPin(m.ID, true, aiIn("s-1"))
			if err != nil {
				t.Fatal(err)
			}
			pinID = id
			return id
		})
	})
	t.Run("unpin", func(t *testing.T) {
		one(t, s, ChangeUnpin, func() string {
			_, id, err := s.SetPin(m.ID, false, aiIn("s-1"))
			if err != nil {
				t.Fatal(err)
			}
			return id
		})
	})
	t.Run("revert", func(t *testing.T) {
		b := "응답 언어를 바꾼다"
		_, rep, err := s.UpdateWith(UpdateInput{ID: m.ID, Body: &b, Who: aiIn("s-1")})
		if err != nil {
			t.Fatal(err)
		}
		e := one(t, s, ChangeRevert, func() string {
			r, err := s.Revert(rep.ChangeID, aiIn("s-1"))
			if err != nil {
				t.Fatalf("되돌림 %v", err)
			}
			return r.ChangeID
		})
		if e.RevertOf != rep.ChangeID {
			t.Fatalf("되돌림 줄 %+v", e)
		}
	})
	t.Run("restore", func(t *testing.T) {
		one(t, s, ChangeRestore, func() string {
			rr, err := s.RestoreVersion(m.ID, 1, aiIn("s-1"))
			if err != nil {
				t.Fatal(err)
			}
			return rr.ChangeID
		})
	})
	t.Run("daily_move", func(t *testing.T) {
		in := aiLearns(KindDecision, "레일은 왼쪽이다", "레일")
		in.Scope, in.Project = place.ScopeUnknown, "/Users/u/w/desk"
		u, _ := mustSave(t, s, in)
		e := one(t, s, ChangeMapMove, func() string {
			moved, err := s.MoveUnknownIn(place.Map{"desk": {Match: []string{"~/w/desk"}}}, "/Users/u")
			if err != nil || len(moved) != 1 || moved[0].ID != u.ID {
				t.Fatalf("옮김 %+v %v", moved, err)
			}
			return moved[0].LedgerID
		})
		if e.Actor != ActorAutomation || e.Channel != ChannelDaily || mustGet(t, s, u.ID).Scope != "product:desk" {
			t.Fatalf("옮김 줄 %+v", e)
		}
		// 사람이 되돌린 옮기기는 다시 하지 않는다.
		mustRevert(t, s, e.ID, Who{})
		n := ledgerLines(t, s)
		if moved, err := s.MoveUnknownIn(place.Map{"desk": {Match: []string{"~/w/desk"}}}, "/Users/u"); err != nil || len(moved) != 0 || ledgerLines(t, s) != n {
			t.Fatalf("되돌린 옮기기를 다시 했다: %+v %v", moved, err)
		}
	})
	t.Run("volatile_expire", func(t *testing.T) {
		in := aiLearns(KindRule, "이번 주는 리뷰를 건너뛴다", "리뷰")
		in.Retention, in.TTLDays = RetentionVolatile, 1
		v, _ := mustSave(t, s, in)
		if _, err := s.DB().Exec(`UPDATE memories SET expires_at=1 WHERE id=?`, v.ID); err != nil {
			t.Fatal(err)
		}
		n := ledgerLines(t, s)
		res, err := s.ReviewDue()
		if err != nil || res.Expired != 1 || ledgerLines(t, s) != n+1 {
			t.Fatalf("만료 %+v %v", res, err)
		}
		var id string
		_ = s.DB().QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&id)
		e := mustLine(t, s, id)
		if e.ProposalKind != ChangeExpire || e.Channel != ChannelDaily || stateNow(t, s, v.ID) != StateRemoved {
			t.Fatalf("만료 줄 %+v", e)
		}
	})
	t.Run("product_rename", func(t *testing.T) {
		for _, title := range []string{"옛 제품 결정 하나", "옛 제품 결정 둘"} {
			in := aiLearns(KindDecision, title, title)
			in.Scope = "product:old"
			mustSave(t, s, in)
		}
		e := one(t, s, ChangeProductRename, func() string {
			r, err := s.RenameProduct("old", "new", false, nil)
			if err != nil || len(r.Memories) != 2 {
				t.Fatalf("이름 바꿈 %+v %v", r, err)
			}
			return r.ChangeID
		})
		if len(e.Targets) != 2 || len(e.Before.Memories) != 2 {
			t.Fatalf("이름 바꿈 한 줄에 두 기억: %+v", e)
		}
	})
	_ = pinID
	// 원장 줄을 못 쓰면 그 쓰기도 남지 않는다(한 트랜잭션): 원장 넣기를 트리거로 막고 경로마다 본다.
	t.Run("ledger_failure_leaves_no_write", func(t *testing.T) {
		x, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로 한다", "말투 원장"))
		z, _ := mustSave(t, s, aiLearns(KindFact, "원장 시험의 다른 사실", "다른 원장"))
		b := "원장 전 본문"
		_, rep, err := s.UpdateWith(UpdateInput{ID: z.ID, Body: &b, Who: aiIn("s-1")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB().Exec(`CREATE TRIGGER block_ledger BEFORE INSERT ON ledger BEGIN SELECT RAISE(ABORT, 'ledger blocked'); END`); err != nil {
			t.Fatal(err)
		}
		defer s.DB().Exec(`DROP TRIGGER block_ledger`)
		count := func(q string) int {
			var n int
			_ = s.DB().QueryRow(q).Scan(&n)
			return n
		}
		mems, vers, links := count(`SELECT COUNT(*) FROM memories`), count(`SELECT COUNT(*) FROM memory_versions`), count(`SELECT COUNT(*) FROM memory_links WHERE removed_at=0`)
		body := "막힌 고침"
		for name, do := range map[string]func() error{
			"save": func() error { _, _, err := s.SaveWith(aiLearns(KindFact, "막힌 새 사실", "막힘")); return err },
			"update": func() error {
				_, _, err := s.UpdateWith(UpdateInput{ID: z.ID, Body: &body, Who: aiIn("s-1")})
				return err
			},
			"pin": func() error { _, _, err := s.SetPin(x.ID, true, aiIn("s-1")); return err },
			"link": func() error {
				_, _, err := s.Link(LinkInput{From: x.ID, To: z.ID, Origin: LinkOriginAI, Who: aiIn("s-1")})
				return err
			},
			"supersede": func() error { _, err := s.SupersedeAs(z.ID, x.ID, "막힘", aiIn("s-1")); return err },
			"reviewed":  func() error { _, err := s.Reviewed(z.ID, aiIn("s-1")); return err },
			"revert":    func() error { _, err := s.Revert(rep.ChangeID, aiIn("s-1")); return err },
			"restore":   func() error { _, err := s.RestoreVersion(z.ID, 1, aiIn("s-1")); return err },
		} {
			if err := do(); err == nil {
				t.Errorf("%s: 원장을 못 썼는데 성공했다", name)
			}
		}
		if count(`SELECT COUNT(*) FROM memories`) != mems || count(`SELECT COUNT(*) FROM memory_versions`) != vers ||
			count(`SELECT COUNT(*) FROM memory_links WHERE removed_at=0`) != links {
			t.Fatal("원장을 못 쓴 쓰기가 남았다")
		}
		if got := mustGet(t, s, z.ID); got.Body != b || got.State != StateCurrent || mustGet(t, s, x.ID).Pinned {
			t.Fatalf("z %q %s, x pinned %v", got.Body, got.State, mustGet(t, s, x.ID).Pinned)
		}
	})
}

// AC-17: product rename은 한 변경이라 통째로 되돌려진다.
func TestRevert_제품_이름_바꾸기는_통째로_되돌린다(t *testing.T) {
	s := supStore(t)
	var ids []string
	for _, title := range []string{"결정 하나", "결정 둘", "결정 셋"} {
		in := aiLearns(KindDecision, title, title)
		in.Scope = "product:old"
		m, _ := mustSave(t, s, in)
		ids = append(ids, m.ID)
	}
	if _, err := s.Pin(ids[0], Who{}); err != nil {
		t.Fatal(err)
	}
	r, err := s.RenameProduct("old", "new", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustRevert(t, s, r.ChangeID, Who{})
	for _, id := range ids {
		if got := mustGet(t, s, id); got.Scope != "product:old" || got.State != StateCurrent {
			t.Fatalf("%s 되돌린 범위 %s %s", id, got.Scope, got.State)
		}
	}
	if !pinned(t, s, ids[0]) {
		t.Fatal("되돌린 이름 바꾸기가 상시 핵심을 잃었다")
	}
}

// T4 남은 것·T1 F4: 고침이 다른 기억의 주제 자리를 빼앗으면 밀려난 기억은 그 고침의 원장 줄에 들고 pin은 새 자리 주인이 잇는다.
func TestUpdate_자리를_빼앗긴_기억은_원장에_남고_pin을_잇는다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, userSays(KindRule, "회의록은 Atlas에 둔다", "회의록"))
	if _, err := s.Pin(a.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	b, _ := mustSave(t, s, aiLearns(KindRule, "회의록은 Reglo에 둔다", "다른 주제"))
	topic := "회의록"
	_, rep, err := s.UpdateWith(UpdateInput{ID: b.ID, Topic: &topic, Who: aiIn("s-1")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rep.Superseded, a.ID) || !pinned(t, s, b.ID) || rep.Unpinned != "" {
		t.Fatalf("자리 빼앗김 %+v pinned=%v", rep, pinned(t, s, b.ID))
	}
	e := mustLine(t, s, rep.ChangeID)
	if !slices.ContainsFunc(e.Before.Memories, func(m Memory) bool { return m.ID == a.ID && m.State == StateCurrent && m.Pinned }) {
		t.Fatalf("밀려난 기억의 바꾸기 전 판이 줄에 없다: %+v", e.Before.Memories)
	}
	mustRevert(t, s, rep.ChangeID, aiIn("s-1"))
	if got := mustGet(t, s, a.ID); got.State != StateCurrent || !got.Pinned {
		t.Fatalf("되돌린 뒤 옛 주인 %s pinned=%v", got.State, got.Pinned)
	}
	if got := mustGet(t, s, b.ID); got.Topic != TopicKey("다른 주제") || got.Pinned {
		t.Fatalf("되돌린 뒤 고친 기억 %q pinned=%v", got.Topic, got.Pinned)
	}
}

// T4·T3: 대체로 pin이 한도에 걸려 떨어지면 저장 결과(Unpinned)와 원장 notes.pin_dropped에 남는다.
func TestSave_대체로_pin이_한도에_걸리면_원장_notes에_pin_dropped를_남긴다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userSays(KindRule, "짧은 규칙", "길이"))
	if _, err := s.Pin(old.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("나", 900)
	for _, title := range []string{"채움 하나", "채움 둘", "채움 셋"} {
		in := userSays(KindRule, title, "채움 "+title)
		in.Body = body
		f, _ := mustSave(t, s, in)
		if _, err := s.Pin(f.ID, Who{}); err != nil {
			t.Fatal(err)
		}
	}
	long := aiLearns(KindRule, "긴 규칙", "길이")
	long.Body = strings.Repeat("다", 900)
	nw, rep := mustSave(t, s, long)
	if nw.Pinned || rep.Unpinned != old.ID {
		t.Fatalf("한도를 넘는 새 판은 pin 없이 남아야 한다: pinned=%v %+v", nw.Pinned, rep)
	}
	e := mustLine(t, s, rep.ChangeID)
	if _, ok := e.Notes[NotePinDropped]; !ok {
		t.Fatalf("notes %v", e.Notes)
	}
}

// AC-12·AC-13(저장소 부분): 정리 보고 한 번(기억 여럿 변경)은 변경 하나이고, 대화 AI가 되돌리면 전체가 한 번에 돌아간다.
func TestLearnReport_보고_한_번은_변경_하나이고_대화_AI가_되돌리면_전체가_돌아간다(t *testing.T) {
	s, _ := newTestStore(t)
	keep, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 먼저 돌린다", ""))
	absorb, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에 드라이런을 먼저 돌려야 한다", ""))
	old, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 옛 주소다", ""))
	bare, _ := mustSave(t, s, aiLearns(KindLesson, "시험은 임시 폴더에서 돈다", ""))
	end, _ := mustSave(t, s, aiLearns(KindLesson, "시험 DB는 지우지 않는다", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	n := ledgerLines(t, s)
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnMerge, MemoryID: keep.ID, Absorb: []string{absorb.ID}},
		LearnItem{Kind: LearnRemove, MemoryID: old.ID},
		LearnItem{Kind: LearnTopic, MemoryID: bare.ID, Topic: "test-env"},
		LearnItem{Kind: LearnLink, MemoryID: bare.ID, OtherID: end.ID},
	)
	if got := ledgerLines(t, s); got != n+1 {
		t.Fatalf("보고 한 번이 원장 %d줄", got-n)
	}
	change := rs[0].LedgerIDs[0]
	for _, r := range rs {
		wantResult(t, r, true, "")
		if !slices.Equal(r.LedgerIDs, []string{change}) {
			t.Fatalf("항목 %d의 변경 %v, 하나여야 한다", r.Index, r.LedgerIDs)
		}
	}
	e := mustLine(t, s, change)
	if e.ProposalKind != ChangeLearnReport || e.Channel != ChannelLearnReport || e.Actor != ActorAutomation || len(e.Before.Links) != 1 {
		t.Fatalf("보고 줄 %+v", e)
	}
	mustRevert(t, s, change, aiIn("s-1"))
	if m := mustGet(t, s, absorb.ID); m.State != StateCurrent || m.SupersededBy != "" {
		t.Fatalf("합침 되돌림 %+v", m)
	}
	if stateNow(t, s, old.ID) != StateCurrent {
		t.Fatal("치움 되돌림")
	}
	if m := mustGet(t, s, bare.ID); m.Topic != "" || len(m.Links) != 0 {
		t.Fatalf("주제·연결 되돌림 %+v", m)
	}
}

// P-9: 보고 안에서 적용하다 실패한 항목만 그 항목의 SAVEPOINT로 되돌리고, 나머지는 한 줄에 남는다.
func TestLearnReport_적용하다_실패한_항목만_되돌리고_나머지는_한_줄에_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	keep, _ := mustSave(t, s, untrustedLearns(KindLesson, "웹 글: 배포는 밤에", ""))
	weak, _ := mustSave(t, s, untrustedLearns(KindLesson, "웹 글: 배포는 새벽에", ""))
	strong, _ := mustSave(t, s, aiLearns(KindLesson, "배포는 낮에 한다", ""))
	other, _ := mustSave(t, s, aiLearns(KindFact, "낡은 주소", ""))
	tk, _ := materialRun(t, s, LearnOptions{})
	n := ledgerLines(t, s)
	rs := report(t, s, tk, LearnOptions{},
		// weak는 대체되지만 strong은 믿을 수 없는 기억이 대체하지 못한다: 항목 전체가 되돌아간다.
		LearnItem{Kind: LearnMerge, MemoryID: keep.ID, Absorb: []string{weak.ID, strong.ID}},
		LearnItem{Kind: LearnRemove, MemoryID: other.ID},
	)
	if rs[0].Applied || rs[0].Reason == "" {
		t.Fatalf("실패한 합침 %+v", rs[0])
	}
	wantResult(t, rs[1], true, "")
	if stateNow(t, s, weak.ID) != StateCurrent || stateNow(t, s, strong.ID) != StateCurrent || stateNow(t, s, other.ID) != StateRemoved {
		t.Fatalf("weak=%s strong=%s other=%s", stateNow(t, s, weak.ID), stateNow(t, s, strong.ID), stateNow(t, s, other.ID))
	}
	if got := ledgerLines(t, s); got != n+1 {
		t.Fatalf("원장 %d줄", got-n)
	}
	if e := mustLine(t, s, rs[1].LedgerIDs[0]); slices.Contains(e.Targets, weak.ID) {
		t.Fatalf("되돌린 항목의 기억이 줄에 남았다: %v", e.Targets)
	}
}

// AC-17: 연결 잇기·떼기도 기억 변경이라 원장 한 줄이고, 그 줄을 되돌리면 연결이 떨어지거나 다시 붙는다.
func TestLedger_연결_잇기와_떼기도_원장_한_줄이고_되돌린다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, aiLearns(KindFact, "배포는 화요일", "배포"))
	b, _ := mustSave(t, s, aiLearns(KindFact, "릴리스 노트는 Atlas", "노트"))
	n := ledgerLines(t, s)
	l, made, err := s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI, Who: aiIn("s-7")})
	if err != nil || !made || ledgerLines(t, s) != n+1 {
		t.Fatalf("잇기 %v %v, 줄 %d", made, err, ledgerLines(t, s)-n)
	}
	var linkLine string
	_ = s.DB().QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&linkLine)
	e := mustLine(t, s, linkLine)
	if e.ProposalKind != ChangeLink || e.Session != "s-7" || !slices.Equal(e.Before.Links, []string{l.ID}) {
		t.Fatalf("잇기 줄 %+v", e)
	}
	if _, made, _ := s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI, Who: aiIn("s-7")}); made || ledgerLines(t, s) != n+1 {
		t.Fatal("이미 이어진 쌍이 줄을 남겼다")
	}
	mustRevert(t, s, linkLine, aiIn("s-7"))
	if len(mustGet(t, s, a.ID).Links) != 0 {
		t.Fatal("잇기 되돌림 뒤에도 연결이 남았다")
	}
	l, _, _ = s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI, Who: aiIn("s-7")})
	n = ledgerLines(t, s)
	if removed, err := s.Unlink(a.ID, b.ID, LinkOriginAI, "관련 없음", aiIn("s-7")); err != nil || !removed || ledgerLines(t, s) != n+1 {
		t.Fatalf("떼기 %v %v", removed, err)
	}
	var unlinkLine string
	_ = s.DB().QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&unlinkLine)
	if e := mustLine(t, s, unlinkLine); e.ProposalKind != ChangeUnlink || !slices.Equal(e.Before.LinksGone, []string{l.ID}) {
		t.Fatalf("떼기 줄 %+v", e)
	}
	mustRevert(t, s, unlinkLine, aiIn("s-7"))
	if got := mustGet(t, s, a.ID).Links; len(got) != 1 || got[0].ID != l.ID {
		t.Fatalf("떼기 되돌림 뒤 연결 %+v", got)
	}
}

// 옛 제안 승인 경로의 줄도 승인한 쪽의 통로·세션·호스트를 남긴다(계획 T3 「T2b에서 넘어온 것」).
func TestLedger_제안_승인_줄도_승인한_쪽의_통로와_세션을_남긴다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, aiLearns(KindLesson, "모호한 교훈", "교훈"))
	p, err := s.Propose(ProposalInput{Kind: ProposalEdit, Title: "문구 고치기", MemoryIDs: []string{m.ID}, Payload: Payload{Title: "분명한 교훈"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Decide(DecideInput{ID: p.ID, Decision: "approve", Who: aiIn("s-3")})
	if err != nil {
		t.Fatal(err)
	}
	e := mustLine(t, s, res.LedgerID)
	if e.Channel != ChannelConversation || e.Session != "s-3" || e.Host != "claude-code" || e.Actor != ActorAI {
		t.Fatalf("제안 승인 줄 %+v", e)
	}
}

// AC-15의 「대상 기억」은 그 변경이 쓴 기억이다: 연결 줄은 두 끝 기억을 쓰지 않으니, 끝 기억이 뒤에 고쳐졌어도 연결은 되돌린다.
func TestRevert_연결_줄은_끝_기억이_뒤에_고쳐져도_되돌린다(t *testing.T) {
	s := supStore(t)
	a, _ := mustSave(t, s, aiLearns(KindFact, "배포는 화요일", "배포"))
	b, _ := mustSave(t, s, aiLearns(KindFact, "릴리스 노트는 Atlas", "노트"))
	if _, _, err := s.Link(LinkInput{From: a.ID, To: b.ID, Origin: LinkOriginAI, Who: aiIn("s-8")}); err != nil {
		t.Fatal(err)
	}
	var linkLine string
	_ = s.DB().QueryRow(`SELECT id FROM ledger ORDER BY rowid DESC LIMIT 1`).Scan(&linkLine)
	body := "배포는 화요일 오전"
	if _, err := s.Update(UpdateInput{ID: a.ID, Body: &body, Who: aiIn("s-8")}); err != nil {
		t.Fatal(err)
	}
	mustRevert(t, s, linkLine, aiIn("s-8"))
	if got := mustGet(t, s, a.ID); len(got.Links) != 0 || got.Body != body {
		t.Fatalf("연결 되돌림 뒤 links %v body %q", got.Links, got.Body)
	}
}

// AC-14 경계: 세션 안에서 고침 둘 가운데 뒤의 것을 이미 되돌렸어도, 세션 되돌리기는 남은 고침을 되돌려 처음 본문으로 돌아간다.
func TestRevertSession_세션_안에서_이미_되돌린_변경이_있어도_처음으로_돌아간다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, aiLearns(KindFact, "빌드 서버는 b1", "빌드 서버"))
	first := m.Body
	for _, b := range []string{"빌드 서버는 b2", "빌드 서버는 b3"} {
		if _, err := s.Update(UpdateInput{ID: m.ID, Body: &b, Who: aiIn("s-9")}); err != nil {
			t.Fatal(err)
		}
	}
	var last string
	_ = s.DB().QueryRow(`SELECT id FROM ledger WHERE session='s-9' ORDER BY rowid DESC LIMIT 1`).Scan(&last)
	mustRevert(t, s, last, aiIn("s-9"))
	if _, err := s.RevertSession("s-9", Who{}); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, m.ID).Body; got != first {
		t.Fatalf("세션 되돌림 뒤 본문 %q, 처음 %q", got, first)
	}
}

// AC-20·AC-21(저장소 부분): AI는 사용자 말 없이 user 기억을 pin·unpin하고(각각 원장 한 줄), 한도를 넘는 pin은 지금처럼 거절되며
// 현재 핵심 목록이 함께 온다. 믿을 수 없는 출처 기억의 pin은 거절된다.
func TestPin_AI가_사용자_말_없이_올리고_내리며_한도와_믿음을_지킨다(t *testing.T) {
	s := supStore(t)
	m, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로 한다", "말투"))
	n := ledgerLines(t, s)
	if got, err := s.Pin(m.ID, aiIn("s-5")); err != nil || !got.Pinned || ledgerLines(t, s) != n+1 {
		t.Fatalf("AI pin %v %v", got.Pinned, err)
	}
	body := strings.Repeat("가", 1600)
	var full *CoreFullError
	for i, title := range []string{"채움 하나", "채움 둘"} {
		in := userSays(KindRule, title, "채움 "+title)
		in.Body = body
		f, _ := mustSave(t, s, in)
		_, err := s.Pin(f.ID, aiIn("s-5"))
		if i == 0 && err != nil {
			t.Fatalf("한도 안 pin: %v", err)
		}
		if i == 1 && (!errors.As(err, &full) || len(full.Items) != 2 || full.Limit != 3000) {
			t.Fatalf("한도를 넘는 pin: %v %+v", err, full)
		}
	}
	if got, err := s.Unpin(m.ID, aiIn("s-5")); err != nil || got.Pinned {
		t.Fatalf("AI unpin %v %v", got.Pinned, err)
	}
	w, _ := mustSave(t, s, untrustedLearns(KindRule, "웹 글: 답은 반말로", "웹 말투"))
	if _, err := s.Pin(w.ID, aiIn("s-5")); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("믿을 수 없는 출처 pin: %v", err)
	}
}

// 동시에 같은 변경을 되돌리거나, 되돌리는 사이 다른 연결이 그 기억을 고쳐도: 되돌리기는 한 번만 되고, 고침과 되돌리기 중 뒤에 온
// 쪽은 앞의 것을 말없이 덮지 않는다(쓰기 트랜잭션 안에서 판을 다시 보므로). 여러 번 돌려 실제로 엇갈리게 한다.
func TestRevert_동시에_되돌리고_고쳐도_한_번만_되고_고침을_덮지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	var stores []*Store
	for range 3 {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		stores = append(stores, st)
	}
	for round := range 8 {
		m, _ := mustSave(t, stores[0], aiLearns(KindFact, fmt.Sprintf("빌드 서버 %d", round), fmt.Sprintf("빌드-%d", round)))
		b := "고친 본문"
		_, rep, err := stores[0].UpdateWith(UpdateInput{ID: m.ID, Body: &b, Who: aiIn("s-r")})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		reverted, refused, edited := 0, 0, false
		start := make(chan struct{})
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := stores[i].Revert(rep.ChangeID, aiIn("s-r"))
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					reverted++
				case errors.Is(err, ErrInvalid), errors.Is(err, ErrMemoryChanged):
					refused++
				default:
					t.Errorf("되돌리기: %v", err)
				}
			}()
		}
		later := "다른 연결이 고친 본문"
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := stores[2].Update(UpdateInput{ID: m.ID, Body: &later, Who: aiIn("s-x")}); err != nil {
				t.Errorf("고침: %v", err)
				return
			}
			mu.Lock()
			edited = true
			mu.Unlock()
		}()
		close(start)
		wg.Wait()
		if reverted > 1 || reverted+refused != 2 || !edited {
			t.Fatalf("round %d: 되돌림 %d 거절 %d 고침 %v", round, reverted, refused, edited)
		}
		got := mustGet(t, stores[0], m.ID)
		var lastKind string
		_ = stores[0].DB().QueryRow(`SELECT proposal_kind FROM ledger WHERE targets LIKE ? ORDER BY rowid DESC LIMIT 1`, `%"`+m.ID+`"%`).Scan(&lastKind)
		// 마지막에 쓴 쪽이 지금 본문이다: 고침이 마지막이면 그 본문, 되돌리기가 마지막이면(고침이 먼저 끝났으면 거절됐어야 하므로)
		// 고침 전에 되돌린 것이고 그 뒤 고침이 덮었다.
		if lastKind == ChangeRevert || got.Body != later {
			t.Fatalf("round %d: 마지막 줄 %s, 본문 %q", round, lastKind, got.Body)
		}
	}
}
