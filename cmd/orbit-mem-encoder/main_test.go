package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// testPack writes a pack whose library and models are not real ones.
func testPack(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	m := manifest.Manifest{
		Protocol: 1, Name: "test", Version: "1", Kind: "sparse", License: "none", Languages: []string{"ko"},
		Model:     manifest.Model{Name: "m", URL: "u", Commit: "c"},
		MaxTokens: 512, Scale: 3.52, MinMemoryMB: 1,
		SelfCheck: manifest.SelfCheck{Query: "q", Texts: []string{"a", "b", "c"}, Scores: []float64{3, 2, 1}},
	}
	for name, content := range map[string][]byte{
		manifest.BodyFile: []byte("body"), manifest.HeadFile: []byte("head"), manifest.VocabFile: testVocabFile(),
		manifest.LibraryDarwin: []byte("not a library"), manifest.LibraryLinux: []byte("not a library"),
		manifest.LibraryWindows: []byte("not a library"),
	} {
		m.Files = append(m.Files, manifest.File{Path: name, Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content))})
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifest.FileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRun_준비에_실패하면_까닭을_표준_오류에_쓰고_1로_끝난다(t *testing.T) {
	library, err := libraryFile(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err) // 이 플랫폼에서는 늘 이 까닭으로 끝난다
	}
	without := func(name string) string {
		dir := testPack(t)
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	badVocab := testPack(t)
	if err := os.WriteFile(filepath.Join(badVocab, manifest.VocabFile), make([]byte, len(testVocabFile())), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"인자가 없다", nil, "--pack"},
		{"모르는 인자", []string{"--model", "x"}, "model"},
		{"남는 인자", []string{"--pack", testPack(t), "x"}, "x"},
		{"폴더가 없다", []string{"--pack", filepath.Join(t.TempDir(), "none")}, "none"},
		{"설명 파일이 없다", []string{"--pack", without(manifest.FileName)}, manifest.FileName},
		{"몸통 모델이 없다", []string{"--pack", without(manifest.BodyFile)}, manifest.BodyFile},
		{"머리 모델이 없다", []string{"--pack", without(manifest.HeadFile)}, manifest.HeadFile},
		{"단어표가 없다", []string{"--pack", without(manifest.VocabFile)}, manifest.VocabFile},
		{"단어표가 깨졌다", []string{"--pack", badVocab}, "word table"},
		{"라이브러리가 없다", []string{"--pack", without(library)}, path.Base(library)},
		{"라이브러리가 아니다", []string{"--pack", testPack(t)}, "onnxruntime"},
	} {
		var out, errOut strings.Builder
		if code := run(c.args, strings.NewReader(`{"id":1,"text":"a"}`+"\n"), &out, &errOut); code != 1 {
			t.Errorf("%s: 종료 코드 %d", c.name, code)
		}
		if out.Len() > 0 || !strings.Contains(errOut.String(), c.want) {
			t.Errorf("%s: 표준 출력 %q, 표준 오류 %q", c.name, out.String(), errOut.String())
		}
	}
}

func TestLibraryFile_플랫폼마다_하나이고_없는_플랫폼은_까닭을_말한다(t *testing.T) {
	for platform, want := range map[string]string{
		"darwin/arm64": manifest.LibraryDarwin, "linux/arm64": manifest.LibraryLinux,
		"linux/amd64": manifest.LibraryLinux, "windows/amd64": manifest.LibraryWindows,
		"darwin/amd64": "", "windows/arm64": "", "freebsd/amd64": "",
	} {
		goos, goarch, _ := strings.Cut(platform, "/")
		got, err := libraryFile(goos, goarch)
		if got != want || (err == nil) != (want != "") || err != nil && !strings.Contains(err.Error(), platform) {
			t.Errorf("%s: %q, %v", platform, got, err)
		}
	}
}

// deps lists the packages that pkg is built from on a platform.
func deps(t *testing.T, pkg, platform string) []string {
	t.Helper()
	testtier.Heavy(t, "go list")
	goos, goarch, _ := strings.Cut(platform, "/")
	cmd := exec.Command("go", "list", "-deps", pkg)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	list := strings.Fields(string(out))
	if !slices.Contains(list, "runtime") {
		t.Fatalf("의존성을 읽지 못했다: %v", list)
	}
	return list
}

// 플랫폼마다 다른 파일이 들어가므로 하나만 보면 놓친다. golang.org/x/sys/windows가 net을 쓰는 것이 그 예다.
var platforms = []string{"darwin/arm64", "linux/arm64", "linux/amd64", "windows/amd64"}

// 확장팩의 실행기는 기억의 글을 받으므로, 그 글을 밖으로 보내거나 다른 프로그램에 넘길 길이 없어야 한다.
func TestDeps_실행기는_네트워크와_하위_프로세스를_쓰지_않는다(t *testing.T) {
	testtier.Heavy(t, "go list")
	for _, platform := range platforms {
		for _, p := range deps(t, ".", platform) {
			if p == "net" || strings.HasPrefix(p, "net/") || p == "os/exec" {
				t.Errorf("%s: 실행기가 %s를 쓴다", platform, p)
			}
		}
	}
}

func TestDeps_본체는_purego를_쓰지_않는다(t *testing.T) {
	testtier.Heavy(t, "go list")
	for _, platform := range platforms {
		for _, p := range deps(t, "../orbit-mem", platform) {
			if strings.HasPrefix(p, "github.com/ebitengine/purego") || strings.HasSuffix(p, "orbit-mem/internal/ort") {
				t.Errorf("%s: 본체가 %s를 쓴다", platform, p)
			}
		}
	}
}
