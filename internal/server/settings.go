package server

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 서버의 설정: server.db의 settings 표. 명령과 웹이 이 파일의 같은 함수로 읽고 고친다.
//
// 지키는 것:
//   - 요청마다 읽는다. 따로 기억해 두지 않으므로, 다른 프로세스(명령)가 고친 것도 다음 요청부터 따른다.
//   - 고치기는 읽기부터 쓰기까지 트랜잭션 하나이고 달라진 칸만 적는다. 웹이 용량을, 명령이 가입 방식을 함께 고쳐도 서로 덮지 않는다.
//   - 없는 키는 처음 값이고, 읽을 수 없는 값은 오류다. 처음 값으로 읽으면 막아 둔 가입이나 용량이 조용히 달라진다.

// Signup is how new people get an account.
type Signup string

// The ways to sign up. SignupClosed is the one of a server nobody has set.
const (
	SignupOpen    Signup = "open"    // 바로 가입
	SignupRequest Signup = "request" // 관리자가 승인한다
	SignupClosed  Signup = "closed"  // 관리자가 계정을 만든다
)

// ParseSignup is the way to sign up called name, or ErrBadSignup.
func ParseSignup(name string) (Signup, error) {
	switch s := Signup(name); s {
	case SignupOpen, SignupRequest, SignupClosed:
		return s, nil
	}
	return "", ErrBadSignup
}

const (
	defaultMaxAccounts = 50
	defaultMaxBytes    = 200 << 20

	leastAccounts, mostAccounts = 1, 10_000
	leastBytes, mostBytes       = 10 << 20, 100_000 << 20
)

// Errors of the settings.
var (
	ErrBadSignup = i18n.Err("server.err.bad_signup")
	// ErrBadLimit refuses a number of accounts or an amount of storage out of its range.
	ErrBadLimit = i18n.Err("server.err.bad_limit")
)

// Settings are what the admin and the start of the server set, for all accounts.
type Settings struct {
	Address     string // 마지막으로 켤 때 쓴 공개 주소. 없으면 ""
	AddressFrom string // given(사람이 준 것), found(찾은 것), none(주소 없이 돈다). 아직 정하지 않았으면 ""
	Signup      Signup
	MaxAccounts int   // 쓰는 계정이 이 수가 되면 가입을 받지 않는다. 관리자가 만든 것도 세고, 관리자는 막지 않는다
	MaxBytes    int64 // 관리자가 아닌 계정마다 쓸 수 있는 크기
}

// The keys of the settings table.
const (
	keyAddress     = "address"
	keyAddressFrom = "address_from"
	keySignup      = "signup"
	keyMaxAccounts = "max_accounts"
	keyMaxBytes    = "max_bytes"
)

// Settings are the settings as they are now.
func (a *Accounts) Settings() (Settings, error) { return readSettings(a.db) }

// LimitOf is how many bytes the memories of the account user may take: 0, no limit, for an admin. ErrNoUser
// for an account that is not there; the 0 that comes with an error says nothing.
func (a *Accounts) LimitOf(user string) (int64, error) {
	s, err := a.Settings()
	if err != nil {
		return 0, err
	}
	var admin bool
	err = a.db.QueryRow(`SELECT admin FROM users WHERE id=?`, user).Scan(&admin)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrNoUser
	case err != nil:
		return 0, err
	case admin:
		return 0, nil
	}
	return s.MaxBytes, nil
}

func readSettings(q interface {
	Query(query string, args ...any) (*sql.Rows, error)
}) (Settings, error) {
	s := Settings{Signup: SignupClosed, MaxAccounts: defaultMaxAccounts, MaxBytes: defaultMaxBytes}
	rows, err := q.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Settings{}, err
		}
		var err error
		switch key {
		case keyAddress:
			s.Address = value
		case keyAddressFrom:
			s.AddressFrom, err = value, checkAddressFrom(value)
		case keySignup:
			s.Signup, err = ParseSignup(value)
		case keyMaxAccounts:
			s.MaxAccounts, err = strconv.Atoi(value)
			if s.MaxAccounts < 1 {
				err = ErrBadLimit
			}
		case keyMaxBytes:
			s.MaxBytes, err = strconv.ParseInt(value, 10, 64)
			if s.MaxBytes < 1 { // 0은 LimitOf의 「제한 없음」이다
				err = ErrBadLimit
			}
		}
		if err != nil {
			return Settings{}, fmt.Errorf("server.db: setting %s: %w", key, err)
		}
	}
	return s, rows.Err()
}

func checkAddressFrom(from string) error {
	switch from {
	case "", "given", "found", "none":
		return nil
	}
	return fmt.Errorf("unknown source of the address %q", from)
}

// SaveSettings has change edit the settings as they are now, and keeps them. ErrBadSignup or ErrBadLimit when a value it
// changed cannot be one: nothing was changed then. change must not use the Accounts: its one connection is held. It checks no
// caller.
func (a *Accounts) SaveSettings(change func(*Settings)) error {
	return a.inTx(func(tx *sql.Tx) error { return saveSettings(tx, change) })
}

func saveSettings(tx *sql.Tx, change func(*Settings)) error {
	old, err := readSettings(tx)
	if err != nil {
		return err
	}
	now := old
	change(&now)
	if _, err := ParseSignup(string(now.Signup)); err != nil {
		return err
	}
	if err := checkAddressFrom(now.AddressFrom); err != nil {
		return err
	}
	// 바꾼 값만 본다: 올리면서 큰 계정에 맞춰 둔 용량은 범위를 넘을 수 있고, 그대로 둔 채 다른 것을 고칠 수 있어야 한다
	if now.MaxAccounts != old.MaxAccounts && (now.MaxAccounts < leastAccounts || now.MaxAccounts > mostAccounts) ||
		now.MaxBytes != old.MaxBytes && (now.MaxBytes < leastBytes || now.MaxBytes > mostBytes) {
		return ErrBadLimit
	}
	before, after := old.values(), now.values()
	for key, value := range after {
		if value == before[key] {
			continue
		}
		if err := putSetting(tx, key, value); err != nil {
			return err
		}
	}
	return nil
}

// values are s as the table keeps them.
func (s Settings) values() map[string]string {
	return map[string]string{keyAddress: s.Address, keyAddressFrom: s.AddressFrom, keySignup: string(s.Signup),
		keyMaxAccounts: strconv.Itoa(s.MaxAccounts), keyMaxBytes: strconv.FormatInt(s.MaxBytes, 10)}
}

func putSetting(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO settings(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// upgradeSettings writes down what was true of a server of an older version, whose biggest space uses largest bytes: nobody
// could sign up, and one with accounts ran without the pages unless it is told an address. The storage has room for the
// biggest space, so that the upgrade itself stops no saving.
func upgradeSettings(tx *sql.Tx, largest int64) error {
	if err := putSetting(tx, keySignup, string(SignupClosed)); err != nil {
		return err
	}
	if accounts, err := hasUsers(tx); err != nil {
		return err
	} else if accounts { // 이 표시가 없으면 켜기 전에 user add를 한 새 서버와 가릴 수 없다
		if err := putSetting(tx, keyAddressFrom, "none"); err != nil {
			return err
		}
	}
	if largest > defaultMaxBytes {
		return putSetting(tx, keyMaxBytes, strconv.FormatInt(2*largest, 10))
	}
	return nil
}
