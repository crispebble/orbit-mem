package server

import (
	"errors"
	"net/http"
	"time"
)

// 첫 설정의 화면과, 사용 중이 아닌 서버가 보이는 화면.
//
// 지키는 것:
//   - 코드를 먼저 본다. 코드가 틀리면 다른 칸을 읽지 않고, 비밀번호를 재지 않는다. 시도의 수는 제한하지 않는다: 제한하면 남이 틀린
//     코드를 보내 주인을 막을 수 있다. 10자를 5분 안에 맞힐 수는 없다.
//   - 코드는 링크로만 받고, 손으로 넣는 칸은 없다. 폼에는 숨겨 실어 다시 받는다. 쿠키를 쓰지 않으므로 메신저에서 연 링크를 다른
//     브라우저로 옮겨도 된다. 여는 것만으로는 닳지 않는다.
//   - 관리자를 만드는 것은 여기의 FirstAdmin 하나다. 계정이 없는지와 5분은 그 트랜잭션이 다시 본다.

const setupPath = "/setup"

type setupData struct {
	Code   string // 링크의 맞는 코드
	Left   string
	Name   string
	Signup Signup
}

// setupPage is the link of the first setup. Without a code it says what a server that is not set up says everywhere.
func (s *Server) setupPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	if !s.settingUp(w, r) {
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		s.showState(w, r, stateSetup)
		return
	}
	if !s.gate.knows(code) {
		s.deadSetupLink(w, r)
		return
	}
	s.showSetup(w, r, setupData{Code: code, Signup: SignupClosed}, nil)
}

// deadSetupLink answers a code that is not the one of this start: a link of an earlier one, for the most part.
func (s *Server) deadSetupLink(w http.ResponseWriter, r *http.Request) {
	s.titledProblem(w, r, http.StatusForbidden, "web.setup.title", "web.setup.dead_link", problemData{})
}

// setUp takes the first admin and how others sign up, from the form of the link.
func (s *Server) setUp(w http.ResponseWriter, r *http.Request, _ Identity) {
	if !s.settingUp(w, r) {
		return
	}
	form := r.PostForm
	code := form.Get("code")
	if !s.gate.knows(code) {
		s.deadSetupLink(w, r)
		return
	}
	in := FirstAdmin{Name: form.Get("user"), Password: form.Get("password"), Signup: Signup(form.Get("signup"))}
	var u User
	err := errMismatch
	if in.Password == form.Get("confirm") {
		u, err = s.accounts.FirstAdmin(in, s.gate.until)
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrSetupDone): // 함께 보낸 다른 요청이나 명령이 먼저 만들었다
		toLogin(w, r, "setup-done")
		return
	case errors.Is(err, ErrSetupClosed):
		s.showState(w, r, stateClosed)
		return
	case errors.Is(err, ErrBadSignup): // 화면이 보내지 않는 값이다
		s.showProblem(w, r, http.StatusBadRequest, "web.problem.form_bad")
		return
	default:
		if errors.Is(err, ErrBadName) {
			err = errUserName
		}
		s.showSetup(w, r, setupData{Code: code, Name: in.Name, Signup: in.Signup}, err) // 비밀번호는 다시 싣지 않는다
		return
	}
	if _, err := s.signIn(w, r, u); err != nil { // 계정은 만들었다: 설정은 끝났고, 로그인만 남았다
		s.log.Printf("error %v", err)
		toLogin(w, r, "setup-done")
		return
	}
	http.Redirect(w, r, "/connections", http.StatusSeeOther)
}

// settingUp says whether the first setup is open. Otherwise it has answered: a server in use sends the person on.
func (s *Server) settingUp(w http.ResponseWriter, r *http.Request) bool {
	st, err := s.gate.state()
	if err != nil {
		s.log.Printf("error %v", err)
	}
	switch st {
	case stateSetup:
		return true
	case stateOpen:
		if _, err := s.accounts.Session(s.sessionToken(r)); err == nil {
			http.Redirect(w, r, "/connections?notice=setup-done", http.StatusSeeOther)
		} else {
			toLogin(w, r, "setup-done")
		}
	default:
		s.showState(w, r, st)
	}
	return false
}

func (s *Server) showSetup(w http.ResponseWriter, r *http.Request, d setupData, err error) {
	v := newView(r, "web.setup.title")
	d.Left = v.setupLeft(s.gate.left())
	v.Drawing.Link, v.Data = linkNone, d
	s.showForm(w, r, "setup", v, err)
}

// showState answers, with 503, that the server is in the state st, which is not stateOpen.
func (s *Server) showState(w http.ResponseWriter, r *http.Request, st state) {
	var v *view
	switch st {
	case stateSetup:
		v = newView(r, "web.unset.title")
		v.Drawing.Link = linkNone
	case stateClosed:
		v = newView(r, "web.closed.title")
		v.Drawing.Link = linkEnded
	case stateHalted:
		v = newView(r, "web.halted.title")
		v.Drawing.Link = linkEnded
	default:
		s.showProblem(w, r, http.StatusServiceUnavailable, "web.problem.server")
		return
	}
	v.Data = st
	s.show(w, http.StatusServiceUnavailable, "closed", v)
}

// setupLeft is the time left as the pages say it.
func (v *view) setupLeft(left time.Duration) string {
	if left < time.Minute {
		return v.T("web.setup.seconds", max(1, int(left/time.Second)))
	}
	return v.T("web.setup.minutes", int(left/time.Minute))
}
