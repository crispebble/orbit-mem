package inject

// 세션 시작 묶음은 상시 핵심과 개수 없는 찾기 안내
// 한 줄, 그리고 최근 결정의 제목 줄이다(T-3이 뺀 줄을 1-6 b6r에서 제목만 다시 넣음). 판·업데이트·호스트 기억 안내 줄은 묶음을 새로 만들 때 한 번 넣어 함께 저장한다. 주입은
// 새 설정 recall(auto·on_demand·off)로 돌고 옛 키 inject는 같은 뜻으로 읽는다.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const wantFindLine = "[" + Label + " 기억 · 먼저 찾는 곳] 규칙·결정이 일에 닿으면 memory_find로 먼저 찾는다."

func recallCfg(recall string) config.Config {
	cfg := config.Default()
	cfg.Recall = recall
	return cfg
}

func TestA층_auto_묶음에는_최근_결정_줄이_없고_찾는_곳_줄은_개수_없는_고정_글이다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	dec := save(t, s, memory.KindDecision, "Panel 먼저 만든다", "결정 본문", memory.ScopeGlobal, true)
	cfg := config.Default()
	first := SessionStartInjection(s, cfg, folder(here))
	if strings.Contains(first.Text, "최근 결정") || strings.Contains(first.Text, dec.ID) {
		t.Fatalf("recent decisions line is back:\n%s", first.Text)
	}
	for _, bad := range []string{"결정 본문", "1개", "2개"} {
		if strings.Contains(first.Text, bad) {
			t.Fatalf("bundle carries %q:\n%s", bad, first.Text)
		}
	}
	if !strings.Contains(first.Text, wantFindLine+"\n") {
		t.Fatalf("find line missing:\n%s", first.Text)
	}
	// 규칙 수가 바뀌어도 같은 글이다(개수를 말하지 않는다).
	for i := 0; i < 4; i++ {
		save(t, s, memory.KindRule, fmt.Sprintf("규칙 %d", i), "", memory.ScopeGlobal, true)
	}
	if again := SessionStartInjection(s, cfg, folder(here)); again.Text != first.Text || len(again.MemoryIDs) != 0 {
		t.Fatalf("bundle changed with the counts:\n%s\n---\n%s\nids=%v", first.Text, again.Text, again.MemoryIDs)
	}
}

func TestA층_핵심만_있어도_찾는_곳_줄이_붙는다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	got := SessionStart(s, config.Default(), folder(here))
	if !strings.Contains(got, "반말을 쓰지 않는다") || !strings.Contains(got, wantFindLine) {
		t.Fatalf("core-only bundle:\n%s", got)
	}
}

func TestRecall_on_demand는_세션_시작에_상시_핵심만_넣고_요청_회상은_없고_도구_직전은_있다(t *testing.T) {
	for name, cfg := range map[string]config.Config{"recall=on_demand": recallCfg(config.RecallOnDemand), "inject=rules": rulesCfg()} {
		t.Run(name, func(t *testing.T) {
			s := store(t)
			rule := save(t, s, memory.KindRule, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "본문 전문이 여기 있다", memory.ScopeGlobal, true)
			saveTool(t, s, "문서는 개인 공간에 발행한다", "발행 위치 본문", memory.ScopeGlobal, []string{docsTool}, true)
			core := save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
			if _, err := s.Pin(core.ID, memory.Who{}); err != nil {
				t.Fatal(err)
			}
			start := SessionStartInjection(s, cfg, folder(here))
			if strings.Contains(start.Text, "본문 전문이 여기 있다") || strings.Contains(start.Text, rule.ID) || !strings.Contains(start.Text, core.ID) {
				t.Fatalf("on_demand must carry the core only:\n%s", start.Text)
			}
			if p := PromptInjectionFor(s, cfg, folder(here), "codex exec를 백그라운드에서 돌렸더니 멈춰요", "claude", "s1", Options{}); p.Chars != 0 || p.Text != "" {
				t.Fatalf("on_demand request recall: %q", p.Text)
			}
			if tool := ToolInjection(s, cfg, folder(here), "claude", "s1", docsTool, ""); tool.Chars == 0 || !strings.Contains(tool.Text, "발행 위치 본문") {
				t.Fatalf("on_demand tool recall: %q", tool.Text)
			}
		})
	}
}

// off에서도 판·새 판 안내 줄은 시작 문맥으로 나간다(예전 inject=off와 같다). 기억 층만 0자다.
func TestRecall_off는_어디에도_기억을_넣지_않고_안내_줄만_남긴다(t *testing.T) {
	off := config.Default()
	off.Inject = config.InjectOff
	for name, cfg := range map[string]config.Config{"recall=off": recallCfg(config.RecallOff), "inject=off": off} {
		t.Run(name, func(t *testing.T) {
			s := store(t)
			m := save(t, s, memory.KindRule, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "본문", memory.ScopeGlobal, true)
			if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
				t.Fatal(err)
			}
			saveTool(t, s, "문서는 개인 공간에 발행한다", "발행 위치 본문", memory.ScopeGlobal, []string{docsTool}, true)
			called := 0
			notes := func() []string { called++; return []string{"판 안내"} }
			start := SessionBundleWith(s, cfg, folder(here), "claude", "s1", notes)
			if start.Text != "판 안내" || len(start.MemoryIDs) != 0 || called != 1 {
				t.Errorf("session start: %q ids=%v notes asked %d times", start.Text, start.MemoryIDs, called)
			}
			for what, n := range map[string]int{
				"session start without notes": SessionBundleWith(s, cfg, folder(here), "claude", "s2", nil).Chars,
				"prompt":                      PromptInjectionFor(s, cfg, folder(here), "codex exec를 백그라운드에서 돌렸더니 멈춰요", "claude", "s1", Options{}).Chars,
				"tool":                        ToolInjection(s, cfg, folder(here), "claude", "s1", docsTool, "").Chars,
				"subagent":                    SubagentStart(s, cfg, folder(here), "codex exec를 백그라운드에서 돌렸더니 멈춰요").Chars,
			} {
				if n != 0 {
					t.Errorf("%s: %d chars", what, n)
				}
			}
		})
	}
}

// 안내 줄 만들개가 panic하면 안내 줄만 비우고 핵심 묶음은 만들어 저장한다(원칙 6).
func TestBundle_안내_줄이_panic해도_핵심_묶음은_만들고_저장한다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	want := SessionStartInjection(s, cfg, folder(here))
	got := SessionBundleWith(s, cfg, folder(here), "claude", "s1", func() []string { panic("notes") })
	if got.Text == "" || got.Text != want.Text || !strings.Contains(got.Text, "답은 한글 존댓말") {
		t.Fatalf("got:\n%s\nwant:\n%s", got.Text, want.Text)
	}
	if text, _, ok := s.SessionBundle("claude", "s1"); !ok || text != got.Text {
		t.Fatalf("saved %v %q", ok, text)
	}
}

func TestBundle_안내_줄은_새_묶음을_만들_때만_부르고_묶음과_함께_저장한다(t *testing.T) {
	s := store(t)
	save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	cfg := config.Default()
	called := 0
	lines := []string{"판 안내 한 줄", "업데이트 안내 한 줄"}
	notes := func() []string { called++; return lines }

	a := SessionBundleWith(s, cfg, folder(here), "claude", "s1", notes)
	if called != 1 || !strings.HasSuffix(a.Text, "\n판 안내 한 줄\n업데이트 안내 한 줄") || !strings.Contains(a.Text, wantFindLine) {
		t.Fatalf("called=%d bundle:\n%s", called, a.Text)
	}
	if saved, _, ok := s.SessionBundle("claude", "s1"); !ok || saved != a.Text {
		t.Fatalf("saved bundle differs:\n%s\n---\n%s", saved, a.Text)
	}
	// resume: 저장된 묶음을 그대로 주고 안내 줄 함수는 부르지 않는다. 안내 줄이 바뀌어도 바이트가 같다.
	lines = []string{"바뀐 안내"}
	b := SessionBundleWith(s, cfg, folder(here), "claude", "s1", notes)
	if called != 1 || b.Text != a.Text || b.Chars != a.Chars {
		t.Fatalf("resume called=%d:\n%s", called, b.Text)
	}
	// 압축·clear: 묶음을 새로 만들며 다시 부른다.
	ResetSession(s, "claude", "s1")
	c := SessionBundleWith(s, cfg, folder(here), "claude", "s1", notes)
	if called != 2 || !strings.HasSuffix(c.Text, "\n바뀐 안내") || strings.Contains(c.Text, "판 안내 한 줄") {
		t.Fatalf("after reset called=%d:\n%s", called, c.Text)
	}
	// nil 함수도 된다.
	if d := SessionBundleWith(s, cfg, folder(here), "claude", "s2", nil); d.Text != SessionStart(s, cfg, folder(here)) {
		t.Fatalf("nil notes:\n%s", d.Text)
	}
}

func TestBundle_기억이_없어도_안내_줄은_묶음이_되어_저장된다(t *testing.T) {
	s := store(t)
	in := SessionBundleWith(s, config.Default(), folder(here), "codex", "s1", func() []string { return []string{"", "판 안내"} })
	if in.Text != "판 안내" {
		t.Fatalf("got %q", in.Text)
	}
	if saved, _, ok := s.SessionBundle("codex", "s1"); !ok || saved != "판 안내" {
		t.Fatalf("saved %q ok=%v", saved, ok)
	}
}

// D12: 고정 예약 몫 없이 6,000자까지 쓴 저장 묶음은 그대로 다시 준다.
func TestBundle_6000자_안의_저장_묶음은_다시_만들지_않는다(t *testing.T) {
	s := store(t)
	text := strings.Repeat("가", MaxSessionStartRunes-100)
	if err := s.SaveSessionBundle("claude", "s1", text, []string{}); err != nil {
		t.Fatal(err)
	}
	called := 0
	if got := SessionBundleWith(s, config.Default(), folder(here), "claude", "s1", func() []string { called++; return nil }); got.Text != text || called != 0 {
		t.Fatalf("stored bundle rebuilt: %d chars, called=%d", got.Chars, called)
	}
}

func TestBundle_핵심이_한도까지_차도_묶음과_안내_줄은_6000자_안이다(t *testing.T) {
	s := store(t)
	f := s3Folders(t)
	fill := func(scope, word string) {
		for i := 0; i < 30; i++ {
			m, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: fmt.Sprintf("%s 핵심 %d", word, i), Topic: fmt.Sprintf("%s %d", word, i), Scope: scope,
				Body: strings.Repeat(word, 470), Source: memory.Source{Kind: memory.SourceQuote, Excerpt: word}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
				return
			}
		}
		t.Fatal("never full")
	}
	fill(memory.ScopeGlobal, "가")
	fill("product:panel-code-desktop", "나")
	for i := 0; i < 15; i++ {
		saveIn(t, s, memory.KindDecision, fmt.Sprintf("긴 결정 제목 %d %s", i, strings.Repeat("다", 60)), memory.ScopeGlobal, "", fmt.Sprintf("결정 %d", i))
		saveIn(t, s, memory.KindRule, fmt.Sprintf("규칙 %d %s", i, strings.Repeat("라", 150)), memory.ScopeGlobal, "", fmt.Sprintf("규칙 %d", i))
	}
	line := func(n int) string { return strings.Repeat("마", n) }
	for _, recall := range []string{config.RecallAuto, config.RecallOnDemand} {
		for _, notes := range [][]string{{line(150), line(200), line(250)}, {line(1500), line(1500)}} {
			cfg := s3Config()
			cfg.Recall = recall
			session := fmt.Sprintf("%s-%d", recall, len(notes[0]))
			in := SessionBundleWith(s, cfg, folder(f["초안 폴더"]), "claude", session, func() []string { return notes })
			if in.Chars > MaxSessionStartRunes {
				t.Fatalf("%s: bundle with notes %d > %d", session, in.Chars, MaxSessionStartRunes)
			}
			if saved, _, _ := s.SessionBundle("claude", session); saved != in.Text {
				t.Fatalf("%s: saved bundle differs", session)
			}
			for _, scope := range []string{memory.ScopeGlobal, "product:panel-code-desktop"} {
				for _, m := range mustCore(t, s, scope) {
					if !strings.Contains(in.Text, m.ID) {
						t.Fatalf("%s: core %s left out", session, m.ID)
					}
				}
			}
			if len(notes[0]) < 1000 && !strings.HasSuffix(in.Text, notes[2]) { // 짧은 안내 줄은 다 들어간다
				t.Fatalf("%s: short notes left out:\n%s", session, in.Text[max(0, len(in.Text)-800):])
			}
		}
	}
}

// T-27: 옛 키 inject만 있는 설정은 새 키 recall의 같은 뜻 값과 같은 글을 낸다.
func TestRecall_옛_inject_키만_있는_설정은_같은_뜻으로_돈다(t *testing.T) {
	pairs := map[string][2]config.Config{}
	for old, recall := range map[string]string{config.InjectFull: config.RecallAuto, config.InjectRules: config.RecallOnDemand, config.InjectOff: config.RecallOff} {
		legacy := config.Default()
		legacy.Inject, legacy.Recall = old, ""
		pairs[old] = [2]config.Config{legacy, recallCfg(recall)}
	}
	for old, p := range pairs {
		t.Run(old, func(t *testing.T) {
			s := store(t)
			save(t, s, memory.KindRule, "codex exec를 백그라운드로 돌릴 때 stdin을 닫는다", "본문 전문", memory.ScopeGlobal, true)
			save(t, s, memory.KindLesson, "codex exec 멈춤 교훈", "stdin을 닫는다", memory.ScopeGlobal, false)
			saveTool(t, s, "문서는 개인 공간에 발행한다", "발행 위치 본문", memory.ScopeGlobal, []string{docsTool}, true)
			var got [2][3]string
			for i, cfg := range p {
				got[i] = [3]string{
					SessionStart(s, cfg, folder(here)),
					PromptInjectionFor(s, cfg, folder(here), "codex exec를 백그라운드에서 돌렸더니 멈춰요", "claude", "", Options{}).Text,
					ToolInjection(s, cfg, folder(here), "claude", fmt.Sprintf("t%d", i), docsTool, "").Text,
				}
			}
			if got[0] != got[1] {
				t.Fatalf("inject=%s differs from its recall value:\n%q\n---\n%q", old, got[0], got[1])
			}
		})
	}
}
