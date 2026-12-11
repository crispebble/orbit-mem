package host_test

// 배우는 정리의 지시(T8): 첫 사람 요청에만, 때이고 켜져 있고 정리 에이전트를 싣는 플러그인의 훅일 때만, 잠금과 함께 붙는다.
// 정리 에이전트 자신에게는 기억을 넣지 않고, 주입 사건에는 에이전트 종류가 남는다.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
)

var ticketRe = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

// makeDue gives the DB five human sessions that started two hours ago: the cleanup is due.
func makeDue(t *testing.T, s *memory.Store) {
	t.Helper()
	at := time.Now().Add(-2 * time.Hour).UnixMilli()
	for _, id := range []string{"old-1", "old-2", "old-3", "old-4", "old-5"} {
		if err := s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "host-x", Session: id, Prompt: "요청 " + id, At: at}); err != nil {
			t.Fatal(err)
		}
	}
}

func liveRuns(t *testing.T, s *memory.Store) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM learn_runs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// started runs the session start of a main session, as the hook does before the first request.
func started(a fakeAdapter, source string) {
	a.t.Helper()
	a.recall(host.OpContext, map[string]any{"audience": "main", "source": source})
}

func instructionOf(t *testing.T, r host.Recall) string {
	t.Helper()
	i := strings.LastIndex(r.Text, "\n")
	line := r.Text[i+1:]
	if !strings.Contains(line, "orbit-mem:cleanup") || ticketRe.FindString(line) == "" {
		return ""
	}
	return line
}

func TestRecall_지시는_첫_사람_요청에만_붙고_표와_잠금을_잡는다_표로_허용_훅이_통과한다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	makeDue(t, s)
	a := e.adapter("S1")
	a.opts.CleanupAgent = true
	started(a, host.SourceStartup)
	if got := liveRuns(t, s); got != 0 {
		t.Fatalf("세션 시작은 잠금을 잡지 않는다: %d", got)
	}
	r := a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘"})
	line := instructionOf(t, r)
	if line == "" {
		t.Fatalf("첫 요청에 지시가 없다: %q", r.Text)
	}
	if strings.Contains(line, "\n") || r.Budget.Chars != len([]rune(r.Text)) || r.Budget.Chars > inject.MaxHookRunes {
		t.Fatalf("한 줄이고 글자 수가 맞고 한도 안이어야 한다: %d %q", r.Budget.Chars, r.Text)
	}
	ticket := ticketRe.FindString(line)
	if liveRuns(t, s) != 1 || !s.LearnTicketValid(ticket) {
		t.Fatal("잠금이 잡히고 그 표가 살아 있어야 한다")
	}
	// 허용 훅: 이 줄을 위임 글로 받은 정리 에이전트 호출은 허용된다(T3).
	out, err := a.do(host.OpGate, map[string]any{"agentKind": host.CleanupAgentKind, "task": line})
	if err != nil || out.(host.Gate).Allow != true {
		t.Fatalf("지시의 줄로 허용이 나지 않는다: %+v %v", out, err)
	}
	// 표 원문은 DB 어디에도 남지 않는다(해시뿐).
	for _, f := range []string{e.db, e.db + "-wal", e.db + "-shm"} {
		if b, rerr := os.ReadFile(f); rerr == nil && strings.Contains(string(b), ticket) {
			t.Fatalf("표 원문이 %s에 남았다", filepath.Base(f))
		}
	}
	// 둘째 요청에는 붙지 않는다.
	if r2 := a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 다시 정리해 줘"}); instructionOf(t, r2) != "" {
		t.Fatalf("둘째 요청에 지시가 붙었다: %q", r2.Text)
	}
}

func TestRecall_지시가_붙지_않는_경우들은_잠금도_잡지_않는다(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env, s *memory.Store, a *fakeAdapter)
	}{
		{"플러그인이_정리_에이전트를_싣지_않는_훅_또는_Codex", func(e *env, s *memory.Store, a *fakeAdapter) { a.opts.CleanupAgent = false }},
		{"autoLearn_끔", func(e *env, s *memory.Store, a *fakeAdapter) { e.cfg.AutoLearn = false }},
		{"때가_아님", func(e *env, s *memory.Store, a *fakeAdapter) {
			if _, err := s.DB().Exec(`DELETE FROM activity WHERE session LIKE 'old-%'`); err != nil {
				t.Fatal(err)
			}
		}},
		{"서브에이전트의_요청", func(e *env, s *memory.Store, a *fakeAdapter) { a.agent = "ag-1" }},
		{"세션_시작을_놓친_세션", func(e *env, s *memory.Store, a *fakeAdapter) { a.session = "no-start" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			s := e.store()
			makeDue(t, s)
			a := e.adapter("S1")
			a.opts.CleanupAgent = true
			c.setup(e, s, &a)
			if c.name != "세션_시작을_놓친_세션" {
				started(e.adapter("S1"), host.SourceStartup)
			}
			r := a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘"})
			if instructionOf(t, r) != "" || strings.Contains(r.Text, "orbit-mem:cleanup") {
				t.Fatalf("지시가 붙었다: %q", r.Text)
			}
			if n := liveRuns(t, s); n != 0 {
				t.Fatalf("잠금이 잡혔다: %d", n)
			}
		})
	}
}

func TestRecall_압축_재개_뒤_첫_요청에는_붙지_않는다_요청_수는_회상_뒤에_올라간다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	a := e.adapter("S1")
	a.opts.CleanupAgent = true
	started(a, host.SourceStartup)
	a.recall(host.OpRecall, map[string]any{"prompt": "첫 요청이다"}) // 때가 아니라 지시 없음. 요청 수가 1이 된다
	if n, found, _ := s.SessionPromptCount("host-x", "S1"); !found || n != 1 {
		t.Fatalf("첫 요청 뒤 요청 수: %d %v", n, found)
	}
	makeDue(t, s) // 이제 때다
	// 압축: reset 뒤 새 문맥, 그리고 첫 요청이 아닌 둘째 요청.
	if _, err := a.do(host.OpReset, nil); err != nil {
		t.Fatal(err)
	}
	started(a, host.SourceCompact)
	if r := a.recall(host.OpRecall, map[string]any{"prompt": "압축 뒤 요청이다"}); instructionOf(t, r) != "" {
		t.Fatalf("압축 뒤 첫 요청에 붙었다: %q", r.Text)
	}
	// 재개: 같은 세션을 다시 연다.
	started(a, host.SourceResume)
	if r := a.recall(host.OpRecall, map[string]any{"prompt": "재개 뒤 요청이다"}); instructionOf(t, r) != "" {
		t.Fatalf("재개 뒤 첫 요청에 붙었다: %q", r.Text)
	}
	if n := liveRuns(t, s); n != 0 {
		t.Fatalf("잠금이 잡혔다: %d", n)
	}
	// 대조: 같은 DB의 새 세션의 첫 요청에는 붙는다.
	b := e.adapter("S2")
	b.opts.CleanupAgent = true
	started(b, host.SourceStartup)
	if instructionOf(t, b.recall(host.OpRecall, map[string]any{"prompt": "새 세션 첫 요청이다"})) == "" {
		t.Fatal("새 세션 첫 요청에는 붙어야 한다")
	}
}

func TestRecall_회상이_꺼져도_지시는_붙고_회상_몫은_그_줄만큼_줄어든다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	makeDue(t, s)
	e.cfg.Recall, e.cfg.Inject = "off", "off"
	a := e.adapter("S1")
	a.opts.CleanupAgent = true
	started(a, host.SourceStartup)
	r := a.recall(host.OpRecall, map[string]any{"prompt": "배포 순서를 정리해 줘"})
	if instructionOf(t, r) == "" || strings.Count(r.Text, "\n") != 0 {
		t.Fatalf("회상이 꺼져도 지시 한 줄만 나온다: %q", r.Text)
	}
}

func TestRecall_첫_요청이_아닌_요청과_지시도_알림도_없는_첫_요청은_옛_글자_그대로다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	rule := save(t, s, memory.SaveInput{Kind: memory.KindFact, Title: "금요일 배포 금지", Body: "주말 장애", Scope: memory.ScopeGlobal})
	a := e.adapter("S1") // CleanupAgent 꺼짐: 지시가 없다
	started(a, host.SourceStartup)
	plain := a.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나"})
	b := e.adapter("S2")
	b.opts.CleanupAgent = true // 켜져 있어도 때가 아니면 같은 글이다
	started(b, host.SourceStartup)
	same := b.recall(host.OpRecall, map[string]any{"prompt": "금요일 배포 금지 맞나"})
	if plain.Text != same.Text || !strings.Contains(plain.Text, rule.ID) {
		t.Fatalf("때가 아니면 지시 옵션이 글을 바꾸지 않는다:\n%q\n%q", plain.Text, same.Text)
	}
}

func TestContext_정리_에이전트에게는_서브에이전트_시작도_도구_직전도_기억을_넣지_않는다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	pin(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "답은 존댓말", Body: "반말 금지", Scope: memory.ScopeGlobal})
	for _, kind := range []string{host.CleanupAgentKind, "  Orbit-Mem:Cleanup "} {
		a := e.adapter("S1")
		a.agent = "ag-c"
		r := a.recall(host.OpContext, map[string]any{"audience": "subagent", "agentKind": kind})
		if r.Skipped != host.SkippedCleanup || r.Text != "" {
			t.Fatalf("%q: 서브에이전트 시작에 문맥이 나왔다: %+v", kind, r)
		}
		tr := a.recall(host.OpToolContext, map[string]any{"tool": "Bash", "toolInput": "git push", "agentType": kind})
		if tr.Skipped != host.SkippedCleanup || tr.Text != "" {
			t.Fatalf("%q: 도구 직전에 문맥이 나왔다: %+v", kind, tr)
		}
	}
	for _, ev := range events(t, s) {
		if strings.HasPrefix(ev.Kind, "inject.") {
			t.Fatalf("정리 에이전트에게는 주입 사건도 없다: %s@%s", ev.Kind, ev.Session)
		}
	}
}

func TestContext_주입_사건에_에이전트_종류가_남고_서브에이전트_키는_부모_세션_접두로_구별된다(t *testing.T) {
	e := newEnv(t)
	s := e.store()
	pin(t, s, memory.SaveInput{Kind: memory.KindRule, Title: "답은 존댓말", Body: "반말 금지", Scope: memory.ScopeGlobal})
	m := e.adapter("S1")
	started(m, host.SourceStartup)
	w := e.adapter("S1")
	w.agent = "ag-1"
	if r := w.recall(host.OpContext, map[string]any{"audience": "subagent", "agentKind": "worker"}); r.Text == "" {
		t.Fatal("일꾼 서브에이전트에는 상시 핵심이 간다")
	}
	if r := w.recall(host.OpToolContext, map[string]any{"tool": "Bash", "toolInput": "git push", "agentType": "worker"}); r.Skipped != "" {
		t.Fatalf("일꾼의 도구 직전은 건너뛰지 않는다: %+v", r)
	}
	got := map[string]string{} // 사건 종류 → 세션 키 / 에이전트 종류
	for _, ev := range events(t, s) {
		if !strings.HasPrefix(ev.Kind, "inject.") {
			continue
		}
		got[ev.Kind] = ev.Session + "|" + string(ev.Data)
	}
	sub := got[memory.EventInjectSubagent]
	if !strings.HasPrefix(sub, "S1/ag-1|") || !strings.Contains(sub, `"agentType":"worker"`) {
		t.Fatalf("서브에이전트 시작 사건: %q", sub)
	}
	if main := got[memory.EventInjectSessionStart]; strings.Contains(main, "agentType") {
		t.Fatalf("메인 세션 사건에는 에이전트 종류가 없다: %q", main)
	}
	// 정리 재료가 쓰는 접두 비교: 「S1」과 「S1/ag-1」은 한 세션으로 모이고 「S10」은 아니다.
	for key, want := range map[string]bool{"S1": true, "S1/ag-1": true, "S10": false, "S10/ag-1": false} {
		var n int
		if err := s.DB().QueryRow(`SELECT (? = 'S1' OR substr(?,1,length('S1')+1) = 'S1/')`, key, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != want {
			t.Fatalf("%s의 접두 비교: %d", key, n)
		}
	}
}
