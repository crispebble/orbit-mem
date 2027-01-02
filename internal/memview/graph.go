package memview

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// LineKind is what a line of the graph stands for.
type LineKind string

const (
	LineLink     LineKind = "link"     // 저장된 연결
	LineReplaced LineKind = "replaced" // 대체
)

// aroundSteps는 한 기억의 작은 그래프가 건너가는 선의 수다.
const aroundSteps = 2

// Graph is what the graph page draws, in the JSON shape the page's script reads. It holds no body of a memory. Its
// slices are never nil, so an empty graph has empty arrays.
type Graph struct {
	Places   []GraphPlace  `json:"places"`
	Memories []GraphMemory `json:"memories"`
	// Lines has one entry for each kind that has a line: LineLink first, then LineReplaced.
	Lines []GraphLines `json:"lines"`
}

// GraphPlace is a Place as the graph sends it. Its scope is left out: it may hold a folder path.
type GraphPlace struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Kind  PlaceKind `json:"kind"`
	Under string    `json:"under,omitempty"`
	Color string    `json:"color"`
}

// GraphMemory is a dot of the graph.
type GraphMemory struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	// In is the index in Graph.Places of where the memory applies.
	In int `json:"in"`
	// Made and At are when the memory was saved and last changed, in Unix milliseconds.
	Made int64 `json:"made"`
	At   int64 `json:"at"`
	Core bool  `json:"core,omitempty"`
	// Old says that the memory is not a current one: superseded or removed.
	Old bool `json:"old,omitempty"`
}

// GraphLines are the lines of one kind.
type GraphLines struct {
	Kind LineKind    `json:"kind"`
	Of   []GraphLine `json:"of"`
}

// GraphLine joins two memories by their indexes in Graph.Memories. For LineReplaced, From is the replaced memory
// and To the one that replaced it; a link has no direction. Note is why the two are linked, "" for none.
type GraphLine struct {
	From, To int
	Note     string
}

// MarshalJSON writes the line as [from, to, note].
func (l GraphLine) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{l.From, l.To, l.Note})
}

// GraphOf is the graph of a space: its current memories, the memories those replaced directly, and the links and
// replacements whose two ends are both among them.
//
// ms are the memories of the space, links its live links, and places what Identify made of Places over ms; a memory
// whose place is not among places is left out. The name of a place is copied as it is, so PlaceAll and PlaceUnknown
// have none unless the caller puts their Label in Name first.
//
// A non-empty around narrows the graph to the memories at most two lines away from that memory. The memory itself,
// the memories it replaced directly and the one that replaced it are then in it too, even when the graph of the
// whole space would not show them; a removed memory is in it only as the memory itself. An id that ms does not
// hold gives an empty graph.
//
// The same input gives the same result, whatever the order of ms and links.
func GraphOf(ms []memory.Memory, links []memory.Link, places []Place, around string) Graph {
	g := Graph{Places: []GraphPlace{}, Memories: []GraphMemory{}, Lines: []GraphLines{}}
	shown := shownInGraph(ms, places, around)
	if around != "" {
		if !slices.ContainsFunc(shown, func(m memory.Memory) bool { return m.ID == around }) {
			return g
		}
		shown = nearby(shown, links, around)
	}
	slices.SortFunc(shown, func(a, b memory.Memory) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	var in map[string]int
	g.Places, in = graphPlaces(shown, places)
	at := make(map[string]int, len(shown))
	for i, m := range shown {
		at[m.ID] = i
		g.Memories = append(g.Memories, GraphMemory{
			ID: m.ID, Title: m.Title, Kind: m.Kind, In: in[m.Scope], Made: m.CreatedAt, At: m.UpdatedAt,
			Core: m.Pinned, Old: m.State != memory.StateCurrent,
		})
	}

	var linked, replaced []GraphLine
	for _, l := range links {
		a, hasA := at[l.A]
		b, hasB := at[l.B]
		if hasA && hasB {
			linked = append(linked, GraphLine{From: a, To: b, Note: l.Note})
		}
	}
	for i, m := range shown {
		if to, ok := at[m.SupersededBy]; ok && m.State == memory.StateSuperseded {
			replaced = append(replaced, GraphLine{From: i, To: to})
		}
	}
	slices.SortFunc(linked, func(a, b GraphLine) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Note, b.Note))
	})
	for _, lines := range []GraphLines{{LineLink, linked}, {LineReplaced, replaced}} {
		if len(lines.Of) > 0 {
			g.Lines = append(g.Lines, lines)
		}
	}
	return g
}

// InGraph says whether the graph of the whole space (GraphOf with an empty around) has the memory id. ms and places
// are the ones of GraphOf.
func InGraph(ms []memory.Memory, places []Place, id string) bool {
	return slices.ContainsFunc(shownInGraph(ms, places, ""), func(m memory.Memory) bool { return m.ID == id })
}

// shownInGraph는 지금 쓰는 기억과 그것이 바로 대신한 기억을 고른다. around가 있으면 그 기억, 그것이 바로 대신한 기억,
// 그것을 대신한 기억(치운 것은 빼고)을 더한다. 적용 대상이 places에 없는 것은 뺀다.
func shownInGraph(ms []memory.Memory, places []Place, around string) []memory.Memory {
	placed := make(map[string]bool, len(places))
	for _, p := range places {
		placed[p.Scope] = true
	}
	current := make(map[string]bool, len(ms))
	heir := "" // around를 대신한 기억의 id
	for _, m := range ms {
		if m.State == memory.StateCurrent {
			current[m.ID] = true
		}
		if m.ID == around && m.State == memory.StateSuperseded {
			heir = m.SupersededBy
		}
	}
	var out []memory.Memory
	for _, m := range ms {
		replaced := m.State == memory.StateSuperseded &&
			(current[m.SupersededBy] || around != "" && m.SupersededBy == around)
		beside := around != "" && (m.ID == around || m.ID == heir && m.State != memory.StateRemoved)
		if placed[m.Scope] && (current[m.ID] || replaced || beside) {
			out = append(out, m)
		}
	}
	return out
}

// nearby는 ms 가운데 around에서 연결이나 대체를 aroundSteps번 안에 건너 닿는 것이다. 지나는 기억도 ms 안의 것이어야 한다.
func nearby(ms []memory.Memory, links []memory.Link, around string) []memory.Memory {
	next := make(map[string][]string, len(ms))
	for _, m := range ms {
		next[m.ID] = nil
	}
	join := func(a, b string) {
		_, hasA := next[a]
		_, hasB := next[b]
		if hasA && hasB {
			next[a], next[b] = append(next[a], b), append(next[b], a)
		}
	}
	for _, l := range links {
		join(l.A, l.B)
	}
	for _, m := range ms {
		if m.State == memory.StateSuperseded {
			join(m.ID, m.SupersededBy)
		}
	}
	near := map[string]bool{around: true}
	edge := []string{around}
	for range aroundSteps {
		var further []string
		for _, id := range edge {
			for _, other := range next[id] {
				if !near[other] {
					near[other] = true
					further = append(further, other)
				}
			}
		}
		edge = further
	}
	return slices.DeleteFunc(ms, func(m memory.Memory) bool { return !near[m.ID] })
}

// graphPlaces는 ms가 쓰는 적용 대상과 그 위 제품을 places의 차례로 주고, scope에서 그 자리로 가는 표를 함께 준다.
func graphPlaces(ms []memory.Memory, places []Place) ([]GraphPlace, map[string]int) {
	used := make(map[string]bool, len(places)) // scope
	for _, m := range ms {
		used[m.Scope] = true
	}
	above := map[string]bool{} // id
	for _, p := range places {
		if used[p.Scope] && p.Under != "" {
			above[p.Under] = true
		}
	}
	out := []GraphPlace{}
	at := make(map[string]int, len(used))
	for _, p := range places {
		if used[p.Scope] || above[p.ID] {
			at[p.Scope] = len(out)
			out = append(out, GraphPlace{ID: p.ID, Name: p.Name, Kind: p.Kind, Under: p.Under, Color: p.Color})
		}
	}
	return out, at
}
