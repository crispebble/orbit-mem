package cloud

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// Why a server was not reached, in plain words.
var (
	errNoAddress = i18n.Err("cloud.why.no_address")
	errNoListen  = i18n.Err("cloud.why.refused")
	errNoNetwork = i18n.Err("cloud.why.no_network")
	errSlow      = i18n.Err("cloud.why.slow")
	errCut       = i18n.Err("cloud.why.cut")
	errUntrusted = i18n.Err("cloud.why.untrusted")
)

// plain is the error of a request that got no whole answer, with a common cause said in plain words. It is err to errors.Is and
// errors.As all the same. Any other cause keeps its own text, without the method and the address net/http puts before it.
func plain(err error) error {
	if u, ok := errors.AsType[*url.Error](err); ok {
		err = u.Err
	}
	if why := causeOf(err); why != nil {
		return plainly{why, err}
	}
	return err
}

type plainly struct{ why, err error }

func (p plainly) Error() string { return p.why.Error() }
func (p plainly) Unwrap() error { return p.err }

// causeOf is the plain words for err, nil when it is none of the common causes.
func causeOf(err error) error {
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "proxyconnect" { // 서버가 아니라 앞의 프록시에 닿지 못했다
		return nil
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return errUntrusted
	}
	if timed, ok := errors.AsType[net.Error](err); ok && timed.Timeout() { // 주소를 찾다가 시간이 지난 것도 여기다
		return errSlow
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return errNoAddress
	}
	no, _ := errors.AsType[syscall.Errno](err)
	among := func(unix []syscall.Errno, windows ...syscall.Errno) bool {
		if runtime.GOOS == "windows" { // 소켓의 오류는 Winsock의 번호로 온다
			return slices.Contains(windows, no)
		}
		return slices.Contains(unix, no)
	}
	switch {
	case among([]syscall.Errno{syscall.ECONNREFUSED}, 10061):
		return errNoListen
	case among([]syscall.Errno{syscall.ENETUNREACH, syscall.ENETDOWN, syscall.EHOSTUNREACH}, 10051, 10050, 10065):
		return errNoNetwork
	case among([]syscall.Errno{syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE}, 10054, 10053),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		slices.ContainsFunc(cutTexts, func(text string) bool { return strings.Contains(err.Error(), text) }):
		return errCut
	}
	return nil
}

// cutTexts are in the errors of net/http for a connection that ended, which it does not export.
var cutTexts = []string{"server closed idle connection", "http2: client connection lost", "http2: server sent GOAWAY"}
