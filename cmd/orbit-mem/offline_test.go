package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// waysOut are the ways a server goes out of reach.
var waysOut = []string{"연결 거절", "답 없음", "302", "HTML 200", "404", "503", "답을 읽는 중 끊김"}

// cut takes the whole server away in one of waysOut. asked counts the requests that still come, and back gives the server back
// at the same address.
func (c *testCloud) cut(t *testing.T, how string) (asked *atomic.Int32, back func()) {
	t.Helper()
	testtier.Heavy(t, "localhost 서버")
	serve := c.http.Config.Handler
	asked = new(atomic.Int32)
	page := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "<html><body>점검 중입니다</body></html>")
		}
	}
	var answer http.HandlerFunc
	switch how {
	case "연결 거절":
		addr := c.http.Listener.Addr().String()
		c.http.Close()
		return asked, func() {
			l, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			next := httptest.NewUnstartedServer(serve)
			next.Listener.Close()
			next.Listener = l
			next.Start()
			t.Cleanup(next.Close)
			c.http = next
		}
	case "답 없음":
		answer = func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}
	case "302":
		answer = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) }
	case "HTML 200":
		answer = page(http.StatusOK)
	case "404":
		answer = page(http.StatusNotFound)
	case "503":
		answer = page(http.StatusServiceUnavailable)
	case "답을 읽는 중 끊김": // 서버는 했다
		answer = func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			serve.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.Header().Set("Content-Length", strconv.Itoa(rec.Body.Len()))
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes()[:rec.Body.Len()/2])
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
	default:
		t.Fatalf("모르는 끊김 %q", how)
	}
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		answer(w, r)
	})
	return asked, func() { c.http.Config.Handler = serve }
}

// road is one way an AI calls the tools.
type road func(name string, in, out any) error

func (r road) Save(in mcpserver.SaveIn) (out mcpserver.SaveOut, err error) {
	return out, r("memory_save", in, &out)
}

func (r road) Update(in mcpserver.UpdateIn) (out mcpserver.MemoryOut, err error) {
	return out, r("memory_update", in, &out)
}

func (r road) Revert(in mcpserver.RevertIn) (out mcpserver.RevertOut, err error) {
	return out, r("memory_revert", in, &out)
}

func (r road) Find(in mcpserver.FindIn) (out mcpserver.FindOut, err error) {
	return out, r("memory_find", in, &out)
}

func (r road) Get(in mcpserver.GetIn) (out mcpserver.GetOut, err error) {
	return out, r("memory_get", in, &out)
}

// roads are the command and the MCP server, for a session.
var roads = map[string]func(t *testing.T, session string) road{
	"명령": func(t *testing.T, session string) road {
		return func(name string, in, out any) error {
			t.Helper()
			testtier.Heavy(t, "SQLite")
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			said, _, code := run(t, string(b), "tool", name, "--host", "claude", "--session", session)
			if code != 0 {
				var failed struct{ Error string }
				if err := json.Unmarshal([]byte(said), &failed); err != nil || failed.Error == "" {
					t.Fatalf("%s: 종료 %d, %s", name, code, said)
				}
				return errors.New(failed.Error)
			}
			return json.Unmarshal([]byte(said), out)
		}
	},
	"MCP": func(t *testing.T, session string) road {
		testtier.Heavy(t, "SQLite")
		o := mcpOptions(sessionProject(), memory.ActorAI, nil)
		o.Session = session
		cs := mcpOver(t, seed(t), o)
		return func(name string, in, out any) error {
			t.Helper()
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: in})
			if err != nil {
				return err
			}
			if res.IsError {
				var text []string
				for _, c := range res.Content {
					if c, ok := c.(*mcp.TextContent); ok {
						text = append(text, c.Text)
					}
				}
				return errors.New(strings.Join(text, "\n"))
			}
			b, err := json.Marshal(res.StructuredContent)
			if err != nil {
				return err
			}
			return json.Unmarshal(b, out)
		}
	},
}

// eachRoad runs do as a subtest for each road.
func eachRoad(t *testing.T, do func(t *testing.T, open func(t *testing.T, session string) road)) {
	t.Helper()
	for name, open := range roads {
		t.Run(name, func(t *testing.T) { do(t, open) })
	}
}

// soon fails when do takes longer than a tool may.
func soon(t *testing.T, what string, do func()) {
	t.Helper()
	begin := time.Now()
	do()
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("%s에 %s 걸렸다", what, took)
	}
}

// 서버가 어떻게 끊기든 저장하고 고친 것은 바로 되고, 새 세션이 찾고 읽고 회상하고, 이어지면 한 번씩 적힌다.
func TestOffline_어떻게_끊겨도_저장하고_찾고_이어지면_한_번씩_적힌다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	eachRoad(t, func(t *testing.T, open func(*testing.T, string) road) {
		for _, how := range waysOut {
			t.Run(how, func(t *testing.T) {
				c, _ := connectedHome(t)
				runOK(t, "", "cloud", "add")
				tl := open(t, "s-1")
				was, err := tl.Save(cloudWork("있던 사실"))
				if err != nil {
					t.Fatal(err)
				}
				waits := func(what, unsent string, err error) {
					t.Helper()
					if err != nil || !strings.Contains(unsent, "other computers do not see it") {
						t.Fatalf("%s: %q %v", what, unsent, err)
					}
				}
				asked, back := c.cut(t, how)
				var first, second mcpserver.SaveOut
				soon(t, "첫 저장", func() { first, err = tl.Save(cloudWork("우산 꽂이는 현관 왼쪽에 둔다")) })
				waits("첫 저장", first.Unsent, err)
				if first.Memory.ID == "" || !first.Saved || first.ChangeID == "" {
					t.Errorf("%+v", first)
				}
				// 끊긴 것을 안 뒤 1분 동안은 묻지 않는다
				asked.Store(0)
				soon(t, "둘째 저장", func() { second, err = tl.Save(cloudWork("화분은 창가에 둔다")) })
				waits("둘째 저장", second.Unsent, err)
				soon(t, "고침", func() {
					body := "끊긴 동안 고친 글"
					out, err := tl.Update(mcpserver.UpdateIn{ID: was.Memory.ID, Body: &body})
					waits("고침", out.Unsent, err)
				})
				soon(t, "없는 id 읽기", func() {
					if got, err := tl.Get(mcpserver.GetIn{IDs: []string{"m-000000000000"}}); err == nil && len(got.Items) != 0 {
						t.Errorf("%+v", got)
					}
				})
				soon(t, "없는 id 고침", func() {
					body := "글"
					if out, err := tl.Update(mcpserver.UpdateIn{ID: "m-000000000000", Body: &body}); err == nil {
						t.Errorf("%+v", out)
					}
				})
				// 새 세션
				other := open(t, "s-2")
				found, err := other.Find(mcpserver.FindIn{Query: "우산 꽂이"})
				if err != nil || len(found.Items) == 0 || found.Items[0].ID != first.Memory.ID || !found.Items[0].Unsent {
					t.Errorf("찾기: %+v %v", found, err)
				}
				got, err := other.Get(mcpserver.GetIn{IDs: []string{first.Memory.ID, was.Memory.ID}})
				if err != nil || len(got.Items) != 2 || !got.Items[0].Unsent || !got.Items[1].Unsent || got.Items[1].Body != "끊긴 동안 고친 글" {
					t.Errorf("읽기: %+v %v", got, err)
				}
				hookOf(t, "s-2", "session-start", "")
				if out := hookOf(t, "s-2", "prompt", "우산 꽂이는 어디에 두지?"); !strings.Contains(out, first.Memory.ID) {
					t.Errorf("요청 회상: %q", out)
				}
				if n := asked.Load(); n != 0 {
					t.Errorf("끊긴 것을 아는데 %d번 물었다", n)
				}
				back()
				minuteLater(t)
				runOK(t, "", "cloud", "sync")
				runOK(t, "", "cloud", "sync")
				if left := listLines(t); len(left) != 0 {
					t.Errorf("목록에 남았다: %+v", left)
				}
				there := map[string]string{}
				for _, m := range c.memories(t) {
					there[m.ID] = m.Title + "|" + m.Body
				}
				if len(there) != 3 || there[was.Memory.ID] != "있던 사실|끊긴 동안 고친 글" ||
					!strings.HasPrefix(there[first.Memory.ID], "우산 꽂이는") || !strings.HasPrefix(there[second.Memory.ID], "화분은") {
					t.Errorf("서버의 기억 %v", there)
				}
				if got, err := other.Get(mcpserver.GetIn{IDs: []string{first.Memory.ID}}); err != nil || len(got.Items) != 1 || got.Items[0].Unsent {
					t.Errorf("보낸 뒤 읽기: %+v %v", got, err)
				}
			})
		}
	})
}

// 끊긴 동안의 모든 쓰기는 이 컴퓨터에 저장할 때와 같은 결과이고, 보낸 뒤 서버의 것도 id까지 같다. 답을 잃고 다시 보내도 같다.
func TestOffline_모든_쓰기가_미리_본_대로_서버에_적힌다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	steps := everyWrite()
	connectedHome(t)
	local := newWorld(roads["명령"](t, "s-1"))
	var want []string
	for _, step := range steps {
		want = append(want, local.take(t, openAt(paths().DB()), step))
	}
	same := func(t *testing.T, i int, got string) {
		t.Helper()
		if got != want[i] {
			t.Errorf("이 컴퓨터에 저장할 때와 다르다\n바랐던 것: %s\n실제: %s", want[i], got)
		}
	}
	after := func(t *testing.T, w *world, path string) string { // 마지막 단계 뒤의 모습
		return whatIs(t, openAt(path), steps[len(steps)-1].name, nil, w.names())
	}
	eachRoad(t, func(t *testing.T, open func(*testing.T, string) road) {
		t.Run("끊긴 채", func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add", "--all")
			w := newWorld(open(t, "s-1"))
			_, back := c.cut(t, "연결 거절")
			for i, step := range steps {
				same(t, i, w.take(t, cloudDir().OpenView, step))
			}
			back()
			minuteLater(t)
			runOK(t, "", "cloud", "sync")
			if left := listLines(t); len(left) != 0 {
				t.Errorf("목록에 남았다: %+v", left)
			}
			for _, path := range []string{c.db, cloudDir().DB()} {
				same(t, len(steps)-1, after(t, w, path))
			}
		})
		t.Run("답을 잃고 다시", func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add", "--all")
			w := newWorld(open(t, "s-1"))
			for i, step := range steps {
				c.mu.Lock()
				c.lose = 1
				c.mu.Unlock()
				ch, err := step.do(w)
				w.ch[step.name] = ch
				c.mu.Lock()
				c.lose = 0
				c.mu.Unlock()
				minuteLater(t)
				runOK(t, "", "cloud", "sync")
				same(t, i, whatIs(t, openAt(cloudDir().DB()), step.name, err, w.names()))
			}
			if left := listLines(t); len(left) != 0 {
				t.Errorf("목록에 남았다: %+v", left)
			}
			same(t, len(steps)-1, after(t, w, c.db))
		})
	})
}

// 끊긴 동안에도 보낸 뒤에도, 이 세션이 저장하고 고친 것을 이 세션에 바뀌었다고 하지 않는다.
func TestOffline_이_세션이_쓴_것을_다른_세션이_바꿨다고_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	eachRoad(t, func(t *testing.T, open func(*testing.T, string) road) {
		c, _ := connectedHome(t)
		runOK(t, "", "cloud", "add", "--all")
		tl := open(t, "s-1")
		seen, err := tl.Save(userRule("배포 시각은 오전으로 한다", false))
		if err != nil {
			t.Fatal(err)
		}
		core, err := tl.Save(userRule("답은 존댓말로 한다", true))
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range []string{"s-1", "s-2"} {
			hookOf(t, session, "session-start", "")
			if out := hookOf(t, session, "prompt", "배포 시각이 언제지?"); !strings.Contains(out, seen.Memory.ID) {
				t.Fatalf("회상: %q", out)
			}
		}
		_, back := c.cut(t, "503")
		if _, err := tl.Save(userRule("보고는 한글로 쓴다", true)); err != nil {
			t.Fatal(err)
		}
		for id, body := range map[string]string{seen.Memory.ID: "오후로 바꾼 글", core.Memory.ID: "늘 존댓말로 쓴다"} {
			if _, err := tl.Update(mcpserver.UpdateIn{ID: id, Body: &body}); err != nil {
				t.Fatal(err)
			}
		}
		quiet := func(when string) {
			t.Helper()
			if out := hookOf(t, "s-1", "prompt", "오늘 점심 뭐 먹지"); out != "" {
				t.Errorf("%s 쓴 세션에: %s", when, out)
			}
		}
		quiet("끊긴 동안")
		quiet("끊긴 동안 다시")
		back()
		minuteLater(t)
		runOK(t, "", "cloud", "sync")
		quiet("보낸 뒤")
		quiet("보낸 뒤 다시")
		if out := hookOf(t, "s-2", "prompt", "오늘 점심 뭐 먹지"); !strings.Contains(out, "답은 존댓말로 한다") {
			t.Errorf("다른 세션은 바뀐 핵심을 듣지 못했다: %q", out)
		}
	})
}

// 「3일 뒤」는 쓴 날을 기준으로 한 날짜로 보내고, 답과 서버의 글이 같다.
func TestOffline_상대_날짜는_쓴_날을_기준으로_적힌다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	eachRoad(t, func(t *testing.T, open func(*testing.T, string) road) {
		c, _ := connectedHome(t)
		runOK(t, "", "cloud", "add")
		tl := open(t, "s-1")
		_, back := c.cut(t, "503")
		in := cloudWork("출시 회의")
		in.Body = "내일 회의에서 정한다"
		day := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
		saved, err := tl.Save(in)
		if err != nil || !strings.Contains(saved.Memory.Body, day) || strings.Contains(saved.Memory.Body, "내일") {
			t.Fatalf("%+v %v", saved, err)
		}
		body := "3일 뒤에 다시 정한다"
		in3 := time.Now().AddDate(0, 0, 3).Format("2006-01-02")
		edited, err := tl.Update(mcpserver.UpdateIn{ID: saved.Memory.ID, Body: &body})
		if err != nil || !strings.Contains(edited.Memory.Body, in3) || strings.Contains(edited.Memory.Body, "3일 뒤") {
			t.Fatalf("%+v %v", edited, err)
		}
		for _, q := range listLines(t) {
			if text := string(q.Request); strings.Contains(text, "3일 뒤") || strings.Contains(text, "내일") {
				t.Errorf("보낼 글에 상대 날짜가 있다: %s", text)
			}
		}
		back()
		minuteLater(t)
		runOK(t, "", "cloud", "sync")
		if ms := c.memories(t); len(ms) != 1 || ms[0].Body != edited.Memory.Body {
			t.Errorf("서버의 기억 %+v", ms)
		}
	})
}

// 읽는 명령도 아직 보내지 않은 것을 함께 본다.
func TestOffline_읽는_명령에도_보내지_않은_것이_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버, git")
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl := roads["명령"](t, "s-1")
	c.cut(t, "503")
	made, err := tl.Save(cloudWork("우산 꽂이는 현관 왼쪽에 둔다"))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"search", "우산 꽂이"}, {"show", made.Memory.ID}, {"history", made.Memory.ID}} {
		if out := runOK(t, "", args...); !strings.Contains(out, made.Memory.ID) {
			t.Errorf("%v: %s", args, out)
		}
	}
	for _, name := range []string{"waiting.db"} {
		if info, err := os.Stat(filepath.Join(string(cloudDir()), name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
}
