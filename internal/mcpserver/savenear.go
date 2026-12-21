package mcpserver

import (
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 가까운 기억 줄(1-6 b6dn, 명세 · orbit-mem 2판 6·10절). 도메인(memory.SaveCheck)은 저장에 가까운 기억을 값(Similar·Near)으로
// 주고, 그 글 꼴은 여기서 만든다: 「<머리>: <id> <제목> [<주제>] · …」 한 줄, 점수 순 셋까지. 비슷한 기억은 저장을 막지 않고
// 이 줄로만 알린다. 제목은 공백을 한 칸으로 줄이고 nearTitleRunes자에서, 주제는 nearTopicRunes자에서 자른다(믿을 수 없는
// 기억은 등급 표시가 제목 몫을 쓴다). 그래서 줄은 셋이어도 nearLineRunes자 이하다. 점수는 싣지 않는다(SimilarOut과 같다, M5).

const (
	nearTitleRunes = 30  // 가까운 기억 하나의 제목(과 등급 표시) 글자 상한
	nearTopicRunes = 30  // 가까운 기억 하나의 주제 글자 상한
	nearLineRunes  = 340 // 줄 전체 글자 상한: 머리(en 70자 남짓) + 셋 × (id + 제목 30자 + 주제 30자) + 나눔표
)

// nearLine is the near line of a save in the language of this process ("" when there is nothing close).
func nearLine(near []memory.Similar) string { return nearLineIn(i18n.Current(), near) }

// nearLineIn is the near line in language l.
func nearLineIn(l i18n.Lang, near []memory.Similar) string {
	if len(near) == 0 {
		return ""
	}
	items := make([]string, 0, len(near))
	for _, m := range near {
		mark := ""
		if t := untrustedOf(memory.Memory{Trust: m.Trust}); t != "" {
			mark = " (" + t + ")"
		}
		item := m.ID + " " + cutRunes(strings.Join(strings.Fields(m.Title), " "), nearTitleRunes-len([]rune(mark))) + mark
		if m.Topic != "" { // 같은 주제를 바꾸려면 이 주제로 다시 저장한다(명세 · orbit-mem 2판 10절): 주제를 함께 보인다
			item += " [" + cutRunes(m.Topic, nearTopicRunes) + "]"
		}
		items = append(items, item)
	}
	if len(items) > memory.SimilarLimit {
		items = items[:memory.SimilarLimit]
	}
	return i18n.TIn(l, "memory.save.near", strings.Join(items, " · "))
}

// cutRunes is s at most n characters, the last one an ellipsis when it is cut.
func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// nearOf is the close memories of a save that went on, less the memory it wrote and the ones it replaced.
func nearOf(near []memory.Similar, out SaveOut) []memory.Similar {
	return slices.DeleteFunc(slices.Clone(near), func(m memory.Similar) bool {
		return m.ID == out.Memory.ID || slices.Contains(out.Superseded, m.ID)
	})
}
