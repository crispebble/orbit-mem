package server

import (
	"net/http"
	"strings"
	"testing"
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
