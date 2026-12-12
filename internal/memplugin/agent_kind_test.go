package memplugin

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
)

func TestClaude_정리_에이전트_종류는_플러그인_이름과_정의_이름으로_만들어진다(t *testing.T) {
	def, _ := cleanupDef(t)
	kind := Name + ":" + def.Name
	if kind != host.CleanupAgentKind {
		t.Fatalf("플러그인 %q + 에이전트 %q = %q인데 host.CleanupAgentKind는 %q입니다", Name, def.Name, kind, host.CleanupAgentKind)
	}
	if mcpserver.CleanupAgentKind != host.CleanupAgentKind {
		t.Fatalf("mcpserver.CleanupAgentKind %q != host.CleanupAgentKind %q", mcpserver.CleanupAgentKind, host.CleanupAgentKind)
	}
}
