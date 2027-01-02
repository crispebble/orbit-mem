package server

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 웹 화면의 바탕: 화면의 길이 지나는 확인과 머리글, 템플릿으로 답하기. 화면마다의 일은 web_pages.go, web_setup.go, web_signup.go, web_admin.go,
// web_return.go, consent.go에 있다.
//
// 지키는 것:
//   - 화면의 길(need.page)은 모두 guardPage를 지난다. 다른 사이트에서 온 바꾸기의 거절, 머리글, 폼의 크기, 웹 로그인을 거기서
//     본다. 공개 주소의 Host는 그 앞에서 admit이 본다. 처리하는 쪽은 이것들을 다시 하지 않고, 빠뜨릴 수도 없다.
//   - GET은 아무것도 바꾸지 않는다. 바꾸는 것은 POST뿐이고, 값은 주소가 아니라 폼 본문(PostForm)에서만 읽는다. guardPage가
//     POST의 주소 값을 비워서, 처리하는 쪽은 어떻게 읽어도 본문의 값만 얻는다.
//   - 비밀번호, 코드, 토큰은 주소에도 기록에도 넣지 않는다. 돌아갈 곳을 요청에서 받는 것은 로그인 하나뿐이고, 아는
//     기억 화면이 아니면 쓰지 않는다(returnTo).
//   - 글은 모두 web.* 키로 두고 브라우저의 언어로 고른다. 오류의 글(err.Error())은 서버의 언어라 화면에 내지 않는다.
//   - 밖의 글꼴, 그림, 요청이 없고 CSP가 그것을 지킨다. 이 서버의 스크립트는 로그인한 사람의 기억 화면(needMemory)에서만 쓴다. 그 길인지는
//     guardPage가 정해 머리글과 태그의 자리(app.html의 "scripts")를 함께 연다. 화면이 스스로 켜는 깃발은 없다.

const (
	maxForm = 64 << 10 // 가장 긴 비밀번호 두 칸을 주소 꼴로 적어도 이 안이다

	sessionCookieName = "orbit"
)

//go:embed web
var pageFiles embed.FS

// pageParts are the other files a page takes templates from.
var pageParts = map[string][]string{"memories": {"memory.html"}, "changes": {"memory.html"}, "graph": {"memory.html"}}

// pageTemplates are the pages, each with its own "main" inside one of two frames: "app" (layout of a logged-in page, with
// the sidebar) and "layout" (a page without a web login).
var pageTemplates = func() map[string]*template.Template {
	out := map[string]*template.Template{}
	for _, name := range []string{"login", "password", "connections", "access", "revoke", "consent", "return", "setup", "signup", "closed", "problem",
		"users", "user", "adduser", "link", "linkask", "confirm", "settings", "account", "memories", "changes", "graph"} {
		files := []string{"web/layout.html", "web/app.html", "web/drawing.html"}
		for _, part := range pageParts[name] {
			files = append(files, "web/"+part)
		}
		out[name] = template.Must(template.ParseFS(pageFiles, append(files, "web/"+name+".html")...))
	}
	return out
}()

// view is what a template gets. Data is the page's own.
type view struct {
	Lang    i18n.Lang
	Page    string // 템플릿의 이름. show가 적는다
	Title   string
	User    string   // 로그인한 사람. 있으면 로그아웃 버튼이 있다
	Drawing drawing  // 화면 옆의 그림
	Notice  []string // 한 일이나 앞 화면의 알림
	Exposed string   // 공개 주소가 암호화되지 않으면 그렇다는 글의 키. show가 적는다
	Error   string
	Field   string // Error가 가리키는 칸. 비면 폼 전체의 것
	Data    any
	Menu    *menu  // 웹 로그인이 있는 화면에만 있다
	Disk    string // 디스크가 모자라다는 글의 키. 관리자의 화면에만 있다
	Wide    bool   // 목록이나 긴 폼이 있어 글의 자리를 넓힌다
}

// menu is the menu of a logged-in page.
type menu struct {
	Admin   bool
	Section string       // 지금 있는 곳
	Waiting int          // 승인을 기다리는 가입 요청
	Pages   []memoryPage // 이 서버에 있는 기억 화면
	Mark    string       // 로그인한 계정의 표시(accountMark)
	Scripts bool         // 스크립트를 쓸 수 있는 길인가. guardPage만 정한다
	counts  func() menuNumbers

	connections func() int
}

// Counts are the numbers of the memory screens in the menu.
func (m *menu) Counts() menuNumbers { return m.counts() }

// Connections is the number beside the connections in the menu, 0 for none to show.
func (m *menu) Connections() int { return m.connections() }

// T is the text of key in the language of the page.
func (v *view) T(key string, args ...any) string { return i18n.TIn(v.Lang, key, args...) }

// Around is the text of key cut where its %s is, for a page that marks what goes there.
func (v *view) Around(key string) [2]string {
	before, after, _ := strings.Cut(v.T(key, "\x00"), "\x00")
	return [2]string{before, after}
}

// Initial is the letter in the circle beside the name of who is logged in: "" when the name has no letter or number.
func (v *view) Initial() string { return nodeOf(connectionView{Name: v.User}).Initial }

func newView(r *http.Request, title string) *view {
	v := &view{Lang: pageLang(r.Header.Get("Accept-Language"))}
	v.Title = v.T(title)
	if who, ok := r.Context().Value(viewerKey{}).(*viewer); ok {
		v.User, v.Disk = who.name, who.disk
		v.Menu = &menu{who.admin, who.section, who.waiting, who.pages, who.mark, who.scripts, who.counts, who.connections}
	}
	return v
}

// pageLang is the language of the pages for an Accept-Language header: the one we have that the browser wants most,
// English when it wants none of them.
func pageLang(header string) i18n.Lang {
	best, weight := i18n.EN, 0.0
	for part := range strings.SplitSeq(header, ",") {
		tag, params, _ := strings.Cut(part, ";")
		l, ok := i18n.Parse(tag)
		if !ok {
			continue
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				continue
			}
			q = n
		}
		if q > weight {
			best, weight = l, q
		}
	}
	return best
}

// What a page may load and do: pagePolicy for every page, and memoryPolicy for a page of the memories once the login is checked.
const (
	pagePolicy   = "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	memoryPolicy = pagePolicy + "; script-src 'self'; connect-src 'self'"
)

// setPageHeaders are the headers of every page.
func setPageHeaders(h http.Header) {
	h.Set("Content-Security-Policy", pagePolicy)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin") // 주소에 실린 코드(/setup, /password)가 다음 요청의 Referer로 앞단의 기록에 남지 않는다
	h.Set("Cache-Control", "no-store")
}

// guardPage is the check of the pages (need.page).
func (s *Server) guardPage(rt route) http.HandlerFunc {
	// Sec-Fetch-Site를 먼저 보고, 없으면 Origin을 Host와 견준다. 그래서 Referrer-Policy는 no-referrer가 아니라 strict-origin이다:
	// no-referrer면 브라우저가 폼에 Origin: null을 보내 Sec-Fetch-Site 없는 브라우저의 로그인이 모두 거절된다.
	cross := http.NewCrossOriginProtection()
	return func(w http.ResponseWriter, r *http.Request) {
		setPageHeaders(w.Header())
		if cross.Check(r) != nil {
			s.showProblem(w, r, http.StatusForbidden, "web.problem.cross")
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseForm(); err != nil {
				var big *http.MaxBytesError
				if errors.As(err, &big) {
					s.showProblem(w, r, http.StatusRequestEntityTooLarge, "web.problem.form_big")
				} else {
					s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
				}
				return
			}
			r.Form, r.URL.RawQuery = r.PostForm, "" // 주소의 값은 앞단의 기록에 남는다: 받지 않는다
		}
		var id Identity
		if rt.need.login() {
			u, ok := s.signedIn(w, r)
			if !ok {
				return
			}
			id.User = u.ID // 연결이 아니다: 권한이 비어 있어 공간을 열지 못한다
			r = s.withViewer(r, u, rt.need)
			if rt.need == needMemory { // 거절과 이동에는 스크립트를 열 까닭이 없다
				w.Header().Set("Content-Security-Policy", memoryPolicy)
			}
		}
		rt.handle(w, r, id)
	}
}

// signedIn is the account of the request's web session, or it has answered (loggedOut).
func (s *Server) signedIn(w http.ResponseWriter, r *http.Request) (User, bool) {
	u, err := s.accounts.Session(s.sessionToken(r))
	switch {
	case errors.Is(err, ErrNoSession):
		s.loggedOut(w, r)
	case err != nil:
		s.showServerError(w, r, err)
	default:
		return u, true
	}
	return User{}, false
}

// cookie is the session cookie with no value. __Host-는 https에서만 붙일 수 있다.
func (s *Server) cookie() *http.Cookie {
	c := &http.Cookie{Name: sessionCookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if s.public.scheme == "https" {
		c.Name, c.Secure = "__Host-"+sessionCookieName, true
	}
	return c
}

func (s *Server) sessionToken(r *http.Request) string {
	c, err := r.Cookie(s.cookie().Name)
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *Server) clearCookie(w http.ResponseWriter) {
	c := s.cookie()
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// show answers with the page name. It is made whole before it is sent: a page that fails half way is not.
func (s *Server) show(w http.ResponseWriter, status int, name string, v *view) {
	v.Page, v.Exposed = name, s.exposed()
	frame := "layout"
	if v.Menu != nil {
		frame = "app"
	}
	var b bytes.Buffer
	if err := pageTemplates[name].ExecuteTemplate(&b, frame, v); err != nil {
		s.log.Printf("page %s: %v", name, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// exposed is the key of what a page that asks for a password says about the public address: "" when nobody on the way can read
// what is sent to it.
func (s *Server) exposed() string {
	if s.public == nil || !s.public.origin().Exposed() {
		return ""
	}
	if ip, err := netip.ParseAddr(s.public.name()); err == nil && ip.Unmap().IsPrivate() {
		return "web.exposed.near"
	}
	return "web.exposed.far"
}

// problemData is the way on from a page that says only what is wrong: To, called by the text of the key Back, or none.
type problemData struct{ To, Back string }

// showProblem answers with a page that says only what is wrong (the text of key).
func (s *Server) showProblem(w http.ResponseWriter, r *http.Request, status int, key string) {
	d := problemData{"/connections", "web.problem.back"}
	if status == http.StatusMisdirectedRequest { // 다른 Host에서의 링크는 다시 그 Host로 간다
		d = problemData{}
	}
	s.problem(w, r, status, key, d)
}

func (s *Server) problem(w http.ResponseWriter, r *http.Request, status int, key string, d problemData) {
	s.titledProblem(w, r, status, "web.problem.title", key, d)
}

// titledProblem is problem under the heading of the page it stands for (the text of title).
func (s *Server) titledProblem(w http.ResponseWriter, r *http.Request, status int, title, key string, d problemData) {
	v := newView(r, title)
	v.Error = v.T(key)
	v.Drawing.Link = linkNone
	v.Data = d
	s.show(w, status, "problem", v)
}

func (s *Server) showServerError(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Printf("error %v", err)
	s.showProblem(w, r, http.StatusInternalServerError, "web.problem.server")
}

// What a form refuses by itself, beside the errors of the accounts.
var (
	errMismatch = errors.New("passwords differ")
	errUserName = errors.New("not a name for an account") // ErrBadName은 연결의 이름을 받는 폼의 것이다
)

// refuse puts into v what a form says for err, and gives the status of the answer. It is false for an error that is not the
// person's to put right: the server's own trouble.
func (v *view) refuse(h http.Header, err error) (status int, ok bool) {
	switch {
	case errors.Is(err, ErrBadLogin): // 까닭이 무엇이든 같은 글이다
		status, v.Error, v.Field = http.StatusForbidden, v.T("web.err.login"), "password"
	case errors.Is(err, ErrWaiting): // 비밀번호는 맞았다
		status, v.Error = http.StatusForbidden, v.T("web.err.waiting")
	case errors.Is(err, ErrNoSession): // 허락의 로그인이 고르는 사이에 끝났다. 로그인 단계를 다시 보인다
		status, v.Error = http.StatusForbidden, v.T("web.login.ended")
	case errors.Is(err, ErrTooMany):
		h.Set("Retry-After", "60")
		status, v.Error = http.StatusTooManyRequests, v.T("web.err.too_many")
	case errors.Is(err, ErrBusy):
		h.Set("Retry-After", "5")
		status, v.Error = http.StatusServiceUnavailable, v.T("web.err.busy")
	case errors.Is(err, ErrBadPassword):
		status, v.Error, v.Field = http.StatusUnprocessableEntity, v.T("web.err.bad_password"), "password"
	case errors.Is(err, errMismatch):
		status, v.Error, v.Field = http.StatusUnprocessableEntity, v.T("web.err.mismatch"), "confirm"
	case errors.Is(err, errUserName):
		status, v.Error, v.Field = http.StatusUnprocessableEntity, v.T("web.err.user_name"), "user"
	case errors.Is(err, ErrBadName):
		status, v.Error, v.Field = http.StatusUnprocessableEntity, v.T("web.err.name"), "name"
	default:
		return v.refuseSignup(h, err)
	}
	return status, true
}

// showForm answers with a form again: with what err says about it, or as it is when err is nil.
func (s *Server) showForm(w http.ResponseWriter, r *http.Request, name string, v *view, err error) {
	status := http.StatusOK
	if err != nil {
		var ok bool
		if status, ok = v.refuse(w.Header(), err); !ok {
			s.showServerError(w, r, err)
			return
		}
	}
	s.show(w, status, name, v)
}
