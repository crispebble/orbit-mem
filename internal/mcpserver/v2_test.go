package mcpserver

// 설계 · orbit-mem 2판 S2: 규칙·결정은 주제가 없으면 서버가 만들고(명세 10절), 주장 하나만 담으며(4.3.1, AC-9), supersedes로
// 옛 판을 같은 트랜잭션에서 대체하고, 도구 트리거(tools)를 단다(6절).

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func quote(words string) map[string]any { return map[string]any{"kind": "quote", "excerpt": words} }

// AC-4(명세 · orbit-mem 2판 10절): 규칙·결정을 주제 없이 저장하면 거절하지 않고 서버가 제목에서 새 주제를 만들어 저장한다. 만든
// 주제는 그 범위에 새것이라 아무것도 대체하지 않고(같은 주제가 있으면 -2를 붙인다), 같은 범위의 비슷한 현재 기억은 current
// 그대로 응답 near에 id·주제로 나온다.
func TestSave_규칙_결정은_주제가_없으면_서버가_새_주제를_만들고_대체하지_않으며_near로_알린다(t *testing.T) {
	cs, s := connect(t)
	var first MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "decision", "appliesTo": "user", "title": "상단바 상태는 레일에 둔다", "topic": "상단바 상태 표시", "source": quote("레일에 둬")}, &first)
	var topics []string
	for _, kind := range []string{"rule", "decision"} {
		var out SaveOut
		res := call(t, cs, "memory_save", map[string]any{"kind": kind, "appliesTo": "user", "title": "상단바 상태는 알약으로", "source": quote("알약으로")}, &out)
		if res.IsError || !out.Saved || out.Memory.Topic == "" || out.Memory.Topic == "상단바 상태 표시" || len(out.Superseded) != 0 {
			t.Fatalf("%s without topic: %s", kind, text(res))
		}
		if !strings.Contains(strings.Join(out.Warnings, "\n"), out.Memory.Topic) {
			t.Errorf("%s: 만든 주제 알림이 없다: %v", kind, out.Warnings)
		}
		if !strings.Contains(out.Near, first.Memory.ID) || !strings.Contains(out.Near, "[상단바 상태 표시]") {
			t.Errorf("%s: near에 비슷한 현재 기억과 그 주제가 없다: %q", kind, out.Near)
		}
		topics = append(topics, out.Memory.Topic)
	}
	if topics[0] == topics[1] || topics[1] != topics[0]+"-2" {
		t.Fatalf("만든 주제가 새것이 아니다: %v", topics)
	}
	if m, _ := s.Get(first.Memory.ID); m.State != memory.StateCurrent {
		t.Fatalf("비슷한 옛 결정이 대체됐다: %+v", m)
	}
	// 사실·교훈은 주제가 선택이고 서버가 주제를 만들지 않는다.
	var fact MemoryOut
	if res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "빌드는 go build", "source": quote("x")}, &fact); res.IsError || fact.Memory.Topic != "" {
		t.Fatalf("fact: %s %+v", text(res), fact.Memory)
	}
}

func TestSave_규칙_결정_본문이_1000자를_넘으면_나눠_저장하라고_거절한다(t *testing.T) {
	cs, _ := connect(t)
	long := strings.Repeat("가", 1001)
	res := call(t, cs, "memory_save", map[string]any{"kind": "rule", "appliesTo": "user", "title": "긴 규칙", "topic": "긴 것", "body": long, "source": quote("x")}, nil)
	if !res.IsError || !strings.Contains(text(res), "나눠") {
		t.Fatalf("long rule: %v %s", res.IsError, text(res))
	}
	if res := call(t, cs, "memory_save", map[string]any{"kind": "lesson", "title": "긴 교훈", "body": long, "source": quote("x")}, nil); res.IsError {
		t.Fatalf("long lesson refused: %s", text(res))
	}
	var ok MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "rule", "appliesTo": "user", "title": "짧은 규칙", "topic": "짧은 것", "body": strings.Repeat("가", 1000), "source": quote("x")}, &ok)
	if res := call(t, cs, "memory_update", map[string]any{"id": ok.Memory.ID, "body": long, "userQuote": "길게 고쳐"}, nil); !res.IsError || !strings.Contains(text(res), "나눠") {
		t.Fatalf("long edit: %v %s", res.IsError, text(res))
	}
}

// 사람이 쓰는 연결(actor user)의 저장이다: 사용자 말 결정을 다른 사용자 말로 바꾸는 AI의 저장은 먼저 확인을 청한다(confirm_test.go).
func TestSave_supersedes와_같은_주제는_옛_판을_대체하고_응답에_싣는다(t *testing.T) {
	cs, s := connectWith(t, Options{Project: "project:github.com/me/app", ProjectLabel: "github.com/me/app", Version: "test", Actor: memory.ActorUser})
	var a, b, c MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "decision", "title": "상단바는 알약", "topic": "상단바 상태 표시", "source": quote("알약으로")}, &a)
	call(t, cs, "memory_save", map[string]any{"kind": "decision", "title": "제목 막대는 아일랜드", "topic": "제목 막대", "source": quote("아일랜드로")}, &b)
	call(t, cs, "memory_save", map[string]any{"kind": "decision", "title": "상단바 상태는 알약으로 하지 않는다", "topic": "상단바 상태 표시",
		"supersedes": []string{b.Memory.ID}, "source": quote("알약은 안 해")}, &c)
	for _, id := range []string{a.Memory.ID, b.Memory.ID} {
		m, _ := s.Get(id)
		if m.State != "superseded" || m.SupersededBy != c.Memory.ID {
			t.Fatalf("%s = %s by %s", id, m.State, m.SupersededBy)
		}
		if !strings.Contains(strings.Join(c.Superseded, ","), id) {
			t.Fatalf("response lacks %s: %+v", id, c)
		}
	}
	var found FindOut
	call(t, cs, "memory_find", map[string]any{"query": "알약"}, &found)
	for _, it := range found.Items {
		if it.ID == a.Memory.ID || it.ID == b.Memory.ID {
			t.Fatalf("memory_find shows an old value: %+v", found.Items)
		}
	}
}

func TestSave_도구_트리거를_저장하고_고친다(t *testing.T) {
	cs, _ := connect(t)
	var m MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "rule", "appliesTo": "user", "title": "Orbit 문서는 Orbit Space에", "topic": "atlas 문서 위치",
		"tools": []string{"mcp__atlas__write_page"}, "source": quote("Orbit Space에 써")}, &m)
	if strings.Join(m.Memory.Tools, ",") != "mcp__atlas__write_page" {
		t.Fatalf("tools %v", m.Memory.Tools)
	}
	var u MemoryOut
	call(t, cs, "memory_update", map[string]any{"id": m.Memory.ID, "tools": []string{"mcp__atlas__*"}, "userQuote": "atlas 도구 전부에 걸어"}, &u)
	if strings.Join(u.Memory.Tools, ",") != "mcp__atlas__*" {
		t.Fatalf("tools %v", u.Memory.Tools)
	}
}

func TestInstructions_임시인_말과_애매하면_묻기를_안내한다(t *testing.T) {
	for _, want := range []string{"topic", "supersedes", "volatile", "묻는다", "1,000자", "tools"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
}

func TestSave_공백_주제는_빈_주제로_읽고_종류만_바꾼_긴_본문은_거절한다(t *testing.T) {
	cs, _ := connect(t)
	var blank MemoryOut // 공백뿐인 주제는 빈 주제다: 서버가 제목으로 주제를 만든다
	if res := call(t, cs, "memory_save", map[string]any{"kind": "rule", "appliesTo": "user", "title": "x", "topic": "   ", "source": quote("x")}, &blank); res.IsError || blank.Memory.Topic != "x" {
		t.Fatalf("blank topic: %s %+v", text(res), blank.Memory)
	}
	var f MemoryOut
	call(t, cs, "memory_save", map[string]any{"kind": "lesson", "title": "긴 교훈", "body": strings.Repeat("가", 1001), "source": quote("x")}, &f)
	if res := call(t, cs, "memory_update", map[string]any{"id": f.Memory.ID, "kind": "rule", "userQuote": "규칙으로"}, nil); !res.IsError || !strings.Contains(text(res), "나눠") {
		t.Fatalf("kind change let a long rule in: %s", text(res))
	}
}
