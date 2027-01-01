package cloud

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// here is a memory of this device that no server has.
func here(id, title string, change func(*memory.Memory)) memory.Memory {
	m := memory.Memory{ID: id, Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent, Title: title, Body: title}
	if change != nil {
		change(&m)
	}
	return m
}

func TestPushBehind_기다리는_저장이_다루는_것과_거기_이어진_것만_남긴다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newSending(t)
	in := saving("기다리는 사실", "")
	args := in.Args.(mcpserver.SaveIn)
	args.Topic, args.Pin = "기다리는-주제", true
	in.Args, in.Save.Topic = args, args.Topic
	s.says(502, "", "")
	named := s.waits(in).Memory.ID
	id := func(n string) string { return "m-" + n + n + n + n + n + n + n + n + n + n + n + n }
	list := []memory.Memory{
		here(named, "글만 다른 같은 기억", nil),
		here(id("1"), "기다리는  사실", nil),
		here(id("2"), "주제가 같은 사실", func(m *memory.Memory) { m.Topic = "기다리는-주제" }),
		here(id("3"), "핵심의 사실", func(m *memory.Memory) { m.Pinned = true }),
		here(id("4"), "이어진 사실", func(m *memory.Memory) { m.Links = []memory.MemoryLink{{ID: "k-1", MemoryID: id("2")}} }),
		here(id("5"), "이어진 것과 이어진 사실", func(m *memory.Memory) { m.Links = []memory.MemoryLink{{ID: "k-2", MemoryID: id("4")}} }),
		here(id("6"), "대체된 사실", func(m *memory.Memory) { m.State, m.SupersededBy = memory.StateSuperseded, id("5") }),
		here(id("7"), "상관없는 사실", func(m *memory.Memory) { m.Topic = "상관없는-주제" }),
		here(id("8"), "기다리는 사실", func(m *memory.Memory) { m.Kind, m.Topic = memory.KindRule, "또-다른-주제" }),
		here(id("9"), "이 기기에 없는 것과 이은 사실", func(m *memory.Memory) { m.Links = []memory.MemoryLink{{ID: "k-3", MemoryID: id("a")}} }),
	}
	got, err := s.d.PushBehind(list)
	want := []string{id("1"), id("2"), id("3"), id("4"), id("5"), id("6"), named}
	slices.Sort(want)
	if ids := slices.Sorted(maps.Keys(got)); err != nil || !slices.Equal(ids, want) {
		t.Errorf("%v %v, 바란 것 %v", ids, err, want)
	}
}

func TestPushBehind_무엇을_다루는지_모르는_줄이_있으면_가르지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	list := []memory.Memory{here("m-aaaaaaaaaaaa", "상관없는 사실", nil)}
	for name, add := range map[string]func(s *sending){
		"덜 채운 줄": func(s *sending) { s.queue(saving("사실", "")) },
		"정리의 줄": func(s *sending) {
			w, err := s.d.OpenWaiting()
			must(t, err)
			defer w.Close()
			_, err = w.Add(Queued{Op: memory.NewID("l-"), Device: s.a.Device, Kind: KindLearn, Request: []byte("{}"), Mine: map[string]memory.Content{"m-bbbbbbbbbbbb": {}}}, 2)
			must(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			if got, err := s.d.PushBehind(list); err != nil || len(got) != 0 {
				t.Fatalf("기다리는 것이 없을 때 %v %v", got, err)
			}
			add(s)
			if got, err := s.d.PushBehind(list); !errors.Is(err, ErrPushBehind) {
				t.Errorf("%v %v", got, err)
			}
			if out, err := s.d.Push(t.Context(), nil, list, 0); !errors.Is(err, ErrPushBehind) || len(out.Moved) != 0 {
				t.Errorf("옮겼다: %+v %v", out, err)
			}
		})
	}
}

// 이번에 서버에 묻지 않은 기억은 앞서 들은 답이 그대로다.
func TestStays_기다리느라_남긴_기억은_앞서_들은_까닭을_잃지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	s := newSending(t)
	m := here("m-aaaaaaaaaaaa", "사실", func(m *memory.Memory) { m.Version = 3 })
	for _, x := range []struct{ said, want string }{
		{memory.ImportDuplicate, memory.ImportDuplicate}, {PushWaits, memory.ImportDuplicate}, {PushMissing, ""}, {PushWaits, ""},
	} {
		must(t, s.d.keepStayed([]memory.Memory{m}, map[string]string{m.ID: x.said}))
		stays, err := s.d.Stays()
		must(t, err)
		if got := stays(m); got != x.want {
			t.Errorf("%s 뒤 %q, 바란 것 %q", x.said, got, x.want)
		}
		if next := here(m.ID, "고친 사실", func(m *memory.Memory) { m.Version = 4 }); stays(next) != "" {
			t.Errorf("%s 뒤 바뀐 기억 %q", x.said, stays(next))
		}
	}
}
