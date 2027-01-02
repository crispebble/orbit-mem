package server

import (
	"errors"
	"net/http"
)

// 가입의 화면. 방식(SignupNow)을 요청마다 읽어, 받지 않는 서버에서는 두 길이 모두 404다.
//
// 연결 허락 화면에서 온 사람은 그 연결의 값을 가지고 오지 않는다. 주소에는 어디서 왔는지(from=connect)만 있고, 가입을 마치면
// 처음 하던 연결을 다시 하라고 알린다: 값을 실어 나르면 주소와 기록에 남고, 남의 요청을 이어 붙일 길이 된다.

const (
	signupPath = "/signup"

	fromConnect = "connect" // from의 값. 다른 값은 없는 것과 같다
)

type signupData struct {
	Asks        bool // 승인을 받아야 한다
	FromConnect bool
	Name, Note  string
}

// signupNow is SignupNow for a page that offers to sign up. A server that cannot tell offers nothing.
func (s *Server) signupNow() Signup {
	way, err := s.accounts.SignupNow()
	if err != nil {
		s.log.Printf("error %v", err)
		return SignupClosed
	}
	return way
}

// takesSignups says how people sign up now, when they can. Otherwise it has answered.
func (s *Server) takesSignups(w http.ResponseWriter, r *http.Request) (Signup, bool) {
	way, err := s.accounts.SignupNow()
	switch {
	case err != nil:
		s.showServerError(w, r, err)
	case way == SignupClosed:
		s.showNoSignup(w, r)
	default:
		return way, true
	}
	return "", false
}

func (s *Server) showNoSignup(w http.ResponseWriter, r *http.Request) {
	s.problem(w, r, http.StatusNotFound, "web.problem.no_signup", problemData{"/login", "web.login.title"})
}

func (s *Server) signupPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	way, ok := s.takesSignups(w, r)
	if !ok {
		return
	}
	if _, err := s.accounts.Session(s.sessionToken(r)); err == nil {
		http.Redirect(w, r, "/connections", http.StatusSeeOther)
		return
	}
	s.showSignup(w, r, way, signupData{FromConnect: r.URL.Query().Get("from") == fromConnect}, nil)
}

func (s *Server) showSignup(w http.ResponseWriter, r *http.Request, way Signup, d signupData, err error) {
	d.Asks = way == SignupRequest
	title := "web.signup.title"
	if d.Asks {
		title = "web.signup.title_request"
	}
	v := newView(r, title)
	v.Data = d
	s.showForm(w, r, "signup", v, err)
}

// signUp takes the form: an account that runs is logged in at once, one that waits is told so on the login page.
func (s *Server) signUp(w http.ResponseWriter, r *http.Request, _ Identity) {
	way, ok := s.takesSignups(w, r)
	if !ok {
		return
	}
	form := r.PostForm
	in := signupData{Name: form.Get("user"), Note: form.Get("note"), FromConnect: form.Get("from") == fromConnect}
	password := form.Get("password")
	var u User
	err := errMismatch
	if password == form.Get("confirm") {
		u, err = s.accounts.SignUp(in.Name, password, in.Note, s.remoteAddr(r), s.DiskShort)
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrSignupClosed): // 비밀번호를 재는 사이에 닫았다
		s.showNoSignup(w, r)
		return
	default:
		if errors.Is(err, ErrBadName) {
			err = errUserName
		}
		s.showSignup(w, r, way, in, err) // 비밀번호는 다시 싣지 않는다
		return
	}
	then := ""
	if in.FromConnect {
		then = "-" + fromConnect
	}
	if u.State == StateWaiting {
		toLogin(w, r, "requested"+then)
		return
	}
	if _, err := s.signIn(w, r, u); err != nil { // 계정은 만들었다: 로그인만 남았다
		s.log.Printf("error %v", err)
		toLogin(w, r, "signed-up"+then)
		return
	}
	http.Redirect(w, r, "/connections?notice=signed-up"+then, http.StatusSeeOther)
}

// signupNotice says what signUp did, for the notice it sent the person on with, or nothing for another one.
func (v *view) signupNotice(notice string) []string {
	switch notice {
	case "signed-up":
		return []string{v.T("web.signup.done")}
	case "signed-up-" + fromConnect:
		return []string{v.T("web.signup.done"), v.T("web.signup.connect_again")}
	case "requested":
		return []string{v.T("web.signup.requested")}
	case "requested-" + fromConnect:
		return []string{v.T("web.signup.requested"), v.T("web.signup.connect_later")}
	}
	return nil
}

// refuseSignup is refuse for the errors of SignUp only.
func (v *view) refuseSignup(h http.Header, err error) (status int, ok bool) {
	switch {
	case errors.Is(err, ErrUserExists):
		status, v.Error, v.Field = http.StatusConflict, v.T("web.err.user_taken"), "user"
	case errors.Is(err, ErrBadNote):
		status, v.Error, v.Field = http.StatusUnprocessableEntity, v.T("web.err.note"), "note"
	case errors.Is(err, ErrSignupOften):
		h.Set("Retry-After", "3600")
		status, v.Error = http.StatusTooManyRequests, v.T("web.err.signup_often")
	case errors.Is(err, ErrSignupRush):
		h.Set("Retry-After", "3600")
		status, v.Error = http.StatusTooManyRequests, v.T("web.err.signup_rush")
	case errors.Is(err, ErrWaitingHere): // 언제 풀릴지는 관리자에게 달렸다
		status, v.Error = http.StatusTooManyRequests, v.T("web.err.waiting_here")
	case errors.Is(err, ErrManyWaiting):
		status, v.Error = http.StatusServiceUnavailable, v.T("web.err.many_waiting")
	case errors.Is(err, ErrSignupFull):
		status, v.Error = http.StatusServiceUnavailable, v.T("web.err.signup_full")
	case errors.Is(err, ErrDiskLow):
		status, v.Error = http.StatusServiceUnavailable, v.T("web.err.signup_disk")
	case errors.Is(err, ErrNoMeasure):
		status, v.Error = http.StatusServiceUnavailable, v.T("web.err.signup_no_measure")
	default:
		return 0, false
	}
	return status, true
}
