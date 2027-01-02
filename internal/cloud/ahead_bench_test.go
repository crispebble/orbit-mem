package cloud

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 미리 본 파일을 새로 만드는 데 드는 시간을 잰다. 모두 지어낸 기억이다.
//
//	go test ./internal/cloud -run '^$' -bench AheadMake -benchtime 1x
//
// 「빈 줄」은 결과(Queued.Mine)가 없어 만들며 채우는 줄이고, 「채운 줄」은 쓸 때 이미 돌려 본 줄이다.

const benchMemories = 5000

func check(b *testing.B, err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

// benchText is n made-up words, the same for the same r.
func benchText(r *rand.Rand, n int) string {
	words := make([]string, n)
	for i := range words {
		words[i] = string([]rune{rune(0xAC00 + r.IntN(3000)), rune(0xAC00 + r.IntN(3000))})
	}
	return strings.Join(words, " ")
}

// benchReplica is a connected cloud folder whose replica has benchMemories memories, each with its ledger line.
func benchReplica(b *testing.B) (Dir, []string) {
	b.Helper()
	d := Dir(filepath.Join(b.TempDir(), "cloud"))
	check(b, d.writeJSON(d.account(), Account{URL: "http://127.0.0.1:9", Token: "t", Device: "d-bench"}))
	st, err := memory.Open(d.DB())
	check(b, err)
	defer st.Close()
	_, err = st.DB().Exec(`PRAGMA synchronous=OFF`)
	check(b, err)
	r := rand.New(rand.NewPCG(1, 1))
	ids := make([]string, benchMemories)
	for i := range ids {
		kind := []string{memory.KindFact, memory.KindRule}[i%2]
		m, err := st.Save(memory.SaveInput{Kind: kind, Title: fmt.Sprintf("%s %d", benchText(r, 4), i), Body: benchText(r, 60),
			Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}})
		check(b, err)
		ids[i] = m.ID
	}
	_, err = st.DB().Exec(`UPDATE ledger SET connection=? WHERE rowid%2=0`, memory.DeviceConnection("d-bench")) // 반은 이 컴퓨터가 쓴 것이다
	check(b, err)
	_, err = st.DB().Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES('replica.epoch','bench'),('replica.seq','1')`)
	check(b, err)
	return d, ids
}

// benchQueue puts n writes that were not run in the list: saves, edits of the memories there, pins and removals.
func benchQueue(b *testing.B, d Dir, ids []string, n int) {
	b.Helper()
	s := newSender(d)
	w, err := s.open()
	check(b, err)
	defer w.Close()
	st, _, err := memory.OpenRead(d.DB())
	check(b, err)
	defer st.Close()
	r := rand.New(rand.NewPCG(2, 2))
	for i := range n {
		var in mcpserver.Sending
		id := ids[r.IntN(len(ids))]
		switch i % 5 {
		case 0, 1, 2:
			in = saving(fmt.Sprintf("새 기억 %s %d", benchText(r, 3), i), "")
		case 3:
			in = rewriting(id, benchText(r, 60))
		case 4:
			in = updating(mcpserver.UpdateIn{ID: id, Action: "remove"})
		}
		q, _, err := s.lineOf(Account{Device: "d-bench"}, in, st, memory.Position{Epoch: "bench", Seq: 1})
		check(b, err)
		_, err = s.add(w, q)
		check(b, err)
	}
}

func BenchmarkAheadMake(b *testing.B) {
	for _, n := range []int{400, 900} {
		d, ids := benchReplica(b)
		benchQueue(b, d, ids, n)
		waiting, err := os.ReadFile(d.WaitingDB())
		check(b, err)
		make := func(b *testing.B) {
			b.Helper()
			check(b, newSender(d).refresh(b.Context()))
			if now, ok := d.ahead(); !ok || !d.unheld() {
				b.Fatalf("만들지 않았다: %+v", now)
			}
		}
		b.Run(fmt.Sprintf("빈 줄 %d건", n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				check(b, d.dropAhead())
				removeDB(d.WaitingDB())
				check(b, os.WriteFile(d.WaitingDB(), waiting, 0o600))
				b.StartTimer()
				make(b)
			}
		})
		b.Run(fmt.Sprintf("채운 줄 %d건", n), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				check(b, d.dropAhead())
				b.StartTimer()
				make(b)
			}
		})
	}
}

// BenchmarkAheadSave is a save while the server cannot be reached, with lines piled up and no file made yet. 「찾기에 나옴」 is
// how many of the saves were found right after the answer.
func BenchmarkAheadSave(b *testing.B) {
	for _, filled := range []bool{false, true} {
		for _, n := range []int{400, 900} {
			d, ids := benchReplica(b)
			benchQueue(b, d, ids, n)
			if filled {
				check(b, newSender(d).refresh(b.Context()))
			}
			waiting, err := os.ReadFile(d.WaitingDB())
			check(b, err)
			b.Run(fmt.Sprintf("%s %d건", map[bool]string{false: "빈 줄", true: "채운 줄"}[filled], n), func(b *testing.B) {
				found := 0
				for b.Loop() {
					b.StopTimer()
					check(b, d.dropAhead())
					removeDB(d.WaitingDB())
					check(b, os.WriteFile(d.WaitingDB(), waiting, 0o600))
					title := "지금 저장하는 사실"
					b.StartTimer()
					_, err := newSender(d).write(Account{URL: "http://127.0.0.1:9", Token: "t", Device: "d-bench"}, saving(title, ""))
					b.StopTimer()
					check(b, err)
					st, _, err := d.OpenView()
					check(b, err)
					var has int
					check(b, st.DB().QueryRow(`SELECT count(*) FROM memories WHERE title=?`, title).Scan(&has))
					check(b, st.Close())
					found += has
					b.StartTimer()
				}
				b.ReportMetric(float64(found)/float64(b.N), "찾기에_나옴")
			})
		}
	}
}
