package server

import (
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// 연결 허락 화면: 사람이 컴퓨터나 앱의 연결을 허락하는 곳. 길과 허락의 규칙은 부르는 쪽(OAuth)의 것이고, 여기는 화면만 만든다.
//
// 지키는 것:
//   - 두 단계다. 먼저 로그인하고(showConsentLogin), 그다음 이름과 권한을 고른다(showConsent). 두 폼 모두 consentPath로 보낸다.
//   - 폼이 보내는 값: 로그인은 user, password, decision=login|cancel. 고르기는 name, access=read|write,
//     decision=connect|cancel. 그 밖의 값은 부르는 쪽이 Hidden에 담는다. 위의 이름이 Hidden에 있으면 화면이 빼고 낸다:
//     숨긴 칸은 사람이 고른 값보다 앞에 보내진다. 오류로 답하지 않는 것은, 앱이 요청에 붙인 모르는 값은 무시해야 해서다.
//   - 폼의 답은 돌아갈 곳으로 넘긴다(303). 브라우저는 넘겨받는 곳에도 form-action을 걸어서, 그 origin을 CSP에 더한다.
//     CSP에 적지 못하는 주소면 브라우저가 말없이 막으므로 화면을 내지 않는다. 부르는 쪽은 canReturnTo로 먼저 묻는다.
//     돌아갈 곳이 다른 origin으로 한 번 더 넘기면 Chromium은 그것도 막는다. 코드는 앱에 닿지만 사람은 이 화면에 남는다.
//   - 토큰과 요청의 값은 주소가 아니라 숨긴 칸에 둔다. 이 브라우저에는 로그인을 남기지 않는다.

const consentPath = "/oauth/authorize"

// consentFields are the names the forms of the page send for what the person does.
var consentFields = []string{"user", "password", "decision", "name", "access"}

// consentPage is what the consent page shows and what its forms send back.
type consentPage struct {
	App      string     // 연결하려는 것의 이름
	ReturnTo string     // 돌아갈 주소. 부르는 쪽이 믿는 앱의 것인지 이미 확인한 것
	Name     string     // 고칠 수 있는 연결 이름
	Access   Access     // 골라 둔 권한. 비면 읽기
	Hidden   url.Values // 폼이 그대로 돌려줄 값. consentFields의 이름은 빠진다
}

type consentData struct {
	consentPage
	Login, Writes bool
	Where, User   string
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
	if !canReturnTo(d.ReturnTo) {
		setPageHeaders(w.Header(), "")
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.return_to")
		return
	}
	setPageHeaders(w.Header(), formTarget(d.ReturnTo))
	d.Hidden = maps.Clone(d.Hidden) // 부르는 쪽의 것은 그대로 둔다
	for _, name := range consentFields {
		delete(d.Hidden, name)
	}
	d.Action = consentPath
	v := newView(r, "web.consent.title")
	d.Where = v.returnPlace(d.ReturnTo)
	v.Data = d
	s.showForm(w, r, "consent", v, err)
}

// loopback says whether host is this computer of the one who reads the page.
func loopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || err == nil && ip.IsLoopback()
}

// returnPlace is where the person goes back to, as they can judge it: the site, or their own computer (loopback and the
// addresses that open an app on it).
func (v *view) returnPlace(to string) string {
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || loopback(u.Hostname()) {
		return v.T("web.consent.this_computer")
	}
	return u.Hostname()
}

// canReturnTo says whether the consent page can send the person back to the address to: a browser follows the answer to
// its form only to a place its CSP names. It is false for a host with characters a CSP source has none of (an underscore,
// letters outside ASCII), for schemes that run or open what is in them, and for an address without a scheme. It says
// nothing of whether the address is one of a trusted app.
func canReturnTo(to string) bool { return formTarget(to) != "" }

var schemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)

// formTarget is the source that form-action needs for a redirect to the address to, "" when to is not one a source can be
// written for. 값이 머리글에 들어가므로 정해 둔 글자만 지난다.
func formTarget(to string) string {
	u, err := url.Parse(to)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "http", "https":
		host, port := strings.ToLower(u.Hostname()), u.Port()
		if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
			return u.Scheme + ":" // CSP의 주소 꼴에는 IPv6를 적지 못한다
		}
		if !hostPattern.MatchString(host) {
			return ""
		}
		if port != "" {
			host = net.JoinHostPort(host, port)
		}
		return u.Scheme + "://" + host
	case "", "javascript", "data", "vbscript", "file", "blob":
		return ""
	}
	if !schemePattern.MatchString(u.Scheme) {
		return ""
	}
	return u.Scheme + ":"
}
