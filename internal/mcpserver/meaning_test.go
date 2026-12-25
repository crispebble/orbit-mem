package mcpserver

// memory_find가 뜻 점수(Options.Meaning)를 쓰는 때와, 쓰기 도구가 바뀐 것을 알리는(Options.Changed) 때.

import (
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func TestFind_뜻_점수로_낱말이_안_맞는_기억도_찾는다(t *testing.T) {
	var asked [][]string
	var scores map[string]memory.MeaningScore
	cs, s := connectWith(t, Options{Version: "test", Meaning: func(phrases []string) *memory.Meaning {
		asked = append(asked, slices.Clone(phrases))
		if scores == nil {
			return nil
		}
		return &memory.Meaning{Scores: scores, Keyword: 4, Sure: 10.17, Candidate: 8.14}
	}})
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "계약 해지 절차", Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceSession, Ref: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	find := func(args map[string]any) []string {
		var out FindOut
		if res := call(t, cs, "memory_find", args, &out); res.IsError {
			t.Fatal(text(res))
		}
		ids := []string{}
		for _, it := range out.Items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	q := map[string]any{"query": "커피 기계", "queries": []string{"원두 분쇄"}}
	// 확장팩을 켜기 전에는 점수가 없다. 켜면 서버를 다시 띄우지 않아도 다음 찾기부터 쓴다.
	if ids := find(q); len(ids) != 0 {
		t.Fatalf("점수가 없는데 찾았다: %v", ids)
	}
	scores = map[string]memory.MeaningScore{m.ID: {Value: 9, TextKey: memory.MeaningTextKey(m)}}
	if ids := find(q); !slices.Equal(ids, []string{m.ID}) {
		t.Fatalf("found %v", ids)
	}
	if len(asked) != 2 || !slices.Equal(asked[1], []string{"커피 기계", "원두 분쇄"}) {
		t.Fatalf("asked %q", asked)
	}
	// 지난 값까지 보는 찾기는 지금의 차례를 지킨다.
	for _, state := range []string{"superseded", "removed", "stale", "hidden"} {
		find(map[string]any{"query": "커피 기계", "states": []string{"current", state}})
	}
	if len(asked) != 2 {
		t.Fatalf("지난 값까지 보는 찾기가 뜻 점수를 불렀다: %q", asked[2:])
	}
}

// 쓰기 도구가 성공하면 한 번 알리고, 실패하거나 읽기만 하면 알리지 않는다.
func TestChanged_쓰기_도구가_성공할_때마다_한_번(t *testing.T) {
	n := 0
	e := newLearnEnv(t, Options{Changed: func() { n++ }})
	step := func(name string, args map[string]any, want int, wantErr bool, out any) {
		t.Helper()
		n = 0
		if res := call(t, e.cs, name, args, out); res.IsError != wantErr {
			t.Fatalf("%s %v: error %v: %s", name, args, res.IsError, text(res))
		}
		if n != want {
			t.Errorf("%s %v: changed %d times, want %d", name, args, n, want)
		}
	}
	src := map[string]any{"kind": "session", "ref": "x"}
	var a, b MemoryOut
	step("memory_save", map[string]any{"kind": "fact", "title": "첫 사실", "appliesTo": "user", "source": src}, 1, false, &a)
	step("memory_save", map[string]any{"kind": "fact", "title": "둘째 사실", "appliesTo": "user", "source": src}, 1, false, &b)
	step("memory_save", map[string]any{"kind": "rule", "title": "주제 없는 규칙", "appliesTo": "user", "source": map[string]any{"kind": "quote"}}, 0, true, nil)
	step("memory_update", map[string]any{"id": a.Memory.ID, "action": "edit", "body": "고친 본문"}, 1, false, &a)
	step("memory_update", map[string]any{"id": a.Memory.ID, "action": "edit", "link": []any{map[string]any{"id": b.Memory.ID}}}, 1, false, nil)
	step("memory_update", map[string]any{"id": "m-none", "action": "edit", "body": "없는 기억"}, 0, true, nil)
	step("memory_revert", map[string]any{"change": a.ChangeID}, 1, false, nil)
	step("memory_revert", map[string]any{"change": "none"}, 0, true, nil)
	step("memory_find", map[string]any{"query": "사실"}, 0, false, nil)
	step("memory_get", map[string]any{"ids": []string{a.Memory.ID}}, 0, false, nil)
	tk := e.ticket()
	step("memory_learn_material", map[string]any{"ticket": tk}, 0, false, nil)
	step("memory_learn_report", map[string]any{"ticket": "bad", "items": []any{}}, 0, true, nil)
	step("memory_learn_report", map[string]any{"ticket": tk, "items": []any{map[string]any{"kind": "remove", "memoryId": "m-none"}}}, 1, false, nil)
	step("memory_learn_done", map[string]any{"ticket": tk}, 1, false, nil)
	step("memory_learn_done", map[string]any{"ticket": "bad"}, 0, true, nil)
}

// 함수로 부르는 도구(명령줄, 호스트의 call)도 같은 때에 알린다.
func TestChanged_함수로_부르는_쓰기도_한_번_알린다(t *testing.T) {
	_, s := connect(t)
	n := 0
	tools := NewTools(s, Options{Project: "project:x", Changed: func() { n++ }})
	saved, err := tools.Save(SaveIn{Kind: "fact", Title: "사실", AppliesTo: "user", Source: SourceIn{Kind: "session", Ref: "x"}})
	if err != nil || n != 1 {
		t.Fatalf("save: %v, changed %d", err, n)
	}
	body := "본문"
	if _, err := tools.Update(UpdateIn{ID: saved.Memory.ID, Action: "edit", Body: &body}); err != nil || n != 2 {
		t.Fatalf("update: %v, changed %d", err, n)
	}
}
