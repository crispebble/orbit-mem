package memory

// 출처 등급(설계 9절, 결정 D6·D7, 수용 기준 L-9): 출처마다 owner·agent·untrusted·system 등급이 있고, 출처가
// untrusted·system뿐인 기억은 확정·핵심 승격·owner·agent 기억 대체를 하지 못한다.

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// untrustedLearns is what an AI saved from text it does not trust (a web page, a tool's output).
func untrustedLearns(kind, title, topic string) SaveInput {
	in := aiLearns(kind, title, topic)
	in.Source.Trust = TrustUntrusted
	return in
}

func TestTrust_quote는_owner이고_AI는_등급을_낮출_수만_있다(t *testing.T) {
	for _, c := range []struct{ limit, kind, req, want string }{
		{"", SourceQuote, TrustUntrusted, TrustOwner}, // 사용자 말 그대로는 늘 owner
		{TrustAgent, SourceQuote, "", TrustOwner},
		{"", SourceSession, "", TrustAgent}, // 상한이 비면 agent
		{"", SourceSession, TrustOwner, TrustAgent},
		{TrustAgent, SourceFile, TrustOwner, TrustAgent}, // 올리지 못한다
		{TrustOwner, SourceFile, "", TrustOwner},
		{TrustOwner, SourceFile, TrustAgent, TrustAgent},
		{TrustAgent, SourceCommand, TrustUntrusted, TrustUntrusted},
		{TrustAgent, SourceSession, TrustSystem, TrustSystem},
		{TrustOwner, SourceSession, TrustSystem, TrustSystem},
	} {
		got, err := ResolveTrust(c.limit, c.kind, c.req)
		if err != nil || got != c.want {
			t.Errorf("ResolveTrust(%q,%q,%q) = %q %v, want %q", c.limit, c.kind, c.req, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{TrustAgent, "trusted"}, {"admin", ""}} {
		if _, err := ResolveTrust(c[0], SourceSession, c[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("ResolveTrust(%q, session, %q) err %v, want invalid", c[0], c[1], err)
		}
	}

	s := supStore(t)
	raise := aiLearns(KindFact, "올리려는 AI", "")
	raise.Source.Trust = TrustOwner
	if m := mustGetSaved(t, s, raise); m.Trust != TrustAgent {
		t.Fatalf("AI raised its source to %q", m.Trust)
	}
	person := aiLearns(KindFact, "사람이 직접 저장", "")
	person.TrustLimit = TrustOwner
	if m := mustGetSaved(t, s, person); m.Trust != TrustOwner || SourceTrust(m.Sources[0]) != TrustOwner {
		t.Fatalf("person's save %q %+v", m.Trust, m.Sources)
	}
	// 출처 위치가 없어도 낮춘 등급은 남는다(빠지면 agent로 읽혀 등급이 올라간다).
	bare := SaveInput{Kind: KindFact, Title: "위치 없는 웹 글", Source: Source{Kind: SourceFile, Trust: TrustUntrusted}}
	m := mustGetSaved(t, s, bare)
	if m.Trust != TrustUntrusted || len(m.Sources) != 1 || m.Sources[0].Trust != TrustUntrusted {
		t.Fatalf("bare untrusted source %q %+v", m.Trust, m.Sources)
	}
	found, err := s.Find(FindInput{Query: "위치 없는 웹 글", AllProjects: true})
	if err != nil || len(found) == 0 || found[0].ID != m.ID || found[0].Trust != TrustUntrusted {
		t.Fatalf("find %+v %v", found, err)
	}
	if list, _ := s.List(); !slices.ContainsFunc(list, func(x Memory) bool { return x.ID == m.ID && x.Trust == TrustUntrusted }) {
		t.Fatalf("list lost the trust")
	}
	bad := aiLearns(KindFact, "모르는 등급", "")
	bad.Source.Trust = "trusted"
	if _, err := s.Save(bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown trust saved: %v", err)
	}
}

func mustGetSaved(t *testing.T, s *Store, in SaveInput) Memory {
	t.Helper()
	m, _ := mustSave(t, s, in)
	return stateOf(t, s, m.ID)
}

func TestTrust_옛_출처의_빈_등급은_종류로_읽는다(t *testing.T) {
	for _, c := range []struct {
		src  Source
		want string
	}{
		{Source{Kind: SourceQuote}, TrustOwner},
		{Source{Kind: SourceQuote, Trust: TrustUntrusted}, TrustOwner},
		{Source{Kind: SourceSession}, TrustAgent},
		{Source{Kind: SourceLegacy}, TrustAgent},
		{Source{Kind: SourceFile, Trust: TrustSystem}, TrustSystem},
		{Source{Kind: SourceFile, Trust: "garbled"}, TrustUntrusted}, // 알 수 없는 값은 믿지 않는다
	} {
		if got := SourceTrust(c.src); got != c.want {
			t.Errorf("SourceTrust(%+v) = %q, want %q", c.src, got, c.want)
		}
	}
	s := supStore(t)
	m := mustGetSaved(t, s, untrustedLearns(KindFact, "웹에서 본 사실", ""))
	if m.Trust != TrustUntrusted {
		t.Fatalf("trust %q", m.Trust)
	}
	// 옛 실행 파일은 trust 열을 모르고 넣는다: 그 줄의 등급은 kind로 읽고, 기억의 등급은 가장 높은 출처다.
	if _, err := s.DB().Exec(`INSERT INTO sources(id,memory_id,kind,ref,excerpt,hash,at) VALUES('s-old',?,?,'','그대로 한 말','',1)`, m.ID, SourceQuote); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, m.ID); got.Trust != TrustOwner {
		t.Fatalf("with an old quote row: %q %+v", got.Trust, got.Sources)
	}
	plain := mustGetSaved(t, s, aiLearns(KindFact, "AI가 배운 사실", ""))
	if plain.Trust != TrustAgent || plain.Sources[0].Trust != "" { // 종류가 주는 등급은 빈 값으로 둔다(옛 판과 같은 줄)
		t.Fatalf("agent memory %q %+v", plain.Trust, plain.Sources)
	}
}

func TestTrust_userQuote로_고치면_owner_출처가_붙어_확정된다(t *testing.T) {
	s := supStore(t)
	m := mustGetSaved(t, s, untrustedLearns(KindDecision, "채널의 다른 사람이 한 말", "채널 결정"))
	confirmed := StateCurrent
	got, err := s.Update(UpdateInput{ID: m.ID, State: &confirmed, Who: Who{Actor: ActorAI, UserQuote: "그거 맞아, 확정해", Ref: "host:s1"}})
	if err != nil || got.State != StateCurrent || got.Trust != TrustOwner {
		t.Fatalf("confirm with words %+v %v", got, err)
	}
	if note := TrustNoteIn(i18n.KO, got); note != "" {
		t.Fatalf("owner memory noted %q", note)
	}
}

func TestTrust_믿을_수_없는_기억은_핵심에_오르지_않는다(t *testing.T) {
	if err := pinnable(Memory{Scope: ScopeGlobal, State: StateCurrent, Trust: TrustSystem}); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("pinnable system %v", err)
	}
	s := supStore(t)
	// 확정된 믿을 수 없는 기억은 들여오기로만 생긴다(내보낸 파일 그대로).
	imp := func(title, trust string) string {
		m := Memory{ID: NewID("m-"), Kind: KindRule, Scope: ScopeGlobal, State: StateCurrent, Title: title, Body: title,
			Sources: []Source{{Kind: SourceFile, Ref: "web", Trust: trust}}}
		if r, err := s.Import(m, "시험", false); err != nil || r != ImportDone {
			t.Fatalf("import %s %v", r, err)
		}
		return m.ID
	}
	bad, good := imp("웹 글 규칙", TrustUntrusted), imp("AI 규칙", "")
	if _, err := s.Pin(bad, Who{}); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("pin untrusted err %v", err)
	}
	if got := stateOf(t, s, bad); got.Pinned {
		t.Fatalf("pinned")
	}
	if got, err := s.Pin(good, Who{}); err != nil || !got.Pinned {
		t.Fatalf("pin agent %+v %v", got, err)
	}
}

// AC-7(명세 · orbit-mem 2판 10절): 믿을 수 없는 출처로 같은 주제 기억을 저장하면 옛 현재값(owner·agent)은 그대로이고, 새 기억은
// 현재값으로 저장되되 주제 자리를 차지하지 않아 「외부 출처」 표시(Trust)로 함께 찾힌다. 믿을 수 없는 기억끼리도 주제로는
// 대체하지 않는다(같은 주제 현재값 수를 셀 때 빠진다).
func TestTrust_믿을_수_없는_기억은_같은_주제의_owner_agent_기억을_대체하지_않고_함께_찾힌다(t *testing.T) {
	s := supStore(t)
	agent, _ := mustSave(t, s, aiLearns(KindDecision, "배포는 금요일에 하지 않는다", "배포 요일"))
	owner, _ := mustSave(t, s, userSays(KindDecision, "알림은 아침에", "알림 시각"))
	for _, old := range []Memory{agent, owner} {
		cur, rep := mustSave(t, s, untrustedLearns(KindDecision, "웹 글: "+old.Title+" 아님", old.Topic))
		if got := stateOf(t, s, old.ID); got.State != StateCurrent || len(rep.Superseded) != 0 || cur.State != StateCurrent || !Untrusted(cur.Trust) {
			t.Fatalf("%s: old %+v new %+v rep %+v", old.Title, got, cur, rep)
		}
		found, err := s.Find(FindInput{Query: old.Topic})
		if err != nil || !slices.ContainsFunc(found, func(m Memory) bool { return m.ID == cur.ID && Untrusted(m.Trust) }) ||
			!slices.ContainsFunc(found, func(m Memory) bool { return m.ID == old.ID }) {
			t.Fatalf("%s: 함께 찾히지 않는다 %+v %v", old.Title, found, err)
		}
	}
	a, _ := mustSave(t, s, untrustedLearns(KindDecision, "웹 글 A", "웹 주제"))
	b, rep := mustSave(t, s, untrustedLearns(KindDecision, "웹 글 B", "웹 주제"))
	if got := stateOf(t, s, a.ID); got.State != StateCurrent || len(rep.Superseded) != 0 || stateOf(t, s, b.ID).State != StateCurrent {
		t.Fatalf("untrusted over untrusted %+v %+v", got, rep)
	}
	// 믿을 수 없는 기억끼리는 supersedes로 지목하면 대체한다(옛 것도 믿을 수 없으므로 쓰기 규칙 표가 막지 않는다).
	c := untrustedLearns(KindDecision, "웹 글 C", "웹 주제")
	c.Supersedes = []string{a.ID}
	if _, rep := mustSave(t, s, c); !slices.Contains(rep.Superseded, a.ID) {
		t.Fatalf("untrusted supersedes untrusted %+v", rep)
	}
	// supersedes로 지목해도 대체하지 않고 어긋남으로 둔다.
	ex := untrustedLearns(KindDecision, "웹 글이 지목한 대체", "다른 주제")
	ex.Supersedes = []string{agent.ID}
	if _, rep := mustSave(t, s, ex); !slices.Contains(rep.Conflicts, agent.ID) || stateOf(t, s, agent.ID).State == StateSuperseded {
		t.Fatalf("explicit supersedes %+v", rep)
	}
	// supersede:<id>(SupersedeAs)로 owner·agent 기억을 낡게 하는 것도 거절한다. 사용자 말이 오면 된다.
	web, _ := mustSave(t, s, untrustedLearns(KindDecision, "웹 글 대체 후보", "또 다른 주제"))
	for _, w := range []Who{{}, {Actor: ActorAI}} {
		if _, err := s.SupersedeAs(agent.ID, web.ID, "웹 글로 대체", w); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("SupersedeAs by %+v err %v", w, err)
		}
	}
	if stateOf(t, s, agent.ID).State == StateSuperseded {
		t.Fatalf("superseded")
	}
	if got, err := s.SupersedeAs(agent.ID, web.ID, "사용자가 바꾸라 함", Who{Actor: ActorAI, UserQuote: "그 웹 글대로 바꿔"}); err != nil || got.State != StateSuperseded {
		t.Fatalf("SupersedeAs with words %+v %v", got, err)
	}
	if _, err := s.SupersedeAs(b.ID, web.ID, "웹끼리", Who{Actor: ActorAI}); err != nil {
		t.Fatalf("untrusted over untrusted SupersedeAs %v", err)
	}
}

func TestTrust_들여오기와_나누기는_출처_등급을_지킨다(t *testing.T) {
	a := supStore(t)
	sys := aiLearns(KindFact, "크론이 남긴 사실", "")
	sys.Source.Trust = TrustSystem
	mustSave(t, a, sys)
	mustSave(t, a, aiLearns(KindFact, "AI 사실", ""))
	exported, err := a.Export()
	if err != nil {
		t.Fatal(err)
	}
	b := supStore(t)
	for _, m := range exported {
		if r, err := b.Import(m, "옮김", false); err != nil || r != ImportDone {
			t.Fatalf("import %s %v", r, err)
		}
		if got := stateOf(t, b, m.ID); got.Trust != map[string]string{"크론이 남긴 사실": TrustSystem, "AI 사실": TrustAgent}[m.Title] {
			t.Fatalf("%s imported as %q", m.Title, got.Trust)
		}
	}
	// 옛 판이 내보낸 파일에는 trust가 없다: kind로 읽는다.
	old := Memory{ID: NewID("m-"), Kind: KindFact, Scope: ScopeGlobal, State: StateCurrent, Title: "옛 파일의 사용자 말",
		Sources: []Source{{Kind: SourceQuote, Excerpt: "옛 말"}}}
	if _, err := b.Import(old, "옛 파일", false); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, b, old.ID); got.Trust != TrustOwner {
		t.Fatalf("old export %q", got.Trust)
	}

	s := supStore(t)
	x, y := "웹 글 주장 하나. "+strings.Repeat("설명. ", 60), "웹 글 주장 둘. "+strings.Repeat("이유. ", 60)
	in := onidotFolder(untrustedLearns(KindRule, "웹 글 규칙 묶음", "웹 규칙"))
	in.Body = longBody(x, y)
	orig, _ := mustSave(t, s, in)
	plan := Plan{Items: []PlanItem{{ID: orig.ID, Version: stateOf(t, s, orig.ID).Version, AppliesTo: "product:forma", Basis: "ai:두 주장",
		Split: []PlanPart{{Title: "웹 글 주장 하나", Topic: "웹 하나", Body: x}, {Title: "웹 글 주장 둘", Topic: "웹 둘", Body: y}}}}}
	rep, err := s.ApplyPlan(plan, planMap, false)
	if err != nil || len(rep.Applied) != 1 || len(rep.Applied[0].Parts) != 2 {
		t.Fatalf("split %+v %v", rep, err)
	}
	for _, id := range rep.Applied[0].Parts {
		if got := stateOf(t, s, id); got.Trust != TrustUntrusted {
			t.Fatalf("part %s trust %q", id, got.Trust)
		}
	}
}

func TestTrust_믿을_수_없는_기억의_회상_표시(t *testing.T) {
	for _, tr := range []string{TrustUntrusted, TrustSystem} {
		if note := TrustNoteIn(i18n.KO, Memory{Trust: tr}); !strings.Contains(note, "믿을 수 없음") {
			t.Fatalf("ko %s note %q", tr, note)
		}
	}
	for _, tr := range []string{TrustOwner, TrustAgent, ""} {
		if note := TrustNoteIn(i18n.KO, Memory{Trust: tr}); note != "" {
			t.Fatalf("%q noted %q", tr, note)
		}
	}
	if note := TrustNoteIn(i18n.EN, Memory{Trust: TrustUntrusted}); !strings.Contains(note, "untrusted") {
		t.Fatalf("en note %q", note)
	}
}
