package server

import (
	"html"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 컴퓨터의 로그인이 돌아가는 화면은 앱이 아니라 컴퓨터와 터미널을 말한다.
func TestAuthorize_돌아가는_화면은_컴퓨터의_로그인에_앱이라고_하지_않는다(t *testing.T) {
	o := newOAuth(t)
	userWith(t, o.accounts, "하영", goodPassword)
	ko := func(key string) string { return i18n.TIn(i18n.KO, key) }
	body := func(cancel bool, computer bool) string {
		t.Helper()
		v := claudeAsks()
		if computer {
			v = computerAsks("")
		}
		page, decision := o.ask(v), []string{"decision", "cancel"}
		if !cancel {
			page, decision = o.choosing(v, "하영"), []string{"decision", "connect", "name", "내 연결", "access", "read"}
		}
		w := o.post(consentPath, nil, with(hidden(t, page), decision...))
		movesTo(t, w)
		return html.UnescapeString(w.Body.String())
	}
	for _, cancel := range []bool{false, true} {
		next := "web.return.allowed_next"
		if cancel {
			next = "web.return.cancelled_next"
		}
		app := body(cancel, false)
		for _, want := range []string{ko(next), ko("web.return.back")} {
			if !strings.Contains(app, want) {
				t.Errorf("앱의 화면에 %q가 없다\n%s", want, app)
			}
		}
		computer := body(cancel, true)
		for _, want := range []string{ko(next + "_computer"), ko("web.return.back_computer")} {
			if !strings.Contains(computer, want) {
				t.Errorf("컴퓨터의 화면에 %q가 없다\n%s", want, computer)
			}
		}
		if _, main, _ := strings.Cut(computer, "<h1>"); strings.Contains(main, "앱") {
			t.Errorf("컴퓨터의 화면이 앱이라고 한다\n%s", main)
		}
	}
}
