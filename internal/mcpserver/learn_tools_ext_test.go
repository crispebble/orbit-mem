package mcpserver_test

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
)

// mcpserver는 host를 가져올 수 없어(host가 mcpserver에 기대다) 정리 에이전트 종류를 같은 값으로 따로 둔다. 둘이 어긋나면
// 재료의 「넣은 기억」에서 정리 에이전트 자신의 주입이 빠지지 않는다.
func TestLearnTools_정리_에이전트_종류가_호스트의_상수와_같다(t *testing.T) {
	if mcpserver.CleanupAgentKind != host.CleanupAgentKind {
		t.Fatalf("mcpserver %q, host %q", mcpserver.CleanupAgentKind, host.CleanupAgentKind)
	}
}
