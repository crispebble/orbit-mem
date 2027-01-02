package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// graphAnswer is the shape of /graph.json as the script of the page reads it.
type graphAnswer struct {
	Places []struct {
		ID, Name, Kind, Under, Color string
	}
	Memories []struct {
		ID, Title, Kind string
		In              int
		Made, At        int64
		Core, Old       bool
	}
	Lines []struct {
		Kind string
		Of   [][]any
	}
}

func (g graphAnswer) ids() (out []string) {
	for _, m := range g.Memories {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

// lines are the ends of the lines of kind, each as "id id".
func (g graphAnswer) lines(kind string) (out []string) {
	for _, l := range g.Lines {
		for _, x := range l.Of {
			if l.Kind == kind {
				out = append(out, g.Memories[int(x[0].(float64))].ID+" "+g.Memories[int(x[1].(float64))].ID)
			}
		}
	}
	return out
}

func sortedIDs(ms ...memory.Memory) (out []string) {
	for _, m := range ms {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

// wantData is a 200 answer of a route of data, with the headers of the pages of the memories and the mark of the account.
func wantData(t *testing.T, w *httptest.ResponseRecorder, who someone) {
	t.Helper()
	wantMemory(t, w, 200)
	if got := w.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("꼴 %q", got)
	}
	if got := w.Header().Get("Orbit-Account"); got != accountMark(who.ID) {
		t.Errorf("계정 표시 %q", got)
	}
}

func answered[T any](t *testing.T, w *httptest.ResponseRecorder) (out T) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %v\n%s", w.Code, err, w.Body)
	}
	return out
}

// links puts the links into the memories of who.
func (w *web) links(who someone, pairs ...[2]memory.Memory) {
	w.t.Helper()
	var in cloudapi.ImportIn
	for _, x := range pairs {
		in.Links = append(in.Links, cloudapi.ImportLink{From: x[0].ID, To: x[1].ID, Kind: "related", Note: "이은 까닭", Origin: memory.LinkOriginUser})
	}
	var out cloudapi.ImportOut
	if st, code := w.do("POST", cloudapi.PathImport, who.device, in, &out); st != 200 || out.Linked != len(pairs) {
		w.t.Fatal(st, code, out.Linked)
	}
}

func supersededBy(id string) func(*memory.Memory) {
	return func(m *memory.Memory) { m.State, m.SupersededBy = memory.StateSuperseded, id }
}

func removedState(m *memory.Memory) { m.State = memory.StateRemoved }

func TestGraph_선은_두_끝이_모두_있는_연결과_대체이고_빠진_기억과_본문은_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	now := w.aged(memory.KindFact, "지금 기억", 10, 10)
	other := w.aged(memory.KindRule, "다른 기억", 20, 20)
	old := w.aged(memory.KindFact, "옛 기억", 30, 30, supersededBy(now.ID))
	older := w.aged(memory.KindFact, "더 옛 기억", 40, 40, supersededBy(old.ID))
	gone := w.aged(memory.KindFact, "치운 기억", 50, 50, removedState)
	erased := w.aged(memory.KindFact, "지울 기억", 60, 60)
	w.imports(who, now, other, old, older, gone, erased)
	w.links(who, [2]memory.Memory{now, other}, [2]memory.Memory{now, gone}, [2]memory.Memory{other, older}, [2]memory.Memory{now, erased})
	var out cloudapi.ForgetOut
	if st, code := w.do("POST", cloudapi.PathForget, who.device, cloudapi.ForgetIn{IDs: []string{erased.ID}, Reason: "시험", Quote: "지워"}, &out); st != 200 {
		t.Fatal(st, code)
	}
	got := w.browser().get("/graph.json", who.cookie)
	wantData(t, got, who)
	g := answered[graphAnswer](t, got)
	if want := sortedIDs(now, other, old); !slices.Equal(g.ids(), want) {
		t.Errorf("점 %v, 바라는 것 %v", g.ids(), want)
	}
	if l := g.lines("link"); len(l) != 1 {
		t.Errorf("연결 %v", l)
	}
	if l := g.lines("replaced"); !slices.Equal(l, []string{old.ID + " " + now.ID}) {
		t.Errorf("대체 %v", l)
	}
	for _, body := range []string{now.Body, other.Body, old.Body, "치운 기억", "지울 기억"} {
		if strings.Contains(got.Body.String(), body) {
			t.Errorf("답에 %q가 있다", body)
		}
	}
}

// 색과 이름은 사이드바의 것과 같고, 폴더는 경로가 아니라 이름으로만 간다.
func TestGraph_적용_대상의_색과_이름은_사이드바와_같고_폴더_경로는_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	ms := []memory.Memory{
		w.aged(memory.KindFact, "모든 일의 기억", 40, 10),
		w.aged(memory.KindFact, "제품의 기억", 30, 10, inScope("product:orbit", "")),
		w.aged(memory.KindFact, "폴더의 기억", 20, 10, inScope("project:/home/ha/private-notes", "/home/ha/private-notes")),
		w.aged(memory.KindFact, "모르는 기억", 10, 10, inScope("product:?", "")),
	}
	w.imports(who, ms...)
	p := w.browser()
	got := p.get("/graph.json", who.cookie)
	g := answered[graphAnswer](t, got)
	if strings.Contains(got.Body.String(), "/home") {
		t.Errorf("폴더 경로가 있다: %s", got.Body)
	}
	var stored []memory.Memory // 옮기면 폴더의 적용 대상에 컴퓨터 표시가 붙는다
	w.store(who.User, func(st *memory.Store) (err error) {
		stored, err = st.List()
		return err
	})
	devices, err := w.accounts.Devices(who.ID)
	if err != nil || len(devices) != 1 {
		t.Fatal(devices, err)
	}
	want := memview.Identify(who.Space, memview.Places(stored, nil, map[string]string{devices[0].ID: devices[0].Name}))
	say := (&view{Lang: "ko"}).T
	if len(g.Places) != len(want) {
		t.Fatalf("적용 대상 %+v, 바라는 것 %+v", g.Places, want)
	}
	page := p.get("/graph", who.cookie).Body.String()
	for i, at := range want {
		x := g.Places[i]
		if x.ID != at.ID || x.Color != at.Color || x.Name != at.Label(say) || x.Name == "" {
			t.Errorf("적용 대상 %+v, 바라는 것 %+v", x, at)
		}
		if !strings.Contains(page, `href="/memories?in=`+at.ID+`"`) || !strings.Contains(page, ">"+x.Name+"<") {
			t.Errorf("사이드바에 %s(%s)가 없다", x.Name, at.ID)
		}
	}
}

func TestGraph_around는_두_걸음_안이고_남의_기억과_없는_기억과_지운_기억은_같은_빈_답이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who, them := w.someone("하영"), w.someone("민서")
	var chain []memory.Memory
	for _, title := range []string{"첫째", "둘째", "셋째", "넷째"} {
		chain = append(chain, w.aged(memory.KindFact, title, 10, 10))
	}
	erased := w.aged(memory.KindFact, "지울 기억", 10, 10)
	theirs := w.aged(memory.KindFact, "남의 비밀", 10, 10)
	w.imports(who, append(slices.Clone(chain), erased)...)
	w.imports(them, theirs)
	w.links(who, [2]memory.Memory{chain[0], chain[1]}, [2]memory.Memory{chain[1], chain[2]}, [2]memory.Memory{chain[2], chain[3]})
	var out cloudapi.ForgetOut
	if st, code := w.do("POST", cloudapi.PathForget, who.device, cloudapi.ForgetIn{IDs: []string{erased.ID}, Reason: "시험", Quote: "지워"}, &out); st != 200 {
		t.Fatal(st, code)
	}
	p := w.browser()
	near := p.get("/graph.json?around="+chain[0].ID, who.cookie)
	wantData(t, near, who)
	if got, want := answered[graphAnswer](t, near).ids(), sortedIDs(chain[:3]...); !slices.Equal(got, want) {
		t.Errorf("두 걸음 %v, 바라는 것 %v", got, want)
	}
	var first string
	for _, id := range []string{theirs.ID, "m-ffffffffffff", erased.ID, "x"} {
		got := p.get("/graph.json?around="+id, who.cookie)
		wantData(t, got, who)
		if first == "" {
			first = got.Body.String()
		}
		if got.Body.String() != first || strings.TrimSpace(first) != `{"places":[],"memories":[],"lines":[]}` {
			t.Errorf("around=%s: %s", id, got.Body)
		}
	}
}

// find is the ids the graph page lights up for words.
func (p *pages) find(who someone, words string) []string {
	p.t.Helper()
	got := p.post("/graph/find", who.cookie, url.Values{"q": {words}})
	wantData(p.t, got, who)
	out := answered[map[string][]string](p.t, got)
	if len(out) != 1 || out["ids"] == nil {
		p.t.Fatalf("%s", got.Body)
	}
	slices.Sort(out["ids"])
	return out["ids"]
}

func TestGraph_찾기는_본문까지_보고_그래프에_있는_id만_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who, them := w.someone("하영"), w.someone("민서")
	body := func(words string) func(*memory.Memory) { return func(m *memory.Memory) { m.Body = words } }
	now := w.aged(memory.KindFact, "지금 기억", 10, 10, body("본문에만 있는 자몽"))
	old := w.aged(memory.KindFact, "옛 기억", 30, 30, body("옛 자몽"), supersededBy(now.ID))
	older := w.aged(memory.KindFact, "더 옛 기억", 40, 40, body("더 옛 자몽"), supersededBy(old.ID))
	gone := w.aged(memory.KindFact, "치운 기억", 50, 50, body("치운 자몽"), removedState)
	quiet := w.aged(memory.KindFact, "상관없는 기억", 60, 60)
	w.imports(who, now, old, older, gone, quiet)
	w.imports(them, w.aged(memory.KindFact, "남의 기억", 10, 10, body("남의 자몽")))
	p := w.browser()
	if got, want := p.find(who, "자몽"), sortedIDs(now, old); !slices.Equal(got, want) {
		t.Errorf("찾은 것 %v, 바라는 것 %v", got, want)
	}
	for _, words := range []string{"", "   "} {
		if got := p.find(who, words); len(got) != 0 {
			t.Errorf("빈 찾는 말: %v", got)
		}
	}
	if log := w.log.String(); strings.Contains(log, "자몽") || !strings.Contains(log, "POST /graph/find") {
		t.Errorf("기록:\n%s", log)
	}
}

// 치는 동안(near가 비었음)에는 낱말이 맞는 것만, Enter(near=1)에는 비슷한 말로 맞는 것까지 켠다.
func TestGraph_Enter로_찾으면_비슷한_말까지_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	literal := w.aged(memory.KindFact, "배포 창", 100, 20)
	near := w.aged(memory.KindFact, "Deploy 시간", 100, 10)
	w.imports(who, literal, near)
	p := w.browser()
	for value, want := range map[string][]string{"": sortedIDs(literal), "1": sortedIDs(literal, near)} {
		got := p.post("/graph/find", who.cookie, url.Values{"q": {"배포"}, "near": {value}})
		wantData(t, got, who)
		ids := answered[map[string][]string](t, got)["ids"]
		slices.Sort(ids)
		if !slices.Equal(ids, want) {
			t.Errorf("near=%q: %v, 바라는 것 %v", value, ids, want)
		}
	}
}

// 문을 지난 뒤, 차례를 기다리는 사이에 로그인이 끝나도 스크립트는 401을 받는다.
func TestGraph_기다리는_사이에_로그인이_끝나면_스크립트는_401이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "배포 시간", 100, 10))
	p := w.browser()
	release, started := make(chan struct{}), make(chan struct{})
	go w.server.searches.run(context.Background(), searchKey(who.session()), func() { close(started); <-release })
	<-started
	found := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		found <- p.do(ask{method: "POST", path: "/graph/find", cookie: who.cookie, form: url.Values{"q": {"배포"}},
			change: func(r *http.Request) { r.Header.Set("Orbit-Script", "1") }})
	}()
	waitingIn(t, &w.server.searches, searchKey(who.session()), nil)
	p.post("/logout", who.cookie, nil)
	close(release)
	if got := <-found; got.Code != 401 || got.Body.Len() != 0 {
		t.Errorf("%d %q", got.Code, got.Body)
	}
}

// 목록의 한도(60)는 그래프의 점에 걸지 않는다: 점은 모두 켜져야 한다.
func TestGraph_찾기는_목록의_한도보다_많아도_모두_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	var ms []memory.Memory
	for i := range searchMost + 5 {
		ms = append(ms, w.aged(memory.KindFact, fmt.Sprintf("자몽 기억 %d", i), 10, 10))
	}
	w.imports(who, ms...)
	if got := w.browser().find(who, "자몽"); len(got) != len(ms) {
		t.Errorf("%d개, 바라는 것 %d개", len(got), len(ms))
	}
}

func TestGraph_찾기는_목록의_찾기와_같은_차례표를_지난다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "배포 시간", 100, 10))
	p := w.browser()
	release, started := make(chan struct{}), make(chan struct{})
	go w.server.searches.run(context.Background(), searchKey(who.session()), func() { close(started); <-release })
	<-started
	search := func(path string) chan *httptest.ResponseRecorder {
		out := make(chan *httptest.ResponseRecorder, 1)
		go func() { out <- p.post(path, who.cookie, url.Values{"q": {"배포"}}) }()
		return out
	}
	first := search("/graph/find")
	waiting := waitingIn(t, &w.server.searches, searchKey(who.session()), nil)
	second := search("/memories")
	waitingIn(t, &w.server.searches, searchKey(who.session()), waiting)
	if got := <-first; got.Code != http.StatusNoContent || got.Body.Len() != 0 {
		t.Errorf("밀려난 찾기: %d %q", got.Code, got.Body)
	}
	close(release)
	wantMemory(t, <-second, 200)
}

func TestGraph_화면은_틀과_그래프의_자리와_목록_링크와_글을_갖는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "기억", 10, 10))
	p := w.browser()
	page := p.get("/graph", who.cookie)
	wantMemory(t, page, 200, `data-part="nav"`, `data-part="notice"`, `id="graph" data-src="/graph.json" data-find="/graph/find"`,
		`id="graph-list" href="/memories"`, `href="/graph" aria-current="page"`, `data-account="`+accountMark(who.ID)+`"`,
		`data-failed="`, `data-search="`, `data-found="{n}개"`, `data-canvas="`, `data-close="`, `data-open="`, `data-ties="`,
		`data-no-ties="`, `data-zoom-in="`, `data-zoom-out="`, `data-fit="`, `data-play="`, `data-pause="`, `data-time="`,
		`data-today="`, `data-zones="`, `/memory.css`)
	noInline(t, "/graph", page.Body.String())
	if !strings.Contains(page.Body.String(), `<script src="/graph.js" defer></script>`) {
		t.Error("그래프 스크립트가 없다")
	}
	script := p.get("/graph.js", nil)
	if got := script.Header(); script.Code != 200 || got.Get("Content-Type") != "text/javascript; charset=utf-8" || got.Get("ETag") == "" {
		t.Errorf("/graph.js %d %v", script.Code, got)
	}
	english := p.do(ask{method: "GET", path: "/graph", cookie: who.cookie, lang: "en"})
	wantMemory(t, english, 200, `data-found="{n} found"`)
}

func TestGraph_기억이_없으면_빈_그래프이고_화면은_연결을_안내한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, publicURL)
	u, cookie := p.signedIn("하영")
	who := someone{User: u, cookie: cookie}
	got := p.get("/graph.json", cookie)
	wantData(t, got, who)
	if strings.TrimSpace(got.Body.String()) != `{"places":[],"memories":[],"lines":[]}` {
		t.Errorf("빈 계정: %s", got.Body)
	}
	if ids := p.find(who, "무엇"); len(ids) != 0 {
		t.Errorf("빈 계정에서 찾기 %v", ids)
	}
	page := p.get("/graph", cookie)
	wantMemory(t, page, 200, "아직 기억이 없습니다", "orbit-mem login "+publicURL, `href="/connections"`, `id="menu-open"`)
	lacks(t, page, `id="graph"`, `data-src=`)
}

// 못 여는 기억 DB: 자료의 길은 본문 없는 500이고, 화면은 다시 읽기를 말한다. 연결 관리는 된다.
func TestGraph_저장소를_열_수_없으면_자료는_본문_없는_500이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	const text = "기록에없을글"
	w := newPublicWeb(t)
	who := w.someone("하영")
	dir := filepath.Join(w.server.spaces.dir, "spaces", who.Space)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.db"), []byte(strings.Repeat(text, 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	p := w.browser()
	for name, got := range map[string]*httptest.ResponseRecorder{
		"자료": p.get("/graph.json", who.cookie),
		"찾기": p.post("/graph/find", who.cookie, url.Values{"q": {"찾는말"}}),
	} {
		wantMemory(t, got, 500)
		if got.Body.Len() != 0 {
			t.Errorf("%s: %s", name, got.Body)
		}
	}
	wantMemory(t, p.get("/graph", who.cookie), 500, "기억을 읽지 못했습니다", `href="/graph"`)
	wantPage(t, p.get("/connections", who.cookie), 200, `action="/logout"`)
	if log := w.log.String(); !strings.Contains(log, "memories:") || strings.Contains(log, text) || strings.Contains(log, "찾는말") {
		t.Errorf("기록:\n%s", log)
	}
}

func TestGraph_로그인이_없으면_스크립트에는_401이고_사람은_로그인으로_간다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	p := newPages(t, publicURL)
	script := func(r *http.Request) { r.Header.Set("Orbit-Script", "1") }
	for _, a := range []ask{{method: "GET", path: "/graph.json"}, {method: "POST", path: "/graph/find", form: url.Values{"q": {"x"}}}} {
		a.change = script
		if got := p.do(a); got.Code != 401 || got.Body.Len() != 0 {
			t.Errorf("%s: %d %q", a.path, got.Code, got.Body)
		}
	}
	if got := location(p.get("/graph", nil)); got != "303 /login?next=%2Fgraph" {
		t.Errorf("화면: %s", got)
	}
}

func TestGraph_자료는_브라우저가_받으면_압축한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	m := w.aged(memory.KindFact, "압축할 기억", 10, 10)
	w.imports(who, m)
	got := w.browser().do(ask{method: "GET", path: "/graph.json", cookie: who.cookie,
		change: func(r *http.Request) { r.Header.Set("Accept-Encoding", "gzip, br") }})
	wantData(t, got, who)
	if got.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("압축하지 않았다: %v", got.Header())
	}
	z, err := gzip.NewReader(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil || !strings.Contains(string(b), m.ID) {
		t.Errorf("%v %s", err, b)
	}
}

// 기억의 글은 글자로만 화면에 넣고, 서버에 묻는 일은 window.orbitMem만 한다(로그인, 계정, 끊김을 한 곳에서 본다).
func TestGraph_스크립트는_글을_HTML로_넣지_않고_스스로_묻지_않는다(t *testing.T) {
	b, err := pageFiles.ReadFile("web/graph.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "createContextualFragment",
		"DOMParser", "fetch(", "XMLHttpRequest", `setAttribute('style'`} {
		if strings.Contains(string(b), name) {
			t.Errorf("web/graph.js에 %q가 있다", name)
		}
	}
	if i := strings.IndexFunc(string(noComments(b)), func(r rune) bool { return unicode.Is(unicode.Hangul, r) }); i >= 0 {
		t.Error("web/graph.js에 사람이 읽는 글이 있다: 글은 #words에서 읽는다")
	}
}

// noComments is b without its line comments.
func noComments(b []byte) []byte {
	return regexp.MustCompile(`(?m)(^|\s)//.*$|(?s)/\*.*?\*/`).ReplaceAll(b, nil)
}

// 그래프의 날짜는 다른 화면의 때와 같은 시간대다. 화면이 그 이름과, 브라우저가 이름을 모를 때 쓸 지금의 차이(분)를 준다.
func TestGraph_화면은_서버의_시간대를_알려_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "기억", 10, 10))
	now := w.accounts.Now
	w.accounts.Now = func() time.Time { return now().In(seoul) }
	wantMemory(t, w.browser().get("/graph", who.cookie), 200, `data-tz="Asia/Seoul" data-tz-offset="540"`)
}

func TestZoneName_브라우저가_아는_이름을_찾는다(t *testing.T) {
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TZ", ":America/New_York")
	for loc, want := range map[*time.Location]string{seoul: "Asia/Seoul", time.UTC: "UTC", time.Local: "America/New_York"} {
		if got := zoneName(loc); got != want && !(loc == time.Local && loc.String() != "Local") {
			t.Errorf("%s: %q, 바라는 것 %q", loc, got, want)
		}
	}
}

// 스크립트나 캔버스를 쓸 수 없는 화면은 빈 상태와 같은 모양으로 까닭과 모든 기억 단추를 보인다.
func TestGraph_그리지_못하는_화면은_까닭과_목록_단추를_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "기억", 10, 10))
	page := w.browser().get("/graph", who.cookie)
	wantMemory(t, page, 200, `<section class="plate mblank gfallback">`, "<h2>그래프를 그릴 수 없습니다</h2>",
		"<p>스크립트와 캔버스를 쓸 수 있는 브라우저에서 보입니다.</p>", `<a class="button" id="graph-list" href="/memories">`)
}
