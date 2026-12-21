package transcript

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 대화 기록 읽기와 읽은 위치(계획 T2·D2, 명세 V-3·V-6·V-9·V-10). DB와 기록 파일은 모두 t.TempDir() 안에 만든다.

const host = "claude"

func newStore(t *testing.T, path string) *memory.Store {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return now }
	t.Cleanup(func() { s.Close() })
	return s
}

func testStore(t *testing.T) *memory.Store {
	t.Helper()
	return newStore(t, filepath.Join(t.TempDir(), "memory.db"))
}

// said is a line a person typed at minute m of the test day.
func said(text string, m int) []byte {
	return userLine(map[string]any{"timestamp": now.Add(time.Duration(m-60) * time.Minute).Format(time.RFC3339Nano),
		"message": map[string]any{"role": "user", "content": text}})
}

// filler is a tool result line of about n bytes (most of a record).
func filler(n int) []byte {
	return line(map[string]any{"type": "user", "toolUseResult": "x", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": strings.Repeat("가", n/3)}}}})
}

func writeLines(t *testing.T, path string, lines ...[]byte) {
	t.Helper()
	var b bytes.Buffer
	for _, l := range lines {
		b.Write(l)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

func uttCount(t *testing.T, s *memory.Store) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM utterances`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func matched(t *testing.T, s *memory.Store, session, quote string) bool {
	t.Helper()
	m, _, err := s.MatchQuote(host, session, quote)
	if err != nil {
		t.Fatal(err)
	}
	return m == memory.QuoteMatched
}

func mustRead(t *testing.T, r Reader, s *memory.Store, session, path string) Result {
	t.Helper()
	res, err := r.Read(s, host, session, path)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// 고정 자료를 모두 이어 붙인 기록을 읽으면 사람 글 다섯(직접 친 글 둘, 카드 답 둘, 작업 도중 글 하나)만 세션과 함께 남고, 다른
// 줄의 글은 하나도 남지 않는다(V-2·V-3·V-4). 사용자 말 대조가 그 다섯을 사용자 말로 확정한다.
func TestTranscriptRead_고정_자료를_이은_기록에서_사람_글만_남긴다(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	var all [][]byte
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".jsonl")
		switch {
		case strings.HasPrefix(name, "03a"):
			all = append(all, askLine("id12"))
		case strings.HasPrefix(name, "03b"):
			all = append(all, askLine("id25"))
		}
		all = append(all, fixture(t, name)...)
	}
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, all...)
	s := testStore(t)
	res := mustRead(t, Reader{}, s, "s-1", path)
	if !res.Applied || res.Heard != 5 {
		t.Fatalf("result %+v", res)
	}
	if n := uttCount(t, s); n != 5 {
		t.Fatalf("utterances %d, want 5", n)
	}
	for _, q := range []string{"가린 말 01 249 자리 글이다", "가린 말 02 16 자리 글이다", "가린 말 03a 10 자리 글이다",
		"가린 말 03b 25 자리 글이다", "가린 말 04 21 자리 글이다"} {
		if !matched(t, s, "s-1", q) {
			t.Errorf("%q not recorded", q)
		}
	}
	// 거른 줄의 글(도구 결과, 서브에이전트 일 설명, -p 글, 이어받은 대화의 sdk 줄, 압축 요약)은 대조되지 않는다.
	for _, q := range []string{"가린 말 05 21 자리 글이다", "가린 말 09b 456 자리 글이다", "가린 말 04b 27 자리 글이다",
		"가린 말 11 53 자리 글이다", "This session is being continued 가린 말 08 18431 자리 글이다"} {
		if matched(t, s, "s-1", q) {
			t.Errorf("%q recorded", q)
		}
	}
	// 원문은 DB 어디에도 없다(조각 해시와 읽은 위치만).
	db, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(db, []byte("가린 말 01 249")) {
		t.Fatal("the DB holds the words")
	}
}

// 첫 읽기(읽은 위치 없음)는 파일 끝에서 상한만큼만 거슬러 읽는다: 상한 앞의 발언은 남지 않고 최근 발언은 남는다. 상한이
// 줄 가운데에 걸리면 그 줄은 건너뛴다(반쪽 줄을 풀지 않는다). 읽은 위치는 파일 끝이다.
func TestTranscriptRead_첫_읽기는_끝에서_상한만큼만_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	early, late := said("상한 앞에 있던 오래된 요청이다", 1), said("상한 안에 든 최근 요청이다", 50)
	writeLines(t, path, early, filler(6000), late)
	st, _ := os.Stat(path)
	s := testStore(t)
	r := Reader{FirstBytes: int64(len(late)) + 3000} // 끝 줄과 채움 줄의 일부
	res := mustRead(t, r, s, "s-1", path)
	if !res.Applied || res.Heard != 1 || res.To != st.Size() {
		t.Fatalf("result %+v (size %d)", res, st.Size())
	}
	if matched(t, s, "s-1", "상한 앞에 있던 오래된 요청이다") || !matched(t, s, "s-1", "상한 안에 든 최근 요청이다") {
		t.Fatal("wrong part read")
	}
	cur, found, err := s.TranscriptCursor(host, "s-1")
	if err != nil || !found || cur.Path != path || cur.Offset != st.Size() || cur.Anchor == "" || strings.Contains(cur.Anchor, "최근") {
		t.Fatalf("cursor %+v %v %v", cur, found, err)
	}
}

// 이어 읽기는 읽은 위치 뒤의 새 줄만 읽고, 같은 줄을 두 번 세지 않는다. 새 줄이 없으면 아무것도 쓰지 않는다.
func TestTranscriptRead_이어_읽기는_새_줄만_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, said("첫 번째 요청은 이것이다", 1))
	s := testStore(t)
	r := Reader{}
	if res := mustRead(t, r, s, "s-1", path); !res.Applied || res.Heard != 1 {
		t.Fatalf("first %+v", res)
	}
	before, _, _ := s.TranscriptCursor(host, "s-1")
	if res := mustRead(t, r, s, "s-1", path); res.Applied || res.Heard != 0 {
		t.Fatalf("nothing new %+v", res)
	}
	if after, _, _ := s.TranscriptCursor(host, "s-1"); after != before {
		t.Fatalf("cursor changed with nothing new: %+v → %+v", before, after)
	}
	appendBytes(t, path, append(append(said("두 번째 요청은 저것이다", 2), '\n'), append(queuedLine(nil, nil), '\n')...))
	res := mustRead(t, r, s, "s-1", path)
	if !res.Applied || res.Heard != 2 || res.From != before.Offset {
		t.Fatalf("second %+v", res)
	}
	if n := uttCount(t, s); n != 3 {
		t.Fatalf("utterances %d", n)
	}
}

// 쓰는 중인 마지막 줄(줄바꿈 없음)은 읽지 않고 다음 읽기에서 온전한 줄로 읽는다.
func TestTranscriptRead_덜_쓴_마지막_줄은_다음에_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, said("앞서 다 쓴 요청이다", 1))
	full := said("쓰는 중이던 요청이 이제 끝났다", 2)
	appendBytes(t, path, full[:len(full)/2])
	s := testStore(t)
	res := mustRead(t, Reader{}, s, "s-1", path)
	if res.Heard != 1 {
		t.Fatalf("first %+v", res)
	}
	appendBytes(t, path, append(full[len(full)/2:], '\n'))
	if res := mustRead(t, Reader{}, s, "s-1", path); res.Heard != 1 || !matched(t, s, "s-1", "쓰는 중이던 요청이 이제 끝났다") {
		t.Fatalf("second %+v", res)
	}
}

// 읽은 위치의 줄이 바뀌었으면(파일이 새로 쓰였거나 줄었다) 끝에서 상한만큼 다시 읽는다. 같은 글은 세션마다 한 행이라 다시 읽어도
// 늘지 않는다. 경로가 바뀌어도(대화 기록이 옮겨졌다) 새 파일을 끝에서 읽는다.
func TestTranscriptRead_파일이_바뀌면_끝에서_다시_읽는다(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s-1.jsonl")
	writeLines(t, path, said("처음 파일의 요청이다", 1), said("처음 파일의 두 번째 요청이다", 2))
	s := testStore(t)
	mustRead(t, Reader{}, s, "s-1", path)
	writeLines(t, path, said("처음 파일의 요청이다", 1), said("새로 쓰인 파일의 다른 요청이다", 3)) // 길이가 다르다
	res := mustRead(t, Reader{}, s, "s-1", path)
	if !res.Applied || res.From != 0 || res.Heard != 2 {
		t.Fatalf("rewritten %+v", res)
	}
	if n := uttCount(t, s); n != 3 {
		t.Fatalf("utterances %d", n)
	}
	// 같은 길이로 다시 쓰였어도 표지가 다르면 안다.
	writeLines(t, path, said("처음 파일의 요청이다", 1), said("새로 쓰인 파일의 다른 요청이야", 3))
	if res := mustRead(t, Reader{}, s, "s-1", path); res.From != 0 || res.Heard != 2 {
		t.Fatalf("same size %+v", res)
	}
	moved := filepath.Join(dir, "moved", "s-1.jsonl")
	os.MkdirAll(filepath.Dir(moved), 0o700)
	writeLines(t, moved, said("옮긴 곳의 요청이다", 4))
	if res := mustRead(t, Reader{}, s, "s-1", moved); !res.Applied || res.Heard != 1 {
		t.Fatalf("moved %+v", res)
	}
	if cur, _, _ := s.TranscriptCursor(host, "s-1"); cur.Path != moved {
		t.Fatalf("cursor %+v", cur)
	}
}

// 새 줄이 읽기 상한보다 많으면 최근 쪽(끝에서 상한만큼)을 읽는다: 사용자가 곧 인용할 말은 최근 말이다.
func TestTranscriptRead_새_줄이_상한보다_많으면_끝부터_읽는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, said("처음에 읽은 요청이다", 1))
	s := testStore(t)
	r := Reader{ReadBytes: 2000}
	mustRead(t, r, s, "s-1", path)
	late := said("한참 뒤의 최근 요청이다", 50)
	var b bytes.Buffer
	for _, l := range [][]byte{said("중간에 묻힌 요청이다", 2), filler(5000), late} {
		b.Write(l)
		b.WriteByte('\n')
	}
	appendBytes(t, path, b.Bytes())
	res := mustRead(t, r, s, "s-1", path)
	if !res.Applied || res.Heard != 1 || !matched(t, s, "s-1", "한참 뒤의 최근 요청이다") || matched(t, s, "s-1", "중간에 묻힌 요청이다") {
		t.Fatalf("result %+v", res)
	}
}

// 경로가 없거나(빈 값, 상대 경로), 파일이 아직 없거나(세션 첫 요청 때), 일반 파일이 아니거나, 세션을 모르면 오류 없이
// 건너뛴다(V-10). 아무것도 쓰지 않는다.
func TestTranscriptRead_경로가_없거나_못_읽으면_건너뛴다(t *testing.T) {
	dir := t.TempDir()
	s := testStore(t)
	writeLines(t, filepath.Join(dir, "ok.jsonl"), said("세션을 모르면 읽지 않는 요청", 1))
	empty := filepath.Join(dir, "empty.jsonl")
	os.WriteFile(empty, nil, 0o600)
	for _, c := range []struct{ session, path string }{
		{"s-1", ""},
		{"s-1", "relative/s-1.jsonl"},
		{"s-1", filepath.Join(dir, "not-yet.jsonl")},
		{"s-1", dir},
		{"s-1", empty},
		{"", filepath.Join(dir, "ok.jsonl")},
	} {
		res, err := Reader{}.Read(s, host, c.session, c.path)
		if err != nil || res.Applied || res.Heard != 0 {
			t.Errorf("%q %q: %+v %v", c.session, c.path, res, err)
		}
		if err := (Reader{}).Record(s, host, c.session, c.path); err != nil {
			t.Errorf("record %q: %v", c.path, err)
		}
	}
	var n int
	s.DB().QueryRow(`SELECT count(*) FROM transcript_cursors`).Scan(&n)
	if n != 0 || uttCount(t, s) != 0 {
		t.Fatalf("cursors %d utterances %d", n, uttCount(t, s))
	}
}

// 두 프로세스(요청 훅 둘, 또는 훅과 MCP 서버)가 같은 기록을 함께 읽어도 한 구간은 한 번만 반영된다. 경합은 매번 다르게
// 엇갈리므로 여러 번 일으킨다.
func TestTranscriptRead_여러_프로세스가_함께_읽어도_한_번만_반영된다(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "memory.db")
	const n = 6
	var stores []*memory.Store
	for range n {
		stores = append(stores, newStore(t, db))
	}
	path := filepath.Join(dir, "s-1.jsonl")
	writeLines(t, path, said("경합 전에 쓴 요청이다", 0))
	for round := range 5 {
		appendBytes(t, path, append(said(fmt.Sprintf("경합 회차 %d 에 쓴 요청이다", round), round+1), '\n'))
		var wg sync.WaitGroup
		var mu sync.Mutex
		applied := 0
		start := make(chan struct{})
		for _, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := Reader{}.Read(s, host, "s-1", path)
				if err != nil {
					t.Error(err)
					return
				}
				if res.Applied {
					mu.Lock()
					applied++
					mu.Unlock()
				}
			}()
		}
		close(start)
		wg.Wait()
		if applied != 1 {
			t.Fatalf("round %d: %d readers applied", round, applied)
		}
		if got := uttCount(t, stores[0]); got != round+2 {
			t.Fatalf("round %d: utterances %d", round, got)
		}
	}
}

// 요청 훅이 그 세션에 이미 기록한 요청을 대화 기록에서 다시 읽어도 한 행이다(V-6). 다른 세션(이어받은 대화의 새 세션)은
// 따로 기록된다.
func TestTranscriptRead_요청_훅이_기록한_발언은_다시_기록하지_않는다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, said("로그 파일은 7일 지나면 지워도 돼", 1))
	s := testStore(t)
	if err := s.RecordUtterance(host, "s-1", "로그 파일은 7일 지나면 지워도 돼", now); err != nil {
		t.Fatal(err)
	}
	if res := mustRead(t, Reader{}, s, "s-1", path); !res.Applied || res.Heard != 1 {
		t.Fatalf("result %+v", res)
	}
	if n := uttCount(t, s); n != 1 {
		t.Fatalf("utterances %d", n)
	}
	if res := mustRead(t, Reader{}, s, "s-2", path); !res.Applied || uttCount(t, s) != 2 {
		t.Fatalf("other session %+v", res)
	}
}

// 첫 읽기가 끝에서 상한만큼만 읽어도 파일 머리의 derived-from 줄로 앞 세션을 남긴다. 한 번 남긴 앞 세션은 뒤 읽기가 지우지
// 않는다.
func TestTranscriptRead_앞_세션을_읽은_위치에_남긴다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-new.jsonl")
	derived := line(map[string]any{"type": "derived-from", "v": 1, "sessionId": "s-new",
		"sessions": []any{map[string]any{"id": "s-old", "via": "clear"}}})
	late := said("지운 뒤에 새로 한 요청이다", 50)
	writeLines(t, path, line(map[string]any{"type": "custom-title"}), derived, filler(8000), late)
	s := testStore(t)
	res := mustRead(t, Reader{FirstBytes: int64(len(late)) + 100}, s, "s-new", path)
	if !res.Applied || res.Heard != 1 {
		t.Fatalf("result %+v", res)
	}
	cur, _, _ := s.TranscriptCursor(host, "s-new")
	if cur.ParentSession != "s-old" || cur.ParentVia != "clear" {
		t.Fatalf("cursor %+v", cur)
	}
	appendBytes(t, path, append(said("이어서 한 요청이다", 51), '\n'))
	mustRead(t, Reader{}, s, "s-new", path)
	if cur, _, _ := s.TranscriptCursor(host, "s-new"); cur.ParentSession != "s-old" || cur.ParentVia != "clear" {
		t.Fatalf("parent lost: %+v", cur)
	}
}

// 기록 쓰기가 실패하면 오류를 돌려주고 위치는 그대로다(다음 읽기가 다시 읽는다). 호출자(요청 훅)는 이 오류를 버린다.
func TestTranscriptRead_기록을_못_쓰면_오류이고_위치는_그대로다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, said("기록되지 못할 요청이다", 1))
	s := testStore(t)
	if _, err := s.DB().Exec(`CREATE TRIGGER no_utt BEFORE INSERT ON utterances BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := (Reader{}).Read(s, host, "s-1", path); err == nil {
		t.Fatal("no error")
	}
	if _, found, _ := s.TranscriptCursor(host, "s-1"); found {
		t.Fatal("cursor moved")
	}
}
