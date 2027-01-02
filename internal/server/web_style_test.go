package server

import (
	"net/http"
	"strings"
	"testing"
	"text/template/parse"
)

// 꾸밈 파일은 브라우저가 갖고 있다가 아직 같은지 묻는다: 새 버전의 서버를 켜면 새 모양이 바로 나온다.
func TestStyle_내용의_해시를_ETag로_내고_같으면_304다(t *testing.T) {
	p := newPages(t, publicURL)
	first := p.get("/style.css", nil)
	tag := first.Header().Get("ETag")
	if first.Code != 200 || len(tag) < 10 || !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `"`) {
		t.Fatalf("%d ETag %q", first.Code, tag)
	}
	if got := first.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control %q", got)
	}
	if again := p.get("/style.css", nil); again.Header().Get("ETag") != tag {
		t.Errorf("같은 내용인데 ETag가 다르다: %q", again.Header().Get("ETag"))
	}
	for sent, want := range map[string]int{tag: 304, `W/` + tag: 304, `"other", ` + tag: 304, "*": 304, `"other"`: 200} {
		w := p.do(ask{method: "GET", path: "/style.css", change: func(r *http.Request) { r.Header.Set("If-None-Match", sent) }})
		if w.Code != want {
			t.Errorf("If-None-Match %q: %d, 바라는 것 %d", sent, w.Code, want)
		}
		if want == 304 && w.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: 304에 본문이 있다", sent)
		}
		if w.Header().Get("ETag") != tag || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("If-None-Match %q: 머리글 %v", sent, w.Header())
		}
	}
}

// 읽어 주는 도구로도 서랍을 여는 것과 닫는 것을 가릴 수 있다.
func TestMenu_여는_링크와_닫는_링크의_이름이_다르다(t *testing.T) {
	p := newPages(t, publicURL)
	_, c := p.signedIn("하영")
	for lang, names := range map[string][2]string{"ko": {"메뉴", "메뉴 닫기"}, "en": {"Menu", "Close menu"}} {
		wantPage(t, p.do(ask{method: "GET", path: "/account", cookie: c, lang: lang}), 200,
			`href="#menu" aria-label="`+names[0]+`"`, `href="#menu-open" aria-label="`+names[1]+`"`)
	}
}

// 로그인한 화면은 어느 것이든 좁은 폭에서 메뉴에 갈 수 있다. "work"를 다시 정하는 화면은 머리 줄("bar")도 불러야 한다.
// 화면을 손으로 적지 않고 pageTemplates의 모두를 "app" 틀에서부터 따라간다: 로그인하지 않는 화면도 같은 틀을 함께 읽으므로
// 더 보는 것일 뿐이다. 값에 따라 빠질 수 있는 것은 세지 않으려고 조건(if, with, range) 안은 따라가지 않는다.
func TestPages_로그인한_화면은_모두_메뉴와_여는_링크가_있다(t *testing.T) {
	for name, page := range pageTemplates {
		var written strings.Builder
		var walk func(parse.Node)
		walk = func(n parse.Node) {
			switch n := n.(type) {
			case *parse.ListNode:
				for _, c := range n.Nodes {
					walk(c)
				}
			case *parse.TextNode:
				written.Write(n.Text)
			case *parse.TemplateNode:
				walk(page.Lookup(n.Name).Tree.Root)
			}
		}
		walk(page.Lookup("app").Tree.Root)
		for _, want := range []string{`id="menu"`, `id="menu-open"`, `href="#menu"`} {
			if !strings.Contains(written.String(), want) {
				t.Errorf("%s: %s가 없다", name, want)
			}
		}
	}
}
