package server

import (
	"database/sql"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 가입: 서버의 설정(Settings.Signup)에 따라 바로 쓰는 계정이나 승인을 기다리는 계정을 만든다.
//
// 지키는 것:
//   - 가입은 관리자를 만들지 않는다. 방식은 처음 상태만 정한다: 바로 가입이면 active, 가입 요청이면 waiting이다.
//   - 쓰는 관리자가 없는 서버는 방식이 무엇이든 받지 않는다(signupOf). 승인하거나 멈출 사람이 없고, 계정이 하나도 없는 서버에서는
//     가입이 첫 계정이 되어 첫 설정의 길이 닫힌다.
//   - 정하는 것은 적는 쓰기 트랜잭션이다(admit). 비밀번호를 재는 동안 가입을 닫았거나 자리가 찼으면 적지 않고, 방식이 바뀌었으면
//     적을 때의 방식을 따른다. 그 앞의 같은 확인은 헛된 해시를 막을 뿐이다.
//   - 가입이 몰려도 로그인이 밀리지 않는다. 다른 확인을 모두 지난 것만 비밀번호를 재고, 가입끼리는 한 번에 하나만 잰다
//     (hasher.takeSignup). 그래서 해시 자리 둘 가운데 하나는 늘 로그인의 것이다.
//   - 규칙에 어긋난 가입은 시도로 세지 않는다. 한 주소의 몫을 넘은 것은 서버 전체의 몫에 세지 않는다: 세면 한 사람이 모두의
//     가입을 막는다. 시도의 수는 메모리에만 있고, 기다리는 요청의 수는 DB에서 센다.
//   - 아이디와 남긴 말은 모르는 사람이 관리자에게 보이는 글이다. 한 줄로 다듬고, 보이지 않거나 방향을 바꾸는 글자를 받지 않는다.
//     오류의 글과 기록에 넣지 않는다. 말과 주소의 해시는 승인할 때 비우고(Approve), 지울 때 줄째 없어진다.

const (
	signupsPerAddress = 10 // 주소 하나의 가입 시도. signupWindow마다
	signupsInAll      = 60 // 서버 전체의 것
	signupWindow      = time.Hour

	maxWaiting        = 100 // 승인을 기다리는 요청
	maxWaitingAddress = 5   // 그 가운데 한 주소에서 온 것

	maxNoteRunes = 100
)

// Errors of signing up. No account was made.
var (
	// ErrSignupClosed is a server that takes no signup: it is set so, or it has no admin that runs.
	ErrSignupClosed = i18n.Err("server.err.signup_closed")
	// ErrBadNote refuses what is said to the admin: it is over 100 letters, or has some that cannot be seen.
	ErrBadNote = i18n.Err("server.err.bad_note")
	// ErrSignupOften refuses an address, and ErrSignupRush everybody, that tried too often within an hour.
	ErrSignupOften = i18n.Err("server.err.signup_often")
	ErrSignupRush  = i18n.Err("server.err.signup_rush")
	// ErrSignupFull says as many accounts run as the settings let sign up (Settings.MaxAccounts).
	ErrSignupFull = i18n.Err("server.err.signup_full")
	// ErrManyWaiting says too many requests wait for approval, and ErrWaitingHere that too many of them are of this address.
	ErrManyWaiting = i18n.Err("server.err.many_waiting")
	ErrWaitingHere = i18n.Err("server.err.waiting_here")
)

// SignupNow is how people sign up now: SignupClosed also when the settings say another way but no admin runs.
func (a *Accounts) SignupNow() (Signup, error) {
	s, err := a.Settings()
	if err != nil {
		return "", err
	}
	return signupOf(a.db, s)
}

// signupOf is SignupNow under the settings s.
func signupOf(q rowQuerier, s Settings) (Signup, error) {
	if s.Signup == SignupClosed {
		return SignupClosed, nil
	}
	var run bool // LacksAdmin은 계정이 하나도 없는 서버를 가리지 않는다
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM users WHERE admin=1 AND state='active')`).Scan(&run); err != nil {
		return "", err
	}
	if !run {
		return SignupClosed, nil
	}
	return s.Signup, nil
}

// SignUp makes an account called name for whoever asks, never an admin. It runs at once, and is good for StartSession, or it
// waits for approval and keeps note for the admin, as the settings say (User.State). address is where the request came from
// (remoteAddr). disk says with an error, which SignUp gives back, that the disk has no room (Server.DiskShort); it must not
// use the Accounts.
//
// ErrSignupClosed, then ErrBadUserName, ErrBadPassword and ErrBadNote, which count no try; then ErrSignupOften, ErrSignupRush,
// ErrUserExists, ErrSignupFull, ErrManyWaiting, ErrWaitingHere and the error of disk. ErrBusy asks to try again.
func (a *Accounts) SignUp(name, password, note, address string, disk func() error) (User, error) {
	if way, err := a.SignupNow(); err != nil {
		return User{}, err
	} else if way == SignupClosed {
		return User{}, ErrSignupClosed
	}
	u, err := a.newUser(name)
	if err != nil {
		return User{}, err
	}
	if password, err = newPassword(u.Name, password); err != nil {
		return User{}, err
	}
	if note, err = cleanNote(note); err != nil {
		return User{}, err
	}
	if a.allSignups.full("") { // 주소를 적기 전에 본다: 받지 않을 동안에는 새 주소가 메모리에 쌓이지 않는다
		return User{}, ErrSignupRush
	}
	if !a.signups.allow(address) {
		return User{}, ErrSignupOften
	}
	if !a.allSignups.allow("") {
		return User{}, ErrSignupRush
	}
	from := hashOf(address)
	ready := func() error {
		s, err := a.Settings()
		if err != nil {
			return err
		}
		_, err = admit(a.db, s, u.Name, from, disk)
		return err
	}
	if err := ready(); err != nil {
		return User{}, err
	}
	release, err := a.hashes.takeSignup()
	if err != nil {
		return User{}, err
	}
	defer release()
	hash, err := a.newHash(password, ready)
	if err != nil {
		return User{}, err
	}
	if err := a.inTx(func(tx *sql.Tx) error {
		s, err := readSettings(tx)
		if err != nil {
			return err
		}
		if u.State, err = admit(tx, s, u.Name, from, disk); err != nil {
			return err
		}
		if err := a.insertUser(tx, u, hash); err != nil || u.State != StateWaiting {
			return err
		}
		_, err = tx.Exec(`UPDATE users SET note=?, signup_from=? WHERE id=?`, note, from, u.ID)
		return err
	}); err != nil {
		return User{}, err
	}
	u.HasPassword, u.checked = true, hashOf(hash)
	return u, nil
}

// admit is the state an account called name begins in when it signs up now, under the settings s, or why it cannot. from is
// the hashOf of the address it comes from.
func admit(q rowQuerier, s Settings, name, from string, disk func() error) (State, error) {
	way, err := signupOf(q, s)
	if err != nil {
		return "", err
	}
	if way == SignupClosed {
		return "", ErrSignupClosed
	}
	var taken bool
	var run, wait, here int
	if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM users WHERE name_key=?), (SELECT COUNT(*) FROM users WHERE state='active'),
		(SELECT COUNT(*) FROM users WHERE state='waiting'), (SELECT COUNT(*) FROM users WHERE state='waiting' AND signup_from=?)`,
		nameKey(name), from).Scan(&taken, &run, &wait, &here); err != nil {
		return "", err
	}
	state := StateActive
	if way == SignupRequest {
		state = StateWaiting
	}
	switch {
	case taken:
		return "", ErrUserExists
	case run >= s.MaxAccounts:
		return "", ErrSignupFull
	case state == StateWaiting && here >= maxWaitingAddress: // 자기가 할 일이 있는 쪽을 먼저 알린다
		return "", ErrWaitingHere
	case state == StateWaiting && wait >= maxWaiting:
		return "", ErrManyWaiting
	}
	return state, disk()
}

// cleanNote is what a person says to the admin with a request, as one line of at most 100 letters, or ErrBadNote: also when it
// has a letter that shows nothing, or no other. It may be empty.
func cleanNote(note string) (string, error) {
	if !utf8.ValidString(note) {
		return "", ErrBadNote
	}
	note = norm.NFC.String(strings.Join(strings.Fields(note), " "))
	hides := func(r rune) bool {
		switch r {
		case '\u200d', '\u200c', '\ufe0e', '\ufe0f': // 그림 글자를 잇거나 그 꼴을 고르고, 어떤 글에서는 낱말의 꼴을 정한다
			return false
		}
		return !unicode.IsPrint(r) || unseen(r)
	}
	if utf8.RuneCountInString(note) > maxNoteRunes || strings.ContainsFunc(note, hides) || note != "" && !strings.ContainsFunc(note, seen) {
		return "", ErrBadNote
	}
	return note, nil
}

// Applicant is an account that waits for approval. Note is what the person wrote to the admin and At when, both of someone the
// server does not know: show Name and Note as text only, and keep them out of the log.
type Applicant struct {
	ID, Name, Note string
	At             int64
}

// Applicants are the accounts that wait for approval (Approve, Deny), the oldest request first. It checks no caller.
func (a *Accounts) Applicants() ([]Applicant, error) {
	rows, err := a.db.Query(`SELECT id, name, note, state_at FROM users WHERE state='waiting' ORDER BY state_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Applicant
	for rows.Next() {
		var p Applicant
		if err := rows.Scan(&p.ID, &p.Name, &p.Note, &p.At); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
