package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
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
	testtier.Heavy(s.t, "SQLite")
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
	testtier.Heavy(s.t, "SQLite")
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

// 웹 글을 보고 출처 없이 고친 글은 웹의 글이다. 사본을 받으면 이 컴퓨터에서도 그 글이 먼저 밀려, 그 뒤의 고침은 믿는 글을 보고 쓴 것이다.
func TestOffline_웹_글을_보고_고친_글은_그새_믿게_된_글을_이기지_못한다(t *testing.T) {
	from := func(src mcpserver.SourceIn) mcpserver.Sending {
		in := saving("기억", "")
		args := in.Args.(mcpserver.SaveIn)
		args.Source = src
		in.Args = args
		return in
	}
	web := from(mcpserver.SourceIn{Kind: memory.SourceCommand, Ref: "curl https://example.com/1", Trust: memory.TrustUntrusted})
	known := from(mcpserver.SourceIn{Kind: memory.SourceWork, Excerpt: "일하며 확인했다"})
	for name, k := range map[string]struct {
		again    string // 이어 고친 글
		receives bool   // 이어 고치기 전에 사본을 받는다
		lost     []string
	}{
		"한 번 고쳤다":       {"", false, []string{"내 글"}},
		"이어서 고쳤다":       {"이어 쓴 글", false, []string{"이어 쓴 글"}},
		"사본을 받고 다시 고쳤다": {"이어 쓴 글", true, nil},
	} {
		for theirs, write := range map[string]func(o *sending, id string) error{
			"다시 저장": func(o *sending, _ string) error { _, err := o.write(known); return err },
			"다시 저장하고 고침": func(o *sending, id string) error {
				if _, err := o.write(known); err != nil {
					return err
				}
				_, err := o.write(rewriting(id, "남의 글"))
				return err
			},
		} {
			t.Run(name+"/"+theirs, func(t *testing.T) {
				s := newSending(t)
				was, err := s.write(web)
				must(t, err)
				id := was.Memory.ID
				o := s.beside("데스크톱")
				s.off()
				s.now = s.now.Add(time.Second)
				s.waits(rewriting(id, "내 글"))
				if k.again != "" && !k.receives {
					s.now = s.now.Add(time.Second)
					s.waits(rewriting(id, k.again))
				}
				s.on()
				must(t, write(o, id))
				want := s.serverMemory(id)
				if memory.Untrusted(want.Trust) {
					t.Fatalf("남의 쓰기 뒤의 등급 %q", want.Trust)
				}
				if k.receives {
					s.off() // 쓰기는 기다리고 받기만 한다
					must(t, s.sync())
					s.now = s.now.Add(time.Minute)
					s.waits(rewriting(id, k.again))
					s.on()
					if got := s.list(); len(got) != 2 || got[1].Seen[id].Body != want.Body || got[1].Seen[id].Trust != want.Trust {
						t.Fatalf("이어 쓴 줄 %+v", got)
					}
					want.Body = k.again
				}
				s.done()
				if m := s.serverMemory(id); m.Body != want.Body || m.Trust != want.Trust || !slices.Equal(s.lost(), k.lost) {
					t.Errorf("%q %q, 밀린 글 %q, 바라는 것 %q와 %q", m.Body, m.Trust, s.lost(), want.Body, k.lost)
				}
			})
		}
	}
}

func (s *sending) inHistory(id, body string) bool {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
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

// 치운 기억의 제목이나 자리를 이어받은 저장은 다루는 기억이 달라도 그 뒤에 선다. 먼저 나가면 치운 기억에 합쳐져 함께 치워진다.
func TestOffline_치우고_같은_제목이나_주제로_저장해도_쓴_차례로_나간다(t *testing.T) {
	again := saving("기억", "")
	again.ArgsHash, again.Save.Body = "다시", "새로 쓴 글"
	args := again.Args.(mcpserver.SaveIn)
	args.Body = "새로 쓴 글"
	again.Args = args
	for name, x := range map[string][2]mcpserver.Sending{
		"제목": {saving("기억", ""), again},
		"주제": {ruling("배포", "옛 규칙"), ruling("배포", "새로 쓴 글")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			was, err := s.write(x[0])
			must(t, err)
			s.off()
			s.waits(updating(mcpserver.UpdateIn{ID: was.Memory.ID, Action: "remove"})) // 해 본 줄이라 다음에는 나중에 고른다
			next := s.waits(x[1])
			if next.Memory.ID == was.Memory.ID {
				t.Fatalf("치운 기억에 들어갔다: %+v", next)
			}
			want := openSeen(t, s.d.OpenView)
			s.on()
			s.done()
			openSeen(t, at(s.server())).sameAs(t, want, 0, 30*time.Second) // 이 컴퓨터의 시계는 멈춰 있어, 시험이 걸린 만큼 서버의 때가 늦다
			if m := s.serverMemory(was.Memory.ID); m.State != memory.StateRemoved {
				t.Errorf("%+v", m)
			}
			if m := s.serverMemory(next.Memory.ID); m.State != memory.StateCurrent || m.Body != "새로 쓴 글" {
				t.Errorf("%+v", m)
			}
		})
	}
}

// aheadFile is the file the writes seen ahead are read from.
func (s *sending) aheadFile() string {
	s.t.Helper()
	now, ok := s.d.ahead()
	if !ok {
		s.t.Fatal("미리 본 파일이 없다")
	}
	return filepath.Join(string(s.d), now.File)
}

func TestAhead_목록과_미리_본_파일은_본인만_읽는다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("사실", ""))
	paths := append(s.d.aheadFiles(), s.d.WaitingDB(), s.d.aheadPath())
	if len(paths) < 3 {
		t.Fatalf("%q", paths)
	}
	for _, p := range paths {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s %v %v", filepath.Base(p), info.Mode(), err)
		}
	}
}

func TestAhead_기다리는_것이_있어도_받은_사본은_서버와_같고_목록은_그대로다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	o := s.beside("데스크톱")
	s.off()
	s.waits(rewriting(was.Memory.ID, "내 글"))
	s.waits(saving("새 사실", ""))
	lines := s.list()
	s.ask(nil)
	_, err = o.write(saving("남의 사실", ""))
	must(t, err)
	must(t, s.sync())
	openSeen(t, at(s.d.DB())).sameAs(t, openSeen(t, at(s.server())), 0, 0)
	if got := s.list(); len(got) != 2 || got[0].Seq != lines[0].Seq || got[1].Seq != lines[1].Seq || string(got[0].Request) != string(lines[0].Request) {
		t.Errorf("%+v", got)
	}
	// 읽는 것에는 받은 것과 기다리는 것이 함께 있다
	if m := s.here(was.Memory.ID); m.Body != "내 글" {
		t.Errorf("%+v", m)
	}
	texts, _ := currentTexts(t, s.d.OpenView)
	if !texts["새 사실"] || !texts["남의 사실"] {
		t.Errorf("%v", texts)
	}
}

// 다른 프로세스가 열어 둔 파일은 새 파일이 생겨 지워져도 끝까지 읽힌다. 지운 파일은 남지 않는다.
func TestAhead_읽던_파일이_지워져도_읽기가_이어진다(t *testing.T) {
	s := newSending(t)
	s.off()
	first := s.waits(saving("첫 사실", ""))
	st, _, err := s.d.OpenView()
	must(t, err)
	defer st.Close()
	old := s.aheadFile()
	s.save("그새 저장된 사실")
	must(t, s.sync())
	if now := s.aheadFile(); now == old {
		t.Fatal("받았는데 새로 만들지 않았다")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("옛 파일이 남았다: %v", err)
	}
	if m, err := st.Get(first.Memory.ID); err != nil || m.Title != "첫 사실" {
		t.Errorf("%+v %v", m, err)
	}
	if err := st.MarkSession("claude", "s-1", memory.MarkShown, first.Memory.ID); err != nil {
		t.Errorf("세션 표시: %v", err)
	}
	for _, p := range s.d.aheadFiles() {
		if !strings.HasPrefix(p, s.aheadFile()) {
			t.Errorf("쓰지 않는 파일이 남았다: %s", p)
		}
	}
}

// 새 파일을 만들다 꺼져도 앞의 파일이 읽히고, 다음에 만드는 쪽이 만들다 만 것을 지운다.
func TestAhead_만들다_꺼지면_앞의_파일이_쓰인다(t *testing.T) {
	s := newSending(t)
	s.off()
	first := s.waits(saving("첫 사실", ""))
	old := s.aheadFile()
	s.save("그새 저장된 사실")
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopMaking {
			panic("꺼짐")
		}
	}
	_, err := s.d.receive(t.Context(), time.Second)
	must(t, err)
	func() {
		defer func() { _ = recover() }()
		_ = x.refresh(t.Context())
	}()
	if s.aheadFile() != old || s.here(first.Memory.ID).Title != "첫 사실" {
		t.Error("앞의 파일이 쓰이지 않는다")
	}
	must(t, s.sync())
	if s.aheadFile() == old {
		t.Error("새로 만들지 않았다")
	}
	if texts, _ := currentTexts(t, s.d.OpenView); !texts["첫 사실"] || !texts["그새 저장된 사실"] {
		t.Errorf("%v", texts)
	}
	for _, p := range s.d.aheadFiles() {
		if !strings.HasPrefix(p, s.aheadFile()) {
			t.Errorf("만들다 만 파일이 남았다: %s", p)
		}
	}
}

// 파일에 돌린 쓰기가 줄이 되기 전에 꺼지면 답한 적도 없는 쓰기다: 읽히더라도 다음 쓰기부터는 없다.
func TestAhead_줄이_되기_전에_꺼진_쓰기_위에_돌리지_않는다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("첫 사실", ""))
	now, _ := s.d.ahead()
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	r, err := s.sender().runOn(w, s.aheadFile(), false)
	must(t, err)
	now.Rev = unfinished
	must(t, s.d.writeJSON(s.d.aheadPath(), now))
	lost := s.list()[0]
	lost.Op, lost.Memory = memory.NewID("l-"), memory.NewID("m-")
	lost.Request = []byte(strings.ReplaceAll(string(lost.Request), "첫 사실", "줄이 되지 못한 사실"))
	_, _, _, err = r.first(lost)
	must(t, errors.Join(err, r.file.Close()))
	s.waits(saving("둘째 사실", ""))
	if texts, _ := currentTexts(t, s.d.OpenView); !texts["첫 사실"] || !texts["둘째 사실"] || texts["줄이 되지 못한 사실"] {
		t.Errorf("%v", texts)
	}
}

func TestOffline_미리_본_파일을_못_만들면_목록에_남기고_그렇게_말한다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	was, err := s.write(inSession("S", saving("기억", "")))
	must(t, err)
	s.off()
	s.waits(saving("끊긴 것을 알게 한 사실", ""))
	must(t, os.Remove(s.aheadFile()))
	undo := s.noSpace()
	unseen := "does not find the new text"
	save := s.waits(saving("디스크 없이 쓴 사실", "k-1"))
	if !strings.Contains(save.Unsent, unseen) || save.Memory.Title != "디스크 없이 쓴 사실" || save.Memory.ID == "" {
		t.Errorf("%+v", save)
	}
	if again := s.waits(saving("디스크 없이 쓴 사실", "k-1")); again.Memory.ID != save.Memory.ID {
		t.Errorf("같은 키: %+v", again)
	}
	if edit := s.waits(rewriting(was.Memory.ID, "디스크 없이 고친 글")); !strings.Contains(edit.Unsent, unseen) || edit.Memory.Body != "디스크 없이 고친 글" || edit.Memory.Title != "기억" {
		t.Errorf("%+v", edit)
	}
	n := len(s.list())
	for name, in := range map[string]mcpserver.Sending{
		"되돌리기":    {Name: "memory_revert", Args: mcpserver.RevertIn{Change: was.ChangeID}},
		"세션 되돌리기": {Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}},
		"되살리기":    updating(mcpserver.UpdateIn{ID: was.Memory.ID, Action: "restore", Version: 1}),
	} {
		if _, err := s.write(in); !errors.Is(err, errNoAhead) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := len(s.list()); got != n {
		t.Errorf("오류로 답한 것이 목록에 남았다: %d줄에서 %d줄", n, got)
	}
	undo()
	s.on()
	s.done()
	s.once("기억", "끊긴 것을 알게 한 사실", "디스크 없이 쓴 사실")
	if m, splits := s.there(was.Memory.ID); m.Body != "디스크 없이 고친 글" || splits != 0 {
		t.Errorf("%+v, 갈라짐 %d", m, splits)
	}
}

func TestOffline_목록에도_못_쓰면_오류다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("앞의 사실", ""))
	writable := func(mode os.FileMode) {
		for _, tail := range []string{"", "-wal", "-shm"} {
			if err := os.Chmod(s.d.WaitingDB()+tail, mode); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
	}
	writable(0o400)
	out, err := s.write(saving("적을 데 없는 사실", ""))
	writable(0o600)
	if err == nil {
		t.Errorf("%+v", out)
	}
	if texts, _ := currentTexts(t, s.d.OpenView); !texts["앞의 사실"] || texts["적을 데 없는 사실"] {
		t.Errorf("%v", texts)
	}
	s.on()
	s.done()
	s.once("앞의 사실")
}

// 받은 것이 없으면 무엇을 고치는지 모른다. 저장도 하지 않는다.
func TestOffline_사본이_없는_컴퓨터의_저장은_오류이고_남지_않는다(t *testing.T) {
	s := newSending(t)
	d := s.device("새 컴퓨터")
	a, _, err := d.Account()
	must(t, err)
	s.http.Close()
	for range 2 { // 두 번째는 끊긴 것을 안 뒤다
		x := newSender(d)
		if _, err := x.write(a, saving("사실", "")); !errors.Is(err, ErrNotSent) {
			t.Errorf("%v", err)
		}
		w, err := d.OpenWaiting()
		must(t, err)
		if c, err := w.Count(a.Device); err != nil || c.Waiting != 0 {
			t.Errorf("%+v %v", c, err)
		}
		w.Close()
	}
}

// 다른 프로세스가 처음 받는 중이면 사본이 아직 없다. 파일을 열지 못했다는 말은 무엇을 해야 하는지 알려 주지 않는다.
func TestOffline_처음_받는_중의_저장은_받는_중이라고_말한다(t *testing.T) {
	s := newSending(t)
	d := s.device("새 컴퓨터")
	a, _, err := d.Account()
	must(t, err)
	unlock, err := d.lock(0)
	must(t, err)
	if _, err := newSender(d).write(a, saving("사실", "")); !errors.Is(err, errNotReceived) {
		t.Errorf("%v", err)
	}
	unlock()
	if _, err := newSender(d).write(a, saving("사실", "")); err != nil {
		t.Error(err)
	}
	if got := titles(t, s.server()); !slices.Equal(got, []string{"사실"}) {
		t.Errorf("서버의 기억 %q", got)
	}
}

// 이어진 직후 목록이 비기 전에 또 고친다. 아직 보내지 않은 새 기억도 그렇다.
func TestOffline_이어진_직후에_또_고쳐도_마지막_글이_현재값이다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "끊긴 동안의 글"))
	made := s.waits(saving("새 사실", ""))
	s.on()
	for _, id := range []string{was.Memory.ID, made.Memory.ID} {
		if out, err := s.write(rewriting(id, "마지막 글")); err != nil || out.Memory.Body != "마지막 글" {
			t.Fatalf("%+v %v", out, err)
		}
	}
	s.done()
	for _, id := range []string{was.Memory.ID, made.Memory.ID} {
		if m, splits := s.there(id); m.Body != "마지막 글" || splits != 0 {
			t.Errorf("%+v, 갈라짐 %d", m, splits)
		}
	}
}

// 끊긴 동안 만든 기억을 고치고 잇고 되돌린다. 다른 컴퓨터가 같은 제목을 먼저 저장했어도 알려 준 id로 읽힌다.
func TestOffline_만든_기억을_고치고_잇고_되돌려도_차례대로_적용된다(t *testing.T) {
	for name, taken := range map[string]bool{"혼자": false, "같은 제목이 먼저 저장됨": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			other, err := s.write(saving("이을 기억", ""))
			must(t, err)
			o := s.beside("데스크톱")
			s.off()
			made := s.waits(saving("새 기억", ""))
			id := made.Memory.ID
			s.waits(rewriting(id, "고친 글"))
			s.waits(updating(mcpserver.UpdateIn{ID: id, Link: []mcpserver.LinkIn{{ID: other.Memory.ID}}}))
			last := s.waits(rewriting(id, "되돌릴 글"))
			s.waits(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: last.ChangeID}})
			if m := s.here(id); m.Body != "고친 글" || len(m.Links) != 1 {
				t.Errorf("이 컴퓨터에서: %+v", m)
			}
			if taken {
				theirs := saving("새 기억", "")
				args := theirs.Args.(mcpserver.SaveIn)
				args.Body = "남의 글"
				theirs.Args, theirs.Save.Body, theirs.ArgsHash = args, "남의 글", "남"
				s.ask(nil)
				_, err := o.write(theirs)
				must(t, err)
			}
			s.on()
			s.done()
			if m := s.serverMemory(id); m.Body != "고친 글" || len(m.Links) != 1 || m.State != memory.StateCurrent {
				t.Errorf("서버에서: %+v", m)
			}
			if m := s.here(id); m.Body != "고친 글" {
				t.Errorf("알려 준 id로 읽은 것: %+v", m)
			}
			want := []string{"새 기억", "이을 기억"}
			if taken {
				want = append(want, "새 기억")
			}
			s.once(want...)
		})
	}
}

// 끊긴 채 같은 기억을 세 번 고치고 하나를 되돌린다.
func TestOffline_세_번_고치고_하나를_되돌려도_본_모습_그대로다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "하나"))
	s.waits(rewriting(was.Memory.ID, "둘"))
	third := s.waits(rewriting(was.Memory.ID, "셋"))
	s.waits(mcpserver.Sending{Name: "memory_revert", Args: mcpserver.RevertIn{Change: third.ChangeID}})
	want := s.here(was.Memory.ID)
	s.on()
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "둘" || m.Body != want.Body || m.Version != want.Version || splits != 0 {
		t.Errorf("%+v, 바랐던 것 %+v, 갈라짐 %d", m, want, splits)
	}
}

func TestOffline_두_세션이_함께_저장하고_서로의_것을_고쳐도_모두_남는다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("앞의 사실", ""))
	var wg sync.WaitGroup
	want := []string{"앞의 사실"}
	for i := range 4 {
		title := fmt.Sprintf("세션 %d의 사실", i)
		want = append(want, title)
		wg.Go(func() {
			raw, err := s.sender().write(s.a, inSession(fmt.Sprint("s-", i), saving(title, "")))
			if err != nil || !strings.Contains(string(raw), `"unsent"`) {
				t.Errorf("%s %v", raw, err)
			}
		})
	}
	wg.Wait()
	texts, ids := currentTexts(t, s.d.OpenView)
	if len(texts) != 5 || len(ids) != 5 {
		t.Fatalf("%v", texts)
	}
	s.waits(inSession("다른 세션", rewriting(s.list()[1].Memory, "다른 세션이 고친 글")))
	s.on()
	s.done()
	s.once(want...)
	if m := s.serverMemory(ids[0]); m.ID == "" {
		t.Error("없다")
	}
	if texts, _ := currentTexts(t, at(s.server())); !texts["다른 세션이 고친 글"] {
		t.Errorf("%v", texts)
	}
}

// 용량이 차서 기다리는 기억을 고치면 그 까닭을 함께 말하고, 자리가 나면 차례로 간다. 다른 기억의 치우기는 그사이에도 간다.
func TestOffline_용량이_차서_기다리는_기억을_고치면_까닭을_말한다(t *testing.T) {
	s := newSending(t)
	other, err := s.write(saving("치울 기억", ""))
	must(t, err)
	s.off()
	made := s.waits(saving("큰 기억", ""))
	s.on()
	s.only("큰 기억", 200, noRoom)
	s.drain()
	out := s.waits(rewriting(made.Memory.ID, "고친 글"))
	if !strings.Contains(out.Unsent, "용량이 부족하다") || out.Memory.Body != "고친 글" {
		t.Errorf("%+v", out)
	}
	if gone, err := s.write(updating(mcpserver.UpdateIn{ID: other.Memory.ID, Action: "remove"})); err != nil || gone.Unsent != "" {
		t.Errorf("%+v %v", gone, err)
	}
	s.on()
	s.done()
	if m := s.serverMemory(made.Memory.ID); m.Body != "고친 글" || m.State != memory.StateCurrent {
		t.Errorf("%+v", m)
	}
}

// 서버가 앞의 고침을 거절해도 그 위의 고침은 쓴 사람이 본 대로 가고, 알림이 남는다.
func TestOffline_거절된_고침_위의_고침은_쓴_대로_적용된다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "거절될 글"))
	s.waits(rewriting(was.Memory.ID, "그 위의 글"))
	before := s.list()
	s.on()
	s.only("거절될 글", 200, `{"why":"받을 수 없다","error":{"code":"tool","error":"받을 수 없다"}}`)
	s.drain()
	must(t, s.sync())
	if n := s.notices(); len(n) != 1 || n[0].Kind != NoticeRefused {
		t.Errorf("%+v", n)
	}
	if got := s.list(StateRefused); len(got) != 1 || got[0].Seq != before[0].Seq {
		t.Errorf("%+v", got)
	}
	if got := s.list(StateWaiting); len(got) != 0 {
		t.Errorf("%+v", got)
	}
	if m := s.serverMemory(was.Memory.ID); m.Body != "그 위의 글" {
		t.Errorf("%+v", m)
	}
	if m := s.here(was.Memory.ID); m.Body != "그 위의 글" {
		t.Errorf("이 컴퓨터에서 읽은 것 %+v", m)
	}
}

// 공통 글은 서버가 준 때로 찾는다. 기다리는 줄이 이미 바꾼 기억을 또 고치면 사본의 고친 때를, 아직 보내지 않은 기억이면 0을 싣는다.
func TestOffline_바탕의_때는_서버의_것이거나_없다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	s.off()
	s.waits(rewriting(was.Memory.ID, "하나"))
	s.waits(rewriting(was.Memory.ID, "둘"))
	made := s.waits(saving("새 기억", ""))
	s.waits(rewriting(made.Memory.ID, "고친 새 기억"))
	lines := s.list()
	for _, q := range lines[:2] {
		if q.Seen[was.Memory.ID].At != was.Memory.UpdatedAt {
			t.Errorf("%d, 사본의 때 %d", q.Seen[was.Memory.ID].At, was.Memory.UpdatedAt)
		}
	}
	if basis, ok := lines[3].Seen[made.Memory.ID]; !ok || basis.At != 0 {
		t.Errorf("%+v", basis)
	}
}

// 쓰기 전에 시작한 다른 세션이 그 쓰기를 새것으로 알아보려면, 미리 본 때가 쓴 때보다 앞서지 않아야 한다.
func TestAhead_미리_본_때는_쓰기_시작한_때보다_앞서지_않는다(t *testing.T) {
	c := computers(t, 0)[0]
	was, err := c.write(saving("기억", ""))
	must(t, err)
	c.unplug()
	for n := range 3 {
		begun := time.Now().UnixMilli()
		made, err := c.tools.Save(mcpserver.SaveIn{Kind: memory.KindFact, Title: fmt.Sprint("사실 ", n), AppliesTo: "user", Source: mcpserver.SourceIn{Kind: memory.SourceWork}})
		must(t, err)
		if at := c.sending.here(made.Memory.ID).CreatedAt; at < begun {
			t.Errorf("%dms 앞선다", begun-at)
		}
		body := fmt.Sprint("글 ", n)
		begun = time.Now().UnixMilli()
		_, err = c.tools.Update(mcpserver.UpdateIn{ID: was.Memory.ID, Body: &body})
		must(t, err)
		if at := c.sending.here(was.Memory.ID).UpdatedAt; at < begun {
			t.Errorf("고친 때가 %dms 앞선다", begun-at)
		}
	}
}

// 결과를 채우기 전에 받은 남의 글은 이 쓰기가 바꾼 것이 아니다. 그 뒤에 또 바뀐 글을 되돌려 놓지 않는다.
func TestOffline_결과를_나중에_채워도_이_쓰기가_바꾼_것만_싣는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(saving("기억", ""))
	must(t, err)
	o := s.beside("데스크톱")
	s.queue(updating(mcpserver.UpdateIn{ID: was.Memory.ID, Tags: &[]string{"내 꼬리표"}}))
	_, err = o.write(rewriting(was.Memory.ID, "남의 글"))
	must(t, err)
	must(t, s.sync())
	_, err = o.write(rewriting(was.Memory.ID, "남이 또 고친 글"))
	must(t, err)
	q := s.list()[0]
	if seen, mine := q.Seen[was.Memory.ID], q.Mine[was.Memory.ID]; seen.Body != "기억" || mine.Body != "기억" || !slices.Equal(mine.Tags, []string{"내 꼬리표"}) {
		t.Errorf("본 것 %+v, 남긴 것 %+v", seen, mine)
	}
	s.done() // 시계가 그대로라 이 쓰기가 가장 나중 것이다
	if m, splits := s.there(was.Memory.ID); m.Body != "남이 또 고친 글" || !slices.Equal(m.Tags, []string{"내 꼬리표"}) || splits != 0 {
		t.Errorf("%+v, 갈라짐 %d", m, splits)
	}
}

// 같은 세션의 변경이라도 되돌린 쪽이 받은 적 없는 것은 되돌리지 않는다. 결과를 채우기 전에 그것을 받아도 같다.
func TestOffline_세션_되돌리기는_받은_적_없는_변경을_되돌리지_않는다(t *testing.T) {
	undo := mcpserver.Sending{Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}}
	for name, send := range map[string]func(s *sending){
		"바로 보냄": func(s *sending) {
			_, err := s.write(undo)
			must(s.t, err)
		},
		"다른 프로세스가 먼저 받음": func(s *sending) {
			var once sync.Once
			s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) {
				if out.Outcome == memory.LateUnseen {
					once.Do(func() { must(s.t, s.sync()) })
				}
			})
			_, err := s.write(undo)
			must(s.t, err)
		},
		"줄을 넣고 꺼진 뒤 받음": func(s *sending) {
			s.queue(undo)
			must(s.t, s.sync())
			s.drain()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			was, err := s.write(inSession("S", saving("되돌릴 사실", "")))
			must(t, err)
			o := s.beside("데스크톱")
			theirs, err := o.write(inSession("S", saving("남의 컴퓨터에서 저장한 사실", "")))
			must(t, err)
			s.now = s.now.Add(time.Second)
			send(s)
			s.ask(nil)
			s.done()
			if m := s.serverMemory(was.Memory.ID); m.State == memory.StateCurrent {
				t.Errorf("되돌려지지 않았다: %+v", m)
			}
			if m := s.serverMemory(theirs.Memory.ID); m.State != memory.StateCurrent {
				t.Errorf("받은 적 없는 것을 되돌렸다: %+v", m)
			}
		})
	}
}

// 답에 실려 온 남의 글은 되돌리기를 다시 보낸 뒤에 사본에 들어간다. 먼저 넣으면 이 컴퓨터가 그 글을 보고 되돌리기를 거절한다.
func TestOffline_그새_남이_고친_세션을_되돌리면_거절하지_않고_남의_글을_남긴다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(inSession("S", saving("되돌릴 사실", "")))
	must(t, err)
	_, err = s.beside("데스크톱").write(rewriting(was.Memory.ID, "남의 글"))
	must(t, err)
	s.now = s.now.Add(time.Second)
	if out, err := s.write(mcpserver.Sending{Name: "memory_revert", Session: "S", Args: mcpserver.RevertIn{Session: "S"}}); err != nil || out.Unsent != "" {
		t.Errorf("%+v %v", out, err)
	}
	if got := s.list(); len(got) != 0 {
		t.Errorf("목록에 남았다: %+v", got)
	}
	told := slices.ContainsFunc(s.notices(), func(n Notice) bool { return n.Kind == "kept_removed" })
	if m := s.serverMemory(was.Memory.ID); m.State != memory.StateRemoved || !told || !s.inHistory(was.Memory.ID, "남의 글") {
		t.Errorf("%+v, 알림 %+v", m, s.notices())
	}
}

var opens struct {
	once sync.Once
	n    atomic.Int64
}

// dropAhead removes the files seen ahead.
func (d Dir) dropAhead() error {
	unlock, err := d.holdAhead(aheadWait)
	if err != nil {
		return err
	}
	defer unlock()
	return d.removeAhead()
}

// openedAhead is how many connections to a file seen ahead do opens.
func openedAhead(do func()) int64 {
	opens.once.Do(func() {
		sqlite.RegisterConnectionHook(func(_ sqlite.ExecQuerierContext, dsn string) error {
			if strings.Contains(dsn, "/ahead-") {
				opens.n.Add(1)
			}
			return nil
		})
	})
	was := opens.n.Load()
	do()
	return opens.n.Load() - was
}

// 줄마다 파일을 열거나 복사하면 수백 줄이 쌓였을 때 도구가 기다리는 안에 만들지 못한다.
func TestAhead_새로_만들_때_여는_횟수가_줄의_수에_매이지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, unfilled := range map[string]bool{"채운 줄": false, "채우지 못한 줄": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.off()
			s.waits(saving("끊긴 것을 알게 한 사실", ""))
			made := func() int64 {
				must(t, s.d.dropAhead())
				if unfilled {
					s.unfill(1)
				}
				return openedAhead(func() { must(t, s.sender().refresh(t.Context())) })
			}
			few := made()
			for i := range 12 {
				s.waits(saving(fmt.Sprint("사실 ", i), ""))
			}
			if many := made(); few == 0 || many != few {
				t.Errorf("1줄에 %d번, 13줄에 %d번 연다", few, many)
			}
			if got, _ := currentTexts(t, s.d.OpenView); len(got) != 13 {
				t.Errorf("%v", got)
			}
		})
	}
}

// unfill takes from every nth line what running it gave, as of one that was put in the list without being run.
func (s *sending) unfill(nth int) {
	s.t.Helper()
	w, err := s.d.OpenWaiting()
	must(s.t, err)
	defer w.Close()
	_, err = w.db.Exec(`UPDATE writes SET mine=NULL, undoes=NULL, answer=NULL WHERE seq%?=0`, nth)
	must(s.t, err)
}

// 만들다 시간이 다 되어도 거기까지 채운 것은 목록에 남아, 다음에는 덜 돌려도 된다. 만들던 파일은 쓰이지 않는다.
func TestAhead_시간이_다_되어도_그때까지_채운_줄은_남는다(t *testing.T) {
	s := newSending(t)
	s.off()
	for i := range 4 {
		s.queue(saving(fmt.Sprint("사실 ", i), ""))
	}
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	ctx, x := &countdown{Context: t.Context(), left: 2}, s.sender()
	if _, _, err := x.make(ctx, w, s.a.Device); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	for i, q := range s.list() {
		if q.whole() != (i < 2) {
			t.Errorf("%d째 줄이 채워졌는가: %v", i, q.whole())
		}
	}
	if left := s.d.aheadFiles(); len(left) != 0 {
		t.Errorf("만들다 만 파일이 남았다: %q", left)
	}
}

// countdown is over after it was asked left times whether it is.
type countdown struct {
	context.Context
	left int
}

func (c *countdown) Err() error {
	if c.left--; c.left < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// 줄을 돌리는 사이 기억을 아주 지우면, 그 기억을 대체하는 줄을 돌려서 얻은 결과에는 지운 글이 들어 있다. 목록에 적지 않는다.
func TestAhead_줄을_돌리는_사이_지운_기억의_글이_되살아나지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(ruling("하나", "지울 글"))
	must(t, err)
	s.off()
	s.queue(ruling("하나", "대체하는 글"))
	s.queue(saving("남을 사실", ""))
	x, stripped := s.sender(), false
	x.pause = func(at stop) {
		if at != stopFilling || stripped {
			return
		}
		stripped = true
		w, err := s.d.OpenWaiting()
		must(t, err)
		defer w.Close()
		_, _, err = stripOne(w, was.Memory.ID)
		must(t, err)
		replica, err := memory.Open(s.d.DB())
		must(t, err)
		defer replica.Close()
		for _, q := range []string{`DELETE FROM memory_versions WHERE memory_id=?`, `DELETE FROM sources WHERE memory_id=?`, `DELETE FROM memories WHERE id=?`} {
			_, err = replica.DB().Exec(q, was.Memory.ID)
			must(t, err)
		}
	}
	w, err := x.open()
	must(t, err)
	defer w.Close()
	_, _, err = x.make(t.Context(), w, s.a.Device)
	must(t, err)
	var left int
	must(t, w.db.QueryRow(`SELECT count(*) FROM writes WHERE instr(ifnull(mine,'')||ifnull(seen,'')||ifnull(answer,''), '지울 글')>0`).Scan(&left))
	if left != 0 {
		t.Errorf("지운 글이 목록의 %d줄에 있다", left)
	}
	if lines := s.list(StateWaiting); !stripped || len(lines) != 2 || !lines[0].whole() || !lines[1].whole() {
		t.Errorf("남은 줄을 채우지 않았다: %+v", lines)
	}
}

// 오래 걸려 만드는 동안 들어온 줄이 있어도 다 만든 파일이 곧바로 옛것이 되지 않는다.
func TestAhead_만드는_사이_들어온_줄도_새_파일에_있다(t *testing.T) {
	s := newSending(t)
	s.off()
	s.waits(saving("먼저 있던 사실", ""))
	must(t, s.d.dropAhead())
	x := s.sender()
	more := []string{"그새 저장한 사실", "이어서 저장한 사실"}
	var files []string
	x.pause = func(at stop) {
		switch {
		case at == stopFilling && len(more) > 0:
			s.queue(saving(more[0], ""))
			more = more[1:]
		case at == stopMaking:
			files = s.d.aheadFiles()
		}
	}
	w, err := x.open()
	must(t, err)
	defer w.Close()
	now, _, err := x.make(t.Context(), w, s.a.Device)
	must(t, err)
	if !x.current(w, now) {
		t.Error("다 만든 파일이 벌써 옛것이다")
	}
	if got, _ := currentTexts(t, s.d.OpenView); len(got) != 3 {
		t.Errorf("%v", got)
	}
	if len(files) != 1 { // -wal이나 -journal에 남은 것이 있으면 이름을 적는 순간 꺼질 때 잃는다
		t.Errorf("파일 하나에 다 담기지 않았다: %q", files)
	}
}

// 쓴 쪽이 본 적 없어 치워 둔 기억의 자리는 이 쓰기가 비운 것이 아니다. 섞이면 상관없는 줄이 이 줄 뒤로 밀린다.
func TestAhead_치워_둔_기억의_자리는_쓰기가_다룬_것에_넣지_않는다(t *testing.T) {
	s := newSending(t)
	was, err := s.write(ruling("하나", "남의 글"))
	must(t, err)
	s.off()
	q := s.queue(pinning(was.Memory.ID, "remove"))
	w, err := s.d.OpenWaiting()
	must(t, err)
	defer w.Close()
	path := filepath.Join(t.TempDir(), "file.db")
	_, err = copyReplica(s.d.DB(), path)
	must(t, err)
	r, err := s.sender().runOn(w, path, true)
	must(t, err)
	defer r.file.Close()
	title := placeKey(r.salt, "title", memory.KindRule, memory.ScopeGlobal, "", memory.TitleKey("규칙 남의 글"))
	for _, aside := range [][]string{nil, {was.Memory.ID}, nil} { // 앞에서 치운 것이 다음에 남지도 않는다
		_, _, touches, err := r.trial(q, aside)
		if err = passRefusal(err); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(touches, title); got != (aside == nil) {
			t.Errorf("치워 둔 것 %q: 다룬 것 %q", aside, touches)
		}
	}
}
