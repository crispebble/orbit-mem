package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func fileOf(path, content string) File {
	sum := sha256.Sum256([]byte(content))
	return File{Path: path, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
}

// testPack makes a pack folder with small files and returns it with its manifest, not yet written.
func testPack(t *testing.T) (string, Manifest) {
	t.Helper()
	dir := t.TempDir()
	m := Manifest{
		Protocol: 1, Name: "test-pack", Version: "1.0.0", Kind: "sparse",
		Model:   Model{Name: "test/model", URL: "https://example.com/model", Commit: "abc123"},
		License: "Apache-2.0", Languages: []string{"ko", "en"}, MaxTokens: 512, Scale: 3.52, MinMemoryMB: 8192,
		SelfCheck: SelfCheck{Query: "질문", Texts: []string{"글1", "글2", "글3"}, Scores: []float64{3, 2, 1}},
	}
	for _, name := range []string{BodyFile, HeadFile, VocabFile, EncoderFile, LibraryDarwin} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, fileOf(name, "content of "+name))
	}
	return dir, m
}

func write(t *testing.T, dir string, v any) {
	t.Helper()
	b, ok := v.([]byte)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRead_설명_파일을_읽는다(t *testing.T) {
	dir, m := testPack(t)
	write(t, dir, m)
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(m) {
		t.Errorf("got %v\nwant %v", got, m)
	}
}

func TestRead_빠지거나_틀린_칸은_오류다(t *testing.T) {
	for name, edit := range map[string]func(m *Manifest){
		"규약 번호 없음":    func(m *Manifest) { m.Protocol = 0 },
		"다른 규약 번호":    func(m *Manifest) { m.Protocol = 2 },
		"이름 없음":       func(m *Manifest) { m.Name = "" },
		"이름이 상위 폴더":   func(m *Manifest) { m.Name = ".." },
		"이름에 구분자":     func(m *Manifest) { m.Name = "a/b" },
		"버전 없음":       func(m *Manifest) { m.Version = "" },
		"버전에 구분자":     func(m *Manifest) { m.Version = `1\0` },
		"종류 없음":       func(m *Manifest) { m.Kind = "" },
		"모르는 종류":      func(m *Manifest) { m.Kind = "dense" },
		"모델 이름 없음":    func(m *Manifest) { m.Model.Name = "" },
		"모델 주소 없음":    func(m *Manifest) { m.Model.URL = "" },
		"모델 커밋 없음":    func(m *Manifest) { m.Model.Commit = "" },
		"라이선스 없음":     func(m *Manifest) { m.License = "" },
		"언어 없음":       func(m *Manifest) { m.Languages = nil },
		"토큰 수 없음":     func(m *Manifest) { m.MaxTokens = 0 },
		"눈금 없음":       func(m *Manifest) { m.Scale = 0 },
		"음수 눈금":       func(m *Manifest) { m.Scale = -1 },
		"메모리 없음":      func(m *Manifest) { m.MinMemoryMB = 0 },
		"파일 없음":       func(m *Manifest) { m.Files = nil },
		"몸통 모델 빠짐":    func(m *Manifest) { m.Files = m.Files[1:] },
		"머리 모델 빠짐":    func(m *Manifest) { m.Files = append(m.Files[:1], m.Files[2:]...) },
		"단어표 빠짐":      func(m *Manifest) { m.Files = append(m.Files[:2], m.Files[3:]...) },
		"같은 파일이 둘":    func(m *Manifest) { m.Files = append(m.Files, m.Files[0]) },
		"음수 크기":       func(m *Manifest) { m.Files[0].Size = -1 },
		"해시 없음":       func(m *Manifest) { m.Files[0].SHA256 = "" },
		"해시가 짧다":      func(m *Manifest) { m.Files[0].SHA256 = "ab" },
		"해시가 16진이 아님": func(m *Manifest) { m.Files[0].SHA256 = strings.Repeat("g", 64) },
		"해시가 대문자":     func(m *Manifest) { m.Files[0].SHA256 = strings.ToUpper(m.Files[0].SHA256) },
		"점검 질문 없음":    func(m *Manifest) { m.SelfCheck.Query = "" },
		"점검 글이 둘":     func(m *Manifest) { m.SelfCheck.Texts = m.SelfCheck.Texts[:2] },
		"점검 글이 비었다":   func(m *Manifest) { m.SelfCheck.Texts[1] = "" },
		"점검 점수가 둘":    func(m *Manifest) { m.SelfCheck.Scores = m.SelfCheck.Scores[:2] },
	} {
		dir, m := testPack(t)
		edit(&m)
		write(t, dir, m)
		if _, err := Read(dir); err == nil {
			t.Errorf("%s: 오류가 없다", name)
		}
	}
}

func TestRead_폴더_밖으로_나가는_경로는_오류다(t *testing.T) {
	for _, path := range []string{"", ".", "..", "../x", "lib/../../x", "/etc/passwd", `..\x`, `C:\x`, "C:x", "lib//x", "./x", "lib/", "pack.json"} {
		dir, m := testPack(t)
		m.Files = append(m.Files, fileOf(path, "x"))
		write(t, dir, m)
		if _, err := Read(dir); err == nil {
			t.Errorf("%q: 오류가 없다", path)
		}
	}
}

func TestRead_읽을_수_없는_설명_파일은_오류다(t *testing.T) {
	if _, err := Read(t.TempDir()); err == nil {
		t.Error("없는 파일")
	}
	dir, m := testPack(t)
	good, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		"JSON이 아니다":   []byte("{"),
		"뒤에 다른 글":     append(append([]byte{}, good...), "{}"...),
		"너무 크다":       append(append([]byte{}, good...), strings.Repeat(" ", 1<<20)...),
		"다른 모양의 새 규약": []byte(`{"protocol":2,"files":{}}`),
	} {
		write(t, dir, b)
		if _, err := Read(dir); err == nil {
			t.Errorf("%s: 오류가 없다", name)
		}
	}
	write(t, dir, []byte(`{"protocol":2,"files":{}}`))
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "protocol 2") {
		t.Errorf("규약이 다르면 그렇게 말한다: %v", err)
	}
}

func TestRead_플랫폼에_따라_다르게_읽히는_이름은_오류다(t *testing.T) {
	names := []string{"nul", "CON", "com1", "LPT9", "Aux", "prn.txt", "COM0.tar.gz", "1.0.", "a.."}
	for _, name := range names {
		for field, edit := range map[string]func(m *Manifest){
			"name":    func(m *Manifest) { m.Name = name },
			"version": func(m *Manifest) { m.Version = name },
		} {
			dir, m := testPack(t)
			edit(&m)
			write(t, dir, m)
			if _, err := Read(dir); err == nil {
				t.Errorf("%s %q: 오류가 없다", field, name)
			}
		}
	}
	paths := []string{"lib/NUL", "nul/x", "lib/con.dll", "CONIN$", "conout$.log", "com¹", "nul .txt", "x.", "x ", "lib./x", "lib /x"}
	for _, path := range append(paths, names...) {
		dir, m := testPack(t)
		m.Files = append(m.Files, fileOf(path, "x"))
		write(t, dir, m)
		if _, err := Read(dir); err == nil {
			t.Errorf("path %q: 오류가 없다", path)
		}
	}
	// 예약 이름으로 시작할 뿐인 이름은 괜찮다.
	dir, m := testPack(t)
	m.Name, m.Version = "console", "com10"
	m.Files = append(m.Files, fileOf("lib/nullable.so", "x"), fileOf("LICENSES/aux-tool", "x"), fileOf(".keep", "x"))
	write(t, dir, m)
	if _, err := Read(dir); err != nil {
		t.Error(err)
	}
}

func TestRead_설명_파일이_폴더_밖을_가리키는_링크면_오류다(t *testing.T) {
	outside, m := testPack(t)
	write(t, outside, m)
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "pack.json"), filepath.Join(dir, "pack.json")); err != nil {
		t.Skip(err)
	}
	if _, err := Read(dir); err == nil {
		t.Error("오류가 없다")
	}
}

func TestPack_오류에_폴더_경로가_있다(t *testing.T) {
	_, m := testPack(t)
	dir := t.TempDir()
	_, readErr := Read(dir)
	for name, err := range map[string]error{"Read": readErr, "Sizes": m.Sizes(dir), "Verify": m.Verify(dir)} {
		if err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerify와_Sizes(t *testing.T) {
	for _, c := range []struct {
		name            string
		edit            func(t *testing.T, path string)
		sizesOK, hashOK bool
	}{
		{"그대로", func(*testing.T, string) {}, true, true},
		{"크기는 같고 내용이 다르다", func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("CONTENT of "+BodyFile), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true, false},
		{"크기가 다르다", func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"없다", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"폴더다", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"폴더 밖을 가리키는 링크", func(t *testing.T, p string) {
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("content of "+BodyFile), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, p); err != nil {
				t.Skip(err)
			}
		}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, m := testPack(t)
			c.edit(t, filepath.Join(dir, BodyFile))
			if err := m.Sizes(dir); (err == nil) != c.sizesOK {
				t.Errorf("Sizes: %v", err)
			}
			if err := m.Verify(dir); (err == nil) != c.hashOK {
				t.Errorf("Verify: %v", err)
			}
		})
	}
}

func TestFingerprint_지문은_벡터를_바꾸는_것에_따라_달라진다(t *testing.T) {
	_, m := testPack(t)
	base := m.Fingerprint(1)
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(base) {
		t.Fatalf("지문 꼴: %q", base)
	}
	other := strings.Repeat("0", 64)
	for name, edit := range map[string]func(m *Manifest){
		"종류":    func(m *Manifest) { m.Kind = "x" },
		"이름":    func(m *Manifest) { m.Name = "x" },
		"버전":    func(m *Manifest) { m.Version = "x" },
		"토큰 수":  func(m *Manifest) { m.MaxTokens = 256 },
		"눈금":    func(m *Manifest) { m.Scale = 3.5200000000000005 },
		"몸통 모델": func(m *Manifest) { m.Files[0].SHA256 = other },
		"머리 모델": func(m *Manifest) { m.Files[1].SHA256 = other },
		"단어표":   func(m *Manifest) { m.Files[2].SHA256 = other },
	} {
		_, changed := testPack(t)
		edit(&changed)
		if changed.Fingerprint(1) == base {
			t.Errorf("%s: 지문이 같다", name)
		}
	}
	if m.Fingerprint(2) == base {
		t.Error("글 규칙 번호: 지문이 같다")
	}
	// 플랫폼마다 다른 파일은 같은 벡터를 낸다. 파일을 적은 차례도 상관없다.
	m.Files[3].SHA256, m.Files[4].SHA256 = other, other
	m.Files[0], m.Files[2] = m.Files[2], m.Files[0]
	if m.Fingerprint(1) != base {
		t.Error("실행기, 라이브러리, 차례가 지문을 바꾼다")
	}
}
