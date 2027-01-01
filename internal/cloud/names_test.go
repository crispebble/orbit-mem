package cloud

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 갈라진 글을 쓴 곳을 사람이 알아보는 이름으로 보이는지를 본다.

// account runs q on the accounts of the server.
func (s *cloudServer) account(q string, args ...any) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	db, err := sql.Open("sqlite", filepath.Join(s.dir, "server.db"))
	must(s.t, err)
	defer db.Close()
	_, err = db.Exec(q, args...)
	must(s.t, err)
}

func TestShown_갈라진_글을_쓴_다른_컴퓨터를_이름으로_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	korean(t)
	a, b, id := split(t)
	says := func(when, want string) {
		t.Helper()
		if v := a.read(id); v.Split == nil || v.Split.Current.From != "이 컴퓨터" || v.Split.Others[0].From != want {
			t.Errorf("%s: %+v, 바란 것 %q", when, v.Split, want)
		}
	}
	says("받은 뒤", "다른 컴퓨터나 앱 (데스크톱)")
	if v := b.read(id); v.Split.Current.From != "다른 컴퓨터나 앱 (노트북)" || v.Split.Others[0].From != "이 컴퓨터" {
		t.Errorf("다른 컴퓨터: %+v", v.Split)
	}

	a.account(`UPDATE devices SET name='거실 컴퓨터' WHERE id=?`, b.a.Device)
	must(t, a.sync()) // 받을 기억은 없다
	says("이름을 바꾼 뒤", "다른 컴퓨터나 앱 (거실 컴퓨터)")

	// 보낼 것이 남아 사본보다 앞서 보는 동안에도 같다
	front := a.front.Load()
	a.says(http.StatusServiceUnavailable, "", "")
	_, err := a.write(saving("밀린 것", ""))
	must(t, err)
	says("보낼 것이 있을 때", "다른 컴퓨터나 앱 (거실 컴퓨터)")
	a.front.Store(front)

	must(t, a.accounts.Revoke(a.user.ID, b.a.Device))
	must(t, a.sync())
	says("끊은 뒤", "다른 컴퓨터나 앱 ("+b.a.Device+")")
}

func TestShown_이름을_모르는_옛_서버와도_받고_id로_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	korean(t)
	a, b, id := split(t)
	serve := a.http.Config.Handler
	a.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { // 이름 칸이 없던 서버
		if r.URL.Path != cloudapi.PathChanges {
			serve.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		q.Del("names")
		r.URL.RawQuery = q.Encode()
		r.Header.Del("Accept-Encoding")
		rec := httptest.NewRecorder()
		serve.ServeHTTP(rec, r)
		var got map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["connections"] != nil || bytes.Contains(rec.Body.Bytes(), []byte("데스크톱")) {
			t.Errorf("옛 꼴의 답이 아니다: %v %s", err, rec.Body)
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
	if v := deskOf(a.beside("새 컴퓨터")).read(id); v.Split == nil || v.Split.Others[0].From != "다른 컴퓨터나 앱 ("+b.a.Device+")" {
		t.Errorf("%+v", v.Split)
	}
}

// 받은 사본의 표시 하나를 읽지 못해도 그 기억을 고칠 수 있다. 보지 못한 표시는 서버에서 닫히지 않는다.
func TestWrite_읽지_못한_갈라짐_표시가_고침을_막지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	a, _, id := split(t)
	db, err := sql.Open("sqlite", a.d.DB())
	must(t, err)
	_, err = db.Exec(`UPDATE audit_flags SET note='{' WHERE memory_id=?`, id)
	must(t, errors.Join(err, db.Close()))
	a.now = a.now.Add(2e9)
	if _, err := a.write(rewriting(id, "다시 고친 글")); err != nil {
		t.Fatalf("고치지 못했다: %v", err)
	}
	space, err := sql.Open("sqlite", filepath.Join(a.dir, "spaces", a.user.Space, "memory.db"))
	must(t, err)
	defer space.Close()
	var body string
	var open int
	must(t, space.QueryRow(`SELECT body, (SELECT COUNT(*) FROM audit_flags WHERE memory_id=m.id AND resolved_at=0) FROM memories m WHERE id=?`, id).Scan(&body, &open))
	if body != "다시 고친 글" || open != 1 {
		t.Errorf("서버의 글 %q, 열린 표시 %d개", body, open)
	}
}
