package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// loginWait is how long the login waits for the person (tests shorten it).
var loginWait = 10 * time.Minute

// openBrowser shows address in the person's browser, and fails where there is none to show it in. Tests replace it.
var openBrowser = func(address string) error {
	argv := browserCommand(runtime.GOOS, os.Getenv, address)
	if argv == nil {
		return errors.New("no browser")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if runtime.GOOS != "windows" {
		detach(cmd) // 여기서 누른 Ctrl-C가 브라우저까지 끝내지 않는다
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// browserCommand is the program and arguments that open address, or nil where the person has no browser at this
// computer: over SSH, or a Unix without a display. No shell reads the address.
func browserCommand(goos string, env func(string) string, address string) []string {
	switch {
	case env("SSH_CONNECTION") != "" || env("SSH_TTY") != "":
		return nil
	case goos == "darwin":
		return []string{"open", address}
	case goos == "windows":
		return []string{"rundll32", "url.dll,FileProtocolHandler", address}
	case env("DISPLAY") == "" && env("WAYLAND_DISPLAY") == "":
		return nil
	}
	return []string{"xdg-open", address}
}

// cmdLogin connects this device to a server by the person's login in a browser, or logs a connected one in again. With
// another address than the connected one it moves the connection there, which only a server that knows it allows.
func cmdLogin(a *app, args []string) error {
	fs := a.flags("login")
	name := fs.String("name", "", i18n.T("flag.login.name"))
	noBrowser := fs.Bool("no-browser", false, i18n.T("flag.login.no_browser"))
	allowHTTP := fs.Bool("allow-http", false, i18n.T("flag.cloud.allow_http"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errUsage
	}
	d := cloudDir()
	was, again, err := d.Account()
	if err != nil {
		return err
	}
	address := was.URL
	if len(pos) == 1 {
		if address, err = cloud.CleanURL(pos[0]); err != nil {
			return err
		}
	} else if !again {
		return i18n.Errorf("cli.cloud.err.no_address")
	}
	moving := again && !cloud.SameServer(was.URL, address)
	keys := newTyped(a.stdin)
	defer keys.close()
	ctx, cancel := signalContext()
	defer cancel()
	if err := a.allowHTTP(ctx, keys, address, *allowHTTP); err != nil {
		return err
	}
	ask, end := context.WithTimeout(ctx, cloudAskWait)
	defer end()
	server, err := cloud.Client{URL: address}.Discover(ask)
	switch {
	case ctx.Err() != nil:
		return i18n.Errorf("cli.cloud.login.stopped")
	case errors.Is(err, cloud.ErrNoLogin) && moving: // 그 오류의 글은 연결한 컴퓨터가 쓸 수 없는 connect를 말한다
		return i18n.Errorf("cli.cloud.login.move_no_login", address, was.URL, address)
	case err != nil && moving: // 옮기려던 것이라 끊으라고 하지 않는다
		return i18n.Errorf("cli.cloud.login.move_failed", err, was.URL)
	case errors.Is(err, cloud.ErrNoLogin) && again: // connect는 연결된 컴퓨터를 받지 않는다
		return i18n.Errorf("cli.cloud.login.none_connected", err)
	case errors.Is(err, cloud.ErrNotPublic) && again:
		return i18n.Errorf("cli.cloud.login.not_public_connected", err, was.URL)
	case err != nil:
		return err
	}
	suggested := *name
	if again {
		if *name != "" { // 서버의 화면은 있던 연결의 이름에서 시작한다
			fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.name_kept"))
		}
		suggested = was.Name
	}
	var before cloud.Before
	if !again {
		if before, err = d.EndBefore(ask, address); ctx.Err() != nil {
			return i18n.Errorf("cli.cloud.login.stopped")
		} else if err != nil {
			return err
		}
	}
	suggested = deviceName(suggested, before)
	login, err := server.Listen(was.Device, before.Device, suggested)
	if err != nil {
		return err
	}
	defer login.Close()
	answer, err := a.awaitLogin(ctx, login, *noBrowser, keys)
	switch {
	case ctx.Err() != nil:
		return i18n.Errorf("cli.cloud.login.stopped")
	case errors.Is(err, context.DeadlineExceeded):
		return i18n.Errorf("cli.cloud.login.timeout", int(loginWait.Minutes()))
	case err != nil:
		return err
	case answer.Error == "access_denied" && moving: // 모르는 연결도 이 답이다
		return unsentKept(d, i18n.Errorf("cli.cloud.login.denied_move", was.URL))
	case answer.Error == "access_denied" && again: // 취소, 다른 계정, 모르는 연결이 같은 답이다
		return unsentKept(d, i18n.Errorf("cli.cloud.login.denied_again"))
	case answer.Error == "access_denied":
		return i18n.Errorf("cli.cloud.login.denied")
	case answer.Error != "" && answer.Name() == "": // 붙인 주소의 아무 글이나 보이지 않는다
		return i18n.Errorf("cli.cloud.login.refused_unnamed")
	case answer.Error != "":
		return i18n.Errorf("cli.cloud.login.refused", answer.Name())
	}

	// 코드를 보낸 뒤에는 Ctrl-C로 끊지 않는다: 서버는 앞의 토큰을 끝냈는데 새것을 받지 못한 채가 된다.
	trade, done := context.WithTimeout(context.WithoutCancel(ctx), cloudAskWait)
	defer done()
	var out cloudapi.LoginOut
	sent := false
	logIn := d.LogIn
	if moving {
		logIn = func(asked string, redeem func() (cloud.Account, error)) (cloud.Account, error) {
			return d.Move(context.WithoutCancel(ctx), asked, redeem)
		}
	}
	kept, err := logIn(was.Device, func() (cloud.Account, error) {
		// 잠금을 기다리는 동안 그만두었으면 코드를 보내지 않는다
		if err := ctx.Err(); err != nil {
			return cloud.Account{}, err
		}
		sent = true
		var err error
		out, err = login.Redeem(trade, answer.Code)
		return cloud.Account{URL: address, Token: out.Token, Device: out.Device, Name: cmp.Or(out.Name, suggested), User: out.Account,
			ConnectedAt: time.Now().UnixMilli()}, err
	})
	login.Close()
	switch {
	case err != nil && !sent && ctx.Err() != nil:
		return i18n.Errorf("cli.cloud.login.stopped")
	case errors.Is(err, cloud.ErrBusy):
		return i18n.Errorf("cli.cloud.err.busy")
	// 확인하지 못한 새 토큰은 끊지 않는다: 남의 서버면 거기에는 우리 것이 없고, 같은 서버면 끊는 것이 연결을 끝낸다
	case errors.Is(err, cloud.ErrNotSameServer):
		return unsentKept(d, i18n.Errorf("cli.cloud.login.unverified_move", err, was.URL, address))
	case errors.Is(err, cloud.ErrUnchecked):
		return i18n.Errorf("cli.cloud.login.unchecked_move", err, address)
	case errors.Is(err, cloud.ErrNotKept) && moving:
		return i18n.Errorf("cli.cloud.login.not_kept_move", err, string(d), address)
	case errors.Is(err, cloud.ErrNotKept) && again: // 연결을 끊지 않는다: 다시 로그인하면 같은 연결이 이어진다
		return i18n.Errorf("cli.cloud.login.not_kept_again", err, string(d))
	case errors.Is(err, cloud.ErrNotKept), errors.Is(err, cloud.ErrOtherConnection): // 아무도 못 쓰는 토큰을 남기지 않는다
		if rerr := (cloud.Client{URL: address, Token: kept.Token}).Revoke(trade, kept.Device); rerr != nil {
			fmt.Fprintln(a.stderr, i18n.T("cli.cloud.token_left", kept.Device, rerr))
		}
		return unsentKept(d, err)
	case errors.Is(err, cloud.ErrLostAnswer) && moving:
		return i18n.Errorf("cli.cloud.login.lost_move", err, address)
	case errors.Is(err, cloud.ErrLostAnswer) && again: // 코드를 다시 보내지 않는다: 두 번째의 바른 쓰기는 연결을 끊는다
		return i18n.Errorf("cli.cloud.login.lost_again", err)
	case errors.Is(err, cloud.ErrLostAnswer):
		return i18n.Errorf("cli.cloud.login.lost", err)
	case errors.Is(err, cloud.ErrLoginChanged):
		return err
	case err != nil && moving:
		return i18n.Errorf("cli.cloud.login.no_token_move", err, address)
	case err != nil:
		return i18n.Errorf("cli.cloud.login.no_token", err)
	}
	if err := d.KeepAccess(kept.Device, out.Access); err != nil {
		return err
	}
	switch {
	case moving:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.login.moved", was.URL, kept.URL))
	case again:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.login.again", kept.URL))
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.connected", kept.URL, kept.Name))
	}
	if d.ReadOnly() { // 다시 연결하면 읽기 전용이 기본이라 남은 것이 나가지 않는다
		if left, err := d.Unsent(); err == nil && left.Words() != "" {
			fmt.Fprintln(a.stdout, i18n.T("cli.cloud.login.unsent_read_only", left.Words(), kept.URL))
		}
	}
	return a.afterConnect(ctx, d, out.Schema, keys)
}

// awaitLogin shows the person where to log in and waits for the answer: the browser's, or, on a terminal, the address
// they paste.
func (a *app) awaitLogin(ctx context.Context, login *cloud.Login, noBrowser bool, keys *typed) (cloud.Answer, error) {
	opened := !noBrowser && openBrowser(login.URL()) == nil
	if opened {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.opening"))
	} else {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.open_yourself"))
	}
	fmt.Fprintln(a.stderr, "\n  "+login.URL()+"\n")
	ctx, cancel := context.WithTimeout(ctx, loginWait)
	defer cancel()
	var lines <-chan string
	if stdinIsTerminal(a.stdin) {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.paste"))
		lines = keys.all()
	} else if !opened {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.same_computer"))
	}
	fmt.Fprintln(a.stderr, i18n.T("cli.cloud.login.waiting", int(loginWait.Minutes())))
	return login.Wait(ctx, lines, func(err error) { fmt.Fprintln(a.stderr, err) })
}
