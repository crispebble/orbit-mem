package server

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 이어진 기억의 작은 그래프: 이어진 기억이 있는 기억에만 자리가 있고, 그 아래 목록은 늘 있다. 자리의 단추는 그래프 화면의 그 기억이다.
func TestOrbit_이어진_기억이_있는_기억에만_작은_그래프의_자리가_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	one := w.aged(memory.KindFact, "하나", 10, 10)
	other := w.aged(memory.KindRule, "둘", 10, 10)
	alone := w.aged(memory.KindFact, "홀로", 10, 10)
	w.imports(who, one, other, alone)
	w.links(who, [2]memory.Memory{one, other})
	p := w.browser()

	page := p.get("/memories/"+one.ID, who.cookie)
	wantMemory(t, page, 200, `data-orbit="`+one.ID+`"`, `data-label="`, `href="/graph?at=`+one.ID+`"`, `aria-label="그래프에서 보기"`)
	noInline(t, "/memories/{id}", page.Body.String())
	body := page.Body.String()
	if box, list := strings.Index(body, `data-orbit=`), strings.Index(body, `<ul class="ties">`); box < 0 || list < box {
		t.Errorf("그래프의 자리 %d, 목록 %d: 자리가 목록 위여야 한다", box, list)
	}
	lacks(t, p.get("/memories/"+alone.ID, who.cookie), `data-orbit=`, `/graph?at=`)
}

// 그래프 화면에 점이 없는 기억(치운 것, 두 번 넘게 대체된 것)의 화면에는 자리와 「그래프에서 보기」가 처음부터 없고, 이어진 기억의
// 목록은 그대로다. 바로 대신된 옛 기억은 점이 있어 자리가 있다.
func TestOrbit_그래프에_점이_없는_기억의_화면에는_작은_그래프의_자리가_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	now := w.aged(memory.KindFact, "지금", 10, 10)
	old := w.aged(memory.KindFact, "옛", 20, 20, supersededBy(now.ID))
	older := w.aged(memory.KindFact, "더 옛", 30, 30, supersededBy(old.ID))
	gone := w.aged(memory.KindFact, "치움", 10, 10, removedState)
	w.imports(who, now, old, older, gone)
	w.links(who, [2]memory.Memory{now, gone})
	p := w.browser()
	for _, m := range []memory.Memory{now, old} {
		wantMemory(t, p.get("/memories/"+m.ID, who.cookie), 200, `data-orbit="`+m.ID+`"`, `href="/graph?at=`+m.ID+`"`)
	}
	for _, m := range []memory.Memory{older, gone} {
		page := p.get("/memories/"+m.ID, who.cookie)
		wantMemory(t, page, 200, `<ul class="ties">`, `id="tie-`+now.ID+`"`)
		lacks(t, page, `data-orbit=`, `/graph?at=`)
	}
}

// 작은 그래프의 스크립트는 기억 화면만 app.js 뒤에 defer로 싣는다.
func TestOrbit_기억_화면은_graph_js를_app_js_뒤에_늦춰_싣는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	const app, graph = `<script src="/app.js" defer></script>`, `<script src="/graph.js" defer></script>`
	w := newPublicWeb(t)
	who := w.someone("하영")
	one := w.aged(memory.KindFact, "하나", 10, 10)
	w.imports(who, one)
	p := w.browser()
	for _, path := range []string{"/memories", "/memories/" + one.ID, "/changes", "/graph"} {
		body := p.get(path, who.cookie).Body.String()
		if a, g := strings.Index(body, app), strings.Index(body, graph); a < 0 || g < a || strings.Count(body, graph) != 1 {
			t.Errorf("%s: app.js %d, graph.js %d", path, a, g)
		}
	}
	lacks(t, p.get("/connections", who.cookie), graph)
}

func TestOrbit_그래프의_메뉴에는_바뀐_것과_그_수가_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	one, other := w.aged(memory.KindFact, "하나", 1, 1), w.aged(memory.KindFact, "둘", 1, 1)
	w.imports(who, one, other)
	w.links(who, [2]memory.Memory{one, other}) // 이은 것이 "바뀐 것"의 한 줄이다
	p := w.browser()
	wantMemory(t, p.get("/graph", who.cookie), 200, `href="/changes"`, `id="menu-recent"`, `id="menu-current"`)
	wantMemory(t, p.get("/memories", who.cookie), 200, `href="/graph"`)
}

func TestReturnTo_그래프에서_고른_기억은_돌아올_주소에_남는다(t *testing.T) {
	s := &Server{memoryPaths: map[string]bool{"/graph": true}}
	for raw, want := range map[string]string{
		"/graph":                               "/graph",
		"/graph?at=m-0123456789ab":             "/graph?at=m-0123456789ab",
		"/graph?at=m-0123456789ab&q=%EB%B9%84": "/graph?at=m-0123456789ab",
		"/graph?at=//evil.example":             "/graph",
		"/graph?at=%3Cscript%3E":               "/graph",
	} {
		if got := s.returnTo(raw); got != want {
			t.Errorf("%q: %q, 바라는 것 %q", raw, got, want)
		}
	}
}
