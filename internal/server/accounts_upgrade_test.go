package server

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// testdata/accounts-v1.sql에 해시로 든 값의 원문.
const (
	oldToken   = "omd_testdata-laptop-token"
	oldRevoked = "omd_testdata-revoked-token"
	oldCode    = "ABCDE-12345"
	oldDevice  = "d-0000000000c1"
	oldUser    = "u-0000000000a1"
)

// oldAccounts makes a data folder with the server.db of 0.27.0.
func oldAccounts(t *testing.T) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	text, err := os.ReadFile(filepath.Join("testdata", "accounts-v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(string(text)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	db, err := sqlitedb.OpenWith(path, sqlitedb.Options{Busy: time.Second, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func userVersion(t *testing.T, path string) (v int) {
	t.Helper()
	if err := openDB(t, path).QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// upgradeCopies are the names in the backups folder but the lock's, temporary ones too.
func upgradeCopies(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "backups"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != backup.LockName {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestUpgradeAccounts_옛_기기가_쓰기로_이어지고_사본이_남는다(t *testing.T) {
	dir := oldAccounts(t)
	a, err := UpgradeAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	want := Identity{User: oldUser, Space: "s-0000000000b1", Device: oldDevice, Kind: KindDevice, Access: AccessWrite}
	if id, err := a.Authenticate(oldToken); err != nil || id != want {
		t.Errorf("옛 기기: %+v %v", id, err)
	}
	if _, err := a.Authenticate(oldRevoked); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊었던 기기: %v", err)
	}
	if u, err := a.UserNamed("min"); err != nil || !u.Disabled {
		t.Errorf("멈춘 계정: %+v %v", u, err)
	}
	// 0.27.0에서 만든 코드도 쓰기다
	if _, d, err := a.Connect(oldCode, "새 기기"); err != nil || d.Access != AccessWrite || d.Kind != KindDevice {
		t.Errorf("옛 코드: %+v %v", d, err)
	}
	copies := upgradeCopies(t, dir)
	if len(copies) != 1 || !strings.HasPrefix(copies[0], "before-accounts-2-") || !strings.HasSuffix(copies[0], ".sqlite") {
		t.Fatalf("사본 %v", copies)
	}
	file := filepath.Join(dir, "backups", copies[0])
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("사본의 권한: %v %v", st.Mode(), err)
	}
	var hash string
	if err := openDB(t, file).QueryRow(`SELECT token_hash FROM devices WHERE id=?`, oldDevice).Scan(&hash); err != nil || hash != hashOf(oldToken) || userVersion(t, file) != 1 {
		t.Errorf("사본의 내용: %v, 버전 %d", err, userVersion(t, file))
	}
	// 옛 기기가 그대로 저장하고 받는다
	s := New(dir, a, nil)
	ts := httptest.NewServer(s)
	defer func() { ts.Close(); s.Wait() }()
	w := &web{t: t, accounts: a, server: s, url: ts.URL}
	if _, ch := w.save(oldToken, "이어서 저장한다", "이어짐"); ch == nil || len(ch.Items) == 0 {
		t.Error("옛 기기의 저장에 바뀐 것이 없다")
	}
	if st, code := w.do("GET", cloudapi.PathChanges, oldToken, nil, nil); st != 200 {
		t.Errorf("옛 기기의 받기: %d %s", st, code)
	}
}

func TestUpgradeAccounts_올린_꼴은_새로_만든_것과_같다(t *testing.T) {
	dir := oldAccounts(t)
	up, err := UpgradeAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	up.Close()
	fresh := t.TempDir()
	a, err := UpgradeAccounts(fresh)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if got := upgradeCopies(t, fresh); len(got) != 0 {
		t.Errorf("새 DB에 사본 %v", got)
	}
	shape := func(dir string) map[string]string {
		out := map[string]string{}
		rows, err := openDB(t, filepath.Join(dir, "server.db")).Query(`SELECT m.type, m.name, ifnull(p.name,''), ifnull(p.type,''), ifnull(p."notnull",0), ifnull(p.dflt_value,''), ifnull(p.pk,0)
			FROM sqlite_master m LEFT JOIN pragma_table_info(m.name) p ON m.type='table' WHERE m.name NOT LIKE 'sqlite_%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var c [7]string
			if err := rows.Scan(&c[0], &c[1], &c[2], &c[3], &c[4], &c[5], &c[6]); err != nil {
				t.Fatal(err)
			}
			out[strings.Join(c[:3], " ")] = strings.Join(c[3:], " ")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got, want := shape(dir), shape(fresh)
	if !maps.Equal(got, want) {
		t.Errorf("올린 것 %v\n새것 %v", got, want)
	}
	for _, table := range []string{"password_codes", "web_sessions", "login_failures", "auth_codes", "app_tokens"} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(k string) bool { return strings.HasPrefix(k, "table "+table+" ") }) {
			t.Errorf("표 %s가 없다", table)
		}
	}
	if v := userVersion(t, filepath.Join(dir, "server.db")); v != accountsVersion {
		t.Errorf("버전 %d", v)
	}
}

// 0.27.0은 이름을 넣은 꼴 그대로 견주어, 눈에는 같은 이름의 계정이 둘일 수 있다.
func TestUpgradeAccounts_이름을_한_꼴로_맞추고_겹친_계정은_둘_다_남긴다(t *testing.T) {
	dir := oldAccounts(t)
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	nfd := norm.NFD.String
	for i, u := range []struct {
		id, name string
		at       int64
	}{ // accounts-v1.sql에는 모아 쓴 하영이 1767000000000에 있다
		{"u-0000000000a3", nfd("하영"), 1767000003000},        // 먼저 만든 하영과 겹친다
		{"u-0000000000a4", nfd("하영 2"), 1767000009000},      // 겹친 계정이 가질 뻔한 이름의 임자
		{"u-0000000000a5", nfd("Zoé"), 1767000004000},       // 겹치지 않는다
		{"u-0000000000a6", nfd("민지"), 1767000005000},        // 풀어 쓴 쪽이 먼저다
		{"u-0000000000a7", "민지", 1767000006000},             // 그래서 이쪽이 바뀐다
		{"u-0000000000a8", "u-0000000000a3", 1767000007000}, // 계정 id처럼 생긴 이름
	} {
		if _, err := db.Exec(`INSERT INTO users(id, name, name_key, created_at) VALUES(?,?,?,?);`, u.id, u.name, strings.ToLower(u.name), u.at); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO spaces(id, owner, kind, created_at) VALUES(?,?,'personal',?)`, fmt.Sprintf("s-%012d", i), u.id, u.at); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	a, err := UpgradeAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for name, want := range map[string][2]string{
		"하영": {oldUser, "s-0000000000b1"}, "하영 3": {"u-0000000000a3", "s-000000000000"}, "하영 2": {"u-0000000000a4", "s-000000000001"},
		"ZOÉ": {"u-0000000000a5", "s-000000000002"}, "민지": {"u-0000000000a6", "s-000000000003"}, "민지 2": {"u-0000000000a7", "s-000000000004"},
		"min": {"u-0000000000a2", "s-0000000000b2"}, "u-0000000000a3": {"u-0000000000a8", "s-000000000005"},
	} {
		for _, typed := range []string{name, nfd(name)} {
			if u, err := a.UserNamed(typed); err != nil || u.ID != want[0] || u.Space != want[1] {
				t.Errorf("%+q: %+v %v, 바라는 것 %v", typed, u, err, want)
			}
		}
	}
	us, err := a.Users()
	if err != nil || len(us) != 8 {
		t.Fatalf("%+v %v", us, err)
	}
	for _, u := range us { // 목록에 보이는 이름으로 그 계정을 찾는다
		if got, err := a.UserNamed(u.Name); err != nil || got.ID != u.ID {
			t.Errorf("목록의 %+q: %+v %v", u.Name, got, err)
		}
	}
	// 이름을 바꾼 두 계정만 기록에 남는다
	var renamed string
	if err := a.db.QueryRow(`SELECT group_concat(user_id, ' ') FROM (SELECT user_id FROM audit WHERE what='user.renamed' ORDER BY user_id)`).Scan(&renamed); err != nil || renamed != "u-0000000000a3 u-0000000000a7" {
		t.Errorf("기록 %q %v", renamed, err)
	}
	// 연결은 그대로고, 새로 로그인할 수 있다
	if id, err := a.Authenticate(oldToken); err != nil || id.User != oldUser {
		t.Errorf("옛 기기: %+v %v", id, err)
	}
	if err := a.SetPassword(passwordCode(t, a, "u-0000000000a5"), goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	login(t, a, "Zoé", goodPassword)
}

// 서버 둘이 함께 켜져도 한 번만 올린다. 여러 번 되풀이해 실제로 겹치게 한다.
func TestUpgradeAccounts_함께_열어도_사본_하나와_올리기_한_번이다(t *testing.T) {
	for range 10 {
		dir := oldAccounts(t)
		upgradeTogether(t, dir)
		if got := upgradeCopies(t, dir); len(got) != 1 {
			t.Fatalf("사본 %v", got)
		}
	}
}

// 잠금을 쓰지 못하는 폴더에서도 자료가 상하지 않는다: 저마다 사본을 남길 수는 있어도 모두 버전 1이고, 올리기는 한 번이다.
func TestUpgradeAccounts_잠금을_얻지_못해도_옛_버전의_사본만_남긴다(t *testing.T) {
	defer func(d time.Duration) { upgradeWait = d }(upgradeWait)
	upgradeWait = 0
	for range 10 {
		dir := oldAccounts(t)
		unlock, ok, err := backup.Lock(filepath.Join(dir, "backups"), time.Second)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		upgradeTogether(t, dir)
		unlock()
		got := upgradeCopies(t, dir)
		if len(got) == 0 {
			t.Error("사본 없이 올렸다")
		}
		for _, name := range got {
			if v := userVersion(t, filepath.Join(dir, "backups", name)); v != 1 || !strings.HasPrefix(name, "before-accounts-2-") {
				t.Errorf("사본 %s의 버전 %d", name, v)
			}
		}
	}
}

func upgradeTogether(t *testing.T, dir string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 6 {
		wg.Go(func() {
			<-start
			a, err := UpgradeAccounts(dir)
			if err != nil {
				t.Error(err)
				return
			}
			defer a.Close()
			if id, err := a.Authenticate(oldToken); err != nil || id.Access != AccessWrite {
				t.Errorf("%+v %v", id, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if v := userVersion(t, filepath.Join(dir, "server.db")); v != accountsVersion {
		t.Errorf("버전 %d", v)
	}
}

func TestUpgradeAccounts_사본을_못_만들면_올리지_않는다(t *testing.T) {
	dir := oldAccounts(t)
	if err := os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600); err != nil { // 폴더가 있을 자리의 파일
		t.Fatal(err)
	}
	if a, err := UpgradeAccounts(dir); err == nil {
		a.Close()
		t.Error("사본 없이 올렸다")
	}
	if v := userVersion(t, filepath.Join(dir, "server.db")); v != 1 {
		t.Errorf("버전 %d", v)
	}
}

func TestUpgradeAccounts_도중에_실패하면_옛_꼴_그대로이고_다시_할_수_있다(t *testing.T) {
	dir := oldAccounts(t)
	change := func(q string) {
		t.Helper()
		db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	change(`ALTER TABLE users ADD COLUMN password_hash TEXT`) // 앞의 표를 고친 뒤 이 표에서 「이미 있는 칸」으로 실패한다
	if a, err := UpgradeAccounts(dir); err == nil {
		a.Close()
		t.Fatal("실패하지 않았다")
	}
	db := openDB(t, filepath.Join(dir, "server.db"))
	var added int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name IN ('kind','access','client')) +
		(SELECT COUNT(*) FROM sqlite_master WHERE name='app_tokens')`).Scan(&added); err != nil || added != 0 || userVersion(t, filepath.Join(dir, "server.db")) != 1 {
		t.Errorf("반쯤 올라갔다: %d %v", added, err)
	}
	db.Close()
	change(`ALTER TABLE users DROP COLUMN password_hash`)
	a, err := UpgradeAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Authenticate(oldToken); err != nil {
		t.Error(err)
	}
}

// 잠금 없이 겹치면 버전을 읽은 뒤 사본을 만들기 전에 다른 서버가 올릴 수 있다: 이미 올라간 것의 사본은 「올리기 전」이라는 이름을 얻지 않는다.
func TestCopyBeforeUpgrade_이미_올라간_DB의_사본은_남기지_않는다(t *testing.T) {
	a, _, dir := newAccounts(t)
	if err := a.copyBeforeUpgrade(filepath.Join(dir, "backups")); err != nil {
		t.Fatal(err)
	}
	if got := upgradeCopies(t, dir); len(got) != 0 {
		t.Errorf("사본 %v", got)
	}
}

func TestUpgrade_사본의_이름은_계정의_시계를_따른다(t *testing.T) {
	dir := oldAccounts(t)
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	a := &Accounts{db: db, Now: func() time.Time { return at }}
	if err := a.upgrade(dir); err != nil {
		t.Fatal(err)
	}
	if got, want := upgradeCopies(t, dir), "before-accounts-2-"+at.Format("20060102T150405")+".sqlite"; !slices.Equal(got, []string{want}) {
		t.Errorf("사본 %v, 바라는 것 %s", got, want)
	}
}

func TestOpenAccounts_옛_버전은_바꾸지_않고_서버를_먼저_켜라고_한다(t *testing.T) {
	dir := oldAccounts(t)
	file := filepath.Join(dir, "server.db")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := OpenAccounts(dir); !errors.Is(err, ErrOldAccounts) {
		if err == nil {
			a.Close()
		}
		t.Fatalf("%v", err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("파일이 바뀌었다: %v", err)
	}
	if got := upgradeCopies(t, dir); len(got) != 0 {
		t.Errorf("사본 %v", got)
	}
}

func TestAccounts_새_버전의_파일은_열지_않는다(t *testing.T) {
	dir := oldAccounts(t)
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version=3`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for name, open := range map[string]func(string) (*Accounts, error){"명령": OpenAccounts, "서버": UpgradeAccounts} {
		if _, err := open(dir); !errors.Is(err, ErrNewerAccounts) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
