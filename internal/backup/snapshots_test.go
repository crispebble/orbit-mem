package backup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var snapNow = time.Date(2026, 6, 20, 12, 0, 0, 0, time.Local)

// snap writes a named copy made daysAgo and returns its name.
func snap(t *testing.T, dir, kind string, daysAgo int, suffix string) string {
	t.Helper()
	at := snapNow.AddDate(0, 0, -daysAgo)
	name := kind + "-" + at.Format("20060102T150405") + suffix + ".sqlite"
	touch(t, filepath.Join(dir, name), at)
	return name
}

func copyNames(cs []Copy) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Name)
	}
	slices.Sort(out)
	return out
}

func TestSnapshots_종류마다_최근_것과_30일_안의_것을_남긴다(t *testing.T) {
	dir := t.TempDir()
	want := []string{
		snap(t, dir, "before-schema", 90, ""), // 버전이 이름에 없는 옛 꼴도 같은 종류다
		snap(t, dir, "before-schema-v6", 60, ""),
	}
	for _, d := range []int{50, 40, 10} {
		snap(t, dir, "before-schema-v7", d, "")
	}
	want = append(want, snap(t, dir, "before-restore", 80, "")) // 같은 초의 둘째 사본이 더 새것이다
	snap(t, dir, "before-restore", 80, "-2")
	snap(t, dir, "before-restore", 80, "-10")
	snap(t, dir, "before-restore", 70, "")
	for _, d := range []int{400, 300, 200} { // 오래됐어도 셋뿐이면 그대로다
		snap(t, dir, "before-import", d, "")
	}
	for d := range 6 { // 30일이 꼭 된 것까지 모두 남는다
		snap(t, dir, "before-migrate", 25+d, "")
	}
	want = append(want, snap(t, dir, "before-migrate", 31, ""))
	slices.Sort(want)

	old, err := OldSnapshots(dir, 3, snapNow)
	if err != nil || !slices.Equal(copyNames(old), want) {
		t.Fatalf("지울 차례 = %v %v\n기대 %v", copyNames(old), err, want)
	}
	before := names(t, dir)
	removed, err := PruneSnapshots(dir, 3, snapNow, 0)
	if err != nil || !slices.Equal(copyNames(removed), want) {
		t.Fatalf("지운 것 = %v %v", copyNames(removed), err)
	}
	left := slices.DeleteFunc(before, func(n string) bool { return slices.Contains(want, n) })
	if got := slices.DeleteFunc(names(t, dir), func(n string) bool { return n == LockName }); !slices.Equal(got, left) {
		t.Fatalf("남은 것 = %v\n기대 %v", got, left)
	}
	if again, err := PruneSnapshots(dir, 3, snapNow, 0); err != nil || len(again) != 0 {
		t.Fatalf("다시 = %v %v", again, err)
	}
}

func TestSnapshots_0은_모두_남긴다(t *testing.T) {
	dir := t.TempDir()
	for d := range 5 {
		snap(t, dir, "before-schema", 100+d, "")
	}
	if removed, err := PruneSnapshots(dir, 0, snapNow, 0); err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	if removed, err := PruneSnapshots(filepath.Join(dir, "none"), 3, snapNow, 0); err != nil || len(removed) != 0 {
		t.Fatalf("없는 폴더 = %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "none")); err == nil {
		t.Fatal("지울 것이 없는데 폴더를 만들었다")
	}
}

// 사람이 둔 파일은 이름이 비슷해도, 폴더와 링크는 이름이 같아도 지우지 않고, 남길 개수에도 세지 않는다.
func TestSnapshots_제품이_붙인_이름이_아니면_건드리지_않는다(t *testing.T) {
	dir := t.TempDir()
	var kept []string
	for _, n := range []string{
		"before-0.3.0-memory.sqlite", "before-schema.sqlite", "before-schema-20200101.sqlite", "before-schema-20200101T000000.sqlite.gz",
		"before-schema-20200101T000000.sqlite-wal", "before-schema-20200101T000000.sqlite.bak", "before-schema-v-20200101T000000.sqlite",
		"before-schema-v7x-20200101T000000.sqlite", "before-schema-v07-20200101T000000.sqlite", "before-schemas-20200101T000000.sqlite", "my-before-schema-20200101T000000.sqlite",
		"before-schema-20201399T000000.sqlite", "before-schema-20200101T990000.sqlite", "before-schema-20200101T000000-1.sqlite",
		"before-schema-20200101T000000-02.sqlite", "before-schema-20200101T000000-101.sqlite", "before-schema-20200101T000000-keep.sqlite",
		"before-restore-v7-20200101T000000.sqlite", "before-update-20200101T000000.sqlite", "Before-import-20200101T000000.sqlite",
		"memory-before-product-rename-20200101T000000.sqlite", "before-import-20200101T000000 .sqlite", "memory-20200101.sqlite", "notes.txt",
	} {
		touch(t, filepath.Join(dir, n), snapNow.AddDate(-5, 0, 0))
		kept = append(kept, n)
	}
	if err := os.Mkdir(filepath.Join(dir, "before-schema-20200102T000000.sqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "mine.sqlite")
	touch(t, outside, snapNow.AddDate(-5, 0, 0))
	if err := os.Symlink(outside, filepath.Join(dir, "before-schema-20200103T000000.sqlite")); err != nil {
		t.Fatal(err)
	}
	gone := snap(t, dir, "before-schema", 400, "")
	last := snap(t, dir, "before-schema", 300, "")
	removed, err := PruneSnapshots(dir, 1, snapNow, 0)
	if err != nil || !slices.Equal(copyNames(removed), []string{gone}) {
		t.Fatalf("지운 것 = %v %v", copyNames(removed), err)
	}
	for _, n := range append(kept, last, "before-schema-20200102T000000.sqlite", "before-schema-20200103T000000.sqlite") {
		if _, err := os.Lstat(filepath.Join(dir, n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error(err)
	}
}

// 이름의 시각과 파일을 쓴 때 가운데 하나라도 새것이면 남긴다: 다시 복사해 온 파일이나 시계가 틀렸던 때의 이름일 수 있다.
func TestSnapshots_이름은_오래됐어도_파일이_새것이면_남긴다(t *testing.T) {
	dir := t.TempDir()
	name := snap(t, dir, "before-restore", 100, "")
	snap(t, dir, "before-restore", 90, "")
	touch(t, filepath.Join(dir, name), snapNow.AddDate(0, 0, -5))
	if removed, err := PruneSnapshots(dir, 1, snapNow, 0); err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", copyNames(removed), err)
	}
}

func TestSnapshots_다른_프로세스가_폴더를_쓰는_동안에는_지우지_않는다(t *testing.T) {
	dir := t.TempDir()
	snap(t, dir, "before-schema", 100, "")
	snap(t, dir, "before-schema", 90, "")
	unlock, ok, err := Lock(dir, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if removed, err := PruneSnapshots(dir, 1, snapNow, 0); err == nil || len(removed) != 0 {
		t.Fatalf("%v %v", copyNames(removed), err)
	}
	unlock()
	if removed, err := PruneSnapshots(dir, 1, snapNow, 0); err != nil || len(removed) != 1 || !strings.HasPrefix(removed[0].Name, "before-schema-") {
		t.Fatalf("%v %v", copyNames(removed), err)
	}
}
