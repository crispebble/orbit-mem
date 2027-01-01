package memory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 읽지 못하는 갈라짐 표시가 있어도 쓰기는 된다: 그 기억의 것도, 표시를 모두 훑는 다른 기억의 것도. 깨진 표시는 열린 채로 남고, 읽히는 표시는
// 보통 때처럼만 닫힌다.

var brokenMarks = map[string]string{
	"표시의 note": `UPDATE audit_flags SET note='{' WHERE id=?`,
	"표시의 때":    `UPDATE audit_flags SET at='x' WHERE id=?`,
	"진 글의 버전":  `UPDATE memory_versions SET snapshot='{' WHERE version=(SELECT json_extract(note,'$.lost') FROM audit_flags WHERE id=?1) AND memory_id=(SELECT memory_id FROM audit_flags WHERE id=?1)`,
	"기억의 이력":   `UPDATE memory_versions SET at='x' WHERE memory_id=(SELECT memory_id FROM audit_flags WHERE id=?)`,
	"원장의 줄":    `UPDATE ledger SET at='x' WHERE targets LIKE (SELECT '%'||memory_id||'%' FROM audit_flags WHERE id=?)`,
}

func splitMemory(t *testing.T, s *Store, mark string) (id string) {
	t.Helper()
	must(t, s.db.QueryRow(`SELECT memory_id FROM audit_flags WHERE id=?`, mark).Scan(&id))
	return id
}

func TestSplits_읽지_못한_표시가_쓰기를_막지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	lost := "포트는 8080이다. 시간 제한은 30초다" // manySplits의 밀린 글
	// late는 seen을 보고 body로 고친 늦은 쓰기다. 지금 글을 모르고 쓴 것이라 표시를 살핀다.
	late := func(t *testing.T, s *Store, id, seen, body string, splits ...string) error {
		t.Helper()
		m := mustGet(t, s, id)
		mine := ContentOf(m)
		m.Body, mine.Body = seen, body
		at := s.Now()
		l := &Late{Op: "l-44440000" + id[len(id)-4:], Seen: map[string]Basis{id: {Content: ContentOf(m), At: m.UpdatedAt}}, Mine: map[string]Content{id: mine}, Splits: splits}
		return asLate(s, l, at, at, bodyEdit(id, body))
	}
	writes := map[string]struct {
		of     int // 몇째 기억에 쓰는지. 1이 깨진 표시의 것이다
		run    func(t *testing.T, s *Store, id string, mark string) error
		closes bool // 읽히는 표시였으면 닫는다
	}{
		"고침":          {1, func(_ *testing.T, s *Store, id, _ string) error { return bodyEdit(id, "새 글")(s) }, false},
		"진 글로 고침":     {1, func(_ *testing.T, s *Store, id, _ string) error { return bodyEdit(id, lost)(s) }, true},
		"다른 기억을 고침":   {0, func(_ *testing.T, s *Store, id, _ string) error { return bodyEdit(id, "새 글")(s) }, false},
		"다른 기억을 진 글로": {0, func(_ *testing.T, s *Store, id, _ string) error { return bodyEdit(id, lost)(s) }, true},
		"치움": {1, func(_ *testing.T, s *Store, id, _ string) error {
			_, _, err := s.UpdateWith(UpdateInput{ID: id, State: ptr(StateRemoved)})
			return err
		}, true}, // 현재값이 아닌 기억의 표시는 읽지 않고 닫는다
		"되돌리기": {1, func(t *testing.T, s *Store, id, _ string) error {
			return reverting(changeBy(t, s, bodyEdit(id, "되돌릴 글")))(s)
		}, false},
		"다른 기억의 되돌리기": {0, func(t *testing.T, s *Store, id, _ string) error {
			return reverting(changeBy(t, s, bodyEdit(id, "되돌릴 글")))(s)
		}, false},
		"다른 기억의 늦은 고침": {0, func(t *testing.T, s *Store, id, _ string) error {
			return late(t, s, id, "포트는 8080이다", "늦은 글")
		}, false},
		"다른 기억의 본 늦은 고침": {0, func(t *testing.T, s *Store, id, mark string) error {
			return late(t, s, id, "포트는 8080이다", "늦은 글", mark)
		}, true},
		"깨진 표시를 둔 늦은 고침": {1, func(t *testing.T, s *Store, id, _ string) error {
			return late(t, s, id, "포트는 8080이다", "늦은 글")
		}, false},
		"다른 기억의 진 글을 이은 늦은 고침": {0, func(t *testing.T, s *Store, id, _ string) error { return late(t, s, id, lost, "늦은 글") }, true},
		"깨진 표시를 둔 늦은 이은 고침":    {1, func(t *testing.T, s *Store, id, _ string) error { return late(t, s, id, lost, "늦은 글") }, true},
		"다른 기억의 늦은 되돌리기": {0, func(t *testing.T, s *Store, id, _ string) error {
			change := changeBy(t, s, bodyEdit(id, "되돌릴 글"))
			at := s.Now()
			l := &Late{Op: "l-555500000001", Seen: map[string]Basis{id: {Content: ContentOf(mustGet(t, s, id)), At: mustGet(t, s, id).UpdatedAt}}, Undone: []string{change}}
			return asLate(s, l, at, at, reverting(change))
		}, false},
	}
	for broken, breaks := range brokenMarks {
		for name, w := range writes {
			beyond := broken == "기억의 이력" || broken == "원장의 줄" // 표시는 읽히고, 그것이 가리키는 것이 깨졌다
			if beyond && strings.HasPrefix(name, "깨진 표시를 둔 늦은") || broken == "원장의 줄" && strings.Contains(name, "되돌리기") {
				continue // 늦은 쓰기는 그 기억의 이력과 원장을, 되돌리기는 원장을 스스로 읽는다
			}
			t.Run(broken+"/"+name, func(t *testing.T) {
				s, c := newTestStore(t)
				marks := manySplits(t, s, 3)
				c.t = c.t.Add(time.Hour)
				_, err := s.db.Exec(breaks, marks[1])
				must(t, err)
				id := splitMemory(t, s, marks[w.of])
				if err := w.run(t, s, id, marks[w.of]); err != nil {
					t.Fatalf("쓰지 못했다: %v", err)
				}
				for i, mark := range marks {
					want := w.closes && i == w.of && (i != 1 || name == "치움" || beyond)
					var closed bool
					must(t, s.db.QueryRow(`SELECT resolved_at<>0 FROM audit_flags WHERE id=?`, mark).Scan(&closed))
					if closed != want {
						t.Errorf("%d째 표시: 닫힘 %v, 바란 것 %v", i, closed, want)
					}
				}
			})
		}
	}
}

// 진 글의 표시를 읽지 못하면, 그 글을 되돌리는 늦은 쓰기가 그사이 이긴 남의 글을 덮지 않는다. 되돌린 글도 잃지 않는다.
func TestLate_표시를_읽지_못해도_진_글의_되돌리기가_이긴_글을_덮지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for _, broken := range []string{"표시의 note", "표시의 때"} {
		t.Run(broken, func(t *testing.T) {
			s, c := newTestStore(t)
			seedMemory(t, s, oldID, fact("기억", "바탕", ""))
			w := goOffline(t, s, c, 2)
			first := w.pcs[0].writes(h10, "", []string{oldID}, bodyEdit(oldID, "A의 첫 글"))
			second := w.pcs[0].writes(h11, "", []string{oldID}, bodyEdit(oldID, "A의 둘째 글"))
			undo := w.pcs[0].writes(h13, "", []string{oldID}, reverting(second.late.Op))
			theirs := w.pcs[1].writes(h12, "", []string{oldID}, bodyEdit(oldID, "B의 글"))
			c.t = c.t.Add(24 * time.Hour)
			for _, op := range []*offlineWrite{first, second, theirs} {
				w.mustSend(op)
			}
			mark := splitOf(t, s, oldID)
			_, err := s.db.Exec(brokenMarks[broken], mark)
			must(t, err)
			l := &Late{Op: undo.late.Op, Seen: undo.late.Seen, Mine: undo.late.Mine, Undone: undo.late.Undone, Splits: undo.late.Splits}
			must(t, asLate(s, l, undo.made, c.t, undo.run))
			bodyIs(oldID, "B의 글")(t, s)
			open, _ := s.OpenSplits(nil)
			var texts []string
			for _, one := range open[oldID] {
				if texts = append(texts, one.Lost.Body); one.Lost.Body == "A의 첫 글" && one.Base.At != -1 {
					t.Errorf("모르는 공통 글을 안다고 한다: %+v", one.Base)
				}
			}
			if !slices.Contains(texts, "A의 첫 글") {
				t.Errorf("되돌려 돌아온 글의 표시가 없다: %q", texts)
			}
		})
	}
}
