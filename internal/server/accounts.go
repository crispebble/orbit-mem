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
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 계정 DB(server.db): 계정, 공간, 기기, 연결 코드, 계정과 기기의 변경 기록. 기억의 글은 두지 않는다.
//
// 지키는 것:
//   - 토큰과 연결 코드는 만든 순간 한 번만 보이고 해시만 남는다. 토큰은 무작위 32바이트라 소금이나 느린 해시가 필요 없다.
//   - 코드는 10분 동안 한 번만 쓴다. 쓰기와 기기 만들기가 한 트랜잭션이라 같은 코드로 기기 둘이 생기지 않는다.
//   - 누구인지는 토큰만 정한다(Authenticate). 멈춘 계정, 끊은 기기, 틀린 토큰은 까닭을 가리지 않고 같은 오류다.

const accountsSchema = `
CREATE TABLE IF NOT EXISTS users (id TEXT PRIMARY KEY, name TEXT NOT NULL, name_key TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL, disabled_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS spaces (id TEXT PRIMARY KEY, owner TEXT NOT NULL REFERENCES users(id), kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS spaces_personal ON spaces(owner) WHERE kind='personal';
CREATE TABLE IF NOT EXISTS devices (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), name TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS devices_user ON devices(user_id);
CREATE TABLE IF NOT EXISTS connect_codes (code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id),
  expires_at INTEGER NOT NULL, used_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS audit (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, user_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '', what TEXT NOT NULL);
`

// accountsVersion is the schema version of server.db (user_version).
const accountsVersion = 1

const spacePersonal = "personal"

const (
	codeLife      = 10 * time.Minute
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
	auditCodeMade      = "code.made"
	auditDeviceAdded   = "device.added"
	auditDeviceRevoked = "device.revoked"
)

// Errors of Accounts.
var (
	ErrUnauthorized  = i18n.Err("server.err.unauthorized")
	ErrBadCode       = i18n.Err("server.err.bad_code")
	ErrBadName       = i18n.Err("server.err.bad_name")
	ErrUserExists    = i18n.Err("server.err.user_exists")
	ErrNoUser        = i18n.Err("server.err.no_user")
	ErrNoDevice      = i18n.Err("server.err.no_device")
	ErrNewerAccounts = i18n.Err("server.err.newer_accounts")
)

// Accounts is server.db.
type Accounts struct {
	db  *sql.DB
	Now func() time.Time
}

// User is a person with an account.
type User struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Space     string `json:"space"`
	CreatedAt int64  `json:"createdAt"`
	Disabled  bool   `json:"disabled"`
	Devices   int    `json:"devices"` // 끊지 않은 기기
}

// Device is a computer connected to an account.
type Device struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
	UsedAt    int64  `json:"usedAt"`
	RevokedAt int64  `json:"revokedAt,omitempty"`
}

// Identity is who a request comes from: all that decides which memories it reaches.
type Identity struct {
	User   string
	Space  string
	Device string
}

// OpenAccounts opens server.db in the data folder dir, making both when they are not there.
func OpenAccounts(dir string) (*Accounts, error) {
	db, err := sqlitedb.Open(filepath.Join(dir, "server.db"), 5*time.Second, "foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	a := &Accounts{db: db, Now: time.Now}
	if err := a.inTx(func(tx *sql.Tx) error {
		var v int
		if err := tx.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
			return err
		}
		if v > accountsVersion {
			return ErrNewerAccounts
		}
		_, err := tx.Exec(accountsSchema + `PRAGMA user_version=1;`)
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return a, nil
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

// AddUser makes an account and its personal space.
func (a *Accounts) AddUser(name string) (User, error) {
	name, err := cleanName(name)
	if err != nil {
		return User{}, err
	}
	u := User{ID: memory.NewID("u-"), Name: name, Space: memory.NewID("s-"), CreatedAt: a.Now().UnixMilli()}
	return u, a.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO users(id, name, name_key, created_at) VALUES(?,?,?,?) ON CONFLICT(name_key) DO NOTHING`,
			u.ID, name, strings.ToLower(name), u.CreatedAt)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrUserExists)
		}
		if _, err := tx.Exec(`INSERT INTO spaces(id, owner, kind, created_at) VALUES(?,?,?,?)`, u.Space, u.ID, spacePersonal, u.CreatedAt); err != nil {
			return err
		}
		return a.note(tx, u.ID, "", auditUserAdded)
	})
}

const userQuery = `SELECT u.id, u.name, s.id, u.created_at, u.disabled_at<>0, (SELECT COUNT(*) FROM devices d WHERE d.user_id=u.id AND d.revoked_at=0)
	FROM users u JOIN spaces s ON s.owner=u.id AND s.kind='` + spacePersonal + `'`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Name, &u.Space, &u.CreatedAt, &u.Disabled, &u.Devices)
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
	u, err := scanUser(a.db.QueryRow(userQuery+` WHERE u.name_key=?`, strings.ToLower(strings.TrimSpace(name))))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoUser
	}
	return u, err
}

// SetDisabled stops an account, or lets it go on. Its devices and memories stay; while it is stopped every request of
// them is refused.
func (a *Accounts) SetDisabled(user string, disabled bool) error {
	at, what := int64(0), auditUserEnabled
	if disabled {
		at, what = a.Now().UnixMilli(), auditUserDisabled
	}
	return a.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET disabled_at=? WHERE id=?`, at, user)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNoUser)
		}
		return a.note(tx, user, "", what)
	})
}

// codeAlphabet has no letter that reads as another: 0 is O, 1 is I and L (cleanCode).
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewCode makes a connect code of an account for one device, good until the time it gives.
func (a *Accounts) NewCode(user string) (string, time.Time, error) {
	b := make([]byte, codeLength)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)] // 256은 32의 배수라 치우치지 않는다
	}
	code, now := string(b), a.Now()
	until := now.Add(codeLife)
	err := a.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM connect_codes WHERE expires_at<? OR used_at<>0`, now.UnixMilli()); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO connect_codes(code_hash, user_id, expires_at) SELECT ?, id, ? FROM users WHERE id=? AND disabled_at=0`,
			hashOf(code), until.UnixMilli(), user)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNoUser)
		}
		return a.note(tx, user, "", auditCodeMade)
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code[:codeLength/2] + "-" + code[codeLength/2:], until, nil
}

// cleanCode is a code as a person typed it, in the form it was made.
func cleanCode(code string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(strings.TrimSpace(code)))
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Connect trades a connect code for a new device of its account. The token is given here only.
func (a *Accounts) Connect(code, name string) (token string, d Device, err error) {
	if name, err = cleanName(name); err != nil {
		return "", Device{}, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", Device{}, err
	}
	token = tokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	now := a.Now().UnixMilli()
	d = Device{ID: memory.NewID("d-"), Name: name, CreatedAt: now, UsedAt: now}
	err = a.inTx(func(tx *sql.Tx) error {
		var user string
		err := tx.QueryRow(`UPDATE connect_codes SET used_at=? WHERE code_hash=? AND used_at=0 AND expires_at>?
			AND user_id IN (SELECT id FROM users WHERE disabled_at=0) RETURNING user_id`, now, hashOf(cleanCode(code)), now).Scan(&user)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBadCode
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at) VALUES(?,?,?,?,?,?)`,
			d.ID, user, name, hashOf(token), now, now); err != nil {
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
	err := a.db.QueryRow(`SELECT u.id, s.id, d.id, d.used_at FROM devices d JOIN users u ON u.id=d.user_id
		JOIN spaces s ON s.owner=u.id AND s.kind='`+spacePersonal+`' WHERE d.token_hash=? AND d.revoked_at=0 AND u.disabled_at=0`,
		hashOf(token)).Scan(&id.User, &id.Space, &id.Device, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrUnauthorized
	}
	if err != nil {
		return Identity{}, err
	}
	if now := a.Now().UnixMilli(); now-used >= usedAtMinimum.Milliseconds() {
		_, _ = a.db.Exec(`UPDATE devices SET used_at=? WHERE id=?`, now, id.Device) // 알림용이다: 적지 못해도 요청은 된다
	}
	return id, nil
}

// Devices are the devices of an account, the revoked ones with them, oldest first.
func (a *Accounts) Devices(user string) ([]Device, error) {
	rows, err := a.db.Query(`SELECT id, name, created_at, used_at, revoked_at FROM devices WHERE user_id=? ORDER BY created_at, id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.UsedAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Revoke ends a device of the account: its token no longer works. A device of another account is ErrNoDevice.
func (a *Accounts) Revoke(user, device string) error {
	return a.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE devices SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at=0`, a.Now().UnixMilli(), device, user)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNoDevice)
		}
		return a.note(tx, user, device, auditDeviceRevoked)
	})
}
