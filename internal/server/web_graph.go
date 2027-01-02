package server

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/memview"
)

// 그래프: 화면의 뼈대, 그 자료(/graph.json), 찾기(/graph/find). 읽기만 한다.
//
// 지키는 것:
//   - 자료와 찾기의 답에는 기억의 본문과 폴더 경로가 없다. 적용 대상의 색과 이름은 사이드바를 만드는 것(memoriesPager.place)의 것이다.
//   - 찾기는 모든 기억의 찾기(memoriesPager.matching)를 같은 차례표로 지난다. 찾는 말은 POST 본문으로만 받는다.
//   - 자료의 길의 답에는 계정 표시가 머리글(accountHeader)에 있다. 처리하는 쪽의 실패는 상태 번호뿐이고 본문이 없다. 문 앞의
//     거절(다른 사이트, 폼 크기, 서버 상태)은 HTML 화면이니 스크립트는 상태 번호로 가른다.

// accountHeader carries the accountMark of who an answer of data is for, as the frame of a page does (data-account): the script
// puts nothing of an answer of another account into its page.
const accountHeader = "Orbit-Account"

// graphData is what graph.html shows. Start and Places are for the parts shared with the page of all memories.
type graphData struct {
	Start  *startData // 기억이 하나도 없는 계정: 다른 것은 비어 있다
	Places []placeLink
	// Zone and Offset are the time zone of the server, in which every page says its times: the name a browser knows it by, ""
	// when there is none, and the minutes it is ahead of UTC now, for a browser that does not know the name.
	Zone   string
	Offset int
}

// zoneName is the name of the zone of loc in the time zone database, which time.Local does not say.
func zoneName(loc *time.Location) string {
	if name := loc.String(); name != "Local" {
		return name
	}
	if tz, ok := os.LookupEnv("TZ"); ok {
		return strings.TrimPrefix(tz, ":")
	}
	if to, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(to, "zoneinfo/"); ok {
			return name
		}
	}
	return ""
}

// graphSource is what a graph is made of.
type graphSource struct {
	st     *memory.Store
	all    []memory.Memory
	places []memview.Place // 이름을 채운 것
	pager  *memoriesPager  // 사이드바를 만든 것. q는 받은 것이다
}

// readGraph runs f on what the graph of who is logged in is made of, read only.
func (s *Server) readGraph(r *http.Request, user string, q listQuery, f func(g graphSource) error) error {
	token := s.sessionToken(r)
	from, err := s.placing(token, user)
	if err != nil {
		return err
	}
	say := newView(r, "web.menu.graph").T
	p := &memoriesPager{say: say, q: q, d: &memoriesData{}}
	return s.spaces.readOwn(token, func(st *memory.Store) error {
		all, err := st.List()
		if err != nil {
			return err
		}
		places := p.place(from.space, all, from.pairs, from.names)
		for i := range places {
			places[i].Name = places[i].Label(say)
		}
		return f(graphSource{st, all, places, p})
	})
}

func (s *Server) graphPage(w http.ResponseWriter, r *http.Request, id Identity) {
	now := s.accounts.Now()
	_, offset := now.Zone()
	d := &graphData{Zone: zoneName(now.Location()), Offset: offset / 60}
	err := s.readGraph(r, id.User, listQuery{}, func(g graphSource) error {
		if len(g.all) == 0 {
			start := s.start()
			d.Start = &start
		}
		d.Places = g.pager.d.Places
		return nil
	})
	if err != nil {
		s.memoryProblem(w, r, err)
		return
	}
	v := newView(r, "web.menu.graph")
	v.Data = d
	s.show(w, http.StatusOK, "graph", v)
}

// graphJSON is the graph of the account, narrowed to the memories near the one around names. An id the account has no memory
// of, another's too, gives an empty graph.
func (s *Server) graphJSON(w http.ResponseWriter, r *http.Request, id Identity) {
	var out memview.Graph
	err := s.readGraph(r, id.User, listQuery{}, func(g graphSource) error {
		links, err := g.st.Links()
		if err != nil {
			return err
		}
		out = memview.GraphOf(g.all, links, g.places, r.URL.Query().Get("around"))
		return nil
	})
	if err != nil {
		s.dataProblem(w, r, err)
		return
	}
	w.Header().Set(accountHeader, accountMark(id.User))
	writePacked(w, r, out) // 몇천 개면 메가바이트다. 요청의 글이 답에 실리지 않아 압축이 비밀을 흘리지 않는다
}

// findInGraph answers with the ids of the memories of the graph that a search for the words of the form finds. The list's limit
// (searchMost) is not for it: every dot that matches lights up.
func (s *Server) findInGraph(w http.ResponseWriter, r *http.Request, id Identity) {
	q := listQueryOf(url.Values{"q": r.PostForm["q"], "near": r.PostForm["near"]})
	q.Status = "all" // 그래프에는 대체된 기억도 있다
	ids := []string{}
	var err error
	find := func() {
		err = s.readGraph(r, id.User, q, func(g graphSource) error {
			shown := map[string]bool{}
			for _, m := range memview.GraphOf(g.all, nil, g.places, "").Memories {
				shown[m.ID] = true
			}
			hits, err := g.pager.matching(g.st, len(g.all), func(m memory.Memory) bool { return shown[m.ID] })
			for _, m := range hits {
				ids = append(ids, m.ID)
			}
			return err
		})
	}
	if q.Q != "" && !s.searches.run(r.Context(), searchKey(s.sessionToken(r)), find) {
		w.WriteHeader(http.StatusNoContent) // 새 찾기가 왔다
		return
	}
	if err != nil {
		s.dataProblem(w, r, err)
		return
	}
	w.Header().Set(accountHeader, accountMark(id.User))
	writeJSON(w, http.StatusOK, map[string][]string{"ids": ids})
}

// dataProblem is memoryProblem for a route whose answer a script reads as data: the status only.
func (s *Server) dataProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrNoSession) {
		s.loggedOut(w, r)
		return
	}
	s.logMemories(err)
	w.WriteHeader(http.StatusInternalServerError)
}
