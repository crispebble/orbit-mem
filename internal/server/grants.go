package server

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 허락에서 토큰까지: 사람이 허락한 요청 하나가 코드가 되고, 코드가 연결과 토큰이 되고, 앱의 토큰이 새것으로 바뀐다.
//
// 지키는 것:
//   - 코드는 한 번만 쓴다. 앱의 코드는 60초, 컴퓨터의 로그인(cloudapi.LoginClient)의 코드는 5분 동안이다: 컴퓨터는 사람이 다른
//     기기에서 열고 돌아온 주소를 옮겨 붙일 수 있다. 코드는 허락받은 앱, 돌아갈 주소, 자원과 확인값(PKCE)에 묶인다. 이것들이 틀린
//     요청은 코드를 쓰지도 연결을 끊지도 않는다: 코드만 엿본 사람은 아무것도 하지 못한다.
//   - 맞는 요청이 같은 코드로 두 번 오면 코드와 검증값이 함께 샌 것이다. 그 코드로 만든 연결을 끊는다.
//   - 갱신 토큰은 쓰면 바뀐다. 바뀐 것은 60초 동안만 다시 받아 새 쌍을 하나 더 준다(답을 못 받았거나 동시에 둘을 보낸 앱). 그 뒤에
//     다시 오면 샌 것으로 보고 연결을 끊는다. 60초는 처음 바뀐 때부터 센다.
//   - 쓰기마다 트랜잭션 하나다. 계정이 도는지, 연결이 남아 있는지를 그 안에서 본다. 그래서 끊기나 비밀번호 바꾸기와 겹쳐도, 그 일이
//     끝난 뒤에 통하는 토큰은 없다.
//   - 연결을 끊는 거절은 커밋한 뒤에 오류를 준다. inTx는 함수가 오류를 주면 되돌리므로 refused에 적어 두고 밖에서 준다.
//   - 허락한 뒤 코드를 쓰기 전에 사람이 그 연결을 끊거나 읽기로 낮추면 나중에 한 일이 이긴다. 기다리던 코드를 그때 지운다(dropCodesOf).
//   - 권한은 토큰이 아니라 연결에 있다. 토큰의 원문은 답에만 있고 해시만 남긴다.
//
// 되돌리기: 잘못 허락한 연결은 끊으면 된다(Revoke). 토큰의 줄은 남아도 통하지 않는다.

const (
	authCodeLife   = 60 * time.Second
	loginCodeLife  = 5 * time.Minute // 컴퓨터 로그인의 코드
	authCodeKept   = 24 * time.Hour  // 끝난 코드를 두는 시간. 그 사이의 두 번째 쓰기를 알아챈다
	appAccessLife  = time.Hour
	appRefreshLife = 90 * 24 * time.Hour
	refreshGrace   = 60 * time.Second

	authCodePrefix   = "omc_"
	appAccessPrefix  = "oma_"
	appRefreshPrefix = "omr_"
)

// The kinds of a row of app_tokens.
const (
	tokenAccess  = "access"
	tokenRefresh = "refresh"
)

// Refusals of a grant. They name no reason: the log and the answer say only which of the two it was.
var (
	// errGrant is a code or token that is not good, whatever the reason is.
	errGrant = errors.New("the grant is not good")
	// errTarget is a request for another resource than the one that was agreed to.
	errTarget = errors.New("the resource is not the one of the grant")
)

// Grant is what a person agreed to: the connection one app gets.
type Grant struct {
	Client     string // 믿는 앱의 id
	ReturnTo   string
	Challenge  string // S256
	Resource   string
	Name       string // 연결의 이름
	Access     Access
	Connection string // 다시 로그인하는 컴퓨터의 연결. 비면 새 연결
	Previous   string // 끊은 컴퓨터가 끊기 전에 쓰던 연결. 이을 수 없으면 새 연결이다(follow)
}

// CodeUse is a request to trade a code for tokens. ReturnTo and Resource are compared when they are there.
type CodeUse struct {
	Code, Client, ReturnTo, Verifier, Resource string
}

// Tokens are what a connection was given, in the clear for this once. A computer gets one token of a device, with no
// Refresh and no end (Life 0).
type Tokens struct {
	Access, Refresh string
	Life            time.Duration // Access가 통하는 시간
	User            string
	Device          Device
}

// kindOf is the kind of connection the app called client makes.
func kindOf(client string) Kind {
	if client == cloudapi.LoginClient {
		return KindDevice
	}
	return KindApp
}

// Renewable is the connection that the computer of user may go on with by logging in again, ended or not. One of another
// account, one that is not there and an app are all ErrNoDevice.
func (a *Accounts) Renewable(user, connection string) (Device, error) {
	return renewable(a.db, user, connection)
}

func renewable(q rowQuerier, user, connection string) (Device, error) {
	var d Device
	err := q.QueryRow(`SELECT id, name, kind, access, created_at, used_at, revoked_at FROM devices WHERE id=? AND user_id=? AND kind=?`,
		connection, user, KindDevice).Scan(&d.ID, &d.Name, &d.Kind, &d.Access, &d.CreatedAt, &d.UsedAt, &d.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNoDevice
	}
	return d, err
}

var deviceIDForm = regexp.MustCompile(`^d-[0-9a-f]{12}$`)

// follow is the connection that a computer of user goes on with that was the connection was before it disconnected, "" when it
// gets a new one: was has not ended, or is of another account or an app. One that nobody has here is good too: this server came
// back from a copy made before it. There is no device of it yet then.
//
// 끝나지 않은 것을 이으면, 이름을 아는 것만으로 다른 컴퓨터를 밀어낼 수 있다.
func follow(q rowQuerier, user, was string) (string, error) {
	if !deviceIDForm.MatchString(was) {
		return "", nil
	}
	var owner string
	var kind Kind
	var ended int64
	err := q.QueryRow(`SELECT user_id, kind, revoked_at FROM devices WHERE id=?`, was).Scan(&owner, &kind, &ended)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return was, nil
	case err != nil:
		return "", err
	case owner != user || kind != KindDevice || ended == 0:
		return "", nil
	}
	return was, nil
}

// isDevice says whether there is a connection of this id, whoever has it.
func isDevice(q rowQuerier, id string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT COUNT(*) FROM devices WHERE id=?`, id).Scan(&n)
	return n > 0, err
}

// Allow writes down g for the person whose consent session token (StartConsent) is of request, and gives the code the app
// trades for its tokens (Redeem) within a minute, or within five for a computer's login. ErrBadName, ErrBadAccess and ErrNoDevice (a Connection that is not
// Renewable) leave the session good; ErrNoSession says it was not.
func (a *Accounts) Allow(token, request string, g Grant) (code string, err error) {
	if g.Name, err = cleanName(g.Name); err != nil {
		return "", err
	}
	if g.Access, err = ParseAccess(string(g.Access)); err != nil {
		return "", err
	}
	if code, err = randomToken(authCodePrefix); err != nil {
		return "", err
	}
	life := authCodeLife
	if kindOf(g.Client) == KindDevice {
		life = loginCodeLife
	}
	until := a.Now().Add(life).UnixMilli()
	if err := a.TakeConsent(token, request, func(tx *sql.Tx, u User) error {
		if g.Connection != "" {
			if kindOf(g.Client) != KindDevice {
				return ErrNoDevice
			}
			if _, err := renewable(tx, u.ID, g.Connection); err != nil {
				return err
			}
		} else if kindOf(g.Client) == KindDevice {
			if g.Connection, err = follow(tx, u.ID, g.Previous); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO auth_codes(code_hash, user_id, client, redirect_uri, challenge, resource, access, name, device_id, expires_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, hashOf(code), u.ID, g.Client, g.ReturnTo, g.Challenge, g.Resource, g.Access, g.Name, g.Connection, until)
		return err
	}); err != nil {
		return "", err
	}
	return code, nil
}

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

// proves says whether verifier is the one challenge was made from (RFC 7636, S256).
func proves(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return verifierPattern.MatchString(verifier) &&
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// Redeem trades the code of Allow for the connection it was agreed to: an app's with a pair of tokens, or a computer's with
// the token of a device. errGrant when the code is not good for this request, errTarget when only the resource is another;
// neither uses it up. A second good request ends the connection the first one made.
func (a *Accounts) Redeem(in CodeUse) (Tokens, error) {
	var out Tokens
	var refused error
	err := a.inTx(func(tx *sql.Tx) error {
		now := a.Now().UnixMilli()
		var g Grant
		var user, device string
		var state State
		var expires, used int64
		err := tx.QueryRow(`SELECT c.user_id, c.client, c.redirect_uri, c.challenge, c.resource, c.access, c.name, c.device_id, c.expires_at, c.used_at, u.state
			FROM auth_codes c JOIN users u ON u.id=c.user_id WHERE c.code_hash=?`, hashOf(in.Code)).
			Scan(&user, &g.Client, &g.ReturnTo, &g.Challenge, &g.Resource, &g.Access, &g.Name, &device, &expires, &used, &state)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return errGrant
		case err != nil:
			return err
		case in.Client != g.Client, in.ReturnTo != "" && in.ReturnTo != g.ReturnTo, !proves(in.Verifier, g.Challenge):
			return errGrant
		case in.Resource != "" && in.Resource != g.Resource:
			return errTarget
		case used != 0:
			refused = errGrant
			return a.endReused(tx, user, device)
		case expires <= now, state != StateActive:
			return errGrant
		}
		g.Connection = device
		// 먼저 쓴 것으로 적는다: 아래의 dropCodesOf는 쓰지 않은 코드를 지운다. 이 줄이 사라지면 두 번째 쓰기를 알아채지 못한다
		if _, err := tx.Exec(`UPDATE auth_codes SET used_at=? WHERE code_hash=?`, now, hashOf(in.Code)); err != nil {
			return err
		}
		if kindOf(g.Client) == KindDevice {
			out, err = a.connectComputer(tx, user, g)
		} else {
			out, err = a.connectApp(tx, user, g)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE auth_codes SET device_id=? WHERE code_hash=?`, out.Device.ID, hashOf(in.Code))
		return err
	})
	if err = errors.Join(err, refused); err != nil {
		return Tokens{}, err
	}
	return out, nil
}

// endReused ends the connection device whose code or token came a second time. One that has ended already stays so.
func (a *Accounts) endReused(tx *sql.Tx, user, device string) error {
	err := a.revoke(tx, user, device)
	if errors.Is(err, ErrNoDevice) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.note(tx, user, device, auditGrantReused)
}

// connectComputer gives the computer of user its token: that of a new device, or a new one for g.Connection, which is live
// again when it had ended and is made when it is not there (follow).
func (a *Accounts) connectComputer(tx *sql.Tx, user string, g Grant) (Tokens, error) {
	token, err := randomToken(tokenPrefix)
	if err != nil {
		return Tokens{}, err
	}
	if g.Connection == "" {
		d, err := a.addConnection(tx, user, hashOf(token), g)
		return Tokens{Access: token, User: user, Device: d}, err
	}
	// 앞의 토큰을 가졌던 사람이 만든 코드와, 앞의 허락 코드가 이 연결을 끊을 길을 함께 끝낸다
	if err := dropCodesOf(tx, g.Connection); err != nil {
		return Tokens{}, err
	}
	if there, err := isDevice(tx, g.Connection); err != nil {
		return Tokens{}, err
	} else if !there {
		d, err := a.addConnection(tx, user, hashOf(token), g)
		return Tokens{Access: token, User: user, Device: d}, err
	}
	if _, err := tx.Exec(`UPDATE auth_codes SET device_id='' WHERE device_id=? AND used_at<>0`, g.Connection); err != nil {
		return Tokens{}, err
	}
	res, err := tx.Exec(`UPDATE devices SET token_hash=?, name=?, access=?, client=?, used_at=?, revoked_at=0 WHERE id=? AND user_id=? AND kind=?`,
		hashOf(token), g.Name, g.Access, g.Client, a.Now().UnixMilli(), g.Connection, user, KindDevice)
	if err != nil {
		return Tokens{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return Tokens{}, errors.Join(err, errGrant)
	}
	d, err := renewable(tx, user, g.Connection)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{Access: token, User: user, Device: d}, a.note(tx, user, d.ID, auditDeviceRenewed)
}

// connectApp makes the connection of an app and its first pair of tokens.
func (a *Accounts) connectApp(tx *sql.Tx, user string, g Grant) (Tokens, error) {
	never, err := randomToken("") // 앱의 토큰은 app_tokens에 있다. 이 칸은 비울 수 없어 아무에게도 주지 않는 값을 둔다
	if err != nil {
		return Tokens{}, err
	}
	d, err := a.addConnection(tx, user, hashOf(never), g)
	if err != nil {
		return Tokens{}, err
	}
	return a.newPair(tx, user, d)
}

// addConnection makes the connection of g, with the id g.Connection when that is not empty.
func (a *Accounts) addConnection(tx *sql.Tx, user, tokenHash string, g Grant) (Device, error) {
	now := a.Now().UnixMilli()
	d := Device{ID: cmp.Or(g.Connection, memory.NewID("d-")), Name: g.Name, Kind: kindOf(g.Client), Access: g.Access, CreatedAt: now, UsedAt: now}
	if _, err := tx.Exec(`INSERT INTO devices(id, user_id, name, token_hash, created_at, used_at, kind, access, client) VALUES(?,?,?,?,?,?,?,?,?)`,
		d.ID, user, d.Name, tokenHash, now, now, d.Kind, d.Access, g.Client); err != nil {
		return Device{}, err
	}
	return d, a.note(tx, user, d.ID, auditDeviceAdded)
}

// newPair gives the app connection d of user an access token and the refresh token for the next pair.
func (a *Accounts) newPair(tx *sql.Tx, user string, d Device) (Tokens, error) {
	out := Tokens{Life: appAccessLife, User: user, Device: d}
	now := a.Now()
	for _, t := range []struct {
		to           *string
		prefix, kind string
		life         time.Duration
	}{{&out.Access, appAccessPrefix, tokenAccess, appAccessLife}, {&out.Refresh, appRefreshPrefix, tokenRefresh, appRefreshLife}} {
		token, err := randomToken(t.prefix)
		if err != nil {
			return Tokens{}, err
		}
		if _, err := tx.Exec(`INSERT INTO app_tokens(token_hash, device_id, kind, expires_at) VALUES(?,?,?,?)`,
			hashOf(token), d.ID, t.kind, now.Add(t.life).UnixMilli()); err != nil {
			return Tokens{}, err
		}
		*t.to = token
	}
	return out, nil
}

// Refresh gives the app client a new pair for its refresh token, or errGrant. For a minute after its first use the same
// token gives one more pair, all of which stay good; after that it ends the connection.
func (a *Accounts) Refresh(token, client string) (Tokens, error) {
	var out Tokens
	var refused error
	err := a.inTx(func(tx *sql.Tx) error {
		now := a.Now().UnixMilli()
		var user string
		var d Device
		var replaced int64
		err := tx.QueryRow(`SELECT d.user_id, d.id, d.name, d.kind, d.access, d.created_at, t.replaced_at
			FROM app_tokens t JOIN devices d ON d.id=t.device_id JOIN users u ON u.id=d.user_id
			WHERE t.token_hash=? AND t.kind=? AND t.expires_at>? AND d.kind=? AND d.client=? AND d.revoked_at=0 AND u.state='active'`,
			hashOf(token), tokenRefresh, now, KindApp, client).Scan(&user, &d.ID, &d.Name, &d.Kind, &d.Access, &d.CreatedAt, &replaced)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return errGrant
		case err != nil:
			return err
		case replaced != 0 && now-replaced >= refreshGrace.Milliseconds():
			refused = errGrant
			return a.endReused(tx, user, d.ID)
		}
		d.UsedAt = now
		if _, err := tx.Exec(`UPDATE devices SET used_at=? WHERE id=?`, now, d.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE app_tokens SET replaced_at=? WHERE token_hash=? AND replaced_at=0`, now, hashOf(token)); err != nil {
			return err
		}
		out, err = a.newPair(tx, user, d)
		return err
	})
	if err = errors.Join(err, refused); err != nil {
		return Tokens{}, err
	}
	return out, nil
}

// AuthenticateApp is who holds token, the access token of an app, or ErrUnauthorized. Such a token is only ever given for
// this server's /mcp (Grant.Resource), and Authenticate does not take it.
func (a *Accounts) AuthenticateApp(token string) (Identity, error) {
	if !strings.HasPrefix(token, appAccessPrefix) {
		return Identity{}, ErrUnauthorized
	}
	var id Identity
	var used int64
	now := a.Now().UnixMilli()
	err := a.db.QueryRow(`SELECT u.id, s.id, d.id, d.kind, d.access, d.used_at FROM app_tokens t JOIN devices d ON d.id=t.device_id
		JOIN users u ON u.id=d.user_id JOIN spaces s ON s.owner=u.id AND s.kind='`+spacePersonal+`'
		WHERE t.token_hash=? AND t.kind=? AND t.expires_at>? AND d.kind=? AND d.revoked_at=0 AND u.state='active'`,
		hashOf(token), tokenAccess, now, KindApp).Scan(&id.User, &id.Space, &id.Device, &id.Kind, &id.Access, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrUnauthorized
	}
	if err != nil {
		return Identity{}, err
	}
	a.touch(id.Device, used)
	return id, nil
}

// EndToken ends what token stands for, asked for by the app client that holds it: a refresh token and the token of a
// computer end their connection, an access token only itself. One that is not there, or ended already, is no error.
// errGrant when it is another app's.
func (a *Accounts) EndToken(token, client string) error {
	return a.inTx(func(tx *sql.Tx) error {
		query := `SELECT d.user_id, d.id, d.client, t.kind FROM app_tokens t JOIN devices d ON d.id=t.device_id WHERE t.token_hash=? AND d.revoked_at=0`
		if strings.HasPrefix(token, tokenPrefix) {
			query = `SELECT user_id, id, client, '' FROM devices WHERE token_hash=? AND revoked_at=0`
		}
		var user, device, owner, kind string
		err := tx.QueryRow(query, hashOf(token)).Scan(&user, &device, &owner, &kind)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		case owner != client:
			return errGrant
		case kind == tokenAccess:
			_, err := tx.Exec(`DELETE FROM app_tokens WHERE token_hash=?`, hashOf(token))
			return err
		}
		return a.revoke(tx, user, device)
	})
}

// dropExpired deletes the tokens and codes nothing is decided by any more. A refresh token that was replaced stays until its
// own end: were it gone, its coming back would look like any unknown token and would not end the connection. It also
// forgets the changes of passwords that are held in memory past their time (passwordChanges).
func (a *Accounts) dropExpired() error {
	now := a.Now()
	a.changed.drop(now)
	return a.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM app_tokens WHERE expires_at<=?`, now.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM auth_codes WHERE expires_at<=?`, now.Add(-authCodeKept).UnixMilli())
		return err
	})
}
