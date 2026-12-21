package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 발언 기록의 세션과 전체 글 해시(스키마 7, 계획 D1·T1, V-1·V-9). 발언은 모두 지어낸 중립 문구다.

type uttRow struct {
	id, host, session, full string
	at                      int64
}

func uttRowsOf(t *testing.T, s *Store) []uttRow {
	t.Helper()
	rows, err := s.DB().Query(`SELECT id, host, session, full_hash, at FROM utterances ORDER BY host, session, at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []uttRow
	for rows.Next() {
		var r uttRow
		if err := rows.Scan(&r.id, &r.host, &r.session, &r.full, &r.at); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func record(t *testing.T, s *Store, host, session, text string, at time.Time) {
	t.Helper()
	if err := s.RecordUtterance(host, session, text, at); err != nil {
		t.Fatal(err)
	}
}

// 요청 훅이 기록한 발언을 대화 기록에서 다시 읽어도 한 행이고, 두 번째 「응」은 at을 늦춘다. 이른 줄을 다시 읽어도
// at은 뒤로 가지 않는다.
func TestRecordUtterance_같은_호스트_세션_글은_한_행이고_at은_큰_값이다(t *testing.T) {
	s, c := newTestStore(t)
	t0 := c.t
	record(t, s, "claude", "s-1", "응", t0)
	shingles := countRows(t, s, "utterance_shingles")
	record(t, s, "claude", "s-1", "응", t0.Add(5*time.Minute))
	record(t, s, "claude", "s-1", "응.", t0.Add(time.Minute)) // 같은 낱말(문장부호만 다름), 더 이른 줄
	rows := uttRowsOf(t, s)
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].at != t0.Add(5*time.Minute).UnixMilli() || rows[0].session != "s-1" || rows[0].full == "" {
		t.Fatalf("row %+v", rows[0])
	}
	if n := countRows(t, s, "utterance_shingles"); n != shingles {
		t.Fatalf("shingles %d → %d", shingles, n)
	}
	// 대조는 늦춘 시각을 준다(확인으로 쓸 수 있다).
	if m, at, err := s.MatchQuote("claude", "s-1", "응"); err != nil || m != QuoteMatched || at != t0.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("match %s %d %v", m, at, err)
	}
}

func TestRecordUtterance_호스트나_세션이나_글이_다르면_다른_행이다(t *testing.T) {
	s, c := newTestStore(t)
	for _, r := range []struct{ host, session, text string }{
		{"claude", "s-1", "배포는 금요일 오후에 하지 마"},
		{"claude", "s-2", "배포는 금요일 오후에 하지 마"},
		{"codex", "s-1", "배포는 금요일 오후에 하지 마"},
		{"claude", "s-1", "배포는 목요일 오후에 하지 마"},
		{"claude", "", "배포는 금요일 오후에 하지 마"},
	} {
		record(t, s, r.host, r.session, r.text, c.t)
	}
	rows := uttRowsOf(t, s)
	if len(rows) != 5 {
		t.Fatalf("rows %+v", rows)
	}
	// 같은 소금이라 같은 글의 전체 해시는 호스트·세션과 관계없이 같고, 다른 글은 다르다.
	same, other := 0, 0
	for _, r := range rows {
		if r.full == rows[0].full {
			same++
		} else {
			other++
		}
	}
	if same != 4 || other != 1 {
		t.Fatalf("full hashes %+v", rows)
	}
}

// at은 받은 줄의 시각이다(읽은 시각이 아니다): 30일보다 오래된 줄은 기록돼도 대조에 쓰이지 않고 정리에서 지워진다.
func TestRecordUtterance_at은_준_줄의_시각이다(t *testing.T) {
	s, c := newTestStore(t)
	old := c.t.Add(-40 * 24 * time.Hour)
	record(t, s, "claude", "s-1", "로그 파일은 7일 지나면 지워도 돼", old)
	if rows := uttRowsOf(t, s); len(rows) != 1 || rows[0].at != old.UnixMilli() {
		t.Fatalf("rows %+v", rows)
	}
	if m, _, err := s.MatchQuote("", "", "로그 파일은 7일 지나면 지워도 돼"); err != nil || m != QuoteUnchecked {
		t.Fatalf("an old line matched: %s %v", m, err)
	}
	if n, err := s.PruneUtterances(UtteranceDays); err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
}

// 전체 글 해시는 조각 해시와 같은 DB 소금으로 만든다(V-9): 짧은 글도 소금 없는 해시로 드러나지 않고, DB마다 다르다.
func TestRecordUtterance_전체_글_해시는_DB_소금으로_만들어_원문이_드러나지_않는다(t *testing.T) {
	var fulls []string
	for range 2 {
		s, c := newTestStore(t)
		record(t, s, "claude", "s-1", "응", c.t)
		rows := uttRowsOf(t, s)
		if len(rows) != 1 {
			t.Fatalf("rows %+v", rows)
		}
		fulls = append(fulls, rows[0].full)
		for _, plain := range []string{"응", "f\x00응"} {
			sum := sha256.Sum256([]byte(plain))
			if rows[0].full == hex.EncodeToString(sum[:]) || rows[0].full == hex.EncodeToString(sum[:16]) {
				t.Fatalf("full_hash is an unsalted hash of %q", plain)
			}
		}
		if bytes.Contains([]byte(dumpRows(t, s)), []byte("응")) {
			t.Fatal("the text is kept in a table")
		}
	}
	if fulls[0] == fulls[1] {
		t.Fatalf("two DBs give the same full_hash %q", fulls[0])
	}
}

// 같은 DB를 따로 연 여러 연결이 같은 (호스트, 세션, 글)을 동시에 기록해도 한 행이고 at은 가장 늦은 것이다.
func TestRecordUtterance_같은_발언을_여러_연결이_동시에_기록해도_한_행이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	base := time.Date(2026, 10, 27, 10, 0, 0, 0, time.Local)
	const n = 8
	var stores []*Store
	for range n {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores = append(stores, s)
	}
	for round := range 5 { // 경합은 매번 다르게 엇갈리므로 여러 번 일으킨다
		text := "배포는 금요일 오후에 하지 말고 목요일까지 끝내 줘 " + string(rune('가'+round))
		roundAt := base.Add(time.Duration(round) * time.Hour)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if err := s.RecordUtterance("claude", "s-1", text, roundAt.Add(time.Duration(i)*time.Second)); err != nil {
					t.Error(err)
				}
			}()
		}
		close(start)
		wg.Wait()
		var rows int
		var at int64
		from := roundAt.UnixMilli()
		if err := stores[0].DB().QueryRow(`SELECT COUNT(*), ifnull(max(at), 0) FROM utterances WHERE at BETWEEN ? AND ?`,
			from, from+int64(n)*1000).Scan(&rows, &at); err != nil {
			t.Fatal(err)
		}
		if got := countRows(t, stores[0], "utterances"); got != round+1 {
			t.Fatalf("round %d: utterances %d", round, got)
		}
		if rows != 1 || at != roundAt.Add((n-1)*time.Second).UnixMilli() {
			t.Fatalf("round %d: rows %d at %d", round, rows, at)
		}
	}
	// 조각은 행마다 한 벌이다: 고아 조각이 없다.
	var orphans int
	if err := stores[0].DB().QueryRow(`SELECT COUNT(*) FROM utterance_shingles WHERE utterance_id NOT IN (SELECT id FROM utterances)`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("orphan shingles %d %v", orphans, err)
	}
}

// 세션이 비면 지금처럼 모든 세션과 대조하고, host가 비면 모든 호스트와 대조한다. 세션을 주면 그 세션의 발언만 본다.
func TestMatchQuote_세션과_호스트를_주면_그_발언만_대조한다(t *testing.T) {
	s, c := newTestStore(t)
	const said = "로그 파일은 7일 지나면 지워도 돼"
	record(t, s, "claude", "s-1", said, c.t)
	record(t, s, "codex", "s-9", "배포는 금요일 오후에 하지 마", c.t)
	for _, tc := range []struct {
		host, session string
		want          QuoteMatch
	}{
		{"", "", QuoteMatched},
		{"claude", "", QuoteMatched},
		{"", "s-1", QuoteMatched},
		{"claude", "s-1", QuoteMatched},
		{"codex", "", QuoteNotFound}, // 그 호스트의 발언은 있으나 이 말은 없다
		{"", "s-9", QuoteNotFound},
		{"claude", "s-2", QuoteUnchecked}, // 그 세션의 발언이 없다: 견줄 것이 없다
		{"other", "", QuoteUnchecked},
	} {
		m, _, err := s.MatchQuote(tc.host, tc.session, said)
		if err != nil || m != tc.want {
			t.Errorf("MatchQuote(%q, %q) = %s %v, want %s", tc.host, tc.session, m, err, tc.want)
		}
	}
}
