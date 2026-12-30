package server

import (
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 공개 주소: 로그인 화면처럼 브라우저와 앱이 찾아오는 길이 사는 곳이다. 이 주소를 주지 않은 서버에는 그런 길이 없다.
//
// 지키는 것:
//   - https만 받는다. http는 자기 컴퓨터(localhost, loopback 주소)에서만 받는다. 길, 질의, 사용자 정보가 있는 주소는 받지 않는다.
//   - 공개 주소의 길은 요청의 Host가 이 주소와 같을 때만 답한다(onPublicHost). 남의 이름으로 이 서버를 가리키는 곳(DNS
//     rebinding)에서 온 브라우저가 로그인 화면이나 /mcp에 닿지 못한다. /v1과 /healthz에는 걸지 않는다: Docker의 건강 검사는
//     127.0.0.1로 묻는다.

// PublicURL is the address people and apps reach the server at: an origin.
type PublicURL struct{ scheme, host string }

var (
	errPublicURL = i18n.Err("server.err.public_url")
	hostPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9.])?$`)
)

// ParsePublicURL reads the address given to the server: https, or http of this computer, with nothing after the host.
func ParsePublicURL(address string) (*PublicURL, error) {
	p, err := parseOrigin(address)
	if err != nil || p.origin().Exposed() {
		return nil, errPublicURL
	}
	return p, nil
}

// parseOrigin is ParsePublicURL that takes http of other computers too.
func parseOrigin(address string) (*PublicURL, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Opaque != "" || u.Path != "" && u.Path != "/" || strings.ContainsAny(address, "?#") {
		return nil, errPublicURL
	}
	name := strings.ToLower(u.Hostname())
	ip, err := netip.ParseAddr(name)
	isIP := err == nil && ip.Zone() == ""
	if strings.HasSuffix(u.Host, ":") || !isIP && !hostPattern.MatchString(name) {
		return nil, errPublicURL
	}
	if p := u.Port(); p != "" {
		// 앞에 0을 붙인 포트는 받지 않는다: 브라우저는 0을 뺀 Host를 보내 모든 화면이 421이 된다. 0도 여기서 걸린다.
		if n, err := strconv.Atoi(p); err != nil || strings.HasPrefix(p, "0") || n > 65535 {
			return nil, errPublicURL
		}
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errPublicURL
	}
	p := &PublicURL{scheme: u.Scheme}
	p.host = p.plain(u.Host)
	return p, nil
}

// String is the origin, such as "https://mem.example.com".
func (p *PublicURL) String() string { return p.scheme + "://" + p.host }

func (p *PublicURL) origin() cloudapi.Origin { return cloudapi.Origin{Scheme: p.scheme, Host: p.host} }

// plain is host in the one form it is compared in (cloudapi.Origin).
func (p *PublicURL) plain(host string) string { return cloudapi.NewOrigin(p.scheme, host).Host }

// serves says whether a request with this Host header came to the public address.
func (p *PublicURL) serves(host string) bool { return p.plain(host) == p.host }

// names says whether address, as an app writes it, is that of path here: the case of the letters of the host and the port the
// scheme has anyway do not matter. The root is "" and "/".
func (p *PublicURL) names(address, path string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == p.scheme && p.serves(u.Host) && u.User == nil && !strings.ContainsAny(address, "?#") &&
		(u.EscapedPath() == path || path == "" && u.Path == "/")
}

// Option sets what a Server does beyond answering the devices.
type Option func(*Server)

// WithPublicURL gives the server its public address, which opens the web pages. nil opens nothing.
func WithPublicURL(p *PublicURL) Option { return func(s *Server) { s.public = p } }

// onPublicHost is next for a request whose Host is that of the public address, and refuse, with 421, for every other.
// Every path that lives at the public address is behind it.
func (s *Server) onPublicHost(next, refuse http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.public == nil || !s.public.serves(r.Host) {
			refuse(w, r)
			return
		}
		next(w, r)
	}
}
