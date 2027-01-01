package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 저장하다 디스크가 차면 MCP 도구도, 명령이 부르는 같은 도구도 디스크 이야기를 한다.
func TestSave_디스크가_차면_공간이_없다고_말한다(t *testing.T) {
	was := i18n.Current()
	t.Cleanup(func() { i18n.Set(was) })
	i18n.Set(i18n.KO)
	cs, s := connectWith(t, Options{Version: "t"})
	if _, err := s.DB().Exec(`PRAGMA max_page_count=1`); err != nil { // 지금 크기에서 더 늘지 못한다
		t.Fatal(err)
	}
	const want = "디스크에 남은 공간이 없어 저장하지 못했습니다. 공간을 만든 뒤 다시 하세요"
	in := map[string]any{"kind": "fact", "title": "긴 기억", "body": strings.Repeat("가나다라", 240), "appliesTo": "user", "source": map[string]any{"kind": "work", "ref": "r"}}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "memory_save", Arguments: in})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; !res.IsError || got != want {
		t.Errorf("MCP 도구: %q", got)
	}
	b, _ := json.Marshal(in)
	if _, err := NewTools(s, Options{}).Call("memory_save", b, "claude", "s"); err == nil || err.Error() != want || !errors.Is(err, sqlitedb.ErrNoRoom) {
		t.Errorf("명령의 도구: %v", err)
	}
	in["kind"] = "없는 종류"
	b, _ = json.Marshal(in)
	if _, err := NewTools(s, Options{}).Call("memory_save", b, "claude", "s"); err == nil || errors.Is(err, sqlitedb.ErrNoRoom) {
		t.Errorf("다른 거절: %v", err)
	}
}
