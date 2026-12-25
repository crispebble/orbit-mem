package memory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func aliasAdd(session, title string, aliases ...string) LearnItem {
	return LearnItem{Kind: LearnAdd, MemoryKind: KindFact, AppliesTo: "user", Host: learnHost, Session: session,
		Title: title, Body: title + " 본문", Aliases: aliases}
}

// appliedMemory is the current memory titled title.
func appliedMemory(t *testing.T, s *Store, word, title string) Memory {
	t.Helper()
	found, err := s.Find(FindInput{Query: word})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range found {
		if m.Title == title {
			return m
		}
	}
	t.Fatalf("%q로 %q를 찾지 못했다: %+v", word, title, found)
	return Memory{}
}

func TestLearnReport_새_기억과_대체_기억은_별칭을_저장하고_별칭으로_찾는다(t *testing.T) {
	s, _ := newTestStore(t)
	old, _ := mustSave(t, s, aiLearns(KindFact, "옛 배포 절차", ""))
	tk, ids := materialRun(t, s, LearnOptions{})
	replace := aliasAdd(ids[0], "새 배포 절차", "rollout")
	replace.Kind, replace.MemoryID = LearnSupersede, old.ID
	for _, r := range report(t, s, tk, LearnOptions{}, aliasAdd(ids[0], "임시 폴더 시험", "scratchpad"), replace) {
		wantResult(t, r, true, "")
	}
	for word, title := range map[string]string{"scratchpad": "임시 폴더 시험", "rollout": "새 배포 절차"} {
		if m := appliedMemory(t, s, word, title); !slices.Equal(m.Aliases, []string{word}) {
			t.Fatalf("%s: aliases %v", title, m.Aliases)
		}
	}
}

func TestLearnReport_한도를_넘거나_비밀값이_든_별칭은_그_항목만_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	tk, ids := materialRun(t, s, LearnOptions{})
	var many []string
	for i := range MaxAliases + 1 {
		many = append(many, fmt.Sprintf("별칭%d", i))
	}
	rs := report(t, s, tk, LearnOptions{},
		aliasAdd(ids[0], "별칭이 많은 기억", many...),
		aliasAdd(ids[0], "비밀값 별칭 기억", "ghp_"+strings.Repeat("a1B2", 9)),
		aliasAdd(ids[0], "별칭 없는 기억"),
	)
	for _, r := range rs[:2] {
		if r.Applied || r.Reason == "" {
			t.Fatalf("item %d: applied %v reason %q", r.Index, r.Applied, r.Reason)
		}
	}
	wantResult(t, rs[2], true, "")
	if m := appliedMemory(t, s, "별칭", "별칭 없는 기억"); len(m.Aliases) != 0 {
		t.Fatalf("aliases %v", m.Aliases)
	}
}

func TestLearnReport_고침_항목의_별칭은_기억을_바꾸지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	in := aiLearns(KindFact, "시험은 임시 폴더에서 돈다", "")
	in.Aliases = []string{"scratchpad"}
	m, _ := mustSave(t, s, in)
	tk, _ := materialRun(t, s, LearnOptions{})
	rs := report(t, s, tk, LearnOptions{},
		LearnItem{Kind: LearnEdit, MemoryID: m.ID, Title: "시험은 임시 폴더에서 실행한다", Aliases: []string{"sandbox"}})
	wantResult(t, rs[0], true, "")
	if got := stateOf(t, s, m.ID); !slices.Equal(got.Aliases, []string{"scratchpad"}) {
		t.Fatalf("aliases %v", got.Aliases)
	}
}
