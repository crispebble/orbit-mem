package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

const (
	testVerifier = "0123456789-._~abcdefghijklmnopqrstuvwxyzABC"
	testApp      = "test-app"
	appReturn    = "https://app.example.com/callback"
	testResource = publicURL + "/mcp"
	loginReturn  = "http://127.0.0.1:53123/callback"
)

func challengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func appGrant(access Access) Grant {
	return Grant{Client: testApp, ReturnTo: appReturn, Challenge: challengeFor(testVerifier), Resource: testResource, Name: "대화 앱", Access: access}
}

func deviceGrant(access Access, connection string) Grant {
	return Grant{Client: cloudapi.LoginClient, ReturnTo: loginReturn, Challenge: challengeFor(testVerifier), Name: "새 컴퓨터", Access: access, Connection: connection}
}

// use is the exchange that fits g.
func use(code string, g Grant) CodeUse {
	return CodeUse{Code: code, Client: g.Client, ReturnTo: g.ReturnTo, Verifier: testVerifier, Resource: g.Resource}
}

func allow(t *testing.T, a *Accounts, name string, g Grant) (string, error) {
	t.Helper()
	token, _, err := a.StartConsent(login(t, a, name, goodPassword), "요청")
	if err != nil {
		t.Fatal(err)
	}
	return a.Allow(token, "요청", g)
}

func allowed(t *testing.T, a *Accounts, name string, g Grant) string {
	t.Helper()
	code, err := allow(t, a, name, g)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// connected is the connection of a consent whose code was used.
func connected(t *testing.T, a *Accounts, name string, g Grant) Tokens {
	t.Helper()
	got, err := a.Redeem(use(allowed(t, a, name, g), g))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func refreshed(t *testing.T, a *Accounts, token string) Tokens {
	t.Helper()
	got, err := a.Refresh(token, testApp)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestGrants_허락한_앱은_고른_권한의_연결이_된다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	for _, access := range []Access{AccessRead, AccessWrite} {
		got := connected(t, a, "하영", appGrant(access))
		if !strings.HasPrefix(got.Access, "oma_") || !strings.HasPrefix(got.Refresh, "omr_") || got.Life != time.Hour || got.User != u.ID {
			t.Errorf("%+v", got)
		}
		id, err := a.AuthenticateApp(got.Access)
		if err != nil || id != (Identity{u.ID, u.Space, got.Device.ID, KindApp, access}) {
			t.Errorf("%+v %v", id, err)
		}
		for what, token := range map[string]string{"접속 토큰": got.Access, "갱신 토큰": got.Refresh} {
			if _, err := a.Authenticate(token); !errors.Is(err, ErrUnauthorized) {
				t.Errorf("%s이 기기의 길을 지난다: %v", what, err)
			}
		}
		if _, err := a.AuthenticateApp(got.Refresh); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("갱신 토큰으로 접속했다: %v", err)
		}
	}
	// 한 계정에 앱 연결이 둘이다
	ds, err := a.Devices(u.ID)
	if err != nil || len(ds) != 2 || ds[0].Kind != KindApp || ds[0].Name != "대화 앱" || ds[0].ID == ds[1].ID {
		t.Fatalf("%+v %v", ds, err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE what='device.added' AND user_id=?`, u.ID); n != 2 {
		t.Errorf("기록 %d", n)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM devices WHERE client=?`, testApp); n != 2 {
		t.Errorf("앱의 id가 적힌 연결 %d", n)
	}
	// 접속 토큰은 한 시간이다. 권한은 토큰이 아니라 연결에 있다
	last := connected(t, a, "하영", appGrant(AccessWrite))
	if err := a.SetAccess(u.ID, last.Device.ID, AccessRead); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour - time.Millisecond)
	if id, err := a.AuthenticateApp(last.Access); err != nil || id.Access != AccessRead {
		t.Errorf("한 시간이 되기 전: %+v %v", id, err)
	}
	if n := count(t, a, `SELECT used_at FROM devices WHERE id=?`, last.Device.ID); int64(n) != c.t.UnixMilli() {
		t.Errorf("마지막 사용 %d", n)
	}
	c.t = c.t.Add(time.Millisecond)
	if _, err := a.AuthenticateApp(last.Access); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("한 시간 뒤: %v", err)
	}
}

func TestAuthenticateApp_틀리거나_끊기거나_멈춘_것은_모두_같은_오류다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u := userWith(t, a, "하영", goodPassword)
	device, _ := connect(t, a, u.ID, "노트북")
	kept, ended := connected(t, a, "하영", appGrant(AccessWrite)), connected(t, a, "하영", appGrant(AccessWrite))
	if err := a.Revoke(u.ID, ended.Device.ID); err != nil {
		t.Fatal(err)
	}
	for what, token := range map[string]string{"빈 것": "", "앞머리만": "oma_", "기기 토큰": device, "한 글자 더": kept.Access + "x",
		"해시": hashOf(kept.Access), "앞머리 없음": strings.TrimPrefix(kept.Access, "oma_"), "끊은 연결": ended.Access} {
		if _, err := a.AuthenticateApp(token); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AuthenticateApp(kept.Access); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("멈춘 계정: %v", err)
	}
	if err := a.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AuthenticateApp(kept.Access); err != nil {
		t.Errorf("다시 연 계정: %v", err)
	}
	if _, err := a.db.Exec(`UPDATE devices SET kind='device' WHERE id=?`, kept.Device.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AuthenticateApp(kept.Access); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("앱이 아닌 연결: %v", err)
	}
}

func TestRedeem_허락과_다른_요청에는_코드가_통하지_않는다(t *testing.T) {
	a, c, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u := userWith(t, a, "하영", goodPassword)
	g := appGrant(AccessRead)
	code := allowed(t, a, "하영", g)
	before := rowsOf(t, a.db, nil)
	for what, x := range map[string]struct {
		change func(*CodeUse)
		want   error
	}{
		"없는 코드":        {func(x *CodeUse) { x.Code += "x" }, errGrant},
		"빈 코드":         {func(x *CodeUse) { x.Code = "" }, errGrant},
		"다른 앱":         {func(x *CodeUse) { x.Client = cloudapi.LoginClient }, errGrant},
		"다른 돌아갈 주소":    {func(x *CodeUse) { x.ReturnTo += "/" }, errGrant},
		"다른 검증값":       {func(x *CodeUse) { x.Verifier = strings.Repeat("a", 43) }, errGrant},
		"검증값 없음":       {func(x *CodeUse) { x.Verifier = "" }, errGrant},
		"검증값이 확인값":     {func(x *CodeUse) { x.Verifier = g.Challenge }, errGrant},
		"다른 서버용":       {func(x *CodeUse) { x.Resource = "https://other.example.com/mcp" }, errTarget},
		"같은 서버의 다른 자원": {func(x *CodeUse) { x.Resource = publicURL }, errTarget},
	} {
		in := use(code, g)
		x.change(&in)
		if got, err := a.Redeem(in); !errors.Is(err, x.want) || got != (Tokens{}) {
			t.Errorf("%s: %+v %v", what, got, err)
		}
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, nil))
	// 거절은 코드를 쓰지 않는다: 코드만 엿본 사람이 연결을 막지 못한다. OAuth 2.1의 앱은 돌아갈 주소와 자원을 다시 보내지 않을 수 있다
	in := use(code, g)
	in.ReturnTo, in.Resource = "", ""
	if _, err := a.Redeem(in); err != nil {
		t.Errorf("맞는 요청: %v", err)
	}
	// 앱의 코드는 60초. 컴퓨터의 로그인은 다른 기기에서 열고 주소를 옮겨 붙일 수 있어 5분이다
	for what, x := range map[string]struct {
		g    Grant
		life time.Duration
	}{"앱": {g, 60 * time.Second}, "컴퓨터": {deviceGrant(AccessRead, ""), 5 * time.Minute}} {
		early, late := allowed(t, a, "하영", x.g), allowed(t, a, "하영", x.g)
		c.t = c.t.Add(x.life - time.Millisecond)
		if _, err := a.Redeem(use(early, x.g)); err != nil {
			t.Errorf("%s %v 전: %v", what, x.life, err)
		}
		c.t = c.t.Add(time.Millisecond)
		if _, err := a.Redeem(use(late, x.g)); !errors.Is(err, errGrant) {
			t.Errorf("%s %v 뒤: %v", what, x.life, err)
		}
	}
	stopped := allowed(t, a, "하영", g)
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Redeem(use(stopped, g)); !errors.Is(err, errGrant) {
		t.Errorf("멈춘 계정: %v", err)
	}
}

func TestRedeem_확인값의_꼴이_아닌_검증값은_해시가_맞아도_거절한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	userWith(t, a, "하영", goodPassword)
	for verifier, want := range map[string]error{
		strings.Repeat("a", 42): errGrant, strings.Repeat("a", 43): nil, strings.Repeat("~", 128): nil, strings.Repeat("a", 129): errGrant,
		strings.Repeat("a", 43) + "+": errGrant, strings.Repeat("a", 43) + " ": errGrant, strings.Repeat("가", 43): errGrant, strings.Repeat("a", 43) + "\n": errGrant,
	} {
		g := appGrant(AccessRead)
		g.Challenge = challengeFor(verifier)
		in := use(allowed(t, a, "하영", g), g)
		in.Verifier = verifier
		if _, err := a.Redeem(in); !errors.Is(err, want) {
			t.Errorf("%q: %v, 바라는 것 %v", verifier, err, want)
		}
	}
}

func TestRedeem_두_번_쓴_코드는_만든_연결을_끊는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	_, other := connect(t, a, u.ID, "노트북")
	_, again := connect(t, a, u.ID, "다시 로그인할 컴퓨터")
	for name, g := range map[string]Grant{"앱": appGrant(AccessWrite), "컴퓨터": deviceGrant(AccessWrite, ""), "다시 로그인한 컴퓨터": deviceGrant(AccessWrite, again.ID)} {
		code := allowed(t, a, "하영", g)
		got, err := a.Redeem(use(code, g))
		if err != nil {
			t.Fatal(err)
		}
		// 코드만 아는 사람은 남의 연결을 끊지 못한다: 검증값까지 맞아야 두 번째 쓰기다
		wrong := use(code, g)
		wrong.Verifier = strings.Repeat("b", 43)
		if _, err := a.Redeem(wrong); !errors.Is(err, errGrant) || connection(t, a, u, got.Device) != "write" {
			t.Errorf("%s, 틀린 검증값: %v %s", name, err, connection(t, a, u, got.Device))
		}
		if again, err := a.Redeem(use(code, g)); !errors.Is(err, errGrant) || again != (Tokens{}) {
			t.Errorf("%s, 두 번째: %v", name, err)
		}
		if connection(t, a, u, got.Device) != "끊음" || connection(t, a, u, other) != "write" {
			t.Errorf("%s: %s, 다른 연결 %s", name, connection(t, a, u, got.Device), connection(t, a, u, other))
		}
		if _, err := a.Authenticate(got.Access); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: 기기로 통한다: %v", name, err)
		}
		if _, err := a.AuthenticateApp(got.Access); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: 앱으로 통한다: %v", name, err)
		}
		if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE what='grant.reused' AND device_id=?`, got.Device.ID); n != 1 {
			t.Errorf("%s: 까닭의 기록 %d", name, n)
		}
		if _, err := a.Redeem(use(code, g)); !errors.Is(err, errGrant) { // 이미 끊었어도 같은 답이다
			t.Errorf("%s, 세 번째: %v", name, err)
		}
	}
}

// 두 프로세스처럼 연결을 따로 두어 트랜잭션이 실제로 겹치게 한다.
func twoAccounts(t *testing.T) (a, b *Accounts, c *clock) {
	t.Helper()
	a, c, dir := newAccounts(t)
	b, err := OpenAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	b.Now = a.Now
	return a, b, c
}

// together runs every f at the same time and waits for them.
func together(fs ...func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, f := range fs {
		wg.Go(func() { <-start; f() })
	}
	close(start)
	wg.Wait()
}

func TestRedeem_함께_쓴_코드는_한_번만_토큰을_주고_연결을_남기지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	g := appGrant(AccessWrite)
	for range 10 {
		code := allowed(t, a, "하영", g)
		got, errs := make([]Tokens, 4), make([]error, 4)
		var fs []func()
		for i := range got {
			fs = append(fs, func() { got[i], errs[i] = []*Accounts{a, b}[i%2].Redeem(use(code, g)) })
		}
		together(fs...)
		won := 0
		for i, err := range errs {
			if err == nil {
				won++
				if _, err := a.AuthenticateApp(got[i].Access); !errors.Is(err, ErrUnauthorized) {
					t.Errorf("두 번 쓴 코드의 토큰이 통한다: %v", err)
				}
			} else if !errors.Is(err, errGrant) {
				t.Error(err)
			}
		}
		if won != 1 {
			t.Fatalf("토큰을 %d번 줬다", won)
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM devices WHERE user_id=? AND revoked_at=0`, u.ID); n != 0 {
		t.Errorf("남은 연결 %d", n)
	}
}

// 비밀번호를 새로 정하며 모두 끊으면, 겹쳐 쓴 허락 코드로도 연결이 남지 않는다.
func TestRedeem_비밀번호를_새로_정하기와_겹쳐도_연결이_남지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	g := appGrant(AccessWrite)
	for range 5 {
		code, reset := allowed(t, a, "하영", g), passwordCode(t, a, u.ID)
		var set, used error
		together(func() { set = a.SetPassword(reset, goodPassword, somewhere(), true) }, func() {
			time.Sleep(15 * time.Millisecond) // 비밀번호의 해시를 재는 동안
			_, used = b.Redeem(use(code, g))
		})
		if set != nil || used != nil && !errors.Is(used, errGrant) {
			t.Fatal(set, used)
		}
		if n := count(t, a, `SELECT COUNT(*) FROM devices WHERE user_id=? AND revoked_at=0`, u.ID); n != 0 {
			t.Fatalf("남은 연결 %d", n)
		}
	}
	// 연결을 두고 정해도 앞의 로그인에서 나온 코드는 끝난다
	code := allowed(t, a, "하영", g)
	if err := a.SetPassword(passwordCode(t, a, u.ID), goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Redeem(use(code, g)); !errors.Is(err, errGrant) {
		t.Errorf("앞의 비밀번호로 허락한 코드: %v", err)
	}
}

func TestRefresh_새_쌍을_주고_앞의_것은_60초_동안만_받는다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	first := connected(t, a, "하영", appGrant(AccessWrite))
	second := refreshed(t, a, first.Refresh)
	if second.Access == first.Access || second.Refresh == first.Refresh || second.Device.ID != first.Device.ID || second.Life != time.Hour {
		t.Fatalf("%+v", second)
	}
	c.t = c.t.Add(60*time.Second - time.Millisecond)
	third := refreshed(t, a, first.Refresh) // 답을 받지 못해 다시 보냈다
	for i, x := range []Tokens{first, second, third} {
		if _, err := a.AuthenticateApp(x.Access); err != nil {
			t.Errorf("%d번째 접속 토큰: %v", i+1, err)
		}
	}
	// 두 답 모두 이어서 갱신된다
	refreshed(t, a, second.Refresh)
	refreshed(t, a, third.Refresh)
	if connection(t, a, u, first.Device) != "write" {
		t.Fatal("연결이 끊겼다")
	}
	// 앞의 것을 다시 받은 때부터 60초를 새로 세지 않는다
	c.t = c.t.Add(time.Millisecond)
	if got, err := a.Refresh(first.Refresh, testApp); !errors.Is(err, errGrant) || got != (Tokens{}) {
		t.Errorf("60초 뒤: %v", err)
	}
	if connection(t, a, u, first.Device) != "끊음" {
		t.Error("옛 갱신 토큰이 다시 왔는데 연결이 남았다")
	}
	for i, x := range []Tokens{first, second, third} {
		if _, err := a.AuthenticateApp(x.Access); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%d번째 접속 토큰이 끊은 뒤에도 통한다: %v", i+1, err)
		}
		if _, err := a.Refresh(x.Refresh, testApp); !errors.Is(err, errGrant) {
			t.Errorf("%d번째 갱신 토큰: %v", i+1, err)
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE what IN ('grant.reused','device.revoked') AND device_id=?`, first.Device.ID); n != 2 {
		t.Errorf("기록 %d", n)
	}
}

func TestRefresh_쓰지_않은_채_90일이_지나면_끝난다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	used, idle := connected(t, a, "하영", appGrant(AccessRead)), connected(t, a, "하영", appGrant(AccessRead))
	c.t = c.t.Add(90*24*time.Hour - time.Millisecond)
	used = refreshed(t, a, used.Refresh) // 쓸 때마다 90일을 새로 센다
	c.t = c.t.Add(time.Millisecond)
	if _, err := a.Refresh(idle.Refresh, testApp); !errors.Is(err, errGrant) {
		t.Errorf("90일 뒤: %v", err)
	}
	c.t = c.t.Add(89 * 24 * time.Hour)
	refreshed(t, a, used.Refresh)
	if connection(t, a, u, idle.Device) != "read" { // 만료는 재사용이 아니다
		t.Error("만료된 토큰이 연결을 끊었다")
	}
}

// 앱은 토큰만 바꾸고 오래 쉬기도 한다. 연결 목록의 마지막 사용이 그것도 말해야 쓰지 않는 연결을 가려낼 수 있다.
func TestRefresh_연결을_쓴_때로_적힌다(t *testing.T) {
	a, c, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	first, other := connected(t, a, "하영", appGrant(AccessRead)), connected(t, a, "하영", appGrant(AccessRead))
	made := c.t.UnixMilli()
	c.t = c.t.Add(3 * time.Hour)
	got := refreshed(t, a, first.Refresh)
	if got.Device.UsedAt != c.t.UnixMilli() {
		t.Errorf("답의 마지막 사용 %d, 바라는 것 %d", got.Device.UsedAt, c.t.UnixMilli())
	}
	ds, err := a.Devices(u.ID)
	if err != nil || len(ds) != 2 {
		t.Fatalf("%+v %v", ds, err)
	}
	for _, d := range ds {
		want := made
		if d.ID == first.Device.ID {
			want = c.t.UnixMilli()
		} else if d.ID != other.Device.ID {
			t.Errorf("모르는 연결 %s", d.ID)
		}
		if d.UsedAt != want || d.CreatedAt != made {
			t.Errorf("%s: 마지막 사용 %d, 바라는 것 %d", d.ID, d.UsedAt, want)
		}
	}
}

func TestRefresh_다른_것은_받지_않고_아무것도_바꾸지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	addUser(t, a, "관리자") // 첫 계정은 마지막 관리자라 멈출 수 없다
	u := userWith(t, a, "하영", goodPassword)
	device, _ := connect(t, a, u.ID, "노트북")
	got := connected(t, a, "하영", appGrant(AccessWrite))
	before := rowsOf(t, a.db, nil)
	for what, x := range map[string][2]string{"접속 토큰": {got.Access, testApp}, "기기 토큰": {device, cloudapi.LoginClient}, "빈 것": {"", testApp},
		"없는 토큰": {got.Refresh + "x", testApp}, "다른 앱": {got.Refresh, "other-app"}, "앱 없음": {got.Refresh, ""}} {
		if _, err := a.Refresh(x[0], x[1]); !errors.Is(err, errGrant) {
			t.Errorf("%s: %v", what, err)
		}
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, nil))
	if err := a.SetDisabled(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Refresh(got.Refresh, testApp); !errors.Is(err, errGrant) {
		t.Errorf("멈춘 계정: %v", err)
	}
	if err := a.SetDisabled(u.ID, false); err != nil {
		t.Fatal(err)
	}
	refreshed(t, a, got.Refresh) // 멈춘 동안의 거절은 토큰을 쓰지 않았다
}

// claude.ai는 갱신을 동시에 둘 보내기도 한다: 두 답이 모두 통하고 연결이 남아야 한다.
func TestRefresh_동시에_둘을_보내도_둘_다_통한다(t *testing.T) {
	a, b, c := twoAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	now := connected(t, a, "하영", appGrant(AccessWrite))
	for range 20 {
		var x, y Tokens
		var e1, e2 error
		together(func() { x, e1 = a.Refresh(now.Refresh, testApp) }, func() { y, e2 = b.Refresh(now.Refresh, testApp) })
		if e1 != nil || e2 != nil || x.Refresh == y.Refresh || x.Access == y.Access {
			t.Fatalf("%v %v", e1, e2)
		}
		for _, got := range []Tokens{x, y} {
			if _, err := a.AuthenticateApp(got.Access); err != nil {
				t.Fatal(err)
			}
		}
		refreshed(t, a, y.Refresh)
		c.t = c.t.Add(2 * time.Minute) // 앱은 둘 가운데 하나만 이어 쓴다
		now = refreshed(t, a, x.Refresh)
	}
	if connection(t, a, u, now.Device) != "write" {
		t.Error("연결이 끊겼다")
	}
}

func TestRefresh_끊기와_겹쳐도_끊은_뒤에는_어떤_토큰도_통하지_않는다(t *testing.T) {
	a, b, _ := twoAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	cut := 0 // 갱신이 이어지는 도중에 끊긴 횟수
	for range 15 {
		now := connected(t, a, "하영", appGrant(AccessWrite))
		all := []Tokens{now}
		var ended error
		together(func() {
			for range 60 {
				next, err := a.Refresh(all[len(all)-1].Refresh, testApp)
				if err != nil {
					if !errors.Is(err, errGrant) {
						t.Error(err)
					}
					if len(all) > 1 {
						cut++
					}
					return
				}
				all = append(all, next)
				time.Sleep(200 * time.Microsecond) // 쉬지 않으면 끊기가 쓰기 잠금을 얻지 못하고 밀린다
			}
		}, func() { time.Sleep(3 * time.Millisecond); ended = b.Revoke(u.ID, now.Device.ID) })
		if ended != nil {
			t.Fatal(ended)
		}
		for _, x := range all {
			if _, err := a.AuthenticateApp(x.Access); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("끊은 뒤에 통한다: %v", err)
			}
			if _, err := a.Refresh(x.Refresh, testApp); !errors.Is(err, errGrant) {
				t.Fatalf("끊은 뒤에 갱신된다: %v", err)
			}
		}
	}
	if cut == 0 {
		t.Error("겹치지 않았다")
	}
}

func TestGrants_다시_로그인한_컴퓨터는_같은_연결로_이어진다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	old, d := connect(t, a, u.ID, "노트북")
	for _, revokeFirst := range []bool{false, true} {
		if revokeFirst {
			if err := a.Revoke(u.ID, d.ID); err != nil {
				t.Fatal(err)
			}
		}
		id := Identity{User: u.ID, Space: u.Space, Device: d.ID, Kind: KindDevice, Access: AccessWrite}
		var made string
		if !revokeFirst {
			var err error
			if made, _, err = a.CodeFrom(id, AccessWrite); err != nil {
				t.Fatal(err)
			}
		}
		code := allowed(t, a, "하영", deviceGrant(AccessRead, d.ID))
		if state := connection(t, a, u, d); state != map[bool]string{false: "write", true: "끊음"}[revokeFirst] {
			t.Errorf("코드를 쓰기 전에 바뀌었다: %s", state)
		}
		got, err := a.Redeem(use(code, deviceGrant(AccessRead, d.ID)))
		if err != nil {
			t.Fatal(err)
		}
		if got.Device.ID != d.ID || got.Device.Name != "새 컴퓨터" || got.Refresh != "" || got.Life != 0 || !strings.HasPrefix(got.Access, tokenPrefix) || got.User != u.ID {
			t.Errorf("%+v", got)
		}
		if now, err := a.Authenticate(got.Access); err != nil || now != (Identity{u.ID, u.Space, d.ID, KindDevice, AccessRead}) {
			t.Errorf("%+v %v", now, err)
		}
		if _, err := a.Authenticate(old); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("앞의 토큰: %v", err)
		}
		if made != "" {
			if _, _, err := a.Connect(made, "몰래"); !errors.Is(err, ErrBadCode) {
				t.Errorf("앞의 토큰으로 만든 연결 코드: %v", err)
			}
		}
		old = got.Access
		if err := a.SetAccess(u.ID, d.ID, AccessWrite); err != nil {
			t.Fatal(err)
		}
	}
	if ds, err := a.Devices(u.ID); err != nil || len(ds) != 1 {
		t.Errorf("연결이 늘었다: %+v %v", ds, err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM audit WHERE what='device.renewed' AND device_id=?`, d.ID); n != 2 {
		t.Errorf("기록 %d", n)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM app_tokens`); n != 0 {
		t.Errorf("컴퓨터에 앱 토큰을 줬다: %d", n)
	}
}

func TestAllow_남의_연결과_없는_연결과_앱은_똑같이_거절한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u, other := userWith(t, a, "하영", goodPassword), addUser(t, a, "민")
	_, theirs := connect(t, a, other.ID, "민의 노트북")
	app := connected(t, a, "하영", appGrant(AccessRead))
	for what, id := range map[string]string{"남의 것": theirs.ID, "없는 것": "d-none", "앱": app.Device.ID} {
		if _, err := allow(t, a, "하영", deviceGrant(AccessWrite, id)); !errors.Is(err, ErrNoDevice) {
			t.Errorf("%s: %v", what, err)
		}
	}
	// 앱은 있던 연결을 잇지 못한다
	_, mine := connect(t, a, u.ID, "노트북")
	g := appGrant(AccessWrite)
	g.Connection = mine.ID
	if _, err := allow(t, a, "하영", g); !errors.Is(err, ErrNoDevice) {
		t.Errorf("앱이 기기를 이었다: %v", err)
	}
	if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE used_at=0`); n != 0 {
		t.Errorf("거절한 허락의 코드 %d", n)
	}
	for what, change := range map[string]func(*Grant){"빈 이름": func(g *Grant) { g.Name = " " }, "긴 이름": func(g *Grant) { g.Name = strings.Repeat("가", 65) }} {
		g := appGrant(AccessRead)
		change(&g)
		if _, err := allow(t, a, "하영", g); !errors.Is(err, ErrBadName) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := allow(t, a, "하영", appGrant("admin")); !errors.Is(err, ErrBadAccess) {
		t.Errorf("모르는 권한: %v", err)
	}
}

// 허락한 뒤 코드를 쓰기 전에 사람이 그 연결을 끊거나 낮추면, 나중에 한 일이 이긴다.
func TestRedeem_허락한_뒤에_끊거나_낮춘_연결을_되살리지_않는다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	for want, change := range map[string]func(d Device) error{
		"끊음":   func(d Device) error { return a.Revoke(u.ID, d.ID) },
		"read": func(d Device) error { return a.SetAccess(u.ID, d.ID, AccessRead) },
	} {
		_, d := connect(t, a, u.ID, "노트북")
		g := deviceGrant(AccessWrite, d.ID)
		code := allowed(t, a, "하영", g)
		if err := change(d); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Redeem(use(code, g)); !errors.Is(err, errGrant) {
			t.Errorf("%s: %v", want, err)
		}
		if got := connection(t, a, u, d); got != want {
			t.Errorf("%s, 바라는 것 %s", got, want)
		}
	}
}

// 다시 로그인한 뒤에 앞의 코드가 다시 와도, 새 로그인으로 이은 연결은 끊지 않는다.
func TestRedeem_앞의_코드는_뒤에_다시_이은_연결을_끊지_못한다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	g := deviceGrant(AccessWrite, "")
	first := allowed(t, a, "하영", g)
	got, err := a.Redeem(use(first, g))
	if err != nil {
		t.Fatal(err)
	}
	again := deviceGrant(AccessWrite, got.Device.ID)
	connected(t, a, "하영", again)
	if _, err := a.Redeem(use(first, g)); !errors.Is(err, errGrant) || connection(t, a, u, got.Device) != "write" {
		t.Errorf("%v %s", err, connection(t, a, u, got.Device))
	}
}

func TestEndToken_갱신_토큰은_연결을_접속_토큰은_자기만_끝낸다(t *testing.T) {
	a, _, _ := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	got := connected(t, a, "하영", appGrant(AccessWrite))
	before := rowsOf(t, a.db, nil)
	if err := a.EndToken("omr_unknown", testApp); err != nil { // 없는 토큰은 이미 끝난 것이다
		t.Error(err)
	}
	for _, token := range []string{got.Access, got.Refresh} {
		if err := a.EndToken(token, "other-app"); !errors.Is(err, errGrant) {
			t.Errorf("다른 앱: %v", err)
		}
	}
	sameRows(t, "거절", before, rowsOf(t, a.db, nil))
	if err := a.EndToken(got.Access, testApp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AuthenticateApp(got.Access); !errors.Is(err, ErrUnauthorized) || connection(t, a, u, got.Device) != "write" {
		t.Errorf("%v %s", err, connection(t, a, u, got.Device))
	}
	next := refreshed(t, a, got.Refresh)
	for range 2 { // 두 번 보내도 된다
		if err := a.EndToken(next.Refresh, testApp); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.AuthenticateApp(next.Access); !errors.Is(err, ErrUnauthorized) || connection(t, a, u, got.Device) != "끊음" {
		t.Errorf("%v %s", err, connection(t, a, u, got.Device))
	}
}

func TestUpkeep_끝난_토큰과_코드는_자기_기한이_지난_줄만_지운다(t *testing.T) {
	a, c, dir := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	g := appGrant(AccessRead)
	code := allowed(t, a, "하영", g)
	allowed(t, a, "하영", g)
	first, err := a.Redeem(use(code, g))
	if err != nil {
		t.Fatal(err)
	}
	refreshed(t, a, first.Refresh)
	c.t = c.t.Add(time.Hour)
	s := New(dir, a, nil)
	drop := func(tokens, codes int) { // 서버의 돌보기가 지운다
		t.Helper()
		s.upkeep(t.Context(), 0)
		if n, m := count(t, a, `SELECT COUNT(*) FROM app_tokens`), count(t, a, `SELECT COUNT(*) FROM auth_codes`); n != tokens || m != codes {
			t.Errorf("토큰 %d 코드 %d, 바라는 것 %d %d", n, m, tokens, codes)
		}
	}
	drop(2, 2) // 접속 토큰만 끝났다. 코드는 두 번째 쓰기를 알아채려고 하루 더 둔다
	if _, err := a.Refresh(first.Refresh, testApp); !errors.Is(err, errGrant) || connection(t, a, u, first.Device) != "끊음" {
		t.Errorf("정리한 뒤의 재사용을 알아채지 못했다: %v", err)
	}
	c.t = c.t.Add(24 * time.Hour)
	drop(2, 0)
	c.t = c.t.Add(90 * 24 * time.Hour)
	drop(0, 0)
}

func TestGrants_코드와_토큰과_검증값이_파일과_오류에_없다(t *testing.T) {
	a, _, dir := newAccounts(t)
	u := userWith(t, a, "하영", goodPassword)
	g, cli := appGrant(AccessRead), deviceGrant(AccessRead, "")
	code, unused, login := allowed(t, a, "하영", g), allowed(t, a, "하영", g), allowed(t, a, "하영", cli)
	first, err := a.Redeem(use(code, g))
	if err != nil {
		t.Fatal(err)
	}
	next := refreshed(t, a, first.Refresh)
	device, err := a.Redeem(use(login, cli))
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{code, unused, login, first.Access, first.Refresh, next.Access, next.Refresh, device.Access, testVerifier}
	for _, s := range slices.Clone(secrets[:8]) {
		secrets = append(secrets, s[4:]) // 앞머리를 뺀 것
	}
	_, bad := a.Redeem(use(code, cli))
	_, replayed := a.Redeem(use(code, g))
	_, revoked := a.Refresh(next.Refresh, testApp)
	said := fmt.Sprintf("%+v %#v %+v %+v", bad, replayed, revoked, a.EndToken(device.Access, testApp))
	files, err := filepath.Glob(filepath.Join(dir, "server.db*"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) || strings.Contains(said, s) {
				t.Errorf("%s나 오류에 비밀값이 있다", filepath.Base(f))
			}
		}
	}
	if n := count(t, a, `SELECT COUNT(*) FROM auth_codes WHERE code_hash=? AND user_id=?`, hashOf(unused), u.ID); n != 1 {
		t.Errorf("해시로 남은 코드 %d", n)
	}
}

// 0.27.0에서 올린 계정 DB에서도 그때의 기기가 로그인으로 이어지고 앱이 연결된다.
func TestGrants_올린_계정_DB에서도_된다(t *testing.T) {
	a, err := UpgradeAccounts(oldAccounts(t))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.SetPassword(passwordCode(t, a, oldUser), goodPassword, somewhere(), false); err != nil {
		t.Fatal(err)
	}
	old, err := a.Authenticate(oldToken)
	if err != nil {
		t.Fatal(err)
	}
	got := connected(t, a, "하영", deviceGrant(AccessWrite, old.Device))
	if id, err := a.Authenticate(got.Access); err != nil || id != old {
		t.Errorf("%+v %v, 바라는 것 %+v", id, err, old)
	}
	app := connected(t, a, "하영", appGrant(AccessRead))
	if _, err := a.AuthenticateApp(refreshed(t, a, app.Refresh).Access); err != nil {
		t.Error(err)
	}
}
