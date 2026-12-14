package memory

// 사용자 말 규칙·결정을 낡게 하는 고침(action stale), 적용 대상(appliesTo, 범위)을 옮기는 고침, 지우기(Forget)도 본문 고침과 같은
// 대화 확인을 거친다(명세 U-9·U-10, 계획 ORBIT-96 T2). 대기는 바꾸려는 변경 전체의 해시를 지녀, 다른 변경을 물은 대기로는 이
// 변경이 지나가지 않는다. 사람·사람 통로와, 사용자 말 사실·교훈은 지금처럼 묻지 않는다.

import (
	"errors"
	"slices"
	"testing"
)

const moveScope = "project:x"

// aiSays is an AI writer carrying the user's words, from the host session confirmSession.
func aiSays(words string) Who { return Who{Actor: ActorAI, UserQuote: words} }

// staleOf asks to put id out of date as an AI with words.
func staleOf(id, words string) UpdateInput {
	st := StateStale
	return UpdateInput{ID: id, State: &st, Action: "stale", Reason: "이제 안 씀", Who: aiSays(words), HostSession: confirmSession}
}

// moveOf asks to move id to scope as an AI with words.
func moveOf(id, scope, words string) UpdateInput {
	return UpdateInput{ID: id, Scope: &scope, Who: aiSays(words), HostSession: confirmSession}
}

// confirmedChangeLines are the ledger lines of changes to old the user confirmed in the conversation (not automatic).
func confirmedChangeLines(t *testing.T, s *Store, old, kind string) []LedgerEntry {
	t.Helper()
	var out []LedgerEntry
	for _, e := range mustLedger(t, s) {
		if e.ProposalKind == kind && slices.Equal(e.Targets, []string{old}) && !s.isAuto(e) {
			out = append(out, e)
		}
	}
	return out
}

// U-9: AI가 사용자 말 규칙을 낡게 하면 묻고 바꾸지 않는다. 물기 전 말은 확인이 아니고, 물은 뒤의 확인이면 낡고 원장에 남는다.
func TestConfirm_AI가_사용자_말_규칙을_낡게_하면_확인한_뒤에만_낡고_원장에_남는다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		u := staleOf(rule.ID, "그 규칙 이제 안 써")
		_, err := s.Update(u)
		if a := needAsk(t, err, rule.ID); !slices.Contains(a.Changes, ChangeStale) || a.Title != rule.Title {
			t.Fatalf("낡음을 묻는 줄: %+v", a)
		}
		if got := stateOf(t, s, rule.ID); got.State != StateConfirmed || got.Version != rule.Version {
			t.Fatalf("묻는 낡음이 썼다: %+v", got)
		}
		w := waitOf(t, s, rule.ID)
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
		if _, err := s.Update(u); needAsk(t, err, rule.ID).Refused != ConfirmBeforeAsk {
			t.Fatalf("물기 전 말: %v", err)
		}
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, rule.ID); got.State != StateStale {
			t.Fatalf("확인 뒤: %+v", got)
		}
		if _, ok, _ := s.ConfirmWaitOf(confirmSession, rule.ID); ok {
			t.Fatal("쓴 대기가 남았다")
		}
		if n := len(confirmedChangeLines(t, s, rule.ID, ProposalStale)); n != 1 {
			t.Fatalf("원장 줄 %d", n)
		}
	})
}

// U-9: 본문 고침의 확인 대기로 낡음이 지나가지 않는다. 범위 X를 물은 대기로 범위 Y 옮기기도 지나가지 않는다.
func TestConfirm_다른_변경을_물은_대기로는_지나가지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	body := "모든 답은 존댓말로 쓴다"
	_, err := s.Update(UpdateInput{ID: rule.ID, Body: &body, Who: aiSays("존댓말로 해 줘"), HostSession: confirmSession})
	needAsk(t, err, rule.ID)
	w := waitOf(t, s, rule.ID)
	u := staleOf(rule.ID, "응")
	u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, err := s.Update(u); needAsk(t, err, rule.ID).Refused != ConfirmOtherBody {
		t.Fatalf("본문 고침의 대기로 낡음: %v", err)
	}
	if got := stateOf(t, s, rule.ID); got.State != StateConfirmed {
		t.Fatalf("낡았다: %+v", got)
	}

	s = supStore(t)
	rule, _ = mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	_, err = s.Update(moveOf(rule.ID, "project:a", "이 저장소에서만"))
	needAsk(t, err, rule.ID)
	w = waitOf(t, s, rule.ID)
	m := moveOf(rule.ID, "project:b", "응")
	m.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, err := s.Update(m); needAsk(t, err, rule.ID).Refused != ConfirmOtherBody {
		t.Fatalf("범위 X의 대기로 범위 Y: %v", err)
	}
	if got := stateOf(t, s, rule.ID); got.Scope != rule.Scope {
		t.Fatalf("옮겼다: %+v", got)
	}
}

// U-9: AI가 사용자 말 결정의 적용 대상을 옮기면 묻고, 물은 뒤의 확인이면 옮긴다. 묻는 줄은 옮길 곳을 말한다.
func TestConfirm_AI가_사용자_말_결정의_적용_대상을_옮기면_확인한_뒤에만_옮긴다(t *testing.T) {
	eachAutoMode(t, func(t *testing.T, s *Store) {
		dec, _ := mustSave(t, s, userRuling(KindDecision, "배포는 금요일에 안 한다", "금요일에는 배포하지 않는다", "배포 요일"))
		u := moveOf(dec.ID, moveScope, "이 저장소에서만 그래")
		_, err := s.Update(u)
		if a := needAsk(t, err, dec.ID); !slices.Contains(a.Changes, ChangeScope) || a.To != moveScope {
			t.Fatalf("옮김을 묻는 줄: %+v", a)
		}
		if got := stateOf(t, s, dec.ID); got.Scope != dec.Scope || got.Version != dec.Version {
			t.Fatalf("묻는 옮김이 썼다: %+v", got)
		}
		w := waitOf(t, s, dec.ID)
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
		if _, err := s.Update(u); needAsk(t, err, dec.ID).Refused != ConfirmBeforeAsk {
			t.Fatalf("물기 전 말: %v", err)
		}
		u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
		if _, err := s.Update(u); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, dec.ID); got.Scope != moveScope {
			t.Fatalf("확인 뒤: %+v", got)
		}
	})
}

// 한 호출이 본문과 적용 대상을 함께 바꾸면 둘을 섞은 하나의 변경으로 묻는다: 본문만 물은 대기로는 지나가지 않고, 함께 물은 대기의
// 확인이면 둘 다 바뀐다.
func TestConfirm_본문과_적용_대상을_함께_바꾸면_하나의_변경으로_묻는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	body := "모든 답은 존댓말로 쓴다"
	_, err := s.Update(UpdateInput{ID: rule.ID, Body: &body, Who: aiSays("존댓말로 해 줘"), HostSession: confirmSession})
	needAsk(t, err, rule.ID)
	w := waitOf(t, s, rule.ID)
	both := moveOf(rule.ID, moveScope, "응")
	both.Body = &body
	both.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, err := s.Update(both); needAsk(t, err, rule.ID).Refused != ConfirmOtherBody {
		t.Fatalf("본문만 물은 대기로 본문+옮김: %v", err)
	}
	both.Confirm = nil
	_, err = s.Update(both)
	if a := needAsk(t, err, rule.ID); !slices.Contains(a.Changes, ChangeScope) || !slices.Contains(a.Changes, ChangeEdit) {
		t.Fatalf("함께 묻는 줄: %+v", a)
	}
	w = waitOf(t, s, rule.ID)
	both.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, err := s.Update(both); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, rule.ID); got.Body != body || got.Scope != moveScope {
		t.Fatalf("확인 뒤: %+v", got)
	}
}

// U-4와 같은 건너뛰기: 사용자가 아니라고 하면 그 기억을 묻던 대기를 닫고 아무것도 바꾸지 않는다. 그 뒤의 「응」은 확인이 아니다.
func TestConfirm_건너뛰면_낡음_대기가_닫혀_뒤늦은_확인이_지나가지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	u := staleOf(rule.ID, "그 규칙 이제 안 써")
	_, err := s.Update(u)
	needAsk(t, err, rule.ID)
	w := waitOf(t, s, rule.ID)
	if n, err := s.DropConfirmWaitsOf(confirmSession, rule.ID); err != nil || n != 1 {
		t.Fatalf("닫은 대기 %d: %v", n, err)
	}
	if got := stateOf(t, s, rule.ID); got.State != StateConfirmed || got.Version != rule.Version {
		t.Fatalf("건너뛰기가 바꿨다: %+v", got)
	}
	u.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	if _, err := s.Update(u); needAsk(t, err, rule.ID).Refused != ConfirmNoWait {
		t.Fatalf("닫힌 대기의 확인: %v", err)
	}
	if n, err := s.DropConfirmWaitsOf("", rule.ID); err != nil || n != 0 {
		t.Fatalf("세션 없는 건너뛰기: %d %v", n, err)
	}
}

// U-7 비목표: 사람·사람 통로는 낡게 하기·옮기기를 바로 한다. 사용자 말 사실·교훈은 지금처럼 사용자 말로 바로 바뀐다.
func TestConfirm_사람과_사용자_말_사실은_낡음과_옮김을_묻지_않는다(t *testing.T) {
	for name, who := range map[string]struct {
		w     Who
		trust string
	}{"사람": {Who{Actor: ActorUser}, ""}, "사람_통로": {aiSays("안 써"), TrustOwner}} {
		s := supStore(t)
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		u := moveOf(rule.ID, moveScope, "")
		u.Who, u.TrustLimit = who.w, who.trust
		if _, err := s.Update(u); err != nil || stateOf(t, s, rule.ID).Scope != moveScope {
			t.Fatalf("%s 옮김: %v", name, err)
		}
		st := staleOf(rule.ID, "")
		st.Who, st.TrustLimit = who.w, who.trust
		if _, err := s.Update(st); err != nil || stateOf(t, s, rule.ID).State != StateStale {
			t.Fatalf("%s 낡음: %v", name, err)
		}
	}
	s := supStore(t)
	for _, kind := range []string{KindFact, KindLesson} {
		in := userSays(kind, "상단바는 알약 "+kind, "상단바 "+kind)
		in.HostSession = confirmSession
		m, _ := mustSave(t, s, in)
		if _, err := s.Update(moveOf(m.ID, moveScope, "이 저장소에서만")); err != nil {
			t.Fatalf("%s 옮김: %v", kind, err)
		}
		if _, err := s.Update(staleOf(m.ID, "이제 아니야")); err != nil || stateOf(t, s, m.ID).State != StateStale {
			t.Fatalf("%s 낡음: %v", kind, err)
		}
	}
}

// 오래 돌던 옛 서버가 남긴 대기 행(본문 고침, claimHash)은 새 판에서도 그 고침을 확인한다: 행 모양과 키는 그대로다.
func TestConfirm_옛_모양의_본문_고침_대기는_그대로_확인된다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	title, body := "답 말투는 존댓말", "모든 답은 존댓말로 쓴다"
	asked := s.nowMs()
	if _, err := s.db.Exec(`INSERT INTO confirm_waits(session, old_id, new_hash, asked_at, expires_at) VALUES(?,?,?,?,?)`,
		confirmSession, rule.ID, claimHash(title, body), asked, asked+ConfirmWaitTTL.Milliseconds()); err != nil {
		t.Fatal(err)
	}
	u := UpdateInput{ID: rule.ID, Title: &title, Body: &body, Who: aiSays("네"), HostSession: confirmSession, Confirm: &ConfirmWords{SaidAt: asked + 1}}
	if _, err := s.Update(u); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, rule.ID); got.Body != body {
		t.Fatalf("옛 대기의 확인: %+v", got)
	}
}

// needForget checks that err asks about exactly ids, in order.
func needForget(t *testing.T, err error, ids ...string) []ConfirmAsk {
	t.Helper()
	var need *ConfirmNeededError
	if !errors.Is(err, ErrConfirmNeeded) || !errors.As(err, &need) {
		t.Fatalf("묻지 않았다: %v", err)
	}
	var got []string
	for _, a := range need.Asks {
		got = append(got, a.ID)
		if !slices.Contains(a.Changes, ChangeForget) {
			t.Fatalf("지움을 묻는 줄이 아니다: %+v", a)
		}
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("물은 id %v, 바란 것 %v", got, ids)
	}
	return need.Asks
}

func exists(t *testing.T, s *Store, id string) bool {
	t.Helper()
	_, err := s.Get(id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// U-10: 대상에 사용자 말 규칙·결정이 있는 지우기는 묻고 아무것도 지우지 않는다(여러 id 가운데 확인이 필요한 것만 알린다). 물기 전
// 말은 확인이 아니고, 물은 뒤의 확인이면 모두 지운다.
func TestForget_사용자_말_규칙이_섞이면_확인한_뒤에만_지운다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	dec, _ := mustSave(t, s, userRuling(KindDecision, "배포는 금요일에 안 한다", "금요일에는 배포하지 않는다", "배포 요일"))
	fact := userSays(KindFact, "상단바는 알약", "상단바")
	fact.HostSession = confirmSession
	f, _ := mustSave(t, s, fact)
	in := ForgetInput{IDs: []string{f.ID, rule.ID, dec.ID}, Who: aiSays("그거 다 지워"), HostSession: confirmSession}
	_, err := s.Forget(in)
	asks := needForget(t, err, rule.ID, dec.ID)
	if asks[0].Title != rule.Title {
		t.Fatalf("묻는 줄의 제목: %+v", asks[0])
	}
	for _, id := range []string{f.ID, rule.ID, dec.ID} {
		if !exists(t, s, id) {
			t.Fatalf("묻는 지우기가 %s를 지웠다", id)
		}
	}
	w := waitOf(t, s, rule.ID)
	in.Confirm = &ConfirmWords{SaidAt: w.AskedAt}
	if _, err := s.Forget(in); needForget(t, err, rule.ID, dec.ID)[0].Refused != ConfirmBeforeAsk {
		t.Fatalf("물기 전 말: %v", err)
	}
	in.Confirm = &ConfirmWords{SaidAt: w.AskedAt + 1}
	res, err := s.Forget(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Forgotten) != 3 || exists(t, s, rule.ID) || exists(t, s, dec.ID) || exists(t, s, f.ID) {
		t.Fatalf("확인 뒤: %+v", res)
	}
}

// 낡음을 물은 대기로는 지우기가 지나가지 않는다. 사람·사람 통로의 지우기와 사용자 말 사실만의 지우기는 묻지 않는다.
func TestForget_다른_변경의_대기로는_지우지_않고_사람은_묻지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	_, err := s.Update(staleOf(rule.ID, "그 규칙 이제 안 써"))
	needAsk(t, err, rule.ID)
	w := waitOf(t, s, rule.ID)
	in := ForgetInput{IDs: []string{rule.ID}, Who: aiSays("응"), HostSession: confirmSession, Confirm: &ConfirmWords{SaidAt: w.AskedAt + 1}}
	if _, err := s.Forget(in); needForget(t, err, rule.ID)[0].Refused != ConfirmOtherBody {
		t.Fatalf("낡음 대기로 지우기: %v", err)
	}
	if !exists(t, s, rule.ID) {
		t.Fatal("지웠다")
	}
	for name, in := range map[string]ForgetInput{
		"사람":    {Who: Who{Actor: ActorUser}},
		"사람_통로": {Who: aiSays("지워"), TrustLimit: TrustOwner},
	} {
		s := supStore(t)
		rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
		in.IDs = []string{rule.ID}
		if _, err := s.Forget(in); err != nil || exists(t, s, rule.ID) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	fact := userSays(KindFact, "상단바는 알약", "상단바")
	f, _ := mustSave(t, s, fact)
	if _, err := s.Forget(ForgetInput{IDs: []string{f.ID}, Who: aiSays("지워")}); err != nil || exists(t, s, f.ID) {
		t.Fatalf("사용자 말 사실: %v", err)
	}
}

// 세션을 모르는 지우기는 묻기만 하고 대기를 남기지 않는다: 확인을 실어 와도 지우지 않는다.
func TestForget_세션을_모르면_묻기만_하고_지우지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userRuling(KindRule, "답 말투는 반말", "모든 답은 반말로 쓴다", "답 말투"))
	in := ForgetInput{IDs: []string{rule.ID}, Who: aiSays("지워")}
	_, err := s.Forget(in)
	needForget(t, err, rule.ID)
	if n, _ := s.confirmWaitCount(); n != 0 {
		t.Fatalf("세션 없는 대기 %d", n)
	}
	in.Confirm = &ConfirmWords{SaidAt: s.nowMs()}
	if _, err := s.Forget(in); needForget(t, err, rule.ID)[0].Refused != ConfirmNoSession {
		t.Fatalf("세션 없는 확인: %v", err)
	}
	if !exists(t, s, rule.ID) {
		t.Fatal("지웠다")
	}
}
