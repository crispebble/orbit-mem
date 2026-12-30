package server

import (
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 공개 주소: 로그인 화면처럼 브라우저와 앱이 찾아오는 길이 사는 곳이다. 이 주소를 주지 않은 서버에는 그런 길이 없다.
//
// 지키는 것:
//   - https와 http를 받는다. 길, 질의, 사용자 정보가 있는 주소는 받지 않는다. 자기 컴퓨터가 아닌 http는 암호화되지 않으므로
//     비밀번호를 묻는 화면이 그렇다고 알린다(show).
//   - 공개 주소의 길은 요청의 Host가 이 주소와 같을 때만 답한다(fromOwnHost). 남의 이름으로 이 서버를 가리키는 곳(DNS
//     rebinding)에서 온 브라우저가 로그인 화면이나 /mcp에 닿지 못한다. 자기 컴퓨터가 아닌 http면 모든 길이 그렇다: 앞에서 Host를
//     가려 줄 웹 서버가 없다. https와 자기 컴퓨터에서는 /v1과 /healthz의 Host를 보지 않는다.

// PublicURL is the address people and apps reach the server at: an origin.
type PublicURL struct{ scheme, host string }

var (
	errPublicURL = i18n.Err("server.err.public_url")
	hostPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9.])?$`)
)

// ParsePublicURL reads the address given to the server: https or http, with nothing after the host.
func ParsePublicURL(address string) (*PublicURL, error) {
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

// plain is host in the one form it is compared in: that of cloudapi.Origin, with an IPv6 address written the shortest way, as
// browsers send it.
func (p *PublicURL) plain(host string) string {
	host = cloudapi.NewOrigin(p.scheme, host).Host
	at := url.URL{Host: host}
	ip, err := netip.ParseAddr(at.Hostname())
	if err != nil || !ip.Is6() || ip.Zone() != "" {
		return host
	}
	host = "[" + ip.String() + "]"
	if port := at.Port(); port != "" {
		host += ":" + port
	}
	return host
}

// is says whether host is the very one of the public address.
func (p *PublicURL) is(host string) bool { return p.plain(host) == p.host }

// serves says whether a request with this Host header came to the public address. The names of this computer are one: a person
// told http://localhost:8377 may type 127.0.0.1.
func (p *PublicURL) serves(host string) bool {
	if p.is(host) {
		return true
	}
	got, own := url.URL{Host: p.plain(host)}, url.URL{Host: p.host}
	return got.Port() == own.Port() && cloudapi.IsLocal(got.Hostname()) && cloudapi.IsLocal(own.Hostname())
}

// insideNames end the names that only a home or an office network has.
var insideNames = []string{".local", ".localhost", ".internal", ".home.arpa"}

// sharedIPs are what an internet provider or a VPN gives to computers behind it.
var sharedIPs = netip.MustParsePrefix("100.64.0.0/10")

// inside says whether the address is one the internet does not reach, as far as it can be told from the address.
func (p *PublicURL) inside() bool {
	name := p.name()
	if ip, err := netip.ParseAddr(name); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedIPs.Contains(ip)
	}
	name = strings.TrimSuffix(name, ".")
	return !strings.Contains(name, ".") || slices.ContainsFunc(insideNames, func(end string) bool { return strings.HasSuffix(name, end) })
}

// name is the host without its port and brackets.
func (p *PublicURL) name() string { return (&url.URL{Host: p.host}).Hostname() }

// names says whether address, as an app writes it, is that of path here: the case of the letters of the host and the port the
// scheme has anyway do not matter. The root is "" and "/".
func (p *PublicURL) names(address, path string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == p.scheme && p.is(u.Host) && u.User == nil && !strings.ContainsAny(address, "?#") &&
		(u.EscapedPath() == path || path == "" && u.Path == "/")
}

// Option sets what a Server does beyond answering the devices.
type Option func(*Server)

// WithPublicURL gives the server its public address, which opens the web pages. nil opens nothing.
func WithPublicURL(p *PublicURL) Option { return func(s *Server) { s.public = p } }

// fromOwnHost says whether the Host of a request for a route of need n is one the server answers to. The health check of a
// container asks by a name of its own computer: from there that is good for /healthz, whatever the public address is.
func (s *Server) fromOwnHost(r *http.Request, n need) bool {
	switch {
	case s.public == nil:
		return true
	case n == needOAuth: // 답에 공개 주소가 발급자로 적힌다. 다른 이름으로 물은 프로그램은 그 답을 버리고 까닭을 모른다
		return s.public.is(r.Host)
	case s.public.serves(r.Host):
		return true
	case n == needAlways && peer(r).IsLoopback() && !cloudapi.NewOrigin("http", r.Host).Exposed():
		return true
	}
	return !n.published() && !s.public.origin().Exposed()
}
