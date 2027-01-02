package memview

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func at(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UnixMilli()
}

func changes(gs []Group) (out [][]string) {
	for _, g := range gs {
		out = append(out, g.Changes)
	}
	return out
}

func TestGroups_설계의_묶음_표(t *testing.T) {
	day := at("2027-01-02T03:00:00Z")
	dev, app := memory.DeviceConnection("d1"), "app:a1"
	head := func(id string, h memory.LedgerHead) memory.LedgerHead {
		h.ID, h.At = id, day
		if h.Kind == "" {
			h.Kind = memory.ChangeSave
		}
		return h
	}
	ai := memory.LedgerHead{Channel: memory.ChannelConversation, Connection: dev}
	with := func(h memory.LedgerHead, session string) memory.LedgerHead { h.Session = session; return h }
	learn := memory.LedgerHead{Kind: memory.ChangeLearnReport, Channel: memory.ChannelLearnReport, Connection: dev, Session: "s1"}
	phone := memory.LedgerHead{Channel: memory.ChannelConversation, Connection: app}
	term := func(c string) memory.LedgerHead { return memory.LedgerHead{Channel: memory.ChannelCLI, Connection: c} }
	web := memory.LedgerHead{Kind: memory.ChangeRevert, Channel: memory.ChannelWeb, Connection: "web:u1"}
	daily := memory.LedgerHead{Kind: memory.ChangeExpire, Channel: memory.ChannelDaily, Connection: memory.ConnectionLocal}
	old := memory.LedgerHead{Connection: memory.ConnectionLocal}
	heads := []memory.LedgerHead{
		head("c-s1a", with(ai, "s1")), head("c-sub", with(ai, "s1-sub")), head("c-s1b", with(ai, "s1")),
		head("c-l1", learn), head("c-l2", learn),
		head("c-p1", phone), head("c-p2", phone),
		head("c-t1", term(dev)), head("c-t2", term(memory.DeviceConnection("d2"))), head("c-t3", term(dev)),
		head("c-web", web), head("c-daily", daily), head("c-old1", old), head("c-old2", memory.LedgerHead{}),
	}
	got := changes(Groups(heads, time.UTC))
	want := [][]string{{"c-old2", "c-old1"}, {"c-daily"}, {"c-web"}, {"c-t3", "c-t1"}, {"c-t2"}, {"c-p2", "c-p1"},
		{"c-l2"}, {"c-l1"}, {"c-s1b", "c-s1a"}, {"c-sub"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%q", got)
	}
	by := map[string]GroupBy{}
	for _, g := range Groups(heads, time.UTC) {
		by[g.ID] = g.By
	}
	for id, w := range map[string]GroupBy{"c-s1b": BySession, "c-sub": BySession, "c-l1": ByLearn, "c-p2": ByDay,
		"c-t3": ByDay, "c-web": ByDay, "c-daily": ByDay, "c-old2": ByUnknown} {
		if by[id] != w {
			t.Errorf("%s: %q, 바라는 것 %q", id, by[id], w)
		}
	}
}

func TestGroups_되돌린_줄은_묶음을_만들지_않고_때는_첫_변경_가운데_가장_새것이다(t *testing.T) {
	heads := []memory.LedgerHead{
		{ID: "a", At: 30, Session: "s1", Channel: "conversation", Connection: "local", RevertedBy: "r"},
		{ID: "b", At: 20, Session: "s1", Channel: "conversation", Connection: "local"},
		{ID: "c", At: 25, Session: "s2", Channel: "conversation", Connection: "local"},
		{ID: "r", At: 90, Session: "s2", Kind: memory.ChangeRevert, RevertOf: "a"},
		{ID: "n", At: 10, Session: "s3", Kind: memory.ChangeRevert, Channel: "conversation", Connection: "local"},
	}
	got := Groups(heads, time.UTC)
	if want := [][]string{{"b", "a"}, {"c"}, {"n"}}; !slices.EqualFunc(changes(got), want, slices.Equal) {
		t.Fatalf("%q", changes(got))
	}
	if got[0].At != 30 || got[0].ID != "b" || got[0].Session != "s1" {
		t.Errorf("%+v", got[0])
	}
}

func TestGroups_하루의_경계는_받은_시간대다(t *testing.T) {
	seoul := time.FixedZone("KST", 9*3600)
	heads := []memory.LedgerHead{
		{ID: "before", At: at("2027-01-01T23:50:00+09:00"), Channel: "conversation", Connection: "app:a1"},
		{ID: "after", At: at("2027-01-02T00:10:00+09:00"), Channel: "conversation", Connection: "app:a1"},
	}
	if got := Groups(heads, seoul); len(got) != 2 {
		t.Errorf("서울: %q", changes(got))
	}
	if got := Groups(heads, time.UTC); len(got) != 1 {
		t.Errorf("UTC: %q", changes(got))
	}
	// 어디에서 바꿨는지 알 수 없는 기록도 하루씩이다
	heads[0].Channel, heads[1].Channel = "", ""
	if got := Groups(heads, seoul); len(got) != 2 {
		t.Errorf("알 수 없는 곳: %q", changes(got))
	}
}

func TestPage_쪽을_이으면_모든_첫_변경이_한_번씩_나온다(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	for run := range 300 {
		var heads []memory.LedgerHead
		var firsts []string
		for i := range r.IntN(60) {
			h := memory.LedgerHead{ID: fmt.Sprintf("l-%d", i), At: int64(r.IntN(5)) * 3600_000 * 20, Channel: "conversation", Connection: fmt.Sprint("app:", r.IntN(3))}
			if r.IntN(2) == 0 {
				h.Session = fmt.Sprint("s", r.IntN(8))
			}
			if r.IntN(6) == 0 && len(firsts) > 0 {
				h.Kind, h.RevertOf = memory.ChangeRevert, firsts[r.IntN(len(firsts))]
			} else {
				firsts = append(firsts, h.ID)
			}
			heads = append(heads, h)
		}
		groups := Groups(heads, time.UTC)
		n := 1 + r.IntN(5)
		var got []string
		after := ""
		for range 100 {
			page := Page(groups, after, n)
			if len(page) == 0 {
				break
			}
			for _, g := range page {
				got = append(got, g.Changes...)
			}
			after = page[len(page)-1].ID
		}
		slices.Sort(got)
		slices.Sort(firsts)
		if !slices.Equal(got, firsts) {
			t.Fatalf("%d: %q, 바라는 것 %q", run, got, firsts)
		}
	}
}

func TestPage_없는_after는_첫_쪽이다(t *testing.T) {
	groups := []Group{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	for after, want := range map[string]string{"": "a", "x": "a", "a": "b", "b": "c"} {
		if got := Page(groups, after, 1); len(got) != 1 || got[0].ID != want {
			t.Errorf("after %q: %+v", after, got)
		}
	}
	if got := Page(groups, "c", 1); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}
