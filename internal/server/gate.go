package server

import (
	"crypto/subtle"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 서버의 상태: 첫 설정, 닫힘, 멈춤, 사용. 사용이 아니면 아래의 길 말고는 하던 일을 하지 않는다.
//
// 지키는 것:
//   - 막는 것이 기본이다. newMux가 모든 요청을 admit에 먼저 보이고, 열어 둘 길은 need로만 적는다(needAlways, needAsset, needSetup).
//     새 길은 저절로 막힌다.
//   - 상태를 따로 적어 두지 않는다. 계정이 있는지와 시계에서 요청마다 읽는다. 그래서 다른 프로세스의 user add도 다음 요청부터 듣는다.
//   - 계정이 있는지 읽지 못한 것은 「계정이 없다」가 아니다(stateUnknown).
//   - 상태는 관리자를 만들어도 되는지의 답이 아니다. 그것은 만드는 트랜잭션이 다시 본다(FirstAdmin).
//   - 5분이 지나도 프로그램은 끝나지 않는다. 끝나면 Docker의 재시작 정책이 다시 켜서 새 링크가 끝없이 나온다.

// setupTime is how long the first setup is open, from Open on, while the computer is awake.
const setupTime = 5 * time.Minute

// state is what the server does now. The words are also the "state" of /healthz.
type state string

const (
	stateOpen    state = "open"    // 사용 중
	stateSetup   state = "setup"   // 첫 설정
	stateClosed  state = "closed"  // 5분이 지났다
	stateHalted  state = "halted"  // 계정은 없는데 기억이나 사본이 있다
	stateUnknown state = "unknown" // 계정이 있는지 읽지 못했다
)

// gate says which state the server is in. A nil gate is always open.
type gate struct {
	ready atomic.Bool          // 계정이 한 번 있었다: 다시 묻지 않는다
	any   func() (bool, error) // 계정이 하나라도 있는가
	now   func() time.Time

	// Open이 요청을 받기 전에 한 번 적는다. 적기 전의 값은 닫힘이다.
	halted bool
	code   string    // 메모리에만 있다
	until  time.Time // now의 단조 시각을 지닌다: 깨어 있는 5분이다. 켠 뒤 시각을 맞추는 기계에서 켜자마자 닫히지 않는다
}

// state is the state now. The error is that of a stateUnknown.
func (g *gate) state() (state, error) {
	if g == nil || g.ready.Load() {
		return stateOpen, nil
	}
	some, err := g.any()
	switch {
	case err != nil:
		return stateUnknown, err
	case some:
		g.ready.Store(true)
		return stateOpen, nil
	case g.halted:
		return stateHalted, nil
	case g.now().Before(g.until):
		return stateSetup, nil
	}
	return stateClosed, nil
}

// left is how long the first setup is still open.
func (g *gate) left() time.Duration { return g.until.Sub(g.now()) }

// knows says whether code, as a person typed it, is that of the first setup. 견주는 시간이 어디까지 맞았는지를 알리지 않는다.
func (g *gate) knows(code string) bool {
	return g.code != "" && subtle.ConstantTimeCompare([]byte(hashOf(cleanCode(code))), []byte(hashOf(g.code))) == 1
}

// WithSetup has a server without accounts wait for its first admin at /setup, once Open is called. It does nothing for a
// server without a public address, which has no pages. Without it a server is open whether it has accounts or not.
func WithSetup() Option { return func(s *Server) { s.setup = true } }

// Opening is how a server starts. The zero value is one that is open: it has accounts, or no first setup.
type Opening struct {
	// Link opens the first setup in a browser, for five minutes. Whoever has it can become the admin: show it once, to the
	// person who starts the server.
	Link string
	// Halted says that there is no account but there are memories or copies: a server that lost server.db. It has no setup.
	Halted bool
}

// Open decides, from the data folder, how the server starts, and begins the five minutes of a first setup. Call it once, just
// before the server takes requests. An error is a folder that could not be looked into: do not start then.
func (s *Server) Open() (Opening, error) {
	g := s.gate
	if g == nil {
		return Opening{}, nil
	}
	some, err := g.any()
	if err != nil || some {
		return Opening{}, err
	}
	if g.halted, err = s.leftBehind(); err != nil || g.halted {
		return Opening{Halted: g.halted}, err
	}
	if g.code, err = randomCode(); err != nil {
		return Opening{}, err
	}
	g.until = g.now().Add(setupTime)
	return Opening{Link: s.public.String() + setupPath + "?code=" + shownCode(g.code)}, nil
}

// leftBehind says whether the data folder has memories, or a copy of memories or of accounts. 계정이 0개인 계정 사본은 치지 않는다:
// 계정 없이 돌던 서버도 날마다 남겼다. 열리지 않는 사본은 친다: 무엇이 들었는지 모른다. 폴더의 자리에 있는 파일(.DS_Store 같은
// 것)에는 자료가 없다.
func (s *Server) leftBehind() (bool, error) {
	spaces := filepath.Join(s.spaces.dir, "spaces")
	entries, err := os.ReadDir(spaces)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for _, e := range entries { // 지우다 만 폴더(gonePrefix)도 본다: TidyGone이 남긴 것은 지운 기록이 없는 기억이다
		_, err := os.Stat(filepath.Join(spaces, e.Name(), "memory.db"))
		if err == nil {
			return true, nil
		}
		if !nothingThere(err) {
			return false, err
		}
		if list, err := copiesIn(s.spaces.copies(e.Name())); err != nil || len(list) > 0 {
			return err == nil, err
		}
	}
	list, err := copiesIn(s.accountCopies())
	if err != nil {
		return false, err
	}
	for _, c := range list {
		if st, err := lookAt(c.Path); err != nil || st.Version == 0 || st.Accounts > 0 {
			return true, nil
		}
	}
	return false, nil
}

// nothingThere says whether err is that of a path that has nothing: it is not there, or a folder on the way to it is a file.
func nothingThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// copiesIn is backup.List that finds none in a file.
func copiesIn(dir string) ([]backup.Copy, error) {
	list, err := backup.List(dir)
	if nothingThere(err) {
		return nil, nil
	}
	return list, err
}

// admit says whether a request for a route of need n goes on to its own checks. Otherwise it has answered it. The Host is
// looked at first, then the state, and the token only after both: 401을 주면 컴퓨터가 「다시 로그인하세요」로 잘못 안내한다.
func (s *Server) admit(w http.ResponseWriter, r *http.Request, n need) bool {
	if !s.fromOwnHost(r, n) {
		s.turnAway(w, r, n, "")
		return false
	}
	switch n {
	case needAlways, needAsset, needSetup:
		return true
	}
	st, err := s.gate.state()
	if err != nil {
		s.log.Printf("error %v", err)
	}
	if st != stateOpen {
		s.turnAway(w, r, n, st)
	}
	return st == stateOpen
}

// turnAway answers a request that is not for this server ("", 421) or that the state st keeps out (503), in the form the one
// who sent it reads: JSON for the programs, a page for the rest and for the paths there are not.
func (s *Server) turnAway(w http.ResponseWriter, r *http.Request, n need, st state) {
	status := http.StatusServiceUnavailable
	if st == "" {
		status = http.StatusMisdirectedRequest
	}
	switch n {
	case needOAuth:
		setOAuthHeaders(w.Header())
		if st == "" {
			oauthError(w, status, &refusal{oauthBadRequest, "not the public address of this server"})
		} else {
			oauthError(w, status, &refusal{oauthBusy, "the server is not set up"})
		}
	case needAlways, needPublic, needRead, needWrite, needSelf, needApp:
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch st {
		case "":
			writeError(w, status, cloudapi.CodeBadRequest, "")
		case stateUnknown:
			writeError(w, status, cloudapi.CodeNotReady, i18n.T("server.err.state_unknown"))
		default:
			writeError(w, status, cloudapi.CodeNotReady, i18n.T("server.err.not_ready"))
		}
	default:
		setPageHeaders(w.Header())
		if st == "" {
			s.showProblem(w, r, status, "web.problem.host")
		} else {
			s.showState(w, r, st)
		}
	}
}

// health tells that the program runs, whatever it does: 503이면 멈춘 컨테이너를 되살리는 도구가 닫힌 서버를 끝없이 다시 켠다.
func (s *Server) health(w http.ResponseWriter, _ *http.Request, _ Identity) {
	st, err := s.gate.state()
	if err != nil {
		s.log.Printf("error %v", err)
	}
	out := struct {
		OK    bool  `json:"ok"`
		State state `json:"state"`
		Left  int64 `json:"left,omitempty"` // 첫 설정에 남은 초
	}{OK: true, State: st}
	if st == stateSetup {
		out.Left = max(1, int64((s.gate.left()+time.Second-1)/time.Second)) // 올린다: 아직 열려 있으면 0이 아니다
	}
	writeJSON(w, http.StatusOK, out)
}
