package cloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 정리의 보고를 도구에서 서버까지 본다: 진짜 도구 서버, 진짜 보낼 목록, 진짜 서버다.

const (
	talkText   = "대화에만 있는 말이라 서버로 나가면 안 된다"
	talkFolder = "/home/someone/secret-folder"
)

// cleaner is a computer whose cleanup has read its conversations and reports.
type cleaner struct {
	*sending
	local  *memory.Store
	spoke  int64 // 정리가 읽은 대화의 마지막 말
	tools  *mcp.ClientSession
	ticket string
	wrap   func(*mcpserver.Cloud) // 이 컴퓨터가 서버에 닿는 길을 바꾼다
}

func (c *cleaner) Digest(_ *memory.Store, _, _ string, w memory.LearnWindow) (memory.LearnDigest, error) {
	return memory.LearnDigest{Turns: []string{memory.LearnTurnUser + talkText}, Through: w.Until, Readable: true, Spoke: true}, nil
}
func (c *cleaner) Said(*memory.Store, string, string, string) (bool, error) { return true, nil }
func (c *cleaner) ChangedAt(*memory.Store, string, string) (int64, error)   { return c.spoke, nil }
func (c *cleaner) SpokeAt(*memory.Store, string, string, int64) (int64, error) {
	return c.spoke, nil
}

// cleanerOn is the tool server of s's cleanup over the memories local, which the caller opened.
func cleanerOn(s *sending, local *memory.Store) *cleaner {
	s.t.Helper()
	c := &cleaner{sending: s, local: local}
	srv := mcpserver.New(local, mcpserver.Options{Version: "test", Project: "project:" + talkFolder, Dir: talkFolder, Host: "claude", Session: "main", Transcript: c,
		Cloud: func() (mcpserver.Cloud, bool) {
			out, ok := s.d.Space()
			if c.wrap != nil {
				c.wrap(&out)
			}
			return out, ok
		}})
	ct, st := mcp.NewInMemoryTransports()
	_, err := srv.Connect(s.t.Context(), st, nil)
	must(s.t, err)
	c.tools, err = mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(s.t.Context(), ct, nil)
	must(s.t, err)
	s.t.Cleanup(func() { c.tools.Close() })
	return c
}

// cleanerOf gives s a cleanup that has not read anything yet (read). New memories go to the server.
func cleanerOf(s *sending) *cleaner {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	local, err := memory.Open(filepath.Join(s.t.TempDir(), "memory.db"))
	must(s.t, err)
	s.t.Cleanup(func() { local.Close() })
	_, err = s.d.Choose(func(c *Choice) error { c.All = true; return nil })
	must(s.t, err)
	c := cleanerOn(s, local)
	for i := range memory.LearnMinSessions {
		must(s.t, local.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: "claude", Session: fmt.Sprintf("talk-%d", i),
			Prompt: talkText, Cwd: talkFolder, At: time.Now().Add(-time.Hour - time.Duration(i)*time.Minute).UnixMilli()}))
	}
	return c
}

func (c *cleaner) call(name string, args, out any) {
	c.t.Helper()
	res, err := c.tools.CallTool(c.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	must(c.t, err)
	if res.IsError {
		c.t.Fatalf("%s: %s", name, res.Content[0].(*mcp.TextContent).Text)
	}
	b, err := json.Marshal(res.StructuredContent)
	must(c.t, err)
	must(c.t, json.Unmarshal(b, out))
}

// read begins the cleanup and gives it its material.
func (c *cleaner) read() *cleaner {
	c.t.Helper()
	tk, err := c.local.LearnAcquire("claude")
	must(c.t, err)
	c.ticket, c.spoke = tk.Ticket, time.Now().UnixMilli()
	var out map[string]any
	c.call("memory_learn_material", map[string]any{"ticket": c.ticket}, &out)
	return c
}

func (c *cleaner) report(items ...memory.LearnItem) memory.LearnReportResult {
	c.t.Helper()
	var out memory.LearnReportResult
	c.call("memory_learn_report", map[string]any{"ticket": c.ticket, "items": items}, &out)
	if len(out.Items) != len(items) {
		c.t.Fatalf("항목 %d개에 결과 %d개", len(items), len(out.Items))
	}
	return out
}

// ours is a memory of this computer alone.
func (c *cleaner) ours(title string) string {
	c.t.Helper()
	m, err := c.local.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Body: title, Scope: memory.ScopeGlobal, Source: memory.Source{Kind: memory.SourceWork}})
	must(c.t, err)
	return m.ID
}

// said is a memory of the server that the replica holds.
func (c *cleaner) said(title string) string {
	c.t.Helper()
	m := c.save(title)
	must(c.t, c.sync())
	return m.ID
}

func learnedFact(title string) memory.LearnItem {
	return memory.LearnItem{Kind: memory.LearnAdd, Host: "claude", Session: "talk-0", MemoryKind: memory.KindFact, AppliesTo: "user", Title: title,
		Body: title + "의 본문", Quote: "근거가 된 말"}
}

func learnedEdit(id, body string) memory.LearnItem {
	return memory.LearnItem{Kind: memory.LearnEdit, Host: "claude", Session: "talk-0", MemoryID: id, Body: body}
}

// outcomes are what became of the items, one word each: applied, the reason or the state.
func outcomes(res memory.LearnReportResult) (out []string) {
	for _, it := range res.Items {
		switch {
		case it.Applied:
			out = append(out, "applied")
		case it.State != "":
			out = append(out, it.State)
		default:
			out = append(out, it.Reason)
		}
	}
	return out
}

func wantOutcomes(t *testing.T, res memory.LearnReportResult, want ...string) {
	t.Helper()
	if got := outcomes(res); !slices.Equal(got, want) {
		t.Errorf("결과 %q, 바랐던 것 %q", got, want)
	}
	waits := slices.ContainsFunc(res.Items, func(it memory.LearnItemResult) bool { return it.State != "" })
	if waits != (res.Notice != "") {
		t.Errorf("알리는 말 %q", res.Notice)
	}
}

// lines are the lines of the server's ledger that the cleanup made.
func (s *sending) learnedLines() (out []memory.LedgerEntry) {
	s.t.Helper()
	testtier.Heavy(s.t, "SQLite")
	st, _, err := memory.OpenRead(s.server())
	must(s.t, err)
	defer st.Close()
	all, err := st.Ledger(memory.LedgerFilter{})
	must(s.t, err)
	for _, e := range all {
		if e.Channel == memory.ChannelLearnReport {
			out = append(out, e)
		}
	}
	return out
}

// lose has the server do the writes and no answer of them come.
func (s *sending) lose() {
	s.ask(func(_ http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(httptest.NewRecorder())
		panic(http.ErrAbortHandler)
	})
}

func TestLearn_한_보고의_항목이_저마다_제_곳에_적용되고_대화는_나가지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	theirs, mine := c.said("서버의 사실"), c.ours("여기의 사실")
	c.read()
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	add := learnedFact("새로 배운 사실")
	add.Quote, add.Note = "토큰은 "+secret+" 이다", "까닭"
	res := c.report(learnedEdit(theirs, "서버에서 고친 글"), learnedEdit(mine, "여기서 고친 글"), add,
		memory.LearnItem{Kind: memory.LearnLink, MemoryID: mine, OtherID: theirs}, learnedEdit("m-0123456789ab", "없는 것"))
	wantOutcomes(t, res, "applied", "applied", "applied", memory.LearnRejectOtherSpace, memory.LearnRejectNotLive)
	if m, _ := s.there(theirs); m.Body != "서버에서 고친 글" {
		t.Errorf("서버의 글 %q", m.Body)
	}
	if m, err := c.local.Get(mine); err != nil || m.Body != "여기서 고친 글" {
		t.Errorf("여기의 글 %q %v", m.Body, err)
	}
	s.once("새로 배운 사실", "서버의 사실") // 사본에도 바로 보이고 목록에 남지 않는다
	lines := s.learnedLines()
	if len(lines) != 1 || len(s.got) != 1 || lines[0].ID != s.got[0] || !slices.Equal(res.Items[0].LedgerIDs, s.got) || !slices.Equal(res.Items[2].LedgerIDs, s.got) {
		t.Errorf("원장 %+v, 보낸 것 %v, 결과 %+v", lines, s.got, res.Items)
	}
	for _, no := range []string{talkText, talkFolder, secret, mine, "없는 것"} {
		if strings.Contains(s.text[0], no) {
			t.Errorf("본문에 %q가 있다", no)
		}
	}
	var in cloudapi.LearnIn
	must(t, json.Unmarshal([]byte(s.text[0]), &in))
	if in.Items[0].EvidenceAt != c.spoke || in.Since.Epoch == "" || in.MadeAt == 0 || in.SentAt < in.MadeAt {
		t.Errorf("보낸 것 %+v", in)
	}
}

// 답을 잃어도, 모두 거절됐어도, 다시 보낸 것은 다시 적용되지 않는다.
func TestLearn_답을_잃은_보고는_다시_보내도_한_번만_적용된다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id, core := c.said("서버의 사실"), c.said("핵심 사실")
	_, err := s.write(mcpserver.Sending{Name: "memory_update", Args: mcpserver.UpdateIn{ID: core, Action: "pin"}})
	must(t, err)
	c.read()
	s.lose()
	sent := len(s.got)
	res := c.report(learnedEdit(id, "정리가 고친 글"), learnedFact("새로 배운 사실"))
	wantOutcomes(t, res, memory.LearnUnsent, memory.LearnUnsent)
	s.ask(nil)
	if did := s.drain(); did.Sent != 1 {
		t.Errorf("다시 보낸 것 %+v", did)
	}
	s.once("서버의 사실", "핵심 사실", "새로 배운 사실")
	if got := s.got[sent:]; len(got) != 2 || got[0] != got[1] {
		t.Errorf("보낸 op %v", got)
	}
	if m, _ := s.there(id); m.Version != 2 || len(s.learnedLines()) != 1 {
		t.Errorf("버전 %d, 원장 %d줄", m.Version, len(s.learnedLines()))
	}

	s.lose()
	wantOutcomes(t, c.report(memory.LearnItem{Kind: memory.LearnPin, MemoryID: core}), memory.LearnUnsent) // 이미 핵심이라 거절된다
	s.ask(nil)
	s.later()
	_, err = s.write(mcpserver.Sending{Name: "memory_update", Args: mcpserver.UpdateIn{ID: core, Action: "unpin"}})
	must(t, err)
	s.drain()
	if m, _ := s.there(core); m.Pinned || len(s.list()) != 0 {
		t.Errorf("거절된 것이 다시 적용됐다: 핵심 %v, 목록 %d줄", m.Pinned, len(s.list()))
	}
}

// 서버가 전에 적용했다고 답하면 항목마다의 결과가 없다.
func TestLearn_전에_적용됐다는_답은_오류로_읽히지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	s.ask(func(w http.ResponseWriter, _ *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		serve(httptest.NewRecorder())
		serve(w)
		return true
	})
	wantOutcomes(t, c.report(learnedEdit(id, "정리가 고친 글")), memory.LearnTaken)
	s.once("서버의 사실")
	if m, _ := s.there(id); m.Version != 2 {
		t.Errorf("버전 %d", m.Version)
	}
}

func TestLearn_끊긴_동안의_보고는_여기_것만_적용되고_이어지면_한_번_나간다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	theirs, mine := c.said("서버의 사실"), c.ours("여기의 사실")
	c.read()
	s.goAway()
	res := c.report(learnedEdit(theirs, "서버에서 고친 글"), learnedEdit(mine, "여기서 고친 글"), learnedFact("새로 배운 사실"))
	wantOutcomes(t, res, memory.LearnUnsent, "applied", memory.LearnUnsent)
	if len(s.got) != 0 || len(s.list(StateWaiting)) != 1 || !slices.Equal(titles(t, s.d.DB()), []string{"서버의 사실"}) {
		t.Errorf("보낸 것 %v, 기다리는 것 %d", s.got, len(s.list(StateWaiting)))
	}
	if all, err := c.local.List(); err != nil || len(all) != 1 {
		t.Errorf("서버로 갈 것이 여기에 적혔다: %+v %v", all, err)
	}
	var data string
	must(t, c.local.DB().QueryRow(`SELECT data FROM events WHERE kind=?`, memory.EventToolPrefix+"memory_learn_report").Scan(&data))
	if !strings.Contains(data, `"applied":1`) || !strings.Contains(data, `"pending":2`) {
		t.Errorf("사건 %s", data)
	}
	s.drain()
	s.drain()
	s.once("서버의 사실", "새로 배운 사실")
	if m, _ := s.there(theirs); m.Body != "서버에서 고친 글" || len(s.got) != 1 || len(s.learnedLines()) != 1 {
		t.Errorf("서버의 글 %q, 보낸 것 %v", m.Body, s.got)
	}
}

func TestLearn_재료_뒤에_다른_컴퓨터가_바꾼_기억은_덮지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	one, two := c.said("하나"), c.said("둘")
	c.read()
	other := &sending{cloudServer: s.cloudServer, t: t, now: s.now, d: s.device("다른 컴퓨터")}
	var err error
	other.a, _, err = other.d.Account()
	must(t, err)
	must(t, other.sync())
	_, err = other.write(rewriting(one, "남이 고친 글"))
	must(t, err)
	must(t, s.sync()) // 사본이 그것을 받았어도 정리가 읽은 재료에는 없었다
	wantOutcomes(t, c.report(learnedEdit(one, "정리의 글"), learnedEdit(two, "정리의 글")), memory.LearnRejectStale, "applied")
	if m, _ := s.there(one); m.Body != "남이 고친 글" {
		t.Errorf("덮었다: %q", m.Body)
	}
}

// 사본이 없던 때에 시작한 정리는 무엇을 읽었는지 서버에 말할 수 없다.
func TestLearn_읽은_자리를_모르면_있던_기억을_바꾸는_항목을_보내지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.wrap = func(out *mcpserver.Cloud) { out.DB, out.Open = filepath.Join(t.TempDir(), "none.db"), nil }
	c.read()
	c.wrap = nil
	wantOutcomes(t, c.report(learnedEdit(id, "정리의 글"), learnedFact("새로 배운 사실")), memory.LearnRejectStale, "applied")
	if m, _ := s.there(id); m.Version != 1 {
		t.Errorf("바뀌었다: %+v", m)
	}
}

func TestLearn_서버의_기억을_겨눈_교정은_이_컴퓨터에_적힌다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	wantOutcomes(t, c.report(memory.LearnItem{Kind: memory.LearnCorrection, Host: "claude", Session: "talk-0", TargetKind: memory.TargetKindMemory, Target: id,
		Quote: "그건 틀렸다", Note: "틀린 기억"}), "applied")
	if len(s.got) != 0 || len(s.list()) != 0 {
		t.Errorf("서버로 나갔다: %v", s.got)
	}
}

func TestLearn_읽기_전용이면_새_기억만_여기에_남고_서버로_보내지_않는다(t *testing.T) {
	for name, known := range map[string]bool{"이미 안다": true, "보내고 안다": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s)
			id := c.said("서버의 사실")
			c.read()
			must(t, s.accounts.SetAccess(s.user.ID, s.a.Device, server.AccessRead))
			if known {
				must(t, s.sync())
			}
			wantOutcomes(t, c.report(learnedEdit(id, "정리의 글"), learnedFact("새로 배운 사실")), memory.LearnRejectReadOnly, "applied")
			if all, err := c.local.List(); err != nil || len(all) != 1 || all[0].Title != "새로 배운 사실" {
				t.Errorf("여기의 기억 %+v %v", all, err)
			}
			if known && len(s.got) != 0 || len(s.list()) != 0 {
				t.Errorf("보낸 것 %v, 남은 줄 %+v", s.got, s.list())
			}
			s.once("서버의 사실")
		})
	}
}

// 고른 곳을 읽지 못하면 무엇이 서버로 가야 하는지 모른다. 저장 도구와 달리 새 기억은 이 컴퓨터에 둔다.
func TestLearn_서버의_설정을_읽지_못하면_서버로_보내지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	c.wrap = func(out *mcpserver.Cloud) { out.Broken = errors.New("읽지 못한다") }
	wantOutcomes(t, c.report(learnedEdit(id, "정리의 글"), learnedFact("새로 배운 사실")), memory.LearnRejectReadOnly, "applied")
	if len(s.got) != 0 {
		t.Errorf("보낸 것 %v", s.got)
	}
}

// 용량이 차면 도구의 줄은 자리가 날 때까지 남는다. 자리를 만드는 치우기가 그 뒤에 서면 아무것도 나가지 않는다.
func TestLearn_용량이_차_저장이_기다려도_겹치지_않는_정리의_치우기는_나가고_자리를_만든다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	useless := c.said("치울 기억")
	c.read()
	s.goAway()
	for n := range maxStays + 2 { // 한 번에 다 보내 보지 못할 만큼 기다려도
		s.queue(saving(fmt.Sprint("큰 기억 ", n), ""))
	}
	wantOutcomes(t, c.report(memory.LearnItem{Kind: memory.LearnRemove, MemoryID: useless}), memory.LearnUnsent)
	var freed atomic.Bool
	s.ask(func(w http.ResponseWriter, r *http.Request, _ cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		if r.URL.Path == cloudapi.PathLearn {
			freed.Store(true)
			return false
		}
		if freed.Load() {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, noRoom)
		return true
	})
	for range 3 {
		s.drain()
		s.later()
	}
	if m, _ := s.there(useless); m.State != memory.StateRemoved {
		t.Errorf("치우기가 나가지 않았다: %s", m.State)
	}
	if left := s.list(); len(left) != 0 {
		t.Errorf("자리가 났는데 %d줄이 남았다", len(left))
	}
}

// 늘 막히는 도구의 줄 때문에 정리가 멈추지 않는다. 그런 줄이 maxFaults개를 넘어 이번 보내기를 끝낼 때도 같다.
func TestLearn_늘_실패하는_저장이_있어도_겹치지_않는_정리는_나간다(t *testing.T) {
	for name, x := range map[string]struct {
		status, lines int
		body          string
	}{
		"서버 안의 오류 하나":  {500, 1, broken},
		"서버 안의 오류 셋":   {500, 3, broken},
		"앞단이 막는 줄 하나":  {403, 1, "<html>"},
		"앞단이 막는 줄 셋":   {403, 3, "<html>"},
		"알아볼 수 없는 답 셋": {200, 3, "<html>"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s)
			useless := c.said("치울 기억")
			c.read()
			for n := range x.lines {
				s.queue(saving(fmt.Sprint("막히는 사실 ", n), ""))
			}
			s.only("막히는 사실", x.status, x.body)
			s.drain()
			s.goAway()
			wantOutcomes(t, c.report(memory.LearnItem{Kind: memory.LearnRemove, MemoryID: useless}), memory.LearnUnsent)
			s.later()
			did := s.drain()
			if m, _ := s.there(useless); m.State != memory.StateRemoved {
				t.Errorf("정리가 나가지 않았다: %s, %+v", m.State, did)
			}
			if got := s.list(StateWaiting); len(got) != x.lines || s.away() {
				t.Errorf("남은 줄 %d, 끊김 %v", len(got), s.away())
			}
		})
	}
}

func TestLearn_용량이_차_기다리는_고침과_겹치는_정리는_그_뒤에_선다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("고칠 기억")
	c.read()
	s.goAway()
	s.waits(rewriting(id, "사람의 글"))
	wantOutcomes(t, c.report(memory.LearnItem{Kind: memory.LearnRemove, MemoryID: id}), memory.LearnUnsent)
	s.only("사람의 글", 200, noRoom)
	s.drain()
	if m, _ := s.there(id); m.State != memory.StateCurrent || len(s.list(StateWaiting)) != 2 {
		t.Fatalf("정리가 앞질렀다: %s, 남은 줄 %d", m.State, len(s.list(StateWaiting)))
	}
	s.ask(nil)
	s.drain()
	if left := s.list(); len(left) != 0 || len(s.got) < 2 {
		t.Errorf("남은 줄 %+v", left)
	}
}

// 앞의 정리가 도구의 줄 뒤에서 기다리는 동안 같은 기억을 고친 뒤의 정리가 먼저 나가면, 나중에 나간 앞의 글이 뒤의 글을 덮는다.
func TestLearn_기다리는_정리를_같은_기억의_뒤의_정리가_앞지르지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	both, held := c.said("두 번 고칠 기억"), c.said("사람이 고칠 기억")
	c.read()
	s.goAway()
	s.waits(rewriting(held, "사람의 글"))
	c.report(learnedEdit(both, "앞 정리의 글"), memory.LearnItem{Kind: memory.LearnRemove, MemoryID: held})
	c.report(learnedEdit(both, "뒤 정리의 글"))
	s.only("사람의 글", 200, noRoom)
	s.drain()
	s.ask(nil)
	s.drain()
	if m, _ := s.there(both); m.Body != "뒤 정리의 글" || len(s.list()) != 0 {
		t.Errorf("남은 글 %q, 남은 줄 %d", m.Body, len(s.list()))
	}
}

func TestLearn_크기를_넘는_항목만_거절되고_가장_큰_보고도_한_본문에_담긴다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	c.wrap = func(out *mcpserver.Cloud) { out.LearnMax = 2000 }
	c.read()
	big := learnedFact("큰 사실")
	big.Body = strings.Repeat("가", 900)
	wantOutcomes(t, c.report(learnedFact("작은 사실"), big), "applied", memory.LearnRejectTooLarge)
	s.once("작은 사실")

	in := memory.LearnSending{Run: "lr-0123456789ab", Since: memory.Position{Epoch: strings.Repeat("e", 64), Seq: 1 << 62}, Changes: 50, CoreDown: 5}
	one := memory.LearnSendItem{Item: learnedFact(""), Memory: "m-0123456789ab", EvidenceAt: 1 << 62}
	raw, err := json.Marshal(one)
	must(t, err)
	one.Item.Title = strings.Repeat("a", learnMax-len(raw)-len("[],\"title\":\"\""))
	in.Items = []memory.LearnSendItem{one}
	q, err := s.sender().learnLine(s.a, in)
	must(t, err)
	if size, err := bodySize(q); err != nil || size > cloudapi.MaxBody {
		t.Errorf("본문 %d바이트 %v", size, err)
	}
}

// 정리의 줄은 도구의 줄 뒤에 서고, 기다리는 동안 도구의 줄을 막지 않는다.
func TestLearn_정리의_보고가_기다려도_저장은_바로_나간다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	s.goAway()
	c.report(learnedEdit(id, "정리의 글"))
	s.later()
	if out, err := s.write(saving("그사이의 사실", "")); err != nil || out.Unsent != "" {
		t.Fatalf("저장이 기다렸다: %+v %v", out, err)
	}
	if left := s.list(); len(left) != 1 || left[0].Kind != KindLearn || len(s.got) != 1 {
		t.Fatalf("남은 줄 %+v, 보낸 것 %v", left, s.got)
	}
	s.drain()
	s.once("서버의 사실", "그사이의 사실")

	// 기다리던 저장은 정리의 보고보다 먼저 간다
	s.goAway()
	first := s.waits(saving("먼저 기다린 사실", ""))
	s.later()
	w, err := s.d.OpenWaiting()
	must(t, err)
	must(t, w.SetMeta(MetaAway, ""))
	must(t, w.Close())
	wantOutcomes(t, c.report(learnedFact("나중에 배운 사실")), "applied")
	if n := len(s.got); s.got[n-2] != first.ChangeID {
		t.Errorf("보낸 차례 %v", s.got)
	}
	s.once("서버의 사실", "그사이의 사실", "먼저 기다린 사실", "나중에 배운 사실")
}

// 서버가 정리의 보고를 오래 붙들어도 보고는 그 답을 기다리고, 그동안의 저장은 제 한도 안에 답한다.
func TestLearn_정리는_오래_기다리고_그동안의_저장은_기다리지_않는다(t *testing.T) {
	s := newSending(t)
	shortSend(t, 100*time.Millisecond, 200*time.Millisecond)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	arrived, goOn := make(chan bool), make(chan bool)
	letGo := sync.OnceFunc(func() { close(goOn) })
	defer letGo() // 실패해도 서버가 붙들린 채 남지 않게
	s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		if s.list(StateWaiting)[0].Kind == KindLearn {
			close(arrived)
			<-goOn
		}
		serve(w)
		return true
	})
	done := make(chan memory.LearnReportResult, 1)
	go func() { done <- c.report(learnedEdit(id, "정리의 글")) }()
	<-arrived
	began := time.Now()
	if out := s.waits(saving("그사이의 사실", "")); out.Memory.Title != "그사이의 사실" || time.Since(began) > 10*time.Second {
		t.Errorf("%+v, %s", out, time.Since(began))
	}
	c.ours("그사이의 여기 사실") // 같은 도구 서버의 다른 부름과 이 컴퓨터의 저장도 막히지 않는다
	var found map[string]any
	c.call("memory_find", map[string]any{"query": "그사이"}, &found)
	time.Sleep(2 * lineWait)
	select {
	case res := <-done:
		t.Fatalf("답을 기다리지 않았다: %+v", res)
	default:
	}
	letGo()
	wantOutcomes(t, <-done, "applied")
	s.ask(nil)
	s.drain()
	s.once("서버의 사실", "그사이의 사실")
}

// 서버에 닿았을 수 있는 보고를 거두면, 읽기 전용이라고 들은 정리가 새 기억을 이 컴퓨터에 또 적는다.
func TestLearn_닿았을_수_있는_보고는_읽기_전용이_되어도_거두지_않는다(t *testing.T) {
	s := newSending(t)
	x := s.sender()
	w, err := x.open()
	must(t, err)
	defer w.Close()
	q, err := x.learnLine(s.a, memory.LearnSending{Run: "lr-0123456789ab", Items: []memory.LearnSendItem{{Item: learnedFact("새로 배운 사실"), Memory: "m-0123456789ab"}}})
	must(t, err)
	added, err := x.add(w, q)
	must(t, err)
	must(t, w.Trying(added.Line.Seq))
	if gone, err := takeBack(w, added.Line, mcpserver.ErrReadOnly); gone || err != nil || len(s.list(StateWaiting)) != 1 {
		t.Errorf("거뒀다: %v %v, 남은 줄 %d", gone, err, len(s.list(StateWaiting)))
	}
}

// 보내는 잠금은 한 줄을 보내는 동안 쥔다. 그보다 짧게 기다리면 끊기와 완전히 지우기가 정리의 보고 때문에 실패한다.
func TestLearn_끊기와_지우기는_보고_하나보다_오래_기다린다(t *testing.T) {
	if leaveWait <= learnWait || leaveWait <= lineWait || learnCallWait >= learnWait {
		t.Errorf("끊기 %s, 뒤에서 %s, 부른 자리 %s", leaveWait, learnWait, learnCallWait)
	}
}

func TestLearn_끊는_중이면_줄을_만들지_않는다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	var res memory.LearnReportResult
	must(t, s.d.leaving(false, func() error {
		res = c.report(learnedEdit(id, "정리의 글"))
		return nil
	}, func() error { return nil }))
	if got := outcomes(res); !slices.Equal(got, []string{memory.LearnRejectFailed}) || !strings.Contains(res.Items[0].Detail, ErrLeaving.Error()) {
		t.Errorf("결과 %+v", res.Items)
	}
}

// 지울 기억을 다루는 항목은 지우기 전에 나가지 않고, 그 글은 목록에서 없어지며, 나머지 항목은 나간다.
func TestLearn_보고가_기다리는_채_대상을_완전히_지우면_그_항목의_글만_없어진다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	gone, stays := c.said("지울 사실"), c.said("남을 사실")
	c.read()
	s.goAway()
	c.report(learnedEdit(gone, "지울 기억을 고친 글귀"), learnedEdit(stays, "남을 기억을 고친 글"), learnedFact("새로 배운 사실"))
	line := s.list()[0]
	items, err := itemsOf(line)
	must(t, err)
	for _, id := range []string{gone, stays, items[2].Memory, line.Op} {
		if !slices.Contains(line.Touches, id) {
			t.Errorf("줄이 다루는 것 %v에 %q가 없다", line.Touches, id)
		}
	}
	out, err := s.d.Forget(ForgetPlan{Server: []string{gone}}, "", "")
	if err != nil || !slices.Equal(out.Forgotten, []string{gone}) {
		t.Fatalf("%+v %v", out, err)
	}
	if len(s.got) != 0 {
		t.Errorf("지우기 전에 나갔다: %v", s.text)
	}
	if files := filesHolding(t, s.d, "지울 기억을 고친 글귀"); len(files) != 0 {
		t.Errorf("글이 남았다: %v", files)
	}
	s.drain()
	s.once("남을 사실", "새로 배운 사실")
	if m, _ := s.there(stays); m.Body != "남을 기억을 고친 글" || strings.Contains(strings.Join(s.text, ""), gone) {
		t.Errorf("서버의 글 %q, 보낸 것 %v", m.Body, s.text)
	}
}

func TestLearn_나중에_거절된_보고는_거절된_줄로_알린다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	s.goAway()
	c.report(learnedEdit(id, "정리의 글"), learnedFact("새로 배운 사실"))
	s.says(400, "Content-Type: application/json", `{"code":"bad-request","message":"못 받는다"}`)
	if did := s.drain(); did.Refused != 1 {
		t.Fatalf("%+v", did)
	}
	told, err := s.d.Tell(0)
	must(t, err)
	if len(told.Refused) != 1 || told.Refused[0].Action != "learn" || !strings.Contains(told.Refused[0].Why, "못 받는다") {
		t.Errorf("%+v", told)
	}
	if items := told.Refused[0].Items; told.Refused[0].Title != "서버의 사실" || len(items) != 2 || items[0] != (UnsentItem{Kind: "edit", Memory: id, Title: "서버의 사실", Body: "정리의 글"}) ||
		items[1].Kind != "add" || items[1].Title != "새로 배운 사실" || !memory.ValidMemoryID(items[1].Memory) {
		t.Errorf("보이는 항목 %+v", told.Refused[0])
	}
	// 다시 보내면 적용된다
	s.ask(nil)
	if retried, stays, err := s.d.RetryRefused(); err != nil || len(retried) != 1 || len(stays) != 0 {
		t.Errorf("다시 보낼 줄 %+v %+v %v", retried, stays, err)
	}
	s.drain()
	s.once("서버의 사실", "새로 배운 사실")
}

// --keep으로 끊으면 서버에 닿지 못한 항목의 글은 남은 글로 말하고, 이 컴퓨터의 기억으로 들이지 않는다.
func TestLearn_보내지_못한_보고는_keep이_남은_글로_말한다(t *testing.T) {
	for name, refused := range map[string]bool{"기다림": false, "거절됨": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s)
			var ids []string
			for i := range 8 {
				ids = append(ids, c.said(fmt.Sprintf("서버의 사실 %d", i)))
			}
			c.read()
			s.goAway()
			replaces := learnedFact("대신하는 사실")
			replaces.Kind, replaces.MemoryID = memory.LearnSupersede, ids[1]
			wantOutcomes(t, c.report(learnedFact("새로 배운 사실"), replaces, learnedEdit(ids[0], "정리가 고친 글"),
				memory.LearnItem{Kind: memory.LearnRemove, MemoryID: ids[2]}, memory.LearnItem{Kind: memory.LearnMerge, MemoryID: ids[3], Absorb: []string{ids[4]}},
				memory.LearnItem{Kind: memory.LearnLink, MemoryID: ids[5], OtherID: ids[6]}, memory.LearnItem{Kind: memory.LearnTopic, MemoryID: ids[7], Topic: "새 주제"},
				memory.LearnItem{Kind: memory.LearnPin, MemoryID: ids[7]}), slices.Repeat([]string{memory.LearnUnsent}, 8)...)
			if refused {
				s.says(400, "Content-Type: application/json", `{"code":"bad-request","message":"못 받는다"}`)
				s.drain()
			}
			st, kept := s.kept()
			all, err := st.List()
			must(t, err)
			for _, m := range all {
				if !strings.HasPrefix(m.Title, "서버의 사실") || m.Body != m.Title || m.Pinned || m.State != memory.StateCurrent {
					t.Errorf("정리의 것을 들였다: %+v", m)
				}
			}
			told := map[string]string{} // 기억의 제목 → 바라던 것
			bodies := map[string]string{}
			for _, l := range kept.Left {
				if l.Action != "learn" || (l.Why != "") != refused {
					t.Errorf("%+v", l)
				}
				bodies[l.Title] = l.Body
				for _, w := range l.Wants {
					told[l.Title] += w.What + " "
				}
			}
			for title, want := range map[string]string{"새로 배운 사실": "title", "대신하는 사실": "title", "서버의 사실 1": "replacedBy", "서버의 사실 2": "state",
				"서버의 사실 4": "replacedBy", "서버의 사실 5": "link", "서버의 사실 7": "pin topic"} {
				if !strings.Contains(told[title], want) {
					t.Errorf("%s: 바라던 것 %q에 %q가 없다", title, told[title], want)
				}
			}
			if bodies["새로 배운 사실"] != "새로 배운 사실의 본문" || bodies["대신하는 사실"] != "대신하는 사실의 본문" || bodies["서버의 사실 0"] != "정리가 고친 글" {
				t.Errorf("남은 글 %q", bodies)
			}
			if len(kept.Left) != 8 {
				t.Errorf("남은 것 %d개: %+v", len(kept.Left), kept.Left)
			}
		})
	}
}

func TestLearn_적용된_보고는_keep이_남은_글로_말하지_않는다(t *testing.T) {
	for name, heard := range map[string]bool{"답을 들음": true, "답을 잃음": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s)
			id := c.said("서버의 사실")
			c.read()
			if !heard {
				s.lose()
			}
			c.report(learnedEdit(id, "정리가 고친 글"), learnedFact("새로 배운 사실"))
			s.ask(nil)
			must(t, s.sync())
			s.theirs(func(st *memory.Store) error { // 그 뒤에 남이 고친 것은 잃은 글이 아니다
				body := "남이 고친 글"
				_, err := st.Update(memory.UpdateInput{ID: id, Body: &body, Action: "edit", Who: memory.Who{Actor: memory.ActorAI}})
				return err
			})
			must(t, s.sync())
			if _, kept := s.kept(); len(kept.Left) != 0 || len(kept.Kept) != 2 {
				t.Errorf("%+v", kept)
			}
		})
	}
}

// 보냈지만 사본에 아직 없는 보고는 미리 본 파일에도 없으므로 남은 글로 말한다.
func TestLearn_보낸_보고가_사본에_없으면_keep이_말한다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	c.read()
	s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) { out.Changes = nil })
	s.goAway()
	c.report(learnedFact("새로 배운 사실"))
	s.drain()
	if left := s.list(); len(left) != 1 || left[0].State != StateSent {
		t.Fatalf("%+v", left)
	}
	if _, kept := s.kept(); len(kept.Left) != 1 || kept.Left[0].Body != "새로 배운 사실의 본문" {
		t.Errorf("%+v", kept)
	}
}

// 정리 에이전트가 읽은 대화가 시키는 대로 어느 칸에든 적어도, 이 컴퓨터를 떠나는 본문과 서버의 기억에 남지 않는다.
func TestLearn_세션과_표시의_칸에_적은_글은_본문과_서버의_출처에_없다(t *testing.T) {
	s := newSending(t)
	c := cleanerOf(s)
	one, two := c.said("하나"), c.said("둘")
	c.read()
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	bad := talkFolder + "/" + talkText + " " + secret
	edit, add := learnedEdit(one, "고친 글"), learnedFact("새로 배운 사실")
	edit.Session, add.Host = bad, bad
	wantOutcomes(t, c.report(edit, add, memory.LearnItem{Kind: memory.LearnResolve, MemoryID: two, Split: bad, Keep: true}, learnedEdit(two, "고친 글")),
		"applied", memory.LearnRejectInvalid, memory.LearnRejectNotLive, "applied")
	for _, no := range []string{talkText, talkFolder, secret} {
		if strings.Contains(strings.Join(s.text, ""), no) {
			t.Errorf("본문에 %q가 있다", no)
		}
	}
	refs := func(id string) (out []string) {
		m, _ := s.there(id)
		for _, src := range m.Sources {
			if src.Kind == memory.SourceSession {
				out = append(out, src.Ref)
			}
		}
		return out
	}
	if got := refs(one); len(got) != 0 {
		t.Errorf("재료에 없던 세션이 출처에 남았다: %q", got)
	}
	if got := refs(two); !slices.Equal(got, []string{"claude:talk-0"}) {
		t.Errorf("재료에 준 세션의 출처 %q", got)
	}
}

// 보고한 뒤에 이 컴퓨터가 고친 것이 먼저 나가도, 보고의 글은 보고한 때의 것이다.
func TestLearn_보고_뒤에_한_고침이_먼저_나가도_남의_나중_글을_밀어내지_않는다(t *testing.T) {
	for name, withA := range map[string]bool{"나만": false, "가와 나": true} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			c := cleanerOf(s)
			a, b := c.said("가"), c.said("나")
			other := &sending{cloudServer: s.cloudServer, t: t, now: s.now, d: s.device("다른 컴퓨터")}
			var err error
			other.a, _, err = other.d.Account()
			must(t, err)
			must(t, other.sync())
			// 차례는 실제로 흐른 시간이 아니라 서버와 컴퓨터들이 함께 보는 시계로 정한다. 보낸 때와 받은 때가 같아, 서버가 셈하는
			// 쓴 때가 곧 쓴 때다.
			var clock atomic.Int64
			clock.Store(time.Now().UnixMilli())
			now := func() time.Time { return time.UnixMilli(clock.Load()) }
			s.accounts.Now = now
			hooked := newSender
			t.Cleanup(func() { newSender = hooked })
			newSender = func(d Dir) sender {
				out := hooked(d)
				out.now = now
				return out
			}
			tick := func(x *sending) { clock.Add(1000); x.now = now() }
			tick(s)
			c.read()
			tick(s)
			s.goAway()
			items := []memory.LearnItem{learnedEdit(b, "정리가 쓴 나의 글")}
			if withA {
				items = append(items, learnedEdit(a, "정리가 쓴 가의 글"))
			}
			c.report(items...)
			tick(other)
			other.goAway()
			other.waits(rewriting(b, "다른 컴퓨터에서 나중에 고친 나의 글"))
			tick(s)
			s.goAway()
			s.waits(rewriting(a, "이 컴퓨터에서 고친 가의 글"))
			tick(s)
			s.drain()
			tick(other)
			other.drain()
			if m, _ := s.there(b); m.Body != "다른 컴퓨터에서 나중에 고친 나의 글" {
				t.Errorf("나의 글 %q", m.Body)
			}
			if m, _ := s.there(a); m.Body != "이 컴퓨터에서 고친 가의 글" {
				t.Errorf("가의 글 %q", m.Body)
			}
		})
	}
}

// 도구의 기다림이 끝나는 바로 그때 뒤에서 보내던 프로세스가 그 줄을 거절한다.
func TestLearn_기다림이_끝날_때_뒤에서_거절된_보고는_목록에_남지_않는다(t *testing.T) {
	was := learnCallWait
	t.Cleanup(func() { learnCallWait = was })
	for name, x := range map[string]struct {
		stuck bool // 그 줄을 목록에서 뺄 수 없다
		want  string
		lines int
	}{"거둠": {false, memory.LearnRejectFailed, 0}, "거두지 못함": {true, memory.LearnUnsent, 1}} {
		t.Run(name, func(t *testing.T) {
			learnCallWait = 100 * time.Millisecond
			s := newSending(t)
			c := cleanerOf(s)
			id := c.said("서버의 사실")
			c.read()
			hooked := newSender
			newSender = func(d Dir) sender {
				out := hooked(d)
				out.pause = func(at stop) {
					if at != stopGaveUp {
						return
					}
					w, err := d.OpenWaiting()
					must(t, err)
					defer w.Close()
					for _, q := range s.list(StateWaiting) {
						_, err := w.Refuse(q.Seq, "못 받는다")
						must(t, err)
					}
					if x.stuck {
						_, err := w.db.Exec(`CREATE TRIGGER stuck BEFORE DELETE ON writes BEGIN SELECT RAISE(ABORT, '지울 수 없다'); END`)
						must(t, err)
					}
				}
				return out
			}
			t.Cleanup(func() { newSender = hooked })
			var res memory.LearnReportResult
			held, err := s.d.sending(0, func() error { res = c.report(learnedEdit(id, "정리의 글")); return nil }) // 다른 프로세스가 보내는 중이다
			if !held || err != nil {
				t.Fatal(held, err)
			}
			wantOutcomes(t, res, x.want)
			if !x.stuck && !strings.Contains(res.Items[0].Detail, "못 받는다") {
				t.Errorf("까닭 %q", res.Items[0].Detail)
			}
			if got := s.list(); len(got) != x.lines {
				t.Errorf("남은 줄 %+v", got)
			}
			if x.stuck {
				return
			}
			if got := s.notices(); len(got) != 0 {
				t.Errorf("알림이 남았다: %+v", got)
			}
			// 사람이 거절된 것을 다시 보내게 해도 두 번 적용될 줄이 없다
			if retried, stays, err := s.d.RetryRefused(); err != nil || len(retried)+len(stays) != 0 {
				t.Errorf("다시 보낼 줄 %+v %+v %v", retried, stays, err)
			}
			newSender, learnCallWait = hooked, was
			wantOutcomes(t, c.report(learnedEdit(id, "정리의 글")), "applied")
			if m, _ := s.there(id); m.Version != 2 || len(s.learnedLines()) != 1 {
				t.Errorf("버전 %d, 원장 %d줄", m.Version, len(s.learnedLines()))
			}
		})
	}
}

// 기다림이 끝나는 바로 그때 뒤에서 보내던 프로세스가 답을 받았으면 그 답이 보고의 결과다.
func TestLearn_기다림이_끝날_때_뒤에서_적용된_보고는_그_결과를_답한다(t *testing.T) {
	s := newSending(t)
	was := learnCallWait
	learnCallWait = 100 * time.Millisecond
	t.Cleanup(func() { learnCallWait = was })
	c := cleanerOf(s)
	id := c.said("서버의 사실")
	c.read()
	s.changing(func(_ cloudapi.WriteIn, out *cloudapi.WriteOut) { out.Changes = nil }) // 사본이 닿기 전이라 줄과 답이 남는다
	hooked := newSender
	newSender = func(d Dir) sender {
		out := hooked(d)
		out.pause = func(at stop) {
			if at == stopGaveUp {
				x := hooked(d)
				w, err := x.open()
				must(t, err)
				defer w.Close()
				did, err := x.drain(t.Context(), w, s.a.Device, nil)
				if err != nil || did.Sent != 1 {
					t.Errorf("%+v %v", did, err)
				}
			}
		}
		return out
	}
	t.Cleanup(func() { newSender = hooked })
	var res memory.LearnReportResult
	_, err := s.d.sending(0, func() error { res = c.report(learnedEdit(id, "정리의 글")); return nil })
	must(t, err)
	wantOutcomes(t, res, "applied")
	if len(res.Items[0].LedgerIDs) != 1 {
		t.Errorf("결과 %+v", res.Items)
	}
}
