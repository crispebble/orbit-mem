// Package server is orbit-mem for several people over the network: accounts with a memory space each, and the
// devices that reach it. The memories themselves are the same store as the local product's, one DB file a space.
package server

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/width"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 계정 DB(server.db): 계정, 공간, 기기, 연결 코드, 서버의 설정(settings.go), 기기가 알려 준 제품과 저장소의 짝(products.go), 계정과
// 기기의 변경 기록. 기억의 글은 두지 않는다.
//
// 지키는 것:
//   - 토큰과 연결 코드는 만든 순간 한 번만 보이고 해시만 남는다. 토큰은 무작위 32바이트라 소금이나 느린 해시가 필요 없다.
//   - 코드는 10분 동안 한 번만 쓴다. 쓰기와 기기 만들기가 한 트랜잭션이라 같은 코드로 기기 둘이 생기지 않는다.
//   - 누구인지는 토큰만 정한다(Authenticate). 멈춘 계정, 끊은 기기, 틀린 토큰은 까닭을 가리지 않고 같은 오류다.
//   - 밖에서 온 요청으로 계정을 바꾸는 메서드는 부른 쪽이 가진 것을 받고, 바꾸는 트랜잭션 안에서 그것을 다시 확인한다. 확인하는
//     것은 이렇다.
//       Identity(/v1의 연결): CodeFrom, RevokeFrom, SetProducts(products.go). 지금의 권한을 다시 읽는다. 요청을 확인한 뒤에 낮아졌으면 바꾸지 못한다.
//       연결 코드: Connect.
//       허락 코드, 앱이나 컴퓨터의 토큰: Redeem, Refresh, EndToken(grants.go). 가진 것 자체가 증거라 권한은 보지 않는다. 읽기
//       전용인 연결도 스스로 갱신하고 끝낼 수 있다.
//       이름과 비밀번호, 비밀번호 코드: Login과 그 User를 받는 StartSession, StartConsent, 그리고 SetPassword(logins.go).
//       웹 로그인: ChangeAccess, EndConnection, EndSession, ChangePassword(logins.go), Allow(grants.go).
//       관리자의 웹 로그인: admin.go에서 토큰을 받는 것.
//     예외는 둘이다. FirstAdmin(admin.go)은 첫 설정의 화면이 코드를 고정 시간으로 견준 뒤에만 부르고, 여기서는 계정이 없는 것과
//     시간만 본다. SignUp(signup.go)은 누구나 부른다: 새 계정만 만들고, 받을지를 그 트랜잭션에서 본다. 그 밖에
//     이런 것을 받지 않고 바꾸는 메서드는 부른 쪽을 확인하지 않으므로 서버와 그 명령만 쓴다.
//   - 계정이 들어올 수 있는지는 users.state 하나가 정한다. 로그인, 토큰, 코드를 보는 질의는 모두 state='active'를 본다: 승인을
//     기다리는 계정과 멈춘 계정이 한 조건에서 막힌다. 상태는 setState만 바꾸고, 멈출 때 웹 로그인과 쓰지 않은 코드를 함께 지운다.
//   - 이름은 nameKey의 한 꼴로 견준다. 같은 글자를 풀어 보내는 컴퓨터와 모아 보내는 컴퓨터가 있다.
//   - 읽기 전용으로 낮추거나 끊은 연결이 만든 코드는 그때 함께 지운다. 남으면 그 코드로 쓰는 연결을 새로 만들 수 있다.
//
// 버전 2(0.28)는 연결의 종류와 권한, 로그인과 앱의 표를 더했다. 버전 3(0.29)은 users.disabled_at을 state로 바꾸고 관리자 표시와
// settings 표를 더했다. 버전 4는 product_pairs 표만 더했다. 옛 파일은 UpgradeAccounts가 올린다.

const accountsSchema = `
CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, password_hash TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','waiting','stopped')), state_at INTEGER NOT NULL DEFAULT 0,
  admin INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '', signup_from TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS spaces (id TEXT PRIMARY KEY, owner TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS spaces_personal ON spaces(owner) WHERE kind='personal';
CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0,
  kind TEXT NOT NULL DEFAULT 'device', access TEXT NOT NULL DEFAULT 'write', client TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS devices_user ON devices(user_id);
CREATE TABLE IF NOT EXISTS connect_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, access TEXT NOT NULL DEFAULT 'write', made_by TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS audit (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '', what TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS password_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS web_sessions (token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), purpose TEXT NOT NULL,
  request_hash TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS web_sessions_user ON web_sessions(user_id);
CREATE TABLE IF NOT EXISTS login_failures (name_key TEXT PRIMARY KEY, count INTEGER NOT NULL, last_at INTEGER NOT NULL, until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS auth_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), client TEXT NOT NULL,
  redirect_uri TEXT NOT NULL, challenge TEXT NOT NULL, resource TEXT NOT NULL DEFAULT '', access TEXT NOT NULL, name TEXT NOT NULL,
  device_id TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS app_tokens (token_hash TEXT PRIMARY KEY, device_id TEXT NOT NULL REFERENCES devices(id), kind TEXT NOT NULL,
  expires_at INTEGER NOT NULL, replaced_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS app_tokens_device ON app_tokens(device_id);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS product_pairs (device_id TEXT NOT NULL REFERENCES devices(id), key TEXT NOT NULL, product TEXT NOT NULL,
  at INTEGER NOT NULL, PRIMARY KEY (device_id, key));
`

// accountsVersion is the schema version of server.db (user_version).
const accountsVersion = 4

const spacePersonal = "personal"

const (
	codeLife      = 10 * time.Minute
	requestLife   = 30 * 24 * time.Hour // 가입 요청이 승인을 기다리는 동안
	codeLength    = 10
	tokenPrefix   = "omd_"
	maxNameRunes  = 64
	usedAtMinimum = time.Minute // 마지막 사용은 이보다 자주 적지 않는다: 요청마다 쓰지 않는다
)

// What the audit table says happened.
const (
	auditUserAdded     = "user.added"
	auditUserDisabled  = "user.disabled"
	auditUserEnabled   = "user.enabled"
	auditUserRenamed   = "user.renamed" // 버전 2로 올릴 때만
	auditCodeMade      = "code.made"
	auditDeviceAdded   = "device.added"
	auditDeviceRevoked = "device.revoked"
	auditDeviceAccess  = "device.access"
	auditDeviceRenewed = "device.renewed" // 있던 컴퓨터가 다시 로그인해 토큰을 바꿨다
	auditGrantReused   = "grant.reused"   // 쓴 코드나 갱신 토큰이 다시 와서 연결을 끊었다
	auditPasswordCode  = "password.code"
	auditPasswordSet   = "password.set"
	auditUserApproved  = "user.approved"
	auditUserDenied    = "user.denied"  // 누구였는지는 적지 않는다: 그 계정의 줄을 모두 지웠다
	auditUserExpired   = "user.expired" // 위와 같다. 승인을 기다리다 날이 지난 요청이다
	auditUserDeleted   = "user.deleted" // 위와 같다. device_id 칸에 지운 공간의 id를 적는다(wasDeleted)
	auditAdminOn       = "admin.on"
	auditAdminOff      = "admin.off"
)

// Errors of Accounts.
var (
	ErrUnauthorized = i18n.Err("server.err.unauthorized")
	ErrBadCode      = i18n.Err("server.err.bad_code")
	ErrBadName      = i18n.Err("server.err.bad_name")
	// ErrBadUserName is the ErrBadName of a new account, whose name keeps more rules (cleanUserName).
	ErrBadUserName   = error(badUserName{i18n.Err("server.err.bad_user_name")})
	ErrUserExists    = i18n.Err("server.err.user_exists")
	ErrNoUser        = i18n.Err("server.err.no_user")
	ErrNoDevice      = i18n.Err("server.err.no_device")
	ErrNewerAccounts = i18n.Err("server.err.newer_accounts")
	// ErrOldAccounts is a server.db of an older version: only the server itself brings it up (UpgradeAccounts).
	ErrOldAccounts = i18n.Err("server.err.old_accounts")
	// ErrReadOnly refuses a change a read-only connection asked for: nothing was changed.
	ErrReadOnly = i18n.Err("server.err.read_only")
	// ErrWaiting is an account whose request to sign up nobody has approved yet.
	ErrWaiting   = i18n.Err("server.err.waiting")
	ErrBadAccess = i18n.Err("server.err.bad_access")
)

// Accounts is server.db.
type Accounts struct {
	db  *sql.DB
	dir string // 데이터 폴더. 계정을 지울 때 기억의 폴더도 지운다(admin.go)
	Now func() time.Time

	hashes     *hasher         // logins.go
	attempts   limiter         // 주소마다. logins.go
	signups    limiter         // 주소마다. signup.go
	allSignups limiter         // 서버 전체의 키 하나. signup.go
	changed    passwordChanges // 두 번 온 비밀번호 바꾸기를 가린다. logins.go
	renamed    int             // Renamed
}

// Renamed is how many accounts the upgrade that opened a gave a number behind their name, because another account had the
// same name in the form of this version: 0 when nothing was upgraded.
func (a *Accounts) Renamed() int { return a.renamed }

// State says whether an account may come in. Only StateActive does; the memories stay in every state.
type State string

// The states of an account.
const (
	StateActive  State = "active"
	StateWaiting State = "waiting" // 가입을 요청했고 관리자가 아직 승인하지 않았다
	StateStopped State = "stopped"
)

// User is a person with an account.
type User struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Space       string `json:"space"`
	CreatedAt   int64  `json:"createdAt"`
	State       State  `json:"state"`
	Disabled    bool   `json:"disabled"` // State가 StateStopped인가. 0.28의 --json이 주던 칸이다
	Admin       bool   `json:"admin"`
	HasPassword bool   `json:"hasPassword"`
	Devices     int    `json:"devices"` // 끊지 않은 연결

	checked string // Login이 비밀번호를 확인한 해시의 hashOf. 다른 길로 얻은 User에는 없다
}

// Kind is what a connection is.
type Kind string

// The kinds of a connection. The token of one kind does not work where the other's does.
const (
	KindDevice Kind = "device" // orbit-mem이 설치된 컴퓨터
	KindApp    Kind = "app"    // 원격 MCP로 붙은 앱
)

// Access is what a connection may do with the memories and the account.
type Access string

// The accesses of a connection. It is kept with the connection and read at every request, so a change of it holds from
// the next one.
const (
	AccessRead  Access = cloudapi.AccessRead
	AccessWrite Access = cloudapi.AccessWrite
)

// ParseAccess is the access called name, or ErrBadAccess.
func ParseAccess(name string) (Access, error) {
	if a := Access(name); a == AccessRead || a == AccessWrite {
		return a, nil
	}
	return "", ErrBadAccess
}

// allows says whether a is enough for what needs need. An access nobody defined allows nothing.
func (a Access) allows(need Access) bool {
	switch need {
	case AccessRead:
		return a == AccessRead || a == AccessWrite
	case AccessWrite:
		return a == AccessWrite
	}
	return false
}

// Device is a connection of an account: a computer or an app (Kind).
type Device struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      Kind   `json:"kind"`
	Access    Access `json:"access"`
	CreatedAt int64  `json:"createdAt"`
	UsedAt    int64  `json:"usedAt"`
	RevokedAt int64  `json:"revokedAt,omitempty"`
}

// rowQuerier is a DB or a transaction on it.
type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// Identity is who a request comes from: all that decides which memories it reaches and what it may do with them.
type Identity struct {
	User   string
	Space  string
	Device string
	Kind   Kind
	Access Access
}

// OpenAccounts opens server.db in the data folder dir, making both when they are not there. It changes no file of an
// older version (ErrOldAccounts): a server of that version may be running on it and would not keep the accesses. The
// server opens it with UpgradeAccounts.
func OpenAccounts(dir string) (*Accounts, error) {
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), 5*time.Second, "foreign_keys(1)", "secure_delete(1)") // 지운 계정의 이름이 파일의 빈 곳에 남지 않는다
	if err != nil {
		return nil, err
	}
	a := &Accounts{db: db, dir: dir, Now: time.Now, hashes: newHasher()}
	now := func() time.Time { return a.Now() }
	a.attempts = limiter{max: attemptsPerMinute, window: time.Minute, now: now}
	a.signups = limiter{max: signupsPerAddress, window: signupWindow, now: now}
	a.allSignups = limiter{max: signupsInAll, window: signupWindow, now: now}
	if err := a.inTx(func(tx *sql.Tx) error {
		v, err := accountsVersionOf(tx)
		switch {
		case err != nil:
			return err
		case v > accountsVersion:
			return ErrNewerAccounts
		case v == accountsVersion:
			return nil
		case v != 0:
			return ErrOldAccounts
		}
		_, err = tx.Exec(accountsSchema + fmt.Sprintf(`PRAGMA user_version=%d;`, accountsVersion))
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return a, nil
}

// 계정 DB를 버전 1(0.27), 2(0.28), 3(0.29와 0.30)에서 4로 올리기. 기억 DB의 스키마 올리기(memory의 migrateWithCopy)와 같은 차례다.
//
// 지키는 것:
//   - 사본 없이는 바꾸지 않는다. 사본은 임시 폴더에서 다 만들고 올리기 전의 버전인 것을 확인한 뒤에만 이름을 얻는다.
//   - 바꾸기는 단계가 몇이든 쓰기 트랜잭션 하나다. 도중에 실패하면 옛 버전 그대로이고 다음에 다시 할 수 있다.
//   - 단계(upgradeFrom1, upgradeFrom2)는 그 버전에 이미 있던 표만 고친다. 새 표는 accountsSchema가 마지막에 한 번 만든다: 단계가
//     앞 버전에 없던 표를 고치면 1에서 바로 올릴 때 표가 없거나 칸이 겹친다.
//   - 버전 1은 이름을 넣은 꼴 그대로 견주었다. 한 꼴로 맞추면 겹치는 계정은 먼저 만든 쪽이 이름을 갖고, 나머지는 뒤에 번호를 붙인
//     이름으로 남는다(renameAccounts).
//   - 함께 켜진 서버들은 사본 폴더의 잠금으로 차례를 선다. 잠금을 얻지 못해도(잠금이 없는 파일 시스템) 트랜잭션 안에서 버전을 다시
//     보므로 한 번만 올라간다. 그때는 사본이 여럿일 수 있을 뿐이다.
//   - 관리자, 가입 방식, 용량은 그것이 없던 버전 1과 2에서만 정한다. 버전 3에는 사람이 정한 것이 있다: 다시 정하면 일반 계정이
//     관리자가 되거나 가입이 닫힌다. 버전 3에서는 있던 줄을 하나도 고치지 않는다.
//   - 관리자는 쓰는 계정이 하나일 때만 정한다. 남의 비밀번호를 바꿀 수 있는 권한이라, 둘 이상이면 짐작하지 않는다.
//
// 되돌리기: 서버를 멈추고 server.db와 -wal, -shm을 치운 뒤 사본을 server.db로 놓는다. 옛 서버는 새 버전을 열지 않는다. 사본 뒤에
// 만든 계정과 연결은 사라진다.

// upgradeCopyPrefix begins the names of the copies upgrade keeps.
const upgradeCopyPrefix = "before-accounts-"

// upgradeWait is how long UpgradeAccounts waits for another process that is copying or upgrading now.
var upgradeWait = backupWait

// upgradeFrom1 brings the tables of version 1 to the shape of accountsSchema, which then adds the tables that are new. The
// defaults say what was true before: every connection was a device that writes.
const upgradeFrom1 = `
ALTER TABLE devices ADD COLUMN kind TEXT NOT NULL DEFAULT 'device';
ALTER TABLE devices ADD COLUMN access TEXT NOT NULL DEFAULT 'write';
ALTER TABLE devices ADD COLUMN client TEXT NOT NULL DEFAULT '';
ALTER TABLE connect_codes ADD COLUMN access TEXT NOT NULL DEFAULT 'write';
ALTER TABLE connect_codes ADD COLUMN made_by TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN password_hash TEXT NOT NULL DEFAULT '';
`

// upgradeFrom2 brings users of version 2 to the shape of accountsSchema. It drops disabled_at rather than leave it beside state:
// a query that still looked at the old column would let accounts in, and now it fails.
const upgradeFrom2 = `
ALTER TABLE users ADD COLUMN state TEXT NOT NULL DEFAULT 'active' CHECK(state IN ('active','waiting','stopped'));
ALTER TABLE users ADD COLUMN state_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN admin INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN note TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN signup_from TEXT NOT NULL DEFAULT '';
UPDATE users SET state='stopped', state_at=disabled_at WHERE disabled_at<>0;
ALTER TABLE users DROP COLUMN disabled_at;
`

// UpgradeAccounts is OpenAccounts for the server: it first brings a server.db of an older version to this one, after a copy
// of it is kept as backups/before-accounts-4-<time>.sqlite. No copy, no change. Call it once the server holds its port, so
// that no server of the older version still answers there: such a server would not keep the accesses.
func UpgradeAccounts(dir string) (*Accounts, error) {
	a, err := OpenAccounts(dir)
	if !errors.Is(err, ErrOldAccounts) {
		return a, err
	}
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), 5*time.Second, "foreign_keys(1)")
	if err != nil {
		return nil, i18n.Errorf("server.err.upgrade", err)
	}
	old := &Accounts{db: db, Now: time.Now}
	err = old.upgrade(dir)
	if err := errors.Join(err, old.Close()); err != nil {
		return nil, i18n.Errorf("server.err.upgrade", err)
	}
	a, err = OpenAccounts(dir)
	if err == nil {
		a.renamed = old.renamed
	}
	return a, err
}

// upgrade brings a, the server.db of dir, from an older version to this one.
func (a *Accounts) upgrade(dir string) error {
	copies := filepath.Join(dir, "backups")
	if unlock, ok, err := backup.Lock(copies, upgradeWait); err == nil && ok {
		defer unlock()
	}
	from, err := accountsVersionOf(a.db)
	if err != nil || from < 1 || from >= accountsVersion { // 기다리는 동안 다른 서버가 올렸다
		return err
	}
	if err := a.copyBeforeUpgrade(copies, from); err != nil {
		return err
	}
	stateless := from < 3 // 계정의 상태, 관리자, 설정이 없던 버전
	var largest int64
	if stateless {
		largest = largestSpace(dir) // 공간이 많으면 오래 걸린다: 쓰기 잠금을 잡기 전에 잰다
	}
	var renamed int
	err = a.inTx(func(tx *sql.Tx) error {
		if v, err := accountsVersionOf(tx); err != nil || v != from {
			return err
		}
		if from == 1 {
			if _, err := tx.Exec(upgradeFrom1); err != nil {
				return err
			}
		}
		if stateless {
			if _, err := tx.Exec(upgradeFrom2); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(accountsSchema + fmt.Sprintf(`PRAGMA user_version=%d;`, accountsVersion)); err != nil {
			return err
		}
		if from == 1 { // 버전 2부터는 이름이 이미 nameKey의 꼴이다
			var err error
			if renamed, err = a.renameAccounts(tx); err != nil {
				return err
			}
		}
		if !stateless {
			return nil
		}
		// 0.28의 중지는 이것들을 지우지 않았다: 남기면 다시 사용할 때 옛 로그인이 살아난다
		if err := dropLogins(tx, `SELECT id FROM users WHERE state='stopped'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE users SET admin=1 WHERE state='active' AND (SELECT COUNT(*) FROM users WHERE state='active')=1`); err != nil {
			return err
		}
		return upgradeSettings(tx, largest)
	})
	if err == nil {
		a.renamed = renamed
	}
	return err
}

// largestSpace is how much the biggest memory DB of the data folder dir uses, 0 when there is none. One that cannot be read
// counts by the size of its file: an upgrade must not stop at it.
func largestSpace(dir string) (largest int64) {
	spaces := filepath.Join(dir, "spaces")
	entries, _ := os.ReadDir(spaces)
	for _, e := range entries {
		file := filepath.Join(spaces, e.Name(), "memory.db")
		info, err := os.Stat(file)
		if err != nil {
			continue
		}
		size := info.Size()
		if db, err := sqlitedb.OpenWith(file, sqlitedb.Options{Busy: time.Second, ReadOnly: true}); err == nil {
			if used, err := sqlitedb.Used(db); err == nil {
				size = used
			}
			db.Close()
		}
		largest = max(largest, size)
	}
	return largest
}

// renameAccounts gives every account the name_key of this version. Of accounts that have one name then, the oldest keeps it
// and each other gets the first of "name 2", "name 3" and so on that no account has, which the audit notes. It gives how
// many got one.
func (a *Accounts) renameAccounts(tx *sql.Tx) (int, error) {
	rows, err := tx.Query(`SELECT id, name FROM users ORDER BY created_at, id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type account struct{ id, name string }
	var keep, move []account
	taken := map[string]bool{}
	for rows.Next() {
		var u account
		if err := rows.Scan(&u.id, &u.name); err != nil {
			return 0, err
		}
		if key := nameKey(u.name); taken[key] {
			move = append(move, u)
		} else {
			taken[key] = true
			keep = append(keep, u)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, u := range move { // 제 이름을 가진 계정을 모두 안 뒤에 고른다: 남의 「이름 2」를 가져가지 않는다
		name := u.name
		for n := 2; taken[nameKey(name)]; n++ {
			name = fmt.Sprintf("%s %d", u.name, n)
		}
		taken[nameKey(name)] = true
		keep = append(keep, account{u.id, name})
		if err := a.note(tx, u.id, "", auditUserRenamed); err != nil {
			return 0, err
		}
	}
	// 고치는 도중에 아직 고치지 않은 줄의 옛 값과 겹치지 않게 먼저 모두 비켜 둔다. 이름에는 제어 문자가 없다(cleanName).
	if _, err := tx.Exec(`UPDATE users SET name_key=char(1)||id`); err != nil {
		return 0, err
	}
	for _, u := range keep {
		if _, err := tx.Exec(`UPDATE users SET name=?, name_key=? WHERE id=?`, u.name, nameKey(u.name), u.id); err != nil {
			return 0, err
		}
	}
	return len(move), nil
}

// copyBeforeUpgrade keeps a copy of a as it is at the version from. VACUUM INTO does not run in a transaction, so another
// process may have upgraded it since its version was read: that copy is of no use and gets no name.
func (a *Accounts) copyBeforeUpgrade(dir string, from int) error {
	tmp, remove, err := copyAccounts(a.db, dir)
	if err != nil {
		return err
	}
	defer remove()
	copied, err := sqlitedb.OpenWith(tmp, sqlitedb.Options{Busy: time.Second, ReadOnly: true})
	if err != nil {
		return err
	}
	v, err := accountsVersionOf(copied)
	if err := errors.Join(err, copied.Close()); err != nil || v != from {
		return err
	}
	base := filepath.Join(dir, fmt.Sprintf("%s%d-%s", upgradeCopyPrefix, accountsVersion, a.Now().Format("20060102T150405")))
	for n := 1; ; n++ {
		dst := base + ".sqlite"
		if n > 1 {
			dst = fmt.Sprintf("%s-%d.sqlite", base, n)
		}
		// 잠금을 얻지 못한 서버끼리는 이 사이에 같은 이름을 고를 수 있다. 덮이는 것도 덮는 것도 같은 DB의 올리기 전 사본이라 잃는 것이 없다.
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				return err
			}
			continue
		}
		if err := os.Rename(tmp, dst); err != nil {
			return err
		}
		if d, err := os.Open(dir); err == nil { // 정전 뒤에 올린 DB만 남고 사본의 이름이 사라지지 않게 한다
			_ = d.Sync()
			d.Close()
		}
		return nil
	}
}

// copyAccounts writes a consistent copy of db in a new folder under dir only this user can read, on the disk before it
// returns. remove deletes what is left there.
func copyAccounts(db *sql.DB, dir string) (file string, remove func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	// 토큰의 해시가 들어 있다: 처음부터 이 사용자만 읽는 폴더에 만든다.
	tmp, err := os.MkdirTemp(dir, ".server-")
	if err != nil {
		return "", nil, err
	}
	remove = func() { os.RemoveAll(tmp) }
	file = filepath.Join(tmp, "server.db")
	_, err = db.Exec(`VACUUM INTO ?`, file)
	if err == nil {
		err = os.Chmod(file, 0o600)
	}
	if err == nil {
		err = syncFile(file)
	}
	if err != nil {
		remove()
		return "", nil, err
	}
	return file, remove, nil
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func accountsVersionOf(q rowQuerier) (v int, err error) {
	err = q.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

// Close closes server.db.
func (a *Accounts) Close() error { return a.db.Close() }

func (a *Accounts) inTx(f func(tx *sql.Tx) error) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *Accounts) note(tx *sql.Tx, user, device, what string) error {
	_, err := tx.Exec(`INSERT INTO audit(at, user_id, device_id, what) VALUES(?,?,?,?)`, a.Now().UnixMilli(), user, device, what)
	return err
}

// cleanName is name without the spaces around it, or ErrBadName.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameRunes ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", ErrBadName
	}
	return name, nil
}

type badUserName struct{ error }

func (badUserName) Unwrap() error { return ErrBadName }

// cleanUserName is cleanName of a new account, or ErrBadUserName. Beyond the rules of cleanName a name has no letter that shows
// nothing, no two spaces together, and no full-width form of a letter that has a plain one: nobody can make an account that
// looks like another's, or like none. An account that is there keeps the name it has.
//
// 보이는 것이 같은지를 nameKey로 견주지 않는 것은, 그 꼴을 바꾸면 이미 있는 계정의 이름이 서로 겹칠 수 있어서다. 넓은 글자도 접기만
// 하고 NFKC로 맞추지 않는다: NFKC는 「ㅋㅋ」을 다른 글자로 바꾼다.
func cleanUserName(name string) (string, error) {
	name, err := cleanName(name)
	if err != nil || strings.ContainsFunc(name, unseen) || !strings.ContainsFunc(name, seen) ||
		strings.Contains(name, "  ") || width.Fold.String(name) != name { // HTML은 이은 공백을 하나로 보인다
		return "", ErrBadUserName
	}
	return name, nil
}

// unseen says whether r shows nothing although unicode.IsPrint takes it for a letter, a mark or a symbol: a filler, or a mark
// that only picks the form of the letter before it.
func unseen(r rune) bool {
	switch r {
	case '\u2800', '\ufffc', '\U0001d159', '\U00016fe4', '\U00013441', '\U00013442': // 빈 점자, 개체 자리, 빈 음표, 거란과 이집트의 빈 글자
		return true
	}
	return unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// seen says whether r shows by itself, unlike a space or a mark on another letter.
func seen(r rune) bool {
	return !unseen(r) && (unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r))
}

// nameKey is what says that two names are of the same account, whatever the case of their letters and whether these are
// whole or in parts (NFC). It composes before it lowers as well: "İ" in parts lowers to other letters than whole.
func nameKey(name string) string {
	return norm.NFC.String(strings.ToLower(norm.NFC.String(strings.TrimSpace(name))))
}

// AddUser makes an account and its personal space. The first account of a server is an admin.
func (a *Accounts) AddUser(name string) (User, error) {
	u, err := a.newUser(name)
	if err != nil {
		return User{}, err
	}
	if err := a.inTx(func(tx *sql.Tx) error {
		some, err := hasUsers(tx)
		if err != nil {
			return err
		}
		if err := a.insertUser(tx, u, ""); err != nil || some {
			return err
		}
		u.Admin = true
		return setAdmin(tx, u.ID, true)
	}); err != nil {
		return User{}, err
	}
	return u, nil
}

const userQuery = `SELECT u.id, u.name, s.id, u.created_at, u.state, u.admin, u.password_hash<>'', (SELECT COUNT(*) FROM devices d WHERE d.user_id=u.id AND d.revoked_at=0)
	FROM users u JOIN spaces s ON s.owner=u.id AND s.kind='` + spacePersonal + `'`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Name, &u.Space, &u.CreatedAt, &u.State, &u.Admin, &u.HasPassword, &u.Devices)
	u.Disabled = u.State == StateStopped
	return u, err
}

// Users are the accounts, oldest first.
func (a *Accounts) Users() ([]User, error) {
	rows, err := a.db.Query(userQuery + ` ORDER BY u.created_at, u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserNamed finds the account by its name, whatever the case of its letters.
func (a *Accounts) UserNamed(name string) (User, error) {
	u, err := scanUser(a.db.QueryRow(userQuery+` WHERE u.name_key=?`, nameKey(name)))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoUser
	}
	return u, err
}

// SetDisabled stops an account, or lets it go on; one that is so already stays as it is. While it is stopped every request of
// it is refused. Its memories and connections stay, and work again when it goes on; its web sessions and the codes nobody used
// end when it stops. ErrWaiting for an account that waits for approval: neither changes that. ErrLastAdmin refuses to stop the
// last admin. It checks no caller.
func (a *Accounts) SetDisabled(user string, disabled bool) error {
	return a.inTx(func(tx *sql.Tx) error { return a.setStopped(tx, user, disabled) })
}

func (a *Accounts) setStopped(tx *sql.Tx, user string, stopped bool) error {
	now, err := stateOf(tx, user)
	switch {
	case err != nil:
		return err
	case now == StateWaiting:
		return ErrWaiting
	case stopped == (now == StateStopped):
		return nil
	case stopped:
		return a.setState(tx, user, StateStopped, auditUserDisabled)
	}
	// 지우다 멈춘 계정이면 기억의 폴더가 다른 이름이다. 그대로 두면 서버가 빈 기억을 새로 만들어 본래 것을 가린다.
	var space string
	if err := tx.QueryRow(`SELECT id FROM spaces WHERE owner=? AND kind=?`, user, spacePersonal).Scan(&space); err != nil {
		return err
	}
	if _, err := putBack(a.home(space)); err != nil {
		return err
	}
	return a.setState(tx, user, StateActive, auditUserEnabled)
}

// stateOf is the state of the account user, or ErrNoUser.
func stateOf(q rowQuerier, user string) (s State, err error) {
	err = q.QueryRow(`SELECT state FROM users WHERE id=?`, user).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoUser
	}
	return s, err
}

// setState puts the account user in the state to, which what tells the audit. Whether it may go there from where it is, the
// caller has looked at in tx. Every change of a state is made here, so that what must end with it ends and the last admin
// stays (ErrLastAdmin).
func (a *Accounts) setState(tx *sql.Tx, user string, to State, what string) error {
	if to != StateActive {
		if err := keepsAdmin(tx, user); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE users SET state=?, state_at=? WHERE id=?`, to, a.Now().UnixMilli(), user); err != nil {
		return err
	}
	if to == StateStopped {
		if err := dropLogins(tx, `?`, user); err != nil {
			return err
		}
	}
	return a.note(tx, user, "", what)
}

// dropOldRequests removes the accounts that have waited for approval for 30 days. Their names are free again.
func (a *Accounts) dropOldRequests() error {
	return a.inTx(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id FROM users WHERE state='waiting' AND state_at<=?`, a.Now().Add(-requestLife).UnixMilli())
		if err != nil {
			return err
		}
		defer rows.Close()
		var old []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			old = append(old, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, user := range old {
			if err := a.dropUser(tx, user); err != nil {
				return err
			}
			if err := a.note(tx, "", "", auditUserExpired); err != nil {
				return err
			}
		}
		return nil
	})
}

// dropLogins ends the web sessions of users, the SQL of a list of ids with its args, and the codes of theirs nobody has used
// yet. A consent code that was used stays: its coming back ends the connection it made (Redeem).
func dropLogins(tx *sql.Tx, users string, args ...any) error {
	for _, from := range []string{`web_sessions WHERE`, `password_codes WHERE used_at=0 AND`, `auth_codes WHERE used_at=0 AND`, `connect_codes WHERE used_at=0 AND`} {
		if _, err := tx.Exec(`DELETE FROM `+from+` user_id IN (`+users+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// liveCodes is how many codes of an account may wait to be used when a computer asks for one more. 코드 하나마다 지워지지
// 않는 감사 줄이 남는데, 연결의 분당 한도만으로는 그 줄이 끝없이 쌓인다. 저장 용량도 디스크 확인도 이 줄에 걸리지 않는다.
const liveCodes = 10

// ErrTooManyCodes refuses a computer one more connect code while liveCodes of its account wait to be used (429).
var ErrTooManyCodes = i18n.Err("server.err.too_many_codes")

// codeAlphabet has no letter that reads as another: 0 is O, 1 is I and L (cleanCode).
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewCode is NewAccessCode of a code that connects with AccessWrite.
func (a *Accounts) NewCode(user string) (string, time.Time, error) {
	return a.NewAccessCode(user, AccessWrite)
}

// NewAccessCode makes a connect code of an account for one device that gets access, good until the time it gives.
func (a *Accounts) NewAccessCode(user string, access Access) (string, time.Time, error) {
	return a.makeCode(user, access, "", nil)
}

// CodeFrom is NewAccessCode asked for by the connection id: only a device that may write now gets one. The code ends
// when that device is made read-only or revoked. ErrTooManyCodes while its account has ten codes that are neither used nor
// past their time, whoever made them: nothing was made then.
func (a *Accounts) CodeFrom(id Identity, access Access) (string, time.Time, error) {
	return a.makeCode(id.User, access, id.Device, func(tx *sql.Tx) error { return mayManage(tx, id) })
}

// mayManage says with nil that id may now make connect codes, end other connections and say its products: a device that writes. It reads
// the connection in tx, beside the change it guards, as it may have been changed since id was read.
func mayManage(tx *sql.Tx, id Identity) error {
	if id.Kind != KindDevice {
		return ErrUnauthorized
	}
	return stillWrites(tx, id)
}

// stillWrites says with nil that the connection id may write now, and not only when its token was checked: ErrReadOnly
// when it was made read only since, ErrUnauthorized when it was ended or its account stopped.
func (a *Accounts) stillWrites(id Identity) error { return stillWrites(a.db, id) }

func stillWrites(q rowQuerier, id Identity) error {
	var now Access
	err := q.QueryRow(`SELECT d.access FROM devices d JOIN users u ON u.id=d.user_id
		WHERE d.id=? AND d.user_id=? AND d.kind=? AND d.revoked_at=0 AND u.state='active'`, id.Device, id.User, id.Kind).Scan(&now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrUnauthorized
	case err != nil:
		return err
	case !id.Access.allows(AccessWrite) || !now.allows(AccessWrite):
		return ErrReadOnly
	}
	return nil
}

// makeCode makes a code of user once allowed, run first in the same transaction, lets it. madeBy is the connection that
// asked, "" for a command of the server, which liveCodes does not stop: the person who runs the server is not the one it
// guards against.
func (a *Accounts) makeCode(user string, access Access, madeBy string, allowed func(tx *sql.Tx) error) (string, time.Time, error) {
	access, err := ParseAccess(string(access))
	if err != nil {
		return "", time.Time{}, err
	}
	code, err := randomCode()
	if err != nil {
		return "", time.Time{}, err
	}
	now := a.Now()
	until := now.Add(codeLife)
	err = a.inTx(func(tx *sql.Tx) error {
		if allowed != nil {
			if err := allowed(tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM connect_codes WHERE expires_at<? OR used_at<>0`, now.UnixMilli()); err != nil {
			return err
		}
		if madeBy != "" { // 위에서 쓴 것과 지난 것을 지웠으니 남은 줄이 살아 있는 코드다
			var live int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM connect_codes WHERE user_id=?`, user).Scan(&live); err != nil {
				return err
			}
			if live >= liveCodes {
				return ErrTooManyCodes
			}
		}
		res, err := tx.Exec(`INSERT INTO connect_codes(code_hash, user_id, expires_at, access, made_by) SELECT ?, id, ?, ?, ? FROM users WHERE id=? AND state='active'`,
			hashOf(code), until.UnixMilli(), access, madeBy, user)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNoUser)
		}
		return a.note(tx, user, madeBy, auditCodeMade)
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return shownCode(code), until, nil
}

// randomCode is a new code a person can type, and shownCode how it is shown. cleanCode undoes shownCode.
func randomCode() (string, error) {
	b := make([]byte, codeLength)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)] // 256은 32의 배수라 치우치지 않는다
	}
	return string(b), nil
}

func shownCode(code string) string { return code[:codeLength/2] + "-" + code[codeLength/2:] }

// cleanCode is a code as a person typed it, in the form it was made.
func cleanCode(code string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(strings.TrimSpace(code)))
}

// randomToken is a new token whose first letters, prefix, say what it is for.
func randomToken(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Connect trades a connect code for a new device of its account, with the access of the code. The token is given here only.
func (a *Accounts) Connect(code, name string) (token string, d Device, err error) {
	return a.ConnectAgain(code, name, "")
}

// ConnectAgain is Connect of a computer that was the connection was before it disconnected, "" when it was none: it goes on
// with that one when it may (follow), as the memories of its folders go by it.
func (a *Accounts) ConnectAgain(code, name, was string) (token string, d Device, err error) {
	if name, err = cleanName(name); err != nil {
		return "", Device{}, err
	}
	if token, err = randomToken(tokenPrefix); err != nil {
		return "", Device{}, err
	}
	now := a.Now().UnixMilli()
	d = Device{ID: memory.NewID("d-"), Name: name, Kind: KindDevice, CreatedAt: now, UsedAt: now}
	err = a.inTx(func(tx *sql.Tx) error {
		var user string
		err := tx.QueryRow(`UPDATE connect_codes SET used_at=? WHERE code_hash=? AND used_at=0 AND expires_at>?
			AND user_id IN (SELECT id FROM users WHERE state='active') RETURNING user_id, access`, now, hashOf(cleanCode(code)), now).Scan(&user, &d.Access)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBadCode
		}
		if err != nil {
			return err
		}
		before, err := follow(tx, user, was)
		if err != nil {
			return err
		}
		if there, err := isDevice(tx, before); err != nil {
			return err
		} else if there {
			got, err := a.connectComputer(tx, user, Grant{Name: name, Access: d.Access, Connection: before})
			token, d = got.Access, got.Device
			return err
		}
		if before != "" {
			d.ID = before
			if err := dropCodesOf(tx, before); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at, kind, access) VALUES(?,?,?,?,?,?,?,?)`,
			d.ID, user, name, hashOf(token), now, now, d.Kind, d.Access); err != nil {
			return err
		}
		return a.note(tx, user, d.ID, auditDeviceAdded)
	})
	if err != nil {
		return "", Device{}, err
	}
	return token, d, nil
}

// Authenticate is who holds token, or ErrUnauthorized.
func (a *Accounts) Authenticate(token string) (Identity, error) {
	if !strings.HasPrefix(token, tokenPrefix) {
		return Identity{}, ErrUnauthorized
	}
	var id Identity
	var used int64
	err := a.db.QueryRow(`SELECT u.id, s.id, d.id, d.kind, d.access, d.used_at FROM devices d JOIN users u ON u.id=d.user_id
		JOIN spaces s ON s.owner=u.id AND s.kind='`+spacePersonal+`' WHERE d.token_hash=? AND d.revoked_at=0 AND u.state='active'`,
		hashOf(token)).Scan(&id.User, &id.Space, &id.Device, &id.Kind, &id.Access, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrUnauthorized
	}
	if err != nil {
		return Identity{}, err
	}
	a.touch(id.Device, used)
	return id, nil
}

// touch writes down that device was used now, when used, the last time that was written, is long enough ago.
func (a *Accounts) touch(device string, used int64) {
	if now := a.Now().UnixMilli(); now-used >= usedAtMinimum.Milliseconds() {
		_, _ = a.db.Exec(`UPDATE devices SET used_at=? WHERE id=?`, now, device) // 알림용이다: 적지 못해도 요청은 된다
	}
}

// Devices are the connections of an account, the revoked ones with them, oldest first.
func (a *Accounts) Devices(user string) ([]Device, error) {
	rows, err := a.db.Query(`SELECT id, name, kind, access, created_at, used_at, revoked_at FROM devices WHERE user_id=? ORDER BY created_at, id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.Kind, &d.Access, &d.CreatedAt, &d.UsedAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ConnectionNames are the names of the connections of id's account, for the connection id: none when it may only read, as it
// may not list them (cloudapi.PathDevices). The revoked ones are left out.
func (a *Accounts) ConnectionNames(id Identity) (memory.ConnectionNames, error) {
	if !id.Access.allows(AccessWrite) {
		return memory.ConnectionNames{}, nil
	}
	all, err := a.Devices(id.User)
	if err != nil {
		return memory.ConnectionNames{}, err
	}
	names := map[string]string{}
	for _, d := range all {
		if d.RevokedAt == 0 {
			names[d.ID] = d.Name
		}
	}
	return memory.NewConnectionNames(names), nil
}

// SetAccess changes what a connection of the account may do, from its next request on. The connect codes a connection
// made end when it becomes read-only. A connection of another account, or one already revoked, is ErrNoDevice.
func (a *Accounts) SetAccess(user, device string, access Access) error {
	access, err := ParseAccess(string(access))
	if err != nil {
		return err
	}
	return a.inTx(func(tx *sql.Tx) error { return a.setAccess(tx, user, device, access) })
}

func (a *Accounts) setAccess(tx *sql.Tx, user, device string, access Access) error {
	res, err := tx.Exec(`UPDATE devices SET access=? WHERE id=? AND user_id=? AND revoked_at=0`, access, device, user)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrNoDevice)
	}
	if !access.allows(AccessWrite) {
		if err := dropCodesOf(tx, device); err != nil {
			return err
		}
	}
	return a.note(tx, user, device, auditDeviceAccess)
}

// dropCodesOf deletes the codes nobody used yet that would undo what is done to device: the connect codes it made, and those
// of a consent that would give it a new token and access (auth_codes).
func dropCodesOf(tx *sql.Tx, device string) error {
	if _, err := tx.Exec(`DELETE FROM connect_codes WHERE made_by=? AND used_at=0`, device); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM auth_codes WHERE device_id=? AND used_at=0`, device)
	return err
}

// Revoke ends a connection of the account: its token no longer works, nor do the connect codes it made, and what it said of
// its products is gone. A connection of another account is ErrNoDevice.
func (a *Accounts) Revoke(user, device string) error {
	return a.inTx(func(tx *sql.Tx) error { return a.revoke(tx, user, device) })
}

// RevokeFrom is Revoke asked for by the connection id. Every connection may end itself; another one of the account only
// a device that may write now.
func (a *Accounts) RevokeFrom(id Identity, device string) error {
	return a.inTx(func(tx *sql.Tx) error {
		if device != id.Device {
			if err := mayManage(tx, id); err != nil {
				return err
			}
		}
		return a.revoke(tx, id.User, device)
	})
}

func (a *Accounts) revoke(tx *sql.Tx, user, device string) error {
	res, err := tx.Exec(`UPDATE devices SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at=0`, a.Now().UnixMilli(), device, user)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrNoDevice)
	}
	if err := dropCodesOf(tx, device); err != nil {
		return err
	}
	if err := dropProducts(tx, device); err != nil {
		return err
	}
	return a.note(tx, user, device, auditDeviceRevoked)
}

// revokeAll ends every connection of user, and the connect codes with which a new one could still be made.
func (a *Accounts) revokeAll(tx *sql.Tx, user string) error {
	rows, err := tx.Query(`SELECT id FROM devices WHERE user_id=? AND revoked_at=0`, user)
	if err != nil {
		return err
	}
	defer rows.Close()
	var devices []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		devices = append(devices, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range devices {
		if err := a.revoke(tx, user, id); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM connect_codes WHERE user_id=?`, user)
	return err
}
