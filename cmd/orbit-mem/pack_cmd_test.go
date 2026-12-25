package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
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
	if out := mustRun(t, "", "pack", "status"); !strings.Contains(out, "not installed") || !strings.Contains(out, "orbit-mem pack install") {
		t.Fatalf("%q", out)
	}

	before := files(t, h)
	out, errOut, code := run(t, "", "pack", "install") // 터미널이 아니고 --yes도 없다
	if code != 1 || !strings.Contains(errOut, "--yes") || files(t, h) != before || setUpPack(t) != nil {
		t.Fatalf("%d %q", code, errOut)
	}
	for _, want := range []string{entry.Name, "MB", "127.0.0.1", "700 MB", "1 GB", "about 250 MB once installed", "memories: 1)", "about 1 min to make the vectors", "comparison with past searches take extra time", "pack off", "pack remove"} {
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
	for _, want := range []string{"Downloading", "100%", "Turning memories", "(memories: 1 of 1)", "Running past searches", "Not compared", "pack is on: " + entry.Name + " " + entry.Version, "1 of 1"} {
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
	if out := mustRun(t, "", "pack", "on"); !strings.Contains(out, "pack is on") {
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
	if out, _, code := run(t, "", "pack", "check"); code != 1 || out != "" { // 견줄 것이 없는데 견준다고 하지 않는다
		t.Errorf("%d %q", code, out)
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
	if got := out.String(); strings.Count(got, "\r") != 2 || !strings.HasSuffix(got, "(memories: 2 of 4)\n") {
		t.Fatalf("%q", got)
	}
}

// watched is a stdout that calls do once, when text was printed.
type watched struct {
	bytes.Buffer
	text string
	do   func()
}

func (w *watched) Write(b []byte) (int, error) {
	n, err := w.Buffer.Write(b)
	if w.do != nil && strings.Contains(w.String(), w.text) {
		do := w.do
		w.do = nil
		do()
	}
	return n, err
}

// runWhen is run that calls do when text was printed.
func runWhen(t *testing.T, text string, do func(), args ...string) (string, string, int) {
	t.Helper()
	out, errOut := watched{text: text, do: do}, bytes.Buffer{}
	code := (&app{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut}).main(args)
	if out.do != nil {
		t.Errorf("%q가 나오지 않았다:\n%s", text, out.String())
	}
	return out.String(), errOut.String(), code
}

// roomy skips the test on a computer that cannot use a pack.
func roomy(t *testing.T) {
	t.Helper()
	if _, err := pack.Preflight(paths().Home, ""); err != nil && strings.Contains(err.Error(), "GB") {
		t.Skip(err)
	}
}

// 잠금을 기다리는 동안 멈추므로 언제 신호가 닿아도 결과가 같다.
func TestPackCmd_CtrlC로_멈추면_종료_1이고_다음에_어떻게_되는지_말한다(t *testing.T) {
	testtier.Heavy(t, "process, SQLite, localhost server")
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself Ctrl+C")
	}
	stop := func(t *testing.T, want string, args ...string) {
		t.Helper()
		unlock, ok, err := pack.Lock(paths().Home, 0)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		defer unlock()
		out, errOut, code := runWhen(t, "Waiting for another", func() {
			self, _ := os.FindProcess(os.Getpid())
			if err := self.Signal(os.Interrupt); err != nil {
				t.Error(err)
			}
		}, args...)
		if code != 1 || !strings.Contains(errOut, want) {
			t.Fatalf("%d %q, want %q\n%s", code, errOut, want, out)
		}
	}
	t.Run("install", func(t *testing.T) {
		entry, file := sellPack(t)
		h := home(t)
		roomy(t)
		stop(t, "downloads it from the start", "pack", "install", "--yes")
		stop(t, "starts from the beginning", "pack", "install", "--yes", "--from", file)
		if left := files(t, h); strings.Contains(left, "packs") || setUpPack(t) != nil {
			t.Fatalf("남은 것:\n%s", left)
		}
		mustRun(t, "", "pack", "install", "--yes")
		stop(t, "to go on", "pack", "install", "--yes") // 받아 둔 것을 다시 쓴다
		if set := setUpPack(t); set == nil || !set.On {
			t.Fatalf("%+v", set)
		}
		// 받아 둔 것을 확인하는 중에 멈춘다.
		if err := os.WriteFile(filepath.Join(pack.Dir(h, entry.Name, entry.Version), interruptFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := run(t, "", "pack", "install", "--yes")
		if code != 1 || !strings.Contains(errOut, "to go on") || strings.Contains(out, "Downloading") {
			t.Fatalf("%d %q\n%s", code, errOut, out)
		}
	})
	t.Run("on", func(t *testing.T) {
		putPack(t, home(t), false)
		stop(t, "the settings are as they were", "pack", "on")
		if setUpPack(t).On {
			t.Fatal("켜졌다")
		}
	})
	t.Run("remove", func(t *testing.T) {
		h := home(t)
		p := putPack(t, h, true)
		stop(t, "its files are still there", "pack", "remove", "--yes")
		if _, err := os.Stat(pack.Dir(h, p.Name, p.Version)); err != nil || setUpPack(t) != nil {
			t.Fatal(err)
		}
		mustRun(t, "", "pack", "remove", "--yes")
	})
}

func TestPackCmd_나빠지면_수치와_force를_보이고_force면_켠다(t *testing.T) {
	entry, _ := pack.Current()
	entry.Keyword = 0.0001 // 낱말이 표에 없는 답이 밀린다
	t.Cleanup(pack.SwapCatalog([]pack.CatalogEntry{entry}))
	putPack(t, home(t), false)
	s := seed(t)
	answer := forgetSeed(t, s, "특별조항")
	for i := range 12 {
		forgetSeed(t, s, fmt.Sprintf("계약 갱신 %d", i))
	}
	at := time.Now().Add(-48 * time.Hour).UnixMilli()
	for i := range 30 {
		session := fmt.Sprintf("s%d", i)
		record := func(kind string, when int64, data map[string]any) {
			if err := s.RecordEvent(memory.Event{Kind: kind, Session: session, At: when}, data); err != nil {
				t.Fatal(err)
			}
		}
		record("tool.memory_find", at, map[string]any{"ok": true, "query": "계약 특별조항", "ids": []string{answer.ID}, "results": 1})
		record("tool.memory_get", at+1000, map[string]any{"ok": true, "ids": []string{answer.ID}, "results": 1})
	}
	const numbers = "Of 30 past searches, the memory read then came up near the top in 30 without the pack and in 0 with it."
	out := mustRun(t, "", "pack", "on")
	for _, want := range []string{numbers, "clearly worse", "was not switched on", "orbit-mem pack on --force"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q가 없다:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pack is on") || setUpPack(t).On {
		t.Fatalf("켰다:\n%s", out)
	}
	out = mustRun(t, "", "pack", "on", "--force")
	if !strings.Contains(out, numbers) || !strings.Contains(out, "pack is on") || !setUpPack(t).On {
		t.Fatalf("켜지 않았다:\n%s", out)
	}
	if out := mustRun(t, "", "pack", "on"); !strings.Contains(out, "was on already and stays on") || !setUpPack(t).On {
		t.Fatalf("%s", out)
	}
}

func TestPackCmd_만들지_못한_기억과_남은_일을_알린다(t *testing.T) {
	h := home(t)
	p := putPack(t, h, false)
	s := seed(t)
	forgetSeed(t, s, "계약 갱신 절차")
	if out := mustRun(t, "", "pack", "on"); strings.Contains(out, "without a vector") {
		t.Fatalf("다 만들었는데 알렸다:\n%s", out)
	}
	forgetSeed(t, s, "못만들 기억")
	if out := mustRun(t, "", "pack", "on"); !strings.Contains(out, "without a vector, found by keywords only: 1 (50%). See: orbit-mem pack status") {
		t.Fatalf("%s", out)
	}
	out, errOut, code := runWhen(t, "Finishing", func() {
		forgetSeed(t, s, "계약 새 기억")
		if err := os.WriteFile(filepath.Join(pack.Dir(h, p.Name, p.Version), manifest.BodyFile), []byte("BODY"), 0o600); err != nil {
			t.Error(err)
		}
	}, "pack", "on")
	if code != 0 || !strings.Contains(out, "pack is on") || !strings.Contains(errOut, "something was left to do") || !strings.Contains(errOut, "To fix it: orbit-mem pack install") {
		t.Fatalf("%d %q\n%s", code, errOut, out)
	}
}

func TestPackCmd_지우기는_도는_설치와_남의_파일을_두었다고_말한다(t *testing.T) {
	h := home(t)
	putPack(t, h, true)
	unlock, ok, err := filelock.Lock(filepath.Join(h, pack.InstallLockName), 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	working := filepath.Join(h, "packs", ".install-1")
	mine := filepath.Join(h, "packs", "mine", "weights")
	if err := errors.Join(os.MkdirAll(working, 0o700), os.MkdirAll(filepath.Dir(mine), 0o700), os.WriteFile(mine, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "", "pack", "remove", "--yes")
	if _, err := os.Stat(working); err != nil || !strings.Contains(out, "still running was left alone") || !strings.Contains(out, "did not make was left alone: "+filepath.Join(h, "packs")) {
		t.Fatalf("%v\n%s", err, out)
	}
	unlock()
	out = mustRun(t, "", "pack", "remove", "--yes")
	if _, err := os.Stat(working); err == nil || strings.Contains(out, "still running") || !strings.Contains(out, "did not make") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatal(err)
	}
	if out := mustRun(t, "", "pack", "remove", "--yes"); !strings.Contains(out, "no search model pack to remove") {
		t.Fatalf("%s", out)
	}
}

// 크기가 같은 채 망가진 모델 파일: on, status, doctor가 같은 명령을 권하고, 그 명령을 그대로 돌리면 문제가 없어진다.
func TestDoctor_권한_명령을_그대로_돌리면_망가진_파일의_문제가_사라진다(t *testing.T) {
	entry, _ := sellPack(t)
	h := home(t)
	roomy(t)
	onTerminal(t)
	forgetSeed(t, seed(t), "계약 갱신 절차")
	mustRun(t, "", "pack", "install", "--yes")
	if err := os.WriteFile(filepath.Join(pack.Dir(h, entry.Name, entry.Version), manifest.BodyFile), []byte("BODY"), 0o600); err != nil {
		t.Fatal(err)
	}
	const fix = "orbit-mem pack install"
	_, errOut, code := run(t, "", "pack", "on")
	if code != 1 || !strings.Contains(errOut, "To fix it: "+fix) || strings.Contains(errOut, "xattr") {
		t.Fatalf("%d %s", code, errOut)
	}
	out := mustRun(t, "", "pack", "status")
	if !strings.Contains(out, "has a problem") || !strings.Contains(out, "Last error: ") || !strings.Contains(out, "! its files are missing or damaged") || !strings.Contains(out, "→ "+fix) {
		t.Fatalf("%s", out)
	}
	doctor := func() (list []problem) {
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
		return list
	}
	list := doctor()
	if len(list) != 1 || list[0].Fix != fix {
		t.Fatalf("%+v", list)
	}
	mustRun(t, "", append(strings.Fields(list[0].Fix)[1:], "--yes")...)
	if list := doctor(); len(list) != 0 {
		t.Fatalf("그대로다: %+v", list)
	}
	if out := mustRun(t, "", "pack", "status"); strings.Contains(out, "Last error") {
		t.Fatalf("%s", out)
	}
}

func TestPackCmd_다른_파일을_주면_맞는_파일을_알려_준다(t *testing.T) {
	entry, file := sellPack(t)
	home(t)
	roomy(t)
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := run(t, "", "pack", "install", "--yes", "--from", file)
	d := entry.Platforms[runtime.GOOS+"-"+runtime.GOARCH]
	for _, want := range []string{file, "SHA-256", d.URL, d.SHA256, "orbit-mem pack install --from"} {
		if code != 1 || !strings.Contains(errOut, want) {
			t.Errorf("%d, %q가 없다:\n%s", code, want, errOut)
		}
	}
	if strings.Contains(errOut, "HTTPS_PROXY") {
		t.Errorf("받지 않았는데 프록시를 말한다:\n%s", errOut)
	}
}

func TestPackOffer_크기는_백만_바이트를_1MB로_센다(t *testing.T) {
	was := i18n.Current()
	i18n.Set(i18n.EN)
	t.Cleanup(func() { i18n.Set(was) })
	var out bytes.Buffer
	(&app{stdout: &out}).packOffer(pack.Offer{Download: pack.Download{URL: "https://example.com/x", Size: 181_245_613, Unpacked: 243_000_000}}, "")
	if got := out.String(); !strings.Contains(got, "181 MB from example.com") || !strings.Contains(got, "takes 243 MB once installed") {
		t.Fatalf("%s", got)
	}
}

// 다시 켜 보아도 고쳐지지 않는 고장이다. 어디서나 이 컴퓨터에서 쓸 수 없다고 하고 새 버전을 기다리게 한다.
func TestDoctor_계산이_틀린_확장팩은_다시_켜라고_하지_않는다(t *testing.T) {
	h := home(t)
	roomyHost(t)
	onTerminal(t)
	p := putPack(t, h, true)
	forgetSeed(t, seed(t), "계약 갱신 절차")
	packWorkNow(t)
	file := filepath.Join(pack.Dir(h, p.Name, p.Version), manifest.FileName)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, bytes.Replace(raw, []byte("14.08"), []byte("9"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, errOut, code := run(t, "", "pack", "on"); code != 1 || !strings.Contains(errOut, "cannot be used here") || !strings.Contains(errOut, "orbit-mem update") {
			t.Fatalf("%d %s", code, errOut)
		}
		for _, args := range [][]string{{"pack", "status"}, {"doctor"}} {
			out := mustRun(t, "", args...)
			if !strings.Contains(out, "cannot be used on this computer") || !strings.Contains(out, "→ orbit-mem update") || strings.Contains(out, "orbit-mem pack on") {
				t.Fatalf("%v:\n%s", args, out)
			}
		}
	}
	start := func(session string) string {
		return mustRun(t, strings.Replace(startInput, "s-1", session, 1), "hook", "session-start", "--host", "claude")
	}
	if out := start("s-1"); !strings.Contains(out, "이 컴퓨터에서 쓸 수 없습니다") || !strings.Contains(out, "orbit-mem update") || strings.Contains(out, "키워드로만") {
		t.Fatalf("%s", out)
	}
	if out := start("s-2"); strings.Contains(out, "검색 모델 확장팩") {
		t.Fatalf("다시 알렸다: %s", out)
	}
}

func TestPackCmd_켜는_중의_off는_이미_꺼져_있다고_하지_않는다(t *testing.T) {
	putPack(t, home(t), false)
	forgetSeed(t, seed(t), "계약 갱신 절차")
	var out, errOut string
	code := 0
	_, _, on := runWhen(t, "Running past searches", func() { out, errOut, code = run(t, "", "pack", "off") }, "pack", "on")
	if on != 0 || code != 1 || out != "" || !strings.Contains(errOut, "in another terminal") || !strings.Contains(errOut, "Ctrl+C") {
		t.Fatalf("on %d, off %d %q %q", on, code, out, errOut)
	}
	if out := mustRun(t, "", "pack", "off"); !strings.Contains(out, "pack is off") || setUpPack(t).On {
		t.Fatalf("%s", out)
	}
	if out := mustRun(t, "", "pack", "off"); !strings.Contains(out, "off already") {
		t.Fatalf("%s", out)
	}
}

func TestPackCmd_지우지_못한_폴더를_알리되_켠다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folders this user cannot write to")
	}
	h := home(t)
	putPack(t, h, false)
	stuck := filepath.Join(h, "packs", ".install-dead", "lib")
	if err := errors.Join(os.MkdirAll(stuck, 0o700), os.WriteFile(filepath.Join(stuck, "a.so"), nil, 0o600), os.Chmod(stuck, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	out, errOut, code := run(t, "", "pack", "on")
	if code != 0 || !strings.Contains(out, "pack is on") || !strings.Contains(errOut, filepath.Dir(stuck)) || !strings.Contains(errOut, "permission") || strings.Contains(errOut, "goes on when") {
		t.Fatalf("%d %q\n%s", code, errOut, out)
	}
}
