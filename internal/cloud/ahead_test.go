package cloud

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
)

// beside is another computer of the same person. What it writes passes the front of s too.
func (s *sending) beside(name string) *sending {
	s.t.Helper()
	o := &sending{cloudServer: s.cloudServer, t: s.t, d: s.device(name), now: s.now}
	var err error
	o.a, _, err = o.d.Account()
	must(s.t, err)
	must(s.t, o.sync())
	return o
}

// off takes the server away from the writes, and on gives it back a while later, with nothing sent yet. The clock stays: the
// server's does.
func (s *sending) off() { s.says(502, "", "bad gateway") }
func (s *sending) on() {
	s.t.Helper()
	s.ask(nil)
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	must(s.t, w.SetMeta(MetaAway, ""))
}

// lost are the bodies that open marks say were written over, of every memory of the server.
func (s *sending) lost() (out []string) {
	s.t.Helper()
	st, _, err := memory.OpenRead(s.server())
	must(s.t, err)
	defer st.Close()
	all, err := st.OpenSplits(nil)
	must(s.t, err)
	for _, splits := range all {
		for _, split := range splits {
			out = append(out, split.Lost.Body)
		}
	}
	slices.Sort(out)
	return out
}

// done sends and receives, after which the list is empty and what is read is the server's.
func (s *sending) done() {
	s.t.Helper()
	if did := s.drain(); did.Away != nil {
		s.t.Errorf("%+v", did)
	}
	must(s.t, s.sync())
	if got := s.list(); len(got) != 0 {
		s.t.Errorf("목록에 남았다: %+v", got)
	}
	if n := s.notices(); len(n) != 0 {
		s.t.Errorf("알림 %+v", n)
	}
	if left := s.d.aheadFiles(); len(left) != 0 {
		s.t.Errorf("다 보냈는데 미리 본 파일이 남았다: %q", left)
	}
}

// here is a memory as this computer reads it.
func (s *sending) here(id string) memory.Memory {
	s.t.Helper()
	st, _, err := s.d.OpenView()
	must(s.t, err)
	defer st.Close()
	m, err := st.Get(id)
	must(s.t, err)
	return m
}

func updating(in mcpserver.UpdateIn) mcpserver.Sending {
	return mcpserver.Sending{Name: "memory_update", Args: in}
}

// ruling is a save of a rule on a topic, titled apart from the others.
func ruling(topic, body string) mcpserver.Sending {
	said := memory.Source{Kind: memory.SourceQuote, Excerpt: body}
	return mcpserver.Sending{Name: "memory_save", ArgsHash: body,
		Args: mcpserver.SaveIn{Kind: memory.KindRule, Title: "규칙 " + body, Body: body, Topic: topic, AppliesTo: "user", Source: mcpserver.SourceIn{Kind: said.Kind, Excerpt: body}},
		Save: &memory.SaveInput{Kind: memory.KindRule, Title: "규칙 " + body, Body: body, Topic: topic, Scope: memory.ScopeGlobal, Source: said}}
}

// narrow has a save of a rule apply to one product only.
func narrow(in mcpserver.Sending) mcpserver.Sending {
	args := in.Args.(mcpserver.SaveIn)
	args.AppliesTo = "product:shop"
	in.Args, in.Save.Scope = args, "product:shop"
	return in
}

func inSession(session string, in mcpserver.Sending) mcpserver.Sending {
	in.Session = session
	return in
}

func TestOffline_같은_기억을_두_번_고치고_이으면_둘_다_적용된다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "새 본문"))
	second := s.waits(updating(mcpserver.UpdateIn{ID: was.Memory.ID, Tags: &[]string{"꼬리표"}}))
	if m := s.here(was.Memory.ID); m.Body != "새 본문" || !slices.Equal(m.Tags, []string{"꼬리표"}) || m.Version != second.Memory.Version {
		t.Errorf("이 컴퓨터에서 읽은 것: %+v", m)
	}
	s.on()
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "새 본문" || !slices.Equal(m.Tags, []string{"꼬리표"}) || splits != 0 {
		t.Errorf("%+v, 갈라짐 %d", m, splits)
	}
	if out, err := s.write(rewriting(was.Memory.ID, "이어진 뒤")); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
}

// 결과를 적지 않던 때의 코드가 남긴 줄이다.
func TestOffline_결과를_적지_않은_줄도_풀리고_다음_쓰기가_된다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.queue(rewriting(was.Memory.ID, "새 본문"))
	s.queue(updating(mcpserver.UpdateIn{ID: was.Memory.ID, Tags: &[]string{"꼬리표"}}))
	if out, err := s.write(rewriting(was.Memory.ID, "이어진 뒤")); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "이어진 뒤" || !slices.Equal(m.Tags, []string{"꼬리표"}) || splits != 0 {
		t.Errorf("%+v, 갈라짐 %d", m, splits)
	}
}

func TestOffline_같은_주제의_두_저장은_쓴_차례로_나간다(t *testing.T) {
	for name, queued := range map[string]bool{"답한 저장": false, "결과를 적지 않은 줄": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			if queued {
				s.queue(ruling("time", "10시"))
				s.queue(ruling("time", "11시"))
			} else {
				s.off()
				s.waits(ruling("time", "10시"))
				s.now = s.now.Add(time.Second)
				s.waits(ruling("time", "11시"))
				s.later()
				s.drain() // 보내다 실패해도 차례는 그대로다
				s.on()
			}
			s.done()
			st, _, err := memory.OpenRead(s.server())
			must(t, err)
			defer st.Close()
			all, err := st.List(memory.StateCurrent)
			must(t, err)
			if len(all) != 1 || all[0].Body != "11시" {
				t.Errorf("현재값 %+v", all)
			}
			s.once("규칙 10시", "규칙 11시")
		})
	}
}

// 미리 본 파일을 만들 수 없게 한다: 폴더에 새 파일을 만들지 못한다. 목록은 열려 있는 동안 있던 파일에 적는다.
func (s *sending) noSpace() (undo func()) {
	s.t.Helper()
	for _, name := range []string{"ahead.lock", "send.lock", "sync.lock"} {
		unlock, _, err := filelock.Lock(filepath.Join(string(s.d), name), time.Second)
		must(s.t, err)
		unlock()
	}
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	_, err = w.Rev()
	must(s.t, err)
	st, _, err := memory.OpenRead(s.d.DB())
	must(s.t, err)
	_, err = st.List()
	must(s.t, err)
	must(s.t, os.Chmod(string(s.d), 0o500))
	undo = sync.OnceFunc(func() {
		must(s.t, os.Chmod(string(s.d), 0o700))
		st.Close()
		w.Close()
	})
	s.t.Cleanup(undo)
	return undo
}

// 이름 붙은 차례: A가 M을 고쳐 보냈는데 서버의 M은 이미 남의 글이다. 다시 보내기 전에 그 글이 사본에 먼저 들어와도, A는 그 글을 본
// 적이 없다. 남의 글은 표시와 함께 이력에 남아야 한다.
func TestOffline_다시_보내기_전에_남의_글을_받아도_표시를_남긴다(t *testing.T) {
	for name, send := range map[string]func(s *sending, in mcpserver.Sending){
		"바로 보냄": func(s *sending, in mcpserver.Sending) {
			var once sync.Once
			s.changing(func(sent cloudapi.WriteIn, out *cloudapi.WriteOut) {
				if out.Outcome == memory.LateUnseen {
					once.Do(func() { must(s.t, s.sync()) }) // 다른 프로세스의 받기가 먼저다
				}
			})
			_, err := s.write(in)
			must(s.t, err)
		},
		"줄을 넣고 꺼짐": func(s *sending, in mcpserver.Sending) {
			s.queue(in)
			must(s.t, s.sync())
			s.drain()
		},
		"디스크가 없어 결과 없이 남음": func(s *sending, in mcpserver.Sending) {
			s.off()
			undo := s.noSpace()
			s.waits(in)
			undo()
			if got := s.list(); len(got) != 1 || len(got[0].Mine) != 0 {
				s.t.Fatalf("%+v", got)
			}
			must(s.t, s.sync())
			s.on()
			s.drain()
		},
		"답이 끊긴 뒤 받음": func(s *sending, in mcpserver.Sending) {
			s.off()
			s.waits(in)
			must(s.t, s.sync())
			s.on()
			s.drain()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			was, err := s.write(saving("기억", ""))
			must(t, err)
			o := s.beside("데스크톱")
			if _, err := o.write(rewriting(was.Memory.ID, "남의 글")); err != nil {
				t.Fatal(err)
			}
			s.now = s.now.Add(time.Second)
			send(s, rewriting(was.Memory.ID, "내 글"))
			s.ask(nil)
			s.done()
			if m := s.serverMemory(was.Memory.ID); m.Body != "내 글" || !slices.Equal(s.lost(), []string{"남의 글"}) || !s.inHistory(was.Memory.ID, "남의 글") {
				t.Errorf("%q, 밀린 글 %q", m.Body, s.lost())
			}
		})
	}
}

func (s *sending) inHistory(id, body string) bool {
	s.t.Helper()
	st, _, err := memory.OpenRead(s.server())
	must(s.t, err)
	defer st.Close()
	all, err := st.History(id)
	must(s.t, err)
	return slices.ContainsFunc(all, func(v memory.Version) bool { return v.Memory.Body == body })
}

// 이름 붙은 차례: 남이 주제 T에 새 기억 H를 저장했고 A의 사본에는 없다. A가 M을 그 자리로 옮긴다. H가 사본에 먼저 들어와도 A가 본
// 것이 되지 않는다.
func TestOffline_자리를_옮기기_전에_그_자리의_남의_기억을_받아도_표시를_남긴다(t *testing.T) {
	topic := "배포"
	for name, send := range map[string]func(s *sending, in mcpserver.Sending){
		"바로 보냄": func(s *sending, in mcpserver.Sending) {
			var once sync.Once
			s.changing(func(sent cloudapi.WriteIn, out *cloudapi.WriteOut) {
				if out.Outcome == memory.LateUnseen {
					once.Do(func() { must(s.t, s.sync()) })
				}
			})
			_, err := s.write(in)
			must(s.t, err)
		},
		"줄을 넣고 꺼짐": func(s *sending, in mcpserver.Sending) {
			s.queue(in)
			must(s.t, s.sync())
			s.drain()
		},
		"디스크가 없어 결과 없이 남음": func(s *sending, in mcpserver.Sending) {
			s.off()
			undo := s.noSpace()
			s.waits(in)
			undo()
			must(s.t, s.sync())
			s.on()
			s.drain()
		},
	} {
		for what, call := range map[string]func(s *sending) mcpserver.Sending{
			"고침": func(s *sending) mcpserver.Sending {
				was, err := s.write(narrow(ruling(topic, "내 규칙")))
				must(t, err)
				return updating(mcpserver.UpdateIn{ID: was.Memory.ID, AppliesTo: "user"})
			},
			"저장": func(*sending) mcpserver.Sending { return ruling(topic, "내 규칙") },
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				s := newSending(t)
				in := call(s)
				o := s.beside("데스크톱")
				_, err := o.write(ruling(topic, "남의 규칙"))
				must(t, err)
				s.now = s.now.Add(time.Second)
				send(s, in)
				s.ask(nil)
				s.done()
				st, _, err := memory.OpenRead(s.server())
				must(t, err)
				defer st.Close()
				now, err := st.List(memory.StateCurrent)
				must(t, err)
				if len(now) != 1 || now[0].Body != "내 규칙" {
					t.Errorf("현재값 %+v", now)
				}
				if got := s.lost(); !slices.Equal(got, []string{"남의 규칙"}) {
					t.Errorf("밀린 글 %q", got)
				}
			})
		}
	}
}

func (s *sending) serverMemory(id string) memory.Memory { m, _ := s.there(id); return m }

// 늘 실패하는 세션 되돌리기는 그것이 다루는 기억의 줄만 막는다.
func TestOffline_늘_실패하는_세션_되돌리기_하나가_목록을_막지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(inSession("S", saving("되돌릴 사실", "")))
	must(t, err)
	fail := func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if !strings.Contains(string(in.Request), "memory_revert") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"retry":true,"error":{"code":"timeout"}}`))
		return true
	}
	s.ask(fail)
	revert := mcpserver.Sending{Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}}
	if out, err := s.write(revert); err != nil || out.Unsent == "" {
		t.Fatalf("%+v %v", out, err)
	}
	if m := s.here(was.Memory.ID); m.State == memory.StateCurrent {
		t.Errorf("이 컴퓨터에서는 되돌려졌어야 한다: %+v", m)
	}
	got := s.list()
	if len(got) != 1 || len(got[0].Undoes) == 0 || !slices.Contains(got[0].Touches, was.Memory.ID) {
		t.Fatalf("%+v", got)
	}
	// 겹치지 않는 것은 바로 가고, 겹치는 것은 뒤에 선다
	s.later()
	if out, err := s.write(saving("상관없는 사실", "")); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	if out := s.waits(updating(mcpserver.UpdateIn{ID: was.Memory.ID, Action: "restore", Version: 1})); out.Memory.State != memory.StateCurrent {
		t.Errorf("%+v", out)
	}
	// 하루 넘게 저만 실패하면 거절되고, 뒤의 줄은 간다
	for range 5 {
		s.now = s.now.Add(8 * time.Hour)
		if _, err := s.write(saving(fmt.Sprint("뒤의 사실 ", s.now.Unix()), "")); err != nil {
			t.Error(err)
		}
		s.drain()
	}
	if got := s.list(StateRefused); len(got) != 1 || got[0].Seq != 0 && got[0].Subject != "" {
		t.Errorf("%+v", got)
	}
	if got := s.list(StateWaiting); len(got) != 0 {
		t.Errorf("막혔다: %+v", got)
	}
}

// 줄을 적은 뒤 결과를 채우기 전에 꺼진 세션 되돌리기는 다음에 보내는 프로세스가 채운다.
func TestOffline_결과를_채우기_전에_꺼진_세션_되돌리기는_다음에_채워_보낸다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(inSession("S", saving("되돌릴 사실", "")))
	must(t, err)
	s.queue(mcpserver.Sending{Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}})
	s.changing(func(in cloudapi.WriteIn, out *cloudapi.WriteOut) {
		if len(in.Mine) == 0 || len(in.Undoes) == 0 {
			t.Errorf("채우지 않고 보냈다: %+v", in)
		}
	})
	s.done()
	if m := s.serverMemory(was.Memory.ID); m.State == memory.StateCurrent {
		t.Errorf("되돌려지지 않았다: %+v", m)
	}
}

// 서버가 처음에 「본 것과 다르다」고 한 세션 되돌리기는 다루는 기억과 되돌린 변경을 함께 실어 다시 간다.
func TestOffline_본_것과_다르다는_세션_되돌리기는_둘_다_채워_다시_보낸다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(inSession("S", saving("되돌릴 사실", "")))
	must(t, err)
	o := s.beside("데스크톱")
	_, err = o.write(inSession("S", saving("남의 컴퓨터에서 저장한 사실", ""))) // 같은 세션의, 이 컴퓨터가 모르는 변경이다
	must(t, err)
	var sent []cloudapi.WriteIn
	var said []string
	s.changing(func(in cloudapi.WriteIn, out *cloudapi.WriteOut) {
		sent, said = append(sent, in), append(said, out.Outcome)
	})
	if out, err := s.write(mcpserver.Sending{Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}}); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	if len(sent) != 2 || said[0] != memory.LateUnseen || said[1] == memory.LateUnseen || len(sent[1].Mine) == 0 || len(sent[1].Undoes) == 0 {
		t.Errorf("%q %+v", said, sent)
	}
	s.done()
	if m := s.serverMemory(was.Memory.ID); m.State == memory.StateCurrent {
		t.Errorf("되돌려지지 않았다: %+v", m)
	}
}

// 기억을 하나도 바꾸지 않는 쓰기도 결과가 있는 것으로 가, 「본 것과 다르다」는 답을 되풀이해 받지 않는다.
func TestOffline_바꾼_것이_없는_쓰기도_한_번에_적용된다(t *testing.T) {
	s := newSending(t)
	one, err := s.write(saving("하나", ""))
	must(t, err)
	two, err := s.write(saving("둘", ""))
	must(t, err)
	s.off()
	link := []mcpserver.LinkIn{{ID: two.Memory.ID}}
	s.waits(updating(mcpserver.UpdateIn{ID: one.Memory.ID, Link: link}))
	s.waits(updating(mcpserver.UpdateIn{ID: one.Memory.ID, Link: link}))      // 이미 이은 것
	s.waits(rewriting(one.Memory.ID, "하나"))                                   // 지금과 같은 글
	s.waits(updating(mcpserver.UpdateIn{ID: two.Memory.ID, Action: "unpin"})) // 핵심이 아닌 것
	for _, q := range s.list() {
		if len(q.Mine) == 0 {
			t.Errorf("결과가 비었다: %+v", q)
		}
	}
	s.on()
	s.changing(func(in cloudapi.WriteIn, out *cloudapi.WriteOut) {
		if out.Outcome == memory.LateUnseen {
			t.Errorf("본 것과 다르다고 한다: %s", in.Request)
		}
	})
	s.done()
	if m := s.serverMemory(one.Memory.ID); len(m.Links) != 1 {
		t.Errorf("%+v", m.Links)
	}
}

// 남의 글이 있는 기억에 바꾼 것이 없는 고침을 하면 남의 글이 남는다.
func TestOffline_바꾼_것이_없는_고침은_그새_바뀐_남의_글을_덮지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	o := s.beside("데스크톱")
	s.off()
	s.waits(rewriting(was.Memory.ID, "기억"))
	s.ask(nil)
	_, err = o.write(rewriting(was.Memory.ID, "남의 글"))
	must(t, err)
	s.on()
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "남의 글" || splits != 0 {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 잠금을 쥔 쪽이 줄을 고른 뒤 주인이 그 줄을 거두면 그 줄만 건너뛴다.
func TestOffline_고른_뒤에_주인이_거둔_줄은_건너뛰고_다음_줄을_보낸다(t *testing.T) {
	s := newSending(t)
	mine := s.queue(saving("거둔 사실", ""))
	s.queue(saving("다음 사실", ""))
	x := s.sender()
	w, err := x.open()
	must(t, err)
	defer w.Close()
	how, why, err := func() (end, error, error) {
		q, _, err := w.Get(mine.Seq)
		must(t, err)
		if gone, err := w.Withdraw(mine.Seq, "까닭"); !gone || err != nil {
			t.Fatal(gone, err)
		}
		return x.send(t.Context(), w, q, nil)
	}()
	if how != gone || why != nil || err != nil {
		t.Errorf("%v %v %v", how, why, err)
	}
	if did := s.drain(); did.Sent != 1 || did.Away != nil || s.away() {
		t.Errorf("%+v", did)
	}
	s.once("다음 사실")
}

// 다른 프로세스가 이 연결로는 쓸 수 없다는 답을 들었고 잠금을 오래 쥐고 있어도, 부른 쪽은 그 종류의 오류를 받는다.
func TestOffline_잠금을_기다리다_들은_거절도_종류가_남는다(t *testing.T) {
	for name, x := range map[string]struct {
		refuse func(s *sending)
		want   error
	}{
		"읽기 전용": {func(s *sending) { must(s.t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead)) }, mcpserver.ErrReadOnly},
		"끊긴 연결": {func(s *sending) { must(s.t, s.accounts.Revoke(s.user.ID, s.a.Device)) }, ErrUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			shortSend(t, 300*time.Millisecond, time.Second)
			x.refuse(s)
			by := s.sender()
			by.pause = func(at stop) {
				if at != stopAdded {
					return
				}
				s.drain()
				unlock, ok, err := filelock.Lock(filepath.Join(string(s.d), "send.lock"), 0)
				if err != nil || !ok {
					t.Fatal(ok, err)
				}
				t.Cleanup(unlock)
			}
			_, err := by.write(s.a, saving("내 사실", "k-1"))
			if !errors.Is(err, x.want) || len(s.list()) != 0 {
				t.Errorf("%v, 줄 %+v", err, s.list())
			}
		})
	}
}
