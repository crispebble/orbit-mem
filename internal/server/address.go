package server

import (
	"database/sql"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 서버가 켤 때 쓸 공개 주소와 듣는 곳을 정하는 한 곳. 듣는 주소가 DB의 내용에 달렸는데 DB는 포트를 잡은 뒤에 올리므로, 먼저
// 읽기 전용으로 들여다보고(Look) 정한다(Decide).
//
// 지키는 것:
//   - 계정이 있고 공개 주소 없이 돌던 서버(0.28.0까지, address_from=none)는 그대로 돈다: 화면이 없고 자기 컴퓨터에서만 듣는다.
//   - server.db를 읽지 못한 것을 새 서버로 보지 않는다. 파일이 없을 때만 새 서버다.
//   - 찾은 IP로 돌던 쓰는 서버는 IP를 못 찾아도 localhost로 내려가지 않는다(ErrNoIP).

// Where the public address of a server came from: the value of address_from in the settings of server.db.
const (
	FromGiven = "given" // 사람이 --public-url로 준 것
	FromFound = "found" // 서버가 듣는 곳이나 찾은 IP에서 만든 것
	FromNone  = "none"  // 공개 주소가 없다
)

const (
	defaultPort = "8377"
	// publicURLNone is the --public-url that takes the public address away.
	publicURLNone = "none"
	lookNewest    = 4 // Look이 읽는 가장 새 버전
	settingsSince = 3 // settings 표가 생긴 버전
	lookWait      = 5 * time.Second
)

// ErrNoIP is Decide on a server with accounts that answered at an IP it found before and finds none now. It may only be
// that the network is not up yet: ask again for a while before giving up.
var ErrNoIP = errors.New("no IP address of this computer was found, and the server answered at one before")

// Standing is what a data folder holds that decides the address. The zero value is a new server.
type Standing struct {
	Version  int // server.db의 버전. 파일이 없으면 0
	Accounts int // 상태와 상관없이 모든 계정
	Address  string
	From     string // FromGiven, FromFound, FromNone. 버전 3 전이거나 아직 적지 않았으면 ""
}

// Look reads the Standing of the data folder dir without changing server.db, of the versions 1 to 4. Only a folder
// without that file is a new server: a file that cannot be read is an error, and a newer version is ErrNewerAccounts.
func Look(dir string) (Standing, error) {
	s, err := lookAt(filepath.Join(dir, "server.db"))
	if errors.Is(err, fs.ErrNotExist) {
		return Standing{}, nil
	}
	return s, err
}

// lookAt is Look of one file, a server.db or a copy of one.
func lookAt(file string) (Standing, error) {
	db, err := sqlitedb.OpenWith(file, sqlitedb.Options{Busy: lookWait, ReadOnly: true})
	if err != nil {
		return Standing{}, err
	}
	defer db.Close()
	var s Standing
	if s.Version, err = accountsVersionOf(db); err != nil {
		return Standing{}, err
	}
	switch {
	case s.Version > lookNewest:
		return Standing{}, ErrNewerAccounts
	case s.Version == 0: // 표를 만들기 전에 멈춘 파일이다
		return s, nil
	}
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&s.Accounts); err != nil {
		return Standing{}, err
	}
	if s.Version < settingsSince {
		return s, nil
	}
	for key, value := range map[string]*string{"address": &s.Address, "address_from": &s.From} {
		if err := db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(value); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Standing{}, err
		}
	}
	return s, nil
}

// AddressOptions is what the person started the server with.
type AddressOptions struct {
	// Listen is --listen, "" when it was not given. It is kept as it is. A public address made from it has its port, so
	// pass the address of the bound listener when the port given may be 0 or a name.
	Listen string
	// PublicURL is --public-url: "" when it was not given, "none" to take the stored address away.
	PublicURL string
	TLS       bool // --tls-cert를 주었다
}

// Decision is where a server listens and what its public address is.
type Decision struct {
	Listen string
	Public *PublicURL // nil이면 화면이 없다
	From   string     // FromGiven, FromFound, FromNone. 주소와 함께 적어 둘 값
	// Was is the address found before, when the one found now is another: computers connected to it must log in again.
	Was string
}

// Decide says where to listen and what the public address is, from what the person gave (o) and what the data folder has
// (now). find gives the IP of this computer (FindIP); it is asked only when the address has to be made. An error of
// a --listen no address can be made from says so.
func Decide(o AddressOptions, now Standing, find func() (netip.Addr, bool)) (Decision, error) {
	switch {
	case o.PublicURL == publicURLNone:
		return withoutPublic(o), nil
	case o.PublicURL != "":
		return given(o, o.PublicURL)
	case now.Accounts > 0 && (now.Version < settingsSince || now.From == FromNone):
		return withoutPublic(o), nil
	case now.From == FromGiven && now.Address != "":
		return given(o, now.Address)
	}
	return made(o, now, find)
}

// localListen is where a server listens that only this computer reaches, or a front beside it.
const localListen = "127.0.0.1:" + defaultPort

func withoutPublic(o AddressOptions) Decision {
	d := Decision{Listen: o.Listen, From: FromNone}
	if d.Listen == "" {
		d.Listen = localListen
	}
	return d
}

// given is the Decision for an address a person gave. https의 앞에는 웹 서버가 있고 localhost는 이 컴퓨터뿐이라 루프백에서
// 듣는다. 그 밖의 http는 남이 바로 온다.
func given(o AddressOptions, address string) (Decision, error) {
	p, err := ParsePublicURL(address)
	if err != nil {
		return Decision{}, err
	}
	d := Decision{Listen: o.Listen, Public: p, From: FromGiven}
	switch {
	case d.Listen != "":
	case p.origin().Exposed():
		port := (&url.URL{Host: p.host}).Port()
		if port == "" {
			port = "80"
		}
		d.Listen = ":" + port
	default:
		d.Listen = localListen
	}
	return d, nil
}

// made is the Decision when the server makes the address itself, from --listen or the IP it finds.
func made(o AddressOptions, now Standing, find func() (netip.Addr, bool)) (Decision, error) {
	name, port := "", defaultPort
	if o.Listen != "" {
		var err error
		if name, port, err = net.SplitHostPort(o.Listen); err != nil {
			return Decision{}, i18n.Errorf("server.err.listen", o.Listen)
		}
	}
	ip, err := netip.ParseAddr(name)
	switch {
	case name == "" || err == nil && ip.Unmap().IsUnspecified():
		if ip, ok := find(); ok {
			name = ip.Unmap().String()
		} else if now.Accounts > 0 && foundElsewhere(now) {
			return Decision{}, ErrNoIP
		} else {
			name = "localhost"
		}
	case cloudapi.IsLocal(name):
		name = "localhost"
	case err == nil && ip.Zone() == "": // 브라우저가 보내는 Host의 꼴로 적는다
		name = ip.Unmap().String()
	}
	scheme := "http"
	if o.TLS {
		scheme = "https"
	}
	p, err := ParsePublicURL(scheme + "://" + net.JoinHostPort(name, port))
	if err != nil { // 주지 않은 --public-url을 탓하지 않는다
		return Decision{}, i18n.Errorf("server.err.listen", o.Listen)
	}
	d := Decision{Listen: o.Listen, Public: p, From: FromFound}
	if d.Listen == "" {
		listen := name
		if name == "localhost" {
			listen = "127.0.0.1"
		}
		d.Listen = net.JoinHostPort(listen, port)
	}
	if now.From == FromFound && now.Address != "" && now.Address != p.String() {
		d.Was = now.Address
	}
	return d, nil
}

// foundElsewhere says whether the server answered at a found address that other computers reach.
func foundElsewhere(now Standing) bool {
	if now.From != FromFound {
		return false
	}
	p, err := ParsePublicURL(now.Address)
	return err == nil && !cloudapi.IsLocal((&url.URL{Host: p.host}).Hostname())
}

// FindIP is the address this computer sends from on its default route, IPv4 before IPv6. It reaches nothing: no packet
// is sent.
func FindIP() (netip.Addr, bool) {
	// 문서용 주소라 누구의 것도 아니다. 기본 경로를 타는 주소면 된다.
	if ip, ok := localAddr("udp4", "203.0.113.1:9"); ok {
		return ip, true
	}
	return localAddr("udp6", "[2001:db8::1]:9")
}

// localAddr is the address of this end of a UDP socket set to the address to, when another computer can use it.
func localAddr(network, to string) (netip.Addr, bool) {
	c, err := net.Dial(network, to) // UDP의 Dial은 상대를 정하기만 한다
	if err != nil {
		return netip.Addr{}, false
	}
	defer c.Close()
	a, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, false
	}
	ip := a.AddrPort().Addr().Unmap().WithZone("")
	if !ip.IsValid() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
		return netip.Addr{}, false
	}
	return ip, true
}
