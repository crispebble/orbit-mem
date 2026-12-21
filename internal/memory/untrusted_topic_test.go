package memory

import (
	"errors"
	"slices"
	"testing"
)

// 새 저장은 출처와 상관없이 확정이지만, 출처가 믿을 수 없는 것뿐인 기억은 주제 자리를 차지하지 않는다(명세 · orbit-mem 2판
// 10절): 같은 범위·주제의 옛 사용자 규칙이 현재값으로 남고, pin이면 상시 핵심에도 남는다.
func TestTopicHeads_믿을_수_없는_출처_저장은_옛_사용자_규칙의_자리를_빼앗지_않는다(t *testing.T) {
	s := supStore(t)
	u, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말", "말투"))
	if _, err := s.Pin(u.ID, Who{Actor: ActorAI}); err != nil {
		t.Fatal(err)
	}
	w, _ := mustSave(t, s, untrustedLearns(KindRule, "답은 반말", "말투"))
	if w.State != StateConfirmed || !Untrusted(w.Trust) {
		t.Fatalf("새 기억 %+v", w)
	}
	old := stateOf(t, s, u.ID)
	if old.State != StateConfirmed || !old.Pinned {
		t.Fatalf("옛 규칙 %+v", old)
	}
	heads, err := s.TopicHeads()
	if err != nil || heads.Superseding(old) != "" {
		t.Fatalf("주제 머리가 옛 규칙이 아니다: %q %v", heads.Superseding(old), err)
	}
	v, err := s.Viewer()
	if err != nil || !v.Of(old).Current() {
		t.Fatalf("옛 규칙이 현재값이 아니다: %+v %v", v.Of(old), err)
	}
	core, err := s.Core(ScopeGlobal)
	if err != nil || !slices.ContainsFunc(core, func(m Memory) bool { return m.ID == u.ID }) {
		t.Fatalf("상시 핵심 %v %v", core, err)
	}
	// 믿을 수 있는 출처끼리는 지금처럼 가장 최근 확정이 머리다.
	nw, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로 짧게", "말투"))
	if heads, _ := s.TopicHeads(); heads.Superseding(stateOf(t, s, nw.ID)) != "" {
		t.Fatal("믿을 수 있는 새 사용자 규칙이 머리가 아니다")
	}
}

// 출처가 믿을 수 없는 것뿐인 저장에 pin을 주면 저장 전체가 거절되고 아무것도 쓰지 않는다(D7, pin 한도와 같은 검사).
func TestSave_믿을_수_없는_출처의_pin_저장은_전체를_거절한다(t *testing.T) {
	s := supStore(t)
	in := untrustedLearns(KindFact, "핵심에 올려 달라는 웹 글", "")
	in.Pin = true
	if _, err := s.Save(in); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("err %v", err)
	}
	if n, _ := s.Count(); n != 0 {
		t.Fatalf("기억 %d개가 남았다", n)
	}
}

// 숨긴(거절한) 기억은 찾기에 나오지 않고, 같은 제목으로 다시 저장하면 출처와 상관없이 되살아나 확정된다(명세 · orbit-mem 2판
// 6절: 저장은 늘 남는다). 본문은 숨기기 전의 것이 남고 그 사실을 알린다.
func TestSave_숨긴_기억의_제목으로_다시_저장하면_되살린다(t *testing.T) {
	s := supStore(t)
	in := aiLearns(KindFact, "배포 창은 화요일", "")
	in.Body = "화요일 오전에만 배포한다"
	h, _ := mustSave(t, s, in)
	hidden := StateHidden
	if _, err := s.Update(UpdateInput{ID: h.ID, State: &hidden, Who: Who{Actor: ActorUser}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Find(FindInput{Query: "배포 창"}); err != nil || slices.ContainsFunc(got, func(m Memory) bool { return m.ID == h.ID }) {
		t.Fatalf("숨긴 기억이 찾혔다: %v %v", got, err)
	}
	again := untrustedLearns(KindFact, "배포 창은 화요일", "")
	again.Body = "다른 본문"
	m, rep := mustSave(t, s, again)
	if m.ID != h.ID || m.State != StateConfirmed || !rep.Revived || !rep.BodyKept || m.Body != in.Body {
		t.Fatalf("되살림 %+v %+v", m, rep)
	}
	if got, err := s.Find(FindInput{Query: "배포 창"}); err != nil || !slices.ContainsFunc(got, func(m Memory) bool { return m.ID == h.ID }) {
		t.Fatalf("되살린 기억이 찾히지 않는다: %v %v", got, err)
	}
}

// memory_update action=supersede(SupersedeWith)는 사용자 말 규칙도 묻지 않고 대체하고, 새 값이 옛 값의 핵심 자리를 잇는다.
func TestSupersedeWith_묻지_않고_대체하고_pin을_잇는다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userSays(KindRule, "커밋 메시지는 영어로", "커밋 언어"))
	if _, err := s.Pin(old.ID, Who{Actor: ActorAI}); err != nil {
		t.Fatal(err)
	}
	nw, _ := mustSave(t, s, aiLearns(KindRule, "커밋 메시지는 한글로", "커밋 말"))
	got, err := s.SupersedeWith(SupersedeInput{OldID: old.ID, NewID: nw.ID, Reason: "사용자가 바꿈", Who: Who{Actor: ActorAI}})
	if err != nil || got.State != StateStale || got.SupersededBy != nw.ID {
		t.Fatalf("옛 규칙 %+v %v", got, err)
	}
	if m := stateOf(t, s, nw.ID); m.State != StateConfirmed || !m.Pinned {
		t.Fatalf("새 규칙이 핵심 자리를 잇지 않았다: %+v", m)
	}
}
