package place

// S3 범위 규칙 고침(명세 2.3·2.4): 폴더 계층 상속(R2), 여러 제품 폴더 좁히기(R2b).

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// 세션 폴더(checkout 폴더)에서 홈 바로 아래까지 위로 올라가며 상위 폴더에 묶인 기억을 본다.
func TestSees_상위_폴더_기억은_아래_모든_폴더와_저장소에서_보인다(t *testing.T) {
	const globex = "/Users/u/projects/globex"
	sessions := map[string]Place{
		"제품 저장소(원격)":   AtIn("project:github.com/globex-labs/panel-studio", globex+"/panel-studio", fixture(), home),
		"그 worktree":   AtIn("project:github.com/globex-labs/panel-studio", globex+"/panel-studio/.claude/worktrees/x/src", fixture(), home),
		"상위 폴더":        AtIn("project:"+globex, globex, fixture(), home),
		"초안 폴더":        ResolveIn("project:"+globex+"/drafts/panel-desktop-v4-2026-11-03", fixture(), home),
		"다른 제품":        AtIn("project:github.com/globex-labs/folio", globex+"/folio", fixture(), home),
		"무관 저장소":       AtIn("project:github.com/someone/unrelated", "/Users/u/projects/other/unrelated", fixture(), home),
		"원격 키만 아는 연결":  ResolveIn("project:github.com/globex-labs/folio", fixture(), home),
		"홈 밖":          AtIn("project:/opt/work/app", "/opt/work/app", fixture(), home),
		"홈":            AtIn("project:/Users/u", "/Users/u", fixture(), home),
		"접두만 같은 이웃 폴더": AtIn("project:/Users/u/projects/globex-old/x", "/Users/u/projects/globex-old/x", fixture(), home),
	}
	type mem struct{ scope, project string }
	all := []string{"제품 저장소(원격)", "그 worktree", "상위 폴더", "초안 폴더", "다른 제품"}
	want := map[mem][]string{
		{"project:" + globex, globex}:                                     all,
		{"product:?", globex}:                                             all,
		{"project:/Users/u/projects", "/Users/u/projects"}:                append(append([]string{}, all...), "무관 저장소", "접두만 같은 이웃 폴더"),
		{"project:/Users/u", "/Users/u"}:                                  {"홈"},
		{"project:/opt", "/opt"}:                                          nil,
		{"project:/opt/work", "/opt/work"}:                                {"홈 밖"},
		{"project:" + globex + "/panel-studio", globex + "/panel-studio"}: {"제품 저장소(원격)", "그 worktree"},
		{"project:github.com/globex-labs/panel-studio", "github.com/globex-labs/panel-studio"}: {"제품 저장소(원격)", "그 worktree"},
	}
	for m, seenIn := range want {
		for name, p := range sessions {
			exp := false
			for _, n := range seenIn {
				exp = exp || n == name
			}
			if got := p.Sees(m.scope, m.project); got != exp {
				t.Errorf("%s(%s) in %s: sees %v, want %v", m.scope, m.project, name, got, exp)
			}
		}
	}
}

// 원격이 없는 저장소의 worktree가 주 저장소 밖에 있어도 같은 키의 기억을 본다(R4).
func TestSees_주_저장소_키는_밖에_있는_worktree에서도_보인다(t *testing.T) {
	p := AtIn("project:/Users/u/projects/studio", "/Users/u/wt/studio-feature", nil, home)
	if !p.Sees("project:/Users/u/projects/studio", "/Users/u/projects/studio") {
		t.Fatal("main repo key")
	}
	if p.Sees("project:/Users/u/projects", "/Users/u/projects") {
		t.Fatal("ancestors of the key are not the worktree's ancestors")
	}
}

func TestResolve_세션_폴더나_범위_키를_받는다(t *testing.T) {
	p := ResolveIn("project:/Users/u/projects/globex/drafts/x", fixture(), home)
	if p.Dir != "/Users/u/projects/globex/drafts/x" {
		t.Fatalf("dir from folder key %q", p.Dir)
	}
	if p := ResolveIn("project:github.com/a/b", fixture(), home); p.Dir != "" {
		t.Fatalf("remote key has no dir %q", p.Dir)
	}
}

func TestNarrow_여러_제품_폴더에서_이름이_하나면_그_제품(t *testing.T) {
	m := fixture()
	m["glyph"] = Product{Match: []string{"~/projects/globex"}}
	p := ResolveIn("project:/Users/u/projects/globex", m, home)
	for text, want := range map[string]string{
		"Folio 문서는 globex Space에":  "folio",
		"Panel 데스크탑 하단바는 타일":       "panel-code-desktop",
		"Folio와 Panel Desktop 둘 다": "",
		"아무 제품도 아닌 이야기":            "",
		"출력 glyphs를 바꾼다":           "",
		"glyph 단추 크기":              "glyph",
		"folio.example.com 주소":     "folio",
	} {
		if got := p.Narrow(text); got != want {
			t.Errorf("Narrow(%q) = %q, want %q", text, got, want)
		}
	}
	if got := p.Named("portfolio glyph"); !reflect.DeepEqual(got, []string{"glyph"}) {
		t.Fatalf("named %v", got)
	}
}

// 홈이 심볼릭 링크여도 홈 자신은 상위로 치지 않는다(세션 폴더는 실제 경로다).
func TestSees_링크_홈에서도_홈_자신은_상속하지_않는다(t *testing.T) {
	real, _ := filepath.EvalSymlinks(t.TempDir())
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	r := filepath.ToSlash(real)
	p := AtIn("project:"+r+"/w/app", r+"/w/app", nil, filepath.ToSlash(link))
	if p.Sees("project:"+r, r) {
		t.Fatal("home inherited through a symlinked home")
	}
	if !p.Sees("project:"+r+"/w", r+"/w") {
		t.Fatal("folder under home not inherited")
	}
}

// 임시 폴더는 제품 지도보다 앞서 그 폴더다(명세 2.4).
func TestDefault_임시_폴더는_제품보다_앞선다(t *testing.T) {
	p := ResolveIn("project:/tmp/w/desk", Map{"desk": {Match: []string{"/tmp/w/desk"}}}, home)
	if got := p.Default(true, true, ""); got != ScopeUnknown {
		t.Fatalf("temp %s", got)
	}
	if got := p.Default(true, false, ""); got != "product:desk" {
		t.Fatalf("not temp %s", got)
	}
}
