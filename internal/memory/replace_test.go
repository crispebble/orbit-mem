package memory

// 대체 정책 표(명세 C-1·C-3·C-4·C-7·C-8·C-9, E-4): 저장한 새 기억이 같은 자리의 옛 기억을 만났을 때 대체·자동 대체·어긋남을
// 종류 × 새 근거 × 옛 근거로 가르고, 자동 대체는 원장에 남아 되돌릴 수 있으며 되돌린 쌍은 다시 대체되지 않는다.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// 표의 줄마다 대표 입력 하나 이상: 자동 모드 끔·켬의 결과를 본다. 마지막에 모든 줄이 한 번 이상 걸렸는지 본다(줄을 더하거나
// 순서를 바꾸면 여기서 먼저 드러난다).
func TestReplace_표의_각_줄을_자동_모드_켬과_끔으로_가른다(t *testing.T) {
	const (
		S = OutcomeSupersede
		A = OutcomeAutoSupersede
		C = OutcomeConflict
	)
	cases := []struct {
		name     string
		kind     string
		nw       NewGround
		old      OldGround
		away     bool // 같은 범위·주제가 아님(supersedes로 다른 자리를 지목)
		reverted bool
		off, on  Outcome
	}{
		{"사용자 말 규칙은 다른 사용자 말이면 묻지 않고 대체", KindRule, GroundQuote, OldQuoteUserScope, false, false, S, S},
		{"사용자 말 결정은 다른 사용자 말이면 묻지 않고 대체", KindDecision, GroundQuote, OldQuote, false, false, S, S},
		{"다른 자리의 사용자 말 결정도 대체", KindDecision, GroundQuote, OldQuote, true, false, S, S},
		{"되돌린 사용자 말 규칙도 사용자 말이면 대체", KindRule, GroundQuote, OldQuote, false, true, S, S},
		{"사용자 말은 user 범위 사용자 말 교훈도 대체", KindLesson, GroundQuote, OldQuoteUserScope, false, false, S, S},
		{"사용자 말은 사용자 말이 아닌 규칙을 대체", KindRule, GroundQuote, OldOther, false, false, S, S},
		{"사용자 말은 사용자 말 사실을 대체", KindFact, GroundQuote, OldQuote, false, false, S, S},
		{"사용자 말은 그 밖도 대체", KindLesson, GroundQuote, OldOther, false, false, S, S},
		{"사용자 말은 믿을 수 없는 옛 기억도 대체", KindDecision, GroundQuote, OldUntrusted, false, false, S, S},
		{"user 범위 사실은 재확인 사실도 못 바꿈", KindFact, GroundRechecked, OldQuoteUserScope, false, false, C, C},
		{"user 범위 사실은 근거 적힌 사실도 못 바꿈", KindFact, GroundStated, OldQuoteUserScope, false, false, C, C},
		{"user 범위 교훈은 대화로 못 바꿈", KindLesson, GroundTalk, OldQuoteUserScope, false, false, C, C},
		{"규칙은 재확인 출처여도 어긋남", KindRule, GroundRechecked, OldQuote, false, false, C, C},
		{"결정은 근거 적힌 출처여도 어긋남", KindDecision, GroundStated, OldQuote, false, false, C, C},
		{"재확인 사실은 자동 모드에서만 자동 대체", KindFact, GroundRechecked, OldQuote, false, false, C, A},
		{"근거 적힌 사실은 자동 모드에서만 자동 대체", KindFact, GroundStated, OldQuote, false, false, C, A},
		{"대화로 배운 사실은 어긋남", KindFact, GroundTalk, OldQuote, false, false, C, C},
		{"믿을 수 없는 사실은 어긋남", KindFact, GroundUntrusted, OldQuote, false, false, C, C},
		{"사실이 아닌 교훈은 재확인이어도 어긋남", KindLesson, GroundRechecked, OldQuote, false, false, C, C},
		{"종류가 다른 쌍은 재확인이어도 어긋남", kindMixed, GroundRechecked, OldQuote, false, false, C, C},
		{"믿을 수 없는 것끼리는 대체", KindFact, GroundUntrusted, OldUntrusted, false, false, S, S},
		{"믿을 수 없는 새 기억은 그 밖을 못 바꿈", KindFact, GroundUntrusted, OldOther, false, false, C, C},
		{"재확인 사실은 그 밖을 대체", KindFact, GroundRechecked, OldOther, false, false, S, S},
		{"근거 적힌 사실은 믿을 수 없는 옛 기억을 대체", KindFact, GroundStated, OldUntrusted, false, false, S, S},
		{"대화로 배운 규칙은 그 밖을 대체", KindRule, GroundTalk, OldOther, false, false, S, S},
		{"다른 자리의 사용자 말 사실은 재확인 사실도 못 바꿈", KindFact, GroundRechecked, OldQuote, true, false, C, C},
		{"다른 자리의 사용자 말 사실은 근거 적힌 사실도 못 바꿈", KindFact, GroundStated, OldQuote, true, false, C, C},
		{"다른 자리여도 사용자 말은 대체", KindFact, GroundQuote, OldQuote, true, false, S, S},
		{"다른 자리의 그 밖은 지금처럼 대체", KindFact, GroundRechecked, OldOther, true, false, S, S},
		{"되돌린 옛 기억은 재확인 사실도 어긋남", KindFact, GroundRechecked, OldQuote, false, true, C, C},
		{"되돌린 옛 기억은 그 밖끼리도 어긋남", KindFact, GroundTalk, OldOther, false, true, C, C},
		{"되돌린 옛 기억도 사용자 말은 대체", KindFact, GroundQuote, OldQuote, false, true, S, S},
	}
	hit := make([]bool, len(replaceTable))
	for _, c := range cases {
		for _, auto := range []bool{false, true} {
			want := c.off
			if auto {
				want = c.on
			}
			if got := decideReplace(c.kind, c.nw, c.old, !c.away, auto, c.reverted); got != want {
				t.Errorf("%s (자동 모드 %v): %v, want %v", c.name, auto, got, want)
			}
		}
		if !c.reverted {
			i := replaceRowOf(c.kind, c.nw, c.old, !c.away)
			if i < 0 {
				t.Errorf("%s: 걸린 줄이 없다", c.name)
				continue
			}
			hit[i] = true
		}
	}
	for i, ok := range hit {
		if !ok {
			t.Errorf("표의 %d번째 줄 %+v를 시험하지 않았다", i+1, replaceTable[i])
		}
	}
	// 표 밖의 조합(모르는 근거)은 어긋남이다: 표에 없는 것으로 사용자 말이 밀려나지 않는다.
	if got := decideReplace(KindFact, NewGround(99), OldQuote, true, true, false); got != OutcomeConflict {
		t.Errorf("표 밖 = %v", got)
	}
}

func TestSave_자동_모드_켬이면_서버가_다시_확인한_검증_사실은_사용자_말_사실을_자동_대체한다(t *testing.T) {
	s := supStore(t)
	s.Policy.AutoMode = true
	old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
	cur, rep := mustSave(t, s, checkedFact("빌드 명령은 go build", "빌드 명령"))
	got := stateOf(t, s, old.ID)
	if got.State != StateSuperseded || got.SupersededBy != cur.ID || !slices.Contains(rep.Superseded, old.ID) || len(rep.Conflicts) != 0 {
		t.Fatalf("old %+v rep %+v", got, rep)
	}
	// 옛 기억은 지워지지 않고 버전 이력에 남는다(C-1).
	h, _ := s.History(old.ID)
	if last := h[len(h)-1]; last.Action != "supersede" || !strings.Contains(last.Reason, cur.Title) {
		t.Fatalf("history %+v", last)
	}
	// 재확인한 검증 사실은 어긋남이 없으면 바로 확정된다(E-4).
	if c := stateOf(t, s, cur.ID); c.State != StateCurrent {
		t.Fatalf("new state %s", c.State)
	}
	// 원장 줄: 옛 기억만 Before·After에 들고, 새 id는 제안의 payload에 있다.
	lines := autoReplaceLines(t, s, old.ID)
	if len(lines) != 1 {
		t.Fatalf("자동 대체 원장 %d줄", len(lines))
	}
	e := lines[0]
	if len(e.Before.Memories) != 1 || e.Before.Memories[0].ID != old.ID || e.Before.Memories[0].State != StateCurrent ||
		len(e.Before.After) != 1 || e.Before.After[old.ID] != got.Version || len(e.Before.Created) != 0 {
		t.Fatalf("before %+v", e.Before)
	}
	p, err := s.GetProposal(e.ProposalID)
	if err != nil || p.Status != StatusAuto || p.Payload.NewID != cur.ID || !slices.Equal(p.MemoryIDs, []string{old.ID, cur.ID}) || p.Payload.Actor != ActorAI {
		t.Fatalf("proposal %+v %v", p, err)
	}
	if hasConflictFlag(t, s, cur.ID, old.ID) {
		t.Fatal("자동 대체에 어긋남 표시가 붙었다")
	}
}

func TestSave_자동_모드_켬이면_근거_적힌_검증_사실이_대체한다(t *testing.T) {
	for _, c := range []struct {
		name  string
		store bool
		save  *bool
	}{{"저장소 정책", true, nil}, {"저장 하나의 설정", false, ptr(true)}} {
		t.Run(c.name, func(t *testing.T) {
			s := supStore(t)
			s.Policy.AutoMode = c.store
			old, _ := mustSave(t, s, userFact("시험은 make test", "시험 명령"))
			in := statedFact("시험은 go test", "시험 명령")
			in.AutoMode = c.save
			cur, rep := mustSave(t, s, in)
			if got := stateOf(t, s, old.ID); got.State != StateSuperseded || got.SupersededBy != cur.ID || !slices.Contains(rep.Superseded, old.ID) {
				t.Fatalf("old %+v rep %+v", got, rep)
			}
			if n := len(autoReplaceLines(t, s, old.ID)); n != 1 {
				t.Fatalf("원장 %d줄", n)
			}
			// 새 저장은 근거를 다시 확인했든 아니든 확정이다(명세 · orbit-mem 2판 6절).
			if st := stateOf(t, s, cur.ID).State; st != StateCurrent {
				t.Fatalf("new state %s", st)
			}
		})
	}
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

func TestSave_예전에_사용자_말이_붙은_기억을_AI가_다시_저장해도_사용자_규칙을_대체하지_않는다(t *testing.T) {
	s := supStore(t)
	rule, _ := mustSave(t, s, userSays(KindRule, "답은 존댓말로", "답 말투")) // user 범위 사용자 규칙
	fact, _ := mustSave(t, s, userFact("저장소 언어는 Go", "저장소 언어"))
	// 예전에 사용자 말로 저장된 기억 x(같은 종류·범위)를 AI가 대화 출처로 다시 저장하며 사용자 규칙과 사실을 지목한다.
	x := userSays(KindRule, "답은 짧게", "답 길이")
	mustSave(t, s, x)
	again := aiLearns(KindRule, "답은 짧게", "답 길이")
	again.Supersedes = []string{rule.ID}
	if _, rep := mustSave(t, s, again); !slices.Contains(rep.Conflicts, rule.ID) || len(rep.Superseded) != 0 {
		t.Fatalf("rule rep %+v", rep)
	}
	if got := stateOf(t, s, rule.ID); got.State != StateCurrent || got.Version != rule.Version {
		t.Fatalf("rule %+v", got)
	}
	// 사실 쪽: 예전에 사용자 말이 붙은 사실을 대화 출처로 다시 저장해도 사용자 말 사실을 대체하지 않는다.
	y := userFact("저장소 빌드는 make", "저장소 빌드")
	mustSave(t, s, y)
	againFact := aiLearns(KindFact, "저장소 빌드는 make", "저장소 빌드")
	againFact.Scope = replScope
	againFact.Supersedes = []string{fact.ID}
	if _, rep := mustSave(t, s, againFact); !slices.Contains(rep.Conflicts, fact.ID) || stateOf(t, s, fact.ID).State != StateCurrent {
		t.Fatalf("fact rep %+v", rep)
	}
}

// revertAuto undoes the one automatic replacement of old as the person (the audit list's revert).
func revertAuto(t *testing.T, s *Store, old string) DecideResult {
	t.Helper()
	lines := autoReplaceLines(t, s, old)
	if len(lines) != 1 {
		t.Fatalf("자동 대체 원장 %d줄", len(lines))
	}
	res, err := s.RevertChange(lines[0].ID, Who{}, "틀린 대체")
	if err != nil {
		t.Fatalf("revert: %v", err)
	}
	return res
}

// 두 연결이 같은 사용자 말 사실을 재확인 사실로 동시에 바꾼다: 옛 사실의 자동 대체 원장 줄은 하나이고, 주제의 현재값은 하나다.
func TestSave_두_연결이_같은_사용자_말_사실을_동시에_자동_대체해도_원장_줄은_하나다(t *testing.T) {
	for round := range 5 {
		path := filepath.Join(t.TempDir(), "memory.db")
		var stores []*Store
		for range 2 {
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.Policy.AutoMode = true
			stores = append(stores, s)
		}
		old, _ := mustSave(t, stores[0], userFact("빌드 명령은 make all", "빌드 명령"))
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for w, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, _, err := s.SaveWith(checkedFact(fmt.Sprintf("빌드 명령은 go build %d", w), "빌드 명령")); err != nil {
					errs <- err
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		if n := len(autoReplaceLines(t, stores[0], old.ID)); n != 1 {
			t.Fatalf("round %d: 자동 대체 원장 %d줄", round, n)
		}
		var live int
		if err := stores[0].DB().QueryRow(`SELECT COUNT(*) FROM memories WHERE topic=? AND state='current'`, "빌드 명령").Scan(&live); err != nil || live != 1 {
			t.Fatalf("round %d: 현재값 %d %v", round, live, err)
		}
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

// 자동 대체는 같은 범위·주제의 사용자 말 사실만이다(C-1): supersedes로 다른 주제나 다른 저장소의 사용자 말 사실을 지목해도,
// 주제 없는 사실끼리여도 어긋남이다. 사용자 말끼리의 대체는 지금처럼 자리를 가리지 않는다.
func TestSave_다른_주제나_범위의_사용자_말_사실은_supersedes로_지목해도_자동_대체하지_않는다(t *testing.T) {
	for _, auto := range []bool{false, true} {
		s := supStore(t)
		s.Policy.AutoMode = auto
		otherTopic, _ := mustSave(t, s, userFact("배포는 화요일", "배포 요일"))
		in := userFact("빌드 서버는 하나", "빌드 서버")
		in.Scope = "project:github.com/o/other"
		otherScope, _ := mustSave(t, s, in)
		noTopic, _ := mustSave(t, s, userFact("저장소 언어는 Go", ""))
		for _, mk := range []func(string, string) SaveInput{checkedFact, statedFact} {
			ex := mk(fmt.Sprintf("빌드 서버는 둘 %v", auto), "빌드 서버")
			ex.Supersedes = []string{otherTopic.ID, otherScope.ID}
			if _, rep := mustSave(t, s, ex); len(rep.Superseded) != 0 || !slices.Contains(rep.Conflicts, otherTopic.ID) || !slices.Contains(rep.Conflicts, otherScope.ID) {
				t.Fatalf("자동 모드 %v: %+v", auto, rep)
			}
			bare := mk(fmt.Sprintf("저장소 언어는 Go와 셸 %v", auto), "")
			bare.Supersedes = []string{noTopic.ID}
			if _, rep := mustSave(t, s, bare); len(rep.Superseded) != 0 || !slices.Contains(rep.Conflicts, noTopic.ID) {
				t.Fatalf("주제 없음 자동 모드 %v: %+v", auto, rep)
			}
		}
		for _, m := range []Memory{otherTopic, otherScope, noTopic} {
			if got := stateOf(t, s, m.ID); got.State != StateCurrent {
				t.Fatalf("자동 모드 %v: %s %+v", auto, m.Title, got)
			}
			if n := len(autoReplaceLines(t, s, m.ID)); n != 0 {
				t.Fatalf("원장 %d줄", n)
			}
		}
		// 사용자 말은 다른 주제의 사용자 말도 지금처럼 대체한다.
		q := userFact(fmt.Sprintf("배포는 수요일 %v", auto), "다른 주제")
		q.Supersedes = []string{otherTopic.ID}
		if _, rep := mustSave(t, s, q); !slices.Contains(rep.Superseded, otherTopic.ID) {
			t.Fatalf("사용자 말 대체 %+v", rep)
		}
	}
}

// 종류가 다른 쌍(옛 것이 사용자 말 교훈·결정, 새 것이 재확인 사실, 또는 그 반대)은 같은 주제여도 어긋남만 남는다.
func TestSave_종류가_다른_사용자_말_기억은_재확인_사실로도_대체하지_않는다(t *testing.T) {
	for _, c := range []struct{ oldKind, newKind string }{{KindLesson, KindFact}, {KindDecision, KindFact}, {KindFact, KindLesson}} {
		for _, auto := range []bool{false, true} {
			s := supStore(t)
			s.Policy.AutoMode = auto
			in := userFact("배포 전에 점검표를 본다", "배포 점검")
			in.Kind = c.oldKind
			old, _ := mustSave(t, s, in)
			nw := checkedFact("배포 점검표는 없다", "배포 점검")
			nw.Kind = c.newKind
			if _, rep := mustSave(t, s, nw); len(rep.Superseded) != 0 || !slices.Contains(rep.Conflicts, old.ID) || stateOf(t, s, old.ID).State != StateCurrent {
				t.Fatalf("%s ← %s 자동 모드 %v: %+v", c.oldKind, c.newKind, auto, rep)
			}
		}
	}
}

// 자동 대체의 원장 줄을 쓰지 못하면 저장 전체가 되돌아간다: 옛 기억은 확정 그대로이고 새 기억·제안은 남지 않는다.
func TestSave_자동_대체의_원장을_쓰지_못하면_저장_전체가_되돌아간다(t *testing.T) {
	s := supStore(t)
	s.Policy.AutoMode = true
	old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
	if _, err := s.DB().Exec(`CREATE TRIGGER ledger_down BEFORE INSERT ON ledger BEGIN SELECT RAISE(ABORT, 'ledger down'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SaveWith(checkedFact("빌드 명령은 go build", "빌드 명령")); err == nil || !strings.Contains(err.Error(), "ledger down") {
		t.Fatalf("err %v", err)
	}
	if got := stateOf(t, s, old.ID); got.State != StateCurrent || got.Version != old.Version || got.SupersededBy != "" {
		t.Fatalf("old %+v", got)
	}
	var mems, props int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&mems); err != nil || mems != 1 {
		t.Fatalf("기억 %d %v", mems, err)
	}
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM proposals`).Scan(&props); err != nil || props != 0 {
		t.Fatalf("제안 %d %v", props, err)
	}
}

// 자동 대체를 되돌리면 옛 기억이 다시 현재값이고 새 기억은 옛 기억에 대체된다(명세 · orbit-mem 2판 AC-11). 같은 자리라
// 옛 기억이 주제 자리를 되찾고, 자리는 하나만 남는다(undoAutoReplaceTx).
func TestRevert_자동_사실_대체를_되돌리면_옛_것이_현재값이고_새_것은_옛_것에_대체된다(t *testing.T) {
	s := supStore(t)
	s.Policy.AutoMode = true
	old, _ := mustSave(t, s, userFact("빌드 명령은 make all", "빌드 명령"))
	cur, rep := mustSave(t, s, checkedFact("빌드 명령은 go build", "빌드 명령"))
	if !slices.Contains(rep.Superseded, old.ID) || len(autoReplaceLines(t, s, old.ID)) != 1 {
		t.Fatalf("자동 대체가 없다: %+v", rep)
	}
	res := revertAuto(t, s, old.ID)
	if got := stateOf(t, s, old.ID); got.State != StateCurrent || got.SupersededBy != "" {
		t.Fatalf("옛 것 %+v", got)
	}
	if got := stateOf(t, s, cur.ID); got.State != StateSuperseded || got.SupersededBy != old.ID {
		t.Fatalf("새 것 %+v", got)
	}
	if !slices.Contains(res.Changed, cur.ID) || !slices.Contains(res.Changed, old.ID) {
		t.Fatalf("되돌림 결과 %+v", res)
	}
	var seats int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM memories WHERE topic_seat<>'' AND id IN (?,?)`, old.ID, cur.ID).Scan(&seats)
	var holder string
	_ = s.DB().QueryRow(`SELECT id FROM memories WHERE topic_seat<>'' AND id IN (?,?)`, old.ID, cur.ID).Scan(&holder)
	if seats != 1 || holder != old.ID {
		t.Fatalf("자리 %d개, 가진 쪽 %s", seats, holder)
	}
}
