package server

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// someone is a person who has logged in on the web and has one computer, with the tokens of both.
type someone struct {
	User
	device string
	cookie *http.Cookie
}

func (p someone) session() string { return p.cookie.Value }

// browser asks the same server as w the way a browser does.
func (w *web) browser() *pages { return &pages{w.t, w.accounts, w.clock, w.server, w.log} }

func (w *web) someone(name string) someone {
	w.t.Helper()
	u := userWith(w.t, w.accounts, name, goodPassword)
	token, _, _ := w.deviceOf(name)
	return someone{u, token, w.browser().login(name, goodPassword)}
}

// imports puts ms into the memories of who, as one computer does that moves the same ones into several accounts.
func (w *web) imports(who someone, ms ...memory.Memory) {
	w.t.Helper()
	var out cloudapi.ImportOut
	if st, code := w.do("POST", cloudapi.PathImport, who.device, cloudapi.ImportIn{Memories: ms}, &out); st != 200 {
		w.t.Fatal(st, code)
	}
	for _, m := range ms {
		if out.Status[m.ID] != memory.ImportDone {
			w.t.Fatalf("옮기기 %v", out.Status)
		}
	}
}

// peopleWith are an admin and two others, whose accounts all have the same memories.
func peopleWith(t *testing.T, ms ...memory.Memory) (w *web, admin, a, b someone) {
	t.Helper()
	w = newPublicWeb(t)
	admin, a, b = w.someone("관리자"), w.someone("하영"), w.someone("민서")
	for _, who := range []someone{admin, a, b} {
		w.imports(who, ms...)
	}
	return w, admin, a, b
}

// restores is a write a page may make: the same for every account that has the memory id.
func restores(id string) func(*memory.Store, memory.Who) error {
	return func(st *memory.Store, who memory.Who) error {
		_, err := st.RestoreVersion(id, 1, who)
		return err
	}
}

func TestOwn_로그인한_계정의_공간만_읽고_쓰며_쓴_이를_적는다(t *testing.T) {
	m := fact("함께 옮긴 기억")
	w, _, a, b := peopleWith(t, m)
	mine := fact("하영의 기억")
	w.imports(a, mine)
	for who, want := range map[*someone]bool{&a: true, &b: false} {
		if err := w.server.spaces.readOwn(who.session(), func(st *memory.Store) error {
			if got := st.Exists(mine.ID); got != want {
				t.Errorf("%s에게 하영의 기억이 보인다: %v", who.Name, got)
			}
			if err := st.SetMeta("trial", "1"); err == nil {
				t.Error("읽는 길에서 썼다")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	before := w.memoryRows(b.User)
	if err := w.server.spaces.writeOwn(a.session(), accountMark(a.ID), restores(m.ID)); err != nil {
		t.Fatal(err)
	}
	sameRows(t, "민서의 기억", before, w.memoryRows(b.User))
	w.store(a.User, func(st *memory.Store) error {
		lines, err := st.Ledger(memory.LedgerFilter{Limit: 1})
		if err != nil || len(lines) != 1 || lines[0].Actor != memory.ActorUser || lines[0].Channel != memory.ChannelWeb ||
			lines[0].Connection != memory.WebConnection(a.ID) || lines[0].Targets[0] != m.ID {
			t.Errorf("원장 %+v %v", lines, err)
		}
		return nil
	})
	// 사람의 터미널처럼 완전히 지우는 길은 열리지 않는다
	if err := w.server.spaces.writeOwn(a.session(), accountMark(a.ID), func(st *memory.Store, who memory.Who) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{m.ID}, Who: who})
		return err
	}); !errors.Is(err, memory.ErrNotAllowed) {
		t.Errorf("완전히 지우기: %v", err)
	}
}

func TestOwn_웹_로그인이_아니면_아무것도_열지_않는다(t *testing.T) {
	w, _, a, _ := peopleWith(t, fact("기억"))
	checked := login(t, w.accounts, "하영", goodPassword)
	consent, _, err := w.accounts.StartConsent(checked, "요청")
	if err != nil {
		t.Fatal(err)
	}
	out := w.browser().login("하영", goodPassword)
	if err := w.accounts.EndSession(out.Value); err != nil {
		t.Fatal(err)
	}
	s := w.server.spaces
	refuses := func(name, token string) {
		t.Helper()
		if err := s.readOwn(token, func(*memory.Store) error { t.Errorf("%s: 읽었다", name); return nil }); !errors.Is(err, ErrNoSession) {
			t.Errorf("%s: 읽기 %v", name, err)
		}
		if err := s.writeOwn(token, accountMark(a.ID), func(*memory.Store, memory.Who) error { t.Errorf("%s: 썼다", name); return nil }); !errors.Is(err, ErrNoSession) {
			t.Errorf("%s: 쓰기 %v", name, err)
		}
		if err := s.roomOwn(token); !errors.Is(err, ErrNoSession) {
			t.Errorf("%s: 자리 %v", name, err)
		}
		if some, err := s.anyOwn(token); some || !errors.Is(err, ErrNoSession) {
			t.Errorf("%s: 있는지 %v %v", name, some, err)
		}
	}
	for name, token := range map[string]string{"빈 값": "", "모르는 값": "없는토큰", "기기": a.device, "허락": consent, "로그아웃": out.Value} {
		refuses(name, token)
	}
	session := s.session
	s.session = nil // 잇지 않은 서버는 누구에게도 열지 않는다
	refuses("확인할 길이 없음", a.session())
	s.session = session
	w.later(listLife + time.Second)
	refuses("만료", a.session())
}

// 로그인이 끝나는 세 가지와 계정이 지워지는 것. 화면을 연 뒤 어느 때에 끼어도 쓰지 않는다.
func loginEndings(w *web) map[string]func(who someone) error {
	return map[string]func(who someone) error{
		"로그아웃": func(who someone) error { return w.accounts.EndSession(who.session()) },
		"중지":   func(who someone) error { return w.accounts.SetDisabled(who.ID, true) },
		"만료":   func(someone) error { w.later(listLife + time.Second); return nil },
	}
}

func TestWriteOwn_로그인을_확인한_뒤_쓰기_전에_끝나면_쓰지_않는다(t *testing.T) {
	for _, name := range []string{"로그아웃", "중지", "만료"} {
		t.Run(name, func(t *testing.T) {
			m := fact("되살릴 기억")
			w, _, a, _ := peopleWith(t, m)
			end := loginEndings(w)[name]
			before := w.memoryRows(a.User)
			err := w.server.spaces.writeOwn(a.session(), accountMark(a.ID), func(st *memory.Store, who memory.Who) error {
				if err := end(a); err != nil {
					t.Fatal(err)
				}
				return restores(m.ID)(st, who)
			})
			if !errors.Is(err, ErrNoSession) {
				t.Errorf("오류 %v", err)
			}
			sameRows(t, name, before, w.memoryRows(a.User))
		})
	}
}

// 다른 쓰기가 공간을 잠그고 있으면 로그인을 확인한 쓰기가 그 앞에서 기다린다. 기다리는 사이에 끝난 로그인으로는 쓰지 않는다.
func TestWriteOwn_잠금을_기다리는_동안_로그인이_끝나면_쓰지_않는다(t *testing.T) {
	m := fact("되살릴 기억")
	w, _, a, _ := peopleWith(t, m)
	before := w.memoryRows(a.User)
	for _, name := range []string{"로그아웃", "중지"} { // 시험의 시계는 함께 읽고 바꿀 수 없어 만료는 위에서만 본다
		t.Run(name, func(t *testing.T) {
			if err := w.accounts.SetDisabled(a.ID, false); err != nil {
				t.Fatal(err)
			}
			a.cookie = w.browser().login(a.Name, goodPassword)
			end := loginEndings(w)[name]
			done := make(chan error, 1)
			if err := w.server.spaces.with(a.Space, func(st *memory.Store) error {
				tx, err := st.DB().Begin() // 쓰기 잠금을 쥔다
				if err != nil {
					return err
				}
				defer tx.Rollback()
				opened := make(chan struct{})
				go func() {
					done <- w.server.spaces.writeOwn(a.session(), accountMark(a.ID), func(st *memory.Store, who memory.Who) error {
						close(opened) // 로그인 확인은 지났고, 쓰기는 아직이다
						return restores(m.ID)(st, who)
					})
				}()
				select {
				case <-opened:
				case err := <-done:
					return fmt.Errorf("쓰기가 기다리지 않았다: %w", err)
				}
				return end(a)
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrNoSession) {
				t.Errorf("오류 %v", err)
			}
			sameRows(t, name, before, w.memoryRows(a.User))
		})
	}
}

// 로그아웃과 쓰기가 정말로 겹칠 때: 답이 「됐다」면 쓴 것이 있고, 아니면 아무것도 없다.
func TestWriteOwn_로그아웃과_겹쳐도_답과_기억이_같다(t *testing.T) {
	m := fact("되살릴 기억")
	w, _, a, _ := peopleWith(t, m)
	wrote := 0
	for i := range 30 {
		a.cookie = w.browser().login(a.Name, goodPassword)
		before := w.memory(a.User, m.ID).Version
		var wrong, ended error
		together(
			func() {
				wrong = w.server.spaces.writeOwn(a.session(), accountMark(a.ID), func(st *memory.Store, who memory.Who) error {
					time.Sleep(time.Duration(i%5) * time.Millisecond)
					return restores(m.ID)(st, who)
				})
			},
			func() {
				time.Sleep(time.Duration(i%7) * time.Millisecond)
				ended = w.accounts.EndSession(a.session())
			})
		if ended != nil || wrong != nil && !errors.Is(wrong, ErrNoSession) {
			t.Fatal(wrong, ended)
		}
		changed := w.memory(a.User, m.ID).Version != before
		if changed != (wrong == nil) {
			t.Errorf("답 %v, 바뀜 %v", wrong, changed)
		}
		if changed {
			wrote++
		}
	}
	t.Logf("30번 가운데 %d번 썼다", wrote)
}

func TestWriteOwn_다른_계정으로_연_화면의_표시로는_쓰지_않는다(t *testing.T) {
	m := fact("두 계정에 옮긴 기억")
	w, admin, a, b := peopleWith(t, m)
	before := w.memoryRows(b.User)
	for name, mark := range map[string]string{"하영": accountMark(a.ID), "관리자": accountMark(admin.ID), "빈 값": "", "계정 id": b.ID} {
		err := w.server.spaces.writeOwn(b.session(), mark, func(st *memory.Store, who memory.Who) error {
			t.Errorf("%s의 표시로 열었다", name)
			return restores(m.ID)(st, who)
		})
		if !errors.Is(err, ErrOtherAccount) {
			t.Errorf("%s의 표시: %v", name, err)
		}
	}
	sameRows(t, "민서의 기억", before, w.memoryRows(b.User))
	if err := w.server.spaces.writeOwn(b.session(), accountMark(b.ID), restores(m.ID)); err != nil {
		t.Errorf("제 표시: %v", err) // 같은 쓰기가 제 표시로는 된다
	}
}

func TestAccountMark_계정마다_다르고_id를_알려_주지_않는다(t *testing.T) {
	a, b := accountMark("u-000000000001"), accountMark("u-000000000002")
	if len(a) != 12 || a == b || a != accountMark("u-000000000001") || strings.Contains(a, "000000000001") {
		t.Errorf("%q %q", a, b)
	}
}

func TestRoomOwn_쓰기와_같은_까닭으로_자리가_없다고_한다(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(w *web)
		want error
	}{
		"넉넉함":    {func(*web) {}, nil},
		"용량이 참":  {func(w *web) { w.limited(1) }, ErrFull},
		"디스크가 참": {func(w *web) { w.disk(leastFree - 1) }, ErrDiskLow},
		"재지 못함": {func(w *web) {
			w.server.spaces.free = func(string) (int64, error) { return 0, errors.New("statfs") }
		}, ErrNoMeasure},
	} {
		t.Run(name, func(t *testing.T) {
			m := fact("되살릴 기억")
			w, _, a, _ := peopleWith(t, m)
			before := w.memoryRows(a.User)
			c.set(w)
			if err := w.server.spaces.roomOwn(a.session()); !errors.Is(err, c.want) {
				t.Errorf("자리 %v, 바라는 것 %v", err, c.want)
			}
			err := w.server.spaces.writeOwn(a.session(), accountMark(a.ID), restores(m.ID))
			if !errors.Is(err, c.want) {
				t.Errorf("쓰기 %v, 바라는 것 %v", err, c.want)
			}
			if c.want != nil {
				sameRows(t, name, before, w.memoryRows(a.User))
			}
		})
	}
}

func TestOwn_기억이_없는_계정은_DB를_만들지_않고_없다고_한다(t *testing.T) {
	w := newPublicWeb(t)
	u := userWith(t, w.accounts, "하영", goodPassword)
	token := w.browser().login("하영", goodPassword).Value
	if some, err := w.server.spaces.anyOwn(token); some || err != nil {
		t.Errorf("%v %v", some, err)
	}
	if err := w.server.spaces.roomOwn(token); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Dir(w.spaceFile(u))); !os.IsNotExist(err) {
		t.Errorf("묻기만 했는데 폴더가 생겼다: %v", err)
	}
	device, _, _ := w.deviceOf("하영")
	w.save(device, "첫 기억", "주제")
	if some, err := w.server.spaces.anyOwn(token); !some || err != nil {
		t.Errorf("%v %v", some, err)
	}
}
