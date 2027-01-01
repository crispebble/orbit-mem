package main

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 옮긴 기억은 이 컴퓨터의 기억에서 빠지지만, 그 글은 여기서 고친 기록(원장)에 남는다. 클라우드에서 영구 삭제하면 그것도 비운다.
func TestForget_옮긴_기억을_클라우드에서_지우면_이_컴퓨터의_기록에서도_비운다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const words = "쀍쓩뙗 옮긴 기억의 글"
	for name, forget := range map[string]func(t *testing.T, c *testCloud, id string){
		"이 컴퓨터에서": func(t *testing.T, _ *testCloud, id string) { runOK(t, "", "forget", "--yes", id) },
		"다른 컴퓨터에서": func(t *testing.T, c *testCloud, id string) {
			there, err := memory.Open(c.db)
			if err != nil {
				t.Fatal(err)
			}
			defer there.Close()
			if _, err := there.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}}); err != nil {
				t.Fatal(err)
			}
			runOK(t, "", "cloud", "sync")
			runOK(t, "", "list") // 이 컴퓨터의 저장소를 여는 다음 명령이 비운다
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connectedHome(t)
			tl, local := ai(t)
			person := memory.Who{Actor: memory.ActorUser}
			id := mustSave(t, tl, fact("옮길 사실", "user")).Memory.ID
			stays := mustSave(t, tl, fact("남을 사실", "product:?")).Memory.ID
			for _, body := range []string{words, words + " 고침"} {
				if _, err := local.Update(memory.UpdateInput{ID: id, Body: &body, Who: person}); err != nil {
					t.Fatal(err)
				}
			}
			runOK(t, "", "cloud", "add", "--personal")
			if got := pushed(t); len(got.Moved) != 1 {
				t.Fatalf("%+v", got)
			}
			if err := local.Close(); err != nil { // 읽는 이가 있으면 -wal은 나중에 비운다
				t.Fatal(err)
			}
			left := func() (files []string) {
				for _, path := range []string{paths().DB(), cloudDir().DB()} {
					for _, end := range []string{"", "-wal", "-shm"} {
						if b, err := os.ReadFile(path + end); err == nil && strings.Contains(string(b), words) {
							files = append(files, path+end)
						}
					}
				}
				return files
			}
			if len(left()) < 2 {
				t.Fatal("준비: 옮긴 기억의 글이 이 컴퓨터의 기록에 없다")
			}
			forget(t, c, id)
			if files := left(); len(files) > 0 {
				t.Errorf("지운 글이 남았다: %q", files)
			}
			s, err := openStore()
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if !s.Exists(stays) {
				t.Error("다른 기억이 없어졌다")
			}
			eraseMoved(s)
			if mark := s.Meta("erase.pending"); mark != "" { // 지운 것이 더 없는데 명령마다 파일을 다시 쓰면 안 된다
				t.Errorf("비운 뒤의 표시 %q", mark)
			}
		})
	}
}

// 지움을 적어 둔 사본은 연결과 함께 없어진다.
func TestDisconnect_받은_지움을_이_컴퓨터의_기록에_옮기고_끊는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const words = "쀍쓩뙗 끊기 전에 지운 글"
	for name, c := range map[string]struct {
		how   string
		sends bool
	}{"버림": {"--drop", false}, "가져옴": {"--keep", false}, "보내고 버림": {"--drop", true}} {
		how, sends := c.how, c.sends
		t.Run(name, func(t *testing.T) {
			c, _ := connectedHome(t)
			tl, local := ai(t)
			id := mustSave(t, tl, fact("옮길 사실", "user")).Memory.ID
			if _, err := local.Update(memory.UpdateInput{ID: id, Body: new(words), Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
				t.Fatal(err)
			}
			runOK(t, "", "cloud", "add", "--personal")
			if got := pushed(t); len(got.Moved) != 1 {
				t.Fatalf("%+v", got)
			}
			if err := local.Close(); err != nil {
				t.Fatal(err)
			}
			there, err := memory.Open(c.db)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := there.Forget(memory.ForgetInput{IDs: []string{id}, Who: memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI}}); err != nil {
				t.Fatal(err)
			}
			if err := there.Close(); err != nil {
				t.Fatal(err)
			}
			if sends { // 못 보낸 저장을 보낸 답에 지움이 실려 온다
				serve := c.http.Config.Handler
				c.writesGet(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
				mustWait(t, tl, fact("아직 못 보낸 사실", "user"))
				c.http.Config.Handler = serve
			} else if _, err := cloudDir().Sync(t.Context(), cloudAskWait); err != nil { // 훅의 받기: 이 컴퓨터의 저장소를 열지 않는다
				t.Fatal(err)
			}
			runOK(t, "", "disconnect", how)
			for _, end := range []string{"", "-wal"} {
				if b, err := os.ReadFile(paths().DB() + end); err == nil && strings.Contains(string(b), words) {
					t.Errorf("memory.db%s에 지운 글이 남았다", end)
				}
			}
		})
	}
}

// 완전히 지우라는 것은 어디에 있든 지우라는 것이다.
func TestForget_양쪽에_있는_기억은_양쪽에서_지운다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const words = "쀍쓩뙗 양쪽에 있는 글"
	both := func(t *testing.T) (*testCloud, string) {
		c, _ := connectedHome(t)
		tl, local := ai(t)
		in := fact("양쪽의 사실", "user")
		in.Body = words
		id := mustSave(t, tl, in).Memory.ID
		runOK(t, "", "cloud", "add", "--personal")
		c.midway(t, func() {
			if _, err := local.Update(memory.UpdateInput{ID: id, Tags: &[]string{"그사이"}, Who: memory.Who{Actor: memory.ActorUser}}); err != nil {
				t.Error(err)
			}
		})
		if got := pushed(t); got.Stayed[id] != cloud.PushChanged {
			t.Fatalf("%+v", got)
		}
		if err := local.Close(); err != nil {
			t.Fatal(err)
		}
		return c, id
	}
	here := func(t *testing.T, id string) bool {
		t.Helper()
		s, err := openStore()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		return s.Exists(id)
	}
	t.Run("쓸 수 있다", func(t *testing.T) {
		c, id := both(t)
		out := runOK(t, "", "forget", "--yes", id)
		if here(t, id) || len(c.memories(t)) != 0 || strings.Count(out, id) != 1 {
			t.Errorf("이 컴퓨터 %v, 서버 %d개: %s", here(t, id), len(c.memories(t)), out)
		}
		for _, path := range []string{paths().DB(), cloudDir().DB()} {
			for _, end := range []string{"", "-wal"} {
				if b, err := os.ReadFile(path + end); err == nil && strings.Contains(string(b), words) {
					t.Errorf("%s%s에 지운 글이 남았다", path, end)
				}
			}
		}
	})
	t.Run("읽기 전용이다", func(t *testing.T) { // 이 컴퓨터의 것까지 못 지우게 하지 않는다
		c, id := both(t)
		c.setAccess(t, server.AccessRead)
		_, said, code := run(t, "", "forget", "--yes", id)
		if code != 0 || here(t, id) || len(c.memories(t)) != 1 || !strings.Contains(said, "only be read from here") {
			t.Errorf("종료 %d, 이 컴퓨터 %v, 서버 %d개: %s", code, here(t, id), len(c.memories(t)), said)
		}
	})
	t.Run("서버에 닿지 않는다", func(t *testing.T) { // 하나만 지우고 됐다고 하지 않는다
		c, id := both(t)
		c.http.Close()
		if _, errs, code := run(t, "", "forget", "--yes", id); code == 0 || !here(t, id) {
			t.Errorf("종료 %d, 이 컴퓨터 %v: %s", code, here(t, id), errs)
		}
	})
}
