package metrics

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestCompute_기간에_만든_새_기억_가운데_별칭이_있는_수를_센다(t *testing.T) {
	s := store(t, time.Date(2026, 10, 30, 12, 0, 0, 0, time.Local))
	save := func(day string, hour int, title string, aliases ...string) memory.Memory {
		at(s, day, hour)
		m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Aliases: aliases, Source: memory.Source{Kind: memory.SourceSession}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	save("2026-10-20", 23, "기간 전 별칭", "before")
	save("2026-10-21", 0, "첫날 별칭", "first")
	gone := save("2026-10-23", 10, "치운 별칭", "gone")
	save("2026-10-24", 10, "별칭 없음")
	save("2026-10-27", 23, "끝날 별칭 없음")
	save("2026-10-28", 0, "기간 뒤 별칭", "after")
	if _, err := s.SetState(gone.ID, memory.StateRemoved, "거절"); err != nil {
		t.Fatal(err)
	}

	rep, err := Compute(s, "2026-10-21", "2026-10-27")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Saves.New != 4 || rep.Saves.WithAliases != 2 {
		t.Fatalf("saves = %+v", rep.Saves)
	}
	for lg, want := range map[i18n.Lang]string{
		i18n.KO: "새 기억 4건 가운데 별칭 있음 2건 (50%)",
		i18n.EN: "New memories: 4, of which 2 have aliases (50%)",
	} {
		if out := RenderIn(rep, lg); !strings.Contains(out, want) {
			t.Errorf("%q가 없습니다:\n%s", want, out)
		}
	}
}

func TestCompute_다른_표현을_함께_준_검색을_세고_빈_검색에_첫_표현을_보인다(t *testing.T) {
	s := store(t, time.Date(2026, 10, 27, 12, 0, 0, 0, time.Local))
	at(s, "2026-10-22", 10)
	for _, data := range []map[string]any{
		{"ok": true, "results": 0, "queries": []string{"배포 차례", "release order"}},
		{"ok": true, "results": 2, "query": "존댓말", "queries": []string{"높임말"}},
		{"ok": true, "results": 1, "query": "존댓말"},
		{"ok": false, "queries": []string{"실패한 검색"}},
	} {
		if err := s.RecordEvent(memory.Event{Kind: "tool.memory_find"}, data); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := Compute(s, "2026-10-21", "2026-10-27")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Find.Total != 3 || rep.Find.WithPhrases != 2 {
		t.Fatalf("find = %+v", rep.Find)
	}
	if q := rep.Find.EmptyQueries; len(q) != 1 || q[0].Query != "배포 차례" {
		t.Fatalf("empty queries = %+v", q)
	}
	for lg, want := range map[i18n.Lang]string{
		i18n.KO: "검색 3번 가운데 다른 표현을 함께 준 것 2번 (67%)",
		i18n.EN: "Searches: 3, of which 2 came with other phrasings (67%)",
	} {
		if out := RenderIn(rep, lg); !strings.Contains(out, want) {
			t.Errorf("%q가 없습니다:\n%s", want, out)
		}
	}
}

func TestCompute_query가_공백뿐인_빈_검색에는_첫_표현을_보인다(t *testing.T) {
	s := store(t, time.Date(2026, 10, 27, 12, 0, 0, 0, time.Local))
	at(s, "2026-10-22", 10)
	data := map[string]any{"ok": true, "results": 0, "query": " \t", "queries": []string{"없는말"}}
	if err := s.RecordEvent(memory.Event{Kind: "tool.memory_find"}, data); err != nil {
		t.Fatal(err)
	}

	rep, err := Compute(s, "2026-10-21", "2026-10-27")
	if err != nil {
		t.Fatal(err)
	}
	if q := rep.Find.EmptyQueries; len(q) != 1 || q[0].Query != "없는말" {
		t.Fatalf("empty queries = %+v", q)
	}
}

func TestRenderIn_기억과_검색이_없으면_새_줄이_0건이다(t *testing.T) {
	for lg, wants := range map[i18n.Lang][]string{
		i18n.KO: {"새 기억 0건 가운데 별칭 있음 0건 (0%)", "검색 0번 가운데 다른 표현을 함께 준 것 0번 (0%)"},
		i18n.EN: {"New memories: 0, of which 0 have aliases (0%)", "Searches: 0, of which 0 came with other phrasings (0%)"},
	} {
		out := RenderIn(Report{}, lg)
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("%q가 없습니다:\n%s", want, out)
			}
		}
	}
}

func TestCompute_찾는_말이_없는_빈_검색은_수에는_들고_목록에는_안_든다(t *testing.T) {
	s := store(t, time.Date(2026, 10, 27, 12, 0, 0, 0, time.Local))
	at(s, "2026-10-22", 10)
	for _, data := range []map[string]any{
		{"ok": true, "results": 0},
		{"ok": true, "results": 0, "query": "  "},
		{"ok": true, "results": 0, "query": "없는말"},
		{"ok": true, "results": 2},
	} {
		if err := s.RecordEvent(memory.Event{Kind: "tool.memory_find"}, data); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := Compute(s, "2026-10-21", "2026-10-27")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Find.Total != 4 || rep.Find.Empty != 3 || rep.Find.EmptyRate != 0.75 {
		t.Fatalf("find = %+v", rep.Find)
	}
	if q := rep.Find.EmptyQueries; len(q) != 1 || q[0].Query != "없는말" {
		t.Fatalf("empty queries = %+v", q)
	}
}
