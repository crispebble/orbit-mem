package server

import (
	"html"
	"html/template"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// 연결 허락 화면: 사람이 컴퓨터나 앱의 연결을 허락하는 곳. 길과 허락의 규칙은 부르는 쪽(OAuth)의 것이고, 여기는 화면만 만든다.
//
// 지키는 것:
//   - 두 단계다. 먼저 로그인하고(showConsentLogin), 그다음 이름과 권한을 고른다(showConsent). 두 폼 모두 consentPath로 보낸다.
//   - 폼이 보내는 값: 로그인은 user, password, decision=login|cancel. 고르기는 name, access=read|write,
//     decision=connect|cancel. 그 밖의 값은 부르는 쪽이 Hidden에 담는다. 위의 이름이 Hidden에 있으면 화면이 빼고 낸다:
//     숨긴 칸은 사람이 고른 값보다 앞에 보내진다. 오류로 답하지 않는 것은, 앱이 요청에 붙인 모르는 값은 무시해야 해서다.
//   - 폼의 답은 303이 아니라 돌아갈 곳으로 스스로 넘어가는 화면이다(showReturn). 브라우저는 폼의 답이 넘기는 곳과 거기서 다시
//     넘기는 곳에도 form-action을 걸어서, 303이면 앱이 한 번 더 넘길 때 사람이 말없이 이 화면에 남는다.
//   - 돌아갈 주소는 부르는 쪽이 앱의 것인지, 쓸 수 있는 것인지(goodReturn) 확인해서 준다.
//   - 이 컴퓨터로 돌아가는 연결이면 직접 시작했는지 보라고 알린다. 그 주소는 컴퓨터의 어느 프로그램이든 쓸 수 있어서, 누가
//     부탁했는지 서버가 알 수 없다.
//   - 토큰과 요청의 값은 주소가 아니라 숨긴 칸에 둔다. 이 브라우저에는 로그인을 남기지 않는다.

const consentPath = "/oauth/authorize"

// consentFields are the names the forms of the page send for what the person does.
var consentFields = []string{"user", "password", "decision", "name", "access"}

// consentPage is what the consent page shows and what its forms send back.
type consentPage struct {
	App      string     // 연결하려는 것의 이름
	ReturnTo string     // 돌아갈 주소. 부르는 쪽이 믿는 앱의 것인지 이미 확인한 것
	Computer bool       // orbit-mem이 설치된 컴퓨터의 로그인. 아니면 앱이다
	Name     string     // 고칠 수 있는 연결 이름
	Access   Access     // 골라 둔 권한. 비면 읽기
	Signup   Signup     // 로그인 단계의 가입 링크를 고른다. 비면 없다
	Hidden   url.Values // 폼이 그대로 돌려줄 값. consentFields의 이름은 빠진다
}

type consentData struct {
	consentPage
	Login, Writes bool
	Where, User   string
	Returns       string // Where로 돌아간다고 알리는 글의 키
	Own           bool   // 사람의 컴퓨터로 돌아간다
	Action        string // 폼을 보내는 길
}

// showConsentLogin answers with the first step: who wants to connect, and the login. user is the name typed before, and err
// what Login refused it with, or nil.
func (s *Server) showConsentLogin(w http.ResponseWriter, r *http.Request, c consentPage, user string, err error) {
	s.consent(w, r, consentData{consentPage: c, Login: true, User: user}, err)
}

// showConsent answers with the second step: the name and the access of the connection, to take or to leave. err is what was
// wrong with them (ErrBadName), or nil.
func (s *Server) showConsent(w http.ResponseWriter, r *http.Request, c consentPage, err error) {
	s.consent(w, r, consentData{consentPage: c, Writes: c.Access == AccessWrite}, err)
}

func (s *Server) consent(w http.ResponseWriter, r *http.Request, d consentData, err error) {
	d.Hidden = maps.Clone(d.Hidden) // 부르는 쪽의 것은 그대로 둔다
	for _, name := range consentFields {
		delete(d.Hidden, name)
	}
	d.Action = consentPath
	v := newView(r, "web.consent.title")
	d.Where, d.Own = v.returnPlace(d.ReturnTo)
	d.Returns = "web.consent.returns"
	if d.Own {
		d.Returns = "web.consent.returns_computer"
	}
	shown := connectionView{Name: d.App, App: !d.Computer}
	if d.Computer && d.Name != "" {
		shown.Name = d.Name
	}
	link := linkChoose
	if d.Login {
		link = linkNone
	}
	v.about(shown, link)
	v.Data = d
	s.showForm(w, r, "consent", v, err)
}

// loopback says whether host is this computer of the one who reads the page.
func loopback(host string) bool {
	// 화면의 말을 고를 뿐이라, zone이 붙은 루프백 주소도 자기 컴퓨터로 본다.
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.WithZone("").String()
	}
	return cloudapi.IsLocal(host)
}

// returnPlace is where the person goes back to, as they can judge it: the site, or their own computer (own) with the name
// the address has for it.
func (v *view) returnPlace(to string) (place string, own bool) {
	u, err := url.Parse(to)
	if err != nil {
		return "", true
	}
	if loopback(u.Hostname()) {
		return v.T("web.consent.this_computer", strings.TrimSuffix(u.Host, ":"+u.Port())), true
	}
	return u.Hostname(), false
}

// ending is how a request for a connection ended, as the page that leads back says it.
type ending struct{ title, next, computerNext, back, link string }

var (
	endAllowed   = ending{"web.return.allowed", "web.return.allowed_next", "web.return.allowed_next_computer", "web.return.back", ""}
	endCancelled = ending{"web.return.cancelled", "web.return.cancelled_next", "web.return.cancelled_next_computer", "web.return.back", linkNone}
	endRefused   = ending{"web.return.refused", "web.return.refused_next", "web.return.refused_next_computer", "web.return.back", linkNone}
)

// ofComputer is e as the login of a computer hears it: it goes back to the computer and its terminal, not to an app.
func (e ending) ofComputer() ending {
	e.next, e.back = e.computerNext, "web.return.back_computer"
	return e
}

type returnData struct {
	Next string
	Back string            // 링크의 글
	Link template.HTMLAttr // 돌아갈 주소의 href
}

// showReturn answers a form with a page that goes on to the address to by itself, and has a link to it for a browser that
// does not. to is made of the characters of an address only (goodReturn), so the header has it as it is: a browser reads
// all that follows "url=" as the address when it does not begin with a quote.
func (s *Server) showReturn(w http.ResponseWriter, r *http.Request, to string, e ending) {
	v := newView(r, e.title)
	v.Drawing.Link = e.link
	// 템플릿에 주소로 넘기면 따옴표와 괄호를 %로 바꿔 다른 주소가 된다. 그래서 속성을 여기서 만든다
	v.Data = returnData{Next: v.T(e.next), Back: v.T(e.back), Link: template.HTMLAttr(`href="` + html.EscapeString(to) + `"`)}
	w.Header().Set("Refresh", "0; url="+to)
	s.show(w, http.StatusOK, "return", v)
}
