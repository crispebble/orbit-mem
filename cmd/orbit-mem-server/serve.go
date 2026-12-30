package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
)

// noPublicURL is the --public-url of a server without pages.
const noPublicURL = "none"

// findWait is how long a server that was used at an IP address waits for this computer to have one: at boot it may start before
// the network does.
var findWait = 10 * time.Second

// cmdServe answers the devices until the process is told to end.
func cmdServe(a *app, o options, _ []string) error {
	if o.data == "" {
		return i18n.Errorf("server.err.no_data", dataEnv)
	}
	if (o.cert == "") != (o.key == "") {
		return i18n.Errorf("server.err.tls_pair")
	}
	if o.keep < 0 {
		return i18n.Errorf("server.err.backup_keep")
	}
	// 포트를 잡고 계정 DB를 올리기 전에 끝낸다
	if o.publicURL != "" && o.publicURL != noPublicURL {
		if _, err := server.ParsePublicURL(o.publicURL); err != nil {
			return err
		}
	}
	if _, err := trustedApps(o); err != nil {
		return err
	}
	if _, err := trustedProxies(o); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return listenAndServe(ctx, a, o)
}

// trustedProxies are the ones given with --trusted-proxy.
func trustedProxies(o options) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, text := range o.proxies {
		p, err := server.ParseProxy(text)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// trustedApps are the apps given with --app and --app-id, beside the ones the server knows.
func trustedApps(o options) ([]server.App, error) {
	var out []server.App
	for _, given := range []struct {
		texts []string
		parse func(string) (server.App, error)
	}{{o.apps, server.ParseApp}, {o.appIDs, server.ParseAppID}} {
		for _, text := range given.texts {
			a, err := given.parse(text)
			if err != nil {
				return nil, err
			}
			out = append(out, a)
		}
	}
	return out, nil
}

// listenAndServe serves until ctx ends, at the address decided from the options and the data folder (server.Decide). 계정 DB는
// 포트를 잡은 뒤에 연다: 옛 버전의 서버가 그 포트에서 아직 돌면 여기서 끝나고, 그 서버가 쓰는 파일을 올리지 않는다. 그 전에는
// 읽기만 한다(server.Look).
func listenAndServe(ctx context.Context, a *app, o options) error {
	was, err := server.Look(o.data)
	if err != nil {
		return err
	}
	l, d, err := listen(ctx, a, o, was)
	if err != nil {
		if ctx.Err() != nil { // 망을 기다리다 끝내라는 신호를 받았다
			return nil
		}
		return err
	}
	defer l.Close()
	s, err := server.UpgradeAccounts(o.data)
	if err != nil {
		return err
	}
	defer s.Close()
	if n := s.Renamed(); n > 0 { // 이름은 기록에 적지 않는다
		fmt.Fprintln(a.stderr, i18n.T("server.upgrade.renamed", n))
	}
	tidyGone(a, s)
	if none, err := s.LacksAdmin(); err != nil {
		return err
	} else if none {
		fmt.Fprintln(a.stderr, i18n.T("server.admin.none"))
	}
	noteAddress(a, s, was, d)
	fmt.Fprintln(a.stderr, i18n.T("server.listening", l.Addr().String()))
	return serve(ctx, a, s, o, d, l)
}

// listen decides the address and takes its port. A --listen is taken as it was given, before the address is decided: with port 0 or
// a name of a port only the bound listener tells the port people open.
func listen(ctx context.Context, a *app, o options, was server.Standing) (net.Listener, server.Decision, error) {
	in := server.AddressOptions{Listen: o.listen, PublicURL: o.publicURL, TLS: o.cert != ""}
	var l net.Listener
	if o.listen != "" {
		var err error
		if l, err = net.Listen("tcp", o.listen); err != nil {
			return nil, server.Decision{}, err
		}
		_, port, _ := net.SplitHostPort(o.listen) // 들었으니 읽힌다
		if n, err := strconv.Atoi(port); err != nil || n == 0 {
			in.Listen = l.Addr().String()
		}
	}
	d, err := decide(ctx, a, in, was)
	if err == nil && l == nil {
		l, err = net.Listen("tcp", d.Listen)
	}
	if err != nil {
		if l != nil {
			l.Close()
		}
		return nil, server.Decision{}, err
	}
	return l, d, nil
}

// decide is server.Decide that waits findWait for the network. Its end without an IP address is an error, not localhost: systemd or
// Docker starts the server again.
func decide(ctx context.Context, a *app, in server.AddressOptions, was server.Standing) (server.Decision, error) {
	find := a.findIP
	if find == nil {
		find = server.FindIP
	}
	for end := time.Now().Add(findWait); ; {
		d, err := server.Decide(in, was, find)
		if !errors.Is(err, server.ErrNoIP) {
			return d, err
		}
		if !time.Now().Before(end) {
			return server.Decision{}, i18n.Errorf("server.err.no_ip", was.Address)
		}
		select {
		case <-ctx.Done():
			return server.Decision{}, ctx.Err()
		case <-time.After(findWait / 20):
		}
	}
}

// noteAddress writes the address down, for the commands that make links and for the next start, and tells what changed since the
// last one. 적지 못해도 서버는 켠다: 디스크가 찬 서버도 찾기와 읽기는 해야 한다.
func noteAddress(a *app, s *server.Accounts, was server.Standing, d server.Decision) {
	address := ""
	if d.Public != nil {
		address = d.Public.String()
	}
	if err := s.SaveSettings(func(set *server.Settings) { set.Address, set.AddressFrom = address, d.From }); err != nil {
		fmt.Fprintln(a.stderr, i18n.T("server.address.unsaved", err))
	}
	if d.Was != "" {
		fmt.Fprintln(a.stderr, i18n.T("server.address.moved", d.Was, address, address))
	}
	if from, to := kindOf(was.Address), kindOf(address); was.From != "" && from != to {
		fmt.Fprintln(a.stderr, i18n.T("server.address.kind", from, to))
	}
}

// kindOf is the kind of a public address: https, http, or that there is none. 이것이 바뀌면 쿠키, Host 확인, 손님의 주소를 읽는 법이
// 함께 바뀐다.
func kindOf(address string) string {
	if kind, _, ok := strings.Cut(address, "://"); ok {
		return kind
	}
	return i18n.T("server.address.none")
}

// tidyGone ends the deletions of accounts that stopped midway. What it cannot do does not stop the server: user delete and
// the next start try again.
func tidyGone(a *app, s *server.Accounts) {
	gone, err := s.TidyGone()
	if err != nil {
		fmt.Fprintln(a.stderr, i18n.T("server.gone.failed", err))
	}
	for _, kept := range gone.Kept {
		fmt.Fprintln(a.stderr, i18n.T("server.gone.kept", kept))
	}
}

// serve answers at l until ctx ends. d has the address people open; without one the server has no pages and no first setup.
func serve(ctx context.Context, a *app, s *server.Accounts, o options, d server.Decision, l net.Listener) error {
	lang := i18n.Current() // 사람이 읽는 기록은 그 사람의 언어로 쓴다
	i18n.Set(i18n.KO)      // 도구의 답은 AI가 읽는다: MCP 서버처럼 언어 설정과 무관하게 한국어다
	logs := log.New(a.stderr, "", log.LstdFlags|log.LUTC)
	apps, err := trustedApps(o)
	if err != nil {
		return err
	}
	proxies, err := trustedProxies(o)
	if err != nil {
		return err
	}
	opts := []server.Option{server.WithPublicURL(d.Public), server.WithSetup(), server.WithTrustedProxies(proxies...), server.WithApps(apps...), server.WithLang(lang)}
	if d.From == server.FromFound { // 사람이 준 주소가 아니라 이 컴퓨터의 것이다: 앞에 아무것도 없다
		opts = append(opts, server.WithoutProxy())
	}
	if o.noApps {
		opts = append(opts, server.WithoutApps())
	}
	h := server.New(o.data, s, logs, opts...)
	h.WarnDisk()
	opened, err := h.Open() // 5분은 여기서부터 센다: 요청은 바로 뒤에 받는다
	if err != nil {
		return err
	}
	if opened.Halted {
		fmt.Fprintln(a.stderr, i18n.TIn(lang, "server.setup.halted", o.data))
	}
	if opened.Link != "" { // 코드가 나오는 곳은 이 한 줄뿐이다. deploy/start.sh가 마지막 링크 줄을 읽는다
		if _, err := fmt.Fprintln(a.stdout, i18n.TIn(lang, "server.setup.link", opened.Link)); err != nil {
			return err
		}
	}
	srv := &http.Server{Handler: h, ErrorLog: logs, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	keeping, stopKeeping := context.WithCancel(ctx)
	kept := make(chan struct{})
	go func() { defer close(kept); h.Upkeep(keeping, o.keep) }()
	defer func() { stopKeeping(); <-kept }() // 사본을 쓰다가 끝나지 않는다
	ended := make(chan error, 1)
	go func() {
		if o.cert != "" {
			ended <- srv.ServeTLS(l, o.cert, o.key)
		} else {
			ended <- srv.Serve(l)
		}
	}()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
	}
	end, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = srv.Shutdown(end)
	h.Wait()
	if errors.Is(err, context.DeadlineExceeded) {
		return nil // 오래 받는 기기를 끊었을 뿐이다: 다음에 이어 받는다
	}
	return err
}
