package server

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

var rowIDs = regexp.MustCompile(`id="row-(m-[0-9a-f]+)"`)

// listed are the ids of the memories of the list of a page, in order.
func listed(w *httptest.ResponseRecorder) (out []string) {
	for _, m := range rowIDs.FindAllStringSubmatch(w.Body.String(), -1) {
		out = append(out, m[1])
	}
	return out
}

// aged is a memory as a computer moves it to the server: born and changed are milliseconds before now.
func (w *web) aged(kind, title string, born, changed int64, with ...func(*memory.Memory)) memory.Memory {
	now := w.clock.t.UnixMilli()
	m := memory.Memory{ID: memory.NewID("m-"), Kind: kind, Scope: memory.ScopeGlobal, State: memory.StateCurrent,
		Title: title, Body: title + "의 본문.", Version: 1, CreatedAt: now - born, UpdatedAt: now - changed}
	for _, f := range with {
		f(&m)
	}
	return m
}

func quoted(words string) func(*memory.Memory) {
	return func(m *memory.Memory) {
		m.Sources = append(m.Sources, memory.Source{Kind: memory.SourceQuote, Excerpt: words, At: m.CreatedAt})
	}
}

func fromOutside(ref string) func(*memory.Memory) {
	return func(m *memory.Memory) {
		m.Sources = append(m.Sources, memory.Source{Kind: memory.SourceFile, Ref: ref, Trust: memory.TrustUntrusted, At: m.CreatedAt})
	}
}

func inScope(scope, project string) func(*memory.Memory) {
	return func(m *memory.Memory) { m.Scope, m.Project = scope, project }
}

// wantMemory is wantPage for an answer of a route of the memories, which may run the scripts of this server.
func wantMemory(t *testing.T, w *httptest.ResponseRecorder, status int, texts ...string) {
	t.Helper()
	if w.Code != status {
		t.Errorf("상태 %d, 바라는 것 %d", w.Code, status)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != memoryCSP {
		t.Errorf("보안 설정 %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q", got)
	}
	for _, text := range texts {
		if !strings.Contains(w.Body.String(), text) {
			t.Errorf("글 %q가 없다:\n%s", text, w.Body)
		}
	}
}

// wantRows는 목록에 want의 기억만 그 차례로 있는지 본다.
func wantRows(t *testing.T, what string, w *httptest.ResponseRecorder, want ...memory.Memory) {
	t.Helper()
	wantMemory(t, w, 200)
	var ids, titles, got []string
	byID := map[string]string{}
	for _, m := range want {
		ids, titles = append(ids, m.ID), append(titles, m.Title)
		byID[m.ID] = m.Title
	}
	for _, id := range listed(w) {
		got = append(got, byID[id])
	}
	if !slices.Equal(listed(w), ids) {
		t.Errorf("%s: %q %v, 바라는 것 %q", what, got, listed(w), titles)
	}
}

func TestMemories_거르기와_순서마다_맞는_기억만_나온다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	const hour = 3600_000
	pinned := w.aged(memory.KindRule, "다 규칙", 30*hour, 1*hour, func(m *memory.Memory) { m.Pinned = true })
	// 핵심에 올리면 고친 때가 옮긴 때가 되므로 핵심 규칙은 늘 가장 최근에 바뀐 것이다.
	said := w.aged(memory.KindFact, "가 사실", 10*hour, 2*hour, quoted("이건 꼭 기억해"))
	outside := w.aged(memory.KindLesson, "나 교훈", 20*hour, 3*hour, fromOutside("https://example.com/guide"),
		inScope("project:github.com/acme/web", "github.com/acme/web"))
	removed := w.aged(memory.KindDecision, "라 치움", 40*hour, 30*time.Minute.Milliseconds(), func(m *memory.Memory) { m.State = memory.StateRemoved })
	replaced := w.aged(memory.KindFact, "마 옛 사실", 50*hour, 90*time.Minute.Milliseconds(), func(m *memory.Memory) {
		m.State, m.SupersededBy = memory.StateSuperseded, said.ID
	})
	w.imports(who, pinned, said, outside, removed, replaced)
	p := w.browser()

	wantRows(t, "처음", p.get("/memories", who.cookie), pinned, said, outside)
	for name, c := range map[string]struct {
		form url.Values
		want []memory.Memory
	}{
		"저장한 차례":      {url.Values{"order": {"born"}}, []memory.Memory{said, outside, pinned}},
		"제목 차례":       {url.Values{"order": {"title"}}, []memory.Memory{said, outside, pinned}},
		"지난 것":        {url.Values{"status": {"past"}}, []memory.Memory{removed, replaced}},
		"모두":          {url.Values{"status": {"all"}}, []memory.Memory{pinned, removed, replaced, said, outside}},
		"종류":          {url.Values{"kind": {"fact"}}, []memory.Memory{said}},
		"종류와 상태":      {url.Values{"kind": {"fact"}, "status": {"all"}}, []memory.Memory{replaced, said}},
		"핵심만":         {url.Values{"only": {"pinned"}}, []memory.Memory{pinned}},
		"내가 한 말만":     {url.Values{"only": {"owner"}}, []memory.Memory{said}},
		"바깥 글만":       {url.Values{"only": {"outside"}}, []memory.Memory{outside}},
		"모르는 값은 처음 값": {url.Values{"kind": {"x"}, "status": {"x"}, "only": {"x"}, "order": {"x"}, "in": {"x"}, "n": {"-1"}}, []memory.Memory{pinned, said, outside}},
		// 폼은 지금 값을 숨은 칸에 담고 그 뒤에 누른 단추의 값을 보낸다.
		"뒤의 값이 이긴다": {url.Values{"kind": {"fact", "rule"}}, []memory.Memory{pinned}},
	} {
		wantRows(t, name, p.post("/memories", who.cookie, c.form), c.want...)
	}
	// 조건에 맞는 것이 없으면 그렇다고 말하고 조건을 지우는 길을 준다.
	wantMemory(t, p.post("/memories", who.cookie, url.Values{"kind": {"rule"}, "only": {"owner"}}), 200,
		"고른 조건에 맞는 기억이 없습니다", "조건 지우기", `href="/memories"`)
	// 스크립트가 없는 폼이다: 거르기 값이 다시 폼에 담긴다.
	wantMemory(t, p.post("/memories", who.cookie, url.Values{"kind": {"fact"}, "order": {"born"}}), 200,
		`<input type="hidden" name="kind" value="fact">`, `<input type="hidden" name="order" value="born">`)
}

func TestMemories_적용_대상은_제품에_저장소를_담는다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	const repo = "github.com/acme/bookmark-web"
	all := w.aged(memory.KindFact, "모든 일의 기억", 5000, 100)
	product := w.aged(memory.KindFact, "제품의 기억", 5000, 200, inScope("product:bookmark", ""))
	inRepo := w.aged(memory.KindFact, "저장소의 기억", 5000, 300, inScope("project:"+repo, repo))
	gone := w.aged(memory.KindFact, "치운 저장소 기억", 5000, 400, inScope("project:"+repo, repo), func(m *memory.Memory) { m.State = memory.StateRemoved })
	w.imports(who, all, product, inRepo, gone)
	id, err := w.accounts.Authenticate(who.device)
	if err != nil {
		t.Fatal(err)
	}
	say(t, w.accounts, id, map[string]string{repo: "bookmark"})
	p := w.browser()
	shop := memview.PlaceID(who.Space, "product:bookmark")
	web := memview.PlaceID(who.Space, "project:"+repo)

	first := p.get("/memories", who.cookie)
	wantMemory(t, first, 200, "어디에 쓰는가",
		`href="/memories?in=`+memview.PlaceID(who.Space, memory.ScopeGlobal)+`"`, `href="/memories?in=`+shop+`"`, `href="/memories?in=`+web+`"`)
	// 제품의 수는 저장소의 것을 더한 지금 쓰는 기억의 수다.
	if !regexp.MustCompile(`href="/memories\?in=` + shop + `"[^>]*>(?:<[^a/][^>]*>|</[^a][^>]*>|[^<])*?<small class="count">2</small>`).MatchString(first.Body.String()) {
		t.Errorf("제품의 수:\n%s", first.Body)
	}
	at := p.get("/memories?in="+shop, who.cookie)
	wantRows(t, "제품", at, product, inRepo)
	wantMemory(t, at, 200, `href="/memories/`+inRepo.ID+`?in=`+shop+`"`, `<input type="hidden" name="in" value="`+shop+`">`)
	wantRows(t, "저장소", p.get("/memories?in="+web, who.cookie), inRepo)
	wantRows(t, "저장소의 지난 것", p.post("/memories", who.cookie, url.Values{"in": {web}, "status": {"past"}}), gone)
}

func TestMemories_찾기는_거른_뒤에_60개까지_보인다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	var facts, rules []memory.Memory
	for i := range 70 {
		facts = append(facts, w.aged(memory.KindFact, fmt.Sprintf("배포 배포 %02d", i), 100_000, int64(i+1)*1000))
	}
	for i := range 3 {
		rules = append(rules, w.aged(memory.KindRule, fmt.Sprintf("금요일 규칙 %d", i), 100_000, int64(100+i)*1000,
			func(m *memory.Memory) {
				m.Body = "금요일에는 " + strings.Repeat("다른 말을 길게 적고 ", 30) + "배포 하지 않는다."
			}))
	}
	w.imports(who, append(slices.Clone(facts), rules...)...)
	p := w.browser()

	first := p.post("/memories", who.cookie, url.Values{"q": {"배포"}})
	if got := listed(first); len(got) != 50 {
		t.Errorf("첫 쪽 %d개", len(got))
	}
	wantMemory(t, first, 200, "10개 남음")
	all := p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "n": {"100"}})
	if got := listed(all); len(got) != 60 {
		t.Errorf("찾은 것 %d개, 바라는 것 60", len(got))
	}
	lacks(t, all, "개 남음")
	// 60개를 먼저 자르면 뒤에 있는 규칙이 사라진다.
	wantRows(t, "종류로 거른 찾기", p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "kind": {"rule"}}), rules...)
}

func TestMemories_50개_더_보기는_빠지거나_겹치지_않는다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	var ms []memory.Memory
	for i := range 120 {
		ms = append(ms, w.aged(memory.KindFact, fmt.Sprintf("사실 %03d", i), 1_000_000, int64(i+1)*1000))
	}
	w.imports(who, ms...)
	p := w.browser()
	first := p.get("/memories", who.cookie)
	wantRows(t, "첫 쪽", first, ms[:50]...)
	wantMemory(t, first, 200, "70개 남음", `name="n" value="100"`)
	wantRows(t, "두 번째", p.post("/memories", who.cookie, url.Values{"n": {"100"}}), ms[:100]...)
	last := p.post("/memories", who.cookie, url.Values{"n": {"150"}})
	wantRows(t, "끝", last, ms...)
	lacks(t, last, "개 남음")
	// 첫 쪽 밖의 기억을 열면 곁의 목록이 그 기억까지 편다.
	at := p.get("/memories/"+ms[70].ID, who.cookie)
	wantRows(t, "71번째를 열 때", at, ms[:100]...)
	wantMemory(t, at, 200, "71 / 120", `href="/memories/`+ms[69].ID+`"`, `href="/memories/`+ms[71].ID+`"`)
}

func TestMemories_기억의_글은_글자로만_나온다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	long := strings.Repeat("긴제목", 66) + "끝끝" // 200자
	unbroken := strings.Repeat("띄어쓰기없는본문", 300)
	tag := w.aged(memory.KindFact, `<img src=x onerror=alert(1)> 태그 글`, 100, 10, func(m *memory.Memory) {
		m.Body, m.Tags = "<script>alert(1)</script>\n\n**굵게** https://example.com/x", []string{"<b>태그</b>"}
	})
	big := w.aged(memory.KindFact, long, 100, 20, func(m *memory.Memory) { m.Body = unbroken })
	w.imports(who, tag, big)
	p := w.browser()
	for _, at := range []string{"/memories", "/memories/" + tag.ID, "/memories/" + big.ID} {
		page := p.get(at, who.cookie)
		wantMemory(t, page, 200, long)
		noInline(t, at, page.Body.String())
		lacks(t, page, "<b>태그", "<strong>", `href="https://example.com/x"`)
	}
	wantMemory(t, p.get("/memories/"+tag.ID, who.cookie), 200,
		"&lt;script&gt;alert(1)&lt;/script&gt;\n\n**굵게** https://example.com/x", "&lt;img src=x onerror=alert(1)&gt; 태그 글", "#&lt;b&gt;태그&lt;/b&gt;")
	wantMemory(t, p.get("/memories/"+big.ID, who.cookie), 200, unbroken)
}

func TestMemories_기한_지남과_바깥_글과_내가_한_말을_알린다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	old := w.aged(memory.KindFact, "기한이 지난 기억", 100_000_000, 90_000_000, func(m *memory.Memory) {
		m.Retention, m.ExpiresAt = memory.RetentionVolatile, w.clock.t.UnixMilli()-1
	})
	outside := w.aged(memory.KindFact, "바깥에서 읽은 기억", 100, 20, fromOutside("https://example.com/guide"))
	said := w.aged(memory.KindRule, "내가 말한 규칙", 100, 30, quoted("금요일에는 배포하지 마"), quoted("금요일에는 배포하지 마"))
	w.imports(who, old, outside, said)
	p := w.browser()
	list := p.get("/memories", who.cookie)
	wantMemory(t, list, 200, "기한 지남", "바깥 글")

	wantMemory(t, p.get("/memories/"+old.ID, who.cookie), 200, "기한 지남")
	page := p.get("/memories/"+outside.ID, who.cookie)
	wantMemory(t, page, 200, "바깥에서 온 글", "https://example.com/guide에서 읽은 것이라 사실인지 확인되지 않았습니다")
	lacks(t, page, "내가 한 말</span>")
	page = p.get("/memories/"+said.ID, who.cookie)
	wantMemory(t, page, 200, "내가 한 말</span>")
	// 같은 출처가 둘이어도 한 번만 보인다.
	if n := strings.Count(page.Body.String(), "<q>금요일에는 배포하지 마</q>"); n != 1 {
		t.Errorf("같은 말이 %d번 나왔다", n)
	}
	lacks(t, page, "확인되지 않았습니다")
}

func TestMemories_기억_하나는_이어진_기억과_이력을_보인다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	id, ch := w.save(who.device, "배포 시간은 오전 10시다", "배포 시간")
	w.clock.t = w.clock.t.Add(time.Minute)
	var out cloudapi.CallOut
	if st, code := w.tool(who.device, callBody(t, "memory_update", map[string]any{"id": id, "body": "배포 시간은 오후 2시다.", "version": 1}), &out); st != 200 || out.Error != nil {
		t.Fatal(st, code, out.Error, ch)
	}
	old := w.aged(memory.KindFact, "옛 배포 시간", 100_000, 50_000, func(m *memory.Memory) { m.State, m.SupersededBy = memory.StateSuperseded, id })
	peer := w.aged(memory.KindLesson, "배포 전에 백업한다", 100_000, 40_000)
	dropped := w.aged(memory.KindLesson, "치운 이웃", 100_000, 30_000, func(m *memory.Memory) { m.State = memory.StateRemoved })
	var imported cloudapi.ImportOut
	if st, code := w.do("POST", cloudapi.PathImport, who.device, cloudapi.ImportIn{Memories: []memory.Memory{old, peer, dropped}, Links: []cloudapi.ImportLink{
		{From: id, To: peer.ID, Note: "배포 전에 할 일", Origin: "user"}, {From: id, To: dropped.ID, Note: "치운 것과의 연결", Origin: "user"},
	}}, &imported); st != 200 || imported.Linked != 2 {
		t.Fatal(st, code, imported)
	}
	p := w.browser()
	page := p.get("/memories/"+id, who.cookie)
	wantMemory(t, page, 200, "이어진 기억",
		`href="/memories/`+peer.ID+`"`, "배포 전에 할 일",
		`href="/memories/`+old.ID+`"`, "이 기억이 대신한 옛 기억입니다",
		"이력", "버전 2개", "버전 2", "버전 1", "바뀐 곳", "<del>오전 10시다", "<ins>오후 2시다", "고쳤습니다", "저장했습니다", "하영")
	lacks(t, page, "치운 것과의 연결", "완전히 지운")
	// 대체된 옛 기억은 지금 기억을 가리키고, 앞뒤로 가기가 없다.
	page = p.get("/memories/"+old.ID, who.cookie)
	wantMemory(t, page, 200, "새 기억으로 대체되어 AI가 떠올리지 않습니다", "이 기억을 대신하는 지금 기억입니다", `href="/memories/`+id+`"`, "이어진 기억")
	wantMemory(t, p.get("/memories/"+dropped.ID, who.cookie), 200, "치운 기억이라 AI가 떠올리지 않습니다")
	// 읽기만 한다: 쓰는 단추를 아직 내지 않는다.
	for _, at := range []string{"/memories/" + id, "/memories/" + old.ID} {
		lacks(t, p.get(at, who.cookie), "되돌리기", "되살리기", "다시 적용")
	}
}

// named is a computer of who with a name of its own.
func (w *web) named(who someone, name string) *computer {
	w.t.Helper()
	var out cloudapi.ConnectOut
	if st, code := w.do("POST", cloudapi.PathConnect, "", cloudapi.ConnectIn{Code: newCode(w.t, w.accounts, who.ID), Name: name}, &out); st != 200 {
		w.t.Fatal(st, code)
	}
	return &computer{w: w, user: who.User, token: out.Token, dev: Device{ID: out.Device}}
}

// 늦게 온 쓰기가 밀리면 저장소는 밀린 글의 버전과 함께, 지금 글 그대로인 버전을 그 컴퓨터의 이름으로 하나 더 남긴다.
func TestMemories_밀린_글은_한_줄이고_글을_쓴_곳은_바뀌지_않는다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	laptop, desk := w.named(who, "거실 노트북"), w.named(who, "서재 컴퓨터")
	id := madeID(t, laptop.send(laptop.make("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")), time.Second))
	laptop.sync()
	desk.sync()
	late := desk.make("memory_update", edit(id, "지운 것은 7일 동안 둔다."))
	w.later(time.Hour)
	laptop.sent(laptop.make("memory_update", edit(id, "지운 것은 30일 동안 둔다.")), memory.LateApplied)
	desk.send(late, time.Second)

	page := w.browser().get("/memories/"+id, who.cookie)
	wantMemory(t, page, 200, "버전 2개", "두 글")
	lacks(t, page, "버전 3", "버전 4")
	body := page.Body.String()
	for what, form := range map[string]string{
		"지금 버전": `버전 2</b><span class="tag">지금</span><span>[^<]*거실 노트북`,
		"밀린 글":  `고쳤지만 쓰이지 않았습니다</b><span>[^<]*서재 컴퓨터`,
		"제목 아래": `<p class="when">[^<]*거실 노트북`,
	} {
		if !regexp.MustCompile(form).MatchString(body) {
			t.Errorf("%s: %s가 없다:\n%s", what, form, body[strings.Index(body, `<article`):])
		}
	}
	if n := strings.Count(body, `class="tag">지금</span>`); n != 1 {
		t.Errorf("지금인 버전 %d개", n)
	}
}

// 스크립트(app.js)는 이 표시만 보고 화면의 부분을 바꿔 끼운다.
func TestMemories_스크립트가_바꿔_끼울_자리를_표시한다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	a, b := w.aged(memory.KindFact, "하나", 10, 10), w.aged(memory.KindFact, "둘", 20, 20)
	w.imports(who, a, b)
	p := w.browser()
	place := memview.PlaceID(who.Space, memory.ScopeGlobal)
	page := p.get("/memories/"+a.ID, who.cookie)
	wantMemory(t, page, 200,
		`data-part="nav"`, `data-part="list"`, `data-part="notice"`, `data-part="memory"`, `data-scroll="list"`, `data-scroll="memory"`,
		`id="words" data-failed="`, `action="/memories" data-swap="list notice"`,
		`id="place-`+place+`" href="/memories?in=`+place+`" data-swap="nav list memory notice"`,
		`id="row-`+b.ID+`" href="/memories/`+b.ID+`" data-swap="memory notice"`,
		`<h1 id="list-title" tabindex="-1"`, `<h1 id="memory-title" tabindex="-1"`)
	// 적용 대상은 기억 화면에만 있다.
	lacks(t, p.get("/connections", who.cookie), `class="places"`, place)
}

// 폴더에 묶인 기억의 범위에는 그 컴퓨터의 경로가 든다. 주소에는 Place.ID만 둔다.
func TestMemories_폴더_경로는_주소에_없다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	m := w.aged(memory.KindFact, "폴더의 기억", 10, 10, inScope("project:/home/ha/private-notes", "/home/ha/private-notes"))
	w.imports(who, m)
	p := w.browser()
	address := regexp.MustCompile(`(href|action)="[^"]*"`)
	list := p.get("/memories", who.cookie)
	wantRows(t, "폴더", list, m)
	at := regexp.MustCompile(`href="(/memories\?in=[0-9a-f]+)"`).FindStringSubmatch(list.Body.String())
	if at == nil {
		t.Fatal("적용 대상의 주소가 없다:", list.Body)
	}
	for _, path := range []string{"/memories", "/memories/" + m.ID, at[1]} {
		page := p.get(path, who.cookie)
		wantMemory(t, page, 200, "private-notes") // 이름은 글로 보인다
		for _, a := range address.FindAllString(page.Body.String(), -1) {
			if strings.Contains(a, "private-notes") || strings.Contains(a, "home") {
				t.Errorf("%s: 폴더 경로가 주소에 있다: %s", path, a)
			}
		}
	}
}

func TestMemories_저장소를_열_수_없으면_다시_읽기를_보이고_연결_관리는_된다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	dir := filepath.Join(w.server.spaces.dir, "spaces", who.Space)
	if err := errors.Join(os.MkdirAll(dir, 0o700),
		os.WriteFile(filepath.Join(dir, "memory.db"), []byte(strings.Repeat("DB가 아니다", 100)), 0o600)); err != nil {
		t.Fatal(err)
	}
	p := w.browser()
	wantMemory(t, p.get("/memories", who.cookie), 500, "기억을 읽지 못했습니다", `href="/memories"`, "다시 열기")
	wantPage(t, p.get("/connections", who.cookie), 200, `action="/logout"`)
}

func TestMemories_없는_기억은_404다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "있는 기억", 10, 10))
	p := w.browser()
	for _, at := range []string{"/memories/m-ffffffffffff", "/memories/x", "/memories/m-1%0d%0a"} {
		wantMemory(t, p.get(at, who.cookie), 404, "그런 기억이 없습니다", `href="/memories"`)
	}
}

// 기억이 하나도 없는 계정에는 이 서버에서 되는 연결 방법만 보인다.
func TestMemories_기억이_없으면_되는_연결_방법만_안내한다(t *testing.T) {
	for name, c := range map[string]struct {
		address     string
		opts        []Option
		want, never []string
	}{
		"https":  {publicURL, nil, []string{"orbit-mem login " + publicURL, publicURL + "/mcp"}, []string{"0.29.0", "암호화되지 않습니다"}},
		"앱을 끔":   {publicURL, []Option{WithoutApps()}, []string{"orbit-mem login " + publicURL}, []string{"/mcp", "claude.ai"}},
		"http":   {"http://mem.example.com", nil, []string{"orbit-mem login http://mem.example.com", "0.29.0", "암호화되지 않습니다"}, []string{"/mcp", "claude.ai"}},
		"이 컴퓨터만": {"http://127.0.0.1:8377", nil, []string{"이 서버를 켠 컴퓨터의 터미널"}, []string{"/mcp", "claude.ai", "0.29.0", "암호화되지 않습니다"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPages(t, c.address, c.opts...)
			_, cookie := p.signedIn("하영")
			page := p.get("/memories", cookie)
			wantMemory(t, page, 200, append(c.want, "아직 기억이 없습니다", `href="/connections"`, `id="menu-open"`)...)
			lacks(t, page, c.never...)
			lacks(t, page, `name="q"`)
		})
	}
}

// 기억이 있어도 암호화되지 않은 주소는 알린다.
func TestMemories_암호화되지_않은_주소를_알린다(t *testing.T) {
	public, err := ParsePublicURL("http://mem.example.com")
	if err != nil {
		t.Fatal(err)
	}
	w := newWeb(t, WithPublicURL(public))
	w.host = "mem.example.com"
	who := w.someone("하영")
	w.imports(who, fact("있는 기억"))
	wantMemory(t, w.browser().get("/memories", who.cookie), 200, "있는 기억", "암호화되지 않습니다")
}

// 찾기는 낱말이 그대로 든 곳만 표시하고, 비슷한 말로 찾은 것은 표시 없이 나온다.
func TestMemories_찾은_낱말을_표시하고_없으면_비슷한_말까지_찾는다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	m := w.aged(memory.KindFact, "Deploy 시간", 100, 10, func(m *memory.Memory) {
		m.Body = strings.Repeat("앞의 말이 길게 이어진다 ", 10) + "그리고 deploy는 <오후>에 한다."
	})
	w.imports(who, m)
	p := w.browser()
	page := p.post("/memories", who.cookie, url.Values{"q": {"deploy"}, "near": {"1"}})
	wantRows(t, "낱말", page, m)
	wantMemory(t, page, 200, "<mark>Deploy</mark> 시간", "<mark>deploy</mark>는 &lt;오후&gt;에 한다", "… ", `value="deploy"`, "찾는 말 지우기")
	// 찾는 말은 주소와 기록에 남지 않는다.
	if at := regexp.MustCompile(`(?i)(href|action)="[^"]*deploy`).FindString(page.Body.String()); at != "" || page.Header().Get("Location") != "" {
		t.Errorf("찾는 말이 주소에 있다: %q %q", at, page.Header().Get("Location"))
	}
	if strings.Contains(strings.ToLower(w.log.String()), "deploy") {
		t.Errorf("찾는 말이 기록에 있다: %s", w.log)
	}
	// 치는 동안(near가 비었음)에는 낱말만 본다.
	none := p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {""}})
	wantMemory(t, none, 200, "「배포」에 맞는 기억이 없습니다", "낱말을 줄이거나")
	near := p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {"1"}})
	wantRows(t, "비슷한 말", near, m)
	lacks(t, near, "<mark>")
}

// 로그인마다 도는 찾기 하나와 기다리는 찾기 하나뿐이다: 새것은 기다리던 것을 밀어내고, 도는 것의 답은 버린다.
func TestSearchQueue_가운데_것은_돌지_않는다(t *testing.T) {
	var q searchQueue
	release, ran := make(chan struct{}), make(chan string, 3)
	answers := map[string]chan bool{}
	start := func(ctx context.Context, name string, hold bool) {
		got := make(chan bool, 1)
		answers[name] = got
		go func() {
			got <- q.run(ctx, "login", func() {
				ran <- name
				if hold {
					<-release
				}
			})
		}()
	}
	start(context.Background(), "첫째", true)
	if name := <-ran; name != "첫째" {
		t.Fatal(name)
	}
	start(context.Background(), "둘째", false)
	second := waitingIn(t, &q, "login", nil)
	start(context.Background(), "셋째", false)
	waitingIn(t, &q, "login", second)
	if <-answers["둘째"] {
		t.Error("밀려난 찾기의 답을 버리지 않았다")
	}
	close(release)
	if <-answers["첫째"] {
		t.Error("새 찾기가 온 뒤의 답을 버리지 않았다")
	}
	if !<-answers["셋째"] {
		t.Error("마지막 찾기의 답을 버렸다")
	}
	if name := <-ran; name != "셋째" {
		t.Errorf("%s가 돌았다", name)
	}
	select {
	case name := <-ran:
		t.Errorf("%s도 돌았다", name)
	default:
	}
	wantIdle(t, &q)
}

// 기다리던 브라우저가 끊으면 돌지 않고 표에 남지 않는다.
func TestSearchQueue_끊긴_찾기는_남지_않는다(t *testing.T) {
	var q searchQueue
	release, started := make(chan struct{}), make(chan struct{})
	first := make(chan bool, 1)
	go func() {
		first <- q.run(context.Background(), "login", func() { close(started); <-release })
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan bool, 1)
	go func() {
		second <- q.run(ctx, "login", func() { t.Error("끊긴 찾기가 돌았다") })
	}()
	waitingIn(t, &q, "login", nil)
	cancel()
	if <-second {
		t.Error("끊긴 찾기의 답을 쓰려 했다")
	}
	close(release)
	if !<-first {
		t.Error("끊긴 찾기 때문에 앞의 답을 버렸다")
	}
	wantIdle(t, &q)
	// 다른 로그인은 서로를 기다리지 않는다.
	hold := make(chan struct{})
	in := make(chan struct{})
	go q.run(context.Background(), "a", func() { close(in); <-hold })
	<-in
	if !q.run(context.Background(), "b", func() {}) {
		t.Error("다른 로그인의 답을 버렸다")
	}
	close(hold)
}

func waitingIn(t *testing.T, q *searchQueue, login string, not chan bool) chan bool {
	t.Helper()
	for range 2000 {
		q.mu.Lock()
		var next chan bool
		if l := q.logins[login]; l != nil {
			next = l.next
		}
		q.mu.Unlock()
		if next != nil && next != not {
			return next
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("기다리는 찾기가 없다")
	return nil
}

func wantIdle(t *testing.T, q *searchQueue) {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.logins) != 0 {
		t.Errorf("표에 %d개가 남았다", len(q.logins))
	}
}

// 화면의 찾기가 그 차례표를 지난다: 밀려난 요청은 204로 끝나고 화면을 만들지 않는다.
func TestMemories_밀려난_찾기는_204다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t)
	who := w.someone("하영")
	w.imports(who, w.aged(memory.KindFact, "배포 시간", 100, 10))
	p := w.browser()
	release, started := make(chan struct{}), make(chan struct{})
	go w.server.searches.run(context.Background(), searchKey(who.session()), func() { close(started); <-release })
	<-started
	search := func() chan *httptest.ResponseRecorder {
		out := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			out <- p.post("/memories", who.cookie, url.Values{"q": {"배포"}})
		}()
		return out
	}
	first := search()
	waiting := waitingIn(t, &w.server.searches, searchKey(who.session()), nil)
	second := search()
	waitingIn(t, &w.server.searches, searchKey(who.session()), waiting)
	if got := <-first; got.Code != http.StatusNoContent || got.Body.Len() != 0 {
		t.Errorf("밀려난 찾기: %d %q", got.Code, got.Body)
	}
	close(release)
	wantMemory(t, <-second, 200, "<mark>배포</mark> 시간")
}
