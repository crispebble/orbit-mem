package server

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 기억 화면의 문: 로그인한 뒤 어디로 가는가, 메뉴에 무엇이 있는가, 기억을 읽지 못하면 무엇을 말하는가.
//
// 지키는 것:
//   - 돌아갈 곳은 요청에서 받는 단 하나의 주소다. 받은 글은 쓰지 않는다: 아는 화면의 꼴과 맞는 것만 읽어 주소를 새로 만든다. 찾는 말처럼
//     모르는 값은 그래서 빠진다.
//   - 기억 화면의 길을 routes에 더하면 메뉴의 링크, 첫 화면, 돌아갈 주소가 함께 켜진다(memoryPaths). 없는 길로 가는 링크는 내지 않는다.
//   - 기억을 읽거나 쓰다 난 오류의 글에는 기억의 글이 들 수 있다. showServerError에 넘기지 않고 memoryProblem으로 답한다.

// memoryPage is a page of the memories with a place in the menu: its path is /Name.
type memoryPage struct {
	Name string
	Icon string // drawing.html의 "icon"
	Text string // 글의 키
}

// memoryPages are in the order of the menu. 첫 화면은 이 가운데 길이 있는 첫째 것이다.
var memoryPages = []memoryPage{
	{"changes", "changes", "web.menu.changes"},
	{"memories", "all", "web.menu.memories"},
	{"graph", "graph", "web.menu.graph"},
}

// returnPaths are the pages a login may send a person back to, when the server has them. {이름} is an id of returnIDs.
var returnPaths = []string{"/memories", "/memories/{id}", "/changes", "/changes/{change}/{id}", "/graph"}

var (
	returnIDs    = map[string]func(string) bool{"{id}": memory.ValidMemoryID, "{change}": memory.ValidOp}
	returnValues = map[string]func(string) bool{"in": placeForm.MatchString, "through": memory.ValidOp, "after": memory.ValidOp}
	placeForm    = regexp.MustCompile(`^[0-9a-f]{6}$`) // memview.PlaceID
)

const longestReturn = 512 // 돌아올 주소(바이트)

// memoryPaths are the paths of routes that show a page of the memories.
func memoryPaths(routes []route) map[string]bool {
	out := map[string]bool{}
	for _, rt := range routes {
		if at, ok := strings.CutPrefix(rt.pattern, "GET "); ok && rt.need == needMemory {
			out[at] = true
		}
	}
	return out
}

// menuPages are the memoryPages this server has.
func (s *Server) menuPages() (out []memoryPage) {
	for _, page := range memoryPages {
		if s.memoryPaths["/"+page.Name] {
			out = append(out, page)
		}
	}
	return out
}

// returnTo is the address of the page of the memories that raw, which came with a request, names: made anew from the parts that
// are known, with nothing else of raw. It is "" for anything but such a page, and for more than longestReturn bytes.
func (s *Server) returnTo(raw string) string {
	if len(raw) > longestReturn { // 로그인 폼에 실으면 본문이 maxForm을 넘어 로그인까지 막힌다
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Host != "" || u.User != nil {
		return ""
	}
	for _, page := range returnPaths {
		if !s.memoryPaths[page] || !fits(page, u.Path) {
			continue
		}
		kept := url.Values{}
		for name, valid := range returnValues {
			if v := u.Query().Get(name); valid(v) {
				kept.Set(name, v)
			}
		}
		if len(kept) == 0 {
			return u.Path
		}
		return u.Path + "?" + kept.Encode()
	}
	return ""
}

// fits says whether path is that of page, with an id of the right form for each {name}. 맞는 경로에는 정해 둔 글자와 id의 글자(영문,
// 숫자, -)와 /밖에 없어 그대로 주소에 쓸 수 있다.
func fits(page, path string) bool {
	want, got := strings.Split(page, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, part := range want {
		if valid, ok := returnIDs[part]; ok && !valid(got[i]) || !ok && part != got[i] {
			return false
		}
	}
	return true
}

// firstPage is where who is logged in with token begins: the memories, or the connections for an account that has neither a
// memory nor a connection that is not ended. Memories that cannot be read count: their page says so.
func (s *Server) firstPage(token string) string {
	const connections = "/connections" // 로그인이 없으면 이 길이 로그인으로 보낸다
	u, err := s.accounts.Session(token)
	if err != nil {
		return connections
	}
	if u.Devices == 0 {
		some, err := s.spaces.anyOwn(token)
		if err != nil {
			s.logMemories(err)
		} else if !some {
			return connections
		}
	}
	for _, page := range s.menuPages() {
		return "/" + page.Name
	}
	return connections
}

// afterLogin is where who has logged in with token goes: back to next, which the login page kept, or to the first page.
func (s *Server) afterLogin(next, token string) string {
	if to := s.returnTo(next); to != "" {
		return to
	}
	return s.firstPage(token)
}

// scriptHeader marks a request of the script of the pages: it puts parts of the answer into the page it is on.
const scriptHeader = "Orbit-Script"

// loggedOut answers a request without a web login, or whose login ended before it was done: a person goes to the login page, which
// says that the login has ended when there was one, and from there back to the page of the memories the request was for. A script
// gets 401 and nothing else: 303이면 스크립트가 따라가서 로그인 화면을 목록 안에 끼운다.
func (s *Server) loggedOut(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(scriptHeader) != "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	with := url.Values{}
	if s.sessionToken(r) != "" || r.Method == http.MethodPost {
		with.Set("notice", "ended")
	}
	if next := s.returnTo(r.URL.RequestURI()); next != "" {
		with.Set("next", next)
	}
	to := "/login"
	if len(with) > 0 {
		to += "?" + with.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// memoryProblem answers a request of a page of the memories that err, of spaces or the store, stopped. Errors that a page tells in
// its own words (ErrOtherAccount, roomless and the refusals of the store) are not for it: here they are the server's trouble.
func (s *Server) memoryProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrNoSession) {
		s.loggedOut(w, r)
		return
	}
	s.logMemories(err)
	again := cmp.Or(s.returnTo(r.URL.RequestURI()), "/memories")
	s.titledProblem(w, r, http.StatusInternalServerError, "web.problem.title", "web.problem.memories", problemData{again, "web.problem.again"})
}

// logMemories keeps what kind of error err is, and not its text.
func (s *Server) logMemories(err error) {
	if fault := memory.Fault(err); fault != nil {
		s.log.Printf("memories: %v", fault)
		return
	}
	s.log.Printf("memories: %T", err)
}

// memoriesPage is all memories. 아직 수만 보인다.
func (s *Server) memoriesPage(w http.ResponseWriter, r *http.Request, _ Identity) {
	n := 0
	if err := s.spaces.readOwn(s.sessionToken(r), func(st *memory.Store) (err error) { n, err = st.Count(); return err }); err != nil {
		s.memoryProblem(w, r, err)
		return
	}
	v := newView(r, "web.menu.memories")
	v.Data = n
	s.show(w, http.StatusOK, "memories", v)
}
