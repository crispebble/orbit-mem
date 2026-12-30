package server

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 사람의 로그인: 비밀번호와 그것을 정하는 코드, 틀린 시도의 제한, 웹 로그인.
//
// 지키는 것:
//   - 비밀번호, 코드, 토큰의 원문은 남기지 않는다. 비밀번호는 argon2id의 해시로, 무작위로 만든 코드와 토큰은 hashOf로 둔다.
//     이름 칸에 비밀번호를 잘못 넣는 사람이 있어, 틀린 시도를 세는 표에도 이름 대신 그 해시를 둔다.
//   - 로그인이 안 되는 까닭을 알리지 않는다. 없는 계정, 멈춘 계정, 비밀번호가 없는 계정, 틀린 비밀번호, 막힌 계정이 모두
//     ErrBadLogin이고, 해시를 한 번 재고 실패 하나로 센다. 막힌 동안에는 누구의 것이든 재지 않는다. 예외는 하나다: 가입 승인을
//     기다리는 계정은 비밀번호가 맞을 때만 ErrWaiting으로 알린다. 맞힌 사람은 그 계정의 주인이다.
//   - 맞고 틀림은 쓰기 트랜잭션 안에서 하나씩 판정한다(judge). 함께 보낸 추측도 다섯 번 틀린 뒤에는 맞는 것까지 거절되고, 해시를
//     재는 동안 비밀번호가 바뀌거나 계정이 멈췄으면 로그인되지 않는다.
//   - 틀린 시도를 센 것은 커밋한 뒤에 오류를 준다. inTx는 함수가 오류를 주면 되돌리므로, 그 안에서 ErrBadLogin을 주면 세지 못한다.
//   - 비밀번호를 새로 정하면 앞의 비밀번호로 한 로그인은 모두 끝난다. 확인만 마치고 아직 웹 로그인을 만들지 않은 것도 그렇다
//     (User.checked). 아직 연결이 되지 않은 허락 코드(auth_codes)도 그 로그인에서 나왔으므로 함께 지운다. 연결 코드는 사람이
//     컴퓨터나 서버에서 만든 것이라, 연결을 두면 함께 둔다.
//   - 연결 목록이 연결을 바꾸는 길은 토큰을 받는 ChangeAccess와 EndConnection이다. 바꾸는 트랜잭션 안에서 로그인이 아직 통하는지
//     다시 본다: 화면이 따로 확인하고 바꾸면 그 사이에 비밀번호가 바뀌거나 계정이 멈출 수 있다.
//   - 비밀번호 규칙(newPassword)은 새로 정할 때만 본다. 로그인은 꼴만 맞춘다(normalPassword): 규칙이 바뀌어도 이미 정한 비밀번호는
//     통해야 한다.
//
// 바꾸기는 저마다 트랜잭션 하나다: 도중에 실패하면 코드도 앞의 비밀번호도 그대로 남아 다시 할 수 있다.

const (
	passwordCodeLife = 30 * time.Minute
	// sentAgainLife is how long a change of the password sent twice is answered as one: 두 번 누르거나 다시 보낸 것은 곧바로 온다.
	sentAgainLife = time.Minute
	// firstPasswordLife is passwordCodeLife of an account without a password: 만든 사람이 링크를 전하고, 받은 사람이 열 때까지다.
	firstPasswordLife = 24 * time.Hour
	listLife          = 12 * time.Hour
	consentLife       = 10 * time.Minute

	attemptsPerMinute = 10 // 주소 하나의 로그인, 권한 올리기, 비밀번호 코드를 합친 수
	maxFailures       = 5  // 이만큼 틀리면 막는다
	lockTime          = 15 * time.Minute

	minPassword      = 8 // 글자 수(normalPassword가 맞춘 뒤)
	maxPassword      = 128
	maxPasswordBytes = 4096 // 맞추기 전의 크기. 풀어 쓴 128자도 이보다 작다

	sessionPrefix = "omw_"
)

// The purposes of a web session. One does not work where the other does.
const (
	purposeList    = "list"    // 연결 목록
	purposeConsent = "consent" // 연결 허락 하나
)

// Errors of the login. Their messages hold nothing the caller sent.
var (
	// ErrBadLogin is every login that is refused, whatever the reason is, a locked account with them. Only an account that waits
	// for approval hears so (ErrWaiting), when the password is right.
	ErrBadLogin = i18n.Err("server.err.bad_login")
	// ErrBadPassword refuses a new password that does not keep the rules.
	ErrBadPassword     = i18n.Err("server.err.bad_password")
	ErrBadPasswordCode = i18n.Err("server.err.bad_password_code")
	// ErrNoSession is a web session that is not there, has ended, or is of another purpose.
	ErrNoSession = i18n.Err("server.err.no_session")
	// ErrTooMany refuses an address that tried too often in a minute (429).
	ErrTooMany = i18n.Err("server.err.too_many")
	// ErrBusy says too many passwords are being checked now (503). Nothing was counted against the account.
	ErrBusy = i18n.Err("server.err.busy")
)

// argon2id의 값(OWASP 권고). 이 값을 바꾸려면 옛 값으로 남은 해시도 읽어야 한다: 지금은 hashHead로 시작하는 것만 읽는다.
// 모든 시도가 같은 값으로 재야 걸린 시간이 계정에 따라 달라지지 않는다.
const (
	hashMemory  = 19456 // KiB
	hashTime    = 2
	hashThreads = 1
	saltBytes   = 16
	keyBytes    = 32
	hashHead    = "$argon2id$v=19$m=19456,t=2,p=1$"

	hashesAtOnce = 2 // 하나에 19MiB다: 몰려와도 메모리가 바닥나지 않는다
	hashWait     = 5 * time.Second
)

// hasher computes password hashes, a few at a time.
type hasher struct {
	slots  chan struct{}
	signup chan struct{} // takeSignup의 자리 하나
	wait   time.Duration
	derive func(password, salt []byte) []byte // 늘 argon2Key. 시험이 세거나 붙잡으려고 감싼다
}

func newHasher() *hasher {
	return &hasher{slots: make(chan struct{}, hashesAtOnce), signup: make(chan struct{}, 1), wait: hashWait, derive: argon2Key}
}

func argon2Key(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, hashTime, hashMemory, hashThreads, keyBytes)
}

// take waits for a place to compute one hash, which release gives back, or gives ErrBusy.
func (h *hasher) take() (release func(), err error) { return h.place(h.slots) }

// takeSignup waits for the turn of a signup, which takes its place to compute (take) only then: the signups together never
// hold more than one of these, and the logins have the others.
func (h *hasher) takeSignup() (release func(), err error) { return h.place(h.signup) }

func (h *hasher) place(in chan struct{}) (release func(), err error) {
	t := time.NewTimer(h.wait)
	defer t.Stop()
	select {
	case in <- struct{}{}:
		return func() { <-in }, nil
	case <-t.C:
		return nil, ErrBusy
	}
}

// phc is the text a password hash is kept as, and readPHC its parts, or false when there is none it can read.
func phc(salt, key []byte) string {
	return hashHead + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
}

func readPHC(text string) (salt, key []byte, ok bool) {
	rest, ok := strings.CutPrefix(text, hashHead)
	if !ok {
		return nil, nil, false
	}
	s, k, _ := strings.Cut(rest, "$")
	salt, err1 := base64.RawStdEncoding.DecodeString(s)
	key, err2 := base64.RawStdEncoding.DecodeString(k)
	return salt, key, err1 == nil && err2 == nil && len(salt) == saltBytes && len(key) == keyBytes
}

// normalPassword is password in the one form it is hashed in (NFKC): one computer sends a letter whole and another in parts.
// It is false for what cannot be one.
func normalPassword(password string) (string, bool) {
	if len(password) > maxPasswordBytes || !utf8.ValidString(password) {
		return "", false
	}
	return norm.NFKC.String(password), true
}

// newPassword is text, in the form of normalPassword, as a new password of the account called name, or ErrBadPassword: it has 8
// to 128 letters, is not the name, and is not one that everybody tries first. Only a password that is being set goes through
// it, whichever way it is set.
func newPassword(name, text string) (string, error) {
	password, ok := normalPassword(text)
	if n := utf8.RuneCountInString(password); !ok || n < minPassword || n > maxPassword {
		return "", ErrBadPassword
	}
	plain := nameKey(password)
	if plain == nameKey(norm.NFKC.String(name)) || commonPasswords[plain] || patterned(plain) {
		return "", ErrBadPassword
	}
	return password, nil
}

// patterned says whether text, in the form of nameKey, is made by a rule that everybody tries: repeats, runs, or a run with
// one letter before or after it, "123456789a". So is one of up to four letters that only the spaces around it make long.
func patterned(text string) bool {
	letters := []rune(text)
	return len(letters) <= 4 || repeats(letters) || runs(letters) || runs(letters[1:]) || runs(letters[:len(letters)-1])
}

// repeats says whether letters are up to six of them over and over, twice at least: "aaaaaaaa", "12341234", "1234512345".
func repeats(letters []rune) bool {
	for unit := 1; unit <= min(6, len(letters)/2); unit++ {
		if slices.Equal(letters[unit:], letters[:len(letters)-unit]) {
			return true
		}
	}
	return false
}

// runs says whether each letter is the one after, or the one before, the letter it follows, when all of them are written once
// or all of them equally often: "abcdefgh", "87654321", "11223344".
func runs(letters []rune) bool {
	for times := 1; times <= len(letters)/2; times++ {
		if len(letters)%times != 0 {
			continue
		}
		step := letters[times] - letters[0]
		next := step == 1 || step == -1
		for i := 1; i < len(letters) && next; i++ {
			want := letters[i-1]
			if i%times == 0 {
				want += step
			}
			next = letters[i] == want
		}
		if next {
			return true
		}
	}
	return false
}

// commonPasswords are those of 8 letters or more that are tried first and that patterned lets through, in the form of
// nameKey. 비밀번호 유출 목록의 앞자리에 오는 꼴과, 한글 낱말을 영문 자판으로 친 것을 손으로 골랐다.
var commonPasswords = func() map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Fields(`
password password1 password12 password123 password1234 password! password1! passw0rd passw0rd! p@ssword p@ssw0rd p@$$w0rd pa$$word pa$$w0rd
abc12345 abcd1234 abcd12345 abc123456 aa123456 aa12345678 1234abcd 147258369 741852963
1q2w3e4r 1q2w3e4r! 1q2w3e4r5t 1q2w3e4r5t6y 1g2w3e4r q1w2e3r4 q1w2e3r4t5 1qaz2wsx 1qaz2wsx3edc 1qaz@wsx !qaz2wsx 1qazxsw2 zaq12wsx qazwsxedc
qwer1234 qwer1234! qwer12345 1234qwer asdf1234 asdf1234! 1234asdf zxcv1234 qwerty12 qwerty123 qwerty1234 qwerty12345 qwertyui qwertyuiop
asdfghjk asdfghjkl zxcvbnm1 zxcvbnm, qwerasdf asdfqwer asdfzxcv zxcvasdf qweasdzxc qweasd123 123qweasd 123qweasdzxc qwe12345 asd12345
iloveyou iloveyou1 iloveyou! sunshine princess football baseball superman starwars trustno1 whatever computer internet liverpool chocolate samsung1
jennifer michelle jordan23 jordan123
welcome1 welcome123 letmein1 letmein123 changeme changeme1 changeme123 admin123 admin1234 administrator root1234 test1234 test12345 guest1234
user1234 master123 secret123 dragon123 monkey123
비밀번호1234 비밀번호12345 비밀번호입니다! qlalfqjsgh qlalfqjsgh1 qlalfqjsgh123 dkssudgktpdy dkssud123 dkssud1234 tkfkdgody tkfkdgo123 tkfkdgo1234
orbit-mem orbitmem orbitmem1 orbit-mem1 orbitmemory`) {
		out[p] = true
	}
	return out
}()

// NewPasswordCode makes a code with which the person of an account sets its password, good once and until the time it
// gives: a day for an account without a password, 30 minutes for one that has one. The code made before it ends.
func (a *Accounts) NewPasswordCode(user string) (code string, until time.Time, err error) {
	err = a.inTx(func(tx *sql.Tx) error {
		code, until, err = a.passwordCode(tx, user)
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, until, nil
}

func (a *Accounts) passwordCode(tx *sql.Tx, user string) (string, time.Time, error) {
	none := func(err error) (string, time.Time, error) { return "", time.Time{}, err }
	code, err := randomCode()
	if err != nil {
		return none(err)
	}
	var has bool
	err = tx.QueryRow(`SELECT password_hash<>'' FROM users WHERE id=? AND state='active'`, user).Scan(&has)
	if errors.Is(err, sql.ErrNoRows) {
		return none(ErrNoUser)
	}
	if err != nil {
		return none(err)
	}
	now, life := a.Now(), firstPasswordLife
	if has {
		life = passwordCodeLife
	}
	until := now.Add(life)
	if _, err := tx.Exec(`DELETE FROM password_codes WHERE user_id=? OR expires_at<=?`, user, now.UnixMilli()); err != nil {
		return none(err)
	}
	if _, err := tx.Exec(`INSERT INTO password_codes(code_hash, user_id, expires_at) VALUES(?,?,?)`, hashOf(code), user, until.UnixMilli()); err != nil {
		return none(err)
	}
	return shownCode(code), until, a.note(tx, user, "", auditPasswordCode)
}

// SetPassword uses code to give its account a new password. Every web session of the account ends and it is no longer
// locked. With revokeAll every connection ends too, and every connect code; without it they stay. The codes of a consent
// (auth_codes) end in both cases: they come from a login with the password before. address is where the request came from (remoteAddr): the tries of one are limited (ErrTooMany).
//
// A password that does not keep the rules (ErrBadPassword) does not use up the code.
func (a *Accounts) SetPassword(code, password, address string, revokeAll bool) error {
	if !a.attempts.allow(address) {
		return ErrTooMany
	}
	name, err := a.passwordCodeName(code)
	if err != nil && !errors.Is(err, ErrBadPasswordCode) { // 규칙에 맞지 않는 비밀번호를 먼저 알린다: 코드가 틀린 것은 해시 자리에서 다시 본다
		return err
	}
	if password, err = newPassword(name, password); err != nil {
		return err
	}
	hash, err := a.newHash(password, func() error {
		_, err := a.passwordCodeName(code)
		return err
	})
	if err != nil {
		return err
	}
	return a.inTx(func(tx *sql.Tx) error {
		now := a.Now().UnixMilli()
		var user string
		err := tx.QueryRow(`UPDATE password_codes SET used_at=? WHERE code_hash=? AND used_at=0 AND expires_at>?
			AND user_id IN (SELECT id FROM users WHERE state='active') RETURNING user_id`, now, hashOf(cleanCode(code)), now).Scan(&user)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBadPasswordCode
		}
		if err != nil {
			return err
		}
		if revokeAll {
			if err := a.revokeAll(tx, user); err != nil {
				return err
			}
		}
		return a.putPassword(tx, user, hash, "")
	})
}

// passwordCodeName is the name of the account whose password code sets, or ErrBadPasswordCode when it is not good now.
func (a *Accounts) passwordCodeName(code string) (name string, err error) {
	err = a.db.QueryRow(`SELECT u.name FROM password_codes c JOIN users u ON u.id=c.user_id
		WHERE c.code_hash=? AND c.used_at=0 AND c.expires_at>? AND u.state='active'`,
		hashOf(cleanCode(code)), a.Now().UnixMilli()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrBadPasswordCode
	}
	return name, err
}

// newHash is the hash of password, from newPassword, that is kept. ready is asked once it is its turn, so that what cannot
// be done any more costs no hash; what decides is the transaction later.
func (a *Accounts) newHash(password string, ready func() error) (string, error) {
	release, err := a.hashes.take()
	if err != nil {
		return "", err
	}
	defer release()
	if err := ready(); err != nil {
		return "", err
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return phc(salt, a.hashes.derive([]byte(password), salt)), nil
}

// ChangePassword gives the account of the web session token (StartSession) a new password, for whoever knows the one it has
// now, which counts and refuses as Login does (ErrBadLogin, ErrTooMany, ErrBusy); address is the same. The other web sessions
// of the account end, with every password code and consent code that was made for it; this one and the connections go on.
// ErrBadPassword and ErrNoSession. Nothing was changed when an error is given, also when the password or the session changed
// meanwhile.
//
// The same change sent twice is one change: when the session that made it asks for it again within a minute, with the
// password it had before, nil is given and nothing changes, though the try counted as any wrong one does.
func (a *Accounts) ChangePassword(token, now, password, address string) error {
	u, err := a.Session(token)
	if err != nil {
		return err
	}
	if password, err = newPassword(u.Name, password); err != nil { // 새것이 규칙에 맞지 않으면 지금 것을 틀렸다고 세지 않는다
		return err
	}
	err = a.replacePassword(token, u.Name, now, password, address)
	if errors.Is(err, ErrBadLogin) {
		if again, failed := a.sentAgain(token, u, now, password); failed != nil {
			return failed
		} else if again {
			return nil
		}
	}
	return err
}

// replacePassword is ChangePassword of the account called name, once: password is the new one in its kept form.
func (a *Accounts) replacePassword(token, name, now, password, address string) error {
	got, err := a.checkPassword(nameKey(name), now, address)
	if err != nil {
		return err
	}
	hash, err := a.newHash(password, func() error { return nil })
	if err != nil {
		return err
	}
	return a.inTx(func(tx *sql.Tx) error {
		u, err := a.sessionUser(tx, token)
		if err != nil {
			return err
		}
		if err := stillChecked(tx, u.ID, got.checked); err != nil {
			return err
		}
		var before string
		if err := tx.QueryRow(`SELECT password_hash FROM users WHERE id=?`, u.ID).Scan(&before); err != nil {
			return err
		}
		if err := a.putPassword(tx, u.ID, hash, token); err != nil {
			return err
		}
		a.changed.keep(u.ID, passwordChange{hashOf(token), before, hash, a.Now()}) // 커밋하지 못하면 after가 저장된 것과 달라 쓰이지 않는다
		return nil
	})
}

// passwordChange is the last change of the password of an account by ChangePassword: the session that made it, the
// password as it was kept before and after, and when.
type passwordChange struct {
	session, before, after string
	at                     time.Time
}

// passwordChanges holds them for sentAgainLife, one for each account, in this process only: a request is sent twice within
// moments. 지난 것은 옛 해시를 메모리에 두지 않도록 볼 때마다, 그리고 서버가 돌볼 때(dropExpired) 버린다.
type passwordChanges struct {
	mu   sync.Mutex
	last map[string]passwordChange // 계정의 id로
}

func (c *passwordChanges) keep(user string, change passwordChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropOld(change.at)
	if c.last == nil {
		c.last = map[string]passwordChange{}
	}
	c.last[user] = change
}

func (c *passwordChanges) of(user string, now time.Time) (passwordChange, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropOld(now)
	change, ok := c.last[user]
	return change, ok
}

// drop forgets the changes that are older than sentAgainLife at now.
func (c *passwordChanges) drop(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropOld(now)
}

// dropOld is drop for a caller that holds mu.
func (c *passwordChanges) dropOld(now time.Time) {
	maps.DeleteFunc(c.last, func(_ string, change passwordChange) bool { return now.Sub(change.at) > sentAgainLife })
}

// sentAgain says whether the session token already changed the password of u from now to password. 옛 비밀번호까지 맞아야 한다:
// 새것만 보면 지금 비밀번호 칸과 새 칸으로 한 번에 두 번 맞혀 볼 수 있다. 잠긴 이름에는 답하지 않는다.
func (a *Accounts) sentAgain(token string, u User, now, password string) (bool, error) {
	change, ok := a.changed.of(u.ID, a.Now())
	if !ok || change.session != hashOf(token) {
		return false, nil
	}
	if locked, err := a.lockedName(a.db, nameKey(u.Name)); err != nil || locked {
		return false, err
	}
	var stored string
	err := a.db.QueryRow(`SELECT password_hash FROM users WHERE id=? AND state='active'`, u.ID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) || err == nil && stored != change.after {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now, usable := normalPassword(now)
	if !usable {
		return false, nil
	}
	release, err := a.hashes.take()
	if err != nil {
		return false, err
	}
	defer release()
	// 둘 다 잰 뒤에 합친다: 앞이 틀렸다고 뒤를 건너뛰면 옛 비밀번호가 맞는지가 답하는 시간으로 갈린다
	before := a.hashes.matches(now, change.before)
	after := a.hashes.matches(password, change.after)
	return before && after, nil
}

// matches says whether password is that of kept, which newHash made. The caller holds a slot of take.
func (h *hasher) matches(password, kept string) bool {
	salt, want, known := readPHC(kept)
	return known && subtle.ConstantTimeCompare(h.derive([]byte(password), salt), want) == 1
}

// putPassword keeps hash as the password of user, and ends what came from the one before: every web session but that of the
// token keep, every password code and every consent code. It unlocks the logins.
func (a *Accounts) putPassword(tx *sql.Tx, user, hash, keep string) error {
	var name string
	if err := tx.QueryRow(`UPDATE users SET password_hash=? WHERE id=? RETURNING name_key`, hash, user).Scan(&name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM web_sessions WHERE user_id=? AND token_hash<>?`, user, hashOf(keep)); err != nil {
		return err
	}
	for _, table := range []string{"password_codes", "auth_codes"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE user_id=?`, user); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM login_failures WHERE name_key=?`, hashOf(name)); err != nil {
		return err
	}
	return a.note(tx, user, "", auditPasswordSet)
}

// Login is the account called name when password is its password, for StartSession or StartConsent. ErrWaiting when that
// account still waits for approval: it does not come in, and nothing is counted against it. Everything else is ErrBadLogin
// and looks the same from outside. Five wrong ones lock the name for 15 minutes, whether there is such an
// account or not; the connections of the account go on. address is where the request came from (remoteAddr): the tries of
// one are limited (ErrTooMany). ErrBusy asks to try again.
func (a *Accounts) Login(name, password, address string) (User, error) {
	return a.checkPassword(nameKey(name), password, address)
}

// checkPassword is Login of the account whose nameKey is name.
func (a *Accounts) checkPassword(name, password, address string) (User, error) {
	if !a.attempts.allow(address) {
		return User{}, ErrTooMany
	}
	password, usable := normalPassword(password) // 비밀번호일 수 없는 것이면 빈 것으로 재서 같은 일을 한다
	release, err := a.hashes.take()
	if err != nil {
		return User{}, err
	}
	defer release() // 판정까지 쥐고 있는다: 기다리던 추측은 앞의 것이 세어진 뒤에 막혔는지 본다
	if locked, err := a.lockedName(a.db, name); err != nil {
		return User{}, err
	} else if locked {
		return User{}, ErrBadLogin
	}
	var stored string
	if err := a.db.QueryRow(`SELECT password_hash FROM users WHERE name_key=?`, name).Scan(&stored); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return User{}, err
	}
	salt, want, known := readPHC(stored)
	if !known { // 없는 계정과 비밀번호가 없는 계정도 같은 값으로 잰다
		salt, want = make([]byte, saltBytes), make([]byte, keyBytes)
	}
	same := subtle.ConstantTimeCompare(a.hashes.derive([]byte(password), salt), want) == 1
	return a.judge(name, stored, same && known && usable)
}

// judge decides one try of name: matched says its password was that of the hash stored. It counts a wrong one, and commits
// that before it gives ErrBadLogin.
func (a *Accounts) judge(name, stored string, matched bool) (User, error) {
	var u User
	right := false
	err := a.inTx(func(tx *sql.Tx) error {
		now := a.Now()
		if _, err := tx.Exec(`DELETE FROM login_failures WHERE last_at<=?`, now.Add(-lockTime).UnixMilli()); err != nil {
			return err
		}
		if locked, err := a.lockedName(tx, name); err != nil || locked {
			return err
		}
		if matched {
			var err error
			u, err = scanUser(tx.QueryRow(userQuery+` WHERE u.name_key=? AND u.password_hash=? AND u.state<>'stopped'`, name, stored))
			if err == nil { // 승인을 기다리는 계정도 맞힌 것이다. 들이지 않는 것은 아래에서 한다
				right = true
				_, err = tx.Exec(`DELETE FROM login_failures WHERE name_key=?`, hashOf(name))
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO login_failures(name_key, count, last_at) VALUES(?,1,?)
			ON CONFLICT(name_key) DO UPDATE SET count=count+1, last_at=excluded.last_at, until=CASE WHEN count+1>=? THEN ? ELSE 0 END`,
			hashOf(name), now.UnixMilli(), maxFailures, now.Add(lockTime).UnixMilli())
		return err
	})
	if err != nil {
		return User{}, err
	}
	if !right {
		return User{}, ErrBadLogin
	}
	if u.State != StateActive {
		return User{}, ErrWaiting
	}
	u.checked = hashOf(stored)
	return u, nil
}

// lockedName says whether the logins of name are refused now.
func (a *Accounts) lockedName(q rowQuerier, name string) (locked bool, err error) {
	err = q.QueryRow(`SELECT EXISTS (SELECT 1 FROM login_failures WHERE name_key=? AND until>?)`, hashOf(name), a.Now().UnixMilli()).Scan(&locked)
	return locked, err
}

// StartSession begins a web session of u, which must come from Login: for the list of the connections, until the time it
// gives or EndSession. The token is given here only, a new one each time. ErrBadLogin when the password was set anew or the
// account stopped since that login.
func (a *Accounts) StartSession(u User) (token string, until time.Time, err error) {
	return a.startSession(u, purposeList, "", listLife)
}

// StartConsent begins the web session of u, which must come from Login, that lets TakeConsent grant one request. request is
// all that the person is asked to agree to, as one text: another text does not pass. It cannot be empty.
func (a *Accounts) StartConsent(u User, request string) (token string, until time.Time, err error) {
	if request == "" {
		return "", time.Time{}, ErrNoSession
	}
	return a.startSession(u, purposeConsent, hashOf(request), consentLife)
}

func (a *Accounts) startSession(u User, purpose, request string, life time.Duration) (string, time.Time, error) {
	token, err := randomToken(sessionPrefix)
	if err != nil {
		return "", time.Time{}, err
	}
	now := a.Now()
	until := now.Add(life)
	if err := a.inTx(func(tx *sql.Tx) error {
		if err := stillChecked(tx, u.ID, u.checked); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM web_sessions WHERE expires_at<=?`, now.UnixMilli()); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO web_sessions(token_hash, user_id, purpose, request_hash, created_at, expires_at) VALUES(?,?,?,?,?,?)`,
			hashOf(token), u.ID, purpose, request, now.UnixMilli(), until.UnixMilli())
		return err
	}); err != nil {
		return "", time.Time{}, err
	}
	return token, until, nil
}

// stillChecked says with nil that the password of user is the one Login checked (User.checked) and the account runs.
// "" is no login: ErrBadLogin.
func stillChecked(tx *sql.Tx, user, checked string) error {
	var stored string
	err := tx.QueryRow(`SELECT password_hash FROM users WHERE id=? AND state='active'`, user).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) || err == nil && checked != hashOf(stored) {
		return ErrBadLogin
	}
	return err
}

// Session is the account of a session StartSession began, or ErrNoSession when it ended or the account is stopped.
func (a *Accounts) Session(token string) (User, error) { return a.sessionUser(a.db, token) }

func (a *Accounts) sessionUser(q rowQuerier, token string) (User, error) {
	u, err := scanUser(q.QueryRow(userQuery+` JOIN web_sessions w ON w.user_id=u.id
		WHERE w.token_hash=? AND w.purpose=? AND w.expires_at>? AND u.state='active'`, hashOf(token), purposeList, a.Now().UnixMilli()))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoSession
	}
	return u, err
}

// ChangeAccess is SetAccess asked for in the session of token (StartSession) for a connection of its account. To raise one
// from read to write takes the password of the account once more: a session left open on a read-only computer must not raise
// that computer. A wrong one counts and refuses as Login does (ErrBadLogin, ErrTooMany, ErrBusy), and address is the same.
// Otherwise password is not looked at. ErrNoSession when the session is not good, also when it ended meanwhile;
// ErrNoDevice for a connection of another account or one already ended; ErrBadAccess. Nothing was changed then.
func (a *Accounts) ChangeAccess(token, device string, access Access, password, address string) error {
	access, err := ParseAccess(string(access))
	if err != nil {
		return err
	}
	u, err := a.Session(token)
	if err != nil {
		return err
	}
	raise, err := raises(a.db, u.ID, device, access)
	if err != nil {
		return err
	}
	checked := ""
	if raise {
		got, err := a.checkPassword(nameKey(u.Name), password, address)
		if err != nil {
			return err
		}
		checked = got.checked
	}
	return a.changeAccess(token, device, access, checked)
}

// changeAccess is the change of ChangeAccess. checked is the password that was checked for it (User.checked), "" when it did
// not look like a raise: when it is one by now, it is refused.
func (a *Accounts) changeAccess(token, device string, access Access, checked string) error {
	return a.inTx(func(tx *sql.Tx) error {
		u, err := a.sessionUser(tx, token)
		if err != nil {
			return err
		}
		raise, err := raises(tx, u.ID, device, access)
		if err != nil {
			return err
		}
		if raise {
			if err := stillChecked(tx, u.ID, checked); err != nil {
				return err
			}
		}
		return a.setAccess(tx, u.ID, device, access)
	})
}

// raises says whether access lets the connection device of user write that may not now, or gives ErrNoDevice.
func raises(q rowQuerier, user, device string, access Access) (bool, error) {
	var now Access
	err := q.QueryRow(`SELECT access FROM devices WHERE id=? AND user_id=? AND revoked_at=0`, device, user).Scan(&now)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNoDevice
	}
	return access.allows(AccessWrite) && !now.allows(AccessWrite), err
}

// EndConnection is Revoke asked for in the session of token (StartSession) for a connection of its account. ErrNoSession
// and ErrNoDevice are as in ChangeAccess.
func (a *Accounts) EndConnection(token, device string) error {
	return a.inTx(func(tx *sql.Tx) error {
		u, err := a.sessionUser(tx, token)
		if err != nil {
			return err
		}
		return a.revoke(tx, u.ID, device)
	})
}

// EndSession ends the session of token (logging out). One that is not there is no error.
func (a *Accounts) EndSession(token string) error {
	return a.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM web_sessions WHERE token_hash=?`, hashOf(token))
		return err
	})
}

// TakeConsent uses up the session StartConsent began for request and runs grant with its account, in one transaction: what
// is granted must be written with tx, so that a password set anew with every connection ended leaves none behind. When
// grant gives an error nothing was written and the session is still good. ErrNoSession when it is not, or was for another
// request; grant is not run then. grant must not use the Accounts itself: its one connection is held by tx.
func (a *Accounts) TakeConsent(token, request string, grant func(tx *sql.Tx, u User) error) error {
	return a.inTx(func(tx *sql.Tx) error {
		var user string
		err := tx.QueryRow(`DELETE FROM web_sessions WHERE token_hash=? AND purpose=? AND request_hash=? AND expires_at>? RETURNING user_id`,
			hashOf(token), purposeConsent, hashOf(request), a.Now().UnixMilli()).Scan(&user)
		var u User
		if err == nil {
			u, err = scanUser(tx.QueryRow(userQuery+` WHERE u.id=? AND u.state='active'`, user))
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSession
		}
		if err != nil {
			return err
		}
		return grant(tx, u)
	})
}
