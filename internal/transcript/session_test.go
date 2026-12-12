package transcript

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 지금 세션 찾기와 저장 순간 따라잡기(계획 T3, 결정 「기록의 이어짐으로 따라가기」, 명세 V-5·V-10). 기록 파일과 DB는 모두
// t.TempDir() 안에 만든다.

func derivedFrom(id, via string) []byte {
	return line(map[string]any{"type": "derived-from", "sessions": []any{map[string]any{"id": id, "via": via}}})
}

// readAs reads path once for session so the cursor table holds it (the hooks' read).
func readAs(t *testing.T, s *memory.Store, session, path string) {
	t.Helper()
	mustRead(t, Reader{}, s, session, path)
}

func current(t *testing.T, s *memory.Store, session string) (string, string, error) {
	t.Helper()
	return Reader{}.Current(s, host, session)
}

func TestCurrent_이어진_세션이_없으면_그_세션과_그_기록이다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("첫 세션에서 한 말입니다", 1))
	readAs(t, s, "A", a)
	writeLines(t, filepath.Join(dir, "X.jsonl"), said("다른 대화", 2)) // 같은 폴더의 상관없는 기록
	cur, trail, err := current(t, s, "A")
	if err != nil || cur != "A" || trail != a {
		t.Fatalf("got %q %q %v", cur, trail, err)
	}
}

func TestCurrent_표의_clear_이음을_끝까지_따라간다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a, b, c := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl"), filepath.Join(dir, "C.jsonl")
	writeLines(t, a, said("처음 세션", 1))
	writeLines(t, b, derivedFrom("A", "clear"), said("두 번째 세션", 2))
	writeLines(t, c, derivedFrom("B", "compact"), said("세 번째 세션", 3))
	for _, x := range []struct{ s, p string }{{"A", a}, {"B", b}, {"C", c}} {
		readAs(t, s, x.s, x.p)
	}
	cur, trail, err := current(t, s, "A")
	if err != nil || cur != "C" || trail != c {
		t.Fatalf("got %q %q %v", cur, trail, err)
	}
}

// fork·resume은 새 프로세스가 새 id로 뜬다: A의 서버가 따라갈 대화가 아니다.
func TestCurrent_fork와_resume_이음은_따르지_않는다(t *testing.T) {
	for _, via := range []string{"fork", "resume", "launch"} {
		t.Run(via, func(t *testing.T) {
			s, dir := testStore(t), t.TempDir()
			a, b := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl")
			writeLines(t, a, said("처음 세션", 1))
			writeLines(t, b, derivedFrom("A", via), said("이어받은 대화", 2))
			readAs(t, s, "A", a)
			readAs(t, s, "B", b)
			cur, trail, err := current(t, s, "A")
			if err != nil || cur != "A" || trail != a {
				t.Fatalf("got %q %q %v", cur, trail, err)
			}
		})
	}
}

// 새 세션의 첫 훅 때는 표에 아직 없다: A의 기록 폴더에서 derived-from이 A를 가리키는 파일을 찾는다.
func TestCurrent_표에_없으면_폴더의_derived_from을_훑는다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	s.Now = time.Now // 폴더 훑기는 위치 표의 시각과 파일 시각을 견준다
	a, b := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl")
	writeLines(t, a, said("처음 세션", 1))
	readAs(t, s, "A", a)
	writeLines(t, b, line(map[string]any{"type": "system"}), derivedFrom("A", "clear"), said("새 세션의 말", 2))
	cur, trail, err := current(t, s, "A")
	if err != nil || cur != "B" || trail != b {
		t.Fatalf("got %q %q %v", cur, trail, err)
	}
}

// 안전 실패: 이어진 세션이 둘이면 어느 쪽인지 추측하지 않는다.
func TestCurrent_후보가_둘이면_확정하지_않는다(t *testing.T) {
	t.Run("폴더", func(t *testing.T) {
		s, dir := testStore(t), t.TempDir()
		s.Now = time.Now
		a := filepath.Join(dir, "A.jsonl")
		writeLines(t, a, said("처음 세션", 1))
		readAs(t, s, "A", a)
		writeLines(t, filepath.Join(dir, "B.jsonl"), derivedFrom("A", "clear"), said("하나", 2))
		writeLines(t, filepath.Join(dir, "C.jsonl"), derivedFrom("A", "clear"), said("둘", 3))
		if cur, trail, err := current(t, s, "A"); !errors.Is(err, ErrSessionUnsure) || cur != "" || trail != "" {
			t.Fatalf("got %q %q %v", cur, trail, err)
		}
	})
	t.Run("표", func(t *testing.T) {
		s, dir := testStore(t), t.TempDir()
		a, b, c := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl"), filepath.Join(dir, "C.jsonl")
		writeLines(t, a, said("처음 세션", 1))
		writeLines(t, b, derivedFrom("A", "clear"), said("하나", 2))
		writeLines(t, c, derivedFrom("A", "compact"), said("둘", 3))
		for _, x := range []struct{ s, p string }{{"A", a}, {"B", b}, {"C", c}} {
			readAs(t, s, x.s, x.p)
		}
		if _, _, err := current(t, s, "A"); !errors.Is(err, ErrSessionUnsure) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("고리", func(t *testing.T) {
		s, dir := testStore(t), t.TempDir()
		a, b := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl")
		writeLines(t, a, derivedFrom("B", "clear"), said("처음 세션", 1))
		writeLines(t, b, derivedFrom("A", "clear"), said("하나", 2))
		readAs(t, s, "A", a)
		readAs(t, s, "B", b)
		if _, _, err := current(t, s, "A"); !errors.Is(err, ErrSessionUnsure) {
			t.Fatalf("err %v", err)
		}
	})
}

func TestCurrent_읽은_기록이_없으면_빈_결과다(t *testing.T) {
	s := testStore(t)
	for _, session := range []string{"", "A"} {
		if cur, trail, err := current(t, s, session); err != nil || cur != "" || trail != "" {
			t.Fatalf("%q: got %q %q %v", session, cur, trail, err)
		}
	}
}

// 오래된 파일(부모를 마지막으로 읽기 한참 전에 바뀐 것)은 /clear 뒤 생긴 파일일 수 없다: 열지 않는다.
func TestCurrent_부모를_읽기_전에_바뀐_파일은_훑지_않는다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a, b := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl")
	writeLines(t, a, said("처음 세션", 1))
	writeLines(t, b, derivedFrom("A", "clear"), said("옛 파일", 2))
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(b, old, old); err != nil {
		t.Fatal(err)
	}
	s.Now = time.Now // 위치 표의 updated_at이 실제 시각이어야 파일 시각과 견줄 수 있다
	readAs(t, s, "A", a)
	if cur, _, err := current(t, s, "A"); err != nil || cur != "A" {
		t.Fatalf("got %q %v", cur, err)
	}
}

// 저장 순간 따라잡기(V-5): /clear 뒤 새 세션에서 한 말을 옛 id로 따라가 새 세션의 발언으로 남긴다.
func TestCatchUp_새_세션의_말을_새_세션으로_기록한다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	s.Now = time.Now // 폴더 훑기는 위치 표의 시각과 파일 시각을 견준다
	a, b := filepath.Join(dir, "A.jsonl"), filepath.Join(dir, "B.jsonl")
	writeLines(t, a, said("처음 세션에서 한 말입니다", 1))
	readAs(t, s, "A", a)
	writeLines(t, b, derivedFrom("A", "clear"), said("새 세션에서 배포는 금요일에 하지 말자고 했어", 2))
	if matched(t, s, "", "배포는 금요일에 하지 말자고 했어") {
		t.Fatal("matched before the catch-up")
	}
	got, err := Reader{}.CatchUp(s, host, "A")
	if err != nil || !got {
		t.Fatalf("catch-up %v %v", got, err)
	}
	if !matched(t, s, "B", "배포는 금요일에 하지 말자고 했어") || matched(t, s, "A", "배포는 금요일에 하지 말자고 했어") {
		t.Fatal("not recorded under the new session")
	}
}

func TestCatchUp_확정하지_못하면_아무것도_읽지_않는다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	s.Now = time.Now // 폴더 훑기는 위치 표의 시각과 파일 시각을 견준다
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("처음 세션", 1))
	readAs(t, s, "A", a)
	before := uttCount(t, s)
	writeLines(t, filepath.Join(dir, "B.jsonl"), derivedFrom("A", "clear"), said("하나의 대화에서 한 말", 2))
	writeLines(t, filepath.Join(dir, "C.jsonl"), derivedFrom("A", "clear"), said("다른 대화에서 한 말", 3))
	appendBytes(t, a, append(said("A에 더한 말입니다", 4), '\n'))
	got, err := Reader{}.CatchUp(s, host, "A")
	if !errors.Is(err, ErrSessionUnsure) || got {
		t.Fatalf("catch-up %v %v", got, err)
	}
	if n := uttCount(t, s); n != before {
		t.Fatalf("utterances %d -> %d", before, n)
	}
}

// 상한에 걸려 남긴 줄은 같은 따라잡기 안에서 이어 읽는다.
func TestCatchUp_상한에_걸리면_이어_읽는다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("처음 세션", 1))
	r := Reader{MaxHeard: 1}
	if _, err := r.Read(s, host, "A", a); err != nil {
		t.Fatal(err)
	}
	appendBytes(t, a, append(append(said("첫째 말은 이것입니다", 2), '\n'), append(said("둘째 말은 저것입니다", 3), '\n')...))
	if _, err := r.CatchUp(s, host, "A"); err != nil {
		t.Fatal(err)
	}
	if !matched(t, s, "A", "둘째 말은 저것입니다") {
		t.Fatal("the second line was left")
	}
}
