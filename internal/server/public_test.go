package server

import "testing"

func TestPublicURL_https와_http를_길_없이_받는다(t *testing.T) {
	for in, want := range map[string]string{
		"https://mem.example.com":      "https://mem.example.com",
		"https://mem.example.com/":     "https://mem.example.com",
		"HTTPS://Mem.Example.com:443":  "https://mem.example.com",
		"https://mem.example.com:8443": "https://mem.example.com:8443",
		"http://localhost:8377":        "http://localhost:8377",
		"http://127.0.0.1:8377":        "http://127.0.0.1:8377",
		"http://[::1]:8377":            "http://[::1]:8377",
		"http://127.0.0.1:80":          "http://127.0.0.1",
		"http://mem.example.com":       "http://mem.example.com",
		"http://192.168.0.4:8377":      "http://192.168.0.4:8377",
		"http://localhost.example.com": "http://localhost.example.com",
	} {
		if got, err := ParsePublicURL(in); err != nil || got.String() != want {
			t.Errorf("%q: %v %v, 바라는 것 %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "mem.example.com", "//mem.example.com",
		"ftp://mem.example.com", "https://", "https://:443", "https://mem.example.com/memory", "https://mem.example.com//",
		"https://mem.example.com?a=1", "https://mem.example.com?", "https://mem.example.com#x", "https://mem.example.com#",
		"https://ha@mem.example.com", "https://ha:pw@mem.example.com", "https://mem.example.com:0", "https://mem.example.com:65536", "https://mem.example.com:0443", "https://mem.example.com:08443",
		"http://localhost:080",
		"https://mem.example.com:", "https://mem;x.example.com", "https://mem example.com", "https:mem.example.com", "https://기억.example.com",
	} {
		if got, err := ParsePublicURL(in); err == nil {
			t.Errorf("%q를 받았다: %v", in, got)
		}
	}
}

func TestPublicURL_Host는_기본_포트를_빼고_견주고_자기_컴퓨터의_이름은_하나로_본다(t *testing.T) {
	https, err := ParsePublicURL("https://mem.example.com")
	if err != nil {
		t.Fatal(err)
	}
	local, err := ParsePublicURL("http://127.0.0.1:8377")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p    *PublicURL
		host string
		want bool
	}{
		{https, "mem.example.com", true}, {https, "MEM.example.com", true}, {https, "mem.example.com:443", true},
		{https, "mem.example.com:80", false}, {https, "mem.example.com:8443", false}, {https, "evil.example.com", false},
		{https, "mem.example.com.evil.example.com", false}, {https, "127.0.0.1:8377", false}, {https, "", false},
		{local, "127.0.0.1:8377", true}, {local, "127.0.0.1", false}, {local, "localhost:8377", true},
		{local, "[::1]:8377", true}, {local, "localhost:9000", false}, {local, "evil.example.com:8377", false},
	} {
		if got := c.p.serves(c.host); got != c.want {
			t.Errorf("%s의 Host %q: %v", c.p, c.host, got)
		}
	}
}

func TestPublicURL_대문자_localhost와_IPv6(t *testing.T) {
	for in, want := range map[string]string{
		"http://LocalHost:8377": "http://localhost:8377", "https://[2001:DB8::1]:443": "https://[2001:db8::1]",
		"http://[::ffff:127.0.0.1]":   "http://[::ffff:127.0.0.1]",
		"http://[2001:db8:0::1]:8377": "http://[2001:db8::1]:8377", "https://[2001:0DB8:0:0:0:0:0:1]": "https://[2001:db8::1]",
		"http://[::ffff:7f00:1]:8377": "http://[::ffff:127.0.0.1]:8377",
		"http://[2001:db8::1]:8377":   "http://[2001:db8::1]:8377", "http://203.0.113.10": "http://203.0.113.10",
	} {
		if got, err := ParsePublicURL(in); err != nil || got.String() != want {
			t.Errorf("%q: %v %v, 바라는 것 %q", in, got, err, want)
		}
	}
	p, err := ParsePublicURL("http://[2001:db8:0::1]:8377")
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"[2001:db8::1]:8377": true, "[2001:DB8:0::1]:8377": true, "[2001:db8::2]:8377": false, "[2001:db8::1]": false, "2001:db8::1": false} {
		if p.serves(host) != want {
			t.Errorf("Host %q: %v", host, !want)
		}
	}
	for _, in := range []string{"http://[::1%25lo0]:8377", "http://[fe80::1%25en0]:8377"} {
		if got, err := ParsePublicURL(in); err == nil {
			t.Errorf("%q를 받았다: %v", in, got)
		}
	}
}

// 집 공유기가 붙이는 이름은 인터넷에서 닿지 않는다.
func TestPublicURL_집과_회사_안에서만_쓰는_이름과_IP는_안쪽이다(t *testing.T) {
	for address, want := range map[string]bool{
		"https://nas.lan": true, "https://nas.home": true, "https://nas.lan.": true, "https://mem.home.arpa": true,
		"https://mem.local": true, "https://nas": true, "https://192.168.0.10": true,
		"https://mem.example.com": false, "https://lan.example.com": false, "https://home.example.com": false,
		"https://mem.plan": false, "https://203.0.113.10": false,
	} {
		p, err := ParsePublicURL(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.inside(); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}

// 허락 화면의 「이 컴퓨터」 판단은 zone이 붙은 루프백도 전처럼 자기 컴퓨터로 본다.
func TestLoopback_허락_화면의_자기_컴퓨터(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LocalHost": true, "127.0.0.1": true, "::1": true, "::1%lo0": true,
		"localhost%x": false, "mem.example.com": false, "192.168.0.10": false,
	} {
		if got := loopback(host); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
}
