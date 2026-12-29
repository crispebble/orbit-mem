package inject

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestSessionStart_전문_꼴은_그대로다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	if SessionStart(s, rulesCfg(), folder(here)) != SessionStartInjectionWith(s, rulesCfg(), folder(here), Options{}).Text {
		t.Fatal("the full form changed")
	}
	if !strings.Contains(SessionStart(s, rulesCfg(), folder(here)), "반말을 쓰지 않는다") {
		t.Fatal("full form lost the body")
	}
}

func TestSessionStart_같은_주제는_최신_규칙만_넣는다(t *testing.T) {
	s := store(t)
	old := pinned(t, s, memory.SaveInput{Title: "보고는 영어로", Topic: "보고 언어"})
	s.Now = func() time.Time { return time.Date(2026, 10, 28, 9, 0, 0, 0, time.Local) }
	cur, _ := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "보고는 한국어로", Topic: "보고 언어", Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "보고는 한국어로"}}) // 대체한 기억이 pin을 잇는다
	if got := SessionStartInjection(s, rulesCfg(), folder(here)).Text; strings.Contains(got, old.ID) || !strings.Contains(got, cur.ID) {
		t.Fatalf("%s", got)
	}
}

func TestBundle_호스트마다_묶음을_따로_남긴다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "답은 한글 존댓말", "반말을 쓰지 않는다", memory.ScopeGlobal, true)
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	a := SessionBundleWith(s, rulesCfg(), folder(here), "orbit-code", "s1", nil)
	b := SessionBundleWith(s, rulesCfg(), folder(here), "orbit-code", "s1", nil)
	if a.Text != b.Text || !strings.Contains(a.Text, "반말을 쓰지 않는다") {
		t.Fatalf("bundle:\n%s", a.Text)
	}
}

// rulesCfg is the old key inject=rules (recall=on_demand): the mode with no request recall, whose session start
// carries the core only.
func rulesCfg() config.Config {
	cfg := config.Default()
	cfg.Inject = config.InjectRules
	return cfg
}
