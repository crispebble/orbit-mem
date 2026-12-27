package main

// S3-R5(명세 2.2·2.10): place --suggest가 첫 표를 내고, place --move가 지도에 맞는 product:? 기억을 옮긴다.
// place는 appliesTo 없이 저장할 때의 기본값을 S3-R1대로 보인다.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
)

func TestPlace_suggest는_첫_표를_내고_설정을_쓰지_않는다(t *testing.T) {
	h := home(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	root := filepath.Join(h, "ws")
	for rel, remote := range map[string]string{"globex/folio": "https://github.com/globex-labs/folio.git", "globex/glyph": "git@github.com:globex-labs/glyph.git", "solo/lab": ""} {
		d := filepath.Join(root, rel)
		if out, err := exec.Command("git", "init", "-q", d).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if remote != "" {
			exec.Command("git", "-C", d, "remote", "add", "origin", remote).Run()
		}
	}
	os.MkdirAll(filepath.Join(root, "notes", "a"), 0o755)
	out, errOut, code := run(t, "", "place", "--suggest", "--root", root, "--json")
	var got struct {
		Products place.Map `json:"products"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if err := got.Products.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"folio", "glyph", "lab", "notes"} {
		if _, ok := got.Products[name]; !ok {
			t.Fatalf("no %s in %+v", name, got.Products)
		}
	}
	if !strings.Contains(strings.Join(got.Products["folio"].Match, " "), "github.com/globex-labs/folio") {
		t.Fatalf("folio %+v", got.Products["folio"])
	}
	if _, err := os.Stat(paths().Config()); err == nil {
		if cfg, _ := config.Load(paths().Config()); len(cfg.Products) != 0 {
			t.Fatal("suggest wrote the config")
		}
	}
	if out, _, code := run(t, "", "place", "--suggest", "--root", root); code != 0 || !strings.Contains(out, "folio") || !strings.Contains(out, "products") {
		t.Fatalf("text: %d %s", code, out)
	}
}

// --root가 없으면 --cwd의 폴더를, 그것도 없으면 지금 작업 폴더를 본다. 찾은 것이 없으면 --root를 주라고 알린다.
func TestPlace_suggest는_root가_없으면_지금_폴더나_cwd를_본다(t *testing.T) {
	h := home(t)
	t.Setenv("HOME", h) // 폴더 줄의 ~/ 표기와, 홈 아래를 보지 않는다는 것을 임시 홈에서 확인한다
	work := filepath.Join(h, "work")
	empty := filepath.Join(h, "empty")
	for _, d := range []string{filepath.Join(work, "notes"), empty} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	suggest := func(args ...string) place.Map {
		t.Helper()
		out, errOut, code := run(t, "", append([]string{"place", "--suggest", "--json"}, args...)...)
		var got struct {
			Products place.Map `json:"products"`
		}
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
			t.Fatalf("%d %s %s", code, out, errOut)
		}
		return got.Products
	}
	onlyNotes := func(m place.Map) {
		t.Helper()
		if len(m) != 1 || !slices.Equal(m["notes"].Match, []string{"~/work/notes"}) {
			t.Fatalf("products %+v", m)
		}
	}
	t.Chdir(work)
	onlyNotes(suggest())
	t.Chdir(empty)
	onlyNotes(suggest("--cwd", work))
	t.Chdir(h)
	onlyNotes(suggest("--cwd", "work")) // 상대 경로로 줘도 폴더 줄은 절대 경로로 쓴다

	t.Chdir(empty)
	out, errOut, code := run(t, "", "place", "--suggest")
	if code != 0 || !strings.Contains(out, "No repository or work folder found") || !strings.Contains(out, "--root <folder>") {
		t.Fatalf("nothing found: %d %q %q", code, out, errOut)
	}
	// --json의 표준 출력은 JSON 그대로이고, 알림은 표준 오류로 간다.
	out, errOut, code = run(t, "", "place", "--suggest", "--json")
	if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(errOut, "--root <folder>") {
		t.Fatalf("nothing found json: %d %q %q", code, out, errOut)
	}
}

// --root 없이 볼 폴더가 저장소이거나 그 안이면 그 저장소의 하위 폴더를 제품으로 제안하지 않는다. --root는 그대로 본다.
func TestPlace_suggest는_저장소_안에서는_제안하지_않는다(t *testing.T) {
	h := home(t)
	t.Setenv("HOME", h)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	repo := filepath.Join(h, "solo")
	holder := filepath.Join(h, "holder")
	for _, d := range []string{repo, filepath.Join(holder, "folio"), filepath.Join(holder, "glyph")} {
		if out, err := exec.Command("git", "init", "-q", d).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	sub := filepath.Join(repo, "cmd")
	if err := os.MkdirAll(filepath.Join(sub, "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	suggest := func(args ...string) (place.Map, string) {
		t.Helper()
		out, errOut, code := run(t, "", append([]string{"place", "--suggest", "--json"}, args...)...)
		var got struct {
			Products place.Map `json:"products"`
		}
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
			t.Fatalf("%d %s %s", code, out, errOut)
		}
		return got.Products, errOut
	}
	for _, dir := range []string{repo, sub} {
		t.Chdir(dir)
		if m, errOut := suggest(); len(m) != 0 || !strings.Contains(errOut, "inside a repository") || !strings.Contains(errOut, "--root <folder>") {
			t.Fatalf("%s: %+v %q", dir, m, errOut)
		}
		if out, errOut, code := run(t, "", "place", "--suggest"); code != 0 || !strings.Contains(out, "inside a repository") ||
			strings.Contains(out, "No repository or work folder found") || !strings.Contains(out, "--root <folder>") {
			t.Fatalf("%s text: %d %q %q", dir, code, out, errOut)
		}
	}
	t.Chdir(h)
	if m, _ := suggest("--cwd", sub); len(m) != 0 {
		t.Fatalf("--cwd inside a repository: %+v", m)
	}
	if m, _ := suggest("--root", repo); m["cmd"].Match == nil {
		t.Fatalf("--root on a repository: %+v", m)
	}
	t.Chdir(holder)
	if m, errOut := suggest(); len(m) != 2 || m["folio"].Match == nil || m["glyph"].Match == nil || errOut != "" {
		t.Fatalf("plain folder of two repositories: %+v %q", m, errOut)
	}
}

// 홈 폴더 자체는 --root 없이는 보지 않는다(Documents, Downloads 같은 것이 제품이 된다). 상대 --root는 절대 경로로 본다.
func TestPlace_suggest는_홈_폴더는_보지_않고_상대_root는_절대_경로로_본다(t *testing.T) {
	h := home(t)
	t.Setenv("HOME", h)
	for _, d := range []string{"Documents", "work/notes"} {
		if err := os.MkdirAll(filepath.Join(h, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(h, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(h)
	for _, args := range [][]string{nil, {"--cwd", h}, {"--cwd", "."}, {"--cwd", link}} {
		out, errOut, code := run(t, "", append([]string{"place", "--suggest"}, args...)...)
		if code != 0 || !strings.Contains(out, "home folder") || !strings.Contains(out, "--root <folder>") || strings.Contains(out, "~/Documents") {
			t.Fatalf("%v: %d %q %q", args, code, out, errOut)
		}
		out, errOut, code = run(t, "", append([]string{"place", "--suggest", "--json"}, args...)...)
		if code != 0 || !json.Valid([]byte(out)) || strings.Contains(out, "documents") || !strings.Contains(errOut, "home folder") {
			t.Fatalf("%v json: %d %q %q", args, code, out, errOut)
		}
	}
	// --root로 준 홈은 전과 같이 본다.
	if out, _, code := run(t, "", "place", "--suggest", "--root", h); code != 0 || !strings.Contains(out, "~/Documents") {
		t.Fatalf("--root home: %d %q", code, out)
	}
	for dir, root := range map[string]string{h: "work", filepath.Join(h, "work"): "."} {
		t.Chdir(dir)
		out, errOut, code := run(t, "", "place", "--suggest", "--root", root)
		if code != 0 || !strings.Contains(out, `"~/work/notes"`) {
			t.Fatalf("--root %s: %d %q %q", root, code, out, errOut)
		}
	}
}

func TestPlace_move는_지도에_맞는_product_물음표를_옮긴다(t *testing.T) {
	h := home(t)
	s := seed(t)
	folder := filepath.ToSlash(filepath.Join(h, "w", "desk"))
	m, err := s.Save(memory.SaveInput{Kind: memory.KindDecision, Title: "타일 유지", Topic: "타일", Scope: place.ScopeUnknown, Project: folder,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "타일"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Products = place.Map{"desk": {Match: []string{folder}}}
	if err := config.Save(paths().Config(), cfg); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := run(t, "", "place", "--move", "--json")
	var moved []memory.Moved
	if code != 0 || json.Unmarshal([]byte(out), &moved) != nil || len(moved) != 1 || moved[0].ID != m.ID || moved[0].To != "product:desk" {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if got, _ := s.Get(m.ID); got.Scope != "product:desk" {
		t.Fatalf("scope %s", got.Scope)
	}
	if out, _, code := run(t, "", "place", "--move"); code != 0 || out == "" {
		t.Fatalf("second move text: %d %q", code, out)
	}
}

func TestPlace_기본값은_세션_폴더의_제품_저장소_폴더_순이다(t *testing.T) {
	h := home(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	// 시험 홈은 $TMPDIR 아래다. 임시 폴더 판정을 끄고 저장소·폴더 기본값을 본다.
	roots := project.TempRoots
	project.TempRoots = func() []string { return nil }
	t.Cleanup(func() { project.TempRoots = roots })
	repo := filepath.Join(h, "w", "lab")
	exec.Command("git", "init", "-q", repo).Run()
	plain := filepath.Join(h, "w", "notes")
	os.MkdirAll(plain, 0o755)
	realRepo, _ := filepath.EvalSymlinks(repo)
	for dir, want := range map[string]string{repo: "repo:" + filepath.ToSlash(realRepo), plain: "product:?"} {
		out, errOut, code := run(t, "", "place", "--cwd", dir, "--json")
		var got struct {
			Default string `json:"defaultAppliesTo"`
		}
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Default != want {
			t.Fatalf("%s: %d %s %s want %s", dir, code, out, errOut, want)
		}
	}
}

// 훅도 MCP 서버처럼 세션을 시작한 폴더(CLAUDE_PROJECT_DIR)를 기준으로 본다.
// 세션 안에서 다른 폴더로 옮겨도(cwd) 회상 기준은 그대로다. 없으면 입력 cwd다(Codex).
func TestHook_기준_폴더는_세션을_시작한_폴더다(t *testing.T) {
	h := home(t)
	start := filepath.Join(h, "w", "start")
	elsewhere := filepath.Join(h, "x", "elsewhere")
	for _, d := range []string{start, elsewhere} {
		os.MkdirAll(d, 0o755)
	}
	real, _ := filepath.EvalSymlinks(start)
	s := seed(t)
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "시작 폴더 빌드는 make", Scope: place.ScopeUnknown, Project: filepath.ToSlash(real),
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "make"}})
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(session string) string {
		in, _ := json.Marshal(map[string]string{"session_id": session, "cwd": elsewhere, "prompt": "시작 폴더 빌드 명령"})
		out, _, _ := run(t, string(in), "hook", "prompt", "--host", "claude")
		return out
	}
	if strings.Contains(prompt("s1"), m.ID) {
		t.Fatal("cwd elsewhere sees the start folder's memory without CLAUDE_PROJECT_DIR")
	}
	t.Setenv("CLAUDE_PROJECT_DIR", start)
	if !strings.Contains(prompt("s2"), m.ID) {
		t.Fatal("start folder memory missing")
	}
}

// pinSave saves a rule and pins it: the session start carries only the core (S3-R6).
func pinSave(t *testing.T, s *memory.Store, in memory.SaveInput) memory.Memory {
	t.Helper()
	m, err := s.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pin(m.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	m, _ = s.Get(m.ID)
	return m
}

// 처음 핵심 뽑기(S3-18): core --suggest는 제안만 내고, core --pin이 승격 경로로 적용한다.
func TestCore_suggest는_제안만_내고_pin이_적용한다(t *testing.T) {
	home(t)
	s := seed(t)
	a, _ := s.Save(memory.SaveInput{Kind: "rule", Title: "답은 존댓말", Body: "반말 금지", Source: memory.Source{Kind: "quote", Excerpt: "존댓말로"}})
	b, _ := s.Save(memory.SaveInput{Kind: "rule", Title: "커밋 경로 명시", Topic: "커밋", Source: memory.Source{Kind: "quote", Excerpt: "경로 명시"}})
	s.RecordCorrection(memory.CorrectionInput{Quote: "존댓말", TargetKind: memory.TargetKindMemory, Target: a.ID})
	out, errOut, code := run(t, "", "core", "--suggest", "--json")
	var got struct {
		Layers []memory.CoreSuggestion `json:"layers"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got.Layers) != 1 || len(got.Layers[0].Picks) != 2 || got.Layers[0].Picks[0].ID != a.ID {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if c, _ := s.Core(memory.ScopeGlobal); len(c) != 0 {
		t.Fatal("suggest pinned")
	}
	if out, _, code := run(t, "", "core", "--suggest"); code != 0 || !strings.Contains(out, a.ID) || !strings.Contains(out, "core --pin "+a.ID+","+b.ID) {
		t.Fatalf("text %d %s", code, out)
	}
	if out, errOut, code := run(t, "", "core", "--pin", a.ID+","+b.ID); code != 0 {
		t.Fatalf("pin %d %s %s", code, out, errOut)
	}
	if c, _ := s.Core(memory.ScopeGlobal); len(c) != 2 {
		t.Fatalf("core %d", len(c))
	}
	// 한도를 넘는 승격은 거절된다.
	big, _ := s.Save(memory.SaveInput{Kind: "rule", Title: "큰 규칙", Body: strings.Repeat("가", 2990), Source: memory.Source{Kind: "quote", Excerpt: "x"}})
	if out, _, code := run(t, "", "core", "--pin", big.ID); code == 0 {
		t.Fatalf("over the limit pinned: %d %s", code, out)
	}
	if got, _ := s.Get(big.ID); got.Pinned {
		t.Fatal("big rule pinned")
	}
}

// AI가 core --pin을 부르면 사용자 말 없이 승격된다. --quote 인자는 없다.
func TestCore_pin을_AI가_부르면_사용자_말_없이_승격된다(t *testing.T) {
	home(t)
	s := seed(t)
	m, _ := s.Save(memory.SaveInput{Kind: "rule", Title: "답은 존댓말", Source: memory.Source{Kind: "quote", Excerpt: "존댓말로"}})
	t.Setenv("ORBIT_ACTOR", memory.ActorAI)
	if out, errOut, code := run(t, "", "core", "--pin", m.ID); code != 0 {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if got, _ := s.Get(m.ID); !got.Pinned {
		t.Fatal("pin이 안 됐다")
	}
}
