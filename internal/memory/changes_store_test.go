package memory

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, _ := newTestStore(t)
	return s
}

func quoteSave(t *testing.T, s *Store, title, topic string) Memory {
	t.Helper()
	m, err := s.Save(SaveInput{Kind: KindRule, Title: title, Body: "본문 " + title, Topic: topic, Scope: ScopeGlobal,
		Source: Source{Kind: SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func editBody(t *testing.T, s *Store, id, body string, w Who) {
	t.Helper()
	if _, err := s.Update(UpdateInput{ID: id, Body: &body, Who: w, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
}

var otherSession = Who{Actor: ActorAI, Session: "B", Host: "claude"}

func TestChangesFor_표시가_없는_보는_곳은_지금부터_시작하고_표시는_뒤로_가지_않는다(t *testing.T) {
	s := openTemp(t)
	r := quoteSave(t, s, "응답은 한국어로 쓴다", "응답 언어")
	editBody(t, s, r.ID, "예전에 고친 본문", otherSession) // 표시를 만들기 전의 변경: 이 보는 곳은 처음이라 알 일이 아니다
	view, err := s.ChangesFor("claude")
	if err != nil || len(view.Lines) != 0 || view.Report != nil {
		t.Fatalf("처음 보는 곳이 옛 변경을 받았다: %+v %v", view, err)
	}
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: view.Head, Session: "A"}); err != nil {
		t.Fatal(err)
	}
	editBody(t, s, r.ID, "그 뒤에 고친 본문", otherSession)
	view, _ = s.ChangesFor("claude")
	if len(view.Lines) != 1 || view.Lines[0].Label != ChangeLabelEdit {
		t.Fatalf("그 뒤의 변경이 안 나온다: %+v", view)
	}
	// 표시는 뒤로 가지 않는다: 느린 세션 시작이 더 새 표시를 되돌리지 못한다.
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: view.Head, Session: "C"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: 1, Session: "slow"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ChangeSeenOf("claude"); got.Row != view.Head || got.Session != "C" {
		t.Fatalf("표시가 뒤로 갔다: %+v", got)
	}
	// 보는 곳마다 따로다.
	if _, ok := s.ChangeSeenOf("codex"); ok {
		t.Fatal("다른 보는 곳의 표시가 생겼다")
	}
}

func TestChangesFor_이전한_DB의_첫_보는_곳은_이전_보고와_사용자_말_대체를_받는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.db")
	f := v7DB(t, path)
	// 어긋남 쌍에서 진 쪽(조정으로 대체됨)에 사용자 말 출처를 달아 둔다: 사용자 말 기억이 대체된 조정은 첫 보는 곳의 「바뀐 것」에 나와야 한다.
	db := rawDB(t, path)
	if _, err := db.Exec(`INSERT INTO sources(id,memory_id,kind,ref,excerpt,hash,at) VALUES('src-t5',?,?, '', '사용자가 한 말', '', 1)`, f.lose, SourceQuote); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	view, err := s.ChangesFor("claude")
	if err != nil {
		t.Fatal(err)
	}
	if view.Report == nil || len(view.Report.Adjusted) == 0 {
		t.Fatalf("이전 보고가 없다: %+v", view.Report)
	}
	found := false
	for _, l := range view.Lines {
		if l.Memory == f.lose && l.Label == ChangeLabelSupersede && l.Migration {
			found = true
		}
	}
	if !found || !view.Lines[0].Migration {
		t.Fatalf("사용자 말 기억이 대체된 조정이 맨 앞에 안 나온다: %+v", view.Lines)
	}
	// 보고를 알렸다고 표시하면 다음에는 보고가 없다.
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: view.Head, Session: "A", Report: true}); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ChangesFor("claude"); again.Report != nil || len(again.Lines) != 0 {
		t.Fatalf("한 번 알린 뒤 다시 나온다: %+v", again)
	}
	// 다른 보는 곳은 자기 몫을 따로 받는다.
	if other, _ := s.ChangesFor("codex"); other.Report == nil {
		t.Fatal("다른 보는 곳의 보고가 없다")
	}
}

func TestChangesFor_비어_있던_DB의_이전은_알릴_보고가_없다(t *testing.T) {
	s := openTemp(t)
	if view, _ := s.ChangesFor("claude"); view.Report != nil {
		t.Fatalf("빈 DB의 이전 보고: %+v", view.Report)
	}
}

func TestSessionLedgerRow_묶음을_만든_때의_원장_자리를_남기고_가장_앞의_것을_쓴다(t *testing.T) {
	s := openTemp(t)
	if _, ok := s.SessionLedgerRow("claude", "S1"); ok {
		t.Fatal("표시 없는 세션")
	}
	if err := s.MarkSessionLedgerRow("claude", "S1", 7); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSessionLedgerRow("claude", "S1", 9); err != nil { // 두 훅이 겹쳐 다시 남겨도 앞의 자리다
		t.Fatal(err)
	}
	if row, ok := s.SessionLedgerRow("claude", "S1"); !ok || row != 7 {
		t.Fatalf("원장 자리 %d %v", row, ok)
	}
}

func TestNudgeInterval_기본_10이고_0은_끔이며_음수는_거절한다(t *testing.T) {
	s := openTemp(t)
	if s.NudgeInterval() != DefaultNudgeInterval || DefaultNudgeInterval != 10 {
		t.Fatalf("기본 %d", s.NudgeInterval())
	}
	for _, n := range []int{0, 3, 25} {
		if err := s.SetNudgeInterval(n); err != nil || s.NudgeInterval() != n {
			t.Fatalf("%d: %d %v", n, s.NudgeInterval(), err)
		}
	}
	if err := s.SetNudgeInterval(-1); err == nil {
		t.Fatal("음수를 받았다")
	}
	_ = s.SetMeta(metaNudgeInterval, "깨진 값")
	if s.NudgeInterval() != DefaultNudgeInterval {
		t.Fatalf("깨진 값 %d", s.NudgeInterval())
	}
}

func TestHaveUserWords_사용자_말_출처가_있는_기억만_가린다(t *testing.T) {
	s := openTemp(t)
	said := quoteSave(t, s, "사용자가 말한 규칙", "말한 것")
	ai, err := s.Save(SaveInput{Kind: KindFact, Title: "AI가 배운 사실", Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.HaveUserWords([]string{said.ID, ai.ID, "m-none"})
	if err != nil || !got[said.ID] || got[ai.ID] || got["m-none"] {
		t.Fatalf("%v %v", got, err)
	}
}

// T3·T7 검토에서 넘어온 것: 감사 목록의 변경은 「바뀐 것」과 같은 기준(PickChanges)으로 좁힌다. 사람 명령·AI 사실만 건드린
// 변경은 보이지 않는다.
func TestAudit_변경은_바뀐_것과_같은_기준으로_좁힌다(t *testing.T) {
	s := openTemp(t)
	said := quoteSave(t, s, "응답은 한국어로 쓴다", "응답 언어")
	ai, err := s.Save(SaveInput{Kind: KindFact, Title: "AI가 배운 사실", Body: "본문", Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	editBody(t, s, said.ID, "다른 세션이 고침", otherSession)
	shown := lastLedger(t, s)
	editBody(t, s, ai.ID, "AI 사실을 AI가 고침", otherSession)
	editBody(t, s, said.ID, "사람이 고침", Who{})
	au, err := s.Audit(AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(au.Changes) != 1 || au.Changes[0].LedgerID != shown {
		t.Fatalf("감사 목록 변경 %+v, %s만 있어야 한다", au.Changes, shown)
	}
	if au.Changes[0].Title != "응답은 한국어로 쓴다" {
		t.Errorf("감사 목록의 제목은 바뀐 기억의 제목이어야 한다: %q", au.Changes[0].Title)
	}
}

func lastLedger(t *testing.T, s *Store) string {
	t.Helper()
	es, err := s.Ledger(LedgerFilter{Limit: 1})
	if err != nil || len(es) == 0 {
		t.Fatal(err)
	}
	return es[0].ID
}

// T5 검토 F4: 표시는 뒤로 가지 않고 Report는 OR로 합친다. 읽고 비교한 뒤 쓰기는 한 트랜잭션이라 두 연결이 겹쳐도 같다.
func TestSetChangeSeen_Report는_합치고_두_연결이_겹쳐도_표시가_뒤로_가지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := a.SetChangeSeen("claude", ChangeSeen{Row: 5, Session: "A", Report: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.SetChangeSeen("claude", ChangeSeen{Row: 7, Session: "B"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.ChangeSeenOf("claude"); got.Row != 7 || got.Session != "B" || !got.Report {
		t.Fatalf("더 새 표시가 보고 표시를 잃었다: %+v", got)
	}
	if err := a.SetChangeSeen("claude", ChangeSeen{Row: 3, Session: "old", Report: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.ChangeSeenOf("claude"); got.Row != 7 || got.Session != "B" {
		t.Fatalf("표시가 뒤로 갔다: %+v", got)
	}
	var wg sync.WaitGroup
	for i := 1; i <= 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := a
			if i%2 == 0 {
				s = b
			}
			if err := s.SetChangeSeen("codex", ChangeSeen{Row: int64(i), Session: fmt.Sprint(i), Report: i == 13}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got, _ := a.ChangeSeenOf("codex"); got.Row != 40 || got.Session != "40" || !got.Report {
		t.Fatalf("동시 호출 뒤 %+v, 행 40·보고 표시가 남아야 한다", got)
	}
}

// T5 검토 F10: 이미 알린 변경과 내 세션의 변경은 기억을 읽기 전에 거른다. 핵심만 보는 줄은 핵심일 수 없는 기억을 읽지 않는다.
func TestMemoriesOf_알린_변경과_핵심일_수_없는_기억은_읽지_않는다(t *testing.T) {
	s := openTemp(t)
	plain := quoteSave(t, s, "그냥 규칙", "그냥")
	editBody(t, s, plain.ID, "다른 세션이 고침", otherSession)
	es, _, _ := s.ledgerAfterRow(0)
	var edit LedgerEntry
	for _, e := range es {
		if e.Session == "B" {
			edit = e
		}
	}
	if got := s.memoriesOf(es, PickOptions{}); len(got) == 0 {
		t.Fatal("기본으로는 읽는다")
	}
	for name, o := range map[string]PickOptions{"알린 변경": {Told: map[string]bool{edit.ID: true}}, "내 세션": {ExcludeSession: "B"}, "핵심만": {CoreOnly: true}} {
		if got := s.memoriesOf([]LedgerEntry{edit}, o); len(got) != 0 {
			t.Errorf("%s: 기억을 읽었다 %v", name, got)
		}
	}
}

// T5 검토 2회차 N1: 핵심에 오르는 길은 모두 요청 훅(CoreChangesSince)에 나온다. 거르는 쪽은 「핵심일 수 없음이 분명한 것」뿐이다.
func TestCoreChangesSince_이미_있는_기억이든_새_기억이든_핵심에_오르는_모든_길이_나온다(t *testing.T) {
	cases := map[string]func(t *testing.T, s *Store, p Memory) (want string){
		"같은_제목을_pin으로_다시_저장": func(t *testing.T, s *Store, p Memory) string {
			if _, err := s.Save(SaveInput{Kind: p.Kind, Title: p.Title, Body: p.Body, Topic: p.Topic, Scope: ScopeGlobal, Pin: true, Source: Source{Kind: SourceQuote, Excerpt: p.Title}, Who: otherSession}); err != nil {
				t.Fatal(err)
			}
			return p.ID
		},
		"pin_동작": func(t *testing.T, s *Store, p Memory) string {
			if _, err := s.Pin(p.ID, otherSession); err != nil {
				t.Fatal(err)
			}
			return p.ID
		},
		"핵심이_아닌_옛_기억을_pin으로_대체": func(t *testing.T, s *Store, p Memory) string {
			m, err := s.Save(SaveInput{Kind: KindRule, Title: "대체하는 핵심", Body: "본문", Topic: "다른 주제", Scope: ScopeGlobal, Pin: true, Supersedes: []string{p.ID},
				Source: Source{Kind: SourceQuote, Excerpt: "대체"}, Who: otherSession})
			if err != nil {
				t.Fatal(err)
			}
			return m.ID
		},
		"새_기억을_pin으로_저장": func(t *testing.T, s *Store, p Memory) string {
			m, err := s.Save(SaveInput{Kind: KindRule, Title: "새 핵심", Body: "본문", Topic: "새 주제", Scope: ScopeGlobal, Pin: true, Source: Source{Kind: SourceQuote, Excerpt: "새"}, Who: otherSession})
			if err != nil {
				t.Fatal(err)
			}
			return m.ID
		},
		"다른_세션의_내림을_되돌려_핵심에_올림": func(t *testing.T, s *Store, p Memory) string {
			if _, err := s.Pin(p.ID, Who{}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Unpin(p.ID, Who{Actor: ActorAI, Session: "C", Host: "claude"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RevertSession("C", otherSession); err != nil {
				t.Fatal(err)
			}
			return p.ID
		},
	}
	for name, do := range cases {
		t.Run(name, func(t *testing.T) {
			s := openTemp(t)
			p := quoteSave(t, s, "핵심이 아니던 규칙", "원래 주제") // 핵심이 아니다
			head, _ := s.LedgerHead()
			if err := s.MarkSessionLedgerRow("claude", "A", head); err != nil {
				t.Fatal(err)
			}
			want := do(t, s, p)
			lines, err := s.CoreChangesSince("claude", "A", nil)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, l := range lines {
				found = found || l.Memory == want
			}
			if !found {
				t.Fatalf("%s가 요청 훅의 핵심 변경에 없다: %+v", want, lines)
			}
		})
	}
}

// T5 검토 2회차 N2: 묶음을 바꾸는 것과 원장 자리를 바꾸는 것은 한 트랜잭션이고, 실제로 바꾼 쪽만 자리를 남긴다. 남기는 자리는
// 그 묶음을 만들 때 읽은 자리라, 만든 뒤 저장 전에 들어온 변경도 요청 훅이 알린다.
func TestReplaceSessionBundleAt_실제로_바꾼_쪽만_원장_자리를_남긴다(t *testing.T) {
	s := openTemp(t)
	core := quoteSave(t, s, "핵심 규칙", "핵심")
	if _, err := s.Pin(core.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSessionBundleAt("claude", "A", "옛 묶음", []string{core.ID, "m-gone"}, 1); err != nil {
		t.Fatal(err)
	}
	// 훅 1이 만든 묶음(원장 자리 5)이 먼저 들어간다.
	done, err := s.ReplaceSessionBundleAt("claude", "A", "새 묶음 1", []string{core.ID}, []string{"m-gone"}, 5)
	if err != nil || !done {
		t.Fatalf("첫 바꾸기 %v %v", done, err)
	}
	if row, _ := s.SessionLedgerRow("claude", "A"); row != 5 {
		t.Fatalf("자리 %d, 5여야 한다", row)
	}
	// 같은 옛 묶음을 읽은 훅 2(더 늦은 자리 9)는 바꾸지 못하고, 자리도 건드리지 않는다.
	done, err = s.ReplaceSessionBundleAt("claude", "A", "새 묶음 2", []string{core.ID}, []string{"m-gone"}, 9)
	if err != nil || done {
		t.Fatalf("둘째 바꾸기가 바꿨다고 한다: %v %v", done, err)
	}
	if row, _ := s.SessionLedgerRow("claude", "A"); row != 5 {
		t.Fatalf("바꾸지 못한 훅이 자리를 옮겼다: %d", row)
	}
	if text, _, _ := s.SessionBundle("claude", "A"); text != "새 묶음 1" {
		t.Fatalf("묶음 %q", text)
	}
	// 처음 저장도 같다: 먼저 저장된 묶음의 자리만 남는다.
	if err := s.SaveSessionBundleAt("claude", "B", "먼저", nil, 3); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSessionBundleAt("claude", "B", "나중", nil, 1); err != nil {
		t.Fatal(err)
	}
	if row, _ := s.SessionLedgerRow("claude", "B"); row != 3 {
		t.Fatalf("저장하지 못한 훅이 자리를 남겼다: %d", row)
	}
}

// T5 검토 3회차 N7: update로 주제만 핵심의 자리로 옮기면 올라온 기억이 pin을 이어받는다. 요청 훅이 밀려난 쪽과 올라온 쪽을
// 함께 알리고, 세션 시작 덩이도 같은 변경을 같은 한 변경으로 센다.
func TestCoreChangesSince_update로_주제를_핵심_자리로_옮기면_밀려난_기억과_올라온_기억을_함께_알린다(t *testing.T) {
	s := openTemp(t)
	core := quoteSave(t, s, "핵심 규칙", "핵심 주제")
	if _, err := s.Pin(core.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	other := quoteSave(t, s, "핵심이 아니던 규칙", "다른 주제")
	head, _ := s.LedgerHead()
	if err := s.MarkSessionLedgerRow("claude", "A", head); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: head, Session: "A"}); err != nil {
		t.Fatal(err)
	}
	topic := "핵심 주제"
	if _, err := s.Update(UpdateInput{ID: other.ID, Topic: &topic, Who: otherSession, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(other.ID); !got.Pinned {
		t.Skip("이 판은 주제 이동이 pin을 잇지 않는다")
	}
	lines, err := s.CoreChangesSince("claude", "A", nil)
	if err != nil {
		t.Fatal(err)
	}
	saw := map[string]bool{}
	for _, l := range lines {
		saw[l.Memory] = true
	}
	if !saw[core.ID] || !saw[other.ID] {
		t.Fatalf("밀려난 %s와 올라온 %s가 함께 나와야 한다: %+v", core.ID, other.ID, lines)
	}
	if groups := GroupChanges(lines); len(groups) != 1 {
		t.Fatalf("요청 훅은 한 변경이다: %d묶음", len(groups))
	}
	view, err := s.ChangesFor("claude")
	if err != nil {
		t.Fatal(err)
	}
	if groups := GroupChanges(view.Lines); len(groups) != 1 || groups[0].ChangeID != lines[0].ChangeID {
		t.Fatalf("세션 시작 덩이도 같은 한 변경이어야 한다: %+v", groups)
	}
}

// N8 (가): CoreOnly 읽기는 종류마다 정해져 있다. 핵심에 오를 수 있는 종류는 핵심이 아니던 기억도 읽고, 오를 수 없는 종류는
// 핵심 기억이 하나도 없는 변경에서만 읽지 않는다.
func TestMemoriesOf_핵심만_볼_때_종류마다_읽음과_안_읽음이_정해져_있다(t *testing.T) {
	s := openTemp(t)
	plain := quoteSave(t, s, "핵심이 아닌 규칙", "그냥")
	core := quoteSave(t, s, "핵심 규칙", "핵심")
	if _, err := s.Pin(core.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{ChangeSupersede: true, ChangeRestore: true, ChangeRevert: true, ChangeSave: true, ChangeLearnReport: true, ChangePin: true,
		ChangeLink: false, ChangeUnlink: false, ChangeReviewed: false, ChangeExpire: false, ChangeMapMove: false, ChangeProductRename: false,
		ChangeUpdate: false, ChangeRemove: false, ChangeUnpin: false}
	for kind, want := range read {
		e := line("l-"+kind, "B", ChannelConversation, kind, []Memory{{ID: plain.ID, State: StateCurrent}})
		got := len(s.memoriesOf([]LedgerEntry{e}, PickOptions{CoreOnly: true})) > 0
		if got != want {
			t.Errorf("%s: 읽음 %v, 기대 %v", kind, got, want)
		}
		// 핵심 기억이 한 줄에 함께 있으면 어느 종류든 읽는다(주제를 옮기면 pin을 잇는다).
		both := line("l-b-"+kind, "B", ChannelConversation, kind, []Memory{{ID: plain.ID, State: StateCurrent}, {ID: core.ID, State: StateCurrent, Pinned: true}})
		if m := s.memoriesOf([]LedgerEntry{both}, PickOptions{CoreOnly: true}); len(m) != 2 {
			t.Errorf("%s: 핵심 기억이 든 변경은 둘 다 읽어야 한다: %d", kind, len(m))
		}
	}
}
