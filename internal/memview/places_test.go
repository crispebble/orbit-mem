package memview

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

func scoped(created int64, scope string) memory.Memory {
	return memory.Memory{ID: fmt.Sprintf("m-%d", created), Scope: scope, CreatedAt: created, State: memory.StateCurrent}
}

func placesBy(ps []Place) map[string]Place {
	out := map[string]Place{}
	for _, p := range ps {
		out[p.Scope] = p
	}
	return out
}

func TestPlaces_적용_대상마다_이름과_종류와_위의_제품이_있다(t *testing.T) {
	ms := []memory.Memory{
		scoped(1, "global"), scoped(2, "product:?"), scoped(3, "project:example.com/acme/bookmark-web"),
		scoped(4, "project:@d1/home/me/notes"), scoped(5, "project:example.com/acme/loose"), scoped(6, "project:@d2/C:/src/notes/"),
	}
	pairs := map[string]string{"example.com/acme/bookmark-web": "bookmark", "@d1/home/me/notes": "bookmark"}
	names := map[string]string{memory.DeviceConnection("d1"): "노트북"}
	ps := Identify("sp-1", Places(ms, pairs, names))
	by := placesBy(ps)
	for scope, want := range map[string]Place{
		"global":                                {Kind: PlaceAll},
		"product:?":                             {Kind: PlaceUnknown},
		"product:bookmark":                      {Kind: PlaceProduct, Name: "bookmark"},
		"project:example.com/acme/bookmark-web": {Kind: PlaceRepo, Name: "bookmark-web", Under: PlaceID("sp-1", "product:bookmark")},
		"project:@d1/home/me/notes":             {Kind: PlaceFolder, Name: "notes (노트북)", Under: PlaceID("sp-1", "product:bookmark")},
		"project:@d2/C:/src/notes/":             {Kind: PlaceFolder, Name: "notes"},
		"project:example.com/acme/loose":        {Kind: PlaceRepo, Name: "loose"},
	} {
		got := by[scope]
		if got.Kind != want.Kind || got.Name != want.Name || got.Under != want.Under {
			t.Errorf("%s: %+v, 바라는 것 %+v", scope, got, want)
		}
		if got.ID != PlaceID("sp-1", scope) || len(got.ID) != 6 || !strings.HasPrefix(got.Color, "#") || len(got.Color) != 7 {
			t.Errorf("%s: id %q 색 %q", scope, got.ID, got.Color)
		}
	}
	if len(ps) != 7 {
		t.Errorf("%d곳", len(ps))
	}
	// 제품 바로 뒤에 그 저장소가 온다
	var order []string
	for _, p := range ps {
		order = append(order, p.Scope)
	}
	if i := slices.Index(order, "product:bookmark"); order[0] != "global" || order[len(order)-1] != "product:?" ||
		by[order[i+1]].Under != by["product:bookmark"].ID || by[order[i+2]].Under != by["product:bookmark"].ID {
		t.Errorf("차례 %q", order)
	}
	if by["project:example.com/acme/bookmark-web"].Color == by["product:bookmark"].Color {
		t.Error("저장소는 제 제품의 옅은 색이다")
	}
}

func TestPlaces_id는_공간마다_다르다(t *testing.T) {
	if PlaceID("sp-1", "global") == PlaceID("sp-2", "global") || PlaceID("sp-1", "global") == PlaceID("sp-1", "product:?") {
		t.Error("id가 같다")
	}
	for _, p := range Places([]memory.Memory{scoped(1, "global")}, nil, nil) {
		if p.ID != "" {
			t.Error("Identify 전에는 id가 없다")
		}
	}
}

func TestPlaces_제품_30개의_색이_모두_다르고_늘어도_앞의_색이_같다(t *testing.T) {
	var ms []memory.Memory
	for i := range 30 {
		ms = append(ms, scoped(int64(100+i), fmt.Sprintf("product:p%02d", 29-i)))
	}
	colors := func(ms []memory.Memory) map[string]string {
		out := map[string]string{}
		for _, p := range Places(ms, nil, nil) {
			out[p.Scope] = p.Color
		}
		return out
	}
	all := colors(ms)
	seen := map[string]bool{}
	for _, c := range all {
		seen[c] = true
	}
	if len(seen) != 30 {
		t.Errorf("색 %d가지", len(seen))
	}
	for n := 1; n < 30; n++ {
		for scope, c := range colors(ms[:n]) {
			if all[scope] != c {
				t.Fatalf("%d개: %s %s, 전에는 %s", n, scope, all[scope], c)
			}
		}
	}
	// 받은 차례가 아니라 처음 생긴 차례다
	slices.Reverse(ms)
	for scope, c := range colors(ms) {
		if all[scope] != c {
			t.Fatalf("%s의 색이 받은 차례를 탄다", scope)
		}
	}
}

func TestPlaces_이름이_겹치는_저장소는_앞의_이름까지_붙인다(t *testing.T) {
	keys := []string{"example.com/acme/web", "example.com/globex/web", "other.example.com/acme/web", "example.com/acme/api", "192.168.0.10:web"}
	var ms []memory.Memory
	for i, k := range keys {
		ms = append(ms, scoped(int64(i), "project:"+k))
	}
	var got []string
	for _, p := range Places(ms, nil, nil) {
		got = append(got, p.Name)
	}
	slices.Sort(got)
	want := []string{"192.168.0.10/web", "api", "example.com/acme/web", "globex/web", "other.example.com/acme/web"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, 바라는 것 %q", got, want)
	}
}

func TestPlaces_처음_다섯_제품은_정한_색이고_저장소는_그_옅은_색이다(t *testing.T) {
	var ms []memory.Memory
	pairs := map[string]string{}
	for i := range 6 {
		name := fmt.Sprintf("p%d", i)
		ms = append(ms, scoped(int64(100+i), "product:"+name), scoped(int64(200+i), "project:example.com/acme/"+name))
		pairs["example.com/acme/"+name] = name
	}
	ms = append(ms, scoped(1, "global"))
	by := placesBy(Places(ms, pairs, nil))
	if got := by["global"].Color; got != "#cbd7f0" {
		t.Errorf("모든 일 %s", got)
	}
	for i, want := range []string{"#5b93ff", "#f5b75c", "#ff7f8e", "#4fd6c4", "#a98bff"} {
		if got := by[fmt.Sprintf("product:p%d", i)].Color; got != want {
			t.Errorf("%d번째 %s, 바라는 것 %s", i+1, got, want)
		}
	}
	channels := func(c string) (out [3]int) {
		if _, err := fmt.Sscanf(c, "#%02x%02x%02x", &out[0], &out[1], &out[2]); err != nil {
			t.Fatal(c, err)
		}
		return out
	}
	for i := range 6 {
		product := channels(by[fmt.Sprintf("product:p%d", i)].Color)
		repo := channels(by[fmt.Sprintf("project:example.com/acme/p%d", i)].Color)
		if repo == product {
			t.Errorf("%d번째 저장소가 제품과 같은 색이다", i+1)
		}
		for n := range 3 {
			if repo[n] < product[n] {
				t.Errorf("%d번째 저장소 %v가 제품 %v의 옅은 색이 아니다", i+1, repo, product)
			}
		}
	}
}
