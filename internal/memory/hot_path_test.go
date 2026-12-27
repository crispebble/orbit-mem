package memory

import (
	"maps"
	"strconv"
	"strings"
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

// 주제 머리는 믿을 수 있는 출처가 하나도 없는 기억만 건너뛴다. 등급 칸이 없는 DB에는 믿지 않는 출처가 없다.
func TestTopicHeads_믿지_않는_출처만_건너뛰고_등급_칸이_없으면_건너뛰지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	add := func(id, topic string, at int, sources ...[2]string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO memories(id,kind,scope,title,title_key,body,state,topic,created_at,updated_at,version) VALUES(?,?,?,?,?,'',?,?,?,?,1)`,
			id, KindFact, ScopeGlobal, id, id, StateSuperseded, topic, at, at); err != nil {
			t.Fatal(err)
		}
		for i, src := range sources {
			if _, err := s.db.Exec(`INSERT INTO sources(id,memory_id,kind,at,trust) VALUES(?,?,?,1,?)`, id+strconv.Itoa(i), id, src[0], src[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 주제마다 새 것(at 2)이 먼저다. 새 것이 믿지 않는 출처뿐이면 옛 것(at 1)이 머리다.
	for _, c := range []struct {
		topic   string
		sources [][2]string
	}{
		{"untrusted", [][2]string{{SourceFile, TrustUntrusted}}},
		{"system", [][2]string{{SourceFile, TrustSystem}, {SourceFile, TrustUntrusted}}},
		{"garbled", [][2]string{{SourceFile, "garbled"}}},
		{"quoted", [][2]string{{SourceFile, TrustUntrusted}, {SourceQuote, ""}}},
		{"agent", [][2]string{{SourceFile, TrustUntrusted}, {SourceSession, ""}}},
		{"owner", [][2]string{{SourceFile, TrustOwner}}},
		{"bare", nil},
	} {
		add(c.topic+"-old", c.topic, 1)
		add(c.topic+"-new", c.topic, 2, c.sources...)
	}
	heads := func() map[string]string {
		t.Helper()
		h, err := s.TopicHeads()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, id := range h {
			topic, age, _ := strings.Cut(id, "-")
			got[topic] = age
		}
		return got
	}
	want := map[string]string{"untrusted": "old", "system": "old", "garbled": "old", "quoted": "new", "agent": "new", "owner": "new", "bare": "new"}
	if got := heads(); !maps.Equal(got, want) {
		t.Fatalf("heads %v, want %v", got, want)
	}
	if _, err := s.db.Exec(`ALTER TABLE sources DROP COLUMN trust`); err != nil {
		t.Fatal(err)
	}
	for topic := range want {
		want[topic] = "new"
	}
	if got := heads(); !maps.Equal(got, want) {
		t.Fatalf("without the column: heads %v, want %v", got, want)
	}
}

func TestList_등급_칸이_없는_DB도_출처_등급이_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s := openTemp(t)
	for title, src := range map[string]Source{
		"walrus quoted":  {Kind: SourceQuote, Excerpt: "walrus"},
		"walrus learned": {Kind: SourceSession, Ref: "x"},
	} {
		if _, err := s.Save(SaveInput{Kind: KindFact, Title: title, Scope: ScopeGlobal, Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	trusts := func() map[string]string {
		t.Helper()
		list, err := s.List(StateCurrent)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, m := range list {
			got[m.Title] = m.Trust
		}
		return got
	}
	want := map[string]string{"walrus quoted": TrustOwner, "walrus learned": TrustAgent}
	if got := trusts(); !maps.Equal(got, want) {
		t.Fatalf("trusts %v, want %v", got, want)
	}
	if _, err := s.db.Exec(`ALTER TABLE sources DROP COLUMN trust`); err != nil {
		t.Fatal(err)
	}
	if got := trusts(); !maps.Equal(got, want) {
		t.Fatalf("without the column: trusts %v, want %v", got, want)
	}
}
