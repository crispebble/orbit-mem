package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/rand/v2"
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
	if n := strings.Count(page.Body.String(), `<q lang="">금요일에는 배포하지 마</q>`); n != 1 {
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
	// 바꾼 기억에는 마지막 변경 되돌리기와 앞 버전의 되살리기가 있다.
	wantMemory(t, w.browser().get("/memories/"+id, who.cookie), 200, "마지막 변경 되돌리기", `aria-label="되살리기: 버전 1"`)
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
	// 옮겨 온 연결이 마지막이면 되살리기만 남고, 원장에 줄이 없고 버전이 하나인 옛 기억에는 아무 단추도 없다.
	page = p.get("/memories/"+id, who.cookie)
	wantMemory(t, page, 200, `aria-label="되살리기: 버전 1"`)
	lacks(t, page, "마지막 변경")
	lacks(t, p.get("/memories/"+old.ID, who.cookie), "되돌리기", "되살리기", "다시 적용")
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
		`id="words" data-failed="`, `data-unlisted="`, `action="/memories" data-swap="list notice"`,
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
	// 치는 동안(near가 비었음)에도 낱말이 맞는 것이 없으면 비슷한 말까지 찾고, 그래도 없으면 알린다.
	wantRows(t, "비슷한 말", p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {""}}), m)
	near := p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {"1"}})
	wantRows(t, "비슷한 말", near, m)
	lacks(t, near, "<mark>")
	none := p.post("/memories", who.cookie, url.Values{"q": {"없는낱말"}})
	wantMemory(t, none, 200, "「없는낱말」에 맞는 기억이 없습니다", "낱말을 줄이거나")
	// 낱말이 맞는 것이 있어도 Enter는 비슷한 말까지 보이고, 치는 동안에는 낱말이 맞는 것만 보인다.
	literal := w.aged(memory.KindFact, "배포 창", 100, 20)
	w.imports(who, literal)
	wantRows(t, "치는 동안", p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {""}}), literal)
	both := p.post("/memories", who.cookie, url.Values{"q": {"배포"}, "near": {"1"}, "order": {"born"}})
	if got := listed(both); len(got) != 2 {
		t.Errorf("Enter로 찾은 것 %v, 바라는 것 둘", got)
	}
	wantMemory(t, both, 200, "<mark>배포</mark> 창")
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

// history is what a test does to the memories of one account: computers write, some of it late, and the store takes the rest.
type history struct {
	w            *web
	who          someone
	laptop, desk *computer
	loose        map[string]bool // 치워진 기억에 대체된 채 남은 적이 있는 것(noteLoose)
}

func newHistory(t *testing.T) *history {
	t.Helper()
	w := newPublicWeb(t)
	who := w.someone("하영")
	return &history{w: w, who: who, laptop: w.named(who, "거실 노트북"), desk: w.named(who, "서재 컴퓨터")}
}

func (h *history) write(do func(st *memory.Store) error) {
	h.w.t.Helper()
	if err := h.w.server.spaces.maintain(h.who.Space, do); err != nil {
		h.w.t.Log(err) // 저장소가 거절한 것은 이력을 남기지 않는다
	}
}

// on is a write the laptop makes on what the server holds now.
func (h *history) on(tool string, args map[string]any) cloudapi.WriteOut {
	h.w.t.Helper()
	h.laptop.sync()
	return h.laptop.send(h.laptop.make(tool, args), time.Second)
}

// late is an edit of the desk computer that arrives after the laptop has made a newer one.
func (h *history) late(older, newer map[string]any) {
	h.w.t.Helper()
	h.desk.sync()
	in := h.desk.make("memory_update", older)
	h.w.later(time.Hour)
	h.on("memory_update", newer)
	h.desk.send(in, time.Second)
}

var nowTag = `class="tag">지금</span>`

// opens checks the page of the memory id: it opens, "지금" stands once, only texts that lost stand above it, and the text it
// shows as the change of now is the text the memory has.
func (h *history) opens(p *pages, id, after string) {
	t := h.w.t
	t.Helper()
	var m memory.Memory
	h.w.store(h.who.User, func(st *memory.Store) (err error) { m, err = st.Get(id); return err })
	page := p.get("/memories/"+id, h.who.cookie)
	body := page.Body.String()
	if page.Code != 200 {
		t.Fatalf("%s 뒤: %s의 화면 %d %s", after, id, page.Code, h.w.log)
	}
	if n := strings.Count(body, nowTag); n != 1 {
		t.Fatalf("%s 뒤: %s의 「지금」이 %d번:\n%s", after, id, n, body[strings.Index(body, "<article"):])
	}
	above := body[strings.Index(body, `<ol class="ver">`):strings.Index(body, nowTag)]
	if newer, lost := strings.Count(above, "<li")-1, strings.Count(above, "고쳤지만 쓰이지 않았습니다"); newer != lost {
		t.Fatalf("%s 뒤: %s의 「지금」 위에 밀린 글이 아닌 버전이 있다: %s", after, id, above)
	}
	now := body[strings.Index(body, nowTag):]
	now = now[:strings.Index(now, "</li>")]
	if diff := regexp.MustCompile(`(?s)<p lang="">(.*?)</p></blockquote>`).FindStringSubmatch(now); diff != nil {
		text := regexp.MustCompile(`(?s)<del>.*?</del>|</?ins>`).ReplaceAllString(diff[1], "")
		if text = html.UnescapeString(text); !strings.Contains(text, "…") && text != m.Body {
			t.Fatalf("%s 뒤: %s의 「지금」의 글 %q, 지금 글 %q", after, id, text, m.Body)
		}
	}
}

func TestMemories_어떤_이력이든_열리고_지금은_지금_버전에_한_번이다(t *testing.T) {
	// 밀린 늦은 고침은 숨는 버전을 남기고, 그 뒤의 고침은 그보다 뒤에 선다.
	t.Run("밀린 늦은 고침 뒤의 고침", func(t *testing.T) {
		h := newHistory(t)
		id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
		h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
		h.on("memory_update", edit(id, "지운 것은 60일 동안 둔다."))
		h.opens(h.w.browser(), id, "고침")
	})
	for seed := range uint64(3) {
		t.Run(fmt.Sprintf("무작위 %d", seed), func(t *testing.T) {
			h := newHistory(t)
			p := h.w.browser()
			r := rand.New(rand.NewPCG(seed, 7))
			who := memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI, Connection: memory.DeviceConnection(h.laptop.dev.ID)}
			var ids []string
			n := 0
			words := func() string {
				n++
				return fmt.Sprintf("%d번째로 적은 글은 %d일 동안 둔다.", n, r.IntN(90)+1)
			}
			pick := func() memory.Memory {
				return h.w.memory(h.who.User, ids[r.IntN(len(ids))])
			}
			for step := range 60 {
				op := r.IntN(11)
				if len(ids) < 2 {
					op = 0
				}
				var m memory.Memory
				if op != 0 {
					m = pick()
				}
				current := m.State == memory.StateCurrent
				switch {
				case op == 0:
					text := words()
					ids = append(ids, madeID(t, h.on("memory_save", rule("규칙 "+text, text, fmt.Sprintf("주제 %d", r.IntN(5))))))
				case op == 1 && current:
					h.on("memory_update", edit(m.ID, words()))
				case op == 2 && current:
					h.late(edit(m.ID, words()), edit(m.ID, words()))
				case op == 3:
					h.write(func(st *memory.Store) error {
						lines, err := st.LedgerAbout(m.ID)
						if err != nil || len(lines) == 0 {
							return err
						}
						_, err = st.Revert(lines[r.IntN(len(lines))].ID, who)
						return err
					})
				case op == 4 && current:
					if other := pick(); other.ID != m.ID && other.State == memory.StateCurrent {
						h.write(func(st *memory.Store) error { _, err := st.SupersedeAs(m.ID, other.ID, "새것", who); return err })
					}
				case op == 5 && current:
					action := "pin"
					if m.Pinned {
						action = "unpin"
					}
					h.write(func(st *memory.Store) error {
						_, err := st.Update(memory.UpdateInput{ID: m.ID, Action: action, Who: who})
						return err
					})
				case op == 6:
					other := pick()
					h.write(func(st *memory.Store) error {
						_, _, err := st.Link(memory.LinkInput{From: m.ID, To: other.ID, Origin: "user", Who: who})
						return err
					})
				case op == 7 && current:
					h.on("memory_update", removal(m.ID))
				case op == 8:
					h.write(func(st *memory.Store) error {
						_, err := st.RestoreVersion(m.ID, r.IntN(m.Version)+1, who)
						return err
					})
				case op == 9 && current:
					h.write(func(st *memory.Store) error {
						aliases := []string{words()[:8]}
						_, err := st.Update(memory.UpdateInput{ID: m.ID, Aliases: &aliases, Who: who})
						return err
					})
				case op == 10 && current:
					// 밀린 고침 뒤에 이어 고친다.
					h.late(edit(m.ID, words()), edit(m.ID, words()))
					h.on("memory_update", edit(m.ID, words()))
				default:
					continue
				}
				h.opens(p, ids[r.IntN(len(ids))], fmt.Sprintf("%d번째(%d)", step, op))
				if m.ID != "" {
					h.opens(p, m.ID, fmt.Sprintf("%d번째(%d)", step, op))
				}
			}
			for _, id := range ids {
				h.opens(p, id, "끝")
			}
		})
	}
}

// versionLine is the line of the version n of the history on a page.
func versionLine(t *testing.T, body string, n int) string {
	t.Helper()
	m := regexp.MustCompile(fmt.Sprintf(`버전 %d</b>(?:<span class="tag">지금</span>)?<span>([^<]*)</span>`, n)).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("버전 %d의 줄이 없다:\n%s", n, body)
	}
	return m[1]
}

func TestMemories_이력의_줄은_그_버전을_쓴_변경의_때와_곳을_말한다(t *testing.T) {
	h := newHistory(t)
	old := h.w.aged(memory.KindFact, "옮겨 온 기억", 100_000, 50_000)
	peer := h.w.aged(memory.KindFact, "옮겨 온 이웃", 100_000, 40_000)
	h.w.imports(h.who, old, peer)
	p := h.w.browser()
	before := versionLine(t, p.get("/memories/"+old.ID, h.who.cookie).Body.String(), 1)
	// 옮겨 온 버전에는 원장 줄이 없다. 뒤에 이은 줄은 그 버전을 쓰지 않았다.
	h.w.later(time.Hour)
	who := memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI, Connection: memory.DeviceConnection(h.laptop.dev.ID)}
	h.write(func(st *memory.Store) error {
		_, _, err := st.Link(memory.LinkInput{From: old.ID, To: peer.ID, Origin: "user", Who: who})
		return err
	})
	after := versionLine(t, p.get("/memories/"+old.ID, h.who.cookie).Body.String(), 1)
	if strings.Contains(after, "거실 노트북") || !strings.HasSuffix(after, "옮겨 왔습니다") || strings.Contains(before, "거실 노트북") {
		t.Errorf("옮겨 온 버전의 줄: 이은 앞 %q, 뒤 %q", before, after)
	}

	// 다른 컴퓨터가 새 기억을 저장하며 이었다가 그 새 기억을 완전히 지워도 옮겨 온 것이다.
	h.w.later(time.Hour)
	var made memory.Memory
	h.write(func(st *memory.Store) (err error) {
		made, err = st.Save(memory.SaveInput{Kind: memory.KindFact, Title: "새 이웃", Body: "새 이웃 글.", Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "새 이웃 글."}, Links: []memory.LinkTo{{ID: old.ID}},
			Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI, Connection: memory.DeviceConnection(h.desk.dev.ID)}})
		return err
	})
	h.write(func(st *memory.Store) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{made.ID}, Reason: "시험", Who: who})
		return err
	})
	if got := versionLine(t, p.get("/memories/"+old.ID, h.who.cookie).Body.String(), 1); strings.Contains(got, "서재 컴퓨터") || !strings.HasSuffix(got, "옮겨 왔습니다") {
		t.Errorf("이은 새 기억을 지운 뒤의 옮겨 온 버전: %q", got)
	}

	// 다른 기억을 나중에 대신해도 첫 버전은 저장한 것이다.
	a := madeID(t, h.on("memory_save", rule("첫 규칙", "첫 글.", "하나")))
	b := madeID(t, h.on("memory_save", rule("둘째 규칙", "둘째 글.", "둘")))
	h.write(func(st *memory.Store) error { _, err := st.SupersedeAs(a, b, "새것", who); return err })
	if line := versionLine(t, p.get("/memories/"+b, h.who.cookie).Body.String(), 1); strings.Contains(line, "대신") {
		t.Errorf("나중에 대신한 기억의 첫 줄 %q", line)
	}
	// 저장하면서 대신했으면 그렇게 적는다.
	args := rule("셋째 규칙", "셋째 글.", "셋")
	args["supersedes"] = []string{b}
	c := madeID(t, h.on("memory_save", args))
	if line := versionLine(t, p.get("/memories/"+c, h.who.cookie).Body.String(), 1); !strings.Contains(line, "거실 노트북의 Claude Code에서 옛 기억 대신 저장했습니다") {
		t.Errorf("대신 저장한 기억의 첫 줄 %q", line)
	}
}

func TestMemories_완전히_지운_뒤에도_남은_기억의_이력에_바꾼_곳이_나온다(t *testing.T) {
	h := newHistory(t)
	b := madeID(t, h.on("memory_save", rule("옛 규칙", "옛 글.", "규칙")))
	saved := h.on("memory_save", rule("새 규칙", "새 글.", "규칙"))
	a := madeID(t, saved)
	var res struct{ Result struct{ ChangeID string } }
	if err := json.Unmarshal(saved.Result, &res); err != nil || res.Result.ChangeID == "" {
		t.Fatalf("%v: %s", err, saved.Result)
	}
	who := memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI, Connection: memory.DeviceConnection(h.laptop.dev.ID)}
	// 대체 → 되돌리기 → 다시 되돌리기. 마지막 줄의 앞 값은 지울 A뿐이어서 완전 삭제가 비운다.
	change := res.Result.ChangeID
	for range 2 {
		h.w.later(time.Minute)
		h.write(func(st *memory.Store) error {
			r, err := st.Revert(change, who)
			change = r.ChangeID
			return err
		})
	}
	h.write(func(st *memory.Store) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{a}})
		return err
	})
	body := h.w.browser().get("/memories/"+b, h.who.cookie).Body.String()
	for version := 1; version <= 4; version++ {
		if line := versionLine(t, body, version); !strings.Contains(line, "거실 노트북") {
			t.Errorf("버전 %d의 줄에 바꾼 곳이 없다: %q", version, line)
		}
	}
}

func TestMemories_글이_같고_대체_대상만_바뀐_버전은_자기_제목을_상대로_적지_않는다(t *testing.T) {
	p := &memoriesPager{say: func(key string, args ...any) string { return fmt.Sprint(key, args) }, now: time.Now(), devices: map[string]Device{}}
	m := memory.Memory{ID: "m-000000000001", Title: "배포 요일", Body: "월요일.", State: memory.StateSuperseded, SupersededBy: "m-000000000002", Version: 1}
	next := m
	next.SupersededBy, next.Version = "m-000000000003", 2
	d := &memoryData{}
	p.versions(d, next, []memory.Version{{Version: 1, Action: "create", Memory: m}, {Version: 2, Memory: next}}, nil)
	if line := d.Versions[0].Line; !strings.Contains(line, "web.memory.did.edited") || strings.Contains(line, "배포 요일") {
		t.Errorf("줄 %q", line)
	}
}

func TestMemories_글로_보이지_않는_것만_다른_버전도_숨기지_않고_무엇을_바꿨는지_적는다(t *testing.T) {
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.on("memory_update", map[string]any{"id": id, "aliases": []string{"쓰레기통"}})
	// 글은 밀리고 별칭은 남는다: 밀린 글 뒤의 버전은 별칭이 다르다.
	older := edit(id, "지운 것은 7일 동안 둔다.")
	older["aliases"] = []string{"버린 것"}
	h.late(older, edit(id, "지운 것은 30일 동안 둔다."))
	page := h.w.browser().get("/memories/"+id, h.who.cookie)
	wantMemory(t, page, 200, "버전 4개", "고쳤지만 쓰이지 않았습니다")
	body := page.Body.String()
	if line := versionLine(t, body, 2); !strings.Contains(line, "찾는 말을 바꿨습니다") {
		t.Errorf("별칭만 바꾼 버전의 줄 %q", line)
	}
	if n := strings.Count(body, "찾는 말을 바꿨습니다</span>"); n != 2 {
		t.Errorf("찾는 말을 바꾼 줄 %d개, 바라는 것 2:\n%s", n, body[strings.Index(body, "<article"):])
	}
}

// 기억의 글은 어느 언어인지 화면이 모른다. 화면의 언어를 물려받으면 읽어 주는 소리와 글꼴이 어긋난다.
func TestMemories_기억의_글에는_화면의_언어가_붙지_않는다(t *testing.T) {
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("Trash", "Deleted items stay in the trash.", "trash")))
	h.on("memory_update", edit(id, "Deleted items stay for 30 days."))
	peer := h.w.aged(memory.KindFact, "Backup window", 100_000, 40_000)
	h.w.imports(h.who, peer)
	who := memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}
	h.write(func(st *memory.Store) error {
		_, _, err := st.Link(memory.LinkInput{From: id, To: peer.ID, Origin: "user", Note: "Same schedule", Who: who})
		if err != nil {
			return err
		}
		tags := []string{"retention"}
		_, err = st.Update(memory.UpdateInput{ID: id, Tags: &tags, Who: who})
		return err
	})
	p := h.w.browser()
	page := p.get("/memories/"+id, h.who.cookie)
	wantMemory(t, page, 200,
		`<h1 id="memory-title" tabindex="-1" lang="">Trash</h1>`, `<div class="body" lang="">Deleted items`, `<q lang="">Deleted items`,
		`<blockquote><p lang="">`, `<b lang="">Backup window</b>`, `<span lang="">Same schedule</span>`, `<span class="chip plain" lang="">#retention</span>`,
		`<b lang="">Trash</b>`)
	found := p.post("/memories", h.who.cookie, url.Values{"q": {"trash"}, "near": {"1"}})
	wantMemory(t, found, 200, `<b lang=""><mark>Trash</mark></b>`, `<p class="clip" lang="">`)

	gone := h.w.aged(memory.KindFact, "Old window", 100_000, 40_000, func(m *memory.Memory) { m.State, m.StaleReason = memory.StateRemoved, "No longer true" })
	h.w.imports(h.who, gone)
	wantMemory(t, p.get("/memories/"+gone.ID, h.who.cookie), 200, `<p lang="">No longer true</p>`)
}

func TestMemories_때는_서버의_시간대로_말하고_UTC면_그렇다고_적는다(t *testing.T) {
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		zone       *time.Location
		night, day string // 서울의 1월 1일 20시와 2026년 12월 31일 23시에 바뀐 기억의 제목 줄
		early      string
	}{
		"서울":  {zone: seoul, early: "오늘", night: "어제", day: "2026년 12월 31일"},
		"UTC": {zone: time.UTC, early: "오늘", night: "오늘", day: "어제"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPublicWeb(t)
			now := time.Date(2027, 1, 2, 3, 0, 0, 0, seoul)
			w.clock.t = now.In(c.zone)
			who := w.someone("하영")
			aged := func(title string, at time.Time) memory.Memory {
				return w.aged(memory.KindFact, title, 100_000_000, now.Sub(at).Milliseconds())
			}
			early := aged("새벽", time.Date(2027, 1, 2, 0, 10, 0, 0, seoul))
			night := aged("저녁", time.Date(2027, 1, 1, 20, 0, 0, 0, seoul))
			day := aged("그제", time.Date(2026, 12, 31, 23, 0, 0, 0, seoul))
			w.imports(who, early, night, day)
			p := w.browser()
			body := p.get("/memories", who.cookie).Body.String()
			group := func(m memory.Memory) string {
				head := body[:strings.Index(body, `id="row-`+m.ID+`"`)]
				return regexp.MustCompile(`<h2>([^<]*)</h2>`).FindAllStringSubmatch(head, -1)[strings.Count(head, `<div class="ghead">`)-1][1]
			}
			for m, want := range map[*memory.Memory]string{&early: c.early, &night: c.night, &day: c.day} {
				if got := group(*m); got != want {
					t.Errorf("%s의 제목 줄 %q, 바라는 것 %q", m.Title, got, want)
				}
			}
			// 옮겨 온 때가 이력의 때다.
			page := p.get("/memories/"+early.ID, who.cookie).Body.String()
			want := map[string]string{"서울": "오늘 03:00에", "UTC": "오늘 18:00 UTC에"}[name]
			if !strings.Contains(page[strings.Index(page, "<article"):], want) {
				t.Errorf("때 %q가 없다:\n%s", want, page[strings.Index(page, "<article"):])
			}
		})
	}
}

func TestMemories_지금_쓰는_기억이_없으면_지난_기억을_보는_길을_준다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	gone := w.aged(memory.KindFact, "치운 기억", 100, 10, func(m *memory.Memory) { m.State = memory.StateRemoved })
	w.imports(who, gone)
	p := w.browser()
	page := p.get("/memories", who.cookie)
	wantMemory(t, page, 200, "지금 쓰는 기억이 없습니다", `id="blank-past" name="status" value="past"`)
	lacks(t, page, "조건 지우기", "고른 조건")
	wantRows(t, "지난 기억", p.post("/memories", who.cookie, url.Values{"status": {"past"}}), gone)
	// 거른 것이 있으면 조건을 지우는 길이다.
	page = p.post("/memories", who.cookie, url.Values{"kind": {"rule"}})
	wantMemory(t, page, 200, "고른 조건에 맞는 기억이 없습니다", `id="blank-reset"`)
	lacks(t, page, `id="blank-past"`)
}

func TestMemories_제목_옆의_수는_보이는_목록의_수다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	var ms []memory.Memory
	for i := range 65 {
		ms = append(ms, w.aged(memory.KindFact, fmt.Sprintf("배포 %02d", i), 100_000, int64(i+1)*1000))
	}
	ms = append(ms, w.aged(memory.KindRule, "금요일 규칙", 100_000, 500))
	w.imports(who, ms...)
	p := w.browser()
	count := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		m := regexp.MustCompile(`<small id="list-count">(\d+)</small>`).FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatal("제목 옆의 수가 없다:", w.Body)
		}
		return m[1]
	}
	capped := "60개까지만 보입니다"
	all := p.get("/memories", who.cookie)
	rules := p.post("/memories", who.cookie, url.Values{"kind": {"rule"}})
	found := p.post("/memories", who.cookie, url.Values{"q": {"배포"}})
	few := p.post("/memories", who.cookie, url.Values{"q": {"금요일"}})
	for what, c := range map[string]struct {
		page *httptest.ResponseRecorder
		want string
	}{"전체": {all, "66"}, "거른 것": {rules, "1"}, "한도": {found, "60"}, "찾은 것": {few, "1"}} {
		if got := count(c.page); got != c.want {
			t.Errorf("%s: 수 %s, 바라는 것 %s", what, got, c.want)
		}
		if has := strings.Contains(c.page.Body.String(), capped); has != (what == "한도") {
			t.Errorf("%s: 한도의 글 %v", what, has)
		}
	}
	wantMemory(t, p.get("/memories/"+ms[65].ID, who.cookie), 200, `<small id="at">1 / 66</small>`)
}

// 스크립트는 찾거나 거른 목록에서 기억을 열면 자리와 앞뒤를 화면의 줄에서 다시 센다. 그 칸은 늘 있다.
func TestMemories_앞뒤와_자리의_칸은_늘_있고_이어진_것이_없으면_비어_있다(t *testing.T) {
	w := newPublicWeb(t)
	who := w.someone("하영")
	m := w.aged(memory.KindFact, "하나뿐인 기억", 100, 10)
	gone := w.aged(memory.KindFact, "치운 기억", 100, 20, func(m *memory.Memory) { m.State = memory.StateRemoved })
	w.imports(who, m, gone)
	p := w.browser()
	slots := regexp.MustCompile(`<(a|span) class="ic[^"]*" id="(prev|next)"`)
	page := p.get("/memories/"+m.ID, who.cookie)
	wantMemory(t, page, 200, `<small id="at">1 / 1</small>`)
	if n := len(slots.FindAllString(page.Body.String(), -1)); n != 2 {
		t.Errorf("앞뒤의 칸 %d개", n)
	}
	page = p.get("/memories/"+gone.ID, who.cookie)
	wantMemory(t, page, 200, `<small id="at"></small>`)
	lacks(t, page, ">이어진 기억") // 보이는 글로는 없다. #words의 data-ties는 스크립트의 것이다
	if n := len(slots.FindAllString(page.Body.String(), -1)); n != 2 {
		t.Errorf("목록에 없는 기억의 앞뒤 칸 %d개", n)
	}
}

// 원장의 한 줄이 깨져도 기억 화면은 열린다: 읽는 길은 그 줄만 넘긴다.
func TestMemories_원장의_한_줄이_깨져도_기억_화면은_열린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	a, b := h.seed("가"), h.seed("나")
	h.must(func(st *memory.Store) error {
		if _, err := st.SupersedeAs(b, a, "새것", h.terminal(h.laptop)); err != nil {
			return err
		}
		_, _, err := st.Link(memory.LinkInput{From: a, To: h.seed("다"), Origin: memory.LinkOriginAI, Who: h.session("s-l")})
		return err
	})
	first := h.w.lines(h.who.User)
	bad := first[len(first)-1].ID // 가장 옛 줄: 가의 저장
	for _, broken := range []string{`targets=''`, `targets='["m-'`, `before='{"links":["'`, `before='{"linksGone":["'`, `before='{"link":"'`} {
		h.must(func(st *memory.Store) error {
			_, err := st.DB().Exec(`UPDATE ledger SET `+broken+` WHERE id=?`, bad)
			return err
		})
		for _, path := range []string{"/memories/" + a, "/memories", "/changes", "/graph", "/graph.json"} {
			if got := h.get(path); got.Code != http.StatusOK {
				t.Errorf("%s: %s = %d\n%s", broken, path, got.Code, h.w.log)
			}
		}
	}
}

// 버전을 쓴 줄은 줄의 모양(저장, 고침, 여러 버전을 한 번에 씀, 완전 삭제로 비움)에서 나온다. 지어낸 줄들로 버전마다
// 가장 새 줄을, 없으면 비운 줄 가운데 가장 옛 것을 고르는지 본다.
func TestLinesByVersion_버전마다_그_버전을_쓴_줄을_준다(t *testing.T) {
	const id = "m-0000000000a1"
	rng := rand.New(rand.NewPCG(3, 4))
	for n := range 500 {
		lines := make([]memory.LedgerChange, rng.IntN(12))
		for i := range lines {
			l := &lines[i]
			l.ID, l.After = fmt.Sprint("l-", i), map[string]memory.Memory{}
			if rng.IntN(5) > 0 {
				l.After[id] = memory.Memory{ID: id, Version: 1 + rng.IntN(8)}
			}
			switch rng.IntN(4) {
			case 0:
				l.Before.Created = []string{id}
			case 1:
				l.Before.Memories = []memory.Memory{{ID: id, Version: rng.IntN(8)}}
			case 2:
				l.Before.Forgotten = []string{"m-0000000000b2"}
			}
		}
		got := linesByVersion(lines, id)
		for version := range 10 {
			var want *memory.LedgerChange
			for i := range lines { // 새것부터다
				after, ok := lines[i].After[id]
				wrote := slices.Contains(lines[i].Before.Created, id) ||
					slices.ContainsFunc(lines[i].Before.Memories, func(m memory.Memory) bool { return version > m.Version })
				if want == nil && ok && version >= 1 && version <= after.Version && wrote {
					want = &lines[i]
				}
			}
			for i := len(lines) - 1; i >= 0 && want == nil; i-- {
				if after, ok := lines[i].After[id]; ok && after.Version == version && len(lines[i].Before.Forgotten) > 0 {
					want = &lines[i]
				}
			}
			if version >= 1 && got[version] != want {
				t.Fatalf("%d번째 버전 %d: %v, 바라는 것 %v", n, version, got[version], want)
			}
		}
	}
}
