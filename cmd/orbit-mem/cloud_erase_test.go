package main

import (
	"os"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/memory"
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
