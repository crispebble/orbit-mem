package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 읽은 자리(learn_reads)의 시험: 사용자가 한 말이 빠지지도 두 번 나오지도 않는가, 끝내지 않은 정리가 읽은 것으로 남지 않는가.

// fakeRecords stands in for the hosts' records: what the person said in each session and when.
type fakeRecords struct {
	mu       sync.Mutex
	words    map[string][]fakeWord
	wordless map[string]bool // 기록은 있고 사람의 말이 없다
	failing  map[string]bool // 읽다가 실패한다
	changed  map[string]int64
}

type fakeWord struct {
	at   int64
	text string
	card bool // 질문 카드의 답: 요청으로 세지 않는다
}

func newFakeRecords() *fakeRecords {
	return &fakeRecords{words: map[string][]fakeWord{}, wordless: map[string]bool{}, failing: map[string]bool{}, changed: map[string]int64{}}
}

func (f *fakeRecords) digest(_, session string, w LearnWindow) (LearnDigest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing[session] {
		return LearnDigest{}, errors.New("read failed")
	}
	words, ok := f.words[session]
	if !ok {
		if f.wordless[session] {
			return LearnDigest{Turns: []string{LearnTurnAssistant + "마지막 답 " + session}, Through: w.Until, Readable: true}, nil
		}
		return LearnDigest{}, nil
	}
	d := LearnDigest{Through: w.Until, Readable: true, Spoke: true}
	size := 1
	for i := 0; i < len(words); {
		j, group := i, []string{}
		for ; j < len(words) && words[j].at == words[i].at; j++ {
			group = append(group, LearnTurnUser+words[j].text)
		}
		if at := words[i].at; at > w.After && at <= w.Until && !d.Left {
			b, _ := json.Marshal(group)
			if n := utf8.RuneCount(b); w.MaxRunes > 0 && size+n > w.MaxRunes {
				d.Left = true
			} else {
				size += n
				d.Turns = append(d.Turns, group...)
				d.Through = at
			}
		}
		i = j
	}
	if !d.Left {
		d.Through = w.Until
	}
	for _, wd := range words {
		if wd.at > d.Through && !wd.card {
			d.Rest++
		}
	}
	return d, nil
}

func (f *fakeRecords) options(page int) LearnOptions {
	return LearnOptions{Page: page, Digest: f.digest, ChangedAt: func(_, session string) (int64, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.changed[session], nil
	}}
}

// said records that the person said text in session at the time at (ms): the activity log's request and the record.
func (f *fakeRecords) said(t *testing.T, s *Store, session string, at int64, text string) {
	t.Helper()
	if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: learnHost, Session: session, Prompt: "요청", At: at}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.words[session] = append(f.words[session], fakeWord{at: at, text: text})
}

func mustAcquire(t *testing.T, s *Store) LearnTicket {
	t.Helper()
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func mustMaterial(t *testing.T, s *Store, tk LearnTicket, o LearnOptions) LearnMaterial {
	t.Helper()
	m, err := s.LearnMaterial(tk.Ticket, o)
	if err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(mustJSON(t, m)); n != m.Runes || n > LearnMaterialMaxRunes {
		t.Fatalf("page %d: %d runes, says %d", m.Page, n, m.Runes)
	}
	return m
}

func mustDone(t *testing.T, s *Store, tk LearnTicket) map[string]int {
	t.Helper()
	res, err := s.LearnDone(tk.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	return res.Counts
}

// saidIn are the user's words of a material in order, without their mark.
func saidIn(m LearnMaterial) []string {
	var out []string
	for _, ss := range m.Sessions {
		if ss.Digest == nil {
			continue
		}
		for _, turn := range ss.Digest.Turns {
			if w, ok := strings.CutPrefix(turn, LearnTurnUser); ok {
				out = append(out, w)
			}
		}
	}
	return out
}

func sessionIDs(m LearnMaterial) []string {
	var out []string
	for _, ss := range m.Sessions {
		out = append(out, ss.Session)
	}
	return out
}

func wantWords(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("words %.200q, want %.200q", got, want)
	}
}

func hoursAgo(s *Store, h float64) int64 {
	return s.nowMs() - int64(h*float64(time.Hour.Milliseconds()))
}

// fillers are n sessions with one short word each, so that a cleanup is due.
func (f *fakeRecords) fillers(t *testing.T, s *Store, prefix string, n int) []string {
	t.Helper()
	var ids []string
	for i := range n {
		id := fmt.Sprintf("%s-%d", prefix, i)
		f.said(t, s, id, hoursAgo(s, 1)+int64(i), "말 "+id)
		ids = append(ids, id)
	}
	return ids
}

// 기준 9·15: 쪽 상한에 걸려 남은 세션은 읽은 것으로 치지 않고 다음 정리의 1쪽에 먼저 나온다. 모든 말이 꼭 한 번 나온다.
func TestLearnReads_넘친_세션은_다음_정리의_1쪽에_먼저_나오고_모든_말이_한_번씩_나온다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	var want []string
	for i := range 20 { // 세션마다 약 7천 자: 한 쪽에 다섯
		word := fmt.Sprintf("%02d ", i) + strings.Repeat("가", 7000)
		f.said(t, s, fmt.Sprintf("s-%02d", i), hoursAgo(s, 40)+int64(i)*1000, word)
		want = append(want, word)
	}
	tk := mustAcquire(t, s)
	var got []string
	for page := 1; page <= 3; page++ {
		m := mustMaterial(t, s, tk, f.options(page))
		if m.Page != page || m.More != (page < 3) || len(m.Sessions) != 5 {
			t.Fatalf("page %d: %d more %v sessions %d", page, m.Page, m.More, len(m.Sessions))
		}
		got = append(got, saidIn(m)...)
	}
	if m := mustMaterial(t, s, tk, f.options(4)); len(m.Sessions) != 0 || m.More || m.Page != 4 {
		t.Fatalf("past the limit: %d sessions more %v", len(m.Sessions), m.More)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountPages] != 3 || counts[LearnCountSessions] != 15 || counts[LearnCountLeft] != 5 || counts[LearnCountAged] != 0 {
		t.Fatalf("counts %v", counts)
	}
	c.t = c.t.Add(25 * time.Hour)
	f.said(t, s, "new", hoursAgo(s, 2), "새 말")
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Sessions != 6 || !d.Due {
		t.Fatalf("due %+v %v", d, err)
	}
	tk = mustAcquire(t, s)
	m := mustMaterial(t, s, tk, f.options(1))
	if ids := sessionIDs(m); len(ids) == 0 || ids[0] != "s-15" {
		t.Fatalf("the backlog must come first: %v", ids)
	}
	for page := 1; ; page++ {
		m = mustMaterial(t, s, tk, f.options(page))
		got = append(got, saidIn(m)...)
		if !m.More {
			break
		}
	}
	wantWords(t, got, append(want, "새 말")...)
	if counts := mustDone(t, s, tk); counts[LearnCountLeft] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

// 기준 10: 읽은 세션이 이어지면 새로 한 말만 나온다. 표를 잡기 10분 전 뒤의 말과 읽는 동안 한 말도 다음 정리에 나온다.
func TestLearnReads_읽은_뒤에_한_말만_다음_정리에_나온다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	ids := f.fillers(t, s, "a", 5)
	f.said(t, s, ids[0], s.nowMs()-LearnSettle.Milliseconds(), "경계의 말")
	f.said(t, s, ids[0], s.nowMs()-LearnSettle.Milliseconds()+1, "경계 뒤의 말")
	tk := mustAcquire(t, s)
	m := mustMaterial(t, s, tk, f.options(1))
	wantWords(t, saidIn(m), "말 a-0", "경계의 말", "말 a-1", "말 a-2", "말 a-3", "말 a-4")
	c.t = c.t.Add(time.Minute)
	f.said(t, s, ids[1], s.nowMs(), "읽는 동안 한 말")
	mustDone(t, s, tk)
	c.t = c.t.Add(25 * time.Hour)
	f.said(t, s, ids[2], hoursAgo(s, 1), "다음 날 한 말")
	if d, err := s.LearnDue(learnHost); err != nil || d.Sessions != 3 || d.Due {
		t.Fatalf("only the sessions that went on count: %+v %v", d, err)
	}
	f.fillers(t, s, "b", 2)
	m = mustMaterial(t, s, mustAcquire(t, s), f.options(1))
	wantWords(t, saidIn(m), "경계 뒤의 말", "읽는 동안 한 말", "다음 날 한 말", "말 b-0", "말 b-1")
}

// 기준 11: 재료를 받고 끝내지 않은 정리가 준 말은 모두 다시 나온다.
func TestLearnReads_끝내지_않은_정리가_준_말은_다음_정리에_다시_나온다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	first := saidIn(mustMaterial(t, s, tk, f.options(1)))
	c.t = c.t.Add(LearnRunTTL + LearnInterval + time.Hour)
	if _, err := s.LearnDone(tk.Ticket); !errors.Is(err, ErrLearnExpired) {
		t.Fatalf("done after the time ran out: %v", err)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM learn_reads WHERE read_at>0 OR prompts>0`); n != 0 {
		t.Fatalf("%d sessions became read", n)
	}
	again := mustAcquire(t, s)
	wantWords(t, saidIn(mustMaterial(t, s, again, f.options(1))), first...)
	mustDone(t, s, again)
	if n := countOf(t, s, `SELECT COUNT(*) FROM learn_reads WHERE read_at=? AND prompts=1 AND run_id='' AND given_at=0`, again.Cutoff); n != 5 {
		t.Fatalf("%d sessions read", n)
	}
}

// 기준 12(기억 쪽): 한 세션의 말이 한 번에 다 들어가지 않으면 나머지가 다음 정리에 이어진다. 경계의 시각이 같은 말은 나뉘지 않는다.
func TestLearnReads_다_싣지_못한_세션은_준_데서_이어진다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "z", 4)
	at := hoursAgo(s, 30)
	var want []string
	for i := range 40 { // 같은 시각에 세 마디씩, 모두 약 2만 자
		w := fmt.Sprintf("%02d %s", i, strings.Repeat("나", 500))
		f.said(t, s, "long", at+int64(i/3)*1000, w)
		want = append(want, w)
	}
	var got []string
	for run := range 4 {
		tk := mustAcquire(t, s)
		m := mustMaterial(t, s, tk, f.options(1))
		if ss, ok := sessionOf(m, "long"); ok {
			if run > 0 && m.Sessions[0].Session != "long" {
				t.Fatalf("run %d: the rest of a session waits longest: %v", run, sessionIDs(m))
			}
			got = append(got, saidIn(LearnMaterial{Sessions: []LearnSession{ss}})...)
		}
		counts := mustDone(t, s, tk)
		if left := counts[LearnCountLeft]; left != map[bool]int{true: 1, false: 0}[len(got) < len(want)] {
			t.Fatalf("run %d: left %d after %d words", run, left, len(got))
		}
		c.t = c.t.Add(25 * time.Hour)
		f.fillers(t, s, fmt.Sprintf("next%d", run), 5)
	}
	wantWords(t, got, want...)
}

// 기준 14: 사람 말이 없는 세션과 기록이 없는 세션은 말이 있는 세션을 모두 실은 뒤에만 나오고, 쪽을 늘리지 않으며, 다시 세지 않는다.
func TestLearnReads_말이_없는_세션은_남은_자리에만_나오고_다시_세지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	for i := range 3 { // 가장 오래됐지만 말이 없다
		id := fmt.Sprintf("quiet-%d", i)
		humanSessions(t, s, learnHost, id, hoursAgo(s, 50))
		f.wordless[id+"-0"] = true
	}
	humanSessions(t, s, learnHost, "gone", hoursAgo(s, 49)) // 기록이 없다
	for i := range 7 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 7000))
	}
	tk := mustAcquire(t, s)
	m := mustMaterial(t, s, tk, f.options(1))
	if ids := sessionIDs(m); !m.More || slices.ContainsFunc(ids, func(id string) bool { return !strings.HasPrefix(id, "s-") }) {
		t.Fatalf("page 1 %v more %v", ids, m.More)
	}
	m = mustMaterial(t, s, tk, f.options(2))
	if ids := sessionIDs(m); m.More || !slices.Equal(ids, []string{"s-5", "s-6", "quiet-0-0", "quiet-1-0", "quiet-2-0", "gone-0"}) {
		t.Fatalf("page 2 %v more %v", ids, m.More)
	}
	if ss, _ := sessionOf(m, "gone-0"); ss.Digest != nil {
		t.Fatalf("a session without a record has ids only: %+v", ss)
	}
	if ss, _ := sessionOf(m, "quiet-0-0"); ss.Digest == nil || ss.Digest.Turns[0] != LearnTurnAssistant+"마지막 답 quiet-0-0" {
		t.Fatalf("a session without words has its last answer: %+v", ss)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountLeft] != 0 || counts[LearnCountSessions] != 11 {
		t.Fatalf("counts %v", counts)
	}
	if d, _ := s.LearnDue(learnHost); d.Sessions != 0 {
		t.Fatalf("counted again: %+v", d)
	}
	// 기록이 없던 세션은 읽은 시각을 옮기지 않았다: 기록을 읽을 수 있게 되고 요청이 더 오면 처음 말부터 나온다.
	c.t = c.t.Add(25 * time.Hour)
	f.words["gone-0"] = []fakeWord{{at: hoursAgo(s, 74), text: "처음에 한 말"}}
	f.said(t, s, "gone-0", hoursAgo(s, 1), "나중에 한 말")
	f.fillers(t, s, "b", 4)
	m = mustMaterial(t, s, mustAcquire(t, s), f.options(1))
	if ids := sessionIDs(m); slices.Contains(ids, "quiet-0-0") || len(ids) != 5 {
		t.Fatalf("sessions %v", ids)
	}
	ss, _ := sessionOf(m, "gone-0")
	wantWords(t, saidIn(LearnMaterial{Sessions: []LearnSession{ss}}), "처음에 한 말", "나중에 한 말")
}

// 말이 있는 세션이 남은 채 끝난 정리는 말이 없는 세션도 읽은 것으로 적지 않고 남은 수에 센다.
func TestLearnReads_말이_있는_세션이_남으면_말_없는_세션도_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	humanSessions(t, s, learnHost, "quiet", hoursAgo(s, 50))
	f.wordless["quiet-0"] = true
	for i := range 7 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 7000))
	}
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	if counts := mustDone(t, s, tk); counts[LearnCountSessions] != 5 || counts[LearnCountLeft] != 3 {
		t.Fatalf("counts %v", counts)
	}
	if d, _ := s.LearnDue(learnHost); d.Sessions != 3 {
		t.Fatalf("sessions left %+v", d)
	}
}

// 말이 없는 세션이 자리보다 많아도 쪽을 늘리지 않고, 싣지 못한 것도 읽은 것으로 적는다.
func TestLearnReads_자리가_없어_싣지_못한_말_없는_세션도_다시_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	for i := range 6 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 6300))
	}
	for i := range 60 {
		id := fmt.Sprintf("quiet-%02d", i)
		humanSessions(t, s, learnHost, id, hoursAgo(s, 30))
		f.wordless[id+"-0"] = true
	}
	tk := mustAcquire(t, s)
	m := mustMaterial(t, s, tk, f.options(1))
	if m.More || len(m.Sessions) <= 6 || len(m.Sessions) >= 66 {
		t.Fatalf("sessions %d more %v: the fixture must fill the page", len(m.Sessions), m.More)
	}
	if again := mustMaterial(t, s, tk, f.options(1)); mustJSON(t, again) != mustJSON(t, m) {
		t.Fatal("the page changed")
	}
	mustDone(t, s, tk)
	if d, _ := s.LearnDue(learnHost); d.Sessions != 0 {
		t.Fatalf("counted again: %+v", d)
	}
}

// 기준 16: 같은 쪽을 다시 청하면, 그 사이 세션이 이어지고 다른 쪽을 받았어도 글자까지 같은 재료가 온다.
func TestLearnReads_같은_쪽을_다시_청하면_같은_재료가_온다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	for i := range 8 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 6900))
	}
	f.said(t, s, "s-2", hoursAgo(s, 39), strings.Repeat("나", 6900)) // 다 싣지 못하는 세션
	humanSessions(t, s, learnHost, "quiet", hoursAgo(s, 30))
	f.wordless["quiet-0"] = true
	injectedEvent(t, s, EventInjectPrompt, "s-0", map[string]any{"memoryIds": []string{"m-1"}})
	tk := mustAcquire(t, s)
	one := mustJSON(t, mustMaterial(t, s, tk, f.options(1)))
	c.t = c.t.Add(time.Minute)
	for i := range 8 {
		f.said(t, s, fmt.Sprintf("s-%d", i), s.nowMs(), "읽는 동안 한 말")
	}
	injectedEvent(t, s, EventInjectPrompt, "s-0", map[string]any{"memoryIds": []string{"m-2"}})
	if got := mustJSON(t, mustMaterial(t, s, tk, f.options(1))); got != one {
		t.Fatalf("page 1 changed:\n%.300s\n%.300s", one, got)
	}
	two := mustJSON(t, mustMaterial(t, s, tk, f.options(2)))
	for page, want := range map[int]string{1: one, 2: two} {
		if got := mustJSON(t, mustMaterial(t, s, tk, f.options(page))); got != want {
			t.Fatalf("page %d changed:\n%.300s\n%.300s", page, want, got)
		}
	}
	if m := mustMaterial(t, s, tk, f.options(3)); len(m.Sessions) != 0 || m.More {
		t.Fatalf("past the last page: %+v", m)
	}
}

// 아직 앞 쪽을 주지 않은 쪽은 비어 있고, 아무것도 적지 않는다.
func TestLearnReads_앞_쪽을_받기_전의_쪽은_비어_있다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	if m := mustMaterial(t, s, tk, f.options(2)); len(m.Sessions) != 0 || m.More {
		t.Fatalf("page 2 before page 1: %+v", m)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM learn_reads`); n != 0 {
		t.Fatalf("%d rows", n)
	}
	wantWords(t, saidIn(mustMaterial(t, s, tk, f.options(0))), "말 a-0", "말 a-1", "말 a-2", "말 a-3", "말 a-4")
}

// 기준 18 앞부분: 읽을 수 있었던 정리가 14번 끝나도록 자리가 나지 않은 세션은 더 기다리지 않고, 그 수가 정리 기록에 한 번 남는다.
func TestLearnReads_14번을_기다린_세션은_빼고_수를_적는다(t *testing.T) {
	for _, others := range []bool{false, true} { // 사이에 도는 다른 호스트의 정리는 차례도 세는 수도 바꾸지 않는다
		t.Run(fmt.Sprintf("다른_호스트의_정리_%v", others), func(t *testing.T) {
			s, c := newTestStore(t)
			f := newFakeRecords()
			one := func(page int) LearnOptions { o := f.options(page); o.Pages = 1; return o }
			for i := range 80 { // 한 번에 다섯씩만 읽히는 밀린 세션
				f.said(t, s, fmt.Sprintf("s-%02d", i), hoursAgo(s, 60)+int64(i)*1000, strings.Repeat("가", 7000))
			}
			read := map[string]bool{}
			var aged []int
			for run := range 17 { // 사흘 간격으로 다섯씩 읽는다. 열다섯째 정리에서, 앞의 14번을 기다렸는데도 못 읽힌 열이 밀려난다
				tk := mustAcquire(t, s)
				for _, id := range sessionIDs(mustMaterial(t, s, tk, one(1))) {
					if read[id] {
						t.Fatalf("run %d: %s read twice", run, id)
					}
					read[id] = true
				}
				aged = append(aged, mustDone(t, s, tk)[LearnCountAged])
				c.t = c.t.Add(36 * time.Hour)
				if others && run >= 5 { // 늦게 시작한 호스트의 하한은 아직 처음 그대로다
					otherHostRun(t, s, fmt.Sprintf("o%d", run), f)
				}
				c.t = c.t.Add(36 * time.Hour)
				f.fillers(t, s, fmt.Sprintf("f%d", run), 5)
			}
			backlog := 0
			for id := range read {
				if strings.HasPrefix(id, "s-") {
					backlog++
				}
			}
			if backlog != 70 || !slices.Equal(aged, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 10, 0, 0}) {
				t.Fatalf("read %d of the backlog, aged %v", backlog, aged)
			}
		})
	}
}

// otherHostRun is one whole cleanup of another host's sessions.
func otherHostRun(t *testing.T, s *Store, prefix string, f *fakeRecords) {
	t.Helper()
	for i := range LearnMinSessions {
		if err := s.RecordActivity(ActivityEvent{Kind: ActivityPrompt, Host: "other", Session: fmt.Sprintf("%s-%d", prefix, i), Prompt: "요청", At: hoursAgo(s, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	tk, err := s.LearnAcquire("other")
	if err != nil {
		t.Fatal(err)
	}
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
}

// 날마다 도는 정리: 날마다 읽을 수 있는 것보다 많이 말하면, 읽을 수 있었던 정리가 14번 끝난 세션부터 밀려난다. 날마다 돌면 14일이다.
// 14번을 다 기다리지 않은 세션은 하나도 버려지지 않는다.
func TestLearnReads_날마다_도는_정리는_14번을_기다린_세션부터_버린다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	const day = 24*time.Hour + time.Minute // 정리 사이는 24시간이 넘어야 한다
	since := map[string]int{}              // 그 세션을 처음 읽을 수 있었던 정리
	read := map[string]bool{}
	total := 0
	for run := range 32 {
		for i := range 12 { // 한 번에 다섯을 읽는데 열둘씩 는다
			id := fmt.Sprintf("d%02d-%d", run, i)
			f.said(t, s, id, hoursAgo(s, 2)+int64(i), strings.Repeat("가", 7000))
			since[id] = run
		}
		tk := mustAcquire(t, s)
		o := f.options(1)
		o.Pages = 1
		for _, id := range sessionIDs(mustMaterial(t, s, tk, o)) {
			read[id] = true
		}
		aged := mustDone(t, s, tk)[LearnCountAged]
		total += aged
		left := 0 // 처음 읽을 수 있었던 정리(1번)부터 지난 정리까지 14번이 끝나도록 못 읽힌 것
		for id, first := range since {
			if !read[id] && first <= run-14 {
				left++
			}
		}
		if total != left {
			t.Fatalf("run %d: %d aged so far, %d waited for 14 runs", run, total, left)
		}
		c.t = c.t.Add(day)
	}
	if total == 0 {
		t.Fatal("the fixture must outgrow the runs")
	}
}

// 14번의 정리를 기다리지 않은 세션의 말은 버려지지 않는다: 3주 만에 돈 정리가 한 번에 다 읽지 못한 것을 그 뒤의 정리들이 끝까지 읽는다.
func TestLearnReads_오래_쉰_뒤_한_번에_못_읽은_세션을_끝까지_읽는다(t *testing.T) {
	for _, oldRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("사이에_옛_버전의_정리_%v", oldRun), func(t *testing.T) {
			s, c := newTestStore(t)
			f := newFakeRecords()
			f.fillers(t, s, "a", 5)
			tk := mustAcquire(t, s)
			mustMaterial(t, s, tk, f.options(1))
			mustDone(t, s, tk)
			want := map[string]bool{}
			for day := range 21 { // 하루에 셋, 한 세션에 약 7천 자
				c.t = c.t.Add(24 * time.Hour)
				for i := range 3 {
					id := fmt.Sprintf("d%02d-%d", day, i)
					f.said(t, s, id, s.nowMs()+int64(i), strings.Repeat("가", 7000))
					want[id] = true
				}
			}
			if oldRun { // 읽은 자리를 모르는 옛 버전이 재료를 주고 끝낸 정리는 읽은 것이 없으니 기다린 것으로도 치지 않는다
				c.t = c.t.Add(time.Hour)
				tk := mustAcquire(t, s)
				if _, err := s.DB().Exec(`UPDATE learn_runs SET state='done', material_at=?, done_at=? WHERE id=?`, s.nowMs(), s.nowMs(), tk.RunID); err != nil {
					t.Fatal(err)
				}
				c.t = c.t.Add(24 * time.Hour)
			}
			c.t = c.t.Add(time.Hour)
			for run := range 5 {
				if len(want) < LearnMinSessions { // 끝에 남은 셋만으로는 정리할 때가 되지 않는다
					for _, id := range f.fillers(t, s, "new", 2) {
						want[id] = true
					}
				}
				if d, err := s.LearnDue(learnHost); err != nil || !d.Due || d.Sessions != len(want) {
					t.Fatalf("run %d: due %+v %v, %d left", run, d, err, len(want))
				}
				tk := mustAcquire(t, s)
				for page := 1; ; page++ {
					m := mustMaterial(t, s, tk, f.options(page))
					for _, id := range sessionIDs(m) {
						if !want[id] {
							t.Fatalf("run %d: %s was not waiting", run, id)
						}
						delete(want, id)
					}
					if !m.More {
						break
					}
				}
				if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 || counts[LearnCountLeft] != len(want) {
					t.Fatalf("run %d: counts %v, %d left", run, counts, len(want))
				}
				c.t = c.t.Add(25 * time.Hour)
			}
			if len(want) != 0 {
				t.Fatalf("%d sessions were never given", len(want))
			}
		})
	}
}

// 기다린 것은 날이 아니라 정리의 수로 센다. 앞 정리가 남긴 세션은 다음 정리가 몇 주 뒤에 돌아도, 정리가 주마다 한 번뿐이어도 끝까지 읽힌다.
func TestLearnReads_정리가_드물어도_밀린_세션을_끝까지_읽는다(t *testing.T) {
	const day = 24 * time.Hour
	for name, gaps := range map[string][]time.Duration{
		"3주를_쉬었다":     {21 * day, 25 * time.Hour, 25 * time.Hour},
		"한_주에_한_번_돈다": {7 * day, 7 * day, 7 * day},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			f := newFakeRecords()
			for i := range 20 {
				f.said(t, s, fmt.Sprintf("s-%02d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 7000))
			}
			for run := range 4 {
				tk := mustAcquire(t, s)
				var want []string
				for i := range 5 {
					want = append(want, fmt.Sprintf("s-%02d", run*5+i))
				}
				if ids := sessionIDs(mustMaterial(t, s, tk, f.options(1))); !slices.Equal(ids, want) {
					t.Fatalf("run %d: sessions %v, want %v", run, ids, want)
				}
				if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 || counts[LearnCountLeft] != 15-5*run {
					t.Fatalf("run %d: counts %v", run, counts)
				}
				if run < len(gaps) {
					c.t = c.t.Add(gaps[run])
				}
			}
		})
	}
}

// 다른 호스트의 정리는 이 호스트의 세션을 읽지 않으므로, 밀린 세션이 기다린 차례로 세지 않는다.
func TestLearnReads_다른_호스트의_정리는_기다린_차례가_아니다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	for i := range 10 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 7000))
	}
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	for run := range 20 {
		c.t = c.t.Add(25 * time.Hour)
		otherHostRun(t, s, fmt.Sprintf("o%d", run), f)
	}
	c.t = c.t.Add(25 * time.Hour)
	tk = mustAcquire(t, s)
	if ids := sessionIDs(mustMaterial(t, s, tk, f.options(1))); !slices.Equal(ids, []string{"s-5", "s-6", "s-7", "s-8", "s-9"}) {
		t.Fatalf("sessions %v", ids)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

// 읽은 자리를 모르는 옛 버전의 정리는 밀린 세션에 차례를 준 것이 아니다: 그 정리가 몇 번 돌았어도 밀린 세션은 그대로 기다린다.
func TestLearnReads_옛_버전의_정리만_돈_동안은_기다린_것으로_치지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	for i := range 10 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 7000))
	}
	tk := mustAcquire(t, s)
	if m := mustMaterial(t, s, tk, f.options(1)); len(m.Sessions) != 5 {
		t.Fatalf("sessions %v", sessionIDs(m))
	}
	mustDone(t, s, tk)
	c.t = c.t.Add(20 * 24 * time.Hour)
	old := mustAcquire(t, s)
	if _, err := s.DB().Exec(`UPDATE learn_runs SET state='done', material_at=?, done_at=? WHERE id=?`, s.nowMs(), s.nowMs(), old.RunID); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(25 * time.Hour)
	tk = mustAcquire(t, s)
	if ids := sessionIDs(mustMaterial(t, s, tk, f.options(1))); !slices.Equal(ids, []string{"s-5", "s-6", "s-7", "s-8", "s-9"}) {
		t.Fatalf("sessions %v", ids)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

// 이 버전의 정리 뒤 3주 동안 옛 버전만 날마다 정리했다. 그동안 쌓인 세션을 이 버전의 다음 정리가 한 번에 다 싣지 못해도, 옛 정리를 기다린
// 차례로 치지 않으므로 그 뒤의 정리가 나머지를 준다.
func TestLearnReads_옛_버전의_정리를_사이에_두고_못_읽은_세션도_끝까지_읽는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	want := map[string]bool{}
	for day := 1; day <= 21; day++ {
		c.t = c.t.Add(25 * time.Hour)
		id := fmt.Sprintf("d%02d", day)
		f.said(t, s, id, hoursAgo(s, 1), strings.Repeat("가", 7000))
		want[id] = true
		if day >= LearnMinSessions {
			old := mustAcquire(t, s)
			if _, err := s.DB().Exec(`UPDATE learn_runs SET state='done', material_at=?, done_at=? WHERE id=?`, s.nowMs(), s.nowMs(), old.RunID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for run := 0; run < 6 && len(want) > 0; run++ {
		c.t = c.t.Add(25 * time.Hour)
		if len(want) < LearnMinSessions {
			for _, id := range f.fillers(t, s, "new", LearnMinSessions) {
				want[id] = true
			}
		}
		tk := mustAcquire(t, s)
		for _, id := range sessionIDs(mustMaterial(t, s, tk, f.options(1))) {
			delete(want, id)
		}
		if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 || counts[LearnCountLeft] != len(want) {
			t.Fatalf("run %d: counts %v, %d left", run, counts, len(want))
		}
	}
	if len(want) != 0 {
		t.Fatalf("never given: %v", want)
	}
}

// 기준 18 뒷부분: 3주 동안 정리가 없었으면 그 3주의 세션이 모두 대상이다. 이 표가 생기기 전에 끝난 정리 뒤여도 같다.
func TestLearnReads_3주_동안_정리가_없었으면_그_3주를_모두_읽는다(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("옛_버전의_정리_뒤_%v", legacy), func(t *testing.T) {
			s, c := newTestStore(t)
			f := newFakeRecords()
			f.fillers(t, s, "a", 5)
			tk := mustAcquire(t, s)
			mustMaterial(t, s, tk, f.options(1))
			mustDone(t, s, tk)
			if legacy {
				forgetReads(t, s)
			}
			var want []string
			for day := range 21 {
				c.t = c.t.Add(24 * time.Hour)
				w := fmt.Sprintf("%d일째 말", day)
				f.said(t, s, fmt.Sprintf("d-%02d", day), s.nowMs(), w)
				want = append(want, w)
			}
			c.t = c.t.Add(time.Hour)
			d, err := s.LearnDue(learnHost)
			if err != nil || !d.Due {
				t.Fatalf("due %+v %v", d, err)
			}
			got := saidIn(mustMaterial(t, s, mustAcquire(t, s), f.options(1)))
			if legacy { // 옛 버전이 본 세션은 끝난 때가 하한보다 앞이라 다시 나오지 않아도 된다
				got = slices.DeleteFunc(got, func(w string) bool { return strings.HasPrefix(w, "말 a-") })
			}
			wantWords(t, got, want...)
		})
	}
}

// forgetReads makes the DB what an earlier version left: finished runs and no learn_reads.
func forgetReads(t *testing.T, s *Store) {
	t.Helper()
	for _, q := range []string{`DELETE FROM learn_reads`, `DELETE FROM meta WHERE key='learn.reads_floor'`,
		`UPDATE learn_runs SET counts='{}', since_at=cutoff_at-604800000`} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// 업데이트한 뒤 첫 정리는 최근 7일부터 읽고, 둘째 정리가 갑자기 그 앞으로 돌아가지 않는다.
func TestLearnReads_첫_정리의_하한을_둘째_정리도_지킨다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.said(t, s, "old", hoursAgo(s, 9*24), "첫 정리의 하한보다 앞선 말")
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	if ids := sessionIDs(mustMaterial(t, s, tk, f.options(1))); len(ids) != 5 {
		t.Fatalf("first run %v", ids)
	}
	mustDone(t, s, tk)
	c.t = c.t.Add(25 * time.Hour)
	f.fillers(t, s, "b", 5)
	tk = mustAcquire(t, s)
	if ids := sessionIDs(mustMaterial(t, s, tk, f.options(1))); slices.Contains(ids, "old") || len(ids) != 5 {
		t.Fatalf("second run %v", ids)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountAged] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

// 이 버전이 준 재료를 이 표를 모르는 옛 버전이 완료하면 아무것도 읽은 것이 되지 않고, 하한도 그대로라 오래 밀렸던 말까지 다시 나온다.
func TestLearnReads_옛_버전이_완료한_정리는_아무것도_확정하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	forgetReads(t, s)
	c.t = c.t.Add(21 * 24 * time.Hour)
	for i := range 5 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 20*24)+int64(i), fmt.Sprintf("20일 전의 말 %d", i))
	}
	tk = mustAcquire(t, s)
	want := saidIn(mustMaterial(t, s, tk, f.options(1)))
	if len(want) != 5 {
		t.Fatalf("words %v", want)
	}
	// 옛 버전의 완료: 표를 done으로 바꾸고 활동 줄을 남길 뿐이다.
	if _, err := s.DB().Exec(`UPDATE learn_runs SET state='done', done_at=? WHERE id=?`, s.nowMs(), tk.RunID); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(25 * time.Hour)
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Sessions != 5 || !d.Due {
		t.Fatalf("due %+v %v", d, err)
	}
	wantWords(t, saidIn(mustMaterial(t, s, mustAcquire(t, s), f.options(1))), want...)
}

// 옛 버전이 재료를 준 정리를 이 버전이 완료해도 읽은 것이 되지 않는다.
func TestLearnReads_옛_버전이_재료를_준_정리를_완료해도_확정하지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	if _, err := s.DB().Exec(`UPDATE learn_runs SET state='material', material_at=?, expires_at=? WHERE id=?`,
		s.nowMs(), tk.CreatedAt+LearnRunTTL.Milliseconds(), tk.RunID); err != nil {
		t.Fatal(err)
	}
	mustDone(t, s, tk)
	c.t = c.t.Add(25 * time.Hour)
	if m := mustMaterial(t, s, mustAcquire(t, s), f.options(1)); len(saidIn(m)) != 5 {
		t.Fatalf("words %v", saidIn(m))
	}
}

// 기록을 읽다가 실패한 세션은 id만 실리고, 다음 정리에 말이 나온다.
func TestLearnReads_읽다가_실패한_세션은_읽은_것으로_치지_않는다(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("다시_청함_%v", repeated), func(t *testing.T) {
			s, c := newTestStore(t)
			f := newFakeRecords()
			f.fillers(t, s, "a", 5)
			f.failing["a-1"] = true
			tk := mustAcquire(t, s)
			m := mustMaterial(t, s, tk, f.options(1))
			if ss, ok := sessionOf(m, "a-1"); !ok || ss.Digest != nil || m.DigestErrors != 1 {
				t.Fatalf("session %+v errors %d", ss, m.DigestErrors)
			}
			if repeated && mustJSON(t, mustMaterial(t, s, tk, f.options(1))) != mustJSON(t, m) {
				t.Fatal("the page changed")
			}
			if counts := mustDone(t, s, tk); counts[LearnCountLeft] != 1 {
				t.Fatalf("counts %v", counts)
			}
			f.failing["a-1"] = false
			c.t = c.t.Add(25 * time.Hour)
			f.fillers(t, s, "b", 4)
			if words := saidIn(mustMaterial(t, s, mustAcquire(t, s), f.options(1))); !slices.Contains(words, "말 a-1") || len(words) != 5 {
				t.Fatalf("words %v", words)
			}
		})
	}
}

// 다시 청한 쪽에서 한 세션의 기록을 읽지 못하면, 준 것으로 적은 것을 물려 다음 정리에 그 말이 다시 나온다.
func TestLearnReads_다시_준_쪽에_싣지_못한_말은_읽은_것으로_남지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	f.failing["a-3"] = true
	if m := mustMaterial(t, s, tk, f.options(1)); m.DigestErrors != 1 || len(m.Sessions) != 5 || len(saidIn(m)) != 4 {
		t.Fatalf("repeated page %+v", m)
	}
	f.failing["a-3"] = false
	if counts := mustDone(t, s, tk); counts[LearnCountLeft] != 1 {
		t.Fatalf("counts %v", counts)
	}
	c.t = c.t.Add(25 * time.Hour)
	f.fillers(t, s, "b", 4)
	if words := saidIn(mustMaterial(t, s, mustAcquire(t, s), f.options(1))); !slices.Contains(words, "말 a-3") {
		t.Fatalf("words %v", words)
	}
}

// 앞 세션을 이어받은 세션의 기록에는 앞 세션의 말이 옛 시각으로 베껴져 있다. 앞 세션이 그 말을 줄 수 있으면(정리가 읽는 세션이고 기록
// 파일이 있다) 이 세션에서는 시작한 뒤의 말만 읽는다. 줄 수 없으면 베껴진 말도 여기서 읽는다: 빼기만 하면 아무도 주지 않은 말이 읽은
// 것이 된다. 베껴진 말은 앞 세션의 마지막 활동보다 늦을 수 없으므로, 활동 줄이 늦게 생긴 세션의 자기 말은 빠지지 않는다.
func TestLearnReads_이어받은_세션은_시작한_뒤의_말만_준다(t *testing.T) {
	own := []string{"자기 첫 말", "자기 둘째 말", "자기 말"}
	all := append([]string{"베낀 말", "줄이 생기기 앞의 말"}, own...)
	for name, tc := range map[string]struct {
		setup string // 앞 세션의 줄을 바꾼다
		gone  bool   // 앞 세션의 기록 파일이 없다
		want  []string
	}{
		"앞 세션을 읽는다":       {"", false, own},
		"앞 세션의 기록이 없다":    {"", true, all},
		"앞 세션의 줄이 없다":     {`DELETE FROM activity WHERE session='parent'`, false, all},
		"사람의 세션이 아니다":     {`UPDATE activity SET launcher='host' WHERE session='parent'`, false, all},
		"앞 세션에 센 요청이 없다":  {`UPDATE activity SET prompts=0 WHERE session='parent'`, false, all},
		"다른 호스트의 같은 이름이다": {`UPDATE activity SET host='codex' WHERE session='parent'`, false, all},
		// 시작과 첫 요청의 활동이 남지 않아 둘째 요청이 줄을 만들었다: 앞 세션은 그 앞에 끝났다.
		"활동 줄이 늦게 생겼다": {`UPDATE activity SET last_at=started_at WHERE session='parent'`, false, all[1:]},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			f := newFakeRecords()
			f.fillers(t, s, "a", 5)
			copied := hoursAgo(s, 20)
			f.said(t, s, "parent", copied, "베낀 말")
			if _, err := s.DB().Exec(`UPDATE activity SET last_at=? WHERE session='parent'`, hoursAgo(s, 1)); err != nil {
				t.Fatal(err)
			}
			if !tc.gone {
				f.changed["parent"] = hoursAgo(s, 1)
			}
			start := hoursAgo(s, 10)
			// 활동 줄을 첫 요청의 훅이 만들면, 기록에 적힌 그 요청의 시각이 줄의 시작보다 조금 앞선다.
			f.words["child"] = []fakeWord{{at: copied, text: "베낀 말"}, {at: start - time.Hour.Milliseconds(), text: "줄이 생기기 앞의 말"}, {at: start - 500, text: "자기 첫 말"}}
			f.said(t, s, "child", start, "자기 둘째 말")
			f.said(t, s, "child", start+1000, "자기 말")
			for id, cur := range map[string]TranscriptCursor{"parent": {Path: "p"}, "child": {Path: "x", ParentSession: "parent", ParentVia: "fork"}} {
				if ok, err := s.AdvanceTranscript(learnHost, id, nil, cur); err != nil || !ok {
					t.Fatalf("cursor %v %v", ok, err)
				}
			}
			if tc.setup != "" {
				if _, err := s.DB().Exec(tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			tk := mustAcquire(t, s)
			for range 2 { // 다시 청해도 같다
				ss, ok := sessionOf(mustMaterial(t, s, tk, f.options(1)), "child")
				if !ok {
					t.Fatal("the child is missing")
				}
				wantWords(t, saidIn(LearnMaterial{Sessions: []LearnSession{ss}}), tc.want...)
			}
		})
	}
}

// 재료를 준 뒤에 앞 세션의 기록이 없어지면 같은 쪽을 다시 줄 때 베껴진 말도 들어간다. 그 탓에 준 데까지의 말이 다 실리지 않으면 읽은
// 것으로 두지 않는다: 다음 정리가 처음부터 준다.
func TestLearnReads_다시_주는_사이에_앞_세션의_기록이_없어져도_말을_잃지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	f.said(t, s, "parent", hoursAgo(s, 21), "첫 "+strings.Repeat("가", 7000))
	f.said(t, s, "parent", hoursAgo(s, 20), "둘째 "+strings.Repeat("가", 7000))
	f.changed["parent"] = hoursAgo(s, 20)
	f.words["child"] = slices.Clone(f.words["parent"])
	f.said(t, s, "child", hoursAgo(s, 10), "자기 말")
	if ok, err := s.AdvanceTranscript(learnHost, "child", nil, TranscriptCursor{Path: "x", ParentSession: "parent", ParentVia: "fork"}); err != nil || !ok {
		t.Fatalf("cursor %v %v", ok, err)
	}
	tk := mustAcquire(t, s)
	ss, _ := sessionOf(mustMaterial(t, s, tk, f.options(1)), "child")
	wantWords(t, saidIn(LearnMaterial{Sessions: []LearnSession{ss}}), "자기 말")
	delete(f.words, "parent")
	delete(f.changed, "parent")
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	var got []string
	for run := range 3 {
		c.t = c.t.Add(25 * time.Hour)
		f.fillers(t, s, fmt.Sprintf("b%d", run), 5)
		tk := mustAcquire(t, s)
		if ss, ok := sessionOf(mustMaterial(t, s, tk, f.options(1)), "child"); ok {
			got = append(got, saidIn(LearnMaterial{Sessions: []LearnSession{ss}})...)
		}
		mustDone(t, s, tk)
	}
	wantWords(t, got, f.words["child"][0].text, f.words["child"][1].text, "자기 말")
}

// 하한 밖의 앞 세션은 정리가 더 읽지 않는다: 읽은 데까지만 빼고, 나머지는 베껴 둔 이어받은 세션이 준다.
func TestLearnReads_더_읽지_않는_앞_세션의_말은_이어받은_세션이_준다(t *testing.T) {
	const day = 24
	for name, tc := range map[string]struct {
		readAt float64 // 앞 세션을 읽은 자리(몇 시간 전), 0은 읽은 적이 없다
		want   []string
	}{
		"읽은 적이 없다":  {0, []string{"먼저 한 말", "나중에 한 말", "자기 말"}},
		"앞부분만 읽었다":  {10*day - 1, []string{"나중에 한 말", "자기 말"}},
		"끝까지 다 읽었다": {8 * day, []string{"자기 말"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			f := newFakeRecords()
			f.fillers(t, s, "a", 5)
			f.said(t, s, "parent", hoursAgo(s, 10*day), "먼저 한 말")
			f.said(t, s, "parent", hoursAgo(s, 9*day), "나중에 한 말")
			f.changed["parent"] = hoursAgo(s, 9*day)
			f.words["child"] = slices.Clone(f.words["parent"])
			f.said(t, s, "child", hoursAgo(s, 10), "자기 말")
			for id, cur := range map[string]TranscriptCursor{"parent": {Path: "p"}, "child": {Path: "x", ParentSession: "parent", ParentVia: "fork"}} {
				if ok, err := s.AdvanceTranscript(learnHost, id, nil, cur); err != nil || !ok {
					t.Fatalf("cursor %v %v", ok, err)
				}
			}
			if tc.readAt > 0 {
				if _, err := s.DB().Exec(`INSERT INTO learn_reads(host,session,read_at,prompts) VALUES(?,'parent',?,1)`, learnHost, hoursAgo(s, tc.readAt)); err != nil {
					t.Fatal(err)
				}
			}
			tk := mustAcquire(t, s)
			for range 2 {
				m := mustMaterial(t, s, tk, f.options(1))
				if _, ok := sessionOf(m, "parent"); ok {
					t.Fatal("the parent is still read")
				}
				ss, _ := sessionOf(m, "child")
				wantWords(t, saidIn(LearnMaterial{Sessions: []LearnSession{ss}}), tc.want...)
			}
		})
	}
}

// 요청으로 세지 않는 말(질문 카드의 답)만 더 있는 세션도 기록 파일이 바뀐 것으로 알아보고 읽는다.
func TestLearnReads_요청_수가_그대로여도_기록이_바뀐_세션을_본다(t *testing.T) {
	s, c := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	c.t = c.t.Add(25 * time.Hour)
	at := hoursAgo(s, 24)
	f.words["a-2"] = append(f.words["a-2"], fakeWord{at: at, text: "카드의 답", card: true})
	f.changed["a-2"] = at
	f.changed["a-3"] = tk.Cutoff - 1 // 읽은 자리보다 앞서 바뀌었다
	if d, _ := s.LearnDue(learnHost); d.Sessions != 0 {
		t.Fatalf("due counts requests only: %+v", d)
	}
	f.fillers(t, s, "b", 5)
	words := saidIn(mustMaterial(t, s, mustAcquire(t, s), f.options(1)))
	if !slices.Contains(words, "카드의 답") || len(words) != 6 {
		t.Fatalf("words %v", words)
	}
}

// 기준 15: 쪽 수는 설정(Pages)을 넘지 않고, 응답이 주는 자리(MaxRunes)가 작으면 재료도 그 안이다.
func TestLearnReads_쪽_수와_글자_상한을_지킨다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	for i := range 40 {
		f.said(t, s, fmt.Sprintf("s-%02d", i), hoursAgo(s, 40)+int64(i), strings.Repeat("가", 3000))
	}
	for i := range 40 {
		mustSave(t, s, aiLearns(KindLesson, fmt.Sprintf("주제 없는 기억 %d %s", i, strings.Repeat("긴 제목 ", 20)), ""))
	}
	tk := mustAcquire(t, s)
	seen := 0
	for page := 1; page <= 5; page++ {
		o := f.options(page)
		o.Pages, o.MaxRunes = 2, 15000
		m := mustMaterial(t, s, tk, o)
		if m.Runes > 15000 || m.More != (page < 2) || (page <= 2) != (len(m.Sessions) > 0) {
			t.Fatalf("page %d: %d runes, more %v, %d sessions", page, m.Runes, m.More, len(m.Sessions))
		}
		if (page == 1) != (len(m.Topicless) > 0) {
			t.Fatalf("page %d has %d topicless memories", page, len(m.Topicless))
		}
		seen += len(m.Sessions)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountPages] != 2 || counts[LearnCountLeft] != 40-seen {
		t.Fatalf("counts %v after %d sessions", counts, seen)
	}
	if (LearnOptions{}).pages() != DefaultLearnPages || (LearnOptions{Pages: 99}).pages() != MaxLearnPages || (LearnOptions{Pages: -1}).pages() != MinLearnPages {
		t.Fatal("pages out of range")
	}
}

func TestLearnReads_넣은_기억의_id는_최근_20개까지다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	for i := range 30 {
		injectedEvent(t, s, EventInjectPrompt, "a-0", map[string]any{"memoryIds": []string{fmt.Sprintf("m-%02d", i)}})
	}
	injectedEvent(t, s, EventInjectPrompt, "a-0", map[string]any{"memoryIds": []string{"m-00"}}) // 다시 넣은 것은 최근 것이다
	ss, _ := sessionOf(mustMaterial(t, s, mustAcquire(t, s), f.options(1)), "a-0")
	if len(ss.Injected) != 20 || ss.Injected[19] != "m-00" || ss.Injected[0] != "m-11" {
		t.Fatalf("injected %v", ss.Injected)
	}
}

// 읽은 양을 적는 수(쪽, 세션, 남음, 밀려남)는 바뀐 것으로 세지 않고, 안에서만 쓰는 표지는 활동 기록에 남지 않는다.
func TestLearnReads_읽은_양의_수는_결과_줄이_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	v, err := s.LearnView()
	if err != nil || v.Result == nil || v.Result.Total() != 0 {
		t.Fatalf("result %+v %v", v.Result, err)
	}
	var summary string
	if err := s.DB().QueryRow(`SELECT summary FROM activity WHERE session=?`, "learn-"+tk.RunID).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "learn aged=0 left=0 pages=1 sessions=5" {
		t.Fatalf("summary %q", summary)
	}
}

// 같은 쪽을 여러 연결이 함께 청해도 한 번만 적히고, 모두 적힌 것과 같은 재료를 받는다. 만드는 사이에 세션이 이어진다.
func TestLearnReads_같은_쪽을_동시에_청해도_재료와_적은_것이_하나다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	const callers = 6
	var stores []*Store
	for range callers {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stores = append(stores, s)
	}
	f := newFakeRecords()
	for i := range 12 {
		f.said(t, stores[0], fmt.Sprintf("s-%02d", i), hoursAgo(stores[0], 30)+int64(i), strings.Repeat("가", 6500))
	}
	tk := mustAcquire(t, stores[0])
	for page := 1; page <= 2; page++ {
		// 문: 모두가 요지를 만들기 시작한 뒤에야 첫 요지가 나온다. 그래서 적기 전의 만들기가 반드시 겹친다.
		var gate sync.WaitGroup
		gate.Add(callers)
		got := make([]string, callers)
		errs := make([]error, callers)
		var wg sync.WaitGroup
		for i, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				o := f.options(page)
				var once, failed sync.Once
				o.Digest = func(host, session string, w LearnWindow) (LearnDigest, error) {
					once.Do(func() { gate.Done(); gate.Wait() })
					var err error
					if session == fmt.Sprintf("s-%02d", i) { // 저마다 다른 세션을 처음 한 번 못 읽는다: 만든 쪽이 서로 다르다
						failed.Do(func() { err = errors.New("read failed") })
					}
					if err != nil {
						return LearnDigest{}, err
					}
					return f.digest(host, session, w)
				}
				m, err := s.LearnMaterial(tk.Ticket, o)
				b, _ := json.Marshal(m)
				got[i], errs[i] = string(b), err
			}()
		}
		wg.Wait()
		for i := range callers {
			if errs[i] != nil {
				t.Fatalf("page %d caller %d: %v", page, i, errs[i])
			}
			if got[i] != got[0] {
				t.Fatalf("page %d: callers got different material", page)
			}
		}
		var m LearnMaterial
		if err := json.Unmarshal([]byte(got[0]), &m); err != nil {
			t.Fatal(err)
		}
		if n := countOf(t, stores[0], `SELECT COUNT(*) FROM learn_reads WHERE run_id=? AND page=?`, tk.RunID, page); n != len(m.Sessions) || n == 0 {
			t.Fatalf("page %d: %d recorded, %d given", page, n, len(m.Sessions))
		}
	}
}

// 쪽을 만드는 사이에 다른 호출이 같은 쪽을 먼저 적으면, 만든 것을 버리고 적힌 것과 같은 재료를 준다.
func TestLearnReads_늦게_만든_쪽은_버리고_적힌_쪽을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	var first string
	o := f.options(1)
	o.Digest = func(host, session string, w LearnWindow) (LearnDigest, error) {
		if first == "" { // 늦은 쪽은 이 세션을 못 읽었다. 그 사이 다른 호출이 다섯을 모두 주었다
			first = mustJSON(t, mustMaterial(t, s, tk, f.options(1)))
			return LearnDigest{}, errors.New("read failed")
		}
		return f.digest(host, session, w)
	}
	if got := mustJSON(t, mustMaterial(t, s, tk, o)); got != first {
		t.Fatalf("two contents of one page:\n%.400s\n%.400s", first, got)
	}
	if counts := mustDone(t, s, tk); counts[LearnCountPages] != 1 || counts[LearnCountLeft] != 0 {
		t.Fatalf("counts %v", counts)
	}
}

// 재료를 만드는 사이에 정리가 끝나면, 주지 못한 쪽은 읽은 것으로 남지 않고 오류가 온다.
func TestLearnReads_쪽을_만드는_사이에_완료되면_그_쪽은_적히지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	f := newFakeRecords()
	for i := range 8 {
		f.said(t, s, fmt.Sprintf("s-%d", i), hoursAgo(s, 30)+int64(i), strings.Repeat("가", 6500))
	}
	tk := mustAcquire(t, s)
	first := mustMaterial(t, s, tk, f.options(1))
	o := f.options(2)
	var once sync.Once
	o.Digest = func(host, session string, w LearnWindow) (LearnDigest, error) {
		once.Do(func() { mustDone(t, s, tk) })
		return f.digest(host, session, w)
	}
	if m, err := s.LearnMaterial(tk.Ticket, o); !errors.Is(err, ErrLearnFinished) {
		t.Fatalf("a page after done: %+v %v", m, err)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM learn_reads WHERE read_at>0`); n != len(first.Sessions) {
		t.Fatalf("%d sessions read, %d given", n, len(first.Sessions))
	}
}

// 완료와 재료가 여러 번 부딪혀도, 읽은 것이 된 세션은 모두 어느 응답에 실려 있던 것이다.
func TestLearnReads_완료와_재료가_겹쳐도_받지_못한_말은_읽은_것이_되지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for round := range 8 {
		path := filepath.Join(t.TempDir(), "memory.db")
		a, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		f := newFakeRecords()
		for i := range 10 {
			f.said(t, a, fmt.Sprintf("s-%d", i), hoursAgo(a, 30)+int64(i), strings.Repeat("가", 6500))
		}
		tk := mustAcquire(t, a)
		given := map[string]bool{}
		for _, id := range sessionIDs(mustMaterial(t, a, tk, f.options(1))) {
			given[id] = true
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if m, err := a.LearnMaterial(tk.Ticket, f.options(2)); err == nil {
				for _, id := range sessionIDs(m) {
					given[id] = true
				}
			} else if !errors.Is(err, ErrLearnFinished) {
				t.Errorf("round %d: %v", round, err)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if _, err := b.LearnDone(tk.Ticket); err != nil {
				t.Errorf("round %d: done %v", round, err)
			}
		}()
		close(start)
		wg.Wait()
		rows, err := a.DB().Query(`SELECT session FROM learn_reads WHERE read_at>0`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			if !given[id] {
				t.Errorf("round %d: %s became read and no one got it", round, id)
			}
		}
		rows.Close()
		a.Close()
		b.Close()
	}
}

// 표가 없던 DB를 열면 표만 더해진다: 스키마 버전은 그대로이고, 있던 정리 기록·활동 기록·기억은 바뀌지 않으며, 첫 정리는 그 기록
// 뒤부터 읽는다.
func TestLearnReads_표가_없던_DB를_열면_있던_것은_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeRecords()
	mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	f.fillers(t, s, "a", 5)
	tk := mustAcquire(t, s)
	mustMaterial(t, s, tk, f.options(1))
	mustDone(t, s, tk)
	forgetReads(t, s)
	if _, err := s.DB().Exec(`DROP TABLE learn_reads`); err != nil {
		t.Fatal(err)
	}
	dump := func(s *Store) string {
		var out strings.Builder
		for _, q := range []string{`SELECT id||title||state||version FROM memories ORDER BY id`, `SELECT host||session||started_at||last_at||prompts FROM activity ORDER BY session`,
			`SELECT id||state||created_at||since_at||cutoff_at||done_at||counts FROM learn_runs ORDER BY id`, `PRAGMA user_version`} {
			rows, err := s.DB().Query(q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				out.WriteString(line + "\n")
			}
			rows.Close()
		}
		return out.String()
	}
	before := dump(s)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if after := dump(s); after != before {
		t.Fatalf("the DB changed:\n%s\n%s", before, after)
	}
	if n := countOf(t, s, `SELECT COUNT(*) FROM learn_reads`); n != 0 {
		t.Fatalf("%d rows", n)
	}
	d, err := s.LearnDue(learnHost)
	if err != nil || d.Since != s.nowMs()-LearnFirstLookback.Milliseconds() && d.Since > tk.Cutoff {
		t.Fatalf("due %+v %v", d, err)
	}
}
