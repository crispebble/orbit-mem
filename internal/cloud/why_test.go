package cloud

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func inEnglish(t *testing.T) {
	t.Helper()
	was := i18n.Current()
	i18n.Set(i18n.EN)
	t.Cleanup(func() { i18n.Set(was) })
}

// failing is an HTTP client whose requests end with err before or, with read, after the head of the answer.
type failing struct {
	err  error
	read bool
}

func (f failing) RoundTrip(r *http.Request) (*http.Response, error) {
	if !f.read {
		return nil, f.err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(io.MultiReader(strings.NewReader("{"), errReader{f.err})), Request: r}, nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

const (
	saysNoAddress = "address of the server was not found"
	saysRefused   = "takes no connection"
	saysNoNetwork = "not on a network"
	saysSlow      = "no answer came in time"
	saysCut       = "the connection ended before an answer came"
	saysUntrusted = "certificate of the server cannot be trusted"
)

func TestClient_닿지_못한_까닭을_쉬운_말로_하고_오류의_종류는_그대로다(t *testing.T) {
	inEnglish(t)
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	sys := func(no syscall.Errno) error { return &os.SyscallError{Syscall: "connect", Err: no} }
	untrusted := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
	for name, x := range map[string]struct {
		err  error
		want string // 비었으면 원문이 그대로 보인다
	}{
		"주소를 찾지 못함":     {dial(&net.DNSError{Err: "no such host", Name: "mem.example.com", IsNotFound: true}), saysNoAddress},
		"거부":            {dial(sys(syscall.ECONNREFUSED)), saysRefused},
		"네트워크가 없음":      {dial(sys(syscall.ENETUNREACH)), saysNoNetwork},
		"네트워크가 꺼짐":      {dial(sys(syscall.ENETDOWN)), saysNoNetwork},
		"가는 길이 없음":      {dial(sys(syscall.EHOSTUNREACH)), saysNoNetwork},
		"정한 시간이 지남":     {context.DeadlineExceeded, saysSlow},
		"읽기의 시간이 지남":    {&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, saysSlow},
		"DNS의 시간이 지남":   {dial(&net.DNSError{Err: "i/o timeout", Name: "mem.example.com", IsTimeout: true}), saysSlow},
		"답 앞에서 끊김":      {io.EOF, saysCut},
		"읽다가 끊김":        {io.ErrUnexpectedEOF, saysCut},
		"되돌려 끊음":        {&net.OpError{Op: "read", Net: "tcp", Err: sys(syscall.ECONNRESET)}, saysCut},
		"쓰다가 끊김":        {&net.OpError{Op: "write", Net: "tcp", Err: sys(syscall.EPIPE)}, saysCut},
		"HTTP/2에서 끊김":   {errors.New("http2: client connection lost"), saysCut},
		"모르는 기관의 인증서":   {untrusted, saysUntrusted},
		"처음 보는 오류":      {errors.New("tls: something else"), ""},
		"프록시가 거부":       {&net.OpError{Op: "proxyconnect", Net: "tcp", Err: dial(sys(syscall.ECONNREFUSED))}, ""}, // 서버는 거부한 적이 없다
		"사람이 그만두게 한 것":  {context.Canceled, ""},
		"처음 보는 시스템의 오류": {dial(sys(syscall.EACCES)), ""},
	} {
		for _, read := range []bool{false, true} {
			if read && errors.Is(x.err, io.EOF) { // 본문의 정상적인 끝이다
				continue
			}
			t.Run(fmt.Sprint(name, "/", read), func(t *testing.T) {
				c := Client{URL: "https://mem.example.com", HTTP: &http.Client{Transport: failing{x.err, read}}}
				err := c.do(t.Context(), http.MethodGet, cloudapi.PathChanges, nil, nil)
				if !errors.Is(err, ErrUnreachable) || !errors.Is(err, x.err) {
					t.Fatalf("오류의 종류가 달라졌다: %#v", err)
				}
				text := err.Error()
				if raw := strings.Contains(text, x.err.Error()); raw != (x.want == "") || !strings.Contains(text, x.want) {
					t.Errorf("%q, 바란 것 %q", text, x.want)
				}
			})
		}
	}
}

func TestClient_진짜_연결에서도_닿지_못한_까닭을_쉬운_말로_한다(t *testing.T) {
	testtier.Heavy(t, "localhost 서버")
	inEnglish(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	cut := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer cut.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 다 읽어야 저쪽이 끊은 것을 안다
		<-r.Context().Done()
	}))
	defer slow.Close()
	secure := httptest.NewUnstartedServer(http.NotFoundHandler())
	secure.Config.ErrorLog = log.New(io.Discard, "", 0)
	secure.StartTLS()
	defer secure.Close()
	for url, x := range map[string]struct {
		want  string
		never bool // 서버가 받지 못한 것이 분명하다
	}{gone.URL: {saysRefused, true}, cut.URL: {saysCut, false}, slow.URL: {saysSlow, false}, secure.URL: {saysUntrusted, true}} {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		err := Client{URL: url}.post(ctx, cloudapi.PathWrite, struct{}{}, nil)
		cancel()
		if _, never := errors.AsType[notConnected](err); never != x.never || !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v (닿은 적 없음 %v)", x.want, err, never)
		}
	}
}

func TestClient_408만_본문이_잘렸다는_답이고_code는_그대로_읽힌다(t *testing.T) {
	for status, cut := range map[int]bool{http.StatusRequestTimeout: true, http.StatusServiceUnavailable: false} {
		c := Client{URL: "https://mem.example.com", HTTP: &http.Client{Transport: answering{status, unready}}}
		err := c.do(t.Context(), http.MethodPost, cloudapi.PathWrite, struct{}{}, nil)
		if e, ok := errors.AsType[*cloudapi.Error](err); errors.Is(err, ErrCutShort) != cut || !ok || e.Code != cloudapi.CodeNotReady || !unanswered(err) {
			t.Errorf("%d: %#v", status, err)
		}
	}
}

func TestClient_앞단의_408과_413은_쓰기에서만_그_요청의_일이다(t *testing.T) {
	for status, want := range map[int]error{http.StatusRequestTimeout: ErrCutShort, http.StatusRequestEntityTooLarge: ErrFrontLimit, http.StatusNotFound: ErrNotServer} {
		c := Client{URL: "https://mem.example.com", HTTP: &http.Client{Transport: answering{status, "<html>"}}}
		for _, path := range []string{cloudapi.PathWrite, cloudapi.PathLearn} {
			if _, err := c.late(t.Context(), path, struct{}{}); !errors.Is(err, want) || (want != ErrNotServer) == errors.Is(err, ErrNotServer) {
				t.Errorf("%d %s: %#v", status, path, err)
			}
		}
		_, received := c.Changes(t.Context(), memory.Position{})
		_, connected := c.Connect(t.Context(), "AAAAA-AAAAA", "x", "")
		for _, err := range []error{received, connected} {
			if !errors.Is(err, ErrNotServer) || err.Error() != ErrNotServer.Error() {
				t.Errorf("%d: 다른 요청의 오류가 달라졌다: %#v", status, err)
			}
		}
	}
}

type answering struct {
	status int
	body   string
}

func (a answering) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}
