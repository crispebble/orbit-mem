package server

import (
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 관리자: 첫 관리자 만들기, 관리자가 웹에서 하는 일, 관리자 표시, 계정 지우기.
//
// 지키는 것:
//   - 관리자가 웹에서 하는 메서드는 웹 로그인의 토큰을 받고, 첫 줄에서 adminOf로 그 트랜잭션의 로그인, 상태, 관리자 표시를 읽는다.
//     화면을 연 뒤나 비밀번호를 재는 동안 표시를 뺐으면 아무것도 바꾸지 않는다.
//   - 관리자 표시는 setAdmin만 적고, FirstAdmin, AddUser(계정이 하나도 없을 때), SetAdmin만 그것을 부른다. 올리기는 따로 정한다
//     (upgrade). 웹에서는 첫 설정의 화면이 부르는 FirstAdmin만 관리자를 만든다: 가입이나 관리자 화면으로는 되지 않는다.
//   - 활성 관리자가 있던 서버에서 그 수가 0이 되지 않는다. 멈추기, 표시 빼기, 지우기가 모두 keepsAdmin을 지난다. 처음부터 관리자가
//     없는 옛 서버에서는 막지 않는다.
//   - 첫 관리자는 하나다: 계정이 없는지와 시간을, 만드는 쓰기 트랜잭션 안에서 다시 본다. 쓰기 트랜잭션은 시작할 때 잠금을 잡으므로
//     다른 프로세스의 명령과 겹쳐도 한 줄만 관리자가 된다.
//
// 계정 지우기는 DB와 폴더 둘을 바꾸므로 한 번에 되지 않는다. 폴더의 이름을 .gone-<공간>으로 바꾸고, 줄을 지워 커밋하고, 그 폴더를
// 지운다. 줄을 지우는 트랜잭션이 audit에 user.deleted와 공간의 id를 남기므로 어디서 멈춰도 가릴 수 있다(TidyGone): 계정의 줄이
// 있으면 이름을 되돌리고, 그 기록이 있으면 마저 지우고, 둘 다 없으면 건드리지 않는다.

// Errors of what an admin does. Nothing was changed when one is given.
var (
	// ErrNotAdmin is a good web session of an account that is not an admin.
	ErrNotAdmin = i18n.Err("server.err.not_admin")
	// ErrLastAdmin refuses a change that leaves a server without an admin that runs.
	ErrLastAdmin = i18n.Err("server.err.last_admin")
	// ErrSelf refuses to stop the account one is logged in with.
	ErrSelf = i18n.Err("server.err.self")
	// ErrStopped is an account that is stopped, where one that runs is needed.
	ErrStopped = i18n.Err("server.err.stopped")
	// ErrNotStopped refuses to delete an account that is not stopped.
	ErrNotStopped = i18n.Err("server.err.not_stopped")
	// ErrNotWaiting is a request to sign up that somebody approved already.
	ErrNotWaiting = i18n.Err("server.err.not_waiting")
	// ErrAdminLink refuses a password link of an admin.
	ErrAdminLink = i18n.Err("server.err.admin_link")
	// ErrSetupDone refuses a first admin when there is an account.
	ErrSetupDone = i18n.Err("server.err.setup_done")
	// ErrSetupClosed refuses a first admin after its time.
	ErrSetupClosed = i18n.Err("server.err.setup_closed")
)

// FirstAdmin is what the person who sets up a new server fills in.
type FirstAdmin struct {
	Name, Password string
	Signup         Signup
}

// FirstAdmin makes the first account of a server, an admin, and sets how others sign up, in one transaction. The account
// is good for StartSession. ErrSetupDone when there is an account by now, ErrSetupClosed when it is until or later, both also
// when that came while the password was hashed.
//
// It does not check the caller: only that there is no account and that it is in time. Call it only after the code of the first
// setup was compared, in constant time, with the one the caller sent.
func (a *Accounts) FirstAdmin(in FirstAdmin, until time.Time) (User, error) {
	u, err := a.newUser(in.Name)
	if err != nil {
		return User{}, err
	}
	signup, err := ParseSignup(string(in.Signup))
	if err != nil {
		return User{}, err
	}
	password, err := newPassword(u.Name, in.Password)
	if err != nil {
		return User{}, err
	}
	open := func(q rowQuerier) error {
		some, err := hasUsers(q)
		switch {
		case err != nil:
			return err
		case some:
			return ErrSetupDone
		case !a.Now().Before(until):
			return ErrSetupClosed
		}
		return nil
	}
	hash, err := a.newHash(password, func() error { return open(a.db) })
	if err != nil {
		return User{}, err
	}
	if err := a.inTx(func(tx *sql.Tx) error {
		if err := open(tx); err != nil {
			return err
		}
		if err := a.insertUser(tx, u, hash); err != nil {
			return err
		}
		if err := setAdmin(tx, u.ID, true); err != nil {
			return err
		}
		return saveSettings(tx, func(s *Settings) { s.Signup = signup })
	}); err != nil {
		return User{}, err
	}
	u.Admin, u.HasPassword, u.checked = true, true, hashOf(hash)
	return u, nil
}

func hasUsers(q rowQuerier) (some bool, err error) {
	err = q.QueryRow(`SELECT EXISTS (SELECT 1 FROM users)`).Scan(&some)
	return some, err
}

// adminOf is the account of the web session token when it is an admin now. ErrNoSession or ErrNotAdmin.
func (a *Accounts) adminOf(q rowQuerier, token string) (User, error) {
	u, err := a.sessionUser(q, token)
	if err != nil {
		return User{}, err
	}
	if !u.Admin {
		return User{}, ErrNotAdmin
	}
	return u, nil
}

// Approve lets in the account user that asked to sign up; what it said with the request is forgotten. It is asked for in the
// session of an admin, token (StartSession), as are all the methods below that take one: ErrNoSession and ErrNotAdmin say
// that it is not one, also when that changed meanwhile. The number of accounts is not looked at. ErrNotWaiting.
func (a *Accounts) Approve(token, user string) error {
	return a.inTx(func(tx *sql.Tx) error {
		if _, err := a.adminOf(tx, token); err != nil {
			return err
		}
		if state, err := stateOf(tx, user); err != nil {
			return err
		} else if state != StateWaiting {
			return ErrNotWaiting
		}
		if _, err := tx.Exec(`UPDATE users SET note='', signup_from='' WHERE id=?`, user); err != nil {
			return err
		}
		return a.setState(tx, user, StateActive, auditUserApproved)
	})
}

// Deny removes those of users that still wait for approval, and gives how many. Their names are free again.
func (a *Accounts) Deny(token string, users []string) (denied int, err error) {
	err = a.inTx(func(tx *sql.Tx) error {
		if _, err := a.adminOf(tx, token); err != nil {
			return err
		}
		for _, user := range users {
			state, err := stateOf(tx, user)
			if errors.Is(err, ErrNoUser) || err == nil && state != StateWaiting {
				continue // 그사이 승인했거나 이미 거절한 것
			}
			if err != nil {
				return err
			}
			if err := errors.Join(a.dropUser(tx, user), a.note(tx, "", "", auditUserDenied)); err != nil {
				return err
			}
			denied++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return denied, nil
}

// Invite makes an account called name and the code of its password link, as NewPasswordCode does. The number of accounts is
// not looked at.
func (a *Accounts) Invite(token, name string) (u User, code string, until time.Time, err error) {
	u, err = a.newUser(name)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	err = a.inTx(func(tx *sql.Tx) error {
		if _, err := a.adminOf(tx, token); err != nil {
			return err
		}
		if err := a.insertUser(tx, u, ""); err != nil {
			return err
		}
		code, until, err = a.passwordCode(tx, u.ID)
		return err
	})
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	return u, code, until, nil
}

// LinkFor makes the code of a password link of the account user, as NewPasswordCode does. Whoever has it can come in as that
// account, so it takes the password of the admin once more, which counts and refuses as Login does (ErrBadLogin, ErrTooMany,
// ErrBusy), and address is the same. ErrAdminLink for an admin, ErrWaiting or ErrStopped for an account that does not run.
func (a *Accounts) LinkFor(token, user, password, address string) (code string, until time.Time, err error) {
	admin, err := a.mayLink(a.db, token, user)
	if err != nil {
		return "", time.Time{}, err
	}
	got, err := a.checkPassword(nameKey(admin.Name), password, address)
	if err != nil {
		return "", time.Time{}, err
	}
	return a.linkFor(token, user, got.checked)
}

// linkFor is the change of LinkFor. checked is the password that was checked for it (User.checked).
func (a *Accounts) linkFor(token, user, checked string) (code string, until time.Time, err error) {
	err = a.inTx(func(tx *sql.Tx) error {
		admin, err := a.mayLink(tx, token, user)
		if err != nil {
			return err
		}
		if err := stillChecked(tx, admin.ID, checked); err != nil {
			return err
		}
		code, until, err = a.passwordCode(tx, user)
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, until, nil
}

// mayLink is the admin of the session token when it may make a password link of the account user, with the errors of LinkFor.
func (a *Accounts) mayLink(q rowQuerier, token, user string) (User, error) {
	admin, err := a.adminOf(q, token)
	if err != nil {
		return User{}, err
	}
	if err := active(q, user); err != nil {
		return User{}, err
	}
	var target bool
	if err := q.QueryRow(`SELECT admin FROM users WHERE id=?`, user).Scan(&target); err != nil {
		return User{}, err
	}
	if target {
		return User{}, ErrAdminLink
	}
	return admin, nil
}

// Stop is SetDisabled(user, true). ErrSelf for the account of the session, ErrLastAdmin.
func (a *Accounts) Stop(token, user string) error { return a.stop(token, user, true) }

// Resume is SetDisabled(user, false).
func (a *Accounts) Resume(token, user string) error { return a.stop(token, user, false) }

func (a *Accounts) stop(token, user string, stopped bool) error {
	return a.inTx(func(tx *sql.Tx) error {
		admin, err := a.adminOf(tx, token)
		if err != nil {
			return err
		}
		if admin.ID == user {
			return ErrSelf
		}
		return a.setStopped(tx, user, stopped)
	})
}

// ChangeSettings is SaveSettings.
func (a *Accounts) ChangeSettings(token string, change func(*Settings)) error {
	return a.inTx(func(tx *sql.Tx) error {
		if _, err := a.adminOf(tx, token); err != nil {
			return err
		}
		return saveSettings(tx, change)
	})
}

// SetAdmin makes the account user an admin, or takes that from it. Only an account that runs becomes one: ErrWaiting or
// ErrStopped. A password code made for it before ends then: who made it must not come in as an admin. ErrLastAdmin. It checks
// no caller.
func (a *Accounts) SetAdmin(user string, on bool) error {
	return a.inTx(func(tx *sql.Tx) error {
		var now bool
		err := tx.QueryRow(`SELECT admin FROM users WHERE id=?`, user).Scan(&now)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoUser
		}
		if err != nil || now == on {
			return err
		}
		what := auditAdminOff
		if on {
			if err := active(tx, user); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM password_codes WHERE user_id=?`, user); err != nil {
				return err
			}
			what = auditAdminOn
		} else if err := keepsAdmin(tx, user); err != nil {
			return err
		}
		if err := setAdmin(tx, user, on); err != nil {
			return err
		}
		return a.note(tx, user, "", what)
	})
}

func setAdmin(tx *sql.Tx, user string, on bool) error {
	_, err := tx.Exec(`UPDATE users SET admin=? WHERE id=?`, on, user)
	return err
}

// keepsAdmin says with nil that an admin that runs is left without user, or that user is not one: a server that has none may
// go on without.
func keepsAdmin(q rowQuerier, user string) error {
	var last bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM users WHERE id=? AND admin=1 AND state='active')
		AND NOT EXISTS (SELECT 1 FROM users WHERE id<>? AND admin=1 AND state='active')`, user, user).Scan(&last)
	if err == nil && last {
		return ErrLastAdmin
	}
	return err
}

// LacksAdmin says whether there are accounts and none that runs is an admin: a server of an older version that had several.
func (a *Accounts) LacksAdmin() (lacks bool, err error) {
	err = a.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM users) AND NOT EXISTS (SELECT 1 FROM users WHERE admin=1 AND state='active')`).Scan(&lacks)
	return lacks, err
}

// active says with nil that the account user runs: ErrNoUser, ErrWaiting or ErrStopped.
func active(q rowQuerier, user string) error {
	state, err := stateOf(q, user)
	switch {
	case err != nil:
		return err
	case state == StateWaiting:
		return ErrWaiting
	case state == StateStopped:
		return ErrStopped
	}
	return nil
}

const gonePrefix = ".gone-"

// home is the folder of the memories of space, and gone what it is called while its account is deleted.
func (a *Accounts) home(space string) (home, gone string) {
	spaces := filepath.Join(a.dir, "spaces")
	return filepath.Join(spaces, space), filepath.Join(spaces, gonePrefix+space)
}

// DeleteUser removes a stopped account for good, with its connections and the folder of its memories and their copies; the
// copies of server.db keep its name. ErrNotStopped, also when it went on meanwhile. It waits for a copy that is being made.
// Two folders that TidyGone kept are not removed, nor is the account: the error names them. When the account is gone and the
// folder could not be removed, the error says so, and TidyGone removes it later. It checks no caller.
func (a *Accounts) DeleteUser(user string) error {
	if _, err := a.TidyGone(); err != nil {
		return err
	}
	u, err := scanUser(a.db.QueryRow(userQuery+` WHERE u.id=?`, user))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoUser
	}
	if err != nil {
		return err
	}
	if u.State != StateStopped {
		return ErrNotStopped
	}
	home, gone := a.home(u.Space)
	unlock := func() {}
	if _, err := os.Stat(home); err == nil {
		release, ok, err := backup.Lock(filepath.Join(home, "backups"), backupWait)
		if err != nil {
			return err
		}
		if !ok {
			return i18n.Errorf("server.err.backup_busy")
		}
		unlock = sync.OnceFunc(release)
	}
	defer unlock()
	if err := a.inTx(func(tx *sql.Tx) error {
		if state, err := stateOf(tx, user); err != nil {
			return err
		} else if state != StateStopped {
			return ErrNotStopped
		}
		if err := keepsAdmin(tx, user); err != nil {
			return err
		}
		// 잠금 파일은 옮길 폴더 안에 있다: Windows는 열린 파일이 든 폴더를 옮기지 못한다
		unlock()
		if _, err := os.Lstat(gone); err == nil { // TidyGone이 어느 쪽도 고르지 못한 것
			return i18n.Errorf("server.err.gone_both", home, gone)
		}
		if err := os.Rename(home, gone); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := a.dropUser(tx, user); err != nil {
			return err
		}
		return a.note(tx, "", u.Space, auditUserDeleted) // 폴더를 다 지우지 못하고 멈추면 TidyGone이 이 기록을 보고 지운다
	}); err != nil {
		_, tidied := a.TidyGone() // 계정이 그대로 있으니 폴더의 이름을 되돌린다
		return errors.Join(err, tidied)
	}
	// 지운 줄의 글은 secure_delete가 덮었다. 그 앞의 쪽이 든 WAL도 비운다. 다른 프로세스가 읽는 중이면 다음 체크포인트가 한다.
	_, _ = a.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	// 본래 이름의 폴더는 도는 서버가 그사이 다시 만들었을 수 있다
	if err := errors.Join(os.RemoveAll(gone), os.RemoveAll(home)); err != nil {
		return i18n.Errorf("server.err.gone_left", u.Name, err)
	}
	return nil
}

// dropUser removes every row of the account user, those of the audit too. The caller has seen in tx that it may go, and notes
// in the audit what happened, without who it was.
func (a *Accounts) dropUser(tx *sql.Tx, user string) error {
	var name string
	if err := tx.QueryRow(`SELECT name_key FROM users WHERE id=?`, user).Scan(&name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM login_failures WHERE name_key=?`, hashOf(name)); err != nil {
		return err
	}
	for _, from := range []string{`app_tokens WHERE device_id IN (SELECT id FROM devices WHERE user_id=?)`, `auth_codes WHERE user_id=?`,
		`connect_codes WHERE user_id=?`, `password_codes WHERE user_id=?`, `web_sessions WHERE user_id=?`,
		`product_pairs WHERE device_id IN (SELECT id FROM devices WHERE user_id=?)`, `devices WHERE user_id=?`,
		`spaces WHERE owner=?`, `audit WHERE user_id=?`, `users WHERE id=?`} {
		if _, err := tx.Exec(`DELETE FROM `+from, user); err != nil {
			return err
		}
	}
	return nil
}

// Gone is what TidyGone did.
type Gone struct {
	Removed, Restored int
	Kept              []string // 되돌릴 자리에 폴더가 있어 그대로 둔 것의 경로
}

// TidyGone ends the deletions of accounts that stopped midway (DeleteUser): the folder of an account that is still there gets
// its name back, unless there is one of that name, and what is left of one that was deleted is removed. A folder whose space
// has neither an account nor a record of its deletion is left alone: a server that lost its server.db must not lose the
// memories too. One that cannot be removed does not stop the others.
func (a *Accounts) TidyGone() (Gone, error) {
	var did Gone
	entries, err := os.ReadDir(filepath.Join(a.dir, "spaces"))
	if errors.Is(err, fs.ErrNotExist) {
		return did, nil
	}
	if err != nil {
		return did, err
	}
	found := map[string]bool{} // 공간의 id. 두 이름의 폴더가 다 있어도 하나다
	for _, e := range entries {
		space, moved := strings.CutPrefix(e.Name(), gonePrefix)
		if !spaceForm.MatchString(space) {
			continue
		}
		if !moved { // 지운 뒤에 다시 생긴 폴더일 수 있다. 할 일이 없으면 쓰기 차례를 기다리지 않게 먼저 본다
			if moved, err = wasDeleted(a.db, space); err != nil {
				return did, err
			}
		}
		if moved {
			found[space] = true
		}
	}
	if len(found) == 0 {
		return did, nil
	}
	err = a.inTx(func(tx *sql.Tx) error { // 다른 프로세스가 지우는 중이면 그 커밋을 기다린다
		var failed []error
		for _, space := range slices.Sorted(maps.Keys(found)) {
			home, gone := a.home(space)
			deleted, err := wasDeleted(tx, space)
			if err != nil {
				return err
			}
			if deleted {
				if err := errors.Join(os.RemoveAll(gone), os.RemoveAll(home)); err != nil {
					failed = append(failed, err)
				} else {
					did.Removed++
				}
				continue
			}
			if owned, err := hasSpace(tx, space); err != nil {
				return err
			} else if !owned {
				continue
			}
			if _, err := os.Lstat(gone); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if moved, err := putBack(home, gone); err != nil {
				failed = append(failed, err)
			} else if moved {
				did.Restored++
			} else {
				did.Kept = append(did.Kept, gone)
			}
		}
		return errors.Join(failed...)
	})
	return did, err
}

// wasDeleted says whether space was of an account that DeleteUser removed. 계정의 줄이 없는 것만으로는 알 수 없다: 계정 DB를 잃은
// 서버나 옛 사본으로 되살린 서버에서도 그렇다.
func wasDeleted(q rowQuerier, space string) (deleted bool, err error) {
	err = q.QueryRow(`SELECT EXISTS (SELECT 1 FROM audit WHERE what=? AND device_id=?) AND NOT EXISTS (SELECT 1 FROM spaces WHERE id=?)`,
		auditUserDeleted, space, space).Scan(&deleted)
	return deleted, err
}

func hasSpace(q rowQuerier, space string) (owned bool, err error) {
	err = q.QueryRow(`SELECT EXISTS (SELECT 1 FROM spaces WHERE id=?)`, space).Scan(&owned)
	return owned, err
}

// putBack gives the folder gone its name home again. moved is false when there was nothing to move, or a folder at home.
func putBack(home, gone string) (moved bool, err error) {
	if _, err := os.Lstat(home); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	err = os.Rename(gone, home)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// dropDeleted removes the folder of space when its account was deleted (wasDeleted). It is for upkeep, whose copy may have
// made the folder anew after DeleteUser removed it.
func (a *Accounts) dropDeleted(space string) error {
	return a.inTx(func(tx *sql.Tx) error {
		if deleted, err := wasDeleted(tx, space); err != nil || !deleted {
			return err
		}
		home, _ := a.home(space)
		return os.RemoveAll(home)
	})
}

// UpgradeCopies are the paths of the copies of server.db that were kept before it was upgraded (UpgradeAccounts). Unlike the
// daily ones, nothing ever removes them.
func (a *Accounts) UpgradeCopies() ([]string, error) {
	dir := filepath.Join(a.dir, "backups")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), upgradeCopyPrefix) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// newUser is a new account called name that is not kept yet, or ErrBadUserName. Every account is made of one.
func (a *Accounts) newUser(name string) (User, error) {
	name, err := cleanUserName(name)
	if err != nil {
		return User{}, err
	}
	return User{ID: memory.NewID("u-"), Name: name, Space: memory.NewID("s-"), CreatedAt: a.Now().UnixMilli(), State: StateActive}, nil
}

// insertUser keeps u, from newUser, with its personal space and hash, "" for no password. The wrong logins counted under its
// name before are forgotten: whoever made them would keep the new account locked. ErrUserExists.
func (a *Accounts) insertUser(tx *sql.Tx, u User, hash string) error {
	res, err := tx.Exec(`INSERT INTO users(id, name, name_key, created_at, password_hash, state, state_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(name_key) DO NOTHING`,
		u.ID, u.Name, nameKey(u.Name), u.CreatedAt, hash, u.State, u.CreatedAt)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrUserExists)
	}
	if _, err := tx.Exec(`INSERT INTO spaces(id, owner, kind, created_at) VALUES(?,?,?,?)`, u.Space, u.ID, spacePersonal, u.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM login_failures WHERE name_key=?`, hashOf(nameKey(u.Name))); err != nil {
		return err
	}
	return a.note(tx, u.ID, "", auditUserAdded)
}
