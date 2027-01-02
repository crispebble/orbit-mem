package server

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// 화면마다의 일: 로그인, 비밀번호 정하기, 연결 목록. 확인과 머리글은 web.go가 앞에서 한다.
//
// 연결을 바꾸는 것은 웹 로그인의 토큰을 받는 ChangeAccess와 EndConnection뿐이다. 바꾼 뒤에는 목록으로 보내고(303), 알림은
// 주소의 정해 둔 낱말과 연결 id로만 만든다: 목록에서 그 연결의 지금 상태를 다시 읽어 쓴다.

// toLogin sends the person to the login page with one of its notices.
func toLogin(w http.ResponseWriter, r *http.Request, notice string) {
	http.Redirect(w, r, "/login?notice="+notice, http.StatusSeeOther)
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, _ Identity) {
	http.Redirect(w, r, s.firstPage(s.sessionToken(r)), http.StatusSeeOther)
}

func (s *Server) style(w http.ResponseWriter, r *http.Request, _ Identity) {
	s.asset(w, r, "style.css", "text/css; charset=utf-8")
}

// memoryStyle is the look of the pages of the memories, which only they load.
func (s *Server) memoryStyle(w http.ResponseWriter, r *http.Request, _ Identity) {
	s.asset(w, r, "memory.css", "text/css; charset=utf-8")
}

// appScript is the script that changes parts of a page in place. Only a page that may run a script loads it
// (needMemory), and the pages work without it.
func (s *Server) appScript(w http.ResponseWriter, r *http.Request, _ Identity) {
	s.asset(w, r, "app.js", "text/javascript; charset=utf-8")
}

// graphScript draws the graph page, which alone loads it.
func (s *Server) graphScript(w http.ResponseWriter, r *http.Request, _ Identity) {
	s.asset(w, r, "graph.js", "text/javascript; charset=utf-8")
}

// asset answers with the file name of the pages that the browser may keep: it asks each time whether what it has is still
// the same, so a new server shows its own look at once. 꾸밈 파일의 길은 모두 이것으로 답한다.
func (s *Server) asset(w http.ResponseWriter, r *http.Request, name, contentType string) {
	b, err := pageFiles.ReadFile("web/" + name)
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	sum := sha256.Sum256(b)
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "no-cache") // 화면의 no-store를 바꾼다
	h.Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b)) // If-None-Match가 맞으면 304
}

type loginData struct {
	Name   string
	Next   string // 로그인한 뒤 돌아갈 기억 화면(returnTo)
	Signup Signup // 가입 링크를 고른다
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	next := r.URL.Query().Get("next")
	token := s.sessionToken(r)
	if _, err := s.accounts.Session(token); err == nil {
		http.Redirect(w, r, s.afterLogin(next, token), http.StatusSeeOther)
		return
	}
	v := newView(r, "web.login.title")
	switch notice := r.URL.Query().Get("notice"); notice {
	case "ended":
		v.Notice = []string{v.T("web.login.ended")}
	case "out":
		v.Notice = []string{v.T("web.login.out")}
	case "password":
		v.Notice = []string{v.T("web.login.password_set")}
	case "password-all":
		v.Notice = []string{v.T("web.login.password_set_all")}
	case "setup-done":
		v.Notice = []string{v.T("web.setup.done")}
	default:
		v.Notice = v.signupNotice(notice)
	}
	v.Data = loginData{Next: s.returnTo(next), Signup: s.signupNow()}
	s.show(w, http.StatusOK, "login", v)
}

func (s *Server) logIn(w http.ResponseWriter, r *http.Request, _ Identity) {
	name, next, token := r.PostForm.Get("user"), r.PostForm.Get("next"), ""
	u, err := s.accounts.Login(name, r.PostForm.Get("password"), s.remoteAddr(r))
	if err == nil {
		token, err = s.signIn(w, r, u)
	}
	if err != nil {
		v := newView(r, "web.login.title")
		v.Data = loginData{Name: name, Next: s.returnTo(next), Signup: s.signupNow()}
		s.showForm(w, r, "login", v, err)
		return
	}
	http.Redirect(w, r, s.afterLogin(next, token), http.StatusSeeOther)
}

// signIn logs this browser in to u, which the accounts have just checked, and gives the token of the login. It answers nothing.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, u User) (token string, err error) {
	token, until, err := s.accounts.StartSession(u)
	if err != nil {
		return "", err
	}
	if old := s.sessionToken(r); old != "" { // 이 브라우저의 앞 로그인은 더 쓰지 않는다
		if err := s.accounts.EndSession(old); err != nil {
			s.log.Printf("error %v", err)
		}
	}
	c := s.cookie()
	c.Value, c.MaxAge = token, int(until.Sub(s.accounts.Now()).Round(time.Second).Seconds())
	http.SetCookie(w, c)
	return token, nil
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request, _ Identity) {
	if token := s.sessionToken(r); token != "" { // 로그인 없이 보낸 것은 DB를 쓰지 않는다
		if err := s.accounts.EndSession(token); err != nil {
			s.showServerError(w, r, err)
			return
		}
	}
	s.clearCookie(w)
	// app.js는 찾은 말을 탭의 sessionStorage에 둔다. app.js가 없는 화면에서 로그아웃해도 남지 않게 브라우저가 지운다
	// (암호화된 연결에서만 듣는다. 다른 연결에서는 다음 기억 화면의 app.js가 다른 계정의 것을 지운다)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	toLogin(w, r, "out")
}

type passwordData struct {
	Code   string
	EndAll bool
}

// passwordPage is the link of a password code: opening it does not use the code up, and does not say whether it is good.
// 여는 것은 시도로 세지 않으므로, 맞는지 알리면 제한 없이 맞혀 볼 수 있다. 코드 없이 열면 링크를 받으라고만 한다.
func (s *Server) passwordPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	code := r.URL.Query().Get("code")
	if code == "" {
		s.passwordProblem(w, r, http.StatusOK, "web.password.no_link")
		return
	}
	v := newView(r, "web.password.title")
	v.Data = passwordData{Code: code}
	s.show(w, http.StatusOK, "password", v)
}

// passwordProblem answers without a form: there is no code to set a password with. The way on is the login.
func (s *Server) passwordProblem(w http.ResponseWriter, r *http.Request, status int, key string) {
	s.titledProblem(w, r, status, "web.password.title", key, problemData{"/login", "web.password.to_login"})
}

func (s *Server) setPassword(w http.ResponseWriter, r *http.Request, _ Identity) {
	in := passwordData{Code: r.PostForm.Get("code"), EndAll: r.PostForm.Get("revoke") != ""}
	password := r.PostForm.Get("password")
	err := errMismatch // 다르면 코드를 쓰지 않는다
	if password == r.PostForm.Get("confirm") {
		err = s.accounts.SetPassword(in.Code, password, s.remoteAddr(r), in.EndAll)
	}
	if errors.Is(err, ErrBadPasswordCode) { // 손으로 고칠 칸이 없다: 새 링크를 받아야 한다
		s.passwordProblem(w, r, http.StatusForbidden, "web.password.dead_link")
		return
	}
	if err != nil {
		v := newView(r, "web.password.title")
		v.Data = in // 비밀번호는 다시 싣지 않는다
		s.showForm(w, r, "password", v, err)
		return
	}
	s.clearCookie(w) // 앞의 로그인은 모두 끝났다
	if in.EndAll {
		toLogin(w, r, "password-all")
		return
	}
	toLogin(w, r, "password")
}

// connectionView is a connection as the pages show it.
type connectionView struct {
	ID, Name     string
	Kind, Access string // 화면의 글
	App, Writes  bool
	When         string // 마지막 사용. 끊은 연결이면 끊은 때
	Exact        string // When을 시각까지
	Machine      string // When의 datetime
}

func (v *view) connection(d Device, now time.Time) connectionView {
	c := connectionView{ID: d.ID, Name: d.Name, App: d.Kind == KindApp, Writes: d.Access.allows(AccessWrite),
		Kind: v.T("web.kind.device"), Access: v.T("web.access.read")}
	if c.App {
		c.Kind = v.T("web.kind.app")
	}
	if c.Writes {
		c.Access = v.T("web.access.write")
	}
	at := d.UsedAt
	if d.RevokedAt != 0 {
		at = d.RevokedAt
	}
	if at != 0 {
		t := time.UnixMilli(at).Local()
		c.When, c.Exact, c.Machine = v.ago(t, now), t.Format(v.T("web.time_layout")), t.Format(time.RFC3339)
	}
	return c
}

// ago says when at was: how long before now when it is within a week, else the day.
func (v *view) ago(at, now time.Time) string {
	switch past := now.Sub(at); {
	case past < time.Minute:
		return v.T("web.ago.now")
	case past < time.Hour:
		return v.T("web.ago.minutes", int(past/time.Minute))
	case past < 24*time.Hour:
		return v.T("web.ago.hours", int(past/time.Hour))
	case past < 7*24*time.Hour:
		return v.T("web.ago.days", int(past/(24*time.Hour)))
	default:
		return at.Format(v.T("web.date_layout"))
	}
}

// about makes v the page of one connection: its data, and the drawing with link.
func (v *view) about(c connectionView, link string) {
	n := nodeOf(c)
	v.Data, v.Drawing = c, drawing{Link: link, One: &n}
}

// Node is c in the drawing: the list has the same sign for it.
func (c connectionView) Node() node { return nodeOf(c) }

type listData struct {
	Active, Ended []connectionView
	Start         startData
}

// startData is how to connect to this server: only what works at its address.
type startData struct {
	Address, Computer string // 컴퓨터가 로그인할 주소와, 어디서 하는지의 글의 키
	NeedsNew          bool   // 0.28.0의 컴퓨터는 다른 컴퓨터의 http를 거절한다
	Apps              string // 앱을 연결하는 글의 키. 앱의 연결을 받지 않는 서버면 비어 있다
	AppAddress        string // 앱이 연결할 주소. 앱이 쓸 수 없는 서버면 비어 있다
}

func (s *Server) start() startData {
	d := startData{Address: s.public.String(), Computer: "web.start.computer_how", NeedsNew: s.public.origin().Exposed()}
	if cloudapi.IsLocal(s.public.name()) {
		d.Computer = "web.start.computer_here"
	}
	switch {
	case s.noApps:
	case s.public.scheme != "https":
		d.Apps = "web.start.apps_https"
	case s.public.inside():
		d.Apps = "web.start.apps_inside"
	default:
		d.Apps, d.AppAddress = "web.start.apps_how", d.Address+pathMCP
	}
	return d
}

// connections is the list: the connection used last first, the ended ones apart.
func (s *Server) connections(w http.ResponseWriter, r *http.Request, id Identity) {
	ds, err := s.accounts.Devices(id.User)
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	slices.SortStableFunc(ds, func(a, b Device) int {
		return cmp.Or(cmp.Compare(b.UsedAt, a.UsedAt), cmp.Compare(b.CreatedAt, a.CreatedAt))
	})
	v := newView(r, "web.list.title")
	notice, about := r.URL.Query().Get("notice"), r.URL.Query().Get("id")
	data := listData{Start: s.start()}
	if v.Notice = v.signupNotice(notice); notice == "setup-done" {
		v.Notice = []string{v.T("web.setup.done")}
	}
	for _, d := range ds {
		c := v.connection(d, s.accounts.Now())
		if d.ID == about {
			v.listNotice(notice, d, c)
		}
		if d.RevokedAt != 0 {
			data.Ended = append(data.Ended, c)
		} else {
			data.Active = append(data.Active, c)
		}
	}
	v.Data, v.Drawing, v.Wide = data, drawConnections(data.Active), true
	s.show(w, http.StatusOK, "connections", v)
}

// listNotice says what was just done with d, when d is as that left it.
func (v *view) listNotice(notice string, d Device, c connectionView) {
	switch {
	case notice == "ended" && d.RevokedAt != 0:
		v.Notice = []string{v.T("web.list.ended_done", d.Name)}
	case notice == "access" && d.RevokedAt == 0:
		if c.Writes {
			v.Notice = []string{v.T("web.list.now_write", d.Name)}
		} else {
			v.Notice = []string{v.T("web.list.now_read", d.Name)}
		}
		if c.App { // 앱은 연결할 때 도구 목록을 받는다
			v.Notice = append(v.Notice, v.T("web.list.reconnect"))
		}
	}
}

func backToList(w http.ResponseWriter, r *http.Request, notice, device string) {
	http.Redirect(w, r, "/connections?notice="+notice+"&id="+url.QueryEscape(device), http.StatusSeeOther)
}

// connectionOf is the connection {id} of the account that is not ended, or it answers that there is none. Another account's
// is not there either.
func (s *Server) connectionOf(w http.ResponseWriter, r *http.Request, user string) (Device, bool) {
	ds, err := s.accounts.Devices(user)
	if err != nil {
		s.showServerError(w, r, err)
		return Device{}, false
	}
	i := slices.IndexFunc(ds, func(d Device) bool { return d.ID == r.PathValue("id") && d.RevokedAt == 0 })
	if i < 0 {
		s.showProblem(w, r, http.StatusNotFound, "web.problem.gone")
		return Device{}, false
	}
	return ds[i], true
}

// accessPage asks for the password before a connection is raised to read and write.
func (s *Server) accessPage(w http.ResponseWriter, r *http.Request, id Identity) {
	d, ok := s.connectionOf(w, r, id.User)
	if !ok {
		return
	}
	if d.Access.allows(AccessWrite) {
		http.Redirect(w, r, "/connections", http.StatusSeeOther)
		return
	}
	v := newView(r, "web.access.title")
	v.about(v.connection(d, s.accounts.Now()), linkWrite)
	s.show(w, http.StatusOK, "access", v)
}

func (s *Server) changeAccessPage(w http.ResponseWriter, r *http.Request, id Identity) {
	device := r.PathValue("id")
	err := s.accounts.ChangeAccess(s.sessionToken(r), device, Access(r.PostForm.Get("access")), r.PostForm.Get("password"), s.remoteAddr(r))
	switch {
	case err == nil:
		backToList(w, r, "access", device)
	case errors.Is(err, ErrNoSession):
		toLogin(w, r, "ended")
	case errors.Is(err, ErrNoDevice):
		s.showProblem(w, r, http.StatusNotFound, "web.problem.gone")
	case errors.Is(err, ErrBadAccess):
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
	default: // 비밀번호를 보는 것은 올릴 때뿐이라, 남은 거절은 올리는 화면의 것이다
		d, ok := s.connectionOf(w, r, id.User)
		if !ok {
			return
		}
		v := newView(r, "web.access.title")
		v.about(v.connection(d, s.accounts.Now()), linkWrite)
		status, ok := v.refuse(w.Header(), err)
		if !ok {
			s.showServerError(w, r, err)
			return
		}
		if errors.Is(err, ErrBadLogin) {
			v.Error = v.T("web.err.password_again")
		}
		s.show(w, status, "access", v)
	}
}

// revokePage asks before a connection is ended.
func (s *Server) revokePage(w http.ResponseWriter, r *http.Request, id Identity) {
	d, ok := s.connectionOf(w, r, id.User)
	if !ok {
		return
	}
	v := newView(r, "web.revoke.title")
	v.about(v.connection(d, s.accounts.Now()), linkEnded)
	s.show(w, http.StatusOK, "revoke", v)
}

func (s *Server) endConnection(w http.ResponseWriter, r *http.Request, _ Identity) {
	device := r.PathValue("id")
	switch err := s.accounts.EndConnection(s.sessionToken(r), device); {
	case err == nil:
		backToList(w, r, "ended", device)
	case errors.Is(err, ErrNoSession):
		toLogin(w, r, "ended")
	case errors.Is(err, ErrNoDevice):
		s.showProblem(w, r, http.StatusNotFound, "web.problem.gone")
	default:
		s.showServerError(w, r, err)
	}
}
