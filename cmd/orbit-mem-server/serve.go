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
func cmdServe(a *app, s *server.Accounts, o options, _ []string) error {
	if (o.cert == "") != (o.key == "") {
		return i18n.Errorf("server.err.tls_pair")
	}
	if o.keep < 0 {
		return i18n.Errorf("server.err.backup_keep")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	l, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	fmt.Fprintln(a.stderr, i18n.T("server.listening", l.Addr().String()))
	return serve(ctx, a, s, o, l)
}

func serve(ctx context.Context, a *app, s *server.Accounts, o options, l net.Listener) error {
	i18n.Set(i18n.KO) // 도구의 답은 AI가 읽는다: MCP 서버처럼 언어 설정과 무관하게 한국어다
	logs := log.New(a.stderr, "", log.LstdFlags|log.LUTC)
	h := server.New(o.data, s, logs)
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
	err := srv.Shutdown(end)
	h.Wait()
	if errors.Is(err, context.DeadlineExceeded) {
		return nil // 오래 받는 기기를 끊었을 뿐이다: 다음에 이어 받는다
	}
	return err
}
