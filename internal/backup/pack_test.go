package backup

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// plainCopy writes a file that starts like a SQLite DB and is longer than the buffers of the package.
func plainCopy(t *testing.T, path string, seed int64) []byte {
	t.Helper()
	b := make([]byte, 1<<20+123)
	rand.New(rand.NewSource(seed)).Read(b[:len(b)/2]) // 앞 반은 줄지 않는 글, 뒤 반은 0
	copy(b, sqliteHeader)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

func packed(t *testing.T, plain, dst string) {
	t.Helper()
	if err := Pack(plain, dst); err != nil {
		t.Fatal(err)
	}
}

func setTime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestPack_푼_것은_원래_파일과_같다(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a.sqlite"), filepath.Join(dir, "a.tmp")
	want := plainCopy(t, src, 1)
	os.WriteFile(dst, bytes.Repeat([]byte("남은 글"), 1<<18), 0o600) // 쓸 자리에 더 긴 파일이 있어도 섞이지 않는다
	packed(t, src, dst)
	var got bytes.Buffer
	if err := Unpack(dst, &got); err != nil || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("unpacked %d bytes, want %d: %v", got.Len(), len(want), err)
	}
	if err := SamePacked(dst, src); err != nil {
		t.Fatalf("SamePacked = %v", err)
	}
	if st, _ := os.Stat(dst); st.Size() >= int64(len(want)) {
		t.Fatalf("size = %d, not smaller than %d", st.Size(), len(want))
	}
}

// 압축한 것이 온전한 gzip이어도 원래 파일과 한 바이트라도 다르면 받지 않는다.
func TestSamePacked_다르면_오류다(t *testing.T) {
	dir := t.TempDir()
	src, gz := filepath.Join(dir, "a.sqlite"), filepath.Join(dir, "a.gz")
	b := plainCopy(t, src, 1)
	packed(t, src, gz)
	changed := bytes.Clone(b)
	changed[len(changed)-1] ^= 1
	for name, other := range map[string][]byte{"끝 바이트가 다름": changed, "원래가 더 김": append(bytes.Clone(b), 0), "원래가 더 짧음": b[:len(b)-1], "원래가 빔": nil} {
		p := filepath.Join(dir, "other")
		os.WriteFile(p, other, 0o600)
		if err := SamePacked(gz, p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	whole, _ := os.ReadFile(gz)
	os.WriteFile(gz, whole[:len(whole)-1], 0o600)
	if err := SamePacked(gz, src); !errors.Is(err, ErrDamaged) {
		t.Errorf("truncated: %v", err)
	}
}

func TestUnpack_깨지거나_잘린_파일은_ErrDamaged다(t *testing.T) {
	dir := t.TempDir()
	src, gz := filepath.Join(dir, "a.sqlite"), filepath.Join(dir, "a.gz")
	plainCopy(t, src, 1)
	packed(t, src, gz)
	whole, _ := os.ReadFile(gz)
	flip := func(at int) []byte {
		b := bytes.Clone(whole)
		b[at] ^= 0xFF
		return b
	}
	for name, b := range map[string][]byte{
		"빈 파일": {}, "머리가 깨짐": flip(0), "가운데가 깨짐": flip(len(whole) / 3), "검사값이 깨짐": flip(len(whole) - 6),
		"반만 있음": whole[:len(whole)/2], "끝 한 바이트가 없음": whole[:len(whole)-1], "머리만 있음": whole[:5], "gzip이 아님": []byte("SQLite format 3\x00 아님"),
		"뒤에 다른 글이 붙음": append(bytes.Clone(whole), "덧붙은 글"...),
	} {
		os.WriteFile(gz, b, 0o600)
		if err := Unpack(gz, io.Discard); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type fullDisk struct{ left int }

var errFull = errors.New("no space left")

func (d *fullDisk) Write(p []byte) (int, error) {
	if len(p) > d.left {
		return 0, errFull
	}
	d.left -= len(p)
	return len(p), nil
}

// 쓰지 못한 것과 열지 못한 것은 사본이 깨진 것이 아니다: 이 오류로 사본을 지우면 안 된다.
func TestUnpack_쓰기와_열기_실패는_사본이_깨진_것이_아니다(t *testing.T) {
	dir := t.TempDir()
	src, gz := filepath.Join(dir, "a.sqlite"), filepath.Join(dir, "a.gz")
	plainCopy(t, src, 1)
	packed(t, src, gz)
	if err := Unpack(gz, &fullDisk{left: 1 << 19}); !errors.Is(err, errFull) || errors.Is(err, ErrDamaged) {
		t.Fatalf("full disk = %v", err)
	}
	if err := Unpack(filepath.Join(dir, "none.gz"), io.Discard); !os.IsNotExist(err) || errors.Is(err, ErrDamaged) {
		t.Fatalf("missing = %v", err)
	}
	if err := Unpack(dir, io.Discard); err == nil || errors.Is(err, ErrDamaged) {
		t.Fatalf("folder = %v", err)
	}
}

func TestFind_압축하지_않은_이름을_주면_압축한_사본을_찾는다(t *testing.T) {
	dir := t.TempDir()
	at := time.Now()
	touch(t, filepath.Join(dir, "memory-20261101.sqlite.gz"), at)
	touch(t, filepath.Join(dir, "memory-20261102.sqlite"), at)
	touch(t, filepath.Join(dir, "memory-20261102.sqlite.gz"), at)
	for name, want := range map[string]string{
		"memory-20261101.sqlite":    "memory-20261101.sqlite.gz",
		"memory-20261101.sqlite.gz": "memory-20261101.sqlite.gz",
		"memory-20261102.sqlite":    "memory-20261102.sqlite", // 있으면 준 이름 그대로다
		"none.sqlite":               "none.sqlite",
	} {
		if got := Find(filepath.Join(dir, name)); got != filepath.Join(dir, want) {
			t.Errorf("Find(%s) = %s", name, got)
		}
	}
}

// 이름을 준 뒤 다른 꼴을 지우기 전에 프로세스가 죽으면 같은 날의 두 꼴이 남는다.
func TestSettlePairs_온전한_압축_사본이_있을_때만_압축하지_않은_것을_지운다(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.Local)
	const plain, gz = "memory-20261101.sqlite", "memory-20261101.sqlite.gz"
	for _, c := range []struct {
		name    string
		damage  func(b []byte) []byte
		plainAt time.Time
		want    []string
	}{
		{"압축한 것이 온전하고 뒤에 만들었다", nil, at.Add(-time.Hour), []string{gz}},
		{"손으로 풀어 시각이 같다", nil, at, []string{gz}},
		// 압축에 실패한 뒤나 압축을 모르는 옛 판이 만든 것이 더 새것이다: 어느 쪽도 버리지 않는다.
		{"압축하지 않은 것이 더 새것이다", nil, at.Add(time.Hour), []string{plain, gz}},
		{"압축한 것이 잘렸다", func(b []byte) []byte { return b[:len(b)/2] }, at.Add(-time.Hour), []string{plain}},
		{"압축한 것이 비었다", func([]byte) []byte { return nil }, at.Add(-time.Hour), []string{plain}},
		{"압축한 것이 DB가 아니다", func([]byte) []byte {
			var b bytes.Buffer
			w := gzip.NewWriter(&b)
			w.Close()
			return b.Bytes()
		}, at.Add(-time.Hour), []string{plain}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			p, g := filepath.Join(dir, plain), filepath.Join(dir, gz)
			plainCopy(t, p, 1)
			packed(t, p, g)
			if c.damage != nil {
				b, _ := os.ReadFile(g)
				os.WriteFile(g, c.damage(b), 0o600)
			}
			setTime(t, p, c.plainAt)
			setTime(t, g, at)
			removed, err := SettlePairs(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := names(t, dir); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("left %v, want %v", got, c.want)
			}
			if len(removed) != 2-len(c.want) {
				t.Fatalf("removed = %v", removed)
			}
		})
	}
}

func TestSettlePairs_읽지_못한_압축_사본은_깨진_것으로_보지_않는다(t *testing.T) {
	if os.PathSeparator != '/' || os.Getuid() == 0 {
		t.Skip("needs file permissions that bind")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "memory-20261101.sqlite")
	plainCopy(t, p, 1)
	packed(t, p, p+PackedExt)
	os.Chmod(p+PackedExt, 0)
	removed, err := SettlePairs(dir)
	if err == nil || len(removed) != 0 || len(names(t, dir)) != 2 {
		t.Fatalf("removed %v, left %v, err %v", removed, names(t, dir), err)
	}
}

// 짝이 없는 날과 다른 이름은 건드리지 않는다: 깨진 압축 사본도 그것뿐인 날이면 남는다.
func TestSettlePairs_짝이_없으면_아무것도_지우지_않는다(t *testing.T) {
	dir := t.TempDir()
	at := time.Now()
	for _, n := range []string{"memory-20261101.sqlite", "memory-20261102.sqlite.gz", "before-x.sqlite", "before-x.sqlite.gz", "work-20261101.sqlite", "work-20261101.sqlite.gz"} {
		touch(t, filepath.Join(dir, n), at)
	}
	os.Mkdir(filepath.Join(dir, "memory-20261101.sqlite.gz"), 0o700)
	if removed, err := SettlePairs(dir); err != nil || len(removed) != 0 || len(names(t, dir)) != 7 {
		t.Fatalf("removed %v, left %v, err %v", removed, names(t, dir), err)
	}
	if removed, err := SettlePairs(filepath.Join(dir, "none")); err != nil || len(removed) != 0 {
		t.Fatalf("no folder = %v %v", removed, err)
	}
}

func TestRemoveOther_같은_날의_다른_꼴만_지운다(t *testing.T) {
	at := time.Now()
	const day, gz = "memory-20261101.sqlite", "memory-20261101.sqlite.gz"
	others := []string{"before-x.sqlite", "before-x.sqlite.gz", "memory-20261031.sqlite", "memory-20261031.sqlite.gz"}
	for made, gone := range map[string]string{gz: day, day: gz, "before-x.sqlite": "", "before-x.sqlite.gz": ""} {
		dir := t.TempDir()
		var want []string
		for _, n := range append([]string{day, gz}, others...) {
			touch(t, filepath.Join(dir, n), at)
			if n != gone {
				want = append(want, n)
			}
		}
		sort.Strings(want)
		RemoveOther(filepath.Join(dir, made))
		if got := names(t, dir); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("after %s: %v, want %v", made, got, want)
		}
	}
}
