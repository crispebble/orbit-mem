package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
)

// 되살린 기록은 다시 알리기 전에 지워지지 않는다: 사본의 알림 상태(풀림, 알린 날)를 이어 쓰면 바로 다음 정리가 말없이 다시 지운다.

// releasedStore has one old injection record whose telling is over, so the next tidy removes it, and its clock.
func releasedStore(t *testing.T) (*Store, *clock, string) {
	t.Helper()
	s, c := newTestStore(t)
	SetRetentionPace(t, 2000, nil)
	injectAt(t, s, c, 60, "a")
	tidyOK(t, s, keepMonth)
	TellRetention(t, s, func(at time.Time) { c.t = at })
	return s, c, filepath.Join(t.TempDir(), "backups")
}

// keptAndToldAnew checks that tidies leave the brought back record until it was told all over again.
func keptAndToldAnew(t *testing.T, s *Store, c *clock) {
	t.Helper()
	if n := rowsOf(t, s, injectRows); n != 1 {
		t.Fatalf("되살린 기록 = %d", n)
	}
	for range 2 {
		if r := tidyOK(t, s, keepMonth); r.Totaled != 0 || rowsOf(t, s, injectRows) != 1 {
			t.Fatalf("되살린 기록을 말없이 지웠다: %+v", r)
		}
	}
	if st := statusOf(t, s, RetainInject); st.Released || len(st.ToldDays) != 0 || st.Waiting != 1 {
		t.Fatalf("상태 = %+v", st)
	}
	TellRetention(t, s, func(at time.Time) { c.t = at })
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
		t.Fatalf("다시 알렸는데 남았다: %+v", r)
	}
}

func TestRestore_알림을_마친_사본도_처음부터_다시_알린다(t *testing.T) {
	for name, copyOf := range map[string]func(t *testing.T, s *Store, dir string) string{
		"압축한 사본": packedCopy,
		"압축하지 않은 사본": func(t *testing.T, s *Store, dir string) string {
			path, err := s.Snapshot(dir, "before-import")
			if err != nil {
				t.Fatal(err)
			}
			return path
		},
	} {
		for _, released := range []bool{false, true} { // 사흘을 다 알린 상태와, 이미 풀린 상태
			t.Run(name, func(t *testing.T) {
				s, c, dir := releasedStore(t)
				if released {
					if _, err := s.changeRetention(RetainInject, func(e *retentionEntry) { e.Released = true }); err != nil {
						t.Fatal(err)
					}
				}
				cp := copyOf(t, s, dir)
				was, _ := os.ReadFile(cp)
				if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
					t.Fatalf("준비: %+v", r)
				}
				if _, err := s.Restore(cp, dir); err != nil {
					t.Fatal(err)
				}
				if now, _ := os.ReadFile(cp); string(now) != string(was) {
					t.Error("사본을 바꿨다")
				}
				if left := tempFiles(t, dir); len(left) != 0 {
					t.Errorf("임시 파일이 남았다: %v", left)
				}
				keptAndToldAnew(t, s, c)
			})
		}
	}
}

// 0.25.3이 만든 압축하지 않은 하루 사본에는 알림 상태가 없다. 지금 DB의 상태를 이어받지도 않는다.
func TestRestore_알림_상태가_없는_옛_사본도_처음부터_알린다(t *testing.T) {
	s, c, dir := releasedStore(t)
	snap, err := s.Snapshot(dir, "before-test")
	if err != nil {
		t.Fatal(err)
	}
	old, err := Open(snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.Exec(`DELETE FROM meta WHERE key=?`, metaRetention); err != nil {
		t.Fatal(err)
	}
	old.Close()
	cp := filepath.Join(dir, backup.DailyName(s.Now()))
	if err := os.Rename(snap, cp); err != nil {
		t.Fatal(err)
	}
	if r := tidyOK(t, s, keepMonth); r.Totaled != 1 {
		t.Fatalf("준비: %+v", r)
	}
	if _, err := s.Restore(cp, dir); err != nil {
		t.Fatal(err)
	}
	keptAndToldAnew(t, s, c)
}

// 복구를 되돌리려고 바꾸기 전 DB를 다시 되살려도 같다.
func TestRestore_바꾸기_전_사본으로_되돌려도_처음부터_알린다(t *testing.T) {
	s, c, dir := releasedStore(t)
	first, err := s.Snapshot(dir, "before-import")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Restore(first, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(r.Before, dir); err != nil {
		t.Fatal(err)
	}
	keptAndToldAnew(t, s, c)
}

func TestRestore_알림_상태를_비우지_못하면_아무것도_바꾸지_않는다(t *testing.T) {
	s, _, dir := releasedStore(t)
	if _, err := s.db.Exec(`CREATE TRIGGER no_clear BEFORE DELETE ON meta BEGIN SELECT RAISE(ABORT,'no'); END`); err != nil {
		t.Fatal(err)
	}
	cp, err := s.Snapshot(dir, "before-import")
	if err != nil {
		t.Fatal(err)
	}
	saveFact(t, s, "사본 뒤")
	_, err = s.Restore(cp, dir)
	if err == nil || !strings.Contains(err.Error(), "old records") {
		t.Fatalf("err = %v", err)
	}
	if n, _ := s.Count(); n != 1 {
		t.Fatalf("DB가 바뀌었다: 기억 %d개", n)
	}
	if left := tempFiles(t, dir); len(left) != 0 {
		t.Fatalf("임시 파일이 남았다: %v", left)
	}
}

// 정리가 배치 사이에 쉬는 동안 복구가 끼어들면, 복구 전에 풀린 것을 근거로 되살린 기록을 지우면 안 된다.
func TestRestore_도는_중인_정리도_되살린_기록을_지우지_않는다(t *testing.T) {
	for _, kind := range []string{RetainInject, RetainMarks} {
		t.Run(kind, func(t *testing.T) {
			s, c := newTestStore(t)
			now := c.t
			for range 6 {
				injectAt(t, s, c, 60, "a")
				c.t = now.AddDate(0, 0, -60)
				if err := s.MarkSession("claude", "a", MarkShown, NewID("m")); err != nil {
					t.Fatal(err)
				}
				c.t = now
			}
			tidyOK(t, s, keepMonth)
			count := map[string]string{RetainInject: injectRows, RetainMarks: `SELECT COUNT(*) FROM session_marks`}[kind]
			for d := range 3 { // 이 종류만 알린다
				c.t = now.AddDate(0, 0, d)
				if err := s.RetentionTold([]string{kind}); err != nil {
					t.Fatal(err)
				}
			}
			c.t = now.AddDate(0, 0, 7)
			dir := filepath.Join(t.TempDir(), "backups")
			cp, err := s.Snapshot(dir, "before-import")
			if err != nil {
				t.Fatal(err)
			}
			restored := false
			SetRetentionPace(t, 2, func() bool {
				if !restored {
					restored = true
					if _, err := s.Restore(cp, dir); err != nil {
						t.Error(err)
					}
				}
				return false
			})
			s.Tidy(keepMonth)
			if n := rowsOf(t, s, count); !restored || n != 6 {
				t.Fatalf("복구 %v, 남은 것 %d", restored, n)
			}
			if st := statusOf(t, s, kind); st.Released || len(st.ToldDays) != 0 || st.Last != nil {
				t.Fatalf("상태 = %+v", st)
			}
		})
	}
}
