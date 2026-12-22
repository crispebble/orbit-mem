package mcpserver

// 명세 · orbit-mem 2판 10절 「되돌리기」: 원장 한 줄은 누가·어느 세션·어느 호스트·어느 연결로 바꿨는지를 남긴다. MCP 연결의
// 세션·호스트가 그 줄에 들어야 세션 되돌리기(RevertSession)가 그 세션의 변경을 찾는다.

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestLedger_MCP_저장과_연결은_연결의_세션과_호스트를_원장에_남기고_세션으로_되돌린다(t *testing.T) {
	cs, s := connectWith(t, Options{Session: "sess-42", Host: "claude"})
	other, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "빌드 서버는 b1이다", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession, Excerpt: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	var out SaveOut
	res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "배포 서버는 d1이다", "body": "배포 서버는 d1이다",
		"source": map[string]any{"kind": "session", "excerpt": "배포 서버"}, "links": []map[string]any{{"id": other.ID}}}, &out)
	if res.IsError || out.Memory.ID == "" {
		t.Fatalf("save: %s", text(res))
	}
	lines, err := s.Ledger(memory.LedgerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var mine int
	for _, l := range lines {
		if l.Session == "sess-42" {
			mine++
			if l.Host != "claude" || l.Actor != memory.ActorAI || l.Channel != memory.ChannelConversation || l.Connection != memory.ConnectionLocal {
				t.Fatalf("줄 %s: host %q actor %q channel %q connection %q", l.ID, l.Host, l.Actor, l.Channel, l.Connection)
			}
		}
	}
	if mine != 1 { // 저장과 연결이 한 변경이다(명세 · orbit-mem 2판 10절)
		t.Fatalf("세션 sess-42의 줄 %d, 1이어야 한다: %+v", mine, lines)
	}
	if _, err := s.RevertSession("sess-42", memory.Who{}); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Get(out.Memory.ID); m.State != memory.StateRemoved || len(m.Links) != 0 {
		t.Fatalf("세션 되돌림 뒤 %s links %v", m.State, m.Links)
	}
}
