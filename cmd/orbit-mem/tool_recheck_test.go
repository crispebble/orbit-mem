package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// `orbit-mem tool memory_save --cwd <폴더>`는 호출자가 작업 폴더를 고른다. git 밖 폴더(점 폴더 꼴의 자격 증명 폴더)를 주고 그 안의
// 파일을 근거로 대도 서버는 그 파일을 읽지 않는다: 응답의 state가 「그 파일에 그 발췌가 있다」는 신호가 되지 않는다. 같은 호출을 저장소
// 안 폴더로 주면(대조군) 재확인해 바로 확정한다.
func TestTool_memory_save는_git_밖_폴더의_파일을_재확인하지_않는다(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	h := home(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	fake := filepath.Join(base, "home")
	t.Setenv("HOME", fake) // 이 아래부터 홈은 시험의 가짜 폴더다(홈 규칙과 git의 사용자 설정이 이 컴퓨터에 기대지 않게)
	t.Setenv("USERPROFILE", fake)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// 같은 주제의 사용자 말 사실을 두지 않는다: 자동 모드가 꺼진 기본 상태에서는 그 사실과 어긋나 재확인한 새 사실도 후보로
	// 남아 state가 재확인 여부를 가르는 신호가 되지 못한다(mcpserver의 recheck_root_test.go가 그 응답을 본다). 여기서는 어긋남이
	// 없을 때의 즉시 확정으로 재확인 여부를 본다.
	seed(t)
	const line = "aws_secret_access_key = AKIA-test-only-0000"
	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	repo := filepath.Join(fake, "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	save := func(cwd, ref string) bool {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"kind": "fact", "title": "배포 자격 " + cwd, "topic": "배포 명령", "appliesTo": "repo:github.com/me/app",
			"source": map[string]any{"kind": "verification", "ref": ref, "excerpt": line}})
		out, errOut, code := run(t, string(in), "tool", "memory_save", "--host", "host-x", "--cwd", cwd)
		var r struct {
			Memory memory.Memory `json:"memory"`
		}
		if code != 0 || json.Unmarshal([]byte(out), &r) != nil {
			t.Fatalf("save %s: code %d out %q err %q (%s)", cwd, code, out, errOut, h)
		}
		// 응답은 재확인 여부를 말하지 않는다(새 저장은 늘 확정): 출처 줄의 rechecked로 본다.
		s, err := openStore()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var n int
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM sources WHERE memory_id=? AND rechecked=1`, r.Memory.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	if !save(repo, write(filepath.Join(repo, "creds"))) {
		t.Fatal("대조군: 저장소 안 파일을 재확인하지 못했다")
	}
	aws := filepath.Join(fake, ".aws")
	if save(aws, write(filepath.Join(aws, "credentials"))) {
		t.Error("점 폴더를 --cwd로 줬는데 재확인했다")
	}
	work := filepath.Join(fake, "work")
	if save(work, write(filepath.Join(work, "notes"))) {
		t.Error("홈 아래 git 밖 폴더를 --cwd로 줬는데 재확인했다")
	}
}
