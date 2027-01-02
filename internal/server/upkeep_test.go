package server

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func (w *web) copies(u User) []string {
	w.t.Helper()
	list, err := w.server.Copies(u)
	if err != nil {
		w.t.Fatal(err)
	}
	var names []string
	for _, c := range list {
		names = append(names, c.Name)
	}
	return names
}

// aged makes the copies in dir look made at at: whether the next is due is read from the file's time.
func aged(t *testing.T, dir string, at time.Time) {
	t.Helper()
	list, err := backup.List(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if err := os.Chtimes(c.Path, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpkeep_공간마다_하루_한_번_사본을_만들고_정한_날수만_남긴다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	token, u, _ := w.deviceOf("민지")
	w.save(token, "하나", "주제 하나")
	unused := addUser(t, w.accounts, "아직")
	all, accounts := w.server.spaces.copies(u.Space), w.server.accountCopies()
	for day := 0; day < 4; day++ {
		w.server.upkeep(t.Context(), 2)
		w.server.upkeep(t.Context(), 2) // 같은 날 다시 돌아도 하나다
		aged(t, all, w.clock.t)
		aged(t, accounts, w.clock.t)
		w.clock.t = w.clock.t.Add(25 * time.Hour)
	}
	if got := w.copies(u); len(got) != 2 {
		t.Errorf("기억 사본 %v", got)
	}
	if n := backup.Count(accounts, backup.PrefixAccounts); n != 2 {
		t.Errorf("계정 사본 %d", n)
	}
	if _, err := os.Stat(filepath.Join(w.server.spaces.dir, "spaces", unused.Space)); !os.IsNotExist(err) {
		t.Errorf("쓰지 않은 공간을 만들었다: %v", err)
	}
	if w.log.Len() != 0 && strings.Contains(w.log.String(), "upkeep") {
		t.Errorf("기록: %s", w.log)
	}
}

func TestUpkeep_정리는_하루_한_번이고_0이면_사본이_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	token, u, _ := w.deviceOf("민지")
	id, _ := w.save(token, "곧 지날 일", "주제")
	expire := func() {
		if err := w.server.spaces.maintain(u.Space, func(st *memory.Store) error {
			_, err := st.DB().Exec(`UPDATE memories SET retention='volatile', state='current', expires_at=? WHERE id=?`, w.clock.t.Add(-time.Hour).UnixMilli(), id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (s string) {
		if err := w.server.spaces.maintain(u.Space, func(st *memory.Store) error {
			return st.DB().QueryRow(`SELECT state FROM memories WHERE id=?`, id).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	expire()
	w.server.upkeep(t.Context(), 0)
	if got := state(); got != "removed" {
		t.Errorf("기한이 지난 기억: %s", got)
	}
	expire()
	w.server.upkeep(t.Context(), 0)
	if got := state(); got != "current" {
		t.Errorf("같은 날 다시 정리했다: %s", got)
	}
	w.clock.t = w.clock.t.Add(24 * time.Hour)
	w.server.upkeep(t.Context(), 0)
	if got := state(); got != "removed" {
		t.Errorf("다음 날 정리하지 않았다: %s", got)
	}
	if got := w.copies(u); len(got) != 0 {
		t.Errorf("사본 %v", got)
	}
}

// filesIn are the names and the contents of the files in dir whose names begin with prefix.
func filesIn(t *testing.T, dir, prefix string) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, prefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = string(b)
	}
	return out
}

// 계정 정보를 잃은 서버(server.db가 비었다)는 사본으로 되살려야 한다: 그 사본을 덮거나 날수로 지우지 않는다.
func TestUpkeep_계정이_없으면_계정_사본을_덮지도_지우지도_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	dir := w.server.accountCopies()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 5 { // 첫째는 오늘의 이름이고 만든 지 하루가 지났다: 돌보기가 다시 만들 때다
		at := w.clock.t.AddDate(0, 0, -i)
		file := filepath.Join(dir, "server-"+at.Format("20060102")+".sqlite")
		if err := os.WriteFile(file, []byte("정상 사본"), 0o600); err != nil {
			t.Fatal(err)
		}
		made := at.Add(-25 * time.Hour)
		if err := os.Chtimes(file, made, made); err != nil {
			t.Fatal(err)
		}
	}
	before := filesIn(t, dir, backup.PrefixAccounts)
	w.server.upkeep(t.Context(), 2)
	if got := filesIn(t, dir, backup.PrefixAccounts); !maps.Equal(got, before) {
		t.Errorf("돌보기 뒤 사본이 달라졌다: %v", slices.Sorted(maps.Keys(got)))
	}
	made, err := w.server.Backup()
	if err != nil || len(made) != 1 || made[0].Path != "" || made[0].Error != "" || made[0].Skipped == "" {
		t.Errorf("%v %+v", err, made)
	}
	if got := filesIn(t, dir, backup.PrefixAccounts); !maps.Equal(got, before) {
		t.Errorf("백업 뒤 사본이 달라졌다: %v", slices.Sorted(maps.Keys(got)))
	}
	if strings.Contains(w.log.String(), "upkeep") {
		t.Errorf("기록: %s", w.log)
	}
}

func TestRestore_사본으로_되살리면_기기가_처음부터_다시_받는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	token, u, _ := w.deviceOf("민지")
	_, other, _ := w.deviceOf("다른")
	w.save(token, "앞의 것", "주제 하나")
	made, err := w.server.Backup()
	if err != nil || len(made) != 2 || made[0].User != "" || made[1].User != u.Name || made[0].Error+made[1].Error != "" {
		t.Fatalf("%v %+v", err, made)
	}
	if st, err := os.Stat(made[0].Path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("계정 사본: %v %v", st, err)
	}
	_, before := w.save(token, "뒤의 것", "주제 둘")
	name := w.copies(u)[0]
	if _, err := w.server.OpenCopy(t.Context(), other, name); err == nil {
		t.Error("다른 계정의 사본을 열었다")
	}
	if _, err := w.server.OpenCopy(t.Context(), u, "../memory.db"); err == nil {
		t.Error("목록에 없는 파일을 열었다")
	}
	c, err := w.server.OpenCopy(t.Context(), u, name)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := w.server.Restore(context.Background(), u, c)
	if err != nil || r.Info.Memories != 1 || r.Before == "" {
		t.Fatalf("%v %+v", err, r)
	}
	got := w.server.after(Identity{Space: u.Space, Access: AccessRead}, memory.Position{Epoch: before.Epoch, Seq: before.Next})
	if got == nil || got.Epoch == before.Epoch || got.After != 0 || len(got.Items) == 0 {
		t.Errorf("되살린 뒤 바뀐 것: %+v", got)
	}
}

// 지울 때 다른 쪽이 읽는 중이었으면 지운 글이 공간의 파일에 남는다. 돌보기가 하루를 기다리지 않고 비운다.
func TestUpkeep_지울_때_비우지_못한_글을_비운다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	const words = "qzxwvkjhgq"
	id, _ := w.save(token, words, "지울 것")
	file, err := w.server.spaces.file(u.Space)
	if err != nil {
		t.Fatal(err)
	}
	left := func() bool {
		for _, p := range []string{file, file + "-wal"} {
			if raw, err := os.ReadFile(p); err == nil && bytes.Contains(raw, []byte(words)) {
				return true
			}
		}
		return false
	}
	reader, _, err := memory.OpenReadOnly(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	var out cloudapi.ForgetOut
	if st, code := w.do("POST", cloudapi.PathForget, token, cloudapi.ForgetIn{IDs: []string{id}}, &out); st != 200 || len(out.Forgotten) != 1 {
		t.Fatal(st, code, out)
	}
	if !left() {
		t.Fatal("읽는 중인데 비워져 시험하지 못한다")
	}
	tx.Rollback()
	if err := w.server.keepSpace(u.Space, 0); err != nil {
		t.Fatal(err)
	}
	if left() {
		t.Error("지운 글이 남았다")
	}
}
