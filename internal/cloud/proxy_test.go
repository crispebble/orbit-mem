package cloud

import (
	"net/http"
	"net/url"
	"testing"
)

// 암호화되지 않는 요청의 토큰은 프록시에도 보인다.
func TestProxy_http는_프록시를_거치지_않는다(t *testing.T) {
	named := &url.URL{Scheme: "http", Host: "proxy.example.com:3128"}
	old := envProxy
	t.Cleanup(func() { envProxy = old })
	envProxy = func(*http.Request) (*url.URL, error) { return named, nil }
	for address, want := range map[string]*url.URL{"http://mem.example.com/v1/changes": nil, "https://mem.example.com/v1/changes": named} {
		r, err := http.NewRequest(http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := defaultHTTP.Transport.(*http.Transport).Proxy(r)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", address, got, err)
		}
	}
}
