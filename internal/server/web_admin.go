package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 관리자의 화면(사용자, 설정)과 누구에게나 있는 내 계정.
//
// 지키는 것:
//   - 사용자와 설정의 길은 routes가 모두 adminOnly로 감싼다. 관리자가 아니면 보는 것도 바꾸는 것도 없는 주소와 같은 404다. 화면을
//     연 뒤에 표시가 빠진 것은 바꾸는 메서드가 그 트랜잭션에서 다시 본다(ErrNotAdmin). 그것도 404로 답한다.
//   - GET은 아무것도 바꾸지 않는다. 거절, 중지, 비밀번호 링크, 모두 거절은 GET이 확인 화면이고 POST가 한다.
//   - 아이디와 가입 요청의 말은 모르는 사람의 글이다. 글자로만 보이고 <bdi>로 감싼다(phrase). 기록에 적지 않는다.
//   - 만든 비밀번호 링크는 POST의 답에 한 번 보인다. 주소, 기록, 이동에 싣지 않는다.
//   - 남의 기억을 읽는 화면은 없다. 계정의 DB에서 읽는 것은 크기 하나다(spaces.size).

// viewer is who is logged in on a page of a web session, as guardPage read it for this request. newView puts it on the page.
type viewer struct {
	name    string
	admin   bool
	section string       // 메뉴에서 지금 있는 곳: 길의 첫 마디
	waiting int          // 승인을 기다리는 가입 요청. 관리자에게만 센다
	disk    string       // 디스크가 모자라다는 글의 키. 관리자의 화면에만 있다
	pages   []memoryPage // 메뉴에 놓을 기억 화면
	mark    string       // 계정의 표시(accountMark)
	scripts bool         // 스크립트를 쓸 수 있는 길인가
	counts  func() menuNumbers

	connections func() int // 끊지 않은 연결의 수
}

type viewerKey struct{}

// withViewer is r, for a route of need n, with the account u of its web session, for the pages made for it. 틀이 있는 화면은
// 모두 메뉴의 수를 기억 DB에서 센다. 읽지 못하면 수 없이 나온다.
func (s *Server) withViewer(r *http.Request, u User, n need) *http.Request {
	section, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	who := &viewer{name: u.Name, admin: u.Admin, section: section, pages: s.menuPages(), mark: accountMark(u.ID), scripts: n == needMemory}
	if u.Admin {
		waiting, err := s.accounts.Applicants()
		if err != nil {
			s.log.Printf("error %v", err) // 건수 없이 보인다
		}
		who.waiting = len(waiting)
		if section == "users" || section == "settings" {
			switch err := s.DiskShort(); {
			case errors.Is(err, ErrDiskLow):
				who.disk = "web.admin.disk_low"
			case err != nil:
				who.disk = "web.admin.disk_unknown"
			}
		}
	}
	// 틀을 그릴 때 한 번만 센다. 이동과 거절에는 세지 않는다.
	token := s.sessionToken(r)
	who.counts = sync.OnceValue(func() menuNumbers { return s.menuCounts(token) })
	who.connections = sync.OnceValue(func() int { return s.liveConnections(u.ID) })
	return r.WithContext(context.WithValue(r.Context(), viewerKey{}, who))
}

// liveConnections is how many connections of the account user have not ended, as the title of the list of connections
// counts them. 0 when they cannot be read.
func (s *Server) liveConnections(user string) (n int) {
	ds, err := s.accounts.Devices(user)
	if err != nil {
		s.log.Printf("error %v", err) // 수 없이 보인다
		return 0
	}
	for _, d := range ds {
		if d.RevokedAt == 0 {
			n++
		}
	}
	return n
}

// adminOnly is handle for an admin. Anyone else is told that there is no such page.
func (s *Server) adminOnly(handle deviceHandler) deviceHandler {
	return func(w http.ResponseWriter, r *http.Request, id Identity) {
		if who, _ := r.Context().Value(viewerKey{}).(*viewer); who == nil || !who.admin {
			notFound(w, r)
			return
		}
		handle(w, r, id)
	}
}

// notFound answers as a path the server does not have does: the headers of the pages would tell the two apart.
func notFound(w http.ResponseWriter, r *http.Request) {
	for _, header := range []string{"Content-Security-Policy", "X-Frame-Options", "X-Content-Type-Options", "Referrer-Policy"} {
		w.Header().Del(header)
	}
	http.NotFound(w, r)
}

// phrase is a text with the name of an account in it: the page shows the name apart from the direction of the rest.
type phrase struct{ Before, Name, After string }

func (v *view) phrase(key, name string) phrase {
	around := v.Around(key)
	return phrase{around[0], name, around[1]}
}

// isolated is name for a text that cannot mark it up, kept from turning the direction of what is around it.
func isolated(name string) string { return "\u2068" + name + "\u2069" }

// refusedAdmin answers for the errors every change of an admin can give, and says whether err was one.
func (s *Server) refusedAdmin(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, ErrNoSession):
		toLogin(w, r, "ended")
	case errors.Is(err, ErrNotAdmin):
		notFound(w, r)
	default:
		return false
	}
	return true
}

// usersProblem says why nothing was done, with the way back to to.
func (s *Server) usersProblem(w http.ResponseWriter, r *http.Request, status int, key, to string) {
	v := newView(r, "web.problem.title")
	v.Error, v.Data = v.T(key), problemData{to, "web.users.back"}
	v.Drawing.Link, v.Wide = linkNone, true
	s.show(w, status, "problem", v)
}

func (s *Server) noAccount(w http.ResponseWriter, r *http.Request) {
	s.usersProblem(w, r, http.StatusNotFound, "web.problem.no_account", "/users")
}

func (s *Server) notWaiting(w http.ResponseWriter, r *http.Request) {
	s.usersProblem(w, r, http.StatusConflict, "web.problem.not_waiting", "/users")
}

// accountOf is the account {id}, or it answers that there is none.
func (s *Server) accountOf(w http.ResponseWriter, r *http.Request) (User, bool) {
	users, err := s.accounts.Users()
	if err != nil {
		s.showServerError(w, r, err)
		return User{}, false
	}
	i := slices.IndexFunc(users, func(u User) bool { return u.ID == r.PathValue("id") })
	if i < 0 {
		s.noAccount(w, r)
		return User{}, false
	}
	return users[i], true
}

// applicant is the request to sign up of the account {id}, or it answers that nothing waits.
func (s *Server) applicant(w http.ResponseWriter, r *http.Request) (Applicant, bool) {
	waiting, err := s.accounts.Applicants()
	if err != nil {
		s.showServerError(w, r, err)
		return Applicant{}, false
	}
	i := slices.IndexFunc(waiting, func(a Applicant) bool { return a.ID == r.PathValue("id") })
	if i < 0 {
		s.notWaiting(w, r)
		return Applicant{}, false
	}
	return waiting[i], true
}

// size is a number of bytes as the pages say it.
func (v *view) size(bytes int64) string {
	switch {
	case bytes == 0:
		return v.T("web.size.mb", 0)
	case bytes < 1<<20:
		return v.T("web.size.tiny")
	}
	return v.T("web.size.mb", bytes>>20)
}

// usage says how much the memories of u take, of what it may take. One whose DB cannot be read says so: the page still
// comes.
func (s *Server) usage(v *view, u User, most int64) string {
	used, err := s.spaces.size(u.Space)
	switch {
	case err != nil:
		s.log.Printf("size %s: %v", u.Space, err)
		return v.T("web.size.unknown")
	case u.Admin:
		return v.size(used)
	}
	return v.T("web.size.of", v.size(most), v.size(used))
}

// stateFacts are what an account is, each in words: a color alone would not tell.
func (v *view) stateFacts(u User) (out []string) {
	if u.Admin {
		out = append(out, v.T("web.state.admin"))
	}
	switch {
	case u.State == StateStopped:
		return append(out, v.T("web.state.stopped"))
	case u.State == StateWaiting:
		return append(out, v.T("web.state.waiting"))
	case !u.HasPassword:
		return append(out, v.T("web.state.no_password"))
	case u.Admin:
		return out
	}
	return append(out, v.T("web.state.active"))
}

// day says when at was by the day: today with its time, yesterday, or the date.
func (v *view) day(at, now time.Time) string {
	sameDay := func(a, b time.Time) bool { return a.Year() == b.Year() && a.YearDay() == b.YearDay() }
	switch {
	case sameDay(at, now):
		return v.T("web.day.today", at.Format(v.T("web.day.clock")))
	case sameDay(at, now.AddDate(0, 0, -1)):
		return v.T("web.day.yesterday")
	}
	return at.Format(v.T("web.date_layout"))
}

// personView is an account, or a request to sign up, as a row shows it.
type personView struct {
	ID, Name, Initial string
	Note, Facts       string
	Off               bool // 중지한 계정
}

func person(id, name string) personView {
	return personView{ID: id, Name: name, Initial: nodeOf(connectionView{Name: name, App: true}).Initial}
}

type usersData struct{ Requests, People []personView }

func (v *view) requests(waiting []Applicant, now time.Time) []personView {
	out := make([]personView, 0, len(waiting))
	for _, a := range waiting {
		p := person(a.ID, a.Name)
		p.Note = a.Note
		if when := v.day(time.UnixMilli(a.At).Local(), now); when == v.T("web.day.yesterday") {
			p.Facts = v.T("web.users.asked_yesterday") // 「어제에」라고는 하지 않는다
		} else {
			p.Facts = v.T("web.users.asked", when)
		}
		out = append(out, p)
	}
	return out
}

func (s *Server) usersPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	users, err := s.accounts.Users()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	waiting, err := s.accounts.Applicants()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	settings, err := s.accounts.Settings()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	v := newView(r, "web.users.title")
	d := usersData{Requests: v.requests(waiting, s.accounts.Now().Local())}
	for _, u := range users {
		if u.State == StateWaiting {
			continue
		}
		if r.Context().Err() != nil { // 브라우저가 떠났으면 남은 DB를 열지 않는다
			return
		}
		p := person(u.ID, u.Name)
		p.Off = u.State == StateStopped
		facts := append(v.stateFacts(u), v.T("web.user.connections", u.Devices), s.usage(v, u, settings.MaxBytes))
		p.Facts = strings.Join(facts, ", ")
		d.People = append(d.People, p)
	}
	switch notice := r.URL.Query().Get("notice"); notice {
	case "approved": // 승인한 계정이 지금 쓰는 계정일 때만 말한다
		i := slices.IndexFunc(users, func(u User) bool { return u.ID == r.URL.Query().Get("id") && u.State == StateActive })
		if i >= 0 {
			v.Notice = []string{v.T("web.users.approved", isolated(users[i].Name))}
		}
	case "denied":
		v.Notice = []string{v.T("web.users.denied")}
	case "denied-all":
		v.Notice = []string{v.T("web.users.denied_all")}
	case "denied-none":
		v.Notice = []string{v.T("web.users.denied_none")}
	}
	v.Data, v.Wide = d, true
	s.show(w, http.StatusOK, "users", v)
}

type addUserData struct {
	Name    string
	TakenID string // 그 아이디를 이미 쓰는 계정
	Open    phrase // 그 계정의 관리 화면으로 가는 글
}

func (s *Server) addUserPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	v := newView(r, "web.add.title")
	v.Data, v.Wide = addUserData{}, true
	s.show(w, http.StatusOK, "adduser", v)
}

func (s *Server) addUser(w http.ResponseWriter, r *http.Request, _ Identity) {
	name := r.PostForm.Get("user")
	u, code, until, err := s.accounts.Invite(s.sessionToken(r), name)
	switch {
	case err == nil:
		s.showLink(w, r, u, code, until)
	case s.refusedAdmin(w, r, err):
	default:
		if errors.Is(err, ErrBadName) {
			err = errUserName
		}
		v := newView(r, "web.add.title")
		v.Data, v.Wide = addUserData{Name: name}, true
		if errors.Is(err, ErrUserExists) {
			switch taken, failed := s.accounts.UserNamed(name); {
			case failed == nil:
				v.Data = addUserData{name, taken.ID, v.phrase("web.add.open_taken", taken.Name)}
			case !errors.Is(failed, ErrNoUser):
				s.log.Printf("error %v", failed) // 가는 길 없이 까닭만 보인다
			}
		}
		s.showForm(w, r, "adduser", v, err)
	}
}

type linkData struct {
	ID, Link             string
	Title, Lead, Warning phrase
}

// showLink shows the link with which u sets its password. It is in this answer only: a reload of the one that made it
// either makes another, which ends this one, or is refused.
func (s *Server) showLink(w http.ResponseWriter, r *http.Request, u User, code string, until time.Time) {
	v := newView(r, "web.link.page")
	lead := "web.link.lead_minutes"
	if until.Sub(s.accounts.Now()) > time.Hour {
		lead = "web.link.lead_day"
	}
	v.Data = linkData{ID: u.ID, Link: s.public.String() + "/password?code=" + url.QueryEscape(code),
		Title: v.phrase("web.link.title", u.Name), Lead: v.phrase(lead, u.Name), Warning: v.phrase("web.link.warning", u.Name)}
	v.Wide = true
	s.show(w, http.StatusOK, "link", v)
}

type userData struct {
	ID, Name, Facts     string
	Self, Admin         bool
	Waiting, Stopped    bool
	Request             personView
	Connections         int
	LastUsed            string // 연결이 쓰인 적이 있으면
	LinkNote            phrase
	Stoppable, Linkable bool
}

func (s *Server) userPage(w http.ResponseWriter, r *http.Request, id Identity) {
	u, ok := s.accountOf(w, r)
	if !ok {
		return
	}
	settings, err := s.accounts.Settings()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	devices, err := s.accounts.Devices(u.ID)
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	v := newView(r, "web.user.title")
	now := s.accounts.Now().Local()
	d := userData{ID: u.ID, Name: u.Name, Self: u.ID == id.User, Admin: u.Admin, Waiting: u.State == StateWaiting,
		Stopped: u.State == StateStopped, Connections: u.Devices, LinkNote: v.phrase("web.user.password_hint", u.Name)}
	d.Stoppable = !d.Self && u.State == StateActive
	d.Linkable = linkRefusal(u, id.User) == ""
	var used int64
	for _, device := range devices {
		if device.RevokedAt == 0 {
			used = max(used, device.UsedAt)
		}
	}
	if used != 0 {
		d.LastUsed = v.T("web.user.last_used", v.day(time.UnixMilli(used).Local(), now))
	}
	facts := v.stateFacts(u)
	if d.Waiting { // 아직 가입한 것이 아니다. 언제 요청했는지는 아래에 있다
		a, ok := s.applicant(w, r)
		if !ok {
			return
		}
		d.Request = v.requests([]Applicant{a}, now)[0]
	} else {
		joined := time.UnixMilli(u.CreatedAt).Local().Format(v.T("web.date_layout"))
		facts = append(facts, v.T("web.user.joined", joined), s.usage(v, u, settings.MaxBytes))
	}
	d.Facts = strings.Join(facts, ", ")
	switch notice := r.URL.Query().Get("notice"); {
	case notice == "stopped" && d.Stopped:
		v.Notice = []string{v.T("web.user.stopped", isolated(u.Name))}
	case notice == "resumed" && u.State == StateActive:
		v.Notice = []string{v.T("web.user.resumed", isolated(u.Name))}
	}
	v.Data, v.Wide = d, true
	s.show(w, http.StatusOK, "user", v)
}

// confirmData is the page that asks before something is done to an account or to requests.
type confirmData struct {
	Ask          phrase
	Lines        []string
	Action, Back string
	Submit       string
	IDs          []string
	List         []personView
}

func (s *Server) showConfirm(w http.ResponseWriter, r *http.Request, v *view, d confirmData) {
	v.Data, v.Drawing.Link, v.Wide = d, linkNone, true
	s.show(w, http.StatusOK, "confirm", v)
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, _ Identity) {
	user := r.PathValue("id")
	switch err := s.accounts.Approve(s.sessionToken(r), user); {
	case err == nil:
		http.Redirect(w, r, "/users?notice=approved&id="+url.QueryEscape(user), http.StatusSeeOther)
	case s.refusedAdmin(w, r, err):
	case errors.Is(err, ErrNotWaiting), errors.Is(err, ErrNoUser):
		s.notWaiting(w, r)
	default:
		s.showServerError(w, r, err)
	}
}

func (s *Server) denyPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	a, ok := s.applicant(w, r)
	if !ok {
		return
	}
	v := newView(r, "web.deny.title")
	s.showConfirm(w, r, v, confirmData{Ask: v.phrase("web.deny.ask", a.Name), Lines: []string{v.T("web.deny.lead")},
		Action: "/users/" + a.ID + "/deny", Back: "/users", Submit: v.T("web.users.deny")})
}

func (s *Server) denyOne(w http.ResponseWriter, r *http.Request, _ Identity) {
	n, err := s.accounts.Deny(s.sessionToken(r), []string{r.PathValue("id")})
	switch {
	case err == nil && n == 0:
		s.notWaiting(w, r)
	case err == nil:
		http.Redirect(w, r, "/users?notice=denied", http.StatusSeeOther)
	case s.refusedAdmin(w, r, err):
	default:
		s.showServerError(w, r, err)
	}
}

// denyAllPage lists the requests it asks about, and sends those with the form: one that comes meanwhile is not denied.
func (s *Server) denyAllPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	waiting, err := s.accounts.Applicants()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	if len(waiting) == 0 {
		http.Redirect(w, r, "/users", http.StatusSeeOther)
		return
	}
	v := newView(r, "web.deny_all.title")
	d := confirmData{Ask: phrase{Before: v.T("web.deny_all.ask", len(waiting))}, Lines: []string{v.T("web.deny_all.lead")},
		Action: "/users/deny-all", Back: "/users", Submit: v.T("web.users.deny_all"), List: v.requests(waiting, s.accounts.Now().Local())}
	for _, a := range waiting {
		d.IDs = append(d.IDs, a.ID)
	}
	s.showConfirm(w, r, v, d)
}

func (s *Server) denyAll(w http.ResponseWriter, r *http.Request, _ Identity) {
	n, err := s.accounts.Deny(s.sessionToken(r), r.PostForm["id"])
	switch {
	case err == nil && n == 0:
		http.Redirect(w, r, "/users?notice=denied-none", http.StatusSeeOther)
	case err == nil:
		http.Redirect(w, r, "/users?notice=denied-all", http.StatusSeeOther)
	case s.refusedAdmin(w, r, err):
	default:
		s.showServerError(w, r, err)
	}
}

// linkRefusal is the key of why no password link can be made for u by the admin whose id is me, or "". LinkFor decides.
func linkRefusal(u User, me string) string {
	switch {
	case u.ID == me:
		return "web.problem.link_self"
	case u.State == StateWaiting:
		return "web.problem.link_waiting"
	case u.State == StateStopped:
		return "web.problem.link_stopped"
	case u.Admin:
		return "web.problem.link_admin"
	}
	return ""
}

// linkTarget is the account {id} when a password link can be made for it, or it answers why not.
func (s *Server) linkTarget(w http.ResponseWriter, r *http.Request, me string) (User, bool) {
	u, ok := s.accountOf(w, r)
	if !ok {
		return User{}, false
	}
	if why := linkRefusal(u, me); why != "" {
		s.usersProblem(w, r, http.StatusConflict, why, "/users/"+u.ID)
		return User{}, false
	}
	return u, true
}

type linkAskData struct {
	ID  string
	Ask phrase
}

func (s *Server) linkAsk(r *http.Request, u User) *view {
	v := newView(r, "web.link.page")
	v.Data, v.Wide = linkAskData{u.ID, v.phrase("web.link.ask", u.Name)}, true
	return v
}

func (s *Server) linkPage(w http.ResponseWriter, r *http.Request, id Identity) {
	if u, ok := s.linkTarget(w, r, id.User); ok {
		s.show(w, http.StatusOK, "linkask", s.linkAsk(r, u))
	}
}

func (s *Server) makeLink(w http.ResponseWriter, r *http.Request, id Identity) {
	u, ok := s.linkTarget(w, r, id.User)
	if !ok {
		return
	}
	code, until, err := s.accounts.LinkFor(s.sessionToken(r), u.ID, r.PostForm.Get("password"), s.remoteAddr(r))
	switch {
	case err == nil:
		s.showLink(w, r, u, code, until)
	case s.refusedAdmin(w, r, err):
	// 화면을 연 뒤에 계정이 바뀌었다
	case errors.Is(err, ErrAdminLink):
		s.usersProblem(w, r, http.StatusConflict, "web.problem.link_admin", "/users/"+u.ID)
	case errors.Is(err, ErrWaiting): // refuse의 ErrWaiting은 로그인하는 본인에게 하는 말이다
		s.usersProblem(w, r, http.StatusConflict, "web.problem.link_waiting", "/users/"+u.ID)
	case errors.Is(err, ErrStopped):
		s.usersProblem(w, r, http.StatusConflict, "web.problem.link_stopped", "/users/"+u.ID)
	case errors.Is(err, ErrNoUser):
		s.noAccount(w, r)
	default:
		v := s.linkAsk(r, u)
		status, ok := v.refuse(w.Header(), err)
		if !ok {
			s.showServerError(w, r, err)
			return
		}
		if errors.Is(err, ErrBadLogin) {
			v.Error = v.T("web.err.password_again")
		}
		s.show(w, status, "linkask", v)
	}
}

// stopRefusal is the key of why the admin whose id is me cannot stop u, or "".
func stopRefusal(u User, me string) string {
	switch {
	case u.ID == me:
		return "web.problem.stop_self"
	case u.State == StateWaiting:
		return "web.problem.stop_waiting"
	}
	return ""
}

func (s *Server) stopPage(w http.ResponseWriter, r *http.Request, id Identity) {
	u, ok := s.accountOf(w, r)
	if !ok {
		return
	}
	if why := stopRefusal(u, id.User); why != "" {
		s.usersProblem(w, r, http.StatusConflict, why, "/users/"+u.ID)
		return
	}
	if u.State == StateStopped {
		http.Redirect(w, r, "/users/"+u.ID, http.StatusSeeOther)
		return
	}
	v := newView(r, "web.stop.title")
	s.showConfirm(w, r, v, confirmData{Ask: v.phrase("web.stop.ask", u.Name), Lines: []string{v.T("web.user.stop_hint"), v.T("web.stop.after")},
		Action: "/users/" + u.ID + "/stop", Back: "/users/" + u.ID, Submit: v.T("web.user.stop_submit")})
}

func (s *Server) stopAccount(w http.ResponseWriter, r *http.Request, _ Identity) {
	user := r.PathValue("id")
	s.stopped(w, r, "stopped", s.accounts.Stop(s.sessionToken(r), user))
}

func (s *Server) resumeAccount(w http.ResponseWriter, r *http.Request, _ Identity) {
	user := r.PathValue("id")
	s.stopped(w, r, "resumed", s.accounts.Resume(s.sessionToken(r), user))
}

// stopped answers for Stop or Resume, which did what notice says unless err.
func (s *Server) stopped(w http.ResponseWriter, r *http.Request, notice string, err error) {
	user := r.PathValue("id")
	switch {
	case err == nil:
		http.Redirect(w, r, "/users/"+url.PathEscape(user)+"?notice="+notice, http.StatusSeeOther)
	case s.refusedAdmin(w, r, err):
	case errors.Is(err, ErrSelf):
		s.usersProblem(w, r, http.StatusConflict, "web.problem.stop_self", "/users")
	case errors.Is(err, ErrLastAdmin):
		s.usersProblem(w, r, http.StatusConflict, "web.problem.last_admin", "/users")
	case errors.Is(err, ErrWaiting):
		s.usersProblem(w, r, http.StatusConflict, "web.problem.stop_waiting", "/users")
	case errors.Is(err, ErrNoUser):
		s.noAccount(w, r)
	default:
		s.showServerError(w, r, err)
	}
}

// settingsValues are the three fields of the settings page, as typed. Storage is in MB.
type settingsValues struct {
	Signup            Signup
	Accounts, Storage string
}

// settingsData is what the fields hold and, in Was, what each held when the person was last shown the value that is kept.
// The form sends both: only what a person changed is saved.
type settingsData struct {
	settingsValues
	Was settingsValues
}

func shownSettingsData(now Settings) settingsData {
	v := settingsValues{now.Signup, strconv.Itoa(now.MaxAccounts), strconv.FormatInt(now.MaxBytes>>20, 10)}
	return settingsData{v, v}
}

func (s *Server) showSettings(w http.ResponseWriter, v *view, status int, d settingsData) {
	v.Data, v.Wide = d, true
	s.show(w, status, "settings", v)
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	now, err := s.accounts.Settings()
	if err != nil {
		s.showServerError(w, r, err)
		return
	}
	v := newView(r, "web.settings.title")
	if r.URL.Query().Get("notice") == "saved" {
		v.Notice = []string{v.T("web.settings.saved")}
	}
	s.showSettings(w, v, http.StatusOK, shownSettingsData(now))
}

// saveSettingsPage saves the fields a person changed. The others stay as they are now, whatever the page showed: another
// admin or a command may have changed them since. A field changed both here and elsewhere, to two values, saves nothing.
func (s *Server) saveSettingsPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	form := r.PostForm
	read := func(prefix string) settingsValues {
		return settingsValues{Signup(form.Get(prefix + "signup")), form.Get(prefix + "accounts"), form.Get(prefix + "storage")}
	}
	in := settingsData{read(""), read("was_")}
	number := func(text string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(text), 10, 64) }
	signup, errSignup := ParseSignup(string(in.Signup))
	wasSignup, errWasSignup := ParseSignup(string(in.Was.Signup))
	wasAccounts, errWasAccounts := number(in.Was.Accounts)
	wasStorage, errWasStorage := number(in.Was.Storage)
	if errors.Join(errSignup, errWasSignup, errWasAccounts, errWasStorage) != nil { // 화면이 보내지 않는 값이다
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	}
	accounts, badAccounts := number(in.Accounts)
	storage, badStorage := number(in.Storage)
	setSignup := signup != wasSignup
	setAccounts := badAccounts != nil || accounts != wasAccounts
	// 올리면서 정해 둔 용량은 범위를 넘거나 MB로 떨어지지 않을 수 있다: 바꾸지 않았으면 보지도 적지도 않는다
	setStorage := badStorage != nil || storage != wasStorage

	// 바꾸지 않은 칸은 지금 값을 보이고 그것을 본 값으로 삼는다. 바꾼 칸은 넣은 값과 처음 본 값을 지녀 겹침을 그대로 안다.
	refuse := func(field, key string) {
		held, err := s.accounts.Settings()
		if err != nil {
			s.showServerError(w, r, err)
			return
		}
		d, current := in, shownSettingsData(held)
		if !setSignup {
			d.Signup, d.Was.Signup = current.Signup, current.Was.Signup
		}
		if !setAccounts {
			d.Accounts, d.Was.Accounts = current.Accounts, current.Was.Accounts
		}
		if !setStorage {
			d.Storage, d.Was.Storage = current.Storage, current.Was.Storage
		}
		v := newView(r, "web.settings.title")
		v.Error, v.Field = v.T(key), field
		s.showSettings(w, v, http.StatusUnprocessableEntity, d)
	}
	// 범위를 먼저 보아야 아래의 곱셈이 넘치지 않는다
	if setAccounts && (badAccounts != nil || accounts < leastAccounts || accounts > mostAccounts) {
		refuse("accounts", "web.err.limit_accounts")
		return
	}
	if setStorage && (badStorage != nil || storage < leastBytes>>20 || storage > mostBytes>>20) {
		refuse("storage", "web.err.limit_storage")
		return
	}

	var moved []string // 그사이 다른 곳에서 바뀌어 겹친 칸의 이름
	var now Settings
	err := s.accounts.ChangeSettings(s.sessionToken(r), func(next *Settings) {
		now = *next
		if setSignup && next.Signup != wasSignup && next.Signup != signup {
			moved = append(moved, "web.signup.how")
		}
		if held := int64(next.MaxAccounts); setAccounts && held != wasAccounts && held != accounts {
			moved = append(moved, "web.settings.name_accounts")
		}
		if held := next.MaxBytes >> 20; setStorage && held != wasStorage && held != storage {
			moved = append(moved, "web.settings.name_storage")
		}
		if len(moved) > 0 {
			return // 아무것도 고치지 않으면 아무것도 적지 않는다
		}
		if setSignup {
			next.Signup = signup
		}
		if setAccounts {
			next.MaxAccounts = int(accounts)
		}
		if setStorage && next.MaxBytes>>20 != storage {
			next.MaxBytes = storage << 20
		}
	})
	switch {
	case s.refusedAdmin(w, r, err):
	case err != nil:
		s.showServerError(w, r, err)
	case len(moved) > 0:
		v := newView(r, "web.settings.title")
		for i, key := range moved {
			moved[i] = v.T(key)
		}
		v.Error = v.T("web.err.settings_moved", strings.Join(moved, ", "))
		s.showSettings(w, v, http.StatusConflict, shownSettingsData(now))
	default:
		http.Redirect(w, r, "/settings?notice=saved", http.StatusSeeOther)
	}
}

func (s *Server) showAccount(w http.ResponseWriter, r *http.Request, v *view, status int) {
	v.Wide = true
	s.show(w, status, "account", v)
}

func (s *Server) accountPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	v := newView(r, "web.account.title")
	if r.URL.Query().Get("notice") == "changed" {
		v.Notice = []string{v.T("web.account.changed")}
	}
	s.showAccount(w, r, v, http.StatusOK)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, _ Identity) {
	password := r.PostForm.Get("password")
	err := errMismatch // 다르면 지금 비밀번호를 재지 않는다
	if password == r.PostForm.Get("confirm") {
		err = s.accounts.ChangePassword(s.sessionToken(r), r.PostForm.Get("current"), password, s.remoteAddr(r))
	}
	switch {
	case err == nil:
		http.Redirect(w, r, "/account?notice=changed", http.StatusSeeOther)
	case errors.Is(err, ErrNoSession):
		toLogin(w, r, "ended")
	default:
		v := newView(r, "web.account.title")
		status, ok := v.refuse(w.Header(), err)
		if !ok {
			s.showServerError(w, r, err)
			return
		}
		if errors.Is(err, ErrBadLogin) {
			v.Error, v.Field = v.T("web.err.password_now"), "current"
		}
		s.showAccount(w, r, v, status)
	}
}
