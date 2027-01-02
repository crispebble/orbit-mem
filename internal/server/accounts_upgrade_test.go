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

// testdata/accounts-v1.sql, accounts-v2.sql, accounts-v3.sql에 해시로 든 값의 원문. 버전 1에 없는 것은 뒤쪽이다.
const (
	oldToken   = "omd_testdata-laptop-token"
	oldRevoked = "omd_testdata-revoked-token"
	oldCode    = "ABCDE-12345"
	oldDevice  = "d-0000000000c1"
	oldUser    = "u-0000000000a1"

	oldPassword   = "fifteen letters and more"
	oldSession    = "omw_testdata-list-session"
	oldAppAccess  = "oma_testdata-app-access"
	oldAppRefresh = "omr_testdata-app-refresh"

	// 멈춘 계정(Min)의 것. 비밀번호는 0.28.0의 규칙에는 맞고 지금의 규칙에는 맞지 않는다
	stoppedUser         = "u-0000000000a2"
	stoppedPassword     = "aaaaaaaaaaaaaaa"
	stoppedToken        = "omd_testdata-stopped-token"
	stoppedSession      = "omw_testdata-stopped-session"
	stoppedCode         = "STKPA-11111"
	stoppedPasswordCode = "STKPB-22222"

	// 버전 3에만 있는 것. 버전 3에서는 관리자(Sol)가 따로 있고 oldUser는 일반 계정이다
	oldAdmin        = "u-0000000000a3"
	oldAdminToken   = "omd_testdata-admin-token"
	oldAdminSession = "omw_testdata-admin-session"
	oldReaderToken  = "omd_testdata-reader-token"
	waitingUser     = "u-0000000000a4"
)

// oldVersions are the versions of server.db that are brought up to this one, each with its file in testdata.
var oldVersions = []int{1, 2, 3}

// stateless are those of oldVersions whose accounts had no state, no admin and no settings yet: only from them the upgrade
// decides these.
var stateless = []int{1, 2}

// oldAccounts makes a data folder with the server.db of 0.27.0.
func oldAccounts(t *testing.T) string {
	t.Helper()
	return oldAccountsOf(t, 1)
}

// oldAccountsOf is oldAccounts of version, one of oldVersions.
func oldAccountsOf(t *testing.T, version int) string {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	text, err := os.ReadFile(filepath.Join("testdata", fmt.Sprintf("accounts-v%d.sql", version)))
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

// changeOld runs q on the server.db of dir as another program would.
func changeOld(t *testing.T, dir, q string, args ...any) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// upgraded is the server.db of dir as the server opens it.
func upgraded(t *testing.T, dir string) *Accounts {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	a, err := UpgradeAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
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
	if len(copies) != 1 || !strings.HasPrefix(copies[0], "before-accounts-4-") || !strings.HasSuffix(copies[0], ".sqlite") {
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
	testtier.Heavy(t, "SQLite")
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
	want := shape(fresh)
	for _, version := range oldVersions {
		dir := oldAccountsOf(t, version)
		up := upgraded(t, dir)
		if got := shape(dir); !maps.Equal(got, want) {
			t.Errorf("버전 %d에서 올린 것 %v\n새것 %v", version, got, want)
		}
		if v := userVersion(t, filepath.Join(dir, "server.db")); v != accountsVersion {
			t.Errorf("버전 %d에서 올린 버전 %d", version, v)
		}
		if _, err := up.db.Exec(`UPDATE users SET state='gone'`); err == nil { // table_info는 CHECK를 보이지 않는다
			t.Errorf("버전 %d에서 올린 표가 모르는 상태를 받는다", version)
		}
	}
	for _, table := range []string{"password_codes", "web_sessions", "login_failures", "auth_codes", "app_tokens", "settings", "product_pairs"} {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(k string) bool { return strings.HasPrefix(k, "table "+table+" ") }) {
			t.Errorf("표 %s가 없다", table)
		}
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
	for i := range 10 {
		dir := oldAccountsOf(t, oldVersions[i%len(oldVersions)])
		upgradeTogether(t, dir)
		if got := upgradeCopies(t, dir); len(got) != 1 {
			t.Fatalf("사본 %v", got)
		}
	}
}

// 잠금을 쓰지 못하는 폴더에서도 자료가 상하지 않는다: 저마다 사본을 남길 수는 있어도 모두 옛 버전이고, 올리기는 한 번이다.
func TestUpgradeAccounts_잠금을_얻지_못해도_옛_버전의_사본만_남긴다(t *testing.T) {
	defer func(d time.Duration) { upgradeWait = d }(upgradeWait)
	upgradeWait = 0
	for i := range 10 {
		version := oldVersions[i%len(oldVersions)]
		dir := oldAccountsOf(t, version)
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
			if v := userVersion(t, filepath.Join(dir, "backups", name)); v != version || !strings.HasPrefix(name, "before-accounts-4-") {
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
	for _, version := range oldVersions {
		dir := oldAccountsOf(t, version)
		if err := os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600); err != nil { // 폴더가 있을 자리의 파일
			t.Fatal(err)
		}
		if a, err := UpgradeAccounts(dir); err == nil {
			a.Close()
			t.Error("사본 없이 올렸다")
		}
		if v := userVersion(t, filepath.Join(dir, "server.db")); v != version {
			t.Errorf("버전 %d, 바라는 것 %d", v, version)
		}
	}
}

func TestUpgradeAccounts_도중에_실패하면_옛_꼴_그대로이고_다시_할_수_있다(t *testing.T) {
	for _, c := range []struct {
		name          string
		version       int
		breaks, mends string
	}{
		{"버전 1의 첫 단계", 1, `ALTER TABLE users ADD COLUMN password_hash TEXT`, `ALTER TABLE users DROP COLUMN password_hash`}, // 앞의 표를 고친 뒤 이 표에서 「이미 있는 칸」으로 실패한다
		{"버전 1의 둘째 단계", 1, `ALTER TABLE users ADD COLUMN signup_from TEXT`, `ALTER TABLE users DROP COLUMN signup_from`},
		{"버전 2", 2, `ALTER TABLE users ADD COLUMN signup_from TEXT`, `ALTER TABLE users DROP COLUMN signup_from`},
		{"버전 1에 새 표를 만들 때", 1, `CREATE INDEX product_pairs ON audit(at)`, `DROP INDEX product_pairs`}, // 표의 이름을 다른 것이 쓰고 있다
		{"버전 3", 3, `CREATE INDEX product_pairs ON audit(at)`, `DROP INDEX product_pairs`},
		{"마지막에 적는 설정", 2, `CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL CHECK(value<>'closed'))`, `DROP TABLE settings`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := oldAccountsOf(t, c.version)
			changeOld(t, dir, c.breaks)
			dump := func() (string, map[string]string) {
				db := openDB(t, filepath.Join(dir, "server.db"))
				defer db.Close()
				var schema string
				if err := db.QueryRow(`SELECT group_concat(sql, ';') FROM (SELECT sql FROM sqlite_master ORDER BY name)`).Scan(&schema); err != nil {
					t.Fatal(err)
				}
				return schema, rowsOf(t, db, nil)
			}
			schema, rows := dump()
			if a, err := UpgradeAccounts(dir); err == nil {
				a.Close()
				t.Fatal("실패하지 않았다")
			}
			after, kept := dump()
			if after != schema || userVersion(t, filepath.Join(dir, "server.db")) != c.version {
				t.Errorf("반쯤 올라갔다: %s", after)
			}
			sameRows(t, "실패한 올리기", rows, kept)
			changeOld(t, dir, c.mends)
			a := upgraded(t, dir)
			if _, err := a.Authenticate(oldToken); err != nil {
				t.Error(err)
			}
		})
	}
}

// 잠금 없이 겹치면 버전을 읽은 뒤 사본을 만들기 전에 다른 서버가 올릴 수 있다: 이미 올라간 것의 사본은 「올리기 전」이라는 이름을 얻지 않는다.
func TestCopyBeforeUpgrade_이미_올라간_DB의_사본은_남기지_않는다(t *testing.T) {
	a, _, dir := newAccounts(t)
	for _, version := range oldVersions {
		if err := a.copyBeforeUpgrade(filepath.Join(dir, "backups"), version); err != nil {
			t.Fatal(err)
		}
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
	if got, want := upgradeCopies(t, dir), "before-accounts-4-"+at.Format("20060102T150405")+".sqlite"; !slices.Equal(got, []string{want}) {
		t.Errorf("사본 %v, 바라는 것 %s", got, want)
	}
}

func TestOpenAccounts_옛_버전은_바꾸지_않고_서버를_먼저_켜라고_한다(t *testing.T) {
	for _, version := range oldVersions {
		dir := oldAccountsOf(t, version)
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
}

func TestAccounts_새_버전의_파일은_열지_않는다(t *testing.T) {
	dir := oldAccounts(t)
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, accountsVersion+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for name, open := range map[string]func(string) (*Accounts, error){"명령": OpenAccounts, "서버": UpgradeAccounts} {
		if _, err := open(dir); !errors.Is(err, ErrNewerAccounts) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// 0.28.0에서 하던 로그인과 연결은 올린 뒤에도 그대로 통한다.
func TestUpgradeAccounts_버전_2의_로그인과_토큰이_이어진다(t *testing.T) {
	dir := oldAccountsOf(t, 2)
	a := upgraded(t, dir)
	if u, err := a.Session(oldSession); err != nil || u.ID != oldUser || u.State != StateActive || !u.HasPassword {
		t.Errorf("웹 로그인: %+v %v", u, err)
	}
	if u, err := a.Login("하영", oldPassword, somewhere()); err != nil || u.ID != oldUser {
		t.Errorf("비밀번호: %+v %v", u, err)
	}
	if id, err := a.Authenticate(oldToken); err != nil || id != (Identity{oldUser, "s-0000000000b1", oldDevice, KindDevice, AccessWrite}) {
		t.Errorf("컴퓨터의 토큰: %+v %v", id, err)
	}
	if id, err := a.AuthenticateApp(oldAppAccess); err != nil || id.User != oldUser || id.Kind != KindApp || id.Access != AccessRead {
		t.Errorf("앱의 토큰: %+v %v", id, err)
	}
	if _, err := a.AuthenticateApp(refreshed(t, a, oldAppRefresh).Access); err != nil {
		t.Errorf("앱의 갱신: %v", err)
	}
	if _, _, err := a.Connect(oldCode, "새 기기"); err != nil {
		t.Errorf("쓰지 않은 연결 코드: %v", err)
	}
	if _, err := a.Authenticate(oldRevoked); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("끊었던 기기: %v", err)
	}
	if a.Renamed() != 0 || count(t, a, `SELECT COUNT(*) FROM audit WHERE what='user.renamed'`) != 0 {
		t.Error("버전 2에서 온 이름을 바꾸었다")
	}
	copies := upgradeCopies(t, dir)
	if len(copies) != 1 || userVersion(t, filepath.Join(dir, "backups", copies[0])) != 2 {
		t.Errorf("사본 %v", copies)
	}
}

// 0.28.0의 중지는 웹 로그인과 코드를 지우지 않았다. 올린 뒤 다시 사용할 때 그것이 살아나지 않는다.
func TestUpgradeAccounts_멈췄던_계정의_옛_로그인은_다시_사용해도_살아나지_않는다(t *testing.T) {
	a := upgraded(t, oldAccountsOf(t, 2))
	u, err := a.UserNamed("Min")
	if err != nil || u.State != StateStopped || !u.Disabled {
		t.Fatalf("%+v %v", u, err)
	}
	if n := count(t, a, `SELECT state_at FROM users WHERE id=?`, stoppedUser); n != 1767000002000 {
		t.Errorf("멈춘 때 %d", n)
	}
	if _, err := a.Authenticate(stoppedToken); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("멈춘 계정의 토큰: %v", err)
	}
	if err := a.SetDisabled(stoppedUser, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Session(stoppedSession); !errors.Is(err, ErrNoSession) {
		t.Errorf("옛 웹 로그인: %v", err)
	}
	if _, _, err := a.Connect(stoppedCode, "새 기기"); !errors.Is(err, ErrBadCode) {
		t.Errorf("옛 연결 코드: %v", err)
	}
	if err := a.SetPassword(stoppedPasswordCode, goodPassword, somewhere(), false); !errors.Is(err, ErrBadPasswordCode) {
		t.Errorf("옛 비밀번호 코드: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE user_id=?`, stoppedUser); n != 0 {
		t.Errorf("옛 허락 코드 %d", n)
	}
	if _, err := a.Authenticate(stoppedToken); err != nil {
		t.Errorf("다시 사용한 계정의 컴퓨터: %v", err)
	}
	login(t, a, "Min", stoppedPassword) // 지금의 규칙이 막는 비밀번호로도 로그인한다
}

// 앞 버전의 단계가 버전 3에서 돌면 가입이 닫히고, 용량이 가장 큰 계정에 맞춰 바뀌고, 멈춘 계정의 것이 지워진다.
func TestUpgradeAccounts_버전_3의_줄은_하나도_바뀌지_않는다(t *testing.T) {
	dir := oldAccountsOf(t, 3)
	file := filepath.Join(dir, "spaces", "s-0000000000b1", "memory.db")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, nil, 0o600), os.Truncate(file, 300<<20)); err != nil {
		t.Fatal(err)
	}
	changeOld(t, dir, `INSERT INTO connect_codes(code_hash, user_id, expires_at) VALUES('code-of-the-stopped', ?, 4102444800000)`, stoppedUser)
	db := openDB(t, filepath.Join(dir, "server.db"))
	before := rowsOf(t, db, nil)
	db.Close()
	a := upgraded(t, dir)
	sameRows(t, "버전 3", before, rowsOf(t, a.db, nil))

	if got, err := a.Settings(); err != nil || got != (Settings{Address: "https://mem.example.com", AddressFrom: FromGiven, Signup: SignupRequest, MaxAccounts: 7, MaxBytes: 30 << 20}) {
		t.Errorf("설정 %+v %v", got, err)
	}
	for _, c := range []struct {
		token string
		want  Identity
	}{
		{oldToken, Identity{oldUser, "s-0000000000b1", oldDevice, KindDevice, AccessWrite}},
		{oldReaderToken, Identity{oldUser, "s-0000000000b1", "d-0000000000c6", KindDevice, AccessRead}},
		{oldAdminToken, Identity{oldAdmin, "s-0000000000b3", "d-0000000000c5", KindDevice, AccessWrite}},
	} {
		if id, err := a.Authenticate(c.token); err != nil || id != c.want {
			t.Errorf("컴퓨터의 토큰: %+v %v, 바라는 것 %+v", id, err, c.want)
		}
	}
	for _, token := range []string{oldRevoked, stoppedToken} {
		if _, err := a.Authenticate(token); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("해제한 연결이나 멈춘 계정의 토큰: %v", err)
		}
	}
	if id, err := a.AuthenticateApp(oldAppAccess); err != nil || id.User != oldUser || id.Access != AccessRead {
		t.Errorf("앱의 토큰: %+v %v", id, err)
	}
	if u, err := a.Session(oldSession); err != nil || u.ID != oldUser || u.Admin {
		t.Errorf("일반 계정의 웹 로그인: %+v %v", u, err)
	}
	if u, err := a.Session(oldAdminSession); err != nil || u.ID != oldAdmin || !u.Admin {
		t.Errorf("관리자의 웹 로그인: %+v %v", u, err)
	}
	login(t, a, "하영", oldPassword)
	if err := a.Approve(oldAdminSession, waitingUser); err != nil {
		t.Errorf("관리자의 승인: %v", err)
	}
	copies := upgradeCopies(t, dir)
	if len(copies) != 1 || !strings.HasPrefix(copies[0], "before-accounts-4-") || userVersion(t, filepath.Join(dir, "backups", copies[0])) != 3 {
		t.Fatalf("사본 %v", copies)
	}
	sameRows(t, "사본", before, rowsOf(t, openDB(t, filepath.Join(dir, "backups", copies[0])), nil))
}

// 버전 3은 관리자를 이미 정했다: 관리자 없이 쓰던 서버에서 남은 일반 계정이 올리는 것만으로 관리자가 되지 않는다.
func TestUpgradeAccounts_버전_3의_하나뿐인_일반_계정은_관리자가_되지_않는다(t *testing.T) {
	dir := oldAccountsOf(t, 3)
	changeOld(t, dir, `UPDATE users SET admin=0, state=CASE id WHEN ? THEN 'active' ELSE 'stopped' END`, oldUser)
	a := upgraded(t, dir)
	if n := count(t, a, `SELECT COUNT(*) FROM users WHERE admin=1`); n != 0 {
		t.Errorf("관리자 %d", n)
	}
	if lacks, err := a.LacksAdmin(); err != nil || !lacks {
		t.Errorf("관리자가 없다고 알리지 않는다: %v %v", lacks, err)
	}
}

func TestUpgradeAccounts_쓰는_계정이_하나일_때만_관리자가_된다(t *testing.T) {
	for _, version := range stateless {
		for name, c := range map[string]struct {
			change string
			admins string
		}{
			"하나": {`SELECT 1`, oldUser}, // 멈춘 계정은 세지 않는다
			"둘":  {`UPDATE users SET disabled_at=0`, ""},
			"없음": {`UPDATE users SET disabled_at=1`, ""},
		} {
			dir := oldAccountsOf(t, version)
			changeOld(t, dir, c.change)
			a := upgraded(t, dir)
			var admins string
			if err := a.db.QueryRow(`SELECT ifnull(group_concat(id), '') FROM users WHERE admin=1`).Scan(&admins); err != nil || admins != c.admins {
				t.Errorf("버전 %d, 쓰는 계정 %s: 관리자 %q %v", version, name, admins, err)
			}
		}
	}
}

func TestUpgradeAccounts_가입을_받지_않고_주소가_없던_서버로_적는다(t *testing.T) {
	for _, version := range stateless {
		dir := oldAccountsOf(t, version)
		got, err := upgraded(t, dir).Settings()
		if want := (Settings{AddressFrom: "none", Signup: SignupClosed, MaxAccounts: 50, MaxBytes: 200 << 20}); err != nil || got != want {
			t.Errorf("버전 %d: %+v %v", version, got, err)
		}
	}
	// 계정 없이 돌던 서버와 새 서버는 주소 없이 돌던 서버가 아니다
	empty := oldAccountsOf(t, 2)
	changeOld(t, empty, `DELETE FROM app_tokens; DELETE FROM auth_codes; DELETE FROM password_codes; DELETE FROM connect_codes;
		DELETE FROM web_sessions; DELETE FROM devices; DELETE FROM spaces; DELETE FROM users;`)
	fresh, _, _ := newAccounts(t)
	for name, a := range map[string]*Accounts{"계정 없이 올린 것": upgraded(t, empty), "새것": fresh} {
		if got, err := a.Settings(); err != nil || got.AddressFrom != "" || got.Signup != SignupClosed {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// 올렸다고 저장이 막히지 않는다: 이미 200MB를 넘은 계정이 있으면 용량을 그 두 배로 둔다.
func TestUpgradeAccounts_큰_계정이_있으면_용량을_두_배로_잡는다(t *testing.T) {
	const big = 300 << 20
	for name, c := range map[string]struct{ size, want int64 }{"넘음": {big, 2 * big}, "넘지 않음": {200 << 20, 200 << 20}} {
		dir := oldAccountsOf(t, 2)
		for space, size := range map[string]int64{"s-0000000000b1": c.size, "s-0000000000b2": 1 << 20} {
			file := filepath.Join(dir, "spaces", space, "memory.db")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(file, size); err != nil { // DB로 열리지 않아 파일의 크기로 센다
				t.Fatal(err)
			}
		}
		if got, err := upgraded(t, dir).Settings(); err != nil || got.MaxBytes != c.want {
			t.Errorf("%s: %d %v, 바라는 것 %d", name, got.MaxBytes, err, c.want)
		}
	}
}

func TestLargestSpace_비어_있는_쪽은_세지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	dir := t.TempDir()
	if got := largestSpace(dir); got != 0 {
		t.Errorf("공간이 없는 폴더: %d", got)
	}
	file := filepath.Join(dir, "spaces", "s-0000000000b1", "memory.db")
	db, err := sqlitedb.Open(file, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE a (x BLOB); CREATE TABLE b (x BLOB); INSERT INTO a VALUES(zeroblob(4000000)); INSERT INTO b VALUES(zeroblob(1000000)); DELETE FROM a;`); err != nil {
		t.Fatal(err)
	}
	if got := largestSpace(dir); got < 1000000 || got > 1200000 {
		t.Errorf("쓰는 크기 %d", got)
	}
}
