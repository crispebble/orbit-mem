package mcpserver

// resolve update의 출처 등급(설계 9절, D7, L-9, 검토 a10 지적 1·10): 믿을 수 없는 출처뿐인 저장은 update로도
// owner·agent 기억을 고쳐 쓰지 못하고, 새 출처는 고침과 같은 트랜잭션에 붙는다. 비슷한 기억 요약은 믿을 수
// 없는 기억에 trust를 싣는다.

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

var webTrust = map[string]any{"kind": "file", "ref": "https://example.com/x", "trust": "untrusted"}

// 가까운 기억 줄은 믿을 수 없는 기억에만 등급 표시를 단다(저장은 막지 않는다).
func TestSave_가까운_기억_줄은_믿을_수_없는_기억에만_등급을_단다(t *testing.T) {
	cs, _ := connect(t)
	web := saveMCP(t, cs, with(deployArgs(deployBase[0], deployBase[1]), "source", webTrust))
	out := saveMCP(t, cs, deployArgs(deployReword[0], deployReword[1]))
	mark := untrustedOf(memory.Memory{Trust: memory.TrustUntrusted})
	if !out.Saved || !strings.Contains(out.Near, web.Memory.ID) || mark == "" || !strings.Contains(out.Near, "("+mark+")") {
		t.Fatalf("near = %+v", out)
	}
	cs2, _ := connect(t)
	agent := saveMCP(t, cs2, deployArgs(deployBase[0], deployBase[1]))
	out2 := saveMCP(t, cs2, deployArgs(deployReword[0], deployReword[1]))
	if !strings.Contains(out2.Near, agent.Memory.ID) || strings.Contains(out2.Near, "("+mark+")") {
		t.Fatalf("agent near = %+v", out2)
	}
}
