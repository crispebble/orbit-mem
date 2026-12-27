package memory

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func TestRecallBy_Known은_아직_현재값인_것을_읽은_값으로_주고_새_것은_읽는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	save := func(title string) Memory {
		t.Helper()
		m, err := s.Save(SaveInput{Kind: KindFact, Title: title, Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "x"}})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	edited, removed := save("walrus tusk one"), save("walrus tusk two")
	known := map[string]Memory{edited.ID: edited, removed.ID: removed}
	body, state := "changed after the read", StateRemoved
	if _, err := s.Update(UpdateInput{ID: edited.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(UpdateInput{ID: removed.ID, State: &state}); err != nil {
		t.Fatal(err)
	}
	added := save("walrus tusk three")

	hits, err := s.RecallHitsMeaning("walrus tusk", RecallBy{Known: known, Cover: func(h Hit) bool { return h.Memory.ID == added.ID }})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]RecallHit{}
	for _, h := range hits {
		got[h.Memory.ID] = h
	}
	if len(got) != 2 || got[edited.ID].Memory.Body != edited.Body || got[added.ID].Memory.Title != added.Title || got[added.ID].Memory.Trust != added.Trust {
		t.Fatalf("hits %+v", hits)
	}
	if got[edited.ID].Matched != nil || got[edited.ID].Coverage != 0 || len(got[added.ID].Matched) != 2 || got[added.ID].Coverage != 1 {
		t.Fatalf("measures %+v", hits)
	}
}
