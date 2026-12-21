package memory

// 대체 정책 표(명세 C-1·C-3·C-4·C-7·C-8·C-9, E-4): 저장한 새 기억이 같은 자리의 옛 기억을 만났을 때 대체·자동 대체·어긋남을
// 종류 × 새 근거 × 옛 근거로 가르고, 자동 대체는 원장에 남아 되돌릴 수 있으며 되돌린 쌍은 다시 대체되지 않는다.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const replScope = "project:github.com/o/r"

// userFact is a fact the user said, in a repository scope (what C-1 may replace).
func userFact(title, topic string) SaveInput {
	in := userSays(KindFact, title, topic)
	in.Scope = replScope
	return in
}

// checkedFact is a fact whose verification source the server read again (Rechecked), in the same scope.
func checkedFact(title, topic string) SaveInput {
	return SaveInput{Kind: KindFact, Title: title, Topic: topic, Scope: replScope, Who: Who{Actor: ActorAI},
		Source: Source{Kind: SourceVerification, Ref: "/repo/Makefile", Excerpt: "build: go build ./...", Rechecked: true}}
}

// statedFact is a fact whose verification source names a command and its output: the server cannot read it again.
func statedFact(title, topic string) SaveInput {
	return SaveInput{Kind: KindFact, Title: title, Topic: topic, Scope: replScope, Who: Who{Actor: ActorAI},
		Source: Source{Kind: SourceVerification, Ref: "go test ./...", Excerpt: "ok  github.com/o/r  0.4s"}}
}

// autoReplaceLines are the ledger lines of automatic replacements (a supersede proposal kept as auto) whose
// old memory is old.
func autoReplaceLines(t *testing.T, s *Store, old string) []LedgerEntry {
	t.Helper()
	var out []LedgerEntry
	for _, e := range mustLedger(t, s) {
		if e.ProposalKind == ProposalSupersede && slices.Equal(e.Targets, []string{old}) && s.isAuto(e) {
			out = append(out, e)
		}
	}
	return out
}

func hasConflictFlag(t *testing.T, s *Store, newID, oldID string) bool {
	t.Helper()
	flags, err := s.OpenFlags()
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(flags, func(f Flag) bool { return f.Kind == FlagConflict && f.MemoryID == newID && f.OtherID == oldID })
}

// 사용자 말 출처는 대조 없이 사용자 말 근거다(발언 대조를 걷어냄, 명세 · orbit-mem 2판 6절).
func TestSave_사용자_말은_대조_없이_옛_사용자_말을_대체한다(t *testing.T) {
	s := supStore(t)
	old, _ := mustSave(t, s, userFact("저장소 기본 가지는 main", "기본 가지"))
	cur, rep := mustSave(t, s, userFact("저장소 기본 가지는 trunk", "기본 가지"))
	if got := stateOf(t, s, old.ID); got.State != StateSuperseded || got.SupersededBy != cur.ID || !slices.Contains(rep.Superseded, old.ID) {
		t.Fatalf("old %+v rep %+v", got, rep)
	}
	// 사용자 말의 대체는 자동 변경이 아니다: 원장에 남기지 않는다(지금 동작).
	if n := len(autoReplaceLines(t, s, old.ID)); n != 0 {
		t.Fatalf("원장 %d줄", n)
	}
}

func TestRecheckExcerpt_없는_파일과_상대경로는_false다(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo") // 작업 폴더(저장소 루트)
	outside := filepath.Join(base, "elsewhere")
	for _, d := range []string{filepath.Join(root, "sub"), filepath.Join(root, ".git"), filepath.Join(root, "cfg", ".hidden"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const body = "all:\n\tgo build ./...\n\ntest:\n\tgo test ./...\n"
	write := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := write(filepath.Join(root, "Makefile"))
	write(filepath.Join(root, "sub", "Makefile"))
	out := write(filepath.Join(outside, "Makefile"))
	dotted := write(filepath.Join(root, ".git", "config"))
	dotFile := write(filepath.Join(root, ".env"))
	deepDot := write(filepath.Join(root, "cfg", ".hidden", "app.conf"))
	roots := []string{root}
	if !RecheckExcerpt(roots, file, "test:\n\tgo test ./...") {
		t.Fatal("있는 발췌를 못 찾았다")
	}
	if !RecheckExcerpt(roots, file, "  test:   go test   ./... ") { // 공백 차이는 같다고 본다
		t.Fatal("공백만 다른 발췌를 못 찾았다")
	}
	if !RecheckExcerpt(roots, filepath.Join(root, "sub", "Makefile"), "go build ./...") {
		t.Fatal("루트 아래 폴더의 파일을 못 읽었다")
	}
	inLink := filepath.Join(root, "inlink")
	if err := os.Symlink(file, inLink); err != nil {
		t.Fatal(err)
	}
	if !RecheckExcerpt(roots, inLink, "go build ./...") { // 루트 안을 가리키는 링크는 푼 경로로 본다
		t.Fatal("루트 안을 가리키는 링크")
	}
	t.Chdir(root)
	outLink := filepath.Join(root, "outlink")
	if err := os.Symlink(out, outLink); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(root, "outdir")
	if err := os.Symlink(outside, outDir); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(root, "big.log")
	if err := os.WriteFile(big, append([]byte("go build ./... ok\n"), make([]byte, recheckMaxBytes)...), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path, excerpt string
		roots               []string
	}{
		{"없는 파일", filepath.Join(root, "none"), "go build ./...", roots},
		{"상대경로(지금 폴더에 있어도)", "Makefile", "go build ./...", roots},
		{"디렉터리", root, "go build ./...", roots},
		{"루트 밖 절대경로", out, "go build ./...", roots},
		{"루트 밖을 가리키는 파일 링크", outLink, "go build ./...", roots},
		{"루트 밖을 가리키는 중간 디렉터리 링크", filepath.Join(outDir, "Makefile"), "go build ./...", roots},
		{"..으로 루트 밖", filepath.Join(root, "sub", "..", "..", "elsewhere", "Makefile"), "go build ./...", roots},
		{"점 폴더 아래", dotted, "go build ./...", roots},
		{"점 파일", dotFile, "go build ./...", roots},
		{"깊은 점 폴더 아래", deepDot, "go build ./...", roots},
		{"루트를 모름", file, "go build ./...", nil},
		{"빈 루트", file, "go build ./...", []string{""}},
		{"상대 루트", file, "go build ./...", []string{"repo"}},
		{"아주 큰 파일", big, "go build ./... ok", roots},
		{"파일에 없는 발췌", file, "go vet ./... passes", roots},
		{"짧은 발췌", file, "all:", roots},
		{"빈 발췌", file, "   ", roots},
		{"빈 경로", "", "go build ./...", roots},
	} {
		if RecheckExcerpt(c.roots, c.path, c.excerpt) {
			t.Errorf("%s: true", c.name)
		}
	}
	// 홈 폴더나 그 위를 루트로 주면 읽지 않는다(홈에서 연 세션이 홈 전체를 근거로 삼지 못하게).
	t.Setenv("HOME", root)
	if RecheckExcerpt(roots, file, "go build ./...") || RecheckExcerpt([]string{base}, file, "go build ./...") {
		t.Error("홈이나 그 위를 루트로 읽었다")
	}
	t.Setenv("HOME", outside)
	recheckSpecialFiles(t, root) // FIFO·읽을 권한 없는 파일(유닉스만)
	// 시간 한도: 여는 데서 멈춘 파일은 한도 안에 false로 돌아온다.
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	open, limit := recheckOpen, recheckTimeout
	recheckOpen = func(string) (*os.File, error) { <-block; return nil, errors.New("closed") }
	recheckTimeout = 50 * time.Millisecond
	t.Cleanup(func() { recheckOpen, recheckTimeout = open, limit })
	start := time.Now()
	if RecheckExcerpt(roots, file, "go build ./...") || time.Since(start) > time.Second {
		t.Errorf("멈춘 읽기: %v", time.Since(start))
	}
}
