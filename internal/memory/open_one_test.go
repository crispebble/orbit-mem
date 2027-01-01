package memory

import (
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

func reopened(t *testing.T, s *Store, unsynced bool) *OpenedOnce {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	path := s.Path()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	o, info, err := OpenOnce(path, unsynced)
	if err != nil || info.State != SchemaOK {
		t.Fatalf("%+v %v", info, err)
	}
	return o
}

// 이어 읽은 것만으로 잰 때가 원장을 모두 읽어 잰 때와 같다. 해 보고 무른 쓰기는 앞의 쓰기가 아니다. 연결을 바꾸면 처음부터 다시 읽으니, 한
// 연결을 잇달아 묻는 사이에 쓴다.
func TestOpenedOnce_이어_읽은_원장으로_잰_때가_모두_읽은_것과_같다(t *testing.T) {
	s, c := newTestStore(t)
	o := reopened(t, s, true)
	defer o.Close()
	var ids []string
	sent := c.t.Add(time.Hour).UnixMilli()
	write := func(n int, who string) {
		t.Helper()
		st := o.Store()
		defer st.Close()
		st.Now = func() time.Time { return c.t.Add(time.Duration(n*7%30) * time.Minute) } // 뒤에 적힌 줄이 더 이른 때일 수 있다
		in := lateSave(fmt.Sprint("사실 ", n%3), fmt.Sprint("글 ", n), "")
		in.Who.Connection = who
		m, _, err := st.SaveWith(in)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	same := func(n int, who string) {
		t.Helper()
		for _, id := range append([]string{"m-000000000000"}, ids...) {
			l := &Late{Op: lateOp, Memory: id, Made: c.t.UnixMilli()}
			st := o.Store()
			st.Now = func() time.Time { return c.t.Add(time.Hour) }
			got, gerr := o.LateAt(st, who, sent, l)
			want, werr := st.LateAt(who, sent, l)
			if err := errors.Join(gerr, werr, st.Close()); err != nil || got != want {
				t.Fatalf("%d째 뒤 %s %s: %d, 원하는 것 %d %v", n, who, id, got, want, err)
			}
		}
	}
	n := 0
	for _, who := range []string{"dev:a", "dev:b", "dev:a"} {
		for range 6 {
			same(n, who)
			if err := o.Try(func() error { write(40+n, who); return nil }); err != nil {
				t.Fatal(err)
			}
			ids = ids[:len(ids)-1]
			write(n, []string{"dev:a", "dev:b"}[n%2])
			n++
		}
		same(n, who)
	}
}

func TestStore_여러_op를_한_번에_물어도_하나씩_물은_것과_같다(t *testing.T) {
	for _, k := range lateKinds {
		for name, drop := range map[string]string{"모두": "", "원장만": `DELETE FROM save_requests`} {
			if k.silent && drop != "" {
				continue
			}
			t.Run(k.name+"/"+name, func(t *testing.T) {
				s, c := newTestStore(t)
				firstRun(t, s, c, k)
				if _, err := s.DB().Exec(drop); err != nil {
					t.Fatal(err)
				}
				none := "l-ffffffffffff"
				got, err := s.AppliedOf([]string{none, lateOp})
				if err != nil || !maps.Equal(got, map[string]bool{lateOp: true}) {
					t.Errorf("%v %v", got, err)
				}
				for _, op := range []string{none, lateOp} {
					if _, ok, err := opTx(s.DB(), op); err != nil || ok != got[op] {
						t.Errorf("%s: 하나씩 %v, 한 번에 %v %v", op, ok, got[op], err)
					}
				}
			})
		}
	}
}

// 부른 쪽이 틀렸어도 두 번 적용하지 않는다.
func TestLate_없다고_한_op가_있으면_적지_않고_오류다(t *testing.T) {
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			s, c := newTestStore(t)
			kase := firstRun(t, s, c, k)
			before := dumpOf(t, s, lateTables...)
			l := &Late{Op: lateOp, Memory: "m-0a1b2c3d4e5f", Unapplied: true, Seen: seenNow(t, s)}
			if err := asLate(s, l, c.t.Add(-time.Hour), c.t, kase.run); err == nil {
				t.Errorf("두 번 적용했다: %q", l.Outcome)
			}
			sameDump(t, before, dumpOf(t, s, lateTables...))
		})
	}
}
