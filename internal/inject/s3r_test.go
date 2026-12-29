package inject

// S3-R2(명세 2.3) AC-3 행 추가: 상위 폴더에 묶인 기억은 그 아래 모든 폴더·저장소에서 보인다.
// 세션 폴더를 받는 세 회상 경로(세션 시작·요청·도구 직전)가 같은 판정을 쓴다. 실제 git 저장소로 훅과 같은 길을 탄다.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func gitRepo(t *testing.T, dir, remote string) {
	t.Helper()
	testtier.Heavy(t, "process")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

func TestAC3_상위_폴더_기억은_아래_모든_폴더와_저장소에서_보인다(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	root = filepath.ToSlash(root)
	globex := root + "/globex"
	gitRepo(t, globex+"/panel-studio", "git@github.com:globex-labs/panel-studio.git")
	gitRepo(t, globex+"/folio", "https://github.com/globex-labs/folio.git")
	gitRepo(t, root+"/other/unrelated", "git@github.com:someone/unrelated.git")
	draftDir := globex + "/drafts/panel-desktop-v4-2026-11-03"
	for _, d := range []string{draftDir, globex + "/panel-studio/src"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Products = place.Map{
		"panel-code-desktop": {Match: []string{"github.com/globex-labs/panel-studio", globex + "/drafts/panel-desktop-*", globex}},
		"folio":              {Match: []string{"github.com/globex-labs/folio", globex}},
	}
	s := store(t)
	folderMem := saveIn(t, s, memory.KindDecision, "빌드 순서 결정은 make 먼저", "product:?", globex, "빌드 순서")
	oldKey := saveIn(t, s, memory.KindFact, "빌드 순서 결정 옛 폴더 키 사실", "project:"+globex, globex, "")
	rule := saveIn(t, s, memory.KindRule, "globex 폴더 규칙: 커밋 전 make check", "project:"+globex, globex, "커밋 전 검사")
	toolRule, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "globex 문서는 Folio에", Topic: "문서 위치", Scope: "product:?", Project: globex,
		Tools: []string{"mcp__folio__write_page"}, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "Folio에"}})
	if err != nil {
		t.Fatal(err)
	}
	inherited := []memory.Memory{folderMem, oldKey}
	sessions := map[string]bool{
		"상위 폴더": true, "제품 저장소": true, "제품 저장소 하위 폴더": true, "다른 제품 저장소": true, "초안 폴더": true, "무관 저장소": false,
	}
	dirs := map[string]string{
		"상위 폴더": globex, "제품 저장소": globex + "/panel-studio", "제품 저장소 하위 폴더": globex + "/panel-studio/src",
		"다른 제품 저장소": globex + "/folio", "초안 폴더": draftDir, "무관 저장소": root + "/other/unrelated",
	}
	for name, want := range sessions {
		dir := dirs[name]
		// 확정 결정은 세션 시작 「최근 결정」 줄(A층)이나 요청 회상(B1)으로 온다(1-6 b6r).
		text := SessionStart(s, cfg, folder(dir)) + "\n" + PromptInjection(s, cfg, folder(dir), "빌드 순서 결정 다시 보자").Text
		for _, m := range inherited {
			if strings.Contains(text, m.ID) != want {
				t.Errorf("%s 요청: %s shown %v, want %v\n%s", name, m.Title, !want, want, text)
			}
		}
		// 물려받은 규칙은 세션 시작 묶음에는 없고(S3-R6) 요청에 맞으면 회상으로 온다(S3-R7).
		if strings.Contains(SessionStartInjection(s, cfg, folder(dir)).Text, rule.ID) {
			t.Errorf("%s 세션 시작: folder rule in the bundle", name)
		}
		if got := strings.Contains(PromptInjection(s, cfg, folder(dir), "커밋 전 make check 규칙").Text, rule.ID); got != want {
			t.Errorf("%s 요청: folder rule %v, want %v", name, got, want)
		}
		if got := strings.Contains(ToolInjection(s, cfg, folder(dir), "h", "s-"+name, "mcp__folio__write_page", "").Text, toolRule.ID); got != want {
			t.Errorf("%s 도구 직전: folder tool rule %v, want %v", name, got, want)
		}
	}
}
