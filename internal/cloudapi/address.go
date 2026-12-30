package cloudapi

import (
	"net/netip"
	"net/url"
	"strings"
)

// 주소의 규칙: 서버가 공개 주소를 읽을 때와 컴퓨터가 서버의 주소를 읽을 때 같은 것을 쓴다. 여기서는 어떤 주소도 거절하지 않는다.
// 무엇을 받을지는 부르는 쪽이 정한다.

// Origin is the scheme and host (with its port) of a server's address in the one form they are compared in: in small
// letters, without the port the scheme has anyway, and with an IPv6 address written the shortest way, as browsers send
// it. Make it with NewOrigin.
type Origin struct{ Scheme, Host string }

// NewOrigin puts scheme and host, as url.URL or a Host header have them, in that form. It does not check them.
func NewOrigin(scheme, host string) Origin {
	scheme, host = strings.ToLower(scheme), strings.ToLower(host)
	switch scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		host = strings.TrimSuffix(host, ":80")
	}
	return Origin{Scheme: scheme, Host: shortIPv6(host)}
}

// shortIPv6 is host with a bracketed IPv6 address written the shortest way. Any other host is given as it is: one with a
// zone, and one without brackets, where the port cannot be told from the address.
func shortIPv6(host string) string {
	inside, rest, closed := strings.Cut(strings.TrimPrefix(host, "["), "]")
	if !strings.HasPrefix(host, "[") || !closed {
		return host
	}
	ip, err := netip.ParseAddr(inside)
	if err != nil || !ip.Is6() || ip.Zone() != "" {
		return host
	}
	return "[" + ip.String() + "]" + rest
}

// String is the origin as an address, such as "https://mem.example.com".
func (o Origin) String() string { return o.Scheme + "://" + o.Host }

// Exposed says whether what is sent to the origin can be read on the way: it is not https, and its host is not this
// computer itself (IsLocal).
func (o Origin) Exposed() bool {
	return o.Scheme != "https" && !IsLocal((&url.URL{Host: o.Host}).Hostname())
}

// IsLocal says whether name, a host without port and brackets, is this computer itself: localhost in letters of either
// case, or a loopback address. An address with a zone is not one.
func IsLocal(name string) bool {
	if strings.ToLower(name) == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(name)
	return err == nil && ip.Zone() == "" && ip.IsLoopback()
}
