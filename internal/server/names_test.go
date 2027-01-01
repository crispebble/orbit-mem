package server

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// received is the answer of /v1/changes to token, as it comes over the wire.
type received struct {
	Connections *struct {
		Tag   string
		Names map[string]string
	}
	size int
}

func (w *web) received(token string, q url.Values) (out received) {
	w.t.Helper()
	r, err := http.NewRequest("GET", w.url+"/v1/changes?"+q.Encode(), nil)
	if err != nil {
		w.t.Fatal(err)
	}
	r.Host = w.host
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept-Encoding", "identity")
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || json.Unmarshal(b, &out) != nil {
		w.t.Fatalf("%d %v %s", res.StatusCode, err, b)
	}
	out.size = len(b)
	return out
}

func TestChanges_연결_이름은_그_계정의_것만_바뀌었을_때만_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newPublicWeb(t)
	app := w.appOf("하영", AccessRead) // 비밀번호가 있는 계정을 만든다
	a, b, gone, other := w.computer("하영"), w.computer("하영"), w.computer("하영"), w.computer("지우")
	named := func(id, name string) {
		t.Helper()
		if _, err := w.accounts.db.Exec(`UPDATE devices SET name=? WHERE id=?`, name, id); err != nil {
			t.Fatal(err)
		}
	}
	for id, name := range map[string]string{a.dev.ID: "노트북", b.dev.ID: "데스크톱", gone.dev.ID: "옛 컴퓨터", other.dev.ID: "남의 컴퓨터", app.id: "휴대폰 앱"} {
		named(id, name)
	}
	if err := w.accounts.Revoke(a.user.ID, gone.dev.ID); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{a.dev.ID: "노트북", b.dev.ID: "데스크톱", app.id: "휴대폰 앱"}
	got := w.received(a.token, url.Values{"names": {""}})
	if got.Connections == nil || got.Connections.Tag == "" || !maps.Equal(got.Connections.Names, want) {
		t.Fatalf("받은 이름 %+v, 바란 것 %v", got.Connections, want)
	}
	tag := got.Connections.Tag

	old := w.received(a.token, url.Values{})
	if old.Connections != nil {
		t.Errorf("묻지 않는 옛 컴퓨터가 받은 이름 %+v", old.Connections)
	}
	if same := w.received(a.token, url.Values{"names": {tag}}); same.Connections != nil || same.size != old.size {
		t.Errorf("그대로일 때 %+v, %d바이트(이름이 없는 답 %d바이트)", same.Connections, same.size, old.size)
	}

	named(b.dev.ID, "거실 컴퓨터")
	want[b.dev.ID] = "거실 컴퓨터"
	if got = w.received(a.token, url.Values{"names": {tag}}); got.Connections == nil || got.Connections.Tag == tag || !maps.Equal(got.Connections.Names, want) {
		t.Errorf("이름을 바꾼 뒤 %+v, 바란 것 %v", got.Connections, want)
	}
	tag = got.Connections.Tag

	// 읽기 전용 연결은 연결 목록을 볼 수 없다. 낮추면 받아 둔 이름도 비우게 한다.
	if err := w.accounts.SetAccess(a.user.ID, a.dev.ID, AccessRead); err != nil {
		t.Fatal(err)
	}
	if got = w.received(a.token, url.Values{"names": {""}}); got.Connections != nil {
		t.Errorf("읽기 전용 연결이 받은 이름 %+v", got.Connections)
	}
	if got = w.received(a.token, url.Values{"names": {tag}}); got.Connections == nil || got.Connections.Tag != "" || len(got.Connections.Names) != 0 {
		t.Errorf("읽기 전용으로 낮춘 연결 %+v", got.Connections)
	}
}

func TestRemote_갈라진_글을_쓴_연결의_이름을_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	was := i18n.Current()
	i18n.Set(i18n.KO)
	t.Cleanup(func() { i18n.Set(was) })
	w := newPublicWeb(t)
	writer, reader := w.appOf("하영", AccessWrite), w.appOf("하영", AccessRead)
	a, b := w.computer("하영"), w.computer("하영")
	id, _ := w.save(a.token, "규칙", "주제")
	w.later(time.Minute)
	a.sync()
	b.sync()
	early := a.make("memory_update", edit(id, "먼저 쓴 글"))
	w.later(time.Minute)
	b.sent(b.make("memory_update", edit(id, "나중에 쓴 글")), memory.LateApplied)
	a.sent(early, memory.LateSplit)
	for c, name := range map[string]string{a.dev.ID: "노트북", b.dev.ID: "데스크톱"} {
		if _, err := w.accounts.db.Exec(`UPDATE devices SET name=? WHERE id=?`, name, c); err != nil {
			t.Fatal(err)
		}
	}
	read := func(app *app) string {
		t.Helper()
		text, failed := app.call("memory_get", map[string]any{"ids": []string{id}})
		if failed {
			t.Fatal(text)
		}
		return text
	}
	if got := read(writer); !strings.Contains(got, "다른 컴퓨터나 앱 (노트북)") || !strings.Contains(got, "다른 컴퓨터나 앱 (데스크톱)") {
		t.Errorf("읽기·쓰기 앱: %s", got)
	}
	if got := read(reader); !strings.Contains(got, "다른 컴퓨터나 앱 ("+a.dev.ID+")") || strings.Contains(got, "노트북") || strings.Contains(got, "데스크톱") {
		t.Errorf("읽기 전용 앱: %s", got)
	}
}
