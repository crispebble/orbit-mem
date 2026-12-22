package host_test

// 갈무리 줄(명세 · orbit-mem 2판 12절, 계획 T5·P-12): 한 세션의 사람 요청 10번째·20번째…에만 한 줄을 붙인다. 서브에이전트에는
// 없고, 설정 nudgeInterval(저장소 메타, 기본 10, 0이면 끔)이 간격을 정한다. 요청 훅은 2,500자 안이다.
// AC-33: 같은 세션에서 같은 기억은 도구 직전과 요청 훅으로 두 번 주입되지 않는다(이벤트 로그로 확인).

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const nudgeMark = "[orbit-mem 갈무리]"

// nudged runs n requests of the session and returns the numbers (from 1) whose output has the nudge line.
func nudged(t *testing.T, a fakeAdapter, n int) []int {
	t.Helper()
	var got []int
	for i := 1; i <= n; i++ {
		r := a.recall(host.OpRecall, map[string]any{"prompt": fmt.Sprintf("배포 순서 점검 요청 %d번째다", i)})
		if strings.Contains(r.Text, nudgeMark) {
			got = append(got, i)
			if line := r.Text[strings.Index(r.Text, nudgeMark):]; utf8.RuneCountInString(strings.SplitN(line, "\n", 2)[0]) > 200 {
				t.Fatalf("갈무리 줄이 200자를 넘는다: %q", line)
			}
		}
		if r.Budget.Chars > inject.MaxHookRunes {
			t.Fatalf("요청 훅 %d자 > %d", r.Budget.Chars, inject.MaxHookRunes)
		}
	}
	return got
}

func TestAC27_갈무리_줄은_사람_요청_10번째_20번째에만_붙는다(t *testing.T) {
	e := newEnv(t)
	e.store()
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	if got := nudged(t, a, 25); fmt.Sprint(got) != "[10 20]" {
		t.Fatalf("갈무리 줄이 붙은 요청 %v, [10 20]이어야 한다", got)
	}
}

func TestAC27_서브에이전트_요청에는_갈무리_줄이_없다(t *testing.T) {
	e := newEnv(t)
	e.store()
	main := e.adapter("S1")
	started(main, host.SourceStartup)
	sub := e.adapter("S1")
	sub.agent = "ag-1"
	for i := 0; i < 12; i++ {
		if r := sub.recall(host.OpRecall, map[string]any{"prompt": fmt.Sprintf("배포 순서 점검 요청 %d번째다", i)}); strings.Contains(r.Text, nudgeMark) {
			t.Fatalf("서브에이전트 요청 %d에 갈무리 줄이 붙었다: %q", i, r.Text)
		}
	}
}

func TestAC27_nudgeInterval_0이면_끄고_다른_값이면_그_간격이다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	if s.NudgeInterval() != 10 {
		t.Fatalf("기본 간격 %d", s.NudgeInterval())
	}
	if err := s.SetNudgeInterval(0); err != nil {
		t.Fatal(err)
	}
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	if got := nudged(t, a, 12); len(got) != 0 {
		t.Fatalf("0이면 끈다: %v", got)
	}
	if err := s.SetNudgeInterval(3); err != nil {
		t.Fatal(err)
	}
	b := e.adapter("S2")
	started(b, host.SourceStartup)
	if got := nudged(t, b, 7); fmt.Sprint(got) != "[3 6]" {
		t.Fatalf("간격 3: %v", got)
	}
	if err := s.SetNudgeInterval(-1); err == nil {
		t.Fatal("음수는 거절해야 한다")
	}
}

func TestAC27_갈무리_줄이_붙어도_회상이_가득해도_요청_훅은_2500자_안이다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	for i := 0; i < 12; i++ {
		save(t, s, memory.SaveInput{Kind: memory.KindLesson, Title: fmt.Sprintf("배포 순서 점검 교훈 %d", i), Topic: fmt.Sprintf("배포 점검 %d", i), Scope: memory.ScopeGlobal,
			Body: strings.Repeat("배포 순서 점검 본문이다. ", 40)})
	}
	if err := s.SetNudgeInterval(1); err != nil { // 모든 요청이 갈무리 줄을 받는다
		t.Fatal(err)
	}
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	for i := 0; i < 5; i++ {
		r := a.recall(host.OpRecall, map[string]any{"prompt": fmt.Sprintf("배포 순서 점검 절차 %d번째", i)})
		if !strings.Contains(r.Text, nudgeMark) || r.Budget.Chars > inject.MaxHookRunes || utf8.RuneCountInString(r.Text) > inject.MaxHookRunes {
			t.Fatalf("요청 %d: 줄 %v, %d자\n%s", i, strings.Contains(r.Text, nudgeMark), r.Budget.Chars, r.Text)
		}
	}
}

// injectedIDs reads the memory ids the injection events of one session named, per event kind.
func injectedIDs(t *testing.T, s *memory.Store, session string) map[string][]string {
	t.Helper()
	evs, err := s.Events(memory.EventFilter{FromDay: "2000-01-01", ToDay: "2999-12-31"})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, ev := range evs {
		if ev.Session != session {
			continue
		}
		var d struct {
			MemoryIDs []string `json:"memoryIds"`
		}
		if json.Unmarshal(ev.Data, &d) == nil {
			out[ev.Kind] = append(out[ev.Kind], d.MemoryIDs...)
		}
	}
	return out
}

func TestAC33_같은_세션에서_같은_기억은_도구_직전과_요청_훅으로_두_번_주입되지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	toolRule := save(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "문서는 Atlas에 발행한다", Body: "로컬 md 파일을 만들지 않는다", Topic: "문서 위치",
		Scope: memory.ScopeGlobal, Tools: []string{"mcp__atlas__write_page"}})
	reqRule := save(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "릴리스 노트는 한국어로 쓴다", Body: "영어로 쓰지 않는다", Topic: "릴리스 노트 언어",
		Scope: memory.ScopeGlobal, Tools: []string{"mcp__atlas__write_page"}})
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	// 도구 직전 → 요청 훅.
	if _, err := a.do(host.OpToolContext, map[string]any{"tool": "mcp__atlas__write_page"}); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	r1 := a.recall(host.OpRecall, map[string]any{"prompt": "문서는 Atlas에 발행하나요"})
	e.svc.Wait()
	// 요청 훅 → 도구 직전.
	r2 := a.recall(host.OpRecall, map[string]any{"prompt": "릴리스 노트는 한국어로 쓰나요"})
	e.svc.Wait()
	if _, err := a.do(host.OpToolContext, map[string]any{"tool": "mcp__atlas__write_page"}); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	ids := injectedIDs(t, s, "S1")
	for _, id := range []string{toolRule.ID, reqRule.ID} {
		n := 0
		for _, kind := range []string{memory.EventInjectTool, memory.EventInjectPrompt} {
			for _, got := range ids[kind] {
				if got == id {
					n++
				}
			}
		}
		if n != 1 {
			t.Errorf("기억 %s가 도구 직전·요청 훅으로 %d번 주입됐다 (%v)\n요청1:%s\n요청2:%s", id, n, ids, r1.Text, r2.Text)
		}
	}
}

// AC-33, 요청 회상 뒤 도구 방향: 요청 훅이 먼저 넣은 기억은 이어진 도구 직전에 다시 들어가지 않는다(요청 쪽에서 한 번, 도구 쪽에서 0번).
func TestAC33_요청_회상이_먼저_넣은_기억은_이어진_도구_직전에_다시_들어가지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	rule := save(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "릴리스 노트는 한국어로 쓴다", Body: "영어로 쓰지 않는다", Topic: "릴리스 노트 언어",
		Scope: memory.ScopeGlobal, Tools: []string{"mcp__atlas__write_page"}})
	a := e.adapter("S1")
	started(a, host.SourceStartup)
	r := a.recall(host.OpRecall, map[string]any{"prompt": "릴리스 노트는 한국어로 쓰나요"})
	e.svc.Wait()
	if !strings.Contains(r.Text, rule.ID) {
		t.Fatalf("준비가 어긋났다: 요청 회상이 기억을 넣지 않았다:\n%s", r.Text)
	}
	if _, err := a.do(host.OpToolContext, map[string]any{"tool": "mcp__atlas__write_page"}); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	ids := injectedIDs(t, s, "S1")
	count := func(kind string) (n int) {
		for _, id := range ids[kind] {
			if id == rule.ID {
				n++
			}
		}
		return
	}
	if count(memory.EventInjectPrompt) != 1 || count(memory.EventInjectTool) != 0 {
		t.Fatalf("요청 %d번, 도구 %d번 (%v)", count(memory.EventInjectPrompt), count(memory.EventInjectTool), ids)
	}
}
