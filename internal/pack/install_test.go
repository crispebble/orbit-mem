package pack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// shop is a home with the pack "1" switched on and its vectors made, and a server that has the archive of the pack "2".
type shop struct {
	*box
	old, fresh CatalogEntry
	bundle     bundle
	mu         sync.Mutex // 다른 프로세스의 설치도 서버에 묻는다
	answer     http.HandlerFunc
	asked      int
}

func (s *shop) answers(h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = h
}

func (s *shop) downloads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

// bundle says what is in an archive. Its zero value but for version is a pack that works.
type bundle struct {
	version string
	behave  *fake
	change  func(m map[string]any, files map[string][]byte) // before the archive is written
	entries []tar.Header                                    // more entries, without content
}

// write gives the archive: pack.json first, then regular files only, as scripts/pack/bundle.py makes it.
func (b bundle) write(t *testing.T, name string) []byte {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// 압축 파일에는 링크를 넣지 못하므로, 실행기는 이 시험 실행 파일을 실행기의 이름으로 부르는 스크립트다.
	script := "#!/bin/sh\nd=${0%/*}\n[ -e \"$d/" + manifest.EncoderFile + "-run\" ] || /bin/ln -s '" + self + "' \"$d/" + manifest.EncoderFile +
		"-run\"\nexec \"$d/" + manifest.EncoderFile + "-run\" \"$@\"\n"
	files := map[string][]byte{manifest.BodyFile: []byte("body " + b.version), manifest.HeadFile: []byte("head"), manifest.VocabFile: testVocab(),
		manifest.EncoderFile: []byte(script), "LICENSES/model.txt": []byte("license")}
	m := map[string]any{"protocol": 1, "name": name, "version": b.version, "kind": "sparse",
		"model":   map[string]string{"name": "m", "url": "https://example.com/m", "commit": "c"},
		"license": "Apache-2.0", "languages": []string{"ko"}, "maxTokens": 512, "scale": testScale, "minMemoryMB": 1,
		"selfCheck": map[string]any{"query": "계약", "texts": []string{"점검 계약", "점검 백업", "점검 안내"}, "scores": []float64{1, 0, 0}}}
	// 가짜 실행기의 낱말 표에서 자가 점검의 첫 점수: 무게 2 × 세기 3.52 ÷ √2
	m["selfCheck"].(map[string]any)["scores"] = []float64{4.978, 0, 0}
	var list []map[string]any
	for path, content := range files {
		sum := sha256.Sum256(content)
		list = append(list, map[string]any{"path": path, "size": len(content), "sha256": hex.EncodeToString(sum[:])})
	}
	m["files"] = list
	if b.change != nil {
		b.change(m, files)
	}
	if b.behave != nil {
		files[fakeFile], _ = json.Marshal(b.behave)
	}
	first, _ := json.Marshal(m)
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := tar.NewWriter(gz)
	put := func(h tar.Header, content []byte) {
		h.Size = int64(len(content))
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	put(tar.Header{Name: manifest.FileName, Mode: 0o644, Typeflag: tar.TypeReg}, first)
	for path, content := range files {
		mode := int64(0o644)
		if path == manifest.EncoderFile {
			mode = 0o755
		}
		put(tar.Header{Name: path, Mode: mode, Typeflag: tar.TypeReg}, content)
	}
	for _, h := range b.entries {
		put(h, nil)
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func newShop(t *testing.T) *shop {
	t.Helper()
	testtier.Heavy(t, "file SQLite, process, localhost server")
	if runtime.GOOS == "windows" {
		t.Skip("the encoder of the test archive is a shell script")
	}
	s := &shop{bundle: bundle{version: "2"}}
	s.old, _ = Current()
	s.old.Version, s.old.Platforms = "1", nil
	restore := SwapCatalog([]CatalogEntry{s.old})
	t.Cleanup(restore)
	free, total := freeSpace, totalMemory
	freeSpace, totalMemory = func(string) (int64, error) { return 1 << 40, nil }, func() (int64, error) { return 16 << 30, nil }
	t.Cleanup(func() { freeSpace, totalMemory = free, total })
	s.box = newBox(t)
	// testPack의 자가 점검 점수는 견줄 일이 없던 값이다.
	file := filepath.Join(s.dir, manifest.FileName)
	raw, _ := os.ReadFile(file)
	if err := os.WriteFile(file, bytes.Replace(raw, []byte(`"scores":[1,0,0]`), []byte(`"scores":[4.978,0,0]`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	s.save("계약 해지")
	s.save("백업 복구")
	s.work()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked++
		answer := s.answer
		s.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	s.fresh = s.old
	s.fresh.Version = "2"
	s.fresh.Platforms = map[string]Download{platform: {URL: server.URL + "/pack.tar.gz"}}
	s.publish(s.bundle)
	return s
}

// publish makes the catalog list the archive of b as the newest pack.
func (s *shop) publish(b bundle) []byte {
	s.t.Helper()
	raw := b.write(s.t, s.old.Name)
	s.answers(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) })
	sum := sha256.Sum256(raw)
	d := s.fresh.Platforms[platform]
	d.Size, d.SHA256 = int64(len(raw)), hex.EncodeToString(sum[:])
	s.fresh.Platforms = map[string]Download{platform: d}
	SwapCatalog([]CatalogEntry{s.old, s.fresh})
	return raw
}

func (s *shop) install(p Progress) (Result, error) {
	testtier.Heavy(s.t, "file SQLite, process")
	return Install(context.Background(), InstallInput{Home: s.home, Progress: p})
}

func (s *shop) mustInstall() Result {
	s.t.Helper()
	r, err := s.install(Progress{})
	if err != nil {
		s.t.Fatal(err)
	}
	return r
}

func (s *shop) setting() *config.SearchPack {
	s.t.Helper()
	c, err := s.load()
	if err != nil {
		s.t.Fatal(err)
	}
	return c.SearchPack
}

func (s *shop) settingsFile() string {
	s.t.Helper()
	b, err := os.ReadFile(s.config())
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *shop) wantSetting(version string, on bool) {
	s.t.Helper()
	if got := s.setting(); got == nil || got.Name != s.old.Name || got.Version != version || got.On != on {
		s.t.Errorf("설정 %+v, want %s on=%v", got, version, on)
	}
}

// folders are the entries of packs and of the pack below it.
func (s *shop) folders() []string {
	s.t.Helper()
	out := []string{}
	for _, dir := range []string{"", s.old.Name} {
		list, err := os.ReadDir(filepath.Join(s.home, packsName, dir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.t.Fatal(err)
		}
		for _, e := range list {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func (s *shop) fingerprints() []string {
	s.t.Helper()
	db := s.raw()
	defer db.Close()
	rows, err := db.Query(`SELECT fingerprint FROM models UNION SELECT fingerprint FROM vectors UNION SELECT fingerprint FROM skips`)
	if err != nil {
		s.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			s.t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

// wantUntouched checks what must hold wherever an install fails or stops before the settings change: the settings are
// the bytes they were, finds still use the old pack, and no half download or folder is left.
func (s *shop) wantUntouched(settings string) {
	s.t.Helper()
	if got := s.settingsFile(); got != settings {
		s.t.Errorf("설정이 바뀌었다: %s", got)
	}
	if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
		s.t.Errorf("옛 버전으로 찾지 못한다: %+v", m)
	}
	for _, f := range s.folders() {
		if strings.HasPrefix(f, tempPrefix) {
			s.t.Errorf("임시 폴더가 남았다: %s", f)
		}
	}
	s.wantWholeFolders()
}

// wantWholeFolders checks that every pack folder is a whole pack.
func (s *shop) wantWholeFolders() {
	s.t.Helper()
	list, err := os.ReadDir(filepath.Join(s.home, packsName, s.old.Name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.t.Fatal(err)
	}
	for _, e := range list {
		dir := Dir(s.home, s.old.Name, e.Name())
		if m, err := manifest.Read(dir); err != nil || m.Verify(dir) != nil {
			s.t.Errorf("반쪽 폴더 %s: %v", e.Name(), err)
		}
	}
}

// wantInstalled checks a finished install of the pack "2".
func (s *shop) wantInstalled() {
	s.t.Helper()
	s.wantSetting("2", true)
	if got := s.folders(); !slices.Equal(got, []string{s.old.Name, filepath.Join(s.old.Name, "2")}) {
		s.t.Errorf("폴더 %q", got)
	}
	s.wantWholeFolders()
	m, err := manifest.Read(Dir(s.home, s.old.Name, "2"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.m = m
	if got := s.fingerprints(); !slices.Equal(got, []string{s.fingerprint()}) {
		s.t.Errorf("지문 %q, want %q", got, s.fingerprint())
	}
	s.wantAllFilled()
	if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
		s.t.Errorf("새 버전으로 찾지 못한다: %+v", m)
	}
}

func TestInstall_받아서_켜고_옛_버전과_다른_지문의_벡터를_지운다(t *testing.T) {
	s := newShop(t)
	c, _ := s.load()
	c.BackupKeep = 5
	if err := config.Save(s.config(), c); err != nil {
		t.Fatal(err)
	}
	// 글 규칙이 바뀌기 전에 같은 버전으로 만든 벡터: 이름과 버전은 같고 지문만 다르다.
	db := s.raw()
	for _, q := range []string{
		`INSERT INTO models(fingerprint, name, version) VALUES('stale', '` + s.old.Name + `', '2')`,
		`INSERT INTO vectors(fingerprint, memory_id, text_key, v) VALUES('stale', 'm-1', x'00', x'060064')`,
		`INSERT INTO skips(fingerprint, memory_id, text_key, tries, error) VALUES('stale', 'm-2', x'00', 3, 'x')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	outside := filepath.Join(s.home, "packs-of-mine.txt")
	if err := os.WriteFile(outside, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	var steps []Step
	var bytesDone, bytesTotal int64
	var filled, memories int
	r, err := s.install(Progress{Step: func(st Step) { steps = append(steps, st) },
		Download: func(d, n int64) { bytesDone, bytesTotal = d, n }, Fill: func(d, n int) { filled, memories = d, n }})
	if err != nil {
		t.Fatal(err)
	}
	if !r.On || r.Version != "2" || r.Kept != "" || r.Late != nil || r.Vectors != 2 || r.Total != 2 || !r.Check.Skipped {
		t.Errorf("%+v", r)
	}
	if want := []Step{StepDownload, StepUnpack, StepSelfCheck, StepFill, StepCompare, StepSwitch, StepFinish}; !slices.Equal(steps, want) {
		t.Errorf("차례 %v, want %v", steps, want)
	}
	if size := s.fresh.Platforms[platform].Size; bytesDone != size || bytesTotal != size || filled != 2 || memories != 2 {
		t.Errorf("진행 %d/%d, %d/%d", bytesDone, bytesTotal, filled, memories)
	}
	s.wantInstalled()
	if c, _ := s.load(); c.BackupKeep != 5 {
		t.Error("다른 설정이 바뀌었다")
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "mine" {
		t.Errorf("packs 밖의 파일: %q %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(Dir(s.home, s.old.Name, "2"), manifest.EncoderFile)); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("실행기의 권한 %v %v", st, err)
	}
}

func TestInstall_준_파일로_받지_않고_설치한다(t *testing.T) {
	s := newShop(t)
	from := filepath.Join(t.TempDir(), "pack.tar.gz")
	raw := s.publish(s.bundle)
	if err := os.WriteFile(from, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := s.settingsFile()
	if err := os.WriteFile(from, append(bytes.Clone(raw[:len(raw)-1]), raw[len(raw)-1]^1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), InstallInput{Home: s.home, From: from}); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("다른 파일을 받아들였다: %v", err)
	}
	s.wantUntouched(settings)
	if err := os.WriteFile(from, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), InstallInput{Home: s.home, From: from}); err != nil {
		t.Fatal(err)
	}
	s.wantInstalled()
	if s.downloads() != 0 {
		t.Errorf("서버에 %d번 물었다", s.downloads())
	}
	if b, err := os.ReadFile(from); err != nil || !bytes.Equal(b, raw) {
		t.Error("준 파일이 달라졌다")
	}
}

var stepsBeforeSwitch = map[string]Step{"내려받기": StepDownload, "풀기": StepUnpack, "자가 점검": StepSelfCheck, "채우기": StepFill, "비교": StepCompare, "켜기 직전": StepSwitch}

func TestInstall_어느_단계에서_멈춰도_설정과_옛_버전이_그대로이고_다시_하면_끝난다(t *testing.T) {
	for name, at := range stepsBeforeSwitch {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			settings := s.settingsFile()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := Install(ctx, InstallInput{Home: s.home, Progress: Progress{Step: func(st Step) {
				if st == at {
					cancel()
				}
			}}})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err %v", err)
			}
			s.wantUntouched(settings)
			s.mustInstall()
			s.wantInstalled()
		})
	}
	t.Run("켠 뒤에는 새 버전이다", func(t *testing.T) {
		s := newShop(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r, err := Install(ctx, InstallInput{Home: s.home, Progress: Progress{Step: func(st Step) {
			if st == StepFinish {
				cancel()
			}
		}}})
		if err != nil || !r.On {
			t.Fatalf("%+v %v", r, err)
		}
		s.wantInstalled()
	})
}

const childEnv = "PACK_TEST_INSTALL"

// 다른 프로세스로 도는 설치. 정한 단계에서 스스로를 강제로 끝낸다.
func TestInstallChild(t *testing.T) {
	raw := os.Getenv(childEnv)
	if raw == "" {
		t.Skip("run by the test of killed installs")
	}
	testtier.Heavy(t, "file SQLite, process")
	var in struct {
		Home    string
		At      Step
		Catalog []CatalogEntry
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	SwapCatalog(in.Catalog)
	freeSpace, totalMemory = func(string) (int64, error) { return 1 << 40, nil }, func() (int64, error) { return 16 << 30, nil }
	_, err := Install(context.Background(), InstallInput{Home: in.Home, Progress: Progress{Step: func(st Step) {
		if st == in.At {
			p, _ := os.FindProcess(os.Getpid())
			_ = p.Kill()
			select {}
		}
	}}})
	t.Fatalf("끝까지 갔다: %v", err)
}

func (s *shop) killInstallAt(at Step) {
	s.t.Helper()
	testtier.Heavy(s.t, "process")
	raw, _ := json.Marshal(map[string]any{"Home": s.home, "At": at, "Catalog": []CatalogEntry{s.old, s.fresh}})
	cmd := exec.Command(os.Args[0], "-test.run=^TestInstallChild$")
	cmd.Env = append(os.Environ(), childEnv+"="+string(raw))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		s.t.Fatalf("%v %s", err, out)
	}
}

func TestInstall_강제로_끝난_설치의_뒤를_다음_설치와_지우기가_치운다(t *testing.T) {
	for name, at := range stepsBeforeSwitch {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			settings := s.settingsFile()
			s.killInstallAt(at)
			if got := s.settingsFile(); got != settings {
				t.Errorf("설정이 바뀌었다: %s", got)
			}
			if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
				t.Errorf("옛 버전으로 찾지 못한다: %+v", m)
			}
			s.wantWholeFolders()
			if !slices.ContainsFunc(s.folders(), func(f string) bool { return strings.HasPrefix(f, tempPrefix) }) {
				t.Error("임시 폴더가 없다: 시험이 치울 것을 만들지 못했다")
			}
			asked := s.downloads()
			s.mustInstall()
			s.wantInstalled()
			if again := s.downloads() - asked; again != map[bool]int{true: 0, false: 1}[at >= StepFill] {
				t.Errorf("다시 %d번 받았다", again)
			}
		})
	}
	t.Run("켠 뒤", func(t *testing.T) {
		s := newShop(t)
		s.killInstallAt(StepFinish)
		s.wantSetting("2", true)
		if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
			t.Errorf("새 버전으로 찾지 못한다: %+v", m)
		}
		s.mustInstall() // 치우지 못한 옛 버전을 치운다
		s.wantInstalled()
	})
	t.Run("지우기", func(t *testing.T) {
		s := newShop(t)
		s.killInstallAt(StepUnpack)
		if left, err := Remove(context.Background(), s.home, func() {}); left != (Left{}) || err != nil {
			t.Fatal(left, err)
		}
		if got := s.folders(); len(got) != 0 {
			t.Errorf("남은 것 %q", got)
		}
	})
}

func TestInstall_실패하면_까닭을_말하고_설정과_옛_버전이_그대로다(t *testing.T) {
	raw := func(status int, change func([]byte) []byte) func(*shop) {
		return func(s *shop) {
			b := change(s.publish(s.bundle))
			s.answers(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = w.Write(b) })
		}
	}
	made := func(b bundle) func(*shop) { return func(s *shop) { b.version = "2"; s.publish(b) } }
	same := func(b []byte) []byte { return b }
	header := func(name string, kind byte) func(*shop) {
		return made(bundle{entries: []tar.Header{{Name: name, Typeflag: kind, Linkname: "pack.json", Mode: 0o644}}})
	}
	manifestWith := func(key string, value any) func(*shop) {
		return made(bundle{change: func(m map[string]any, _ map[string][]byte) { m[key] = value }})
	}
	check := func(second string, scores ...float64) map[string]any {
		return map[string]any{"query": "계약", "texts": []string{"점검 계약", second, "점검 안내"}, "scores": scores}
	}
	for name, c := range map[string]struct {
		prepare func(*shop)
		want    string
	}{
		"없는 주소":          {raw(404, same), "404"},
		"다른 내용":          {raw(200, func(b []byte) []byte { b = bytes.Clone(b); b[len(b)/2] ^= 1; return b }), "SHA-256"},
		"잘린 파일":          {raw(200, func(b []byte) []byte { return b[:len(b)/2] }), "SHA-256"},
		"더 긴 파일":         {raw(200, func(b []byte) []byte { return append(bytes.Clone(b), 0) }), "SHA-256"},
		"위로 나가는 이름":      {header("../outside", tar.TypeReg), "outside"},
		"안에서 위로 나가는 이름":  {header("lib/../../outside", tar.TypeReg), "outside"},
		"절대 경로":          {header("/outside", tar.TypeReg), "outside"},
		"Windows의 절대 경로": {header(`C:\outside`, tar.TypeReg), "outside"},
		"Windows의 위 폴더":  {header(`..\outside`, tar.TypeReg), "outside"},
		"심볼릭 링크":         {header("link", tar.TypeSymlink), "link"},
		"하드 링크":          {header("link", tar.TypeLink), "link"},
		"폴더 항목":          {header("lib/", tar.TypeDir), "lib/"},
		"같은 이름 둘":        {header("LICENSES/model.txt", tar.TypeReg), "model.txt"},
		"다른 이름의 확장팩":     {manifestWith("name", "other"), "SHA-256"},
		"다른 버전의 확장팩":     {manifestWith("version", "3"), "SHA-256"},
		"모르는 규약":         {manifestWith("protocol", 9), "protocol 9"},
		"파일의 해시가 다름": {made(bundle{change: func(_ map[string]any, files map[string][]byte) {
			files[manifest.HeadFile] = []byte("HEAD")
		}}), manifest.HeadFile},
		"파일이 빠짐":      {made(bundle{change: func(_ map[string]any, files map[string][]byte) { delete(files, manifest.HeadFile) }}), manifest.HeadFile},
		"실행기가 뜨지 않음":  {made(bundle{behave: &fake{Start: "exit"}}), "no such file"},
		"실행기가 계산 못 함": {made(bundle{behave: &fake{On: "*", Do: "crash"}}), "encoder"},
		"점수가 다름":      {manifestWith("selfCheck", check("점검 백업", 5.3, 0, 0)), "5.300"},
		"차례가 다름":      {manifestWith("selfCheck", check("계약 점검", 4.978, 4.9, 0)), "4.978, not 4.978"},
		"모든 기억이 실패":   {made(bundle{behave: &fake{Sick: 3}}), "too long"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			var progress Progress
			if name == "모든 기억이 실패" {
				// 자가 점검의 답은 멀쩡하다. 답하지 않을 글만 남은 채우기부터 한도를 줄인다.
				limit(t, endless)
				progress.Step = func(at Step) {
					if at == StepFill {
						encoderLimits.text = hangLimit
					}
				}
			}
			c.prepare(s)
			settings := s.settingsFile()
			_, err := s.install(progress)
			if err == nil {
				t.Fatal("성공했다")
			}
			if !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "계약 해지") {
				t.Errorf("까닭 %q에 %q가 없거나 기억의 글이 있다", err, c.want)
			}
			s.wantUntouched(settings)
			if _, err := os.Lstat(filepath.Join(s.home, "outside")); err == nil {
				t.Error("packs 밖에 썼다")
			}
			if _, err := os.Lstat(filepath.Join(s.home, packsName, "outside")); err == nil {
				t.Error("임시 폴더 밖에 썼다")
			}
		})
	}
}

func TestInstall_받다가_멈추면_끊는다(t *testing.T) {
	s := newShop(t)
	was := stallLimit
	stallLimit = 50 * time.Millisecond // 기다리는 쪽이 짧으면 붐비는 컴퓨터에서도 결과가 같다
	t.Cleanup(func() { stallLimit = was })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	s.answers(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("begin"))
		w.(http.Flusher).Flush()
		<-release
	})
	settings := s.settingsFile()
	_, err := s.install(Progress{})
	var d *DownloadError
	if !errors.As(err, &d) || !errors.Is(err, errStalled) || d.URL == "" || d.SHA256 == "" {
		t.Fatalf("%v", err)
	}
	s.wantUntouched(settings)
}

func homeFiles(t *testing.T, home string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(home, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := e.Info()
		if err == nil && !e.IsDir() && !strings.HasSuffix(p, "-shm") && !strings.HasSuffix(p, "-wal") {
			fmt.Fprintln(&b, p, st.Size(), st.ModTime().UnixNano())
		} else {
			fmt.Fprintln(&b, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestPreflight_할_수_없으면_아무것도_만들지_않는다(t *testing.T) {
	testtier.Heavy(t, "file SQLite, process")
	for name, c := range map[string]struct {
		prepare func(t *testing.T, s *shop) (from string)
		want    string
	}{
		"목록에 없음": {func(*testing.T, *shop) string { SwapCatalog(nil); return "" }, "orbit-mem update"},
		"플랫폼이 없음": {func(_ *testing.T, s *shop) string {
			s.fresh.Platforms = map[string]Download{"plan9-mips": {}}
			SwapCatalog([]CatalogEntry{s.fresh})
			return ""
		}, platform},
		"주소가 비었음": {func(_ *testing.T, s *shop) string {
			s.fresh.Platforms = map[string]Download{platform: {}}
			SwapCatalog([]CatalogEntry{s.fresh})
			return s.config() // 파일을 주어도 해시가 없으면 받지 않는다
		}, "published"},
		"해시가 비었음": {func(_ *testing.T, s *shop) string {
			d := s.fresh.Platforms[platform]
			d.SHA256 = ""
			s.fresh.Platforms = map[string]Download{platform: d}
			SwapCatalog([]CatalogEntry{s.fresh})
			return ""
		}, "published"},
		"메모리가 모자람": {func(*testing.T, *shop) string {
			totalMemory = func() (int64, error) { return 6 << 30, nil }
			return ""
		}, "8 GB"},
		"디스크가 모자람": {func(*testing.T, *shop) string {
			freeSpace = func(string) (int64, error) { return minFreeBytes - 1, nil }
			return ""
		}, "1 GB"},
		"준 파일이 없음": {func(_ *testing.T, s *shop) string { return filepath.Join(s.home, "none") }, "none"},
		"준 것이 폴더":  {func(_ *testing.T, s *shop) string { return s.home }, "not a file"},
		"설정을 읽지 못함": {func(t *testing.T, s *shop) string {
			if err := os.WriteFile(s.config(), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		}, ""},
		"이전하지 않은 기억 DB": {func(t *testing.T, s *shop) string {
			db, err := sqlitedb.OpenWith(config.Paths{Home: s.home}.DB(), sqlitedb.Options{Existing: true})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`UPDATE meta SET value='4' WHERE key='schema.version'`); err != nil {
				t.Fatal(err)
			}
			return ""
		}, "orbit-mem doctor"},
		"packs가 링크": {func(t *testing.T, s *shop) string {
			away := filepath.Join(t.TempDir(), "away")
			if err := os.Rename(filepath.Join(s.home, packsName), away); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(away, filepath.Join(s.home, packsName)); err != nil {
				t.Fatal(err)
			}
			return ""
		}, packsName},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			from := c.prepare(t, s)
			before := homeFiles(t, s.home)
			if _, err := Preflight(s.home, from); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Preflight: %v, want %q", err, c.want)
			}
			if _, err := Install(context.Background(), InstallInput{Home: s.home, From: from}); err == nil {
				t.Error("설치했다")
			}
			if after := homeFiles(t, s.home); after != before {
				t.Errorf("홈이 바뀌었다:\n%s\n%s", before, after)
			}
			if s.downloads() != 0 {
				t.Error("내려받으려 했다")
			}
		})
	}
	s := newShop(t)
	totalMemory = func() (int64, error) { return 7700 << 20, nil } // 8GB 컴퓨터가 Linux에서 말하는 크기
	if o, err := Preflight(s.home, ""); err != nil || o.Memories != 2 || o.Version != "2" || o.Download.Size == 0 {
		t.Errorf("%+v %v", o, err)
	}
}

func TestInstall_그사이_바뀐_설정을_덮지_않는다(t *testing.T) {
	for name, at := range stepsBeforeSwitch {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			_, err := s.install(Progress{Step: func(st Step) {
				if st == at {
					if _, err := TurnOff(s.home); err != nil {
						t.Error(err)
					}
				}
			}})
			if !errors.Is(err, ErrChanged) {
				t.Fatalf("%v", err)
			}
			s.wantSetting("1", false)
		})
	}
	t.Run("다른 설정은 남는다", func(t *testing.T) {
		s := newShop(t)
		if _, err := s.install(Progress{Step: func(st Step) {
			if st == StepSwitch {
				c, _ := s.load()
				c.BackupKeep = 7
				if err := config.Save(s.config(), c); err != nil {
					t.Error(err)
				}
			}
		}}); err != nil {
			t.Fatal(err)
		}
		if c, _ := s.load(); c.BackupKeep != 7 {
			t.Errorf("backupKeep %d", c.BackupKeep)
		}
		s.wantInstalled()
	})
	t.Run("켠 직후에 끄면 꺼진 채다", func(t *testing.T) {
		s := newShop(t)
		r, err := s.install(Progress{Step: func(st Step) {
			if st == StepFinish {
				if _, err := TurnOff(s.home); err != nil {
					t.Error(err)
				}
			}
		}})
		if !errors.Is(err, ErrChanged) || r.On {
			t.Fatalf("%+v %v", r, err)
		}
		s.wantSetting("2", false)
	})
}

func TestInstall_채우는_중의_끄기는_기다리지_않고_다음_기억에서_멈춘다(t *testing.T) {
	s := newShop(t)
	s.saveMany(20)
	done := 0
	_, err := s.install(Progress{Fill: func(d, _ int) {
		if done = d; d == 1 {
			if was, err := TurnOff(s.home); err != nil || !was { // 설치가 잠금을 쥐고 있는 지금 돌아온다
				t.Error(was, err)
			}
		}
	}})
	if !errors.Is(err, ErrChanged) || done != 1 {
		t.Fatalf("%v, 기억 %d건", err, done)
	}
	s.wantSetting("1", false)
}

func TestRemove_채우는_설치를_다음_기억에서_멈추고_모두_지운다(t *testing.T) {
	s := newShop(t)
	s.saveMany(20)
	type answer struct {
		left Left
		err  error
	}
	waiting, removed, done := make(chan struct{}), make(chan answer, 1), 0
	_, err := s.install(Progress{Fill: func(d, _ int) {
		if done = d; d == 1 {
			go func() {
				left, err := Remove(context.Background(), s.home, func() { close(waiting) })
				removed <- answer{left, err}
			}()
			<-waiting // 설정에서는 이미 뺐고, 잠금을 기다린다
		}
	}})
	if !errors.Is(err, ErrChanged) || done != 1 {
		t.Fatalf("%v, 기억 %d건", err, done)
	}
	if a := <-removed; a.err != nil {
		t.Fatal(a.err)
	}
	s.wantRemoved()
}

// wantRemoved checks that nothing of a pack is left but the lock files.
func (s *shop) wantRemoved() {
	s.t.Helper()
	if got := s.setting(); got != nil {
		s.t.Errorf("설정 %+v", got)
	}
	list, _ := os.ReadDir(s.home)
	for _, e := range list {
		if n := e.Name(); n == packsName || (strings.HasPrefix(n, VectorsName) && !strings.HasSuffix(n, ".lock")) {
			s.t.Errorf("%s가 남았다", n)
		}
	}
}

// 처음 설치에는 뺄 설정이 없어 지우기가 멈추게 하지 못한다. 지우기는 끝나기를 기다려 설치가 켠 것까지 지운다.
func TestRemove_처음_설치가_도는_중이면_기다려서_지운다(t *testing.T) {
	s := newShop(t)
	if _, err := Remove(context.Background(), s.home, func() {}); err != nil {
		t.Fatal(err)
	}
	waiting, removed := make(chan struct{}), make(chan error, 1)
	if _, err := s.install(Progress{Step: func(st Step) {
		if st == StepCompare {
			go func() {
				_, err := Remove(context.Background(), s.home, func() { close(waiting) })
				removed <- err
			}()
			<-waiting
		}
	}}); err != nil && !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	s.wantRemoved()
}

func TestInstall_도는_설치가_있으면_시작하지_않고_지우기는_그_임시_폴더를_둔다(t *testing.T) {
	s := newShop(t)
	var second error
	var left Left
	during := 0
	_, err := s.install(Progress{Step: func(st Step) {
		if st == StepUnpack {
			_, second = s.install(Progress{})
			err := os.MkdirAll(filepath.Join(s.home, packsName, gonePrefix+"x", "lib"), 0o700) // 지우다 끊긴 것은 설치의 것이 아니다
			if err != nil {
				t.Error(err)
			}
			if left, err = Remove(context.Background(), s.home, func() {}); err != nil {
				t.Error(err)
			}
			during = len(s.folders())
		}
	}})
	if list, _ := os.ReadDir(filepath.Join(s.home, packsName)); len(list) != 0 {
		t.Errorf("남은 것 %v", list)
	}
	if during != 1 { // 도는 설치의 것 하나뿐이다
		t.Errorf("지운 직후 폴더 %d개", during)
	}
	if second == nil || errors.Is(second, ErrChanged) || !left.Install || left.Others {
		t.Fatalf("둘째 설치 %v, left %+v", second, left)
	}
	if !errors.Is(err, ErrChanged) { // 임시 폴더는 온전해 풀기와 점검을 지났고, 제자리에 놓기 전에 멈췄다
		t.Fatalf("첫 설치 %v", err)
	}
	s.wantRemoved()
}

func TestInstall_잠금을_기다린다고_알리고_멈출_수_있다(t *testing.T) {
	s := newShop(t)
	settings := s.settingsFile()
	unlock, ok, err := Lock(s.home, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waited := 0
	_, err = Install(ctx, InstallInput{Home: s.home, Progress: Progress{Step: func(st Step) {
		if st == StepWait {
			waited++
			cancel()
		}
	}}})
	if !errors.Is(err, context.Canceled) || waited != 1 {
		t.Fatalf("%v, 알림 %d번", err, waited)
	}
	s.wantUntouched(settings)
	if got := s.folders(); len(got) != 2 {
		t.Errorf("잠금 없이 폴더를 놓았다: %q", got)
	}
}

func TestInstall_막바지에_저장한_기억도_벡터가_생긴다(t *testing.T) {
	for name, at := range map[string]Step{"비교": StepCompare, "켜기 직전": StepSwitch, "켠 직후": StepFinish} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			r, err := s.install(Progress{Step: func(st Step) {
				if st == at {
					s.save("안내 새 기억")
					s.work() // 저장한 쪽이 띄운 채우기: 잠금에 막혀 하는 일이 없다
				}
			}})
			if err != nil || r.Late != nil || r.Total != 3 || r.Vectors != 3 {
				t.Fatalf("%+v %v", r, err)
			}
			s.wantInstalled()
		})
	}
}

func TestInstall_켜져_있는_동안_옛_버전으로_찾는다(t *testing.T) {
	s := newShop(t)
	if _, err := s.install(Progress{Step: func(st Step) {
		if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
			t.Errorf("%d단계에서 찾지 못한다: %+v", st, m)
		}
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestInstall_만들지_못한_기억이_있어도_켜고_수를_준다(t *testing.T) {
	s := newShop(t)
	s.save("안내 실패할 기억")
	s.publish(bundle{version: "2", behave: &fake{On: "실패할", Do: "error"}})
	r := s.mustInstall()
	if !r.On || r.Vectors != 2 || r.Total != 3 {
		t.Fatalf("%+v", r)
	}
	if st := Inspect(s.home, s.setting()); st.Vectors != 2 || st.Total != 3 || !st.Counted {
		t.Errorf("%+v", st)
	}
}

func TestInstall_망가진_같은_버전은_다시_받아_바꾼다(t *testing.T) {
	s := newShop(t)
	s.mustInstall()
	head := filepath.Join(Dir(s.home, s.old.Name, "2"), manifest.HeadFile)
	if err := os.WriteFile(head, []byte("HEAD"), 0o600); err != nil { // 크기는 같다
		t.Fatal(err)
	}
	s.mustInstall()
	s.wantInstalled()
	if s.downloads() != 2 {
		t.Errorf("%d번 받았다", s.downloads())
	}
	s.mustInstall()
	s.wantInstalled()
	if s.downloads() != 2 {
		t.Error("온전한 것을 다시 받았다")
	}
}

func TestPutInPlace_놓지_못하면_있던_것을_되돌린다(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "name", "1")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := putInPlace(filepath.Join(dir, "none"), dst, filepath.Join(dir, "aside")); err == nil {
		t.Fatal("성공했다")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal(err)
	}
}

// crowd records past searches whose answer the pack "2" and "1" push out of the first hits.
func (s *shop) crowd() {
	s.t.Helper()
	// 키워드 점수를 거의 쓰지 않는 확장팩이면 낱말이 표에 없는 답이 밀린다.
	s.old.Keyword, s.fresh.Keyword = 0.0001, 0.0001
	SwapCatalog([]CatalogEntry{s.old, s.fresh})
	answer := s.save("특별조항")
	for i := range checkTop + 2 {
		s.save(fmt.Sprintf("계약 복구 %d", i))
	}
	r := &record{t: s.t, store: s.store, now: time.Now().Add(-48 * time.Hour).UnixMilli()}
	for i := range checkMin {
		session := "s" + strconv.Itoa(i)
		r.found(session, "계약 특별조항", answer.ID)
		r.read(session, answer.ID)
		r.wait(time.Second)
	}
}

func TestInstall_나빠지면_켜지_않고_아무것도_지우지_않는다(t *testing.T) {
	t.Run("켜져 있던 옛 버전", func(t *testing.T) {
		s := newShop(t)
		s.crowd()
		settings := s.settingsFile()
		before := s.fingerprints()
		r := s.mustInstall()
		if r.On || r.Kept != "1" || !r.Check.Worse || r.Check.Searches != checkMin || r.Check.Without != checkMin || r.Check.With != 0 {
			t.Fatalf("%+v", r)
		}
		s.wantUntouched(settings)
		if got := s.folders(); len(got) != 3 {
			t.Errorf("폴더를 지웠다: %q", got)
		}
		if got := s.fingerprints(); len(got) != 2 || !slices.Contains(got, before[0]) {
			t.Errorf("벡터를 지웠다: %q", got)
		}
		s.wantAllFilled() // 잠금에 막힌 동안의 저장도 옛 버전의 벡터가 생긴다
	})
	t.Run("처음 설치는 꺼진 채 두고 force로 켠다", func(t *testing.T) {
		s := newShop(t)
		s.crowd()
		s.choose(nil)
		if r := s.mustInstall(); r.On || r.Kept != "" || !r.Check.Worse {
			t.Fatalf("%+v", r)
		}
		s.wantSetting("2", false)
		if r, err := TurnOn(context.Background(), s.home, false, Progress{}); err != nil || r.On || !r.Check.Worse {
			t.Fatalf("%+v %v", r, err)
		}
		s.wantSetting("2", false)
		if r, err := TurnOn(context.Background(), s.home, true, Progress{}); err != nil || !r.On {
			t.Fatalf("%+v %v", r, err)
		}
		s.wantInstalled()
	})
	t.Run("이미 켜진 같은 버전은 켜진 채다", func(t *testing.T) {
		s := newShop(t)
		s.crowd()
		if r, err := TurnOn(context.Background(), s.home, false, Progress{}); err != nil || !r.On || r.Kept != "1" {
			t.Fatalf("%+v %v", r, err)
		}
		s.wantSetting("1", true)
	})
}

// 비교에 지금 설정을 그대로 주면 꺼진 채로 견주게 된다.
func TestCompare_꺼져_있어도_확장팩과_견주고_아무것도_바꾸지_않는다(t *testing.T) {
	s := newShop(t)
	s.crowd()
	s.work()
	s.turn(false)
	settings := s.settingsFile()
	began := 0
	r, err := Compare(context.Background(), s.home, func() { began++ })
	if err != nil || !r.Worse || r.Scored == 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if s.settingsFile() != settings {
		t.Error("설정이 바뀌었다")
	}
	s.choose(nil)
	if _, err := Compare(context.Background(), s.home, func() { began++ }); !errors.Is(err, ErrNoPack) || began != 1 {
		t.Fatal(err, began)
	}
}

func TestInstall_확장팩이_쓰이지_않은_비교면_켜지_않는다(t *testing.T) {
	s := newShop(t)
	s.crowd()
	s.publish(bundle{version: "2", behave: &fake{On: "특별조항", Do: "error"}}) // 답이 되는 기억에 벡터가 없다
	list, _ := s.store.List(memory.StateCurrent)
	for _, m := range list {
		if m.Title != "특별조항" {
			s.box.forget(m.ID)
		}
	}
	settings := s.settingsFile()
	_, err := s.install(Progress{})
	if !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), "not switched on") {
		t.Fatalf("%v", err)
	}
	if s.settingsFile() != settings {
		t.Error("설정이 바뀌었다")
	}
}

func TestTurnOn_껐다_켜도_벡터를_다시_만들지_않는다(t *testing.T) {
	s := newShop(t)
	s.mustInstall()
	s.dir = Dir(s.home, s.old.Name, "2")
	if was, err := TurnOff(s.home); err != nil || !was {
		t.Fatal(was, err)
	}
	if was, err := TurnOff(s.home); err != nil || was {
		t.Fatal(was, err)
	}
	s.wantSetting("2", false)
	if m := s.find("계약"); m != nil {
		t.Errorf("껐는데 찾는다: %+v", m)
	}
	made := s.count("made")
	r, err := TurnOn(context.Background(), s.home, false, Progress{})
	if err != nil || !r.On || r.Vectors != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if n := s.count("made") - made; n != 3 { // 자가 점검의 글 셋
		t.Errorf("%d번 만들었다", n)
	}
	s.wantInstalled()
}

func TestTurnOn_확장팩에_문제가_있으면_설정을_바꾸지_않는다(t *testing.T) {
	for name, c := range map[string]struct {
		change func(s *shop)
		want   string
	}{
		"파일이 없음":    {func(s *shop) { os.Remove(filepath.Join(s.dir, manifest.HeadFile)) }, "files"},
		"쓸 수 없는 버전": {func(s *shop) { SwapCatalog([]CatalogEntry{s.fresh}) }, "unusable"},
		"뜨지 않음":     {func(s *shop) { s.behave(fake{Start: "exit"}) }, "start"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			s.turn(false)
			settings := s.settingsFile()
			c.change(s)
			_, err := TurnOn(context.Background(), s.home, true, Progress{})
			var problem *Problem
			var start *StartError
			switch {
			case errors.As(err, &problem) && problem.ID == c.want:
			case errors.As(err, &start) && c.want == "start" && start.Path == s.dir:
			default:
				t.Fatalf("%v", err)
			}
			if s.settingsFile() != settings {
				t.Error("설정이 바뀌었다")
			}
		})
	}
	s := newShop(t)
	s.choose(nil)
	if _, err := TurnOn(context.Background(), s.home, false, Progress{}); !errors.Is(err, ErrNoPack) {
		t.Fatal(err)
	}
	if _, err := TurnOff(s.home); !errors.Is(err, ErrNoPack) {
		t.Fatal(err)
	}
}

func TestInstall_기억_DB가_없어도_켠다(t *testing.T) {
	s := newShop(t)
	home := filepath.Join(t.TempDir(), "new")
	if _, err := Install(context.Background(), InstallInput{Home: home}); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(config.Paths{Home: home}.Config())
	if err != nil || c.SearchPack == nil || !c.SearchPack.On {
		t.Fatalf("%+v %v", c.SearchPack, err)
	}
	if _, err := os.Stat(config.Paths{Home: home}.DB()); err == nil {
		t.Error("기억 DB를 만들었다")
	}
	_ = s
}

// foreign puts files, folders and links of a person at every level below packs, and gives
// the check that they are as they were.
func (s *shop) foreign() (check func()) {
	s.t.Helper()
	away := s.t.TempDir()
	packs := filepath.Join(s.home, packsName)
	paths := []string{
		filepath.Join(away, "2", "linked"), filepath.Join(packs, "note.txt"), filepath.Join(packs, "whisper", "large.bin"),
		filepath.Join(packs, "llama", "7b", "weights"), filepath.Join(packs, s.old.Name, "note.txt"),
		filepath.Join(packs, s.old.Name, "mine", "weights"), filepath.Join(packs, s.old.Name, "mine", "2", "weights"),
	}
	for _, p := range paths {
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("mine "+p), 0o600)); err != nil {
			s.t.Fatal(err)
		}
	}
	links := []string{filepath.Join(packs, "link"), filepath.Join(packs, s.old.Name, "link"), filepath.Join(packs, tempPrefix+"link")}
	for _, p := range links {
		if err := os.Symlink(away, p); err != nil {
			s.t.Fatal(err)
		}
	}
	return func() {
		s.t.Helper()
		for _, p := range paths {
			if b, err := os.ReadFile(p); err != nil || string(b) != "mine "+p {
				s.t.Errorf("남의 파일 %s: %q %v", p, b, err)
			}
		}
		for _, p := range links {
			if to, err := os.Readlink(p); err != nil || to != away {
				s.t.Errorf("남의 링크 %s: %v", p, err)
			}
		}
	}
}

// ours adds pack folders that orbit-mem made: one of another version and one of another name, known by their receipts.
func (s *shop) ours() []string {
	s.t.Helper()
	dirs := []string{Dir(s.home, s.old.Name, "0"), Dir(s.home, "older-pack", "7"), filepath.Join(s.home, packsName, tempPrefix+"dead")}
	for _, dir := range dirs {
		if err := errors.Join(os.MkdirAll(filepath.Join(dir, "lib"), 0o700), os.WriteFile(filepath.Join(dir, receiptName), []byte("x"), 0o600)); err != nil {
			s.t.Fatal(err)
		}
	}
	return dirs
}

func wantGone(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("우리 폴더가 남았다: %s %v", dir, err)
		}
	}
}

func TestInstall_켜기_지우기는_우리가_만든_폴더만_지운다(t *testing.T) {
	remove := func(s *shop) error {
		left, err := Remove(context.Background(), s.home, func() {})
		if left != (Left{Others: true}) {
			s.t.Errorf("%+v", left)
		}
		return err
	}
	for name, c := range map[string]struct {
		run  func(*shop) error
		keep string // the version that is on then
	}{
		"설치":  {func(s *shop) error { _, err := s.install(Progress{}); return err }, "2"},
		"켜기":  {func(s *shop) error { return onAgain(s) }, "1"},
		"지우기": {remove, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			gone := s.ours()
			check := s.foreign()
			if err := c.run(s); err != nil {
				t.Fatal(err)
			}
			check()
			for _, v := range []string{"1", "2"} {
				if v != c.keep {
					gone = append(gone, Dir(s.home, s.old.Name, v))
				}
			}
			wantGone(t, append(gone, filepath.Join(s.home, packsName, "older-pack"))...)
			if c.keep != "" {
				s.wantSetting(c.keep, true)
				if _, err := os.Stat(Dir(s.home, s.old.Name, c.keep)); err != nil {
					t.Error(err)
				}
				return
			}
			if there, n := Installed(s.home, s.setting()); there || n != 0 {
				t.Error("남의 것을 확장팩으로 센다", there, n)
			}
			if err := remove(s); err != nil { // 다시 해도 같다
				t.Fatal(err)
			}
			check()
		})
	}
}

// onAgain switches the pack off and on.
func onAgain(s *shop) error {
	testtier.Heavy(s.t, "file SQLite, process")
	s.turn(false)
	_, err := TurnOn(context.Background(), s.home, false, Progress{})
	return err
}

// 사람이 packs나 그 안의 이름을 제 폴더로 이은 링크로 바꾸었다. 링크 너머에는 우리가 만든 폴더도 있지만, 무엇도 건드리지 않는다.
func TestInstall_켜기_지우기는_링크_너머를_건드리지_않는다(t *testing.T) {
	for place, link := range map[string]func(*shop) string{
		"packs": func(s *shop) string { return filepath.Join(s.home, packsName) },
		"이름":    func(s *shop) string { return filepath.Join(s.home, packsName, s.old.Name) },
		"버전 폴더": func(s *shop) string { return Dir(s.home, s.old.Name, "1") },
	} {
		for name, run := range map[string]func(*shop) error{
			"설치": func(s *shop) error { _, err := s.install(Progress{}); return err },
			"켜기": onAgain,
			"지우기": func(s *shop) error {
				left, err := Remove(context.Background(), s.home, func() {})
				if !left.Others {
					s.t.Errorf("%+v", left)
				}
				return err
			},
		} {
			t.Run(place+"/"+name, func(t *testing.T) {
				s := newShop(t)
				s.ours()
				models := filepath.Join(t.TempDir(), "models")
				at := link(s)
				if err := errors.Join(os.Rename(at, models), os.Symlink(models, at)); err != nil {
					t.Fatal(err)
				}
				for _, p := range []string{"whisper/large.bin", "llama/7b/weights"} {
					p = filepath.Join(models, p)
					if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte("mine"), 0o600)); err != nil {
						t.Fatal(err)
					}
				}
				before := homeFiles(t, models)
				err := run(s)
				// 설치는 켜져 있던 버전의 폴더가 링크여도 제 폴더를 새로 놓을 수 있다.
				if refused := name == "켜기" || (name == "설치" && place != "버전 폴더"); refused != (err != nil) || (refused && !strings.Contains(err.Error(), at)) {
					t.Errorf("%v", err)
				}
				if to, err := os.Readlink(at); err != nil || to != models {
					t.Errorf("링크: %v", err)
				}
				if after := homeFiles(t, models); after != before {
					t.Errorf("링크 너머가 바뀌었다:\n%s\n%s", before, after)
				}
			})
		}
	}
}

// 살핀 뒤 지우기 앞에 폴더가 링크로 바뀐다.
func TestRemoveOwn_지우는_사이에_링크로_바뀌어도_밖으로_나가지_않는다(t *testing.T) {
	entry, _ := Current()
	for name, swap := range map[string]func(home string) string{
		"packs": func(home string) string { return filepath.Join(home, packsName) },
		"이름":    func(home string) string { return filepath.Join(home, packsName, entry.Name) },
		"버전":    func(home string) string { return Dir(home, entry.Name, entry.Version) },
	} {
		t.Run(name, func(t *testing.T) {
			home, away := t.TempDir(), t.TempDir()
			// 링크 너머에도 같은 모양의 폴더가 있다.
			var kept []string
			for _, dir := range []string{away, filepath.Join(away, entry.Version), filepath.Join(away, entry.Name, entry.Version)} {
				kept = append(kept, filepath.Join(dir, "weights"))
			}
			for _, p := range append([]string{filepath.Join(Dir(home, entry.Name, entry.Version), "body")}, kept...) {
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			at, swapped := swap(home), 0
			if _, err := removeOwn(home, func(own) bool {
				if err := errors.Join(os.Rename(at, at+"-moved"), os.Symlink(away, at)); err != nil {
					t.Skip(err) // Windows에서는 열린 폴더를 옮기지 못하고 링크에 권한이 든다
				}
				swapped++
				return true
			}); err != nil && name == "packs" { // 연 packs는 옮겨도 같은 폴더다
				t.Error(err)
			}
			if to, err := os.Readlink(at); err != nil || to != away {
				t.Errorf("사람이 둔 링크를 지웠다: %v", err)
			}
			if swapped != 1 {
				t.Errorf("%d번 바꿨다", swapped)
			}
			for _, p := range kept {
				if _, err := os.Stat(p); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// packs 안을 가리키는 링크는 연 packs에서도 따라간다. 옮긴 것이 살핀 폴더가 아니면 제자리로 돌려놓는다.
func TestRemoveOwn_지우는_사이에_안쪽을_가리키는_링크로_바뀌면_남의_폴더를_되돌린다(t *testing.T) {
	entry, _ := Current()
	home := t.TempDir()
	mine := filepath.Join(home, packsName, "mine", entry.Version, "weights")
	for _, p := range []string{mine, filepath.Join(Dir(home, entry.Name, entry.Version), "body")} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	at := filepath.Join(home, packsName, entry.Name)
	_, err := removeOwn(home, func(own) bool {
		if err := errors.Join(os.Rename(at, filepath.Join(home, "moved")), os.Symlink("mine", at)); err != nil {
			t.Skip(err)
		}
		return true
	})
	if !errors.Is(err, errNotFolder) {
		t.Error(err)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Error(err)
	}
}

func TestRemove_다른_설정과_기억을_두고_packs까지_지운다(t *testing.T) {
	s := newShop(t)
	c, _ := s.load()
	c.BackupKeep = 4
	if err := config.Save(s.config(), c); err != nil {
		t.Fatal(err)
	}
	gone := s.ours()
	if there, n := Installed(s.home, s.setting()); !there || n == 0 {
		t.Error(there, n)
	}
	if left, err := Remove(context.Background(), s.home, func() {}); left != (Left{}) || err != nil {
		t.Fatal(left, err)
	}
	wantGone(t, gone...)
	s.wantRemoved()
	if c, _ := s.load(); c.BackupKeep != 4 {
		t.Error("다른 설정이 바뀌었다")
	}
	if _, err := os.Stat(config.Paths{Home: s.home}.DB()); err != nil {
		t.Error(err)
	}
	if there, n := Installed(s.home, nil); there || n != 0 {
		t.Error(there, n)
	}
}

// 받아 둔 폴더를 다시 쓰는 설치가 잠금을 얻기 전에 다른 터미널이 그 폴더를 지운다. 켜져 있던 것이 없으면 설정은 그대로라
// 폴더를 보아야만 안다.
func TestInstall_다시_쓰려던_폴더가_사라지면_켜지_않는다(t *testing.T) {
	testtier.Heavy(t, "file SQLite, process")
	reuse := func(t *testing.T, db bool) *shop {
		s := newShop(t)
		s.mustInstall()
		s.choose(nil)
		if !db {
			s.store.Close()
			for _, suffix := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(config.Paths{Home: s.home}.DB() + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			}
		}
		return s
	}
	for name, db := range map[string]bool{"기억 DB가 있음": true, "기억 DB가 없음": false} {
		t.Run(name, func(t *testing.T) {
			s := reuse(t, db)
			_, err := s.install(Progress{Step: func(st Step) {
				if st == StepReuse {
					if _, err := Remove(context.Background(), s.home, func() {}); err != nil {
						t.Error(err)
					}
				}
			}})
			if !errors.Is(err, ErrChanged) || s.setting() != nil {
				t.Fatalf("%v, 설정 %+v", err, s.setting())
			}
		})
	}
	t.Run("크기가 달라짐", func(t *testing.T) {
		s := reuse(t, true)
		_, err := s.install(Progress{Step: func(st Step) {
			if st == StepReuse {
				if err := os.WriteFile(filepath.Join(Dir(s.home, s.old.Name, "2"), manifest.HeadFile), nil, 0o600); err != nil {
					t.Error(err)
				}
			}
		}})
		if !errors.Is(err, ErrChanged) || s.setting() != nil {
			t.Fatalf("%v, 설정 %+v", err, s.setting())
		}
	})
	for name, db := range map[string]bool{"켜기 직전, 기억 DB가 있음": true, "켜기 직전, 기억 DB가 없음": false} {
		t.Run(name, func(t *testing.T) {
			s := reuse(t, db)
			_, err := s.install(Progress{Step: func(st Step) {
				if st == StepSwitch { // 우리 명령은 잠금 때문에 여기 끼지 못한다. 사람이 손으로 지운다
					if err := os.RemoveAll(Dir(s.home, s.old.Name, "2")); err != nil {
						t.Error(err)
					}
				}
			}})
			var p *Problem
			if !errors.As(err, &p) || p.Fix != fixInstall || s.setting() != nil {
				t.Fatalf("%v, 설정 %+v", err, s.setting())
			}
		})
	}
}

// 크기가 같은 채 망가진 파일은 모델이 실패한 뒤에야 보인다. 권한 명령을 그대로 돌리면 문제가 없어져야 한다.
func TestTurnOn_망가진_파일은_다시_설치하라고_하고_그러면_고쳐진다(t *testing.T) {
	s := newShop(t)
	s.mustInstall()
	dir := Dir(s.home, s.old.Name, "2")
	encoder := filepath.Join(dir, manifest.EncoderFile)
	b, err := os.ReadFile(encoder)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(encoder, append([]byte("#!/bin/no"), b[9:]...), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = TurnOn(context.Background(), s.home, false, Progress{})
	var p *Problem
	if !errors.As(err, &p) || p.ID != "files" || p.Fix != fixInstall || !strings.Contains(p.Error(), manifest.EncoderFile) {
		t.Fatalf("%v", err)
	}
	for _, on := range []bool{true, false} { // 꺼 둔 것도 상태는 말한다
		s.turn(on)
		if st := Inspect(s.home, s.setting()); len(st.Problems) != 1 || st.Problems[0].ID != "files" || st.Problems[0].Fix != fixInstall {
			t.Fatalf("켜짐 %v: %+v", on, st)
		}
	}
	s.mustInstall()
	s.wantInstalled()
	if st := Inspect(s.home, s.setting()); st.State != StateOn || len(st.Problems) != 0 || st.LastError != "" {
		t.Fatalf("%+v", st)
	}
}

func TestTurnOn_파일이_온전한데_뜨지_않으면_상태도_다시_켜라고_한다(t *testing.T) {
	s := newShop(t)
	s.behave(fake{Start: "exit"})
	var start *StartError
	if _, err := TurnOn(context.Background(), s.home, false, Progress{}); !errors.As(err, &start) {
		t.Fatal(err)
	}
	if st := Inspect(s.home, s.setting()); len(st.Problems) != 1 || st.Problems[0].ID != "encoder" || st.Problems[0].Fix != fixOn {
		t.Fatalf("%+v", st)
	}
	s.behave(fake{})
	if _, err := TurnOn(context.Background(), s.home, false, Progress{}); err != nil {
		t.Fatal(err)
	}
	if st := Inspect(s.home, s.setting()); len(st.Problems) != 0 {
		t.Fatalf("%+v", st)
	}
}

// 다른 프로세스가 전환 전에 읽은 설정을 전환 뒤에 저장한다. 그러면 옛 버전이 다시 쓰이니 그 폴더와 벡터가 있어야 한다.
func TestInstall_켠_뒤_옛_설정으로_되돌아가면_아무것도_지우지_않는다(t *testing.T) {
	s := newShop(t)
	before, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.install(Progress{Step: func(st Step) {
		if st == StepFinish {
			if err := config.Save(s.config(), before); err != nil {
				t.Error(err)
			}
		}
	}})
	if !errors.Is(err, ErrChanged) || r.On {
		t.Fatalf("%+v %v", r, err)
	}
	s.wantSetting("1", true)
	if m := s.find("계약"); m == nil || len(m.Scores) == 0 {
		t.Errorf("옛 버전으로 찾지 못한다: %+v", m)
	}
	if got := s.fingerprints(); len(got) != 2 {
		t.Errorf("벡터를 지웠다: %q", got)
	}
	s.wantAllFilled()
}

func TestInstall_나빠져도_쓸_수_없는_옛_버전을_계속_쓴다고_하지_않는다(t *testing.T) {
	s := newShop(t)
	s.crowd()
	SwapCatalog([]CatalogEntry{s.fresh})
	r := s.mustInstall()
	if r.On || r.Kept != "" || !r.Check.Worse {
		t.Fatalf("%+v", r)
	}
	s.wantSetting("2", false)
	if got := s.folders(); len(got) != 3 {
		t.Errorf("폴더를 지웠다: %q", got)
	}
	if r, err := TurnOn(context.Background(), s.home, true, Progress{}); err != nil || !r.On {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRemove_기다리다_멈추면_설정에서는_빠져_있다(t *testing.T) {
	s := newShop(t)
	unlock, ok, err := filelock.Lock(filepath.Join(s.home, LockName), 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := Remove(ctx, s.home, cancel); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if s.setting() != nil {
		t.Error("설정에 남았다")
	}
	if len(s.folders()) == 0 {
		t.Error("잠금 없이 지웠다")
	}
}

// 기록에 남길 말로 쓴 오류가 화면에 그대로 나오지 않는다.
func TestExplain_화면의_말로_바꾸고_다음_할_일을_붙인다(t *testing.T) {
	was := i18n.Current()
	t.Cleanup(func() { i18n.Set(was) })
	i18n.Set(i18n.KO)
	for err, want := range map[error]string{
		fmt.Errorf("%w: the encoder ended", ErrEncoder): "the encoder ended",
		ErrNotApplied:                       "orbit-mem pack install",
		fmt.Errorf("%w: behind", ErrSchema): "orbit-mem doctor",
		errNewer:                            "orbit-mem update",
		&ScoreError{Got: 1, Want: 2}:        "orbit-mem update",
	} {
		got := explain(err)
		if text := got.Error(); !errors.Is(got, err) || strings.Contains(text, "pack: ") || strings.Contains(text, "does not work") || !strings.Contains(text, want) {
			t.Errorf("%v: %q", err, text)
		}
		if strings.Contains(got.Error(), "켜지") { // 비교만 하는 명령에도 나오는 글이다
			t.Errorf("켰는지를 말한다: %q", got)
		}
	}
}

// setScores changes the example of the pack in dir: its files stay as the manifest lists them.
func setScores(t *testing.T, dir string, scores ...float64) {
	t.Helper()
	file := filepath.Join(dir, manifest.FileName)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["selfCheck"].(map[string]any)["scores"] = scores
	raw, _ = json.Marshal(m)
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// 다시 켜 보아도 고쳐지지 않는 고장에 pack on을 권하면 안 된다.
func TestTurnOn_계산이_틀리면_상태는_다시_켜라고_하지_않는다(t *testing.T) {
	s := newShop(t)
	setScores(t, s.dir, 9, 0, 0)
	for range 2 {
		if _, err := TurnOn(context.Background(), s.home, false, Progress{}); err == nil || !strings.Contains(err.Error(), "4.978, not 9.000") {
			t.Fatal(err)
		}
		st := Inspect(s.home, s.setting())
		if len(st.Problems) != 1 || st.Problems[0].ID != "self-check" || st.Problems[0].Fix != "orbit-mem update" ||
			!strings.Contains(st.Problems[0].Error(), "4.978, not 9.000") || !strings.Contains(st.LastError, "4.978, not 9.000") {
			t.Fatalf("%+v %v", st, st.Problems)
		}
	}
	// 벡터가 만들어지는 것은 실행기가 돈다는 뜻일 뿐, 계산이 맞다는 뜻이 아니다.
	s.save("새 계약")
	s.work()
	if st := Inspect(s.home, s.setting()); st.Vectors != 3 || len(st.Problems) != 1 || st.Problems[0].ID != "self-check" {
		t.Fatalf("기억을 저장한 뒤: %+v %v", st, st.Problems)
	}
	setScores(t, s.dir, 4.978, 0, 0)
	if _, err := TurnOn(context.Background(), s.home, false, Progress{}); err != nil {
		t.Fatal(err)
	}
	if st := Inspect(s.home, s.setting()); len(st.Problems) != 0 || st.LastError != "" {
		t.Fatalf("%+v", st)
	}
}

// 설치 표시가 먼저 지워진 채 끊기면, 목록에 없는 버전은 우리 것인 줄 알 길이 없다.
func TestRemove_지우다_실패해도_다시_부르면_다_지운다(t *testing.T) {
	testtier.Heavy(t, "file SQLite, process")
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folders this user cannot write to")
	}
	for name, again := range map[string]func(*shop) error{
		"지우기": func(s *shop) error { _, err := Remove(context.Background(), s.home, func() {}); return err },
		"설치":  func(s *shop) error { _, err := s.install(Progress{}); return err },
		"켜기": func(s *shop) error {
			_, err := TurnOn(context.Background(), s.home, false, Progress{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			if name == "켜기" {
				s.mustInstall()
			}
			dirs := s.ours()
			stuck := filepath.Join(dirs[1], "lib")
			if err := errors.Join(os.WriteFile(filepath.Join(stuck, "a.so"), nil, 0o600), os.Chmod(stuck, 0o500)); err != nil {
				t.Fatal(err)
			}
			writable := func() {
				_ = filepath.WalkDir(filepath.Join(s.home, packsName), func(p string, e fs.DirEntry, err error) error {
					if err == nil && e.IsDir() {
						_ = os.Chmod(p, 0o700)
					}
					return nil
				})
			}
			t.Cleanup(writable)
			if left, err := removeOwn(s.home, func(o own) bool { return o.name == "older-pack" }); err == nil || left {
				t.Fatalf("실패하지 않았다: %v %v", left, err)
			}
			if there, _ := Installed(s.home, nil); !there {
				t.Error("남은 것을 세지 않는다")
			}
			writable()
			if err := again(s); err != nil {
				t.Fatal(err)
			}
			for _, f := range s.folders() {
				if strings.HasPrefix(f, "older-pack") || strings.HasPrefix(f, tempPrefix) {
					t.Errorf("남았다: %s", f)
				}
			}
		})
	}
}

// 옮기지 못하면 하나도 지우지 않는다.
func TestRemove_옮기지_못한_폴더는_온전히_남고_까닭을_말한다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folders this user cannot write to")
	}
	s := newShop(t)
	above := filepath.Dir(s.dir)
	if err := os.Chmod(above, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(above, 0o700) })
	before := homeFiles(t, s.dir)
	if _, err := Remove(context.Background(), s.home, func() {}); err == nil || !strings.Contains(err.Error(), "could not be removed") {
		t.Fatal(err)
	}
	if after := homeFiles(t, s.dir); after != before {
		t.Errorf("반쯤 지웠다:\n%s\n%s", before, after)
	}
}

func TestInstall_받아_둔_것을_확인하다_멈추면_받지_않는다(t *testing.T) {
	s := newShop(t)
	s.mustInstall()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var steps []Step
	_, err := Install(ctx, InstallInput{Home: s.home, Progress: Progress{Step: func(st Step) { steps = append(steps, st) }}})
	if !errors.Is(err, context.Canceled) || len(steps) != 0 {
		t.Fatalf("%v %v", err, steps)
	}
	s.wantInstalled()
}

func TestInstall_지우기는_읽을_수_없는_남의_폴더를_넘어간다(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folders this user cannot read")
	}
	s := newShop(t)
	mine := filepath.Join(s.home, packsName, "mine")
	if err := errors.Join(os.MkdirAll(filepath.Join(mine, "1"), 0o700), os.Chmod(mine, 0)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mine, 0o700) })
	if r := s.mustInstall(); !r.On || r.Late != nil || r.Unremoved != nil {
		t.Fatalf("%+v", r)
	}
	ours := filepath.Dir(s.dir)
	if err := os.Chmod(ours, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ours, 0o700) })
	if _, err := Remove(context.Background(), s.home, func() {}); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("우리 폴더를 열지 못했는데 지웠다고 한다: %v", err)
	}
	if err := os.Chmod(ours, 0o700); err != nil {
		t.Fatal(err)
	}
	if left, err := Remove(context.Background(), s.home, func() {}); err != nil || left != (Left{Others: true}) {
		t.Fatalf("%+v %v", left, err)
	}
	wantGone(t, ours)
	if _, err := os.Lstat(mine); err != nil {
		t.Error(err)
	}
}

func TestMachine_이_컴퓨터의_값을_읽는다(t *testing.T) {
	if n, err := memoryBytes(); err != nil || n < 256<<20 {
		t.Error(n, err)
	}
	if n, err := freeBytes(t.TempDir()); err != nil || n <= 0 {
		t.Error(n, err)
	}
}

// stick puts a folder of another pack in place that this user cannot remove.
func (s *shop) stick() (loosen func()) {
	s.t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		s.t.Skip("needs folders this user cannot write to")
	}
	stuck := filepath.Join(s.ours()[1], "lib")
	if err := errors.Join(os.WriteFile(filepath.Join(stuck, "a.so"), nil, 0o600), os.Chmod(stuck, 0o500)); err != nil {
		s.t.Fatal(err)
	}
	loosen = func() {
		_ = filepath.WalkDir(filepath.Join(s.home, packsName), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
	}
	s.t.Cleanup(loosen)
	return loosen
}

func TestInstall_지우지_못하는_폴더가_있어도_설치하고_끝에_알린다(t *testing.T) {
	s := newShop(t)
	loosen := s.stick()
	wantTold := func(name string, r Result, err error) {
		t.Helper()
		if err != nil || r.Late != nil || r.Unremoved == nil {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
		for _, want := range []string{filepath.Join(s.home, packsName) + string(filepath.Separator), "permission"} {
			if !strings.Contains(r.Unremoved.Error(), want) {
				t.Errorf("%s: %q에 %q가 없다", name, r.Unremoved, want)
			}
		}
		if n := strings.Count(r.Unremoved.Error(), "could not be removed"); n != 1 {
			t.Errorf("%s: 같은 폴더를 %d번 말한다: %q", name, n, r.Unremoved)
		}
	}
	for i := range 3 {
		r, err := s.install(Progress{})
		wantTold(fmt.Sprintf("%d번째 설치", i+1), r, err)
		if !r.On {
			t.Fatalf("켜지 않았다: %+v", r)
		}
	}
	r, err := TurnOn(context.Background(), s.home, false, Progress{})
	wantTold("켜기", r, err)
	loosen()
	if r := s.mustInstall(); r.Unremoved != nil {
		t.Fatal(r.Unremoved)
	}
	s.wantInstalled()
}

func TestInstall_켜지_않고_끝나도_지우지_못한_폴더를_알린다(t *testing.T) {
	s := newShop(t)
	s.crowd()
	s.stick()
	if _, err := removeOwn(s.home, func(o own) bool { return o.name == "older-pack" }); err == nil {
		t.Fatal("실패하지 않았다")
	}
	if r := s.mustInstall(); r.On || r.Unremoved == nil {
		t.Fatalf("%+v", r)
	}
}

// 잠금을 쥔 동안의 저장은 채우기를 띄웠어도 막혔다. 폴더를 지우지 못한 것이 그 벡터를 막지 않는다.
func TestLocked_지우지_못한_폴더가_있어도_남은_채우기를_한다(t *testing.T) {
	s := newShop(t)
	j := job{home: s.home, was: s.setting()}
	if r, err := j.locked(context.Background(), func() (Result, error) {
		s.save("막바지 계약")
		return Result{On: true, Unremoved: errors.New("x")}, nil
	}); err != nil || r.Late != nil || r.Unremoved == nil {
		t.Fatalf("%+v %v", r, err)
	}
	s.wantAllFilled()
}

// 확장팩 폴더의 이름을 바꾼 직후 끊기면 빈 이름 폴더가 남는다. 누가 만들었는지 모르므로 지우지도, 남의 것이라고 하지도 않는다.
func TestRemove_빈_이름_폴더를_남의_것이라고_하지_않는다(t *testing.T) {
	s := newShop(t)
	empty := filepath.Join(s.home, packsName, "older-pack")
	if err := errors.Join(os.Mkdir(empty, 0o700), os.MkdirAll(filepath.Join(s.home, packsName, gonePrefix+"x", "lib"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if left, err := Remove(context.Background(), s.home, func() {}); err != nil || left != (Left{}) {
		t.Fatalf("%+v %v", left, err)
	}
	if got := s.folders(); !slices.Equal(got, []string{"older-pack"}) {
		t.Errorf("폴더 %q", got)
	}
}

func TestInstall_죽은_설치가_차지한_공간은_빈_것으로_센다(t *testing.T) {
	s := newShop(t)
	freeSpace = func(string) (int64, error) { return minFreeBytes / 2, nil }
	dead := filepath.Join(s.home, packsName, tempPrefix+"dead")
	hold := func(size int64) {
		t.Helper()
		archive := filepath.Join(dead, "archive")
		if err := errors.Join(os.MkdirAll(dead, 0o700), os.WriteFile(archive, nil, 0o600), os.Truncate(archive, size)); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(name string) {
		t.Helper()
		before := homeFiles(t, s.home)
		if _, err := Preflight(s.home, ""); err == nil || !strings.Contains(err.Error(), "1 GB") {
			t.Errorf("%s: %v", name, err)
		}
		if after := homeFiles(t, s.home); after != before {
			t.Errorf("%s: 홈이 바뀌었다:\n%s\n%s", name, before, after)
		}
	}
	refused("임시 폴더가 없다")
	hold(minFreeBytes / 2)
	unlock, ok, err := filelock.Lock(filepath.Join(s.home, InstallLockName), 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	refused("도는 설치의 것이다")
	unlock()
	hold(minFreeBytes / 4)
	refused("더해도 모자란다")
	hold(minFreeBytes / 2)
	if r := s.mustInstall(); !r.On {
		t.Fatalf("%+v", r)
	}
	s.wantInstalled()
}

func TestInstall_지우지_못한_임시_폴더의_공간은_쓰지_않는다(t *testing.T) {
	s := newShop(t)
	s.stick()
	stuck := filepath.Join(s.home, packsName, tempPrefix+"stuck")
	if err := errors.Join(os.Rename(Dir(s.home, "older-pack", "7"), stuck), os.Truncate(filepath.Join(stuck, "lib", "a.so"), minFreeBytes)); err != nil {
		t.Fatal(err)
	}
	freeSpace = func(string) (int64, error) { return minFreeBytes / 2, nil }
	if _, err := s.install(Progress{}); err == nil || !strings.Contains(err.Error(), "1 GB") || !strings.Contains(err.Error(), stuck) || s.downloads() != 0 {
		t.Fatalf("%v, 내려받기 %d번", err, s.downloads())
	}
}

func TestTurnOff_다른_쪽이_설치하거나_켜는_중이면_꺼져_있다고_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "file SQLite, process")
	install := func(s *shop, p Progress) (Result, error) { return s.install(p) }
	for name, c := range map[string]struct {
		set *bool // nil: 설정에 없다
		run func(*shop, Progress) (Result, error)
	}{
		"꺼진 채 설치": {ptr(false), install},
		"처음 설치":   {nil, install},
		"켜기":      {ptr(false), func(s *shop, p Progress) (Result, error) { return TurnOn(context.Background(), s.home, false, p) }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			if s.choose(nil); c.set != nil {
				s.turn(*c.set)
			}
			var during error
			r, err := c.run(s, Progress{Step: func(st Step) {
				if st == StepCompare {
					_, during = TurnOff(s.home)
				}
			}})
			if err != nil || !r.On {
				t.Fatalf("%+v %v", r, err)
			}
			if during == nil || !strings.Contains(during.Error(), "Ctrl+C") {
				t.Fatalf("켜지는 중인데: %v", during)
			}
			if was, err := TurnOff(s.home); err != nil || !was {
				t.Fatal(was, err)
			}
		})
	}
}

func TestTurnOff_벡터만_만드는_중이면_이미_꺼져_있다고_한다(t *testing.T) {
	s := newShop(t)
	s.turn(false)
	unlock, ok, err := Lock(s.home, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer unlock()
	before := homeFiles(t, s.home)
	if was, err := TurnOff(s.home); err != nil || was {
		t.Fatal(was, err)
	}
	if after := homeFiles(t, s.home); after != before {
		t.Errorf("파일이 생겼다:\n%s\n%s", before, after)
	}
}

func TestTurnOn_다른_설치나_켜기가_돌면_기다리지_않고_끝난다(t *testing.T) {
	s := newShop(t)
	s.turn(false)
	var second, third error
	if _, err := TurnOn(context.Background(), s.home, false, Progress{Step: func(st Step) {
		if st == StepCompare {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, second = TurnOn(ctx, s.home, false, Progress{Step: func(st Step) {
				if st == StepWait { // 벡터 잠금까지 갔다
					cancel()
				}
			}})
			_, third = s.install(Progress{})
		}
	}}); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{second, third} {
		if err == nil || !strings.Contains(err.Error(), "installing the search model pack or switching it on") {
			t.Errorf("%v", err)
		}
	}
	s.wantSetting("1", true)
}

func TestRemove_켜는_중이면_켜지_못하게_하고_모두_지운다(t *testing.T) {
	s := newShop(t)
	s.turn(false)
	s.behave(fake{})
	done := make(chan error, 1)
	waiting := make(chan struct{})
	_, err := TurnOn(context.Background(), s.home, false, Progress{Step: func(st Step) {
		if st == StepCompare {
			go func() {
				left, err := Remove(context.Background(), s.home, func() { close(waiting) })
				if left != (Left{}) {
					err = errors.Join(err, fmt.Errorf("left %+v", left))
				}
				done <- err
			}()
			<-waiting
		}
	}})
	if !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.wantRemoved()
}
