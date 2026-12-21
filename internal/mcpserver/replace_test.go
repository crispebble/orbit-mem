package mcpserver

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 검증 출처의 재확인(명세 C-1·E-4): memory_save는 검증 출처의 근거가 절대경로 파일이면 서버가 그 파일을 직접 읽어 발췌가
// 있는지 본다. 있으면 재확인한 근거라 어긋남이 없을 때 바로 확정된다. 같은 범위·주제의 사용자 말 사실은 자동 모드가 꺼져 있으면
// 재확인한 근거로도 대체하지 않고 어긋남으로 남기며, 자동 모드를 켜면 대체한다. 읽은 파일의 다른 내용은 어디에도 남지 않는다.

const replaceApplies = "repo:github.com/me/app"

func replaceServer(t *testing.T, o Options) (*memory.Store, func(args map[string]any) SaveOut) {
	t.Helper()
	o.Project, o.ProjectLabel, o.Version, o.Git = "project:github.com/me/app", "github.com/me/app", "test", true
	cs, s := connectWith(t, o)
	save := func(args map[string]any) SaveOut {
		t.Helper()
		var out SaveOut
		res := call(t, cs, "memory_save", args, &out)
		if res.IsError || !out.Saved {
			t.Fatalf("save %v: %s", args, text(res))
		}
		return out
	}
	return s, save
}

// realDir is dir with its links resolved, as the assembly point gives Options.Dir (project.Resolve).
func realDir(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(real)
}

func userFactAt(t *testing.T, s *memory.Store, title, topic string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Topic: topic, Scope: "project:github.com/me/app",
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func verifiedArgs(title, topic, ref, excerpt string) map[string]any {
	return map[string]any{"kind": "fact", "title": title, "topic": topic, "appliesTo": replaceApplies,
		"source": map[string]any{"kind": "verification", "ref": ref, "excerpt": excerpt}}
}

// 재확인은 그 저장의 작업 트리 안 파일만 본다: 폴더 밖 절대경로, 폴더 안에서 밖을 가리키는 링크(파일·중간 디렉터리), ..로 나가는
// 경로, 점 폴더·점 파일 아래, 작업 트리를 모를 때는 모두 재확인이 아니다. 재확인 여부는 출처 줄의 rechecked로 본다(자동 모드를
// 켜서 비교한다: 끄면 재확인 여부와 관계없이 어긋남이라 응답이 같다). 응답이 왜 재확인이 안 됐는지
// 가르지 않는 것은 recheck_root_test.go가 본다.
func TestSave_작업_폴더_밖이나_점_폴더의_파일은_재확인하지_않는다(t *testing.T) {
	base := realDir(t, t.TempDir())
	root, outside := filepath.Join(base, "repo"), filepath.Join(base, "elsewhere")
	for _, d := range []string{filepath.Join(root, "sub"), filepath.Join(root, ".git"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const line = "deploy: ./scripts/release.sh"
	for _, f := range []string{filepath.Join(root, "Makefile"), filepath.Join(outside, "Makefile"), filepath.Join(root, ".git", "config"), filepath.Join(root, ".env")} {
		if err := os.WriteFile(f, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "Makefile"), filepath.Join(root, "outlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "outdir")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, dir, path string }{
		{"폴더 밖 절대경로", root, filepath.Join(outside, "Makefile")},
		{"밖을 가리키는 파일 링크", root, filepath.Join(root, "outlink")},
		{"밖을 가리키는 중간 디렉터리 링크", root, filepath.Join(root, "outdir", "Makefile")},
		{"..으로 나감", root, filepath.Join(root, "sub", "..", "..", "elsewhere", "Makefile")},
		{"점 폴더 아래", root, filepath.Join(root, ".git", "config")},
		{"점 파일", root, filepath.Join(root, ".env")},
		{"작업 폴더를 모름", "", filepath.Join(root, "Makefile")},
		{"작업 폴더 안 보통 파일", root, filepath.Join(root, "Makefile")},
	} {
		s, save := replaceServer(t, Options{Dir: c.dir, Top: c.dir})
		s.Policy.AutoMode = true
		old := userFactAt(t, s, "배포는 make deploy", "배포 명령")
		out := save(verifiedArgs("배포는 release.sh", "배포 명령", c.path, line))
		ok := c.name == "작업 폴더 안 보통 파일"
		// 자동 모드를 켜면 근거가 적힌 사실은 재확인이 아니어도 대체한다.
		if !slices.Contains(out.Superseded, old.ID) || recheckedOf(t, s, out.Memory.ID) != ok {
			t.Errorf("%s: superseded %v state %s", c.name, out.Superseded, out.Memory.State)
		}
	}
}

// recheckedOf says whether the server read again the file a verification source of memory id names (the
// sources row's rechecked): the response no longer tells it, since every save is confirmed.
func recheckedOf(t *testing.T, s *memory.Store, id string) bool {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM sources WHERE memory_id=? AND rechecked=1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}
