package mcpserver

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestSplitView_등급은_믿을_수_없거나_알_수_없을_때만_싣는다(t *testing.T) {
	was := i18n.Current()
	i18n.Set(i18n.KO)
	t.Cleanup(func() { i18n.Set(was) })
	for _, c := range []struct{ trust, want, note string }{
		{memory.TrustOwner, "", ""},
		{memory.TrustAgent, "", ""},
		{memory.TrustUntrusted, memory.TrustUntrusted, "믿을 수 없음"},
		{memory.TrustSystem, memory.TrustSystem, "믿을 수 없음"},
		{"", "unknown", "출처 알 수 없음"}, // 이력이 없는 옛 버전
	} {
		got := splitView(memory.Memory{}, []memory.Split{{Lost: memory.OtherText{Trust: c.trust}}}, "").Others[0]
		if got.Trust != c.want || got.Note != c.note {
			t.Errorf("%q: %+v", c.trust, got)
		}
	}
}
