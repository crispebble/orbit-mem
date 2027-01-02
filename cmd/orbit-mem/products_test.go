package main

import (
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const productRepo = "github.com/acme/web"

func (c *testCloud) repoMemory(t *testing.T, key string) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: key, Body: key, Scope: "project:" + key,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: key}}); err != nil {
		t.Fatal(err)
	}
}

func (c *testCloud) pairs(t *testing.T) map[string]string {
	t.Helper()
	got, err := c.accounts.ProductPairs(c.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func writeConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(paths().Config(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func shopConfig(product string) string {
	return `{"products":{"` + product + `":{"match":["` + productRepo + `","github.com/acme/secret"]}}}`
}

func TestCloudSync_Products_짝이_오르고_바뀌고_다시_연결하면_돌아온다(t *testing.T) {
	c := newCloud(t)
	home(t)
	c.repoMemory(t, productRepo)
	writeConfig(t, shopConfig("shop"))
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	want := map[string]string{productRepo: "shop"}
	if got := c.pairs(t); !maps.Equal(got, want) {
		t.Fatalf("연결의 첫 받기 뒤 %+v", got)
	}
	if strings.Contains(c.requests(), "secret") {
		t.Error("기억이 없는 저장소의 이름이 나갔다")
	}
	runOK(t, "", "cloud", "sync")
	if strings.Contains(c.requests(), cloudapi.PathProducts) {
		t.Error("같은 짝을 또 보냈다")
	}
	writeConfig(t, shopConfig("store"))
	runOK(t, "", "cloud", "sync", "--auto")
	if got := c.pairs(t); got[productRepo] != "store" {
		t.Errorf("훅의 받기 뒤 %+v", got)
	}
	// 읽지 못하는 설정은 제품이 없는 것이 아니다
	writeConfig(t, `{`)
	c.requests()
	runOK(t, "", "cloud", "sync")
	runOK(t, "", "cloud", "sync", "--auto")
	if sent := c.requests(); strings.Contains(sent, cloudapi.PathProducts) || c.pairs(t)[productRepo] != "store" {
		t.Errorf("설정을 못 읽는데 %s %+v", sent, c.pairs(t))
	}
	writeConfig(t, shopConfig("shop"))
	runOK(t, "", "disconnect")
	if got := c.pairs(t); len(got) != 0 {
		t.Errorf("해제 뒤 %+v", got)
	}
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	if got := c.pairs(t); !maps.Equal(got, want) {
		t.Errorf("다시 연결한 뒤 %+v", got)
	}
}

func TestCloudSync_Products_보내기가_실패해도_출력과_종료_코드가_같다(t *testing.T) {
	c := newCloud(t)
	home(t)
	c.repoMemory(t, productRepo)
	runOK(t, "", "connect", c.url, "--code", c.code(t))
	out, errOut, code := run(t, "", "cloud", "sync")

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	asked := 0
	hang := false
	h := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cloudapi.PathProducts {
			h.ServeHTTP(w, r)
			return
		}
		asked++
		if !hang {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	})
	writeConfig(t, shopConfig("shop"))
	same := func(what string) {
		t.Helper()
		o, e, n := run(t, "", "cloud", "sync")
		if o != out || e != errOut || n != code {
			t.Errorf("%s: %d %q %q, 전에는 %d %q %q", what, n, o, e, code, out, errOut)
		}
	}
	same("500")
	old := productsWait
	t.Cleanup(func() { productsWait = old })
	productsWait, hang = 200*time.Millisecond, true
	began := time.Now()
	same("답 없음")
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("%v 걸렸다", took)
	}
	if asked != 2 {
		t.Errorf("보내기 %d번", asked)
	}
}
