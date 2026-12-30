package cloudapi

import "testing"

func TestOrigin_소문자에_기본_포트를_뺀_한_꼴(t *testing.T) {
	for _, c := range []struct{ scheme, host, want string }{
		{"HTTPS", "Mem.Example.com:443", "https://mem.example.com"},
		{"http", "192.168.0.10:80", "http://192.168.0.10"},
		{"https", "mem.example.com:80", "https://mem.example.com:80"},
		{"http", "mem.example.com:443", "http://mem.example.com:443"},
		{"https", "mem.example.com:8443", "https://mem.example.com:8443"},
		{"https", "[2001:DB8::1]:443", "https://[2001:db8::1]"},
		{"http", "[::1]:8377", "http://[::1]:8377"},
		{"https", "[::443]", "https://[::443]"},
		// IPv6는 브라우저가 보내는 가장 짧은 꼴이다. 괄호가 없는 것, zone이 붙은 것, IPv6가 아닌 것은 그대로다.
		{"https", "[2001:db8:0::1]", "https://[2001:db8::1]"},
		{"http", "[2001:0DB8:0:0:0:0:0:1]:8377", "http://[2001:db8::1]:8377"},
		{"https", "[2001:db8:0:0::1]:443", "https://[2001:db8::1]"},
		{"http", "[::ffff:7f00:1]:80", "http://[::ffff:127.0.0.1]"},
		{"http", "[fe80:0::1%25en0]:8377", "http://[fe80:0::1%25en0]:8377"},
		{"http", "2001:db8:0::1", "http://2001:db8:0::1"},
		{"http", "[192.168.0.10]", "http://[192.168.0.10]"},
	} {
		if got := NewOrigin(c.scheme, c.host).String(); got != c.want {
			t.Errorf("%s %s: %q, 바라는 것 %q", c.scheme, c.host, got, c.want)
		}
	}
}

func TestOrigin_Exposed는_암호화되지_않고_자기_컴퓨터도_아닌_주소다(t *testing.T) {
	for _, c := range []struct {
		scheme, host string
		want         bool
	}{
		{"https", "mem.example.com", false}, {"https", "192.168.0.10:8377", false}, {"https", "localhost", false},
		{"http", "localhost:8377", false}, {"http", "LocalHost", false}, {"http", "127.0.0.1:8377", false}, {"http", "127.9.9.9", false},
		{"http", "[::1]:8377", false}, {"http", "[::ffff:127.0.0.1]", false},
		{"http", "mem.example.com", true}, {"http", "192.168.0.10:8377", true}, {"http", "203.0.113.10", true},
		{"http", "localhost.example.com", true}, {"http", "0.0.0.0:8377", true}, {"http", "[2001:db8::1]:80", true},
		{"http", "[::1%25lo0]:80", true}, {"ftp", "mem.example.com", true},
	} {
		if got := NewOrigin(c.scheme, c.host).Exposed(); got != c.want {
			t.Errorf("%s://%s: %v", c.scheme, c.host, got)
		}
	}
}
