package cloud

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 서버는 자기 주소가 아닌 Host에 421로 답한다. 0.29.0까지의 서버는 code가 bad-request이고, 앞단은 JSON이 아닌 답을 줄 수 있다:
// 그래서 HTTP 상태로 가른다.
func TestClient_421은_주소가_바뀐_것이라고_말한다(t *testing.T) {
	for name, body := range map[string]string{"서버의 답": `{"code":"bad-request"}`, "앞단의 답": "<html>421</html>"} {
		t.Run(name, func(t *testing.T) {
			testtier.Heavy(t, "localhost 서버")
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusMisdirectedRequest)
				_, _ = io.WriteString(w, body)
			}))
			defer ts.Close()
			c := Client{URL: ts.URL}
			_, err := c.Changes(t.Context(), memory.Position{})
			if !errors.Is(err, ErrMisdirected) || !strings.Contains(err.Error(), ts.URL) || !strings.Contains(err.Error(), "orbit-mem login") {
				t.Errorf("%v", err)
			}
			if errors.Is(err, ErrUnreachable) || errors.Is(err, ErrUnauthorized) {
				t.Errorf("다른 까닭이 되었다: %v", err)
			}
		})
	}
}

func TestSync_주소가_바뀌면_까닭을_남기고_연결과_사본은_남는다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	if _, err := d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	s.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusMisdirectedRequest) })
	if _, err := d.Sync(t.Context(), 0); !errors.Is(err, ErrMisdirected) {
		t.Fatal(err)
	}
	if st := d.State(); st.Error != ProblemAddress || st.OK == 0 {
		t.Errorf("%+v", st)
	}
	if _, ok, err := d.Account(); !ok || err != nil {
		t.Error("연결을 지웠다", err)
	}
}
