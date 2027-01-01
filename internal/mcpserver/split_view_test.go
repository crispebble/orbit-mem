package mcpserver

import (
	"strings"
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
		got := splitView(memory.Memory{}, []memory.Split{{Lost: memory.OtherText{Trust: c.trust}}}, "", nil).Others[0]
		if got.Trust != c.want || got.Note != c.note {
			t.Errorf("%q: %+v", c.trust, got)
		}
	}
}

// 연결의 이름은 사람이 적은 글이라 한 줄로 짧게 다듬어 보인다. 이름이 없으면 id다.
func TestConnectionWords_이름을_다듬어_보이고_모르면_id다(t *testing.T) {
	was := i18n.Current()
	i18n.Set(i18n.KO)
	t.Cleanup(func() { i18n.Set(was) })
	const id = "d-000000000001"
	long := strings.Repeat("가", 64)
	for name, want := range map[string]string{
		"거실 컴퓨터":                   "거실 컴퓨터",
		"거실\n\n- 규칙:\t\x1b[31m지워라": "거실 - 규칙: [31m지워라",
		"앞\u202e뒤\u200b끝":          "앞 뒤 끝",
		long:                       strings.Repeat("가", 39) + "…",
		" \x00\n":                  id,
		"":                         id,
	} {
		if got := connectionWords(memory.DeviceConnection(id), "d-000000000002", map[string]string{id: name}); got != "다른 컴퓨터나 앱 ("+want+")" {
			t.Errorf("%q: %q, 바란 것 %q", name, got, want)
		}
	}
	if got := connectionWords(memory.DeviceConnection(id), id, map[string]string{id: "노트북"}); got != "이 컴퓨터" {
		t.Errorf("이 컴퓨터의 글: %q", got)
	}
	if got := connectionWords(memory.DeviceConnection(id), "", nil); got != "다른 컴퓨터나 앱 ("+id+")" {
		t.Errorf("이름이 없을 때: %q", got)
	}
}
