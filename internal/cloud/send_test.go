package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// saving is a save of a fact that applies everywhere, with the caller's key.
func saving(title, key string) mcpserver.Sending {
	return mcpserver.Sending{Name: "memory_save", Key: key, ArgsHash: title,
		Args: mcpserver.SaveIn{Kind: memory.KindFact, Title: title, Body: title, AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork},
			IdempotencyKey: key},
		Save: &memory.SaveInput{Kind: memory.KindFact, Title: title, Body: title, Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}}}
}

func rewriting(id, body string) mcpserver.Sending {
	return mcpserver.Sending{Name: "memory_update", Args: mcpserver.UpdateIn{ID: id, Body: &body}}
}

// sending is a device whose server the test stands in front of.
type sending struct {
	*cloudServer
	t   *testing.T
	d   Dir
	a   Account
	now time.Time
	// front, when set, answers a write itself (true) or leaves it to the server.
	front atomic.Pointer[func(w http.ResponseWriter, r *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool]
	mu    sync.Mutex
	got   []string // 보낸 쓰기와 정리 보고의 op
	text  []string // 보낸 본문
}

func newSending(t *testing.T) *sending {
	t.Helper()
	s := &sending{cloudServer: newServer(t), t: t, now: time.Now()}
	s.d = s.device("노트북")
	var err error
	if s.a, _, err = s.d.Account(); err != nil {
		t.Fatal(err)
	}
	serve := s.http.Config.Handler
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cloudapi.PathWrite && r.URL.Path != cloudapi.PathLearn { // 둘에 함께 있는 칸(op)만 읽는다
			serve.ServeHTTP(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var in cloudapi.WriteIn
		if err := json.Unmarshal(b, &in); err != nil {
			t.Error(err)
		}
		s.mu.Lock()
		s.got, s.text = append(s.got, in.Op), append(s.text, string(b))
		s.mu.Unlock()
		pass := func(w http.ResponseWriter) {
			again := r.Clone(r.Context())
			again.Header.Del("Accept-Encoding") // 답을 바꾸는 시험이 읽는다
			again.Body = io.NopCloser(strings.NewReader(string(b)))
			serve.ServeHTTP(w, again)
		}
		if f := s.front.Load(); f != nil && (*f)(w, r, in, pass) {
			return
		}
		pass(w)
	})
	must(t, s.sync())
	return s
}

// ask puts f in front of the server's writes, nil takes it away.
func (s *sending) ask(f func(w http.ResponseWriter, r *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool) {
	if f == nil {
		s.front.Store(nil)
		return
	}
	s.front.Store(&f)
}

// says answers every write the same way.
func (s *sending) says(status int, header, body string) {
	s.ask(func(w http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if k, v, ok := strings.Cut(header, ": "); ok {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	})
}

// changing passes a write on and changes its answer.
func (s *sending) changing(change func(in cloudapi.WriteIn, out *cloudapi.WriteOut)) {
	s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		rec := httptest.NewRecorder()
		serve(rec)
		var out cloudapi.WriteOut
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			s.t.Error(err)
		}
		change(in, &out)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
		return true
	})
}

func (s *sending) sync() error { _, err := s.d.Sync(s.t.Context(), time.Second); return err }

func (s *sending) sender() sender {
	out := newSender(s.d)
	out.now = func() time.Time { return s.now }
	return out
}

func (s *sending) write(in mcpserver.Sending) (mcpserver.SaveOut, error) {
	s.t.Helper()
	raw, err := s.sender().write(s.a, in)
	var out mcpserver.SaveOut
	if err == nil {
		must(s.t, json.Unmarshal(raw, &out))
	}
	return out, err
}

// waits is write of what cannot be sent now: it is answered as done here and not at the server yet.
func (s *sending) waits(in mcpserver.Sending) mcpserver.SaveOut {
	s.t.Helper()
	out, err := s.write(in)
	if err != nil || out.Unsent == "" {
		s.t.Fatalf("아직 올리지 않았다는 답이 아니다: %+v %v", out, err)
	}
	return out
}

// later lets the minute pass in which the tools do not ask a server that was out of reach.
func (s *sending) later() { s.now = s.now.Add(2 * time.Minute) }

func shortAway(t *testing.T, d time.Duration) {
	t.Helper()
	was := awayFor
	awayFor = d
	t.Cleanup(func() { awayFor = was })
}

// queue puts a write in the list and leaves it there.
func (s *sending) queue(in mcpserver.Sending) Queued {
	s.t.Helper()
	x := s.sender()
	w, err := x.open()
	must(s.t, err)
	defer w.Close()
	replica, at, err := x.replica(s.t.Context())
	must(s.t, err)
	defer replica.Close()
	q, _, err := x.lineOf(s.a, in, replica, at)
	must(s.t, err)
	added, err := w.Add(q, 10)
	must(s.t, err)
	return added.Line
}

func (s *sending) drain() Drained {
	s.t.Helper()
	x := s.sender()
	w, err := x.open()
	must(s.t, err)
	defer w.Close()
	did, err := x.drain(s.t.Context(), w, s.a.Device, nil)
	must(s.t, err)
	return did
}

// list are the lines, and list's notices and away_at.
func (s *sending) list(states ...string) []Queued {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	if len(states) == 0 {
		states = []string{StateWaiting, StateSent, StateRefused}
	}
	out, err := w.List(s.a.Device, states...)
	must(s.t, err)
	return out
}

func (s *sending) away() bool {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	at, err := w.time(MetaAway)
	must(s.t, err)
	return at != 0
}

func (s *sending) notices() []Notice {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	out, err := w.TakeNotices()
	must(s.t, err)
	return out
}

func titles(t *testing.T, path string) (out []string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	st, _, err := memory.OpenRead(path)
	must(t, err)
	defer st.Close()
	all, err := st.List()
	must(t, err)
	for _, m := range all {
		out = append(out, m.Title)
	}
	slices.Sort(out)
	return out
}

func (s *sending) server() string { return s.dir + "/spaces/" + s.user.Space + "/memory.db" }

// there is a memory as the server has it, with how many open marks of split texts it has.
func (s *sending) there(id string) (memory.Memory, int) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, _, err := memory.OpenRead(s.server())
	must(s.t, err)
	defer st.Close()
	m, err := st.Get(id)
	must(s.t, err)
	splits, err := st.OpenSplits([]string{id})
	must(s.t, err)
	return m, len(splits[id])
}

// once fails unless the titles are the memories of the server and of the replica, and the list is empty.
func (s *sending) once(want ...string) {
	s.t.Helper()
	slices.Sort(want)
	if got := titles(s.t, s.server()); !slices.Equal(got, want) {
		s.t.Errorf("서버의 기억 %q, 바랐던 것 %q", got, want)
	}
	if got := titles(s.t, s.d.DB()); !slices.Equal(got, want) {
		s.t.Errorf("사본의 기억 %q, 바랐던 것 %q", got, want)
	}
	if got := s.list(); len(got) != 0 {
		s.t.Errorf("목록에 남았다: %+v", got)
	}
}

func shortSend(t *testing.T, tool, line time.Duration) {
	t.Helper()
	a, b := toolWait, lineWait
	toolWait, lineWait = tool, line
	t.Cleanup(func() { toolWait, lineWait = a, b })
}

func TestSend_이어져_있으면_목록을_지나_적히고_목록이_빈다(t *testing.T) {
	s := newSending(t)
	out, err := s.write(saving("첫 사실", ""))
	if err != nil || out.Memory.Title != "첫 사실" || out.ChangeID == "" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := s.write(rewriting(out.Memory.ID, "고친 글")); err != nil {
		t.Fatal(err)
	}
	st, _, err := memory.OpenRead(s.d.DB())
	must(t, err)
	defer st.Close()
	if m, err := st.Get(out.Memory.ID); err != nil || m.Body != "고친 글" {
		t.Errorf("%+v %v", m, err)
	}
	s.once("첫 사실")
}

// 어느 자리에서 꺼져도 줄이나 서버에 쓰기가 남고, 다시 보내면 한 번만 적힌다.
func TestSend_다섯_자리에서_꺼져도_다시_보내면_한_번만_적힌다(t *testing.T) {
	kinds := map[string]func(s *sending, id, change string) mcpserver.Sending{
		"저장": func(*sending, string, string) mcpserver.Sending { return saving("새 사실", "") },
		"고침": func(_ *sending, id, _ string) mcpserver.Sending { return rewriting(id, "고친 글") },
		"되돌리기": func(_ *sending, _, change string) mcpserver.Sending {
			return mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: change}}
		},
	}
	for name, make := range kinds {
		for _, at := range []stop{stopAdded, stopSending, stopAnswered, stopMarked, stopApplied} {
			for _, behind := range []bool{false, true} { // 도구가 보내다 꺼짐, 뒤에서 보내다 꺼짐
				if behind && at == stopAdded {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%v", name, at, behind), func(t *testing.T) {
					s := newSending(t)
					was, err := s.write(saving("있던 사실", ""))
					must(t, err)
					in := make(s, was.Memory.ID, was.ChangeID)
					had := s.d.position()
					if behind {
						s.queue(in)
					}
					x := s.sender()
					x.pause = func(here stop) {
						if here == at {
							panic(at)
						}
					}
					func() {
						defer func() {
							if r := recover(); r != at {
								t.Fatalf("멈추지 않았다: %v", r)
							}
						}()
						if !behind {
							_, _ = x.write(s.a, in)
							return
						}
						w, err := x.open()
						must(t, err)
						defer w.Close()
						_, _ = x.drain(t.Context(), w, s.a.Device, nil)
					}()
					// 줄이 아직 기다리면 사본에 그 쓰기가 없고, 사본에 들어갔으면 줄은 서버가 적은 것이다: 둘 다 아니면 하나가 두 번 보인다
					state := StateWaiting
					if at == stopMarked || at == stopApplied {
						state = StateSent
					}
					if got := s.list(StateWaiting, StateSent); len(got) != 1 || got[0].State != state {
						t.Errorf("꺼진 뒤 줄 %+v, 바랐던 상태 %s", got, state)
					}
					if moved := s.d.position() != had; moved != (at == stopApplied) {
						t.Errorf("꺼진 뒤 사본에 들어갔나 %v", moved)
					}
					if _, err := s.d.Drain(t.Context(), 0); err != nil {
						t.Fatal(err)
					}
					must(t, s.sync())
					want := []string{"있던 사실"}
					body := "있던 사실"
					switch name {
					case "저장":
						want = append(want, "새 사실")
					case "고침":
						body = "고친 글"
					}
					s.once(want...)
					st, _, err := memory.OpenRead(s.d.DB())
					must(t, err)
					defer st.Close()
					m, err := st.Get(was.Memory.ID)
					if err != nil || m.Body != body || name == "되돌리기" && m.State == memory.StateCurrent {
						t.Errorf("%+v %v", m, err)
					}
					if n := map[string]int{"저장": 1, "고침": 2, "되돌리기": 2}[name]; m.Version != n {
						t.Errorf("버전 %d, 바랐던 것 %d", m.Version, n)
					}
				})
			}
		}
	}
}

func TestSend_답을_잃은_쓰기는_목록에_남고_다시_보내도_하나다(t *testing.T) {
	s := newSending(t)
	s.ask(func(_ http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(httptest.NewRecorder())
		panic(http.ErrAbortHandler)
	})
	s.waits(saving("답이 끊긴 사실", ""))
	if n := len(titles(t, s.server())); n != 1 || len(s.list(StateWaiting)) != 1 || !s.away() {
		t.Errorf("서버 %d, 줄 %+v, 끊김 %v", n, s.list(), s.away())
	}
	s.ask(nil)
	if did := s.drain(); did.Sent != 1 || did.Away != nil || s.away() {
		t.Errorf("%+v %v", did, s.away())
	}
	s.once("답이 끊긴 사실")
}

func TestSend_서버의_답마다_줄을_남기거나_지운다(t *testing.T) {
	code := func(c string) string { return `{"code":"` + c + `","message":"까닭"}` }
	const asJSON = "Content-Type: application/json"
	type want struct {
		err     error
		kept    bool // 바로 보낸 줄이 남는다
		refused bool // 뒤에서 보낸 줄이 거절된다
		away    bool
	}
	away := want{nil, true, false, true}
	waits := want{nil, true, false, false} // 서버는 답하고 있다. 이 줄만 기다린다
	for name, x := range map[string]struct {
		status       int
		header, body string
		want         want
	}{
		"302":             {302, "Location: https://login.example.com/", "", away},
		"HTML":            {200, "Content-Type: text/html", "<html>로그인</html>", away},
		"뜻 없는 JSON":       {200, asJSON, `{}`, away},
		"404":             {404, "", "not found", away},
		"서버의 404":         {404, asJSON, code(cloudapi.CodeNotFound), away},
		"500":             {500, asJSON, code(cloudapi.CodeInternal), waits},
		"서버 앞의 502":       {502, "Content-Type: text/html", "<html>", away},
		"준비 안 됨":          {503, asJSON, code(cloudapi.CodeNotReady), away},
		"본문이 잘림":          {408, asJSON, unready, waits},
		"서버 앞의 408":       {408, "Content-Type: text/html", "<html>", waits},
		"서버 앞의 413":       {413, "Content-Type: text/html", "<html>", waits},
		"서버 앞의 413과 JSON": {413, asJSON, code("request-too-big"), waits},
		"421":             {421, "", "", away},
		"429":             {429, asJSON, code(cloudapi.CodeTooMany), away},
		"까닭 없는 429":       {429, asJSON, `{"code":"too-many"}`, away},
		"처음 보는 오류":        {418, asJSON, code("teapot"), away},
		"시간 초과라는 답":       {200, asJSON, `{"retry":true,"error":{"code":"` + host.CodeTimeout + `","message":"x"}}`, waits},
		"서버의 탓이라는 답":      {200, asJSON, `{"retry":true,"error":{"code":"internal","message":"x"}}`, waits},
		"연결 해제":           {401, asJSON, code(cloudapi.CodeUnauthorized), want{ErrUnauthorized, false, false, false}},
		"읽기 전용":           {403, asJSON, code(cloudapi.CodeReadOnly), want{mcpserver.ErrReadOnly, false, false, false}},
		"틀린 요청":           {400, asJSON, code(cloudapi.CodeBadRequest), want{nil, false, true, false}},
		"거절":              {403, asJSON, code(cloudapi.CodeRefused), want{nil, false, true, false}},
		"너무 큼":            {413, asJSON, code(cloudapi.CodeTooLarge), want{ErrWaitingTooBig, false, true, false}},
		"쓰기의 거절":          {200, asJSON, `{"why":"까닭","error":{"code":"tool","error":"까닭"}}`, want{nil, false, true, false}},
		"그새 바뀜":           {200, asJSON, `{"outcome":"unseen"}`, want{ErrChangedThere, false, false, false}},
		"바로 보낸 쓰기의 용량 부족": {200, asJSON, `{"retry":true,"why":"까닭","error":{"code":"tool","error":"까닭"}}`, want{nil, false, false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.says(x.status, x.header, x.body)
			out, err := s.write(saving("바로 보낸 사실", ""))
			if x.want.kept != (err == nil) || x.want.kept != (out.Unsent != "") || x.want.err != nil && !errors.Is(err, x.want.err) {
				t.Errorf("%v %q, 바랐던 것 %v", err, out.Unsent, x.want.err)
			}
			if x.want.kept && (out.Memory.Title != "바로 보낸 사실" || out.ChangeID == "") {
				t.Errorf("이 컴퓨터에서 된 것이 답에 없다: %+v", out)
			}
			if !x.want.kept && x.want.err == nil && !strings.Contains(err.Error(), "까닭") {
				t.Errorf("까닭이 없다: %v", err)
			}
			if got := len(s.list()) == 1; got != x.want.kept {
				t.Errorf("바로 보낸 뒤의 줄 %+v", s.list())
			}
			if s.away() != x.want.away {
				t.Errorf("바로 보낸 뒤 끊김 %v", s.away())
			}
			s.ask(nil)
			s.drain()
			_ = s.notices()

			s.says(x.status, x.header, x.body)
			q := s.queue(saving("기다리던 사실", ""))
			did := s.drain()
			got := s.list()
			if len(got) != 1 || got[0].Seq != q.Seq || (got[0].State == StateRefused) != x.want.refused || got[0].State == StateSent {
				t.Fatalf("기다리던 줄 %+v", got)
			}
			if s.away() != x.want.away || x.want.away && did.Away == nil {
				t.Errorf("기다리던 줄 뒤 끊김 %v %+v", s.away(), did)
			}
			if told := s.notices(); (len(told) == 1) != x.want.refused || x.want.refused && (told[0].Kind != NoticeRefused || strings.Contains(string(told[0].Args), "사실")) {
				t.Errorf("알림 %+v", told)
			}
			if x.want.refused {
				return
			}
			s.ask(nil)
			s.drain()
			if n := len(s.list()); n != 0 {
				t.Errorf("서버가 돌아온 뒤 줄 %d개", n)
			}
		})
	}
}

func TestSend_이어지지_않으면_줄을_남기고_저장했다고_답한다(t *testing.T) {
	s := newSending(t)
	s.http.Close()
	s.waits(saving("끊긴 사이의 사실", ""))
	if len(s.list(StateWaiting)) != 1 || !s.away() {
		t.Errorf("%+v %v", s.list(), s.away())
	}
}

func TestSend_연결을_해제한_뒤에도_앞서_해_본_줄은_남는다(t *testing.T) {
	s := newSending(t)
	s.says(500, "", "")
	s.waits(saving("해 본 사실", "k-caller"))
	s.ask(nil)
	s.later()
	must(t, s.accounts.Revoke(s.user.ID, s.a.Device))
	if _, err := s.write(saving("해 본 사실", "k-caller")); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("%v", err)
	}
	if n := len(s.list(StateWaiting)); n != 1 {
		t.Errorf("줄 %d개", n)
	}
}

// 읽기 전용이라는 답을 받은 저장은 이 컴퓨터에 남는다. 앞의 시도가 서버에 닿았을 수 있으면 두 곳에 남으므로 모른다고 답한다.
func TestSend_읽기_전용이라는_답은_닿은_적_없는_줄만_지운다(t *testing.T) {
	s := newSending(t)
	sp := space(t, s.d)
	s.ask(func(_ http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(httptest.NewRecorder())
		panic(http.ErrAbortHandler)
	})
	s.waits(saving("닿은 사실", "k-1"))
	if err := sp.Sent("k-1"); !errors.Is(err, ErrUnsure) {
		t.Errorf("기다리는 키: %v", err)
	}
	s.ask(nil)
	s.later()
	must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
	if _, err := s.write(saving("닿은 사실", "k-1")); errors.Is(err, mcpserver.ErrReadOnly) || !errors.Is(err, ErrUnsure) {
		t.Errorf("닿았을 수 있는 저장: %v", err)
	}
	if err := sp.Sent("k-1"); !errors.Is(err, ErrUnsure) {
		t.Errorf("기다리는 키: %v", err)
	}
	if _, err := s.write(saving("새 사실", "k-2")); !errors.Is(err, mcpserver.ErrReadOnly) {
		t.Errorf("새 저장: %v", err)
	}
	if err := sp.Sent("k-2"); err != nil {
		t.Errorf("서버에 없는 키: %v", err)
	}
	if got := s.list(); len(got) != 1 || !has(t, s.d, got[0].Memory) {
		t.Errorf("줄 %+v", got)
	}
}

// 도구가 기다리는 줄을 다른 프로세스가 보내다 꺼졌으면, 도구가 처음 보내는 것처럼 보여도 서버에는 있을 수 있다.
func TestSend_다른_프로세스가_보내다_꺼진_줄은_읽기_전용이_돼도_남는다(t *testing.T) {
	s := newSending(t)
	q := s.queue(saving("다른 쪽이 보낸 사실", ""))
	w, err := s.sender().open()
	must(t, err)
	defer w.Close()
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopAnswered {
			panic(at)
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = x.drain(t.Context(), w, s.a.Device, nil)
	}()
	must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
	if _, err := s.sender().finish(t.Context(), w, s.a, q, false); errors.Is(err, mcpserver.ErrReadOnly) || !errors.Is(err, ErrUnsure) {
		t.Errorf("이 기기에 또 적게 한다: %v", err)
	}
	if n := len(s.list(StateWaiting)); n != 1 {
		t.Errorf("줄 %d개", n)
	}
}

func TestSend_같은_키는_한_번만_적히고_다른_인자는_충돌이다(t *testing.T) {
	s := newSending(t)
	sp := space(t, s.d)
	if err := sp.Sent("k-1"); err != nil || exists(s.d.WaitingDB()) {
		t.Errorf("묻기만 했는데: %v", err)
	}
	first, err := s.write(saving("키가 있는 사실", "k-1"))
	must(t, err)
	again, err := s.write(saving("키가 있는 사실", "k-1"))
	if err != nil || again.Memory.ID != first.Memory.ID {
		t.Errorf("%+v %v", again, err)
	}
	if _, err := s.write(saving("다른 사실", "k-1")); !errors.Is(err, memory.ErrIdempotencyConflict) {
		t.Errorf("%v", err)
	}
	if err := sp.Sent("k-1"); !errors.Is(err, ErrSavedThere) {
		t.Errorf("서버가 가진 키: %v", err)
	}
	s.once("키가 있는 사실")
	// 서버에 물을 수 없으면 이 컴퓨터가 아는 것으로 답하고, 또 적지 않는다
	s.http.Close()
	if again, err := s.write(saving("키가 있는 사실", "k-1")); err != nil || again.Memory.ID != first.Memory.ID || again.Unsent != "" {
		t.Errorf("%+v %v", again, err)
	}
	s.once("키가 있는 사실")
}

func TestSend_답을_잃은_키로_다시_저장하면_그_줄의_답을_준다(t *testing.T) {
	s := newSending(t)
	s.ask(func(_ http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(httptest.NewRecorder())
		panic(http.ErrAbortHandler)
	})
	first := s.waits(saving("키가 있는 사실", "k-1"))
	for range 2 {
		if again := s.waits(saving("키가 있는 사실", "k-1")); again.Memory.ID != first.Memory.ID {
			t.Errorf("다른 기억이 됐다: %+v", again)
		}
		s.later()
	}
	if _, err := s.write(saving("다른 사실", "k-1")); !errors.Is(err, memory.ErrIdempotencyConflict) {
		t.Errorf("%v", err)
	}
	s.ask(nil)
	out, err := s.write(saving("키가 있는 사실", "k-1"))
	if err != nil || out.Memory.Title != "키가 있는 사실" || out.Memory.ID != first.Memory.ID || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	s.once("키가 있는 사실")
}

func TestSend_둘이_함께_보내도_줄마다_한_번만_나간다(t *testing.T) {
	s := newSending(t)
	var want []string
	for n := range 20 {
		want = append(want, fmt.Sprintf("사실 %d", n))
		s.queue(saving(want[n], ""))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := In(string(s.d)[:len(s.d)-len("/cloud")]).Drain(t.Context(), 20*time.Second); err != nil {
				t.Error(err)
			}
		})
	}
	mine := make([]error, 4)
	for n := range mine {
		title := fmt.Sprintf("바로 쓴 사실 %d", n)
		want = append(want, title)
		wg.Go(func() { _, mine[n] = s.sender().write(s.a, saving(title, "")) })
	}
	wg.Wait()
	for _, err := range mine {
		if err != nil {
			t.Error(err)
		}
	}
	s.drain()
	must(t, s.sync())
	s.once(want...)
	seen := map[string]int{}
	for _, op := range s.got {
		if seen[op]++; seen[op] > 1 {
			t.Errorf("%s가 %d번 나갔다", op, seen[op])
		}
	}
}

// 다른 프로세스가 내 줄을 대신 보냈으면 그 답을 읽는다.
func TestSend_다른_프로세스가_보낸_내_줄의_답을_읽는다(t *testing.T) {
	for name, front := range map[string]func(s *sending){
		"적힘": func(*sending) {},
		"거절": func(s *sending) {
			s.says(200, "Content-Type: application/json", `{"why":"까닭","error":{"code":"tool","error":"까닭"}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			front(s)
			x := s.sender()
			x.pause = func(at stop) {
				if at == stopAdded { // 줄을 넣은 사이에 다른 프로세스가 보낸다
					s.drain()
				}
			}
			raw, err := x.write(s.a, saving("내 사실", ""))
			if name == "거절" {
				if err == nil || !strings.Contains(err.Error(), "까닭") || len(s.list()) != 0 || len(s.notices()) != 0 {
					t.Errorf("%v %+v", err, s.list())
				}
				return
			}
			if err != nil || !strings.Contains(string(raw), "내 사실") {
				t.Errorf("%s %v", raw, err)
			}
			if len(s.got) != 1 {
				t.Errorf("%d번 나갔다", len(s.got))
			}
			s.once("내 사실")
		})
	}
}

// 부른 쪽이 듣고 있으면 자리가 없다는 답에 줄을 지운다. 다른 프로세스가 먼저 보내 그 답을 들었어도 같다: 남겨 두면 자리가
// 난 뒤 사용자가 모르는 새 적힌다.
func TestSend_자리가_없다는_답은_누가_들었든_바로_쓴_줄을_지운다(t *testing.T) {
	for name, busy := range map[string]bool{"잠금을 놓음": false, "잠금을 놓고 시간이 다함": false, "잠금을 쥔 채": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			shortSend(t, 500*time.Millisecond, time.Second)
			s.only("내 사실", 200, noRoom)
			x := s.sender()
			x.pause = func(at stop) {
				if at != stopAdded {
					return
				}
				s.drain()
				if name == "잠금을 놓고 시간이 다함" {
					time.Sleep(toolWait)
				}
				if busy {
					unlock, ok, err := filelock.Lock(filepath.Join(string(s.d), "send.lock"), 0)
					if err != nil || !ok {
						t.Fatal(ok, err)
					}
					t.Cleanup(unlock)
				}
			}
			_, err := x.write(s.a, saving("내 사실", ""))
			if err == nil || errors.Is(err, ErrQueued) || !strings.Contains(err.Error(), "용량이 부족하다") {
				t.Errorf("%v", err)
			}
			if len(s.list()) != 0 || len(s.notices()) != 0 {
				t.Errorf("%+v", s.list())
			}
		})
	}
}

func TestSend_앞의_답을_잃은_줄은_자리가_없다는_답에도_남는다(t *testing.T) {
	s := newSending(t)
	s.says(502, "", "")
	s.waits(saving("해 본 사실", "k-1"))
	s.later()
	s.only("해 본 사실", 200, noRoom)
	s.waits(saving("해 본 사실", "k-1"))
	if n := len(s.list(StateWaiting)); n != 1 {
		t.Errorf("줄 %d개", n)
	}
}

// 다른 프로세스가 들은 읽기 전용이라는 답도 서버에 적히지 않았다는 말이다: 이 기기에 저장하는 길로 간다.
func TestSend_다른_프로세스가_읽기_전용이라는_답을_들은_줄은_이_기기에_저장하게_한다(t *testing.T) {
	s := newSending(t)
	must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopAdded {
			s.drain()
		}
	}
	if _, err := x.write(s.a, saving("내 사실", "k-1")); !errors.Is(err, mcpserver.ErrReadOnly) || len(s.list()) != 0 {
		t.Errorf("%v %+v", err, s.list())
	}
}

// 한 줄의 오류는 서버의 고장이라고 말하지 않는다: 서버의 답이면 혼자여도, 해 보지 않은 다른 줄이 있어도 끊겼다고 적지 않는다.
func TestSend_한_줄의_오류는_서버의_답이면_끊김이_아니다(t *testing.T) {
	for name, x := range map[string]struct {
		other  bool
		title  string
		answer string
		away   bool
	}{
		"다른 줄이 기다림":        {true, "좋은 줄", broken, false},
		"혼자":               {false, "", broken, false},
		"서버가 아닌 것이 답함":     {true, "좋은 줄", "<html>", true},
		"서버가 아닌 것이 혼자에 답함": {false, "", "<html>", true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			if x.other {
				s.queue(saving(x.title, ""))
			}
			s.only("나쁜 줄", 500, x.answer)
			s.waits(saving("나쁜 줄", ""))
			if s.away() != x.away {
				t.Errorf("끊김 %v", s.away())
			}
		})
	}
}

// 서버가 한 줄에서만 실패하는 동안 새 저장이 이 컴퓨터에만 적히면, 다른 컴퓨터는 상관없는 저장까지 1분 늦게 본다.
func TestSend_한_줄만_실패하면_새_저장은_바로_서버로_간다(t *testing.T) {
	s := newSending(t)
	s.only("나쁜 사실", 500, broken)
	s.waits(saving("나쁜 사실", ""))
	for n := range 3 {
		if s.away() {
			t.Fatalf("%d번째: 한 줄의 실패를 끊김으로 적었다", n)
		}
		if out, err := s.write(saving(fmt.Sprint("좋은 사실 ", n), "")); err != nil || out.Unsent != "" {
			t.Errorf("%d번째 저장이 서버로 가지 않았다: %+v %v", n, out, err)
		}
		if did := s.drain(); did.Away != nil || !errors.Is(did.Why, ErrServer) { // 뒤에서 그 줄만 다시 보낸다
			t.Errorf("%d번째: %+v", n, did)
		}
		s.now = s.now.Add(10 * time.Second)
	}
	if got := s.list(StateWaiting); len(got) != 1 {
		t.Errorf("%+v", got)
	}
}

// 앞에 선 것이 큰 본문을 자르면 서버는 그 줄에만 408로 답한다. 아직 답할 수 없는 서버(503)는 어느 줄에도 같은 답을 한다.
func TestDrain_본문이_잘린_줄은_건너뛰고_준비_안_된_서버에는_그만_보낸다(t *testing.T) {
	for name, x := range map[string]struct {
		status      int
		cut         string // 이 글이 든 줄이 그 답을 받는다
		asked, sent int
		away        bool
	}{
		"한 줄만 잘림":   {408, "큰 사실", 3, 2, false},
		"잇달아 둘이 잘림": {408, "사실", 2, 0, true},
		"준비 안 된 서버": {503, "사실", 1, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			want := []string{"큰 사실", "작은 사실 1", "작은 사실 2"}
			for _, title := range want {
				s.queue(saving(title, ""))
			}
			s.only(x.cut, x.status, unready)
			if did := s.drain(); len(s.got) != x.asked || did.Sent != x.sent || s.away() != x.away || (did.Away != nil) != x.away {
				t.Errorf("%d번 나갔고 끊김 %v, %+v", len(s.got), s.away(), did)
			}
			must(t, s.sync())
			if reach, err := s.d.Reached(); err != nil || reach.NoWrites {
				t.Errorf("쓰기의 길이 없다고 했다: %+v %v", reach, err)
			}
			if x.sent > 0 {
				if got := s.list(StateWaiting); len(got) != 1 || got[0].Why != ErrCutShort.Error() || got[0].Unsure || got[0].FailingSince == 0 {
					t.Errorf("%+v", got)
				}
			}
			s.ask(nil)
			s.drain()
			s.once(want...)
		})
	}
}

// 앞에 선 웹 서버가 직접 답하는 408과 413은 그 요청의 시간과 크기의 일이다. 서버가 쓰기를 받지 않는 것도, 닿지 않는 것도 아니다.
func TestDrain_앞단이_크기나_시간으로_막은_줄은_저만_기다린다(t *testing.T) {
	for name, x := range map[string]struct {
		status int
		why    error
	}{"408": {408, ErrCutShort}, "413": {413, ErrFrontLimit}} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.only("큰 사실", x.status, "<html>")
			s.waits(saving("큰 사실", ""))
			reach, err := s.d.Reached()
			if err != nil || reach.NoWrites || reach.Away {
				t.Errorf("혼자 기다릴 때: %+v %v", reach, err)
			}
			if out, err := s.write(saving("작은 사실", "")); err != nil || out.Unsent != "" {
				t.Errorf("다른 저장이 늦었다: %+v %v", out, err)
			}
			got := s.list(StateWaiting)
			if len(got) != 1 || got[0].Why != x.why.Error() || !got[0].Unsure {
				t.Errorf("%+v", got)
			}
			s.ask(nil)
			s.drain()
			s.once("작은 사실", "큰 사실")
		})
	}
}

// 서버의 408은 본문을 읽다 그친 것이라 아무것도 적지 않았다. 그 줄이 「닿았을 수 있음」으로 남으면 서버 없이 지우거나 물릴 수 없다.
func TestSend_서버의_408을_받은_줄은_닿았을_수_있는_줄이_아니다(t *testing.T) {
	s := newSending(t)
	s.only("큰 사실", 408, unready)
	id := s.waits(saving("큰 사실", "")).Memory.ID // 오류로 답하지 않고 기다린다
	s.queue(saving("작은 사실", ""))
	s.later()
	s.drain()
	got := s.list(StateWaiting)
	if len(got) != 1 || got[0].Unsure || got[0].Why != ErrCutShort.Error() || got[0].Tries != 2 || got[0].TriedAt != s.now.UnixMilli() || got[0].FailingSince == 0 {
		t.Fatalf("%+v", got)
	}
	if plan, err := s.d.PlanForget([]string{id}); err != nil || len(plan.Local) != 1 {
		t.Errorf("서버에 물어야 지울 수 있다고 했다: %+v %v", plan, err)
	}
	// 앞선 시도의 답을 잃었으면 그 뒤의 408은 그것을 말하지 않는다
	s.later()
	s.says(502, "", "")
	s.drain()
	s.later()
	s.only("큰 사실", 408, unready)
	s.drain()
	if got := s.list(StateWaiting); len(got) != 1 || !got[0].Unsure {
		t.Errorf("%+v", got)
	}
}

// 앞단의 답은 서버가 쓰기를 받는지 말하지 않는다: 앞서 알던 것을 지우지 않는다.
func TestDrain_앞단의_413은_쓰기의_길이_없다는_것을_지우지_않는다(t *testing.T) {
	s := newSending(t)
	s.queue(saving("사실", ""))
	s.says(404, "", "404 page not found")
	s.drain()
	s.says(413, "", "<html>")
	s.drain()
	must(t, s.sync())
	if reach, err := s.d.Reached(); err != nil || !reach.NoWrites {
		t.Errorf("%+v %v", reach, err)
	}
}

// 도구는 부름마다 제 줄만 보낸다. 실패한 줄을 기억하지 않으면 깨진 서버에서 부름마다 답을 기다린다.
func TestSend_깨진_서버에는_잇달아_두_줄까지만_묻는다(t *testing.T) {
	s := newSending(t)
	s.says(500, "Content-Type: application/json", broken)
	var want []string
	save := func(asked int) {
		t.Helper()
		want = append(want, fmt.Sprint("사실 ", len(want)))
		s.waits(saving(want[len(want)-1], ""))
		if len(s.got) != asked || s.away() != (asked > 1) {
			t.Errorf("저장 %d번에 %d번 물었고 끊김 %v, 바란 것 %d번", len(want), len(s.got), s.away(), asked)
		}
	}
	for _, asked := range []int{1, 2, 2, 2} {
		save(asked)
	}
	s.later() // 그 뒤에는 1분에 한 번만 묻는다
	for _, asked := range []int{3, 3, 3} {
		save(asked)
	}
	// 서버가 답하면 앞의 실패를 잊는다
	s.ask(nil)
	s.drain()
	s.only("나쁜 사실", 500, broken)
	s.waits(saving("나쁜 사실", ""))
	if s.away() {
		t.Error("서버가 답한 뒤의 첫 실패를 끊김으로 적었다")
	}
	s.ask(nil)
	s.drain()
	s.once(append(want, "나쁜 사실")...)
}

// 실패한 줄 뒤에 서버가 다른 줄에 답했으면 잇달아 실패한 것이 아니다. 받지 않았다는 답도 답이다.
func TestSend_실패한_줄_뒤에_서버가_답했으면_다음_실패를_끊김으로_적지_않는다(t *testing.T) {
	for name, answer := range map[string]string{
		"자리 없음": noRoom,
		"거절":    `{"why":"까닭","error":{"code":"tool","error":"까닭"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.queue(saving("나쁜 사실 하나", ""))
			s.queue(saving("받지 않는 사실", ""))
			s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(string(in.Request), "나쁜 사실") {
					w.WriteHeader(500)
					_, _ = io.WriteString(w, broken)
				} else {
					_, _ = io.WriteString(w, answer)
				}
				return true
			})
			if s.drain(); len(s.got) != 2 || s.away() {
				t.Fatalf("%d번 나갔고 끊김 %v", len(s.got), s.away())
			}
			s.waits(saving("나쁜 사실 둘", ""))
			if s.away() {
				t.Error("서버가 답하고 있는데 끊김으로 적었다")
			}
		})
	}
}

// 끊김이라고 적지 않아도, 방금 실패한 줄은 1분이 지나기 전에 다시 보내지 않는다.
func TestSend_서버가_방금_실패한_줄은_도구가_불러도_1분_안에_다시_보내지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("고칠 사실", ""))
	must(t, err)
	for name, again := range map[string]mcpserver.Sending{
		"같은 키의 저장":  saving("키가 있는 나쁜 사실", "k-1"),
		"같은 기억의 고침": rewriting(was.Memory.ID, "나쁜 사실의 글"),
	} {
		s.says(500, "Content-Type: application/json", broken)
		s.got = nil
		for range 3 {
			s.waits(again)
		}
		if len(s.got) != 1 || s.away() {
			t.Errorf("%s: %d번 나갔고 끊김 %v", name, len(s.got), s.away())
		}
		s.later()
		if s.waits(again); len(s.got) != 2 {
			t.Errorf("%s: 1분 뒤에도 %d번 나갔다", name, len(s.got))
		}
		s.ask(nil)
		s.drain()
	}
	if got := s.list(); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// 서버가 실패한 줄인지는 까닭의 글로 가리지 않는다: 말이 바뀌거나 글이 지워져도 같다.
func TestSend_말을_바꿔도_서버가_방금_실패한_줄은_쉰다(t *testing.T) {
	s := newSending(t)
	was := i18n.Current()
	t.Cleanup(func() { i18n.Set(was) })
	s.says(500, "Content-Type: application/json", broken)
	for _, lang := range []i18n.Lang{i18n.EN, i18n.KO} {
		i18n.Set(lang)
		s.waits(saving("나쁜 사실", "k-1"))
	}
	if len(s.got) != 1 {
		t.Errorf("%d번 나갔다", len(s.got))
	}
	// 다음에 다른 까닭으로 실패하면 더는 서버가 실패한 줄이 아니다
	s.later()
	s.ask(func(http.ResponseWriter, *http.Request, cloudapi.WriteIn, func(http.ResponseWriter)) bool {
		panic(http.ErrAbortHandler)
	})
	s.drain()
	w, err := s.sender().open()
	must(t, err)
	defer w.Close()
	if got, err := w.resting(s.a.Device, awayFor); err != nil || len(got) != 0 {
		t.Errorf("%v %v", got, err)
	}
}

// 떠 있는 프로세스와 훅도 그 줄을 쉬지 않고 다시 보내지 않는다.
func TestSend_서버가_늘_실패하는_줄은_1분마다_한_번만_나간다(t *testing.T) {
	was := resendEvery
	resendEvery = 300 * time.Millisecond
	t.Cleanup(func() { resendEvery = was })
	for name, by := range map[string]struct{ process, hook bool }{"떠 있는 프로세스": {true, false}, "훅": {false, true}, "둘이 함께": {true, true}} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.says(500, "Content-Type: application/json", broken)
			r := s.d.NewResender()
			defer r.Close()
			begin := time.Now()
			s.now = begin // 뒤에서 보내는 쪽은 진짜 시계를 본다
			s.waits(saving("나쁜 사실", ""))
			for time.Since(begin) < 1200*time.Millisecond {
				if by.process {
					r.Wake()
				}
				if by.hook && s.d.ToSend(time.Now()) {
					_, _ = s.d.DrainUnasked(t.Context(), 0)
				}
				time.Sleep(5 * time.Millisecond)
			}
			s.mu.Lock()
			n := len(s.got)
			s.mu.Unlock()
			if most := 1 + int(time.Since(begin)/resendAfter()); n < 2 || n > most {
				t.Errorf("%d번 나갔다. 많아야 %d번이다", n, most)
			}
			if s.away() {
				t.Error("끊김으로 적었다")
			}
		})
	}
}

// 보낼 것이 있는지 묻는 것과 보내는 것은 한 걸음이 아니다. 둘이 함께 물었으면, 나중에 잠금을 쥔 쪽이 방금 실패한 줄을 또 보내지 않아야 한다.
func TestSend_훅과_떠_있는_프로세스가_겹쳐도_방금_실패한_줄은_한_번만_나간다(t *testing.T) {
	s := newSending(t)
	s.queue(saving("나쁜 사실", ""))
	s.only("나쁜 사실", 500, broken)
	now := time.Now()
	if !s.d.ToSend(now) || !s.d.ToSend(now) { // 훅과 떠 있는 프로세스
		t.Fatal("보낼 것이 없다")
	}
	for range 2 {
		if _, err := s.d.DrainUnasked(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.got) != 1 {
		t.Errorf("%d번 나갔다", len(s.got))
	}
	// 그 줄에 막히지 않은 새 줄은 간다
	s.queue(saving("좋은 사실", ""))
	if did, err := s.d.DrainUnasked(t.Context(), 0); err != nil || did.Sent != 1 || len(s.got) != 2 {
		t.Errorf("%+v %v, %d번 나갔다", did, err, len(s.got))
	}
	// 사람이 시키면 바로 보낸다
	if _, err := s.d.Drain(t.Context(), 0); err != nil || len(s.got) != 3 {
		t.Errorf("%v, %d번 나갔다", err, len(s.got))
	}
}

// 끝난 키로 다시 저장하면 답은 바로 오는데 받기가 늦을 수 있다: 도구는 그것까지 3초 안에 답한다.
func TestSend_끝난_키로_다시_저장해도_정한_시간_안에_답한다(t *testing.T) {
	s := newSending(t)
	shortSend(t, 700*time.Millisecond, time.Second)
	if _, err := s.write(saving("간 사실", "k-1")); err != nil {
		t.Fatal(err)
	}
	s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) { out.Changes = nil })
	serve := s.http.Config.Handler
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges {
			<-r.Context().Done()
			return
		}
		serve.ServeHTTP(w, r)
	})
	begin := time.Now()
	out, err := s.write(saving("간 사실", "k-1"))
	if took := time.Since(begin); err != nil || out.Memory.Title != "간 사실" || took > 4*time.Second {
		t.Errorf("%s 걸림, %+v %v", took, out, err)
	}
}

const drainHelper = "ORBIT_MEM_TEST_DRAIN"

// 잠금은 프로세스 사이에서도 선다.
func TestSend_진짜_프로세스_둘이_함께_보내도_한_번만_나간다(t *testing.T) {
	if dir := os.Getenv(drainHelper); dir != "" { // 아래가 띄운 프로세스다
		if _, err := Dir(dir).Drain(t.Context(), 20*time.Second); err != nil {
			t.Fatal(err)
		}
		return
	}
	s := newSending(t)
	var in, most atomic.Int32
	s.ask(func(http.ResponseWriter, *http.Request, cloudapi.WriteIn, func(http.ResponseWriter)) bool {
		if n := in.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(20 * time.Millisecond)
		in.Add(-1)
		return false
	})
	var want []string
	for n := range 10 {
		want = append(want, fmt.Sprintf("사실 %d", n))
		s.queue(saving(want[n], ""))
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
			cmd.Env = append(os.Environ(), drainHelper+"="+string(s.d))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
	wg.Wait()
	must(t, s.sync())
	s.once(want...)
	if len(s.got) != 10 || most.Load() != 1 {
		t.Errorf("%d번 나갔고 한꺼번에 %d개가 나갔다", len(s.got), most.Load())
	}
}

const (
	noRoom  = `{"retry":true,"why":"용량이 부족하다","error":{"code":"tool","error":"용량이 부족하다"}}`
	broken  = `{"code":"internal"}`
	unready = `{"code":"not-ready","message":"x"}` // 408이면 본문이 끝까지 오지 않았다는 답이고, 503이면 서버가 아직 답할 수 없다는 답이다
)

// only answers the writes whose request holds title with status and body, and leaves the rest to the server.
func (s *sending) only(title string, status int, body string) {
	s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if !strings.Contains(string(in.Request), title) {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	})
}

func TestDrain_자리가_없는_줄은_건너뛰고_까닭을_적는다(t *testing.T) {
	s := newSending(t)
	s.queue(saving("큰 사실", ""))
	s.queue(saving("작은 사실", ""))
	s.only("큰 사실", 200, noRoom)
	if did := s.drain(); did.Sent != 1 || did.Away != nil || s.away() {
		t.Errorf("%+v", did)
	}
	if got := s.list(); len(got) != 1 || got[0].State != StateWaiting || got[0].Why != "용량이 부족하다" || got[0].FailingSince != 0 {
		t.Errorf("%+v", got)
	}
	// 자리가 없는 것은 얼마가 지나도 거절하지 않는다
	s.now = s.now.Add(72 * time.Hour)
	s.queue(saving("또 작은 사실", ""))
	s.drain()
	s.now = s.now.Add(72 * time.Hour)
	s.drain()
	s.ask(nil)
	s.drain()
	s.once("또 작은 사실", "작은 사실", "큰 사실")
}

// 서버가 받지 않는 줄이 많아도 한 번에 다 보내 보지 않는다. 다음에는 안 해 본 줄부터라 갈 수 있는 줄이 묻히지 않는다.
func TestDrain_받지_않는_줄이_많으면_나누어_보낸다(t *testing.T) {
	s := newSending(t)
	for n := range maxStays + 2 {
		s.queue(saving(fmt.Sprint("큰 사실 ", n), ""))
	}
	s.queue(saving("작은 사실", ""))
	s.only("큰 사실", 200, noRoom)
	if did := s.drain(); len(s.got) != maxStays || did.Sent != 0 || did.Away != nil {
		t.Errorf("%d번 나갔고 %+v", len(s.got), did)
	}
	s.now = s.now.Add(time.Minute)
	if did := s.drain(); did.Sent != 1 {
		t.Errorf("%+v", did)
	}
}

// 줄을 채워 다시 보내도 서버가 「본 것과 다르다」고만 하면 들을 사람이 없다: 바로 버리지 않고 남겨 두며, 겹치지 않는 줄은 간다. 하루 넘게
// 그러면 거절해 그 뒤에 선 줄이 영영 막히지 않게 한다.
func TestDrain_늘_본_것과_다르다는_줄은_남겼다가_하루_뒤에_거절한다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	bad := s.queue(rewriting(was.Memory.ID, "막힌 글"))
	behind := s.queue(rewriting(was.Memory.ID, "뒤의 글"))
	s.only("막힌 글", 200, `{"outcome":"unseen"}`)
	for hour := 0; hour <= 24; hour += 8 {
		s.queue(saving(fmt.Sprint("다른 사실 ", hour), ""))
		s.drain()
		if got := s.list(); hour < 24 && (len(got) != 2 || got[0].State != StateWaiting || len(s.notices()) != 0) {
			t.Fatalf("%d시간: %+v", hour, got)
		}
		s.now = s.now.Add(8 * time.Hour)
	}
	if got := s.list(StateRefused); len(got) != 1 || got[0].Seq != bad.Seq || len(s.notices()) != 1 || s.away() {
		t.Errorf("%+v", got)
	}
	s.drain()
	if got := s.list(StateWaiting); len(got) != 0 {
		t.Errorf("뒤의 줄 %d이 남았다: %+v", behind.Seq, got)
	}
}

// 앞줄의 답을 받기 전에는 같은 기억의 다음 쓰기를 보내지 않는다.
func TestSend_앞줄이_막혀_있으면_같은_기억의_쓰기도_기다린다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("함께 고치는 사실", ""))
	must(t, err)
	other, err := s.write(saving("상관없는 사실", ""))
	must(t, err)
	s.queue(rewriting(was.Memory.ID, "앞의 글"))
	s.only("앞의 글", 500, broken)
	s.got = nil
	s.waits(rewriting(was.Memory.ID, "뒤의 글"))
	if len(s.got) != 1 || len(s.list(StateWaiting)) != 2 {
		t.Errorf("%d번 나갔고 줄 %+v", len(s.got), s.list())
	}
	if _, err := s.write(rewriting(other.Memory.ID, "다른 글")); err != nil {
		t.Errorf("겹치지 않는 쓰기: %v", err)
	}
	s.ask(nil)
	s.drain()
	s.once("상관없는 사실", "함께 고치는 사실")
	if m, splits := s.there(was.Memory.ID); m.Body != "뒤의 글" || splits != 0 {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 서버가 한 줄에서만 하루 넘게 실패하면 그 줄을 거절한다. 그 뒤에 선 줄이 영영 막히지 않는다.
func TestDrain_한_줄만_하루_넘게_실패하면_거절한다(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
		why    error
	}{
		"500":     {500, broken, ErrLineFails},
		"408":     {408, unready, ErrLineCut},
		"앞단의 408": {408, "<html>", ErrLineCut},
		"앞단의 413": {413, "<html>", ErrLineTooLarge},
		"서버의 탓":   {200, `{"retry":true,"error":{"code":"internal","message":"x"}}`, ErrLineFails},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			bad := s.queue(saving("나쁜 사실", ""))
			s.only("나쁜 사실", answer.status, answer.body)
			var good []string
			for hour := 0; hour <= 26; hour += 2 {
				good = append(good, fmt.Sprintf("좋은 사실 %02d", hour))
				s.queue(saving(good[len(good)-1], ""))
				if did := s.drain(); did.Sent != 1 || s.away() {
					t.Fatalf("%d시간: %+v %v", hour, did, s.away())
				}
				if got := s.list(StateRefused); (len(got) == 1) != (hour >= 24) {
					t.Fatalf("%d시간: 거절 %+v", hour, got)
				}
				s.now = s.now.Add(2 * time.Hour)
			}
			got := s.list(StateRefused)
			if len(got) != 1 || got[0].Seq != bad.Seq || got[0].Why != answer.why.Error() {
				t.Errorf("%+v", got)
			}
			if told := s.notices(); len(told) != 1 || told[0].Kind != NoticeRefused {
				t.Errorf("%+v", told)
			}
			if n := len(titles(t, s.server())); n != len(good) {
				t.Errorf("서버의 기억 %d개, 바랐던 것 %d", n, len(good))
			}
		})
	}
}

// 그만 보낸 줄의 까닭은 할 일까지 말한다. 듣고 있던 쪽에는 줄이 남지 않으므로 다시 보내라고 하지 않는다.
func TestSend_그만_보낸_까닭은_다시_보낼_줄이_남을_때만_그렇게_말한다(t *testing.T) {
	inEnglish(t)
	const retry = "orbit-mem cloud waiting retry"
	for name, x := range map[string]struct {
		status     int
		body, says string
	}{
		"본문이 잘림":  {408, unready, "limits"},
		"앞단의 413": {413, "<html>", "limit"},
	} {
		for _, behind := range []bool{true, false} { // 다른 프로세스가 그만둔 줄, 부른 쪽이 보내다 그만둔 줄
			t.Run(fmt.Sprint(name, "/", behind), func(t *testing.T) {
				s := newSending(t)
				s.only("나쁜 사실", x.status, x.body)
				s.waits(saving("나쁜 사실", "k-1"))
				long := func() {
					s.later()
					s.queue(saving(fmt.Sprint("좋은 사실 ", s.now), ""))
					s.drain()
					s.now = s.now.Add(25 * time.Hour)
				}
				long()
				y := s.sender()
				if behind {
					if s.queue(saving("또 좋은 사실", "")); s.drain().Refused != 1 {
						t.Fatalf("%+v", s.list())
					}
					if got := s.list(StateRefused); len(got) != 1 || !strings.Contains(got[0].Why, retry) || !strings.Contains(got[0].Why, x.says) || strings.Contains(got[0].Why, "log") {
						t.Errorf("%+v", got)
					}
					w, err := y.open()
					must(t, err)
					defer w.Close()
					_, _, err = y.read(w, s.a.Device, s.list(StateRefused)[0].Seq) // 그 줄을 기다리던 쪽이 듣는다
					if err == nil || strings.Contains(err.Error(), retry) {
						t.Errorf("%v", err)
					}
				} else if _, err := y.write(s.a, saving("나쁜 사실", "k-1")); err == nil || errors.Is(err, ErrQueued) || strings.Contains(err.Error(), retry) {
					t.Errorf("%v", err)
				}
				if got := s.list(); len(got) != 0 {
					t.Errorf("%+v", got)
				}
			})
		}
	}
}

// 쓰기의 길이 없는 서버(아직 올리지 않은 서버)나 앞의 웹 서버가 답하면 서버는 그 줄을 본 적이 없다. 받기는 되어도 줄의 탓이 아니다.
func TestDrain_서버가_보지_못한_줄은_하루가_지나도_기다리고_길이_생기면_쓴_차례로_나간다(t *testing.T) {
	type answer struct {
		status       int
		header, body string
	}
	noPath := answer{404, "Content-Type: text/plain; charset=utf-8", "404 page not found\n"}
	for name, x := range map[string]struct {
		answer answer
		writes string // 기다리는 것
	}{
		"쓰기의 길이 없는 서버에 저장 하나":  {noPath, "저장"},
		"쓰기의 길이 없는 서버에 정리의 보고": {noPath, "정리"},
		"쓰기의 길이 없는 서버에 겹치는 고침": {noPath, "고침"},
		"쓰기의 길이 없는 서버에 여러 쓰기":  {noPath, "저장 고침 정리"},
		"앞의 웹 서버의 404":         {answer{404, "Content-Type: text/html", "<html>"}, "고침"},
		"앞의 웹 서버의 404와 정리의 보고": {answer{404, "Content-Type: text/html", "<html>"}, "정리"},
		"앞의 웹 서버의 502":         {answer{502, "Content-Type: text/html", "<html>"}, "고침"},
		"앞의 웹 서버의 502와 정리의 보고": {answer{502, "Content-Type: text/html", "<html>"}, "정리"},
		"앞의 웹 서버의 502와 여러 쓰기":  {answer{502, "Content-Type: text/html", "<html>"}, "저장 고침 정리"},
		"앞의 웹 서버의 로그인":         {answer{302, "Location: https://login.example.com/", ""}, "저장"},
		"알아볼 수 없는 JSON":        {answer{404, "Content-Type: application/json", `{"code":"not-found"}`}, "저장"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s).read()
			was, err := s.write(saving("기억", ""))
			must(t, err)
			must(t, s.sync())
			s.says(x.answer.status, x.answer.header, x.answer.body)
			if strings.Contains(x.writes, "저장") {
				s.queue(saving("상관없는 사실", ""))
			}
			if strings.Contains(x.writes, "고침") {
				s.queue(rewriting(was.Memory.ID, "앞의 글"))
				s.queue(rewriting(was.Memory.ID, "뒤의 글"))
			}
			if strings.Contains(x.writes, "정리") {
				if got := c.report(learnedFact("정리가 배운 사실")); got.Items[0].State != memory.LearnUnsent {
					t.Fatalf("%+v", got)
				}
			}
			var want []string
			for _, q := range s.list() {
				want = append(want, q.Op)
			}
			for hour := 0; hour <= 27; hour += 3 {
				s.drain()
				s.received()
				if got := s.list(StateWaiting); len(got) != len(want) {
					t.Fatalf("%d시간: 남은 줄 %d개, 바랐던 것 %d", hour, len(got), len(want))
				}
				if reach, err := s.d.Reached(); err != nil || !reach.NoWrites {
					t.Fatalf("%d시간: %+v %v", hour, reach, err)
				}
				s.now = s.now.Add(3 * time.Hour)
			}
			if told := s.notices(); len(told) != 0 {
				t.Errorf("%+v", told)
			}
			s.ask(nil)
			s.mu.Lock()
			s.got = nil
			s.mu.Unlock()
			if did := s.drain(); did.Sent != len(want) {
				t.Errorf("%+v", did)
			}
			if x.writes != "저장 고침 정리" && !slices.Equal(s.got, want) { // 겹치지 않는 줄끼리는 오래 안 해 본 것이 먼저다
				t.Errorf("나간 차례 %q, 바랐던 것 %q", s.got, want)
			}
			s.says(500, "Content-Type: application/json", broken) // 기다리는 까닭이 쓰기의 길이 아니다
			s.queue(saving("길이 생긴 뒤의 사실", ""))
			s.drain()
			s.received()
			if reach, err := s.d.Reached(); err != nil || reach.NoWrites || reach.Counts.Waiting != 1 {
				t.Errorf("길이 생긴 뒤: %+v %v", reach, err)
			}
			if m := s.serverMemory(was.Memory.ID); strings.Contains(x.writes, "고침") && m.Body != "뒤의 글" {
				t.Errorf("%+v", m)
			}
		})
	}
}

// received has the server answer a pull now, on the clock of the test.
func (s *sending) received() {
	s.t.Helper()
	must(s.t, s.sync())
	w, err := s.sender().open()
	must(s.t, err)
	defer w.Close()
	must(s.t, w.setTime(metaReached))
}

// 앞의 웹 서버가 한 줄만 막을 수도 있다(글의 꼴을 보고). 서버가 본 줄이 아니라 거절하지 않고, 다른 줄은 그대로 나간다.
func TestDrain_앞의_웹_서버가_한_줄만_막아도_그_줄은_기다린다(t *testing.T) {
	for _, status := range []int{403, 404, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := newSending(t)
			s.queue(saving("막히는 사실", ""))
			s.only("막히는 사실", status, "<html>")
			for hour := 0; hour <= 26; hour += 2 {
				s.queue(saving(fmt.Sprintf("좋은 사실 %02d", hour), ""))
				if did := s.drain(); did.Sent != 1 {
					t.Fatalf("%d시간: %+v", hour, did)
				}
				s.now = s.now.Add(2 * time.Hour)
			}
			if got := s.list(); len(got) != 1 || got[0].State != StateWaiting {
				t.Fatalf("%+v", got)
			}
			s.ask(nil)
			if did := s.drain(); did.Sent != 1 {
				t.Errorf("%+v", did)
			}
		})
	}
}

// 서버가 그 줄에서 낸 오류만 하루를 센다. 그 줄이 서버에 닿지 못한 동안은 세지 않는다.
func TestDrain_닿지_못한_동안은_줄의_실패로_세지_않는다(t *testing.T) {
	for name, between := range map[string][2]any{"쓰기의 길이 없다": {404, "not found"}, "다른 주소의 서버다": {421, ""}} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			bad := s.queue(saving("나쁜 사실", ""))
			fails := func(status int, body string) {
				s.only("나쁜 사실", status, body)
				s.queue(saving(fmt.Sprintf("좋은 사실 %d", s.now.UnixMilli()), ""))
				s.drain()
				s.now = s.now.Add(2 * time.Hour)
			}
			fails(500, broken)
			fails(500, broken)
			for range 13 {
				fails(between[0].(int), between[1].(string))
			}
			fails(500, broken)
			fails(500, broken)
			if got := s.list(StateWaiting); !slices.ContainsFunc(got, func(q Queued) bool { return q.Seq == bad.Seq }) {
				t.Errorf("서버의 오류는 넉 번인데 거절했다: %+v", s.list(StateRefused))
			}
			for range 12 {
				fails(500, broken)
			}
			if got := s.list(StateRefused); len(got) != 1 || got[0].Seq != bad.Seq || got[0].Why != ErrLineFails.Error() {
				t.Errorf("하루 넘게 실패했는데 거절하지 않았다: %+v", got)
			}
		})
	}
}

// 앞의 웹 서버가 한 번 막은 줄에, 컴퓨터를 하루 넘게 끈 뒤 서버가 처음 오류를 낸다.
func TestDrain_막힌_적이_있는_줄도_서버의_첫_오류로는_거절하지_않는다(t *testing.T) {
	s := newSending(t)
	s.queue(saving("나쁜 사실", ""))
	for _, x := range []struct {
		status int
		body   string
	}{{404, "<html>"}, {500, broken}} {
		s.only("나쁜 사실", x.status, x.body)
		s.queue(saving(fmt.Sprintf("좋은 사실 %d", x.status), ""))
		if did := s.drain(); did.Sent != 1 || did.Refused != 0 {
			t.Errorf("%d: %+v", x.status, did)
		}
		s.now = s.now.Add(26 * time.Hour)
	}
}

// 서버가 통째로 고장 난 것은 줄의 탓이 아니다.
func TestDrain_48시간_고장_뒤에_모두_적힌다(t *testing.T) {
	s := newSending(t)
	first := s.queue(saving("사실 0", ""))
	s.only("사실 0", 500, broken) // 고장 나기 전에 이미 저만 실패하던 줄이 있다
	s.queue(saving("사실 1", ""))
	s.drain()
	if q := s.list(); len(q) != 1 || q[0].FailingSince == 0 {
		t.Fatalf("%+v", q)
	}
	s.says(500, "Content-Type: application/json", broken)
	want := []string{"사실 0", "사실 1"}
	for n := range 5 {
		want = append(want, fmt.Sprintf("고장 중의 사실 %d", n))
		s.queue(saving(want[len(want)-1], ""))
	}
	for hour := 0; hour <= 48; hour++ {
		s.got = nil
		s.drain()
		if len(s.got) > maxFaults || !s.away() {
			t.Fatalf("%d시간: %d번 나갔고 끊김 %v", hour, len(s.got), s.away())
		}
		s.now = s.now.Add(time.Hour)
	}
	if got := s.list(StateRefused); len(got) != 0 {
		t.Fatalf("고장 때문에 거절했다: %+v", got)
	}
	s.ask(nil)
	s.drain()
	if s.away() {
		t.Error("돌아왔는데 끊긴 것으로 남았다")
	}
	must(t, s.sync())
	s.once(want...)
	_ = first
}

// 쓰기만 안에서 실패하는 서버(디스크에 쓰지 못한다)도 받기에는 답한다. 혼자 기다리는 줄이 그 탓을 지지 않는다.
func TestDrain_쓰기만_고장_난_서버에서_혼자_기다리는_줄은_거절하지_않는다(t *testing.T) {
	s := newSending(t)
	s.queue(saving("혼자 기다리는 사실", ""))
	s.says(500, "Content-Type: application/json", broken)
	for range 14 {
		s.drain()
		s.received()
		s.now = s.now.Add(2 * time.Hour)
	}
	if got := s.list(); len(got) != 1 || got[0].State != StateWaiting || len(s.notices()) != 0 {
		t.Fatalf("%+v", got)
	}
	s.ask(nil)
	s.drain()
	s.once("혼자 기다리는 사실")
}

func TestSend_늘_늦게_답하는_서버에도_뒤에서_보내면_다_나간다(t *testing.T) {
	shortSend(t, 300*time.Millisecond, 10*time.Second)
	s := newSending(t)
	s.ask(func(http.ResponseWriter, *http.Request, cloudapi.WriteIn, func(http.ResponseWriter)) bool {
		time.Sleep(600 * time.Millisecond)
		return false
	})
	want := []string{"늦은 사실 0", "늦은 사실 1"}
	for _, title := range want {
		begin := time.Now()
		s.waits(saving(title, ""))
		if took := time.Since(begin); took > 2*time.Second {
			t.Errorf("도구가 %s 기다렸다", took)
		}
	}
	if did := s.drain(); did.Sent != 2 {
		t.Errorf("%+v", did)
	}
	must(t, s.sync())
	s.once(want...)
}

func TestSend_다른_프로세스가_보내는_중이면_정한_시간만_기다린다(t *testing.T) {
	shortSend(t, 200*time.Millisecond, time.Second)
	s := newSending(t)
	if _, err := s.d.sending(0, func() error {
		s.waits(saving("기다린 사실", ""))
		if _, err := s.d.Drain(t.Context(), 0); !errors.Is(err, ErrBusy) {
			t.Errorf("%v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(s.got) != 0 {
		t.Error("잠금 없이 보냈다")
	}
	s.drain()
	s.once("기다린 사실")
}

func TestDrain_첫_받기가_도는_동안에도_보낸다(t *testing.T) {
	s := newSending(t)
	unlock, err := s.d.lock(0) // 받기의 잠금
	must(t, err)
	if _, err := s.write(saving("받는 사이의 사실", "")); err != nil {
		t.Error(err)
	}
	unlock()
	s.once("받는 사이의 사실")
}

func TestDrain_다른_연결의_줄은_보내지_않는다(t *testing.T) {
	s := newSending(t)
	q := s.queue(saving("앞 계정의 사실", ""))
	other, err := s.accounts.AddUser("지우")
	must(t, err)
	code, _, err := s.accounts.NewCode(other.ID)
	must(t, err)
	out, err := Client{URL: s.http.URL}.Connect(context.Background(), code, "노트북", "")
	must(t, err)
	// 연결을 바꾸는 명령은 보내지 않은 줄이 있으면 거절한다. 그래도 앞 연결의 줄이 남았을 때를 본다.
	must(t, s.d.writeJSON(s.d.account(), Account{URL: s.http.URL, Token: out.Token, Device: out.Device, Name: "노트북"}))
	if did, err := s.d.Drain(t.Context(), 0); err != nil || did.Sent != 0 {
		t.Errorf("%+v %v", did, err)
	}
	if s.d.ToSend(time.Now()) {
		t.Error("남의 줄을 보내겠다고 한다")
	}
	// 고른 뒤에 연결이 바뀌어도 보내지 않는다
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	if how, why, err := s.sender().send(t.Context(), w, q, nil); how != halt || !errors.Is(why, ErrUnauthorized) || err != nil {
		t.Errorf("%v %v %v", how, why, err)
	}
	if len(s.got) != 0 {
		t.Errorf("%d번 나갔다", len(s.got))
	}
	if got := s.list(); len(got) != 1 || got[0].State != StateWaiting || got[0].TriedAt != 0 {
		t.Errorf("%+v", got)
	}
}

// 사본에 아직 없는 것을 목록에서 지우면 방금 저장한 기억이 사라졌다 나타난다.
func TestSend_사본이_닿지_못한_쓰기는_받을_때까지_목록에_둔다(t *testing.T) {
	s := newSending(t)
	s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) {
		out.Changes = &memory.Changes{Epoch: "e-new", More: true}
	})
	unlock, err := s.d.lock(0) // 처음부터 다시 받는 중이다
	must(t, err)
	out, err := s.write(saving("받는 사이의 사실", ""))
	if err != nil || out.Memory.ID == "" {
		t.Errorf("%+v %v", out, err)
	}
	if got := s.list(); len(got) != 1 || got[0].State != StateSent || has(t, s.d, out.Memory.ID) {
		t.Errorf("%+v", got)
	}
	unlock()
	must(t, s.sync())
	s.once("받는 사이의 사실")
	// 받을 수 있으면 바로 받아 보이게 한다
	out, err = s.write(saving("또 하나", ""))
	if err != nil || !has(t, s.d, out.Memory.ID) || len(s.list()) != 0 {
		t.Errorf("%v %+v", err, s.list())
	}
}

func TestSend_자리를_모르는_답은_다시_보내_알아낸다(t *testing.T) {
	s := newSending(t)
	s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) { out.Through, out.Changes = memory.Position{}, nil })
	if out, err := s.write(saving("자리를 모르는 사실", "")); err != nil || out.Memory.ID == "" {
		t.Errorf("%+v %v", out, err)
	}
	if got := s.list(); len(got) != 1 || got[0].State != StateWaiting {
		t.Errorf("%+v", got)
	}
	s.ask(nil)
	s.drain()
	must(t, s.sync())
	s.once("자리를 모르는 사실")
}

// 사본에 아직 없는 남의 글은 본 적이 없는 글이다. 새 글이 현재값이 되어도 표시를 남기고, 이력에서 읽을 수 있다.
func TestSend_그새_바뀐_기억을_고치면_남의_글에_표시를_남긴다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("함께 고치는 사실", ""))
	must(t, err)
	st, err := memory.Open(s.server())
	must(t, err)
	body := "남의 글"
	if _, err := st.Update(memory.UpdateInput{ID: was.Memory.ID, Body: &body}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if out, err := s.write(rewriting(was.Memory.ID, "내 글")); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	s.once("함께 고치는 사실")
	if m, splits := s.there(was.Memory.ID); m.Body != "내 글" || splits != 1 {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
	if _, err := s.write(rewriting(was.Memory.ID, "다시 쓴 글")); err != nil {
		t.Errorf("그 뒤의 고침: %v", err)
	}
}

// 읽은 버전은 이 컴퓨터의 번호와 견준다. 늦게 닿은 고침이 그새 오른 서버의 번호 때문에 거절되지 않는다.
func TestSend_읽은_버전은_이_컴퓨터가_견주고_보내지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("버전이 있는 사실", ""))
	must(t, err)
	s.got, s.text = nil, nil
	edit := func(body string, version int) mcpserver.Sending {
		return mcpserver.Sending{Name: "memory_update", Args: mcpserver.UpdateIn{ID: was.Memory.ID, Body: &body, ExpectedVersion: version}}
	}
	if _, err := s.write(edit("어긋난 글", was.Memory.Version+1)); !errors.Is(err, memory.ErrVersionConflict) {
		t.Errorf("%v", err)
	}
	if len(s.got) != 0 || len(s.list()) != 0 {
		t.Errorf("어긋났는데 보냈다: %v %+v", s.got, s.list())
	}
	s.says(502, "", "")
	s.waits(edit("끊긴 동안의 글", was.Memory.Version))
	// 그새 서버의 번호가 올랐지만 글은 이 컴퓨터가 본 그대로다
	st, err := memory.Open(s.server())
	must(t, err)
	for _, body := range []string{"남의 글", was.Memory.Body} {
		if _, err := st.Update(memory.UpdateInput{ID: was.Memory.ID, Body: &body}); err != nil {
			t.Fatal(err)
		}
	}
	s.ask(nil)
	if did := s.drain(); did.Sent != 1 {
		t.Errorf("%+v %+v", did, s.list())
	}
	if m, err := st.Get(was.Memory.ID); err != nil || m.Body != "끊긴 동안의 글" {
		t.Errorf("%q %v", m.Body, err)
	}
	st.Close()
	for _, b := range s.text {
		if strings.Contains(b, "expectedVersion") {
			t.Errorf("버전을 보냈다: %s", b)
		}
	}
}

func TestSend_한_번에_되돌리는_것이_너무_많으면_목록에_넣지_않고_까닭을_준다(t *testing.T) {
	s := newSending(t)
	st, err := memory.Open(s.server())
	must(t, err)
	long := strings.Repeat("긴 글이다 ", 2000)
	for n := range 60 {
		if _, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: fmt.Sprintf("긴 사실 %d", n), Body: long, Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceWork}, Who: memory.Who{Session: "s-1"}}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	must(t, s.sync())
	if _, err := s.write(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Session: "s-1"}}); !errors.Is(err, ErrRevertTooBig) {
		t.Errorf("%v", err)
	}
	if len(s.got) != 0 || len(s.list()) != 0 {
		t.Errorf("%v %+v", s.got, s.list())
	}
	// 재지 못한 것을 서버가 돌려보내도 같은 까닭이다
	s.says(413, "Content-Type: application/json", `{"code":"too-large"}`)
	was := titles(t, s.d.DB())
	r, _, err := memory.OpenRead(s.d.DB())
	must(t, err)
	lines, err := r.Ledger(memory.LedgerFilter{})
	must(t, err)
	r.Close()
	if _, err := s.write(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: lines[0].ID}}); !errors.Is(err, ErrRevertTooBig) || len(s.list()) != 0 {
		t.Errorf("%v %+v (기억 %d개)", err, s.list(), len(was))
	}
}

func TestSend_보낼_줄은_다루는_기억과_주인을_적는다(t *testing.T) {
	s := newSending(t)
	with := func(title, topic string, supersedes ...string) mcpserver.Sending {
		in := saving(title, "")
		args := in.Args.(mcpserver.SaveIn)
		args.Topic, args.Supersedes = topic, supersedes
		in.Args = args
		in.Save.Topic, in.Save.Supersedes = topic, supersedes
		return in
	}
	seat, err := s.write(with("자리의 사실", "자리"))
	must(t, err)
	old, err := s.write(with("옛 사실", ""))
	must(t, err)
	free, err := s.write(with("다른 사실", ""))
	must(t, err)
	left, err := s.write(with("자리를 내준 사실", "둘째 자리"))
	must(t, err)
	took, err := s.write(with("자리를 얻은 사실", "둘째 자리"))
	must(t, err)
	check := func(name string, q Queued, subject string, seen []string, touches ...string) {
		t.Helper()
		var got []string
		for id, b := range q.Seen {
			got = append(got, id)
			if b.At == 0 {
				t.Errorf("%s: 서버의 때가 없다", name)
			}
		}
		slices.Sort(got)
		slices.Sort(seen)
		if q.Subject != subject || !slices.Equal(got, seen) {
			t.Errorf("%s: 주인 %s 본 것 %v, 바랐던 것 %s %v", name, q.Subject, got, subject, seen)
		}
		for _, id := range append(touches, q.Op) {
			if !slices.Contains(q.Touches, id) {
				t.Errorf("%s: %s를 다룬다고 적지 않았다: %v", name, id, q.Touches)
			}
		}
	}
	q := s.queue(with("새 사실", "자리", old.Memory.ID))
	check("대체하는 저장", q, q.Memory, []string{seat.Memory.ID, old.Memory.ID}, q.Memory, seat.Memory.ID, old.Memory.ID)
	q = s.queue(with("다른 사실", ""))
	check("합쳐지는 저장", q, free.Memory.ID, []string{free.Memory.ID}, free.Memory.ID, q.Memory)
	q = s.queue(rewriting(free.Memory.ID, "글"))
	check("고침", q, free.Memory.ID, []string{free.Memory.ID}, free.Memory.ID)
	if q.Memory != "" {
		t.Errorf("고침에 새 기억의 id가 있다: %s", q.Memory)
	}
	q = s.queue(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: free.ChangeID}})
	check("되돌리기", q, "", []string{free.Memory.ID}, free.Memory.ID, free.ChangeID)
	q = s.queue(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: left.ChangeID}})
	check("자리에 다른 기억이 있는 되돌리기", q, "", []string{left.Memory.ID, took.Memory.ID}, left.Memory.ID, took.Memory.ID, left.ChangeID)
	q = s.queue(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Session: "s-none"}})
	if check("세션 되돌리기", q, "", nil); !slices.Equal(q.Touches, []string{q.Op}) {
		t.Errorf("무엇을 되돌리는지 모르는데 다룬다고 적었다: %v", q.Touches)
	}
}

func TestSend_남은_sent_json은_지운다(t *testing.T) {
	s := newSending(t)
	must(t, os.WriteFile(s.d.oldSent(), []byte("{}"), 0o600))
	must(t, s.sync())
	if exists(s.d.oldSent()) {
		t.Error("남았다")
	}
}

func TestDrain_훅은_보낼_것이_있으면_받는_간격과_상관없이_부른다(t *testing.T) {
	s := newSending(t)
	now := time.Now()
	if s.d.Due(now) || s.d.ToSend(now) {
		t.Fatal("보낼 것도 받을 것도 없다")
	}
	s.queue(saving("기다리는 사실", ""))
	if !s.d.Due(now) {
		t.Error("보낼 것이 있는데 부르지 않는다")
	}
	s.says(500, "", "")
	s.now = now
	s.drain()
	if s.d.Due(now.Add(time.Second)) || !s.d.Due(now.Add(resendAfter()+time.Second)) {
		t.Error("방금 실패한 것을 바로 또 부르거나, 1분이 지나도 부르지 않는다")
	}
}

func TestSend_1분_고루틴은_목록이_비면_끝나고_닫으면_남지_않는다(t *testing.T) {
	was := resendEvery
	resendEvery = 20 * time.Millisecond
	t.Cleanup(func() { resendEvery = was })
	s := newSending(t)
	idle := func(r *Resender) bool {
		for range 500 {
			r.mu.Lock()
			on := r.running
			r.mu.Unlock()
			if !on {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	r := s.d.NewResender()
	r.Wake()
	if !idle(r) || exists(s.d.WaitingDB()) {
		t.Error("보낼 것이 없는데 남았다")
	}
	var tries atomic.Int32
	s.ask(func(w http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if tries.Add(1) > 3 {
			return false
		}
		w.WriteHeader(502)
		return true
	})
	s.queue(saving("기다리는 사실", ""))
	for range 5 {
		r.Wake() // 여러 번 깨워도 하나다
	}
	if !idle(r) {
		t.Error("다 보냈는데 남았다")
	}
	s.once("기다리는 사실")

	// 답을 기다리는 중에 닫으면 바로 끝나고, 줄은 남는다
	begun := make(chan struct{}, 1)
	s.ask(func(_ http.ResponseWriter, r *http.Request, _ cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		begun <- struct{}{}
		<-r.Context().Done()
		return true
	})
	s.queue(saving("닫을 때의 사실", ""))
	r.Wake()
	<-begun
	begin := time.Now()
	r.Close()
	if took := time.Since(begin); took > 5*time.Second || r.running {
		t.Errorf("닫는 데 %s, 아직 도나 %v", took, r.running)
	}
	if got := s.list(StateWaiting); len(got) != 1 || s.away() {
		t.Errorf("%+v, 끊김 %v", got, s.away())
	}
	before := runtime.NumGoroutine()
	r.Wake()
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("닫은 뒤에 다시 떴다: %d, %d", before, after)
	}
}

func TestDrain_완전히_지운_기억의_알림에는_id만_있다(t *testing.T) {
	s := newSending(t)
	s.changing(func(in cloudapi.WriteIn, out *cloudapi.WriteOut) {
		out.Notes = []memory.LateNote{{Kind: "x", Memory: in.Memory}}
	})
	q := s.queue(saving("알림이 있는 사실", ""))
	s.drain()
	if got := s.notices(); len(got) != 1 || got[0].Kind != "x" || string(got[0].Args) != `{"memory":"`+q.Memory+`"}` {
		t.Errorf("%+v", got)
	}
}

// 줄의 답에 있는 것이 다른 계정의 사본에 들어가지 않는다.
func TestSend_다른_원본의_답은_사본에_넣지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	d := Dir(t.TempDir())
	if err := d.apply(&memory.Changes{Epoch: "e-1", Next: 3}); err == nil || exists(d.DB()) {
		t.Errorf("빈 사본에 넣었다: %v", err)
	}
}

// 보내는 사이에 목록을 적지 못하거나 다른 프로세스가 줄을 치워도, 오류라고 답한 쓰기는 서버에 적히지 않는다: 오류로 들은 쪽은 같은 것을 다시
// 쓴다. break는 서버가 답하기 직전에 목록에 하는 일이다.
func TestWrite_목록의_오류를_부른_쪽의_실패로_답하지_않는다(t *testing.T) {
	aborts := func(when string) string {
		return `CREATE TRIGGER broken BEFORE ` + when + ` BEGIN SELECT RAISE(ABORT, 'no'); END`
	}
	for name, x := range map[string]struct {
		breaks string // 첫 요청에 하는 일
		before bool   // 같은 기억을 고치는 앞줄이 기다린다
		answer string // 비면 서버의 답 그대로다
		unsent bool
	}{
		"앞줄을 다른 프로세스가 치웠다":  {breaks: `DELETE FROM writes WHERE seq=(SELECT min(seq) FROM writes WHERE state='waiting')`, before: true, answer: broken},
		"앞줄의 결과를 적지 못했다":    {breaks: aborts(`UPDATE OF tries ON writes`), before: true, answer: broken, unsent: true},
		"제 답을 받고 적지 못했다":    {breaks: aborts(`UPDATE OF state ON writes`)},
		"거절을 듣고 줄을 지우지 못했다": {breaks: aborts(`DELETE ON writes`), answer: noRoom, unsent: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			was, err := s.write(saving("기억", "처음"))
			must(t, err)
			if x.before {
				s.queue(rewriting(was.Memory.ID, "앞의 글"))
			}
			exec := func(stmt string) {
				w, err := s.d.OpenWaiting()
				must(t, err)
				_, err = w.db.Exec(stmt)
				must(t, errors.Join(err, w.Close()))
			}
			var once sync.Once
			s.ask(func(w http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
				first := false
				once.Do(func() { first = true; exec(x.breaks) })
				if !first || x.answer == "" {
					return false
				}
				w.Header().Set("Content-Type", "application/json")
				if x.answer == broken {
					w.WriteHeader(500)
				}
				_, _ = io.WriteString(w, x.answer)
				return true
			})
			out, err := s.write(rewriting(was.Memory.ID, "내 글"))
			if err != nil || (out.Unsent != "") != x.unsent {
				t.Fatalf("%q %v", out.Unsent, err)
			}
			exec(`DROP TRIGGER IF EXISTS broken`)
			s.ask(nil)
			s.later()
			s.drain()
			must(t, s.sync())
			if m := s.serverMemory(was.Memory.ID); m.Body != "내 글" || len(s.list()) != 0 {
				t.Errorf("%q, 남은 줄 %+v", m.Body, s.list())
			}
		})
	}
}

// 다른 프로세스가 대신 보낸 쓰기의 답을 얻고, 읽어 갔다고 적지 못한 것이다.
func TestWrite_다른_프로세스가_받아_둔_답은_목록에_적지_못해도_그대로_준다(t *testing.T) {
	s := newSending(t)
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopAdded {
			s.drain()
			w, err := s.d.OpenWaiting()
			must(t, err)
			_, err = w.db.Exec(`CREATE TRIGGER broken BEFORE UPDATE ON writes BEGIN SELECT RAISE(ABORT, 'no'); END;
				CREATE TRIGGER broken2 BEFORE DELETE ON writes BEGIN SELECT RAISE(ABORT, 'no'); END`)
			must(t, errors.Join(err, w.Close()))
		}
	}
	raw, err := x.write(s.a, saving("내 사실", ""))
	if err != nil || !strings.Contains(string(raw), "내 사실") || strings.Contains(string(raw), `"unsent"`) {
		t.Errorf("%s %v", raw, err)
	}
	s.once("내 사실")
}
