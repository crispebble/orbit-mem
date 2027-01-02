package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func productMap(lines map[string][]string) place.Map {
	m := place.Map{}
	for name, match := range lines {
		m[name] = place.Product{Match: match}
	}
	return m
}

func TestProductsPairs_제품_하나로_정한_저장소와_제_폴더만_고른다(t *testing.T) {
	m := productMap(map[string][]string{
		"shop": {"github.com/acme/web", "/w/shop", "notarepo", "github.com/acme/both"},
		"blog": {"github.com/acme/both"},
	})
	scopes := []string{
		"global", "product:shop", "product:?",
		"project:github.com/acme/web",
		"project:github.com/acme/both",    // 제품이 둘
		"project:github.com/acme/unknown", // 제품을 모른다
		"project:" + place.DeviceKey("d1", "/w/shop/app"),
		"project:" + place.DeviceKey("d2", "/w/shop/other"), // 다른 컴퓨터의 폴더
		"project:/w/shop/bare",                              // 누구의 폴더인지 모른다
		"project:notarepo",                                  // 서버가 받지 않는 키: 하나라도 있으면 모두 거절된다
	}
	want := []cloudapi.ProductPair{{Key: "github.com/acme/web", Product: "shop"}, {Key: "/w/shop/app", Product: "shop"}}
	if got := pairsOf(scopes, "d1", m); !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	if got := pairsOf(scopes, "d1", nil); len(got) != 0 {
		t.Errorf("제품이 없는데 %+v", got)
	}
}

// productsRig is a server that keeps the bodies of the pairs it was sent, with a device that has received its memories.
type productsRig struct {
	*cloudServer
	d   Dir
	acc Account

	mu   sync.Mutex
	sent []cloudapi.ProductsIn
	// put, when set, runs while a send of the pairs is under way; true says that it has answered in the server's place.
	put func(w http.ResponseWriter) bool
}

func newProductsRig(t *testing.T) *productsRig {
	t.Helper()
	r := &productsRig{cloudServer: newServer(t)}
	h := r.http.Config.Handler // 첫 요청 전에 바꾼다
	r.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == cloudapi.PathProducts {
			b, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(bytes.NewReader(b))
			var in cloudapi.ProductsIn
			if err := json.Unmarshal(b, &in); err != nil {
				t.Error(err)
			}
			r.mu.Lock()
			r.sent = append(r.sent, in)
			r.mu.Unlock()
			if r.put != nil && r.put(w) {
				return
			}
		}
		h.ServeHTTP(w, req)
	})
	r.d = r.device("노트북")
	var err error
	if r.acc, _, err = r.d.Account(); err != nil {
		t.Fatal(err)
	}
	return r
}

// memoryOf saves a memory of the scope on the server.
func (r *productsRig) memoryOf(scope string) {
	r.t.Helper()
	testtier.Heavy(r.t, "SQLite")
	st, err := memory.Open(r.dir + "/spaces/" + r.user.Space + "/memory.db")
	if err != nil {
		r.t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: scope, Body: scope, Scope: scope,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: scope}}); err != nil {
		r.t.Fatal(err)
	}
}

// round is a sync and then the send of the pairs of m; it gives the requests that send made.
func (r *productsRig) round(m place.Map) []cloudapi.ProductsIn {
	r.t.Helper()
	if _, err := r.d.Sync(r.t.Context(), 0); err != nil {
		r.t.Fatal(err)
	}
	return r.send(m)
}

func (r *productsRig) send(m place.Map) []cloudapi.ProductsIn {
	r.t.Helper()
	r.mu.Lock()
	r.sent = nil
	r.mu.Unlock()
	if err := r.d.SendProducts(r.t.Context(), m); err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent
}

func (r *productsRig) pairs() map[string]string {
	r.t.Helper()
	got, err := r.accounts.ProductPairs(r.user.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func TestProducts_바뀐_때만_보내고_제품이_없어지면_지운다(t *testing.T) {
	r := newProductsRig(t)
	folder := place.DeviceKey(r.acc.Device, "/w/shop/app")
	r.memoryOf("project:github.com/acme/web")
	r.memoryOf("project:" + folder)
	m := productMap(map[string][]string{"shop": {"github.com/acme/web", "/w/shop", "github.com/acme/secret"}})

	sent := r.round(m)
	if len(sent) != 1 || len(sent[0].Pairs) != 2 { // 기억이 없는 secret은 이름도 나가지 않는다
		t.Fatalf("%+v", sent)
	}
	if want := map[string]string{"github.com/acme/web": "shop", folder: "shop"}; !maps.Equal(r.pairs(), want) {
		t.Errorf("서버 %+v", r.pairs())
	}
	if again := r.send(m); len(again) != 0 { // 받기 없이 또 불러도 적어 둔 해시가 맞다
		t.Errorf("같은데 보냈다: %+v", again)
	}
	if again := r.round(m); len(again) != 0 {
		t.Errorf("같은데 보냈다: %+v", again)
	}
	m = productMap(map[string][]string{"store": {"github.com/acme/web"}})
	if sent := r.round(m); len(sent) != 1 || !maps.Equal(r.pairs(), map[string]string{"github.com/acme/web": "store"}) {
		t.Errorf("바뀐 뒤 %+v %+v", sent, r.pairs())
	}
	if sent := r.round(nil); len(sent) != 1 || len(r.pairs()) != 0 {
		t.Errorf("제품이 없어진 뒤 %+v %+v", sent, r.pairs())
	}
	if again := r.round(nil); len(again) != 0 {
		t.Errorf("없는 것을 또 보냈다: %+v", again)
	}
}

func TestProducts_보내지_않는_때(t *testing.T) {
	r := newProductsRig(t)
	r.memoryOf("project:github.com/acme/web")
	m := productMap(map[string][]string{"shop": {"github.com/acme/web"}})

	if sent := r.send(m); len(sent) != 0 { // 한 번도 받지 않았다
		t.Errorf("받기 전에 %+v", sent)
	}
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	// 읽기 전용 연결에는 서버가 해시를 주지 않는다: 앞에 적어 둔 것도 믿지 않는다
	if err := r.accounts.SetAccess(r.user.ID, r.acc.Device, server.AccessRead); err != nil {
		t.Fatal(err)
	}
	if sent := r.round(m); len(sent) != 0 {
		t.Errorf("읽기 전용인데 %+v", sent)
	}
	if err := r.accounts.SetAccess(r.user.ID, r.acc.Device, server.AccessWrite); err != nil {
		t.Fatal(err)
	}
	// 받기와 보내기 사이에 다른 연결이 됐다
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	next, _, err := r.device("다시").Account()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.d.Connect(next); err != nil {
		t.Fatal(err)
	}
	if sent := r.send(m); len(sent) != 0 {
		t.Errorf("새 연결이 받기 전에 %+v", sent)
	}
	if sent := r.round(m); len(sent) != 1 {
		t.Errorf("새 연결이 받은 뒤 %+v", sent)
	}
	if err := r.d.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if sent := r.send(m); len(sent) != 0 {
		t.Errorf("끊은 뒤 %+v", sent)
	}
}

func TestProducts_2000쌍을_넘으면_최근에_바뀐_기억의_저장소부터(t *testing.T) {
	r := newProductsRig(t)
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	// 서버를 거치지 않고 사본에 바로 적는다: 2,001번의 요청을 피한다
	st, err := memory.Open(r.d.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	at := time.Now()
	var lines []string
	// 저장한 차례의 거꾸로도, 이름 순도 아닌 것을 가장 오래되게 둔다
	const oldest = 1000
	for i := range cloudapi.MaxProductPairs + 1 {
		key := fmt.Sprintf("github.com/acme/r%04d", i)
		lines = append(lines, key)
		st.Now = func() time.Time { return at.Add(time.Duration(i) * time.Millisecond) }
		if i == oldest {
			st.Now = func() time.Time { return at.Add(-time.Hour) }
		}
		if _, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: key, Body: key, Scope: "project:" + key,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: key}}); err != nil {
			t.Fatal(err)
		}
	}
	sent := r.send(productMap(map[string][]string{"shop": lines}))
	if len(sent) != 1 || len(sent[0].Pairs) != cloudapi.MaxProductPairs {
		t.Fatalf("%d번, %d쌍", len(sent), len(r.pairs()))
	}
	got := r.pairs()
	if _, ok := got[lines[oldest]]; ok || len(got) != cloudapi.MaxProductPairs {
		t.Errorf("%d쌍, 가장 오래된 것 %v", len(got), ok)
	}
}

// 짝은 그것을 읽은 때의 연결로만 가고, 다른 연결의 사본과 상태를 바꾸지 않는다.
func TestProducts_보내는_사이에_다른_연결이_되면_새_사본을_건드리지_않는다(t *testing.T) {
	r := newProductsRig(t)
	r.memoryOf("project:github.com/acme/web")
	m := productMap(map[string][]string{"shop": {"github.com/acme/web"}})
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	next, _, err := r.device("다시").Account()
	if err != nil {
		t.Fatal(err)
	}
	r.put = func(http.ResponseWriter) bool {
		r.put = nil
		if err := r.d.Connect(next); err != nil {
			t.Error(err)
		}
		if _, err := r.d.Sync(context.Background(), 0); err != nil {
			t.Error(err)
		}
		return false
	}
	if sent := r.send(m); len(sent) != 1 {
		t.Fatalf("%+v", sent)
	}
	// 새 연결의 짝은 아직 서버에 없다: 앞 연결의 해시가 적혔으면 보내지 않는다
	if sent := r.send(m); len(sent) != 1 {
		t.Errorf("새 연결이 %+v", sent)
	}
}

func TestProducts_거절당해도_연결의_상태는_그대로다(t *testing.T) {
	r := newProductsRig(t)
	r.memoryOf("project:github.com/acme/web")
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	before := r.d.State()
	r.put = func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(cloudapi.Error{Code: cloudapi.CodeUnauthorized})
		return true
	}
	err := r.d.SendProducts(t.Context(), productMap(map[string][]string{"shop": {"github.com/acme/web"}}))
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if after := r.d.State(); after != before {
		t.Errorf("%+v, 전에는 %+v", after, before)
	}
}

func TestProducts_받는_중에는_읽지도_보내지도_않는다(t *testing.T) {
	r := newProductsRig(t)
	r.memoryOf("project:github.com/acme/web")
	if _, err := r.d.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	unlock, err := r.d.lock(0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	err = r.d.SendProducts(t.Context(), productMap(map[string][]string{"shop": {"github.com/acme/web"}}))
	r.mu.Lock()
	defer r.mu.Unlock()
	if !errors.Is(err, ErrBusy) || len(r.sent) != 0 {
		t.Errorf("%v %+v", err, r.sent)
	}
}
