package memview

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func graphMemory(id, scope, state, by string, made int64) memory.Memory {
	return memory.Memory{ID: id, Kind: memory.KindFact, Scope: scope, State: state, SupersededBy: by,
		Title: "제목 " + id, Body: "본문 " + id, CreatedAt: made, UpdatedAt: made + 100}
}

func graphNow(id string, made int64) memory.Memory {
	return graphMemory(id, "global", memory.StateCurrent, "", made)
}

func graphReplaced(id, by string, made int64) memory.Memory {
	return graphMemory(id, "global", memory.StateSuperseded, by, made)
}

func graphRemoved(id string, made int64) memory.Memory {
	return graphMemory(id, "global", memory.StateRemoved, "", made)
}

func graphLink(a, b, note string) memory.Link {
	return memory.Link{ID: "l-" + a + b, A: a, B: b, Kind: memory.LinkRelated, Note: note}
}

func graphOf(ms []memory.Memory, links []memory.Link, around string) Graph {
	return GraphOf(ms, links, Identify("sp-1", Places(ms, nil, nil)), around)
}

func graphIDs(g Graph) []string {
	out := []string{}
	for _, m := range g.Memories {
		out = append(out, m.ID)
	}
	return out
}

// graphLines는 선을 "종류 끝 끝 까닭"으로 적는다.
func graphLines(g Graph) []string {
	out := []string{}
	for _, kind := range g.Lines {
		for _, l := range kind.Of {
			out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", kind.Kind, g.Memories[l.From].ID, g.Memories[l.To].ID, l.Note)))
		}
	}
	return out
}

func TestGraphOf_화면이_받는_JSON의_꼴이다(t *testing.T) {
	pinned := graphMemory("m-a", "project:example.com/acme/bookmark-web", memory.StateCurrent, "", 1)
	pinned.Pinned = true
	ms := []memory.Memory{
		pinned,
		graphMemory("m-b", "global", memory.StateSuperseded, "m-a", 2),
	}
	places := Identify("sp-1", Places(ms, map[string]string{"example.com/acme/bookmark-web": "bookmark"}, nil))
	raw, err := json.Marshal(GraphOf(ms, []memory.Link{graphLink("m-a", "m-b", "같은 일")}, places, ""))
	if err != nil {
		t.Fatal(err)
	}
	by := placesBy(places)
	all, product, repo := by["global"], by["product:bookmark"], by["project:example.com/acme/bookmark-web"]
	want := fmt.Sprintf(`{"places":[{"id":%q,"name":"","kind":"all","color":%q},{"id":%q,"name":"bookmark","kind":"product","color":%q},`+
		`{"id":%q,"name":"bookmark-web","kind":"repo","under":%q,"color":%q}],`+
		`"memories":[{"id":"m-a","title":"제목 m-a","kind":"fact","in":2,"made":1,"at":101,"core":true},`+
		`{"id":"m-b","title":"제목 m-b","kind":"fact","in":0,"made":2,"at":102,"old":true}],`+
		`"lines":[{"kind":"link","of":[[0,1,"같은 일"]]},{"kind":"replaced","of":[[1,0,""]]}]}`,
		all.ID, all.Color, product.ID, product.Color, repo.ID, product.ID, repo.Color)
	if string(raw) != want {
		t.Errorf("JSON\n%s\n바라는 것\n%s", raw, want)
	}
	if strings.Contains(string(raw), "본문") {
		t.Error("본문이 들어 있다")
	}
}

func TestGraphOf_지금_쓰는_것과_바로_대신한_옛_기억만_나온다(t *testing.T) {
	ms := []memory.Memory{
		graphNow("m-c", 3), graphReplaced("m-b", "m-c", 2), graphReplaced("m-a", "m-b", 1),
		graphRemoved("m-x", 4), graphReplaced("m-y", "m-x", 5), graphReplaced("m-z", "", 6), graphReplaced("m-w", "m-forgotten", 7),
	}
	links := []memory.Link{
		graphLink("m-b", "m-c", "하나"), graphLink("m-a", "m-c", "두 걸음 앞"), graphLink("m-c", "m-x", "치움"),
		graphLink("m-c", "m-forgotten", "지움"),
	}
	g := graphOf(ms, links, "")
	if got, want := graphIDs(g), []string{"m-b", "m-c"}; !slices.Equal(got, want) {
		t.Errorf("기억 %q, 바라는 것 %q", got, want)
	}
	if got, want := graphLines(g), []string{"link m-b m-c 하나", "replaced m-b m-c"}; !slices.Equal(got, want) {
		t.Errorf("선 %q, 바라는 것 %q", got, want)
	}
}

func TestGraphOf_적용_대상은_쓰는_것과_그_위_제품만이다(t *testing.T) {
	const web, loose = "project:example.com/acme/bookmark-web", "project:example.com/acme/loose"
	ms := []memory.Memory{
		graphMemory("m-a", web, memory.StateCurrent, "", 1),
		graphMemory("m-gone", loose, memory.StateRemoved, "", 2),
		graphMemory("m-g", "global", memory.StateRemoved, "", 3),
	}
	places := Identify("sp-1", Places(ms, map[string]string{"example.com/acme/bookmark-web": "bookmark"}, nil))
	g := GraphOf(ms, nil, places, "")
	var names []string
	for _, p := range g.Places {
		names = append(names, p.Name)
	}
	if want := []string{"bookmark", "bookmark-web"}; !slices.Equal(names, want) {
		t.Fatalf("적용 대상 %q, 바라는 것 %q", names, want)
	}
	if len(g.Memories) != 1 || g.Memories[0].In != 1 || g.Places[1].Under != g.Places[0].ID {
		t.Errorf("%+v", g)
	}
}

func TestGraphOf_around는_두_걸음_안만_준다(t *testing.T) {
	// m-a - m-b - m-c - m-d, m-c는 m-e를 대신했다. m-far는 이어지지 않았다.
	ms := []memory.Memory{graphNow("m-a", 1), graphNow("m-b", 2), graphNow("m-c", 3), graphNow("m-d", 4), graphReplaced("m-e", "m-c", 5), graphNow("m-far", 6)}
	links := []memory.Link{graphLink("m-a", "m-b", ""), graphLink("m-b", "m-c", ""), graphLink("m-c", "m-d", "")}
	g := graphOf(ms, links, "m-a")
	if got, want := graphIDs(g), []string{"m-a", "m-b", "m-c"}; !slices.Equal(got, want) {
		t.Errorf("기억 %q, 바라는 것 %q", got, want)
	}
	if got, want := graphLines(g), []string{"link m-a m-b", "link m-b m-c"}; !slices.Equal(got, want) {
		t.Errorf("선 %q, 바라는 것 %q", got, want)
	}
	// 대체 선도 한 걸음이다
	if got, want := graphIDs(graphOf(ms, links, "m-e")), []string{"m-b", "m-c", "m-d", "m-e"}; !slices.Equal(got, want) {
		t.Errorf("m-e: 기억 %q, 바라는 것 %q", got, want)
	}
}

func TestGraphOf_around의_기억은_지금_쓰는_것이_아니어도_나온다(t *testing.T) {
	ms := []memory.Memory{
		graphNow("m-c", 3), graphReplaced("m-b", "m-c", 2), graphReplaced("m-a", "m-b", 1), graphRemoved("m-x", 4), graphRemoved("m-other", 5),
	}
	links := []memory.Link{graphLink("m-c", "m-x", "치운 것"), graphLink("m-other", "m-x", "둘 다 치움")}
	for _, c := range []struct {
		around     string
		ids, lines []string
	}{
		{"m-x", []string{"m-b", "m-c", "m-x"}, []string{"link m-c m-x 치운 것", "replaced m-b m-c"}},
		{"m-a", []string{"m-a", "m-b", "m-c"}, []string{"replaced m-a m-b", "replaced m-b m-c"}},
		{"m-none", []string{}, []string{}},
	} {
		g := graphOf(ms, links, c.around)
		if got := graphIDs(g); !slices.Equal(got, c.ids) {
			t.Errorf("%s: 기억 %q, 바라는 것 %q", c.around, got, c.ids)
		}
		if got := graphLines(g); !slices.Equal(got, c.lines) {
			t.Errorf("%s: 선 %q, 바라는 것 %q", c.around, got, c.lines)
		}
		for _, m := range g.Memories {
			if m.Old != (m.ID != "m-c") {
				t.Errorf("%s: %s의 old = %v", c.around, m.ID, m.Old)
			}
		}
	}
}

func TestGraphOf_없는_것은_빈_배열이다(t *testing.T) {
	for name, g := range map[string]Graph{
		"빈 계정":  graphOf(nil, nil, ""),
		"없는 id": graphOf([]memory.Memory{graphNow("m-a", 1)}, nil, "m-none"),
	} {
		raw, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"places":[],"memories":[],"lines":[]}`; string(raw) != want {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// 선의 수와 나오는 기억을 따로 센 것과 견주고, 입력의 순서를 섞어도 같은 JSON인지 본다.
func TestGraphOf_무작위_입력에서_선은_두_끝이_모두_나온_것뿐이고_순서가_같다(t *testing.T) {
	scopes := []string{"global", "product:?", "product:bookmark", "project:example.com/acme/bookmark-web"}
	states := []string{memory.StateCurrent, memory.StateCurrent, memory.StateSuperseded, memory.StateRemoved}
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 1))
		ms := make([]memory.Memory, 1+r.IntN(20))
		byID := map[string]memory.Memory{}
		for i := range ms {
			// 같은 때에 만든 기억이 섞인다
			ms[i] = graphMemory(fmt.Sprintf("m-%02d", i), scopes[r.IntN(len(scopes))], states[r.IntN(len(states))], "", int64(r.IntN(5)))
			if ms[i].State == memory.StateSuperseded {
				ms[i].SupersededBy = fmt.Sprintf("m-%02d", r.IntN(len(ms)))
			}
			if ms[i].SupersededBy == ms[i].ID {
				ms[i].SupersededBy = ""
			}
			byID[ms[i].ID] = ms[i]
		}
		var links []memory.Link
		seen := map[[2]int]bool{}
		for range r.IntN(30) {
			a, b := r.IntN(len(ms)+2), r.IntN(len(ms)+2) // 기억에 없는 끝도 있다
			if a < b && !seen[[2]int{a, b}] {
				seen[[2]int{a, b}] = true
				links = append(links, graphLink(fmt.Sprintf("m-%02d", a), fmt.Sprintf("m-%02d", b), "까닭"))
			}
		}

		shown := func(id string) bool {
			m, ok := byID[id]
			return ok && (m.State == memory.StateCurrent || m.State == memory.StateSuperseded && byID[m.SupersededBy].State == memory.StateCurrent)
		}
		want := 0
		for _, l := range links {
			if shown(l.A) && shown(l.B) {
				want++
			}
		}
		for _, m := range ms {
			if m.State == memory.StateSuperseded && shown(m.ID) {
				want++
			}
		}
		g := graphOf(ms, links, "")
		for _, m := range ms {
			if slices.Contains(graphIDs(g), m.ID) != shown(m.ID) {
				t.Fatalf("seed %d: %s(%s) 나옴이 다르다", seed, m.ID, m.State)
			}
		}
		if got := len(graphLines(g)); got != want {
			t.Fatalf("seed %d: 선 %d개, 바라는 것 %d개", seed, got, want)
		}

		around := ms[r.IntN(len(ms))].ID
		first, _ := json.Marshal([]Graph{g, graphOf(ms, links, around)})
		r.Shuffle(len(ms), func(i, j int) { ms[i], ms[j] = ms[j], ms[i] })
		r.Shuffle(len(links), func(i, j int) { links[i], links[j] = links[j], links[i] })
		again, _ := json.Marshal([]Graph{graphOf(ms, links, ""), graphOf(ms, links, around)})
		if string(first) != string(again) {
			t.Fatalf("seed %d: 순서를 섞으면 JSON이 다르다\n%s\n%s", seed, first, again)
		}
	}
}

func TestGraphOf_around는_바로_이어진_대체를_늘_보인다(t *testing.T) {
	chain := []memory.Memory{graphReplaced("m-a", "m-b", 1), graphReplaced("m-b", "m-c", 2), graphReplaced("m-c", "m-d", 3), graphNow("m-d", 4)}
	// 치운 m-x는 m-w를 대신했다. m-v는 치운 m-u로 대체되었다.
	gone := []memory.Memory{graphReplaced("m-w", "m-x", 1), graphRemoved("m-x", 2), graphReplaced("m-v", "m-u", 3), graphRemoved("m-u", 4)}
	// m-p와 m-q를 m-r로 합쳤고, m-r은 다시 m-s로 대체되었다. m-o는 m-p보다 앞이다.
	merged := []memory.Memory{
		graphReplaced("m-o", "m-p", 1), graphReplaced("m-p", "m-r", 2), graphReplaced("m-q", "m-r", 3),
		graphReplaced("m-r", "m-s", 4), graphNow("m-s", 5),
	}
	for _, c := range []struct {
		ms         []memory.Memory
		around     string
		ids, lines []string
	}{
		{chain, "m-a", []string{"m-a", "m-b", "m-c"}, []string{"replaced m-a m-b", "replaced m-b m-c"}},
		{chain, "m-b", []string{"m-a", "m-b", "m-c", "m-d"}, []string{"replaced m-a m-b", "replaced m-b m-c", "replaced m-c m-d"}},
		{chain, "m-c", []string{"m-b", "m-c", "m-d"}, []string{"replaced m-b m-c", "replaced m-c m-d"}},
		{chain, "m-d", []string{"m-c", "m-d"}, []string{"replaced m-c m-d"}},
		{gone, "m-x", []string{"m-w", "m-x"}, []string{"replaced m-w m-x"}},
		{gone, "m-v", []string{"m-v"}, []string{}},
		{merged, "m-r", []string{"m-p", "m-q", "m-r", "m-s"}, []string{"replaced m-p m-r", "replaced m-q m-r", "replaced m-r m-s"}},
	} {
		g := graphOf(c.ms, nil, c.around)
		if got := graphIDs(g); !slices.Equal(got, c.ids) {
			t.Errorf("%s: 기억 %q, 바라는 것 %q", c.around, got, c.ids)
		}
		if got := graphLines(g); !slices.Equal(got, c.lines) {
			t.Errorf("%s: 선 %q, 바라는 것 %q", c.around, got, c.lines)
		}
	}
	// 전체 그래프는 바로 대신한 옛 기억까지다
	if got, want := graphIDs(graphOf(chain, nil, "")), []string{"m-c", "m-d"}; !slices.Equal(got, want) {
		t.Errorf("전체: 기억 %q, 바라는 것 %q", got, want)
	}
}

func TestGraphOf_기억은_저장한_때의_순서다(t *testing.T) {
	g := graphOf([]memory.Memory{graphNow("m-a", 2), graphNow("m-c", 1), graphNow("m-b", 2)}, nil, "")
	if got, want := graphIDs(g), []string{"m-c", "m-a", "m-b"}; !slices.Equal(got, want) {
		t.Errorf("기억 %q, 바라는 것 %q", got, want)
	}
}
