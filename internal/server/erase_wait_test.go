package server

import (
	"database/sql"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 큰 공간에서 지운 글을 비우는 동안에는 쓰기 잠금을 1초쯤 쥔다. 그사이에 온 쓰기는 실패하지 않고 기다린다.
func TestWrite_지우기가_쥔_잠금을_기다린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	id, _ := w.save(token, "지울 기억", "본문")
	file, err := w.server.spaces.file(u.Space)
	if err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func() error{
		"돌보기": func() error {
			return w.server.spaces.maintain(u.Space, func(st *memory.Store) error { return st.SetMeta("trial", "1") })
		},
		"지우기": func() error {
			var out cloudapi.ForgetOut
			if st, code := w.do("POST", cloudapi.PathForget, token, cloudapi.ForgetIn{IDs: []string{id}}, &out); st != 200 || len(out.Forgotten) != 1 {
				t.Errorf("지우기: %d %s %+v", st, code, out)
			}
			return nil
		},
	} {
		db, err := sql.Open("sqlite", "file:"+file+"?_txlock=immediate")
		if err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin() // 비우는 쪽이 잠금을 쥐었다
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); time.Sleep(time.Second); tx.Rollback() }()
		if err := write(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		<-done
		db.Close()
	}
}
