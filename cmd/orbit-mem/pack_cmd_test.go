package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/pack"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// sellPack makes the catalog list an archive of a working pack that a server here has. It gives the entry and the
// archive as a file.
func sellPack(t *testing.T) (pack.CatalogEntry, string) {
	t.Helper()
	testtier.Heavy(t, "localhost server, process, SQLite")
	if runtime.GOOS == "windows" {
		t.Skip("the encoder of the test archive is a shell script")
	}
	entry, ok := pack.Current()
	if !ok {
		t.Fatal("목록에 쓸 확장팩이 없다")
	}
	// putPack이 만든 폴더를 묶는다. 묶음에는 링크를 넣지 못해 실행기만 스크립트로 바꾼다.
	t.Setenv("ORBIT_HOME", t.TempDir())
	putPack(t, paths().Home, false)
	dir := pack.Dir(paths().Home, entry.Name, entry.Version)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := `"${0%/*}/` + manifest.EncoderFile + `-run"`
	script := "#!/bin/sh\n[ -e " + run + " ] || /bin/ln -s '" + self + "' " + run + "\nexec " + run + " \"$@\"\n"
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	w := tar.NewWriter(gz)
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		content, mode := []byte(script), int64(0o755)
		if e.Name() != manifest.EncoderFile {
			if content, err = os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
			mode = 0o644
		}
		if err := w.WriteHeader(&tar.Header{Name: e.Name(), Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "pack.tar.gz")
	if err := os.WriteFile(file, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.FileServer(http.Dir(filepath.Dir(file))))
	t.Cleanup(server.Close)
	sum := sha256.Sum256(raw.Bytes())
	entry.Platforms = map[string]pack.Download{runtime.GOOS + "-" + runtime.GOARCH: {URL: server.URL + "/pack.tar.gz", Size: int64(raw.Len()), SHA256: hex.EncodeToString(sum[:])}}
	t.Cleanup(pack.SwapCatalog([]pack.CatalogEntry{entry}))
	return entry, file
}

func files(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		b.WriteString(p + "\n")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func answersYes(t *testing.T) {
	t.Helper()
	old := stdinIsTerminal
	stdinIsTerminal = func(any) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
}

func mustRun(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, errOut, code := run(t, stdin, args...)
	if code != 0 {
		t.Fatalf("%v: %d %s\n%s", args, code, errOut, out)
	}
	return out
}

func setUpPack(t *testing.T) *config.SearchPack {
	t.Helper()
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.SearchPack
}

func TestPackCmd_설치부터_지우기까지(t *testing.T) {
	entry, _ := sellPack(t)
	h := home(t)
	if _, err := pack.Preflight(h, ""); err != nil && strings.Contains(err.Error(), "GB") {
		t.Skip(err) // 이 컴퓨터가 확장팩을 쓸 수 없다
	}
	onTerminal(t)
	m := forgetSeed(t, seed(t), "계약 갱신 절차")
	if out := mustRun(t, "", "pack", "status"); !strings.Contains(out, "not installed") {
		t.Fatalf("%q", out)
	}

	before := files(t, h)
	out, errOut, code := run(t, "", "pack", "install") // 터미널이 아니고 --yes도 없다
	if code != 1 || !strings.Contains(errOut, "--yes") || files(t, h) != before || setUpPack(t) != nil {
		t.Fatalf("%d %q", code, errOut)
	}
	for _, want := range []string{entry.Name, "MB", "127.0.0.1", "700 MB", "1 GB", "1 memories", "1 minutes", "pack off", "pack remove"} {
		if !strings.Contains(out, want) {
			t.Errorf("동의를 묻는 글에 %q가 없다:\n%s", want, out)
		}
	}
	answersYes(t)
	for _, answer := range []string{"n\n", "\n", ""} {
		if out := mustRun(t, answer, "pack", "install"); !strings.Contains(out, "[y/N]") || !strings.Contains(out, "Nothing was changed") || files(t, h) != before {
			t.Fatalf("%q: %q", answer, out)
		}
	}
	out = mustRun(t, "y\n", "pack", "install")
	for _, want := range []string{"Downloading", "100%", "Turning memories", "(1 of 1 memories)", "Running past searches", "Not compared", "is in use", "1 of 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("설치의 글에 %q가 없다:\n%s", want, out)
		}
	}
	if set := setUpPack(t); set == nil || !set.On {
		t.Fatalf("%+v", set)
	}
	if got := foundIDs(t, "거래처"); !strings.Contains(got, m.ID) {
		t.Errorf("뜻으로 찾지 못한다: %s", got)
	}
	out = mustRun(t, "", "pack", "status")
	for _, want := range []string{"in use", entry.Version, "Model: m", "1 of 1", "Disk"} {
		if !strings.Contains(out, want) {
			t.Errorf("상태에 %q가 없다:\n%s", want, out)
		}
	}
	var status struct {
		State          string
		Vectors, Total int
		Problems       []problem
	}
	if err := json.Unmarshal([]byte(mustRun(t, "", "pack", "status", "--json")), &status); err != nil || status.State != "on" || status.Vectors != 1 || status.Total != 1 || status.Problems == nil {
		t.Errorf("%+v %v", status, err)
	}
	if out := mustRun(t, "", "pack", "check"); !strings.Contains(out, "Not compared") {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "", "pack", "off"); !strings.Contains(out, "is off") {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "", "pack", "off"); !strings.Contains(out, "off already") {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "", "pack", "status"); !strings.Contains(out, ": off") {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "", "pack", "on"); !strings.Contains(out, "is in use") {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "n\n", "pack", "remove"); !strings.Contains(out, "Nothing was changed") || setUpPack(t) == nil {
		t.Errorf("%q", out)
	}
	if out := mustRun(t, "", "pack", "remove", "--yes"); !strings.Contains(out, "is removed") || setUpPack(t) != nil {
		t.Errorf("%q", out)
	}
	if left := files(t, h); strings.Contains(left, "packs") || strings.Contains(left, pack.VectorsName+"\n") {
		t.Errorf("남은 것:\n%s", left)
	}
	if out := mustRun(t, "", "pack", "remove"); !strings.Contains(out, "no search model pack") {
		t.Errorf("%q", out)
	}
	if _, errOut, code := run(t, "", "pack", "on"); code != 1 || !strings.Contains(errOut, "pack install") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestPackCmd_지우기도_터미널이_아니면_yes가_필요하다(t *testing.T) {
	h := home(t)
	putPack(t, h, true)
	before := files(t, h)
	if _, errOut, code := run(t, "", "pack", "remove"); code != 1 || !strings.Contains(errOut, "--yes") || files(t, h) != before || setUpPack(t) == nil {
		t.Fatalf("%d %q", code, errOut)
	}
}

func TestPackCmd_준_파일로_설치하고_진행은_파이프에서_열_번_안쪽이다(t *testing.T) {
	_, file := sellPack(t)
	h := home(t)
	if _, err := pack.Preflight(h, ""); err != nil && strings.Contains(err.Error(), "GB") {
		t.Skip(err)
	}
	s := seed(t)
	for range 40 {
		forgetSeed(t, s, "계약 갱신 절차")
	}
	out := mustRun(t, "", "pack", "install", "--yes", "--from", file)
	if n := strings.Count(out, "%"); n > 12 || strings.Contains(out, "\r") || strings.Contains(out, "Downloading") || !strings.Contains(out, file) {
		t.Fatalf("진행 줄 %d개:\n%s", n, out)
	}
}

func TestPackCmd_아직_공개되지_않았으면_받을_수_없다고_말하고_아무것도_바꾸지_않는다(t *testing.T) {
	h := home(t)
	entry, _ := pack.Current()
	entry.Platforms = map[string]pack.Download{runtime.GOOS + "-" + runtime.GOARCH: {}}
	t.Cleanup(pack.SwapCatalog([]pack.CatalogEntry{entry}))
	before := files(t, h)
	for _, args := range [][]string{{"pack", "install", "--yes"}, {"pack", "install", "--yes", "--from", os.Args[0]}} {
		out, errOut, code := run(t, "", args...)
		if code != 1 || out != "" || !strings.Contains(errOut, "not published yet") || files(t, h) != before {
			t.Fatalf("%d %q %q", code, out, errOut)
		}
	}
}

func TestPackCmd_내려받지_못하면_다른_길을_보인다(t *testing.T) {
	entry, _ := sellPack(t)
	home(t)
	d := entry.Platforms[runtime.GOOS+"-"+runtime.GOARCH]
	d.URL += ".gone"
	entry.Platforms[runtime.GOOS+"-"+runtime.GOARCH] = d
	if _, err := pack.Preflight(paths().Home, ""); err != nil {
		t.Skip(err)
	}
	starts := packStarts(t)
	_, errOut, code := run(t, "", "pack", "install", "--yes")
	if code != 1 || starts() != 0 {
		t.Fatal(code, starts())
	}
	for _, want := range []string{"404", d.URL, d.SHA256, "orbit-mem pack install --from", "HTTPS_PROXY"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("%q가 없다:\n%s", want, errOut)
		}
	}
}

func TestPackCmd_켜지_못하면_까닭과_고치는_길을_보이고_쓰던_것을_다시_채운다(t *testing.T) {
	h := home(t)
	p := putPack(t, h, true)
	dir := pack.Dir(h, p.Name, p.Version)
	starts := packStarts(t)
	encoder := filepath.Join(dir, manifest.EncoderFile)
	if err := os.Remove(encoder); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := run(t, "", "pack", "on")
	if code != 1 || starts() != 1 || (runtime.GOOS == "darwin") != strings.Contains(errOut, "xattr -dr com.apple.quarantine '"+dir+"'") {
		t.Fatalf("%d, 띄움 %d\n%s", code, starts(), errOut)
	}
	if err := os.Remove(filepath.Join(dir, manifest.HeadFile)); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"on", "check"} {
		if _, errOut, code := run(t, "", "pack", sub); code != 1 || !strings.Contains(errOut, "orbit-mem pack install") {
			t.Fatalf("%d %s", code, errOut)
		}
	}
}

// brokenPack is a home whose pack is on and has lost a file, with vectors made before that.
func brokenPack(t *testing.T) string {
	t.Helper()
	h := home(t)
	roomyHost(t)
	p := putPack(t, h, true)
	forgetSeed(t, seed(t), "계약 갱신 절차")
	packWorkNow(t)
	if err := os.Remove(filepath.Join(pack.Dir(h, p.Name, p.Version), manifest.HeadFile)); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDoctor_확장팩의_문제와_고치는_명령을_보인다(t *testing.T) {
	brokenPack(t)
	report := func() (list []problem, there bool) {
		t.Helper()
		var rep doctorReport
		if err := json.Unmarshal([]byte(mustRun(t, "", "doctor", "--json")), &rep); err != nil {
			t.Fatal(err)
		}
		for _, p := range rep.Problems {
			if strings.HasPrefix(p.ID, "search-pack-") {
				list = append(list, p)
			}
		}
		return list, rep.SearchPack != nil
	}
	if list, there := report(); !there || len(list) != 1 || list[0].ID != "search-pack-files" || list[0].Fix != "orbit-mem pack install" || !strings.Contains(list[0].Message, manifest.HeadFile) {
		t.Fatalf("%+v", list)
	}
	mustRun(t, "", "pack", "off")
	if list, there := report(); !there || len(list) != 0 {
		t.Fatalf("껐는데 문제로 보인다: %+v", list)
	}
	mustRun(t, "", "pack", "remove", "--yes")
	if out := mustRun(t, "", "doctor", "--json"); strings.Contains(out, "search-pack") || strings.Contains(out, "searchPack") {
		t.Fatalf("없는데 나온다: %s", out)
	}
}

func TestHook_세션_시작은_확장팩의_문제를_한_번만_알린다(t *testing.T) {
	brokenPack(t)
	start := func(session string) string {
		return mustRun(t, strings.Replace(startInput, "s-1", session, 1), "hook", "session-start", "--host", "claude")
	}
	if out := start("s-1"); !strings.Contains(out, "검색 모델 확장팩") || !strings.Contains(out, "orbit-mem doctor") || strings.Contains(out, manifest.HeadFile) {
		t.Fatalf("알리지 않았다: %s", out)
	}
	if out := start("s-2"); strings.Contains(out, "검색 모델 확장팩") {
		t.Fatalf("다시 알렸다: %s", out)
	}
}

func TestConfigShow_확장팩이_켜져_있으면_안_쓰이는_설정을_보인다(t *testing.T) {
	h := home(t)
	plain, errOut, _ := run(t, "", "config", "show")
	if strings.Contains(plain, "SearchPack") || errOut != "" {
		t.Fatalf("%q %q", plain, errOut)
	}
	set := putPack(t, h, true)
	out, errOut, code := run(t, "", "config", "show")
	_, body, _ := strings.Cut(out, "\n")
	var all map[string]any
	if err := json.Unmarshal([]byte(body), &all); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	list, _ := all["notUsedWithSearchPack"].([]any)
	if len(list) != 6 || !strings.Contains(errOut, "notUsedWithSearchPack") {
		t.Fatalf("%v %q", list, errOut)
	}
	for _, key := range list {
		if _, ok := all[key.(string)]; !ok {
			t.Errorf("%v는 설정이 아니다", key)
		}
	}
	set.On = false
	turnPack(t, set)
	if out, errOut, _ := run(t, "", "config", "show"); strings.Contains(out, "notUsed") || errOut != "" {
		t.Fatalf("껐는데 보인다: %q %q", out, errOut)
	}
}

// 안 쓰인다고 적은 설정이 정말 뜻으로 맞은 기억의 고르기를 바꾸지 않는지 본다.
func TestConfigShow_안_쓰인다는_설정은_뜻으로_맞은_기억을_바꾸지_않는다(t *testing.T) {
	h := home(t)
	putPack(t, h, true)
	m := forgetSeed(t, seed(t), "계약 갱신 절차")
	packWorkNow(t)
	selected := func() string {
		var d inject.Diagnosis
		if err := json.Unmarshal([]byte(mustRun(t, "", "why", m.ID, "거래처 담당자를 바꾸려고 해", "--json")), &d); err != nil {
			t.Fatal(err)
		}
		for _, s := range d.Stages {
			if s.Name == inject.StageSelected {
				return s.Code + strings.Join(s.Args, " ")
			}
		}
		return ""
	}
	want := selected()
	if !strings.HasPrefix(want, "meaning_sure") {
		t.Fatal(want)
	}
	for _, key := range notUsedWithPack {
		mustRun(t, "", "config", "set", key, "1")
		if got := selected(); got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
}

func TestUpdate_새_확장팩을_한_줄로_알린다(t *testing.T) {
	entry, _ := sellPack(t)
	srv, _ := releaseServer(t, nextVersion(), "NEW")
	updateSetup(t, srv)
	const line = "new search model pack"
	if out := mustRun(t, "", "update", "--check"); strings.Contains(out, line) {
		t.Fatalf("설치하지 않은 사람에게 알렸다: %s", out)
	}
	turnPack(t, config.SearchPack{Name: entry.Name, Version: "0"}) // 꺼져 있어도 알린다
	if out := mustRun(t, "", "update", "--check"); strings.Count(out, line) != 1 || !strings.Contains(out, "orbit-mem pack install") {
		t.Fatalf("%s", out)
	}
	out, errOut, code := run(t, "", "update", "--check", "--json")
	if code != 0 || strings.Contains(out, line) || strings.Count(errOut, line) != 1 {
		t.Fatalf("%q %q", out, errOut)
	}
	// 올리는 길에서는 새 실행 파일의 install이 새 목록으로 말한다.
	if out := mustRun(t, "", "update"); strings.Contains(out, line) {
		t.Fatalf("두 번 알리게 된다: %s", out)
	}
	if out := mustRun(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir()); strings.Count(out, line) != 1 {
		t.Fatalf("%s", out)
	}
	turnPack(t, config.SearchPack{Name: entry.Name, Version: entry.Version, On: true})
	if out := mustRun(t, "", "update", "--check"); strings.Contains(out, line) {
		t.Fatalf("%s", out)
	}
}

func TestUninstall_남은_확장팩과_지우는_명령을_보인다(t *testing.T) {
	h := home(t)
	t.Setenv("PATH", t.TempDir()) // 이 컴퓨터의 claude와 codex를 부르지 않는다
	if out := mustRun(t, "", "uninstall"); strings.Contains(out, "search model pack") {
		t.Fatalf("%s", out)
	}
	putPack(t, h, false)
	if out := mustRun(t, "", "uninstall"); !strings.Contains(out, "MB") || !strings.Contains(out, "orbit-mem pack remove") {
		t.Fatalf("%s", out)
	}
}

func TestPackCmd_한국어의_글에도_자리가_맞는다(t *testing.T) {
	sellPack(t)
	h := home(t)
	t.Setenv("ORBIT_LANG", "ko")
	if _, err := pack.Preflight(h, ""); err != nil {
		t.Skip(err)
	}
	onTerminal(t)
	forgetSeed(t, seed(t), "계약 갱신 절차")
	all := ""
	for _, args := range [][]string{{"pack", "install", "--yes"}, {"pack", "status"}, {"pack", "check"}, {"pack", "off"}, {"pack", "remove", "--yes"}} {
		all += mustRun(t, "", args...)
	}
	if strings.Contains(all, "%!") || !strings.Contains(all, "벡터가 있는 기억: 1/1건") {
		t.Fatal(all)
	}
}

// 진행 줄은 줄바꿈 없이 덮어쓴다. 도중에 끝나도 오류가 그 줄 뒤에 붙지 않아야 한다.
func TestPackProgress_도중에_끝나도_줄을_끝낸다(t *testing.T) {
	onTerminal(t)
	was := i18n.Current()
	i18n.Set(i18n.EN)
	t.Cleanup(func() { i18n.Set(was) })
	var out bytes.Buffer
	p, endLine := (&app{stdout: &out}).packProgress()
	p.Step(pack.StepFill)
	p.Fill(1, 4)
	p.Fill(2, 4)
	endLine()
	endLine()
	if got := out.String(); strings.Count(got, "\r") != 2 || !strings.HasSuffix(got, "(2 of 4 memories)\n") {
		t.Fatalf("%q", got)
	}
}
