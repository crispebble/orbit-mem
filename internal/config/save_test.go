package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

// 도는 서버와 훅은 설정을 언제든 읽는다: 쓰는 도중에 읽어도 앞의 것이나 뒤의 것을 온전히 본다.
func TestSave_쓰는_동안_읽어도_반쪽을_보지_않는다(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	c := Default()
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := range 200 {
			c.BackupKeep = 1 + i%2
			if err := Save(p, c); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if got := names(t, filepath.Dir(p)); !slices.Equal(got, []string{"config.json"}) {
				t.Fatalf("남은 파일 %q", got)
			}
			return
		default:
			b, err := os.ReadFile(p)
			if err != nil || !strings.HasSuffix(string(b), "}\n") {
				t.Fatalf("반쪽을 읽었다: %q %v", b, err)
			}
		}
	}
}

func TestSave_새_파일은_주인만_읽고_있던_파일의_권한은_그대로다(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file modes")
	}
	p := filepath.Join(t.TempDir(), "config.json")
	for _, want := range []os.FileMode{0o600, 0o640} {
		if want != 0o600 {
			if err := os.Chmod(p, want); err != nil {
				t.Fatal(err)
			}
		}
		if err := Save(p, Default()); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Fatalf("%v %v, want %v", st.Mode(), err, want)
		}
	}
}

func TestSave_심볼릭_링크를_지키고_가리키는_파일을_바꾼다(t *testing.T) {
	for _, name := range []string{"있는 파일", "아직 없는 파일"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			real := filepath.Join(dir, "dotfiles", "orbit.json")
			if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
				t.Fatal(err)
			}
			if name == "있는 파일" {
				if err := os.WriteFile(real, []byte(`{"work":"off"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			mid, link := filepath.Join(dir, "mid.json"), filepath.Join(dir, "config.json")
			for from, to := range map[string]string{mid: filepath.Join("dotfiles", "orbit.json"), link: mid} {
				if err := os.Symlink(to, from); err != nil {
					t.Skip("no symbolic links")
				}
			}
			c := Default()
			c.BackupKeep = 3
			if err := Save(link, c); err != nil {
				t.Fatal(err)
			}
			for _, l := range []string{mid, link} {
				if st, err := os.Lstat(l); err != nil || st.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("%s가 링크가 아니게 됐다: %v %v", l, st, err)
				}
			}
			b, err := os.ReadFile(real)
			if err != nil || !strings.Contains(string(b), `"backupKeep": 3`) || (name == "있는 파일") != strings.Contains(string(b), `"work": "off"`) {
				t.Fatalf("%s %v", b, err)
			}
			if got := names(t, filepath.Dir(real)); len(got) != 1 {
				t.Fatalf("남은 파일 %q", got)
			}
		})
	}
}

func TestSave_쓰지_못하면_옛_설정이_그대로다(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if err := os.Mkdir(p, 0o700); err != nil { // 이름을 바꿔 덮을 수 없는 자리
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(p, Default()); err == nil {
		t.Fatal("성공했다")
	}
	if got := names(t, dir); !slices.Equal(got, []string{"config.json"}) {
		t.Fatalf("남은 파일 %q", got)
	}
}
