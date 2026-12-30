package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/server"
)

const defaultListen = "127.0.0.1:8377"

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
	if _, err := publicURL(o); err != nil { // 포트를 잡고 계정 DB를 올리기 전에 끝낸다
		return err
	}
	if _, err := trustedApps(o); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return listenAndServe(ctx, a, o)
}

// publicURL is the public address given with --public-url, nil when none was.
func publicURL(o options) (*server.PublicURL, error) {
	if o.publicURL == "" {
		return nil, nil
	}
	return server.ParsePublicURL(o.publicURL)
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

// listenAndServe serves at o.listen until ctx ends. 계정 DB는 포트를 잡은 뒤에 연다: 옛 버전의 서버가 그 포트에서 아직 돌면
// 여기서 끝나고, 그 서버가 쓰는 파일을 올리지 않는다.
func listenAndServe(ctx context.Context, a *app, o options) error {
	l, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	s, err := server.UpgradeAccounts(o.data)
	if err != nil {
		l.Close()
		return err
	}
	defer s.Close()
	if n := s.Renamed(); n > 0 { // 이름은 기록에 적지 않는다
		fmt.Fprintln(a.stderr, i18n.T("server.upgrade.renamed", n))
	}
	tidyGone(a, s)
	if none, err := s.LacksAdmin(); err != nil {
		l.Close()
		return err
	} else if none {
		fmt.Fprintln(a.stderr, i18n.T("server.admin.none"))
	}
	fmt.Fprintln(a.stderr, i18n.T("server.listening", l.Addr().String()))
	return serve(ctx, a, s, o, l)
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

func serve(ctx context.Context, a *app, s *server.Accounts, o options, l net.Listener) error {
	lang := i18n.Current() // 사람이 읽는 기록은 그 사람의 언어로 쓴다
	i18n.Set(i18n.KO)      // 도구의 답은 AI가 읽는다: MCP 서버처럼 언어 설정과 무관하게 한국어다
	logs := log.New(a.stderr, "", log.LstdFlags|log.LUTC)
	public, err := publicURL(o)
	if err != nil {
		return err
	}
	apps, err := trustedApps(o)
	if err != nil {
		return err
	}
	opts := []server.Option{server.WithPublicURL(public), server.WithApps(apps...), server.WithLang(lang)}
	if o.noApps {
		opts = append(opts, server.WithoutApps())
	}
	h := server.New(o.data, s, logs, opts...)
	h.WarnDisk()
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
