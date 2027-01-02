package memview

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// PlaceKind is what a place is.
type PlaceKind string

const (
	PlaceAll     PlaceKind = "all"     // 모든 일
	PlaceProduct PlaceKind = "product" // 제품
	PlaceRepo    PlaceKind = "repo"    // 저장소
	PlaceFolder  PlaceKind = "folder"  // 원격이 없는 폴더
	PlaceUnknown PlaceKind = "unknown" // 제품을 정하지 않은 것
)

// Place is somewhere memories apply to.
type Place struct {
	// ID is what an address names the place by (Identify). Under is the ID of the product the place belongs to,
	// "" for none.
	ID, Under string
	// Scope is the stored scope value (memory.Memory.Scope). It may hold a folder path: never put it in an address.
	Scope string
	Kind  PlaceKind
	// Name is the product, the repository or the folder with its computer, "" for PlaceAll and PlaceUnknown
	// (Label).
	Name  string
	Color string // #rrggbb
	under string // 제품의 scope
}

// Label is the name a page shows.
func (p Place) Label(say Say) string {
	switch p.Kind {
	case PlaceAll:
		return say("web.memory.place.all")
	case PlaceUnknown:
		return say("web.memory.place.unknown")
	}
	return p.Name
}

// PlaceID is the ID of the place of the stored scope in the space.
func PlaceID(space, scope string) string {
	sum := sha256.Sum256([]byte(space + "\x00" + scope))
	return hex.EncodeToString(sum[:3])
}

// Identify fills in ID and Under of places for the space and returns them.
func Identify(space string, places []Place) []Place {
	for i := range places {
		p := &places[i]
		p.ID = PlaceID(space, p.Scope)
		if p.under != "" {
			p.Under = PlaceID(space, p.under)
		}
	}
	return places
}

const (
	colorAll     = "#cbd7f0"
	colorRepo    = "#9aa6bd" // 제품이 없는 저장소와 폴더
	colorUnknown = "#8a93a6"
)

// Places are the places of ms: "all" first, then each product followed by its repositories and folders, then
// those of no product, then the unknown product. ms should hold every memory, the removed and superseded ones
// too: the colour of a product follows when it first appeared. pairs maps the key of a project scope to its
// product name, names a connection id (or the id of its computer) to its name. The IDs are left for Identify.
func Places(ms []memory.Memory, pairs, names map[string]string) []Place {
	first := map[string]int64{} // scope가 처음 생긴 때
	for _, m := range ms {
		if at, ok := first[m.Scope]; !ok || m.CreatedAt < at {
			first[m.Scope] = m.CreatedAt
		}
	}
	born := map[string]int64{} // 제품 이름이 처음 생긴 때: 제 기억과 짝지은 저장소의 기억
	var children []Place
	for scope, at := range first {
		product := place.ProductOf(scope)
		if key, ok := strings.CutPrefix(scope, "project:"); ok {
			p := Place{Scope: scope, Kind: PlaceRepo, Name: key, Color: colorRepo}
			if device, folder, ok := deviceFolder(key); ok {
				p.Kind, p.Name = PlaceFolder, base(folder)
				if name := cmp.Or(names[memory.DeviceConnection(device)], names[device]); name != "" {
					p.Name += " (" + name + ")"
				}
			} else if place.IsFolder(key) {
				p.Kind, p.Name = PlaceFolder, base(key)
			}
			if product = pairs[key]; product != "" {
				p.under = "product:" + product
			}
			children = append(children, p)
		}
		if product != "" {
			if was, ok := born[product]; !ok || at < was {
				born[product] = at
			}
		}
	}
	shortRepoNames(children)
	products := make([]string, 0, len(born))
	for name := range born {
		products = append(products, name)
	}
	slices.SortFunc(products, func(a, b string) int { return cmp.Or(cmp.Compare(born[a], born[b]), cmp.Compare(a, b)) })
	slices.SortFunc(children, func(a, b Place) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Scope, b.Scope)) })

	var out []Place
	if _, ok := first[place.ScopeGlobal]; ok {
		out = append(out, Place{Scope: place.ScopeGlobal, Kind: PlaceAll, Color: colorAll})
	}
	for i, name := range products {
		// 색의 각도를 황금각으로 나눠, 앞 제품의 색을 두고 몇 개든 는다.
		hue := math.Mod(float64(i)*137.5+217, 360)
		scope := "product:" + name
		out = append(out, Place{Scope: scope, Kind: PlaceProduct, Name: name, Color: hsl(hue, 0.85, 0.65)})
		for _, c := range children {
			if c.under == scope {
				c.Color = hsl(hue, 0.85, 0.77)
				out = append(out, c)
			}
		}
	}
	for _, c := range children {
		if c.under == "" {
			out = append(out, c)
		}
	}
	if _, ok := first[place.ScopeUnknown]; ok {
		out = append(out, Place{Scope: place.ScopeUnknown, Kind: PlaceUnknown, Color: colorUnknown})
	}
	return out
}

// deviceFolder는 place.DeviceKey(@<기기>/<폴더>)를 가른다.
func deviceFolder(key string) (device, folder string, ok bool) {
	rest, ok := strings.CutPrefix(key, "@")
	if !ok {
		return "", "", false
	}
	device, folder, ok = strings.Cut(rest, "/")
	return device, folder, ok
}

// base는 폴더의 마지막 이름이다.
func base(folder string) string {
	parts := strings.FieldsFunc(folder, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return folder
	}
	return parts[len(parts)-1]
}

// shortRepoNames는 저장소의 이름(원격 키)을 겹치지 않는 가장 짧은 뒤쪽 이름들로 바꾼다.
func shortRepoNames(ps []Place) {
	steps := func(key string) []string {
		return strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == ':' })
	}
	tail := func(key string, n int) string {
		s := steps(key)
		if n >= len(s) {
			return strings.Join(s, "/")
		}
		return strings.Join(s[len(s)-n:], "/")
	}
	var repos []int
	for i, p := range ps {
		if p.Kind == PlaceRepo {
			repos = append(repos, i)
		}
	}
	short := map[int]string{}
	for _, i := range repos {
		key := ps[i].Name
		for n := 1; ; n++ {
			name := tail(key, n)
			shared := slices.ContainsFunc(repos, func(j int) bool { return j != i && tail(ps[j].Name, n) == name })
			if !shared || n >= len(steps(key)) {
				short[i] = name
				break
			}
		}
	}
	for i, name := range short {
		ps[i].Name = name
	}
}

// hsl은 색상(도), 채도, 밝기를 #rrggbb로 바꾼다.
func hsl(h, s, l float64) string {
	c := (1 - math.Abs(2*l-1)) * s
	at := func(n float64) int {
		k := math.Mod(n+h/30, 12)
		return int(math.Round(255 * (l - c/2*max(-1, min(k-3, 9-k, 1)))))
	}
	return fmt.Sprintf("#%02x%02x%02x", at(0), at(8), at(4))
}
