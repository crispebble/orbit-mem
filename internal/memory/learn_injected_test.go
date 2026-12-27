package memory

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// injectedByScan is learnInjected as it was before it read by the session index: the reference for the ids and their
// order.
func injectedByScan(t *testing.T, s *Store, host, session, skipAgent string, until int64) []string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT data FROM events WHERE kind IN (?,?,?,?) AND host=? AND (session=? OR substr(session,1,length(?)+1)=?||'/')
		AND (?='' OR COALESCE(json_extract(data,'$.agentType'),'')<>?) AND (?=0 OR at<=?) ORDER BY id`,
		EventInjectSessionStart, EventInjectPrompt, EventInjectTool, EventInjectSubagent, host, session,
		session, session, skipAgent, skipAgent, until, until)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var data string
		var d struct {
			MemoryIDs []string `json:"memoryIds"`
		}
		if err := rows.Scan(&data); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(data), &d); err != nil {
			t.Fatal(err)
		}
		for _, id := range d.MemoryIDs {
			out = append(slices.DeleteFunc(out, func(x string) bool { return x == id }), id)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLearnInjected_세션_색인으로_읽어도_id와_차례가_같다(t *testing.T) {
	s, c := newTestStore(t)
	// 다른 id의 앞부분인 id, 「/」 앞뒤에 정렬되는 글자가 이어지는 id, ASCII가 아닌 id.
	bases := []string{"s1", "s10", "s1-x", "s1.x", "s1 x", "s10x", "s1%", "s_", "S1", "세션", "세션-한글", "세션한", "é", "é1", "🙂", "a/b"}
	var sessions []string
	for _, b := range bases {
		sessions = append(sessions, b, b+"/agent", b+"/에이전트", b+"/agent/deeper", b+"0", b+"/")
	}
	kinds := []string{EventInjectSessionStart, EventInjectPrompt, EventInjectTool, EventInjectSubagent, EventMemoryUsed}
	agents := []string{"", "worker", "cleanup"}
	r := rand.New(rand.NewPCG(1, 2))
	var mid int64
	for i := range 1500 {
		c.t = c.t.Add(time.Second)
		if i == 750 {
			mid = c.t.UnixMilli()
		}
		data := map[string]any{"memoryIds": []string{fmt.Sprintf("m-%d", r.IntN(40)), fmt.Sprintf("m-%d", r.IntN(40))}}
		if a := agents[r.IntN(len(agents))]; a != "" {
			data["agentType"] = a
		}
		e := Event{Kind: kinds[r.IntN(len(kinds))], Host: []string{learnHost, "codex"}[r.IntN(2)], Session: sessions[r.IntN(len(sessions))]}
		if err := s.RecordEvent(e, data); err != nil {
			t.Fatal(err)
		}
	}
	found := 0
	for _, host := range []string{learnHost, "codex", "none"} {
		for _, session := range append([]string{"s", "세", "s1/agent/nothing"}, sessions...) {
			for _, skip := range []string{"", "cleanup"} {
				for _, until := range []int64{0, mid} {
					want := injectedByScan(t, s, host, session, skip, until)
					got, err := learnInjected(s.DB(), host, session, skip, until)
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("%s %q skip %q until %d:\n got %v\nwant %v", host, session, skip, until, got, want)
					}
					found += len(want)
				}
			}
		}
	}
	if found < 5000 {
		t.Fatalf("the fixture found only %d ids", found)
	}
}

func TestLearnInjected_세션_색인을_쓴다(t *testing.T) {
	s, _ := newTestStore(t)
	rows, err := s.DB().Query(`EXPLAIN QUERY PLAN `+learnInjectedSQL, learnInjectedArgs(learnHost, "s", "cleanup", 1)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if got := strings.Join(plan, "; "); !strings.Contains(got, "USING INDEX events_session (session>? AND session<?)") {
		t.Fatalf("plan: %s", got)
	}
}
