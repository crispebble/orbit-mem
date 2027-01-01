package memory

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// 배우는 정리의 재료(계획 T6, D5c). DB에서 오는 것(세션에 넣은 기억, 세션이 저장한 기억, 중복 후보, 주제 없는 기억)은 여기서
// 읽고, 대화 기록에서 오는 것(사용자 말과 그 앞뒤의 답·도구 호출 요지)은 호출하는 쪽이 넘긴 SessionDigest로 받는다. 이
// 패키지는 대화 기록을 읽지 않고 그 꼴도 모른다. 재료는 응답으로만 나가고 DB에는 쓰지 않는다(발화 원문을 남기지 않는다). DB에는
// 세션마다 어디까지 주었는지만 적는다(learn_reads.go).
//
// 재료는 쪽으로 나눠 준다. 읽지 않은 말이 오래된 세션부터 차례로 싣고, 다음 세션이 들어가지 않으면 거기서 쪽을 끝낸다. 사람의
// 말이 없는 세션과 기록을 읽을 수 없는 세션은 말이 있는 세션을 모두 실은 뒤 남은 자리에만 싣고, 그것 때문에 쪽을 늘리지 않는다.

// LearnMaterialMaxRunes is the most characters one page of the material has as JSON.
//
// The host saves a tool response longer than about 50,000 characters to a file and replaces the result with a
// notice, and the cleanup agent has no tool that opens a file, so it would never read the material. Measured
// on the host: a response of 49,197 characters came through and one of 55,090 did not (characters, not bytes
// or tokens, are the edge). The response is this material plus the JSON around it, and the handler holds the
// whole response to 45,000 characters, so the limit sits well under the edge.
const LearnMaterialMaxRunes = 40000

const (
	// learnTitleRunes is how much of a title the material carries.
	learnTitleRunes = 120
	// learnDigestRunes is the most characters the turns of one session take in a run, as JSON; the words that do not
	// fit are the next run's.
	learnDigestRunes = 8000
	// learnInjectedLimit is how many of the memories put into a session the material names, the most recent ones.
	learnInjectedLimit = 20
	// learnSavedLimit is how many of the memories a session saved the material names, the most recent ones: with it no
	// single session outgrows a page.
	learnSavedLimit = 200
)

// Marks at the start of a digest's turn: who it is from.
const (
	LearnTurnUser      = "U: " // 사람의 말
	LearnTurnAssistant = "A: " // 어시스턴트 답의 글
	LearnTurnTool      = "T: " // 도구 호출 요지
)

// LearnWindow is the part of a session a digest is asked for. Times are Unix ms.
type LearnWindow struct {
	After    int64 // 이 시각까지의 말은 이미 읽었다(0: 처음부터)
	Until    int64 // 이 시각까지의 말만(0: 끝까지)
	MaxRunes int   // Turns의 JSON 글자 수 상한(0: 없음)
}

// LearnDigest is what a host's transcript says of one session in a window: the user's words and what stands around
// them, in the order they were said.
type LearnDigest struct {
	// Turns are the lines, each starting with a mark (LearnTurnUser, LearnTurnAssistant, LearnTurnTool).
	Turns []string `json:"turns"`
	// Through is up to when the window's user words were given: its Until, or the time of the last word given when
	// the rest did not fit. Every word up to it is in Turns, and none after it.
	Through int64 `json:"-"`
	// Left says that the window has user words after Through.
	Left bool `json:"-"`
	// Rest is how many requests the session has after Through, those after the window among them.
	Rest int `json:"-"`
	// Readable says whether there was a record to read, and Spoke whether a person's words are anywhere in it.
	Readable bool `json:"-"`
	Spoke    bool `json:"-"`
}

// hasWords says whether the digest holds a word of the user.
func (d LearnDigest) hasWords() bool {
	return slices.ContainsFunc(d.Turns, func(t string) bool { return strings.HasPrefix(t, LearnTurnUser) })
}

// SessionDigest gives the digest of one host session in w. The same window must give the same digest however much the
// session went on after w.Until. On an error the session is left as unread and the rest of the material stays.
type SessionDigest func(host, session string, w LearnWindow) (LearnDigest, error)

// LearnOptions are what the caller decides for LearnMaterial and LearnReport. The functions read the host's
// record of a session; a nil one stands for records that cannot be read.
type LearnOptions struct {
	// Digest reads a session's transcript digest. nil leaves every digest out.
	Digest SessionDigest
	// Said says whether the user said quote (white space folded) in the session, whenever that was. nil: nothing was.
	Said func(host, session, quote string) (bool, error)
	// ChangedAt is when the session's record last changed (Unix ms, 0 when there is none). nil: 0 for every one.
	ChangedAt func(host, session string) (int64, error)
	// SpokeAt is when the user or the assistant last said something in the session up to until (Unix ms, 0 when that is not
	// known). LearnReport holds the texts an item changes against it (LearnApply.Evidence). nil: 0 for every one.
	SpokeAt func(host, session string, until int64) (int64, error)
	// The next five are for a computer that is connected to a server, whose memories it reads in a copy; all nil says that this
	// DB is all there is. SpaceAt is where the copy is, on the server's numbers. LearnMaterial asks it before it reads anything.
	SpaceAt func() (Position, error)
	// InSpace says whether the copy has memory id. LearnReport asks only for one this DB does not have.
	InSpace func(id string) bool
	// Takes says whether a new memory of scope goes to the server; an item that moves a memory of the server to a folder names the
	// folder there only when it does. nil: none does.
	Takes func(scope string) bool
	// Send gives the server the items of a report that are its to apply. It is called once in a LearnReport, after the items of
	// this DB, and may take long. An error says that the items were not sent and will not be: they are then rejected. nil: the
	// server cannot be written to (LearnRejectReadOnly).
	Send func(LearnSending) (LearnSent, error)
	// SendMax is how many bytes the items of a LearnSending may have as JSON (0: no limit). The ones that do not fit are
	// rejected (LearnRejectTooLarge).
	SendMax int
	// The next four are for the material, and for LearnEarly, on the same computer. Space is the copy of the server's
	// memories as this computer reads it, the one SpaceAt tells the place of: the material then also has its memories, and
	// the marks of split texts of both. nil: this DB is all there is, and the material has no mark.
	Space *Store
	// SpaceReadOnly says that the memories of Space cannot be changed: they are not in the material, but for the ones a
	// session saved.
	SpaceReadOnly bool
	// Early are the ids of the marks of split texts that bring the next cleanup forward. They come first in the material.
	Early []string
	// Settled is called once the first page is recorded, with the ids of Early that bring no cleanup forward any more:
	// the page gave them, or no page will.
	Settled func(ids []string)
	// SkipAgent is the agent kind of the cleanup agent itself: an injection event whose data has this agentType
	// is not an injection into the session (the cleanup's own reading). "" skips nothing. The host hooks must
	// record agentType in the injection events for this to take effect.
	SkipAgent string
	// Page is the page of the material LearnMaterial gives, from 1 (0 is 1).
	Page int
	// Pages is how many pages one run gives (MinLearnPages to MaxLearnPages; 0 is DefaultLearnPages).
	Pages int
	// MaxRunes is the most characters the material's JSON has (0 or more than LearnMaterialMaxRunes is
	// LearnMaterialMaxRunes): what the response around it leaves.
	MaxRunes int
}

// LearnBrief is a memory as the material names it.
type LearnBrief struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	AppliesTo string `json:"appliesTo"`
	far       bool   // 서버 사본의 기억이다
}

func briefOf(m Memory) LearnBrief {
	return LearnBrief{ID: m.ID, Kind: m.Kind, Title: ClipRunes(m.Title, learnTitleRunes), AppliesTo: m.AppliesTo}
}

// LearnDuplicate is a pair of current memories of one scope that may say the same thing. Score is the cosine of their
// word vectors (learn_pairs.go), learnPairMin to 1: a low one is often two memories that only belong together.
type LearnDuplicate struct {
	A     LearnBrief `json:"a"`
	B     LearnBrief `json:"b"`
	Score float64    `json:"score"`
	far   bool       // 서버 사본의 기억이다
}

// LearnSession is one target session.
type LearnSession struct {
	Host      string       `json:"host"`
	Session   string       `json:"session"`
	StartedAt int64        `json:"startedAt"`
	Injected  []string     `json:"injected,omitempty"` // 그 세션(과 그 서브에이전트)에 넣은 기억 id, 최근 learnInjectedLimit개
	Saved     []string     `json:"saved,omitempty"`    // 그 세션이 저장한 기억 id
	Digest    *LearnDigest `json:"digest,omitempty"`
}

// LearnSplit is an open mark of split texts of memory MemoryID as the material has it: the text the memory has Now, the one
// that Lost to it, and Base, the last text both had (empty when they had none). The names of Split and MemoryID are those
// of the item that resolves it (LearnResolve). LostLater says that Lost lost to another memory though it was written later
// than Now: where the two differ, a merge takes what Lost brought beside Base.
type LearnSplit struct {
	Split    string    `json:"split"`
	MemoryID string    `json:"memoryId"`
	Base     OtherText `json:"base,omitzero"`
	Now      OtherText `json:"now"`
	Lost     OtherText `json:"lost"`

	LostLater bool `json:"lostLater,omitempty"`
}

// LearnMaterial is one page of what the cleanup agent works from.
type LearnMaterial struct {
	RunID string `json:"runId"`
	// Page is the page this is, from 1, and More says that the next page has more sessions.
	Page int  `json:"page"`
	More bool `json:"more"`
	// Since is the run's horizon: a session last active before it is not in the material (learnHorizon).
	Since int64 `json:"since"`
	// Splits come on page 1 only, three at most, those of LearnOptions.Early first.
	Splits   []LearnSplit   `json:"splits,omitempty"`
	Sessions []LearnSession `json:"sessions"` // 읽지 않은 말이 오래된 것부터, 말이 없는 세션은 그 뒤
	// Duplicates and Topicless come on page 1 only.
	Duplicates []LearnDuplicate `json:"duplicates,omitempty"`
	Topicless  []LearnBrief     `json:"topicless,omitempty"`
	// DigestErrors is how many sessions of the page have no digest because their record failed to be read. They are not
	// counted as read.
	DigestErrors int `json:"digestErrors,omitempty"`
	// Runes is the characters of this material's JSON, this field's own value included (at most LearnMaterialMaxRunes).
	Runes int `json:"runes"`
}

// learnDraft is a page being filled, kept within limit characters of JSON.
type learnDraft struct {
	m     LearnMaterial
	limit int
}

// size is the most characters the page can end up with as it stands: the fields not settled yet count at their longest.
func (d *learnDraft) size() int {
	m := d.m
	m.Runes, m.DigestErrors, m.More = d.limit, 99999, false
	b, _ := json.Marshal(m)
	return utf8.RuneCount(b)
}

// add puts ss at the end of the page when it fits, and says whether it did.
func (d *learnDraft) add(ss LearnSession) bool {
	d.m.Sessions = append(d.m.Sessions, ss)
	if d.size() <= d.limit {
		return true
	}
	d.m.Sessions = d.m.Sessions[:len(d.m.Sessions)-1]
	return false
}

// trimLists leaves out the tail of the topicless list, then of the duplicate pairs, until the page has at most limit
// characters or the lists are empty.
func (d *learnDraft) trimLists(limit int) {
	for d.size() > limit {
		switch {
		case len(d.m.Topicless) > 0:
			d.m.Topicless = d.m.Topicless[:len(d.m.Topicless)-1]
		case len(d.m.Duplicates) > 0:
			d.m.Duplicates = d.m.Duplicates[:len(d.m.Duplicates)-1]
		default:
			return
		}
	}
}

// done is the page with Runes filled in.
func (d *learnDraft) done() LearnMaterial {
	// 자기 길이를 담는 칸이라 자릿수가 줄면 길이도 준다: 같아질 때까지 다시 잰다(값은 줄기만 해서 몇 번 안에 멈춘다).
	d.m.Runes = d.limit
	for range 8 {
		b, _ := json.Marshal(d.m)
		n := utf8.RuneCount(b)
		if n == d.m.Runes {
			break
		}
		d.m.Runes = n
	}
	return d.m
}

func (o LearnOptions) maxRunes() int {
	if o.MaxRunes <= 0 {
		return LearnMaterialMaxRunes
	}
	return min(o.MaxRunes, LearnMaterialMaxRunes)
}

func (o LearnOptions) pages() int {
	if o.Pages == 0 {
		return DefaultLearnPages
	}
	return min(max(o.Pages, MinLearnPages), MaxLearnPages)
}

// digest asks for what the user said in r after what was confirmed and up to until. What r copied from the session it
// carries on from is left out only while that session has a record to give it from.
func (o LearnOptions) digest(r learnRead, until int64) (LearnDigest, error) {
	if o.Digest == nil {
		return LearnDigest{}, nil
	}
	after := r.readAt
	if r.parent != "" && o.ChangedAt != nil {
		at, err := o.ChangedAt(r.host, r.parent)
		if err != nil {
			return LearnDigest{}, err
		}
		if at > 0 {
			after = max(after, r.ownAfter)
		}
	}
	// 한 세션이 쪽의 4분의 1을 넘지 않는다: 목록이 절반을 써도 첫 세션은 늘 들어간다.
	return o.Digest(r.host, r.session, LearnWindow{After: after, Until: until, MaxRunes: min(learnDigestRunes, o.maxRunes()/4)})
}

// LearnMaterial gives page o.Page of the material of ticket's run: human sessions of the run's host with words the user
// said after what an earlier run read and up to the ticket's cutoff, those with the oldest unread words first, each with
// the memories injected into it and saved in it and its digest (o.Digest); then, in the room left once every such
// session was given, the sessions without a person's words or a readable record. Page 1 also has the duplicate candidates
// and the memories without a topic.
//
// The first call moves the run to the material state, its deadline to LearnRunTTL after the ticket was taken, and the
// run of misses to 0. A page given before is given again with the same sessions, words and lists (less the memories no
// longer current), however much they went on since; only the words copied from a session that was behind the horizon
// are left out when that session was used again in between, and the next run gives them from there. The page after the
// last one given is new; any other page, or one past o.Pages, is empty and has no More. What a page gave is recorded as
// this run's (learn_reads) and becomes read when LearnDone finishes the run. Only a live ticket gets material
// (ErrLearnTicket, ErrLearnExpired, ErrLearnFinished). It writes no part of the material.
func (s *Store) LearnMaterial(ticket string, o LearnOptions) (LearnMaterial, error) {
	var run learnRun
	if err := s.withLiveRun(ticket, func(tx *sql.Tx, r learnRun, now int64) error {
		run = r
		if r.state != LearnStateOpen {
			return nil
		}
		if _, err := tx.Exec(`UPDATE learn_runs SET state=?, material_at=?, expires_at=? WHERE id=? AND state=?`,
			LearnStateMaterial, now, r.createdAt+LearnRunTTL.Milliseconds(), r.id, LearnStateOpen); err != nil {
			return err
		}
		return resetLearnMissesTx(tx)
	}); err != nil {
		return LearnMaterial{}, err
	}
	page := max(o.Page, 1)
	counts := learnCounts(run.counts)
	if page > counts[LearnCountPages] {
		if page > counts[LearnCountPages]+1 || page > o.pages() || page > 1 && counts[learnCountMore] == 0 {
			d := learnDraft{m: LearnMaterial{RunID: run.id, Page: page, Since: run.sinceAt, Sessions: []LearnSession{}}, limit: o.maxRunes()}
			return d.done(), nil
		}
		m, recorded, err := s.newLearnPage(ticket, run, page, o)
		if err != nil || recorded {
			return m, err
		}
		// 같은 쪽을 함께 만든 다른 호출이 먼저 적었다: 만든 것을 버리고 적힌 것을 준다.
		if run, err = learnRunByTicket(s.db, ticket); err != nil {
			return LearnMaterial{}, err
		}
	}
	return s.repeatLearnPage(ticket, run, page, o)
}

// withLiveRun runs fn in a write transaction with ticket's run when it is live, and commits.
func (s *Store) withLiveRun(ticket string, fn func(tx *sql.Tx, r learnRun, now int64) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.nowMs()
	r, err := liveRunTx(tx, ticket, now)
	if err != nil {
		if errors.Is(err, ErrLearnExpired) {
			_ = tx.Commit() // 만료로 옮긴 것은 남긴다
		}
		return err
	}
	if err := fn(tx, r, now); err != nil {
		return err
	}
	return tx.Commit()
}

// newLearnPage makes a page not given before and records it. It says false when another call recorded the page first;
// what it made is then not given to anyone.
func (s *Store) newLearnPage(ticket string, run learnRun, page int, o LearnOptions) (LearnMaterial, bool, error) {
	horizon := run.sinceAt // 1쪽이 정한 하한
	listsFailed := false
	var from learnPlaces
	if page == 1 {
		// 재료를 읽기 전의 자리다. 읽는 사이에 바뀐 기억은 재료에 실렸는지 알 수 없어, 재료 뒤에 바뀐 것으로 본다.
		at, err := s.Clock()
		if err != nil {
			return LearnMaterial{}, false, err
		}
		from.Local = Position{Epoch: at.Epoch, Seq: at.Seq}
		if o.SpaceAt != nil { // 읽지 못하면 비워 둔다: 서버의 기억을 고치지 못할 뿐이고 정리는 이어진다
			from.Space, _ = o.SpaceAt()
		}
		if horizon, err = learnHorizon(s.db, run.createdAt, run.host); err != nil {
			return LearnMaterial{}, false, err
		}
	}
	all, err := s.learnReadsOf(s.db, run, horizon)
	if err != nil {
		return LearnMaterial{}, false, err
	}
	d := learnDraft{m: LearnMaterial{RunID: run.id, Page: page, Since: horizon, Sessions: []LearnSession{}}, limit: o.maxRunes()}
	var candidates []splitCandidate
	var tooLarge []string
	var unread error // 갈라짐 표시를 다 읽지 못했다: 무엇이 끝났는지 모른다
	space := o.Space
	if o.SpaceReadOnly {
		space = nil
	}
	if page == 1 {
		candidates, unread = s.learnSplitCandidates(o, false)
		listsFailed = unread != nil
		tooLarge = d.addSplits(candidates)
		var failed bool
		d.m.Duplicates, d.m.Topicless, failed = s.learnLists(space)
		listsFailed = listsFailed || failed
		d.trimLists(d.limit / 2)
	}
	var todo []learnRead
	for _, r := range all {
		if r.runID == run.id {
			continue // 앞 쪽이 다루었다. 다 싣지 못한 세션의 나머지도 다음 표의 것이다
		}
		if may, err := r.mayHaveWords(o); err != nil {
			return LearnMaterial{}, false, err
		} else if may {
			todo = append(todo, r)
		}
	}
	type wordless struct {
		read   learnRead
		digest *LearnDigest
	}
	var given []learnRead
	var rest []wordless
	waiting, more := 0, false
	for i, r := range todo {
		dg, err := o.digest(r, run.cutoffAt)
		r.runID, r.page = run.id, page
		r.givenAt, r.givenPrompts = run.cutoffAt, max(r.prompts, r.requests-dg.Rest)
		if err == nil && dg.hasWords() {
			if dg.Left {
				r.givenAt = dg.Through
			}
			ss, err := s.learnSession(run, r, &dg, o)
			if err != nil {
				return LearnMaterial{}, false, err
			}
			if !d.add(ss) {
				waiting, more = len(todo)-i, true
				break
			}
			given = append(given, r)
			continue
		}
		switch {
		case err != nil: // 읽다가 실패했다: 읽은 것으로 적지 않는다
			r.givenAt, r.givenPrompts = r.readAt, r.prompts
			rest = append(rest, wordless{read: r})
		case !dg.Readable && r.requests > r.prompts: // 읽을 기록이 없다: 요청 수만 적어 다시 세지 않는다
			r.givenAt, r.givenPrompts = r.readAt, r.requests
			rest = append(rest, wordless{read: r})
		case !dg.Readable: // 기록이 없어졌고 새 요청도 없다
		case dg.Spoke: // 새로 한 말이 없다
			r.page = 0
			given = append(given, r)
		default:
			rest = append(rest, wordless{r, &dg})
		}
	}
	if more {
		waiting += len(rest) // 말이 있는 세션이 남아 있는 동안에는 싣지도 적지도 않는다
	} else {
		for _, w := range rest {
			ss, err := s.learnSession(run, w.read, w.digest, o)
			if err != nil {
				return LearnMaterial{}, false, err
			}
			if !d.add(ss) {
				if w.read.unrecorded() {
					waiting++
					continue
				}
				w.read.page = 0
			} else if w.read.unrecorded() {
				d.m.DigestErrors++
			}
			given = append(given, w.read)
		}
	}
	d.m.More = more && page < o.pages()
	recorded := false
	err = s.withLiveRun(ticket, func(tx *sql.Tx, r learnRun, now int64) (err error) {
		recorded, err = recordLearnPageTx(tx, r, page, horizon, given, waiting, more)
		if err != nil || !recorded || page != 1 {
			return err
		}
		places, err := json.Marshal(from)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+learnCountAt+`', json(?)) WHERE id=?`, string(places), r.id); err != nil {
			return err
		}
		return recordLearnShownTx(tx, r.id, d.m, space, listsFailed, now)
	})
	if err == nil && recorded && page == 1 && o.Settled != nil && unread == nil {
		if ids := s.splitsSettled(o, d.m.Splits, candidates, tooLarge); len(ids) > 0 {
			o.Settled(ids)
		}
	}
	return d.done(), recorded && err == nil, err
}

// repeatLearnPage gives a page that was given before, from what was recorded of it. A session whose words can no longer
// be read, or no longer fit, has what was recorded of it taken back: the next run gives them.
func (s *Store) repeatLearnPage(ticket string, run learnRun, page int, o LearnOptions) (LearnMaterial, error) {
	all, err := s.learnReadsOf(s.db, run, run.sinceAt)
	if err != nil {
		return LearnMaterial{}, err
	}
	d := learnDraft{m: LearnMaterial{RunID: run.id, Page: page, Since: run.sinceAt, Sessions: []LearnSession{}}, limit: o.maxRunes()}
	if page == 1 {
		shown, err := s.learnListsShown(run.id, o)
		if err != nil {
			return LearnMaterial{}, err
		}
		d.m.Splits, d.m.Duplicates, d.m.Topicless = shown.Splits, shown.Duplicates, shown.Topicless
		d.trimLists(d.limit / 2)
		for len(d.m.Splits) > 0 && d.size() > d.limit { // 그새 지금 글이 늘었다
			d.m.Splits = d.m.Splits[:len(d.m.Splits)-1]
		}
	}
	var lost, places []learnRead
	var worded, rest []LearnSession
	var restOf []learnRead
	for _, r := range all {
		if r.runID != run.id || r.page != page {
			continue
		}
		var dg *LearnDigest
		if r.unrecorded() {
			d.m.DigestErrors++
		} else if r.givenAt > r.readAt {
			got, err := o.digest(r, r.givenAt)
			if err != nil {
				d.m.DigestErrors++
			}
			// 준 데까지를 다 싣지 못했다(Left): 그 사이 앞 세션의 기록이 없어져 베껴진 말이 창에 더 들어왔다.
			if err != nil || !got.Readable || got.Left {
				lost = append(lost, r)
			} else {
				dg = &got
			}
		}
		ss, err := s.learnSession(run, r, dg, o)
		if err != nil {
			return LearnMaterial{}, err
		}
		if dg != nil && dg.hasWords() {
			worded, places = append(worded, ss), append(places, r)
		} else {
			rest, restOf = append(rest, ss), append(restOf, r)
		}
	}
	d.m.Sessions, places = append(append(d.m.Sessions, worded...), rest...), append(places, restOf...)
	d.trimLists(d.limit)
	for d.size() > d.limit && len(places) > 0 { // 그 사이 달라진 것이 있어도 응답에 없는 것을 준 것으로 두지 않는다
		last := len(places) - 1
		lost = append(lost, places[last])
		d.m.Sessions, places = d.m.Sessions[:last], places[:last]
	}
	if len(lost) > 0 {
		if err := s.withLiveRun(ticket, func(tx *sql.Tx, r learnRun, _ int64) error { return ungiveLearnTx(tx, r, lost) }); err != nil {
			return LearnMaterial{}, err
		}
	}
	counts := learnCounts(run.counts)
	d.m.More = page < counts[LearnCountPages] || counts[learnCountMore] > 0 && page < o.pages()
	return d.done(), nil
}

// learnSession is r as the material has it. What the DB says of it is as of when the ticket was taken, so a page asked
// twice says the same.
func (s *Store) learnSession(run learnRun, r learnRead, dg *LearnDigest, o LearnOptions) (LearnSession, error) {
	ss := LearnSession{Host: r.host, Session: r.session, StartedAt: r.startedAt}
	if dg != nil && len(dg.Turns) > 0 {
		ss.Digest = dg
	}
	var err error
	if ss.Injected, err = learnInjected(s.db, r.host, r.session, o.SkipAgent, run.createdAt); err != nil {
		return ss, err
	}
	if ss.Saved, err = s.learnSavedBoth(o.Space, r.session, run.createdAt); err != nil {
		return ss, err
	}
	ss.Injected = lastOf(ss.Injected, learnInjectedLimit)
	ss.Saved = lastOf(ss.Saved, min(learnSavedLimit, o.maxRunes()/200))
	return ss, nil
}

func lastOf(ids []string, n int) []string { return ids[max(0, len(ids)-n):] }

// learnInjectKinds are the events that put memories into a session.
var learnInjectKinds = []string{EventInjectSessionStart, EventInjectPrompt, EventInjectTool, EventInjectSubagent}

// learnInjectedSQL reads a session's and its subagents' injection events by the session index (events_session): the
// report runs it for every session of every page, over a log that only grows. ?2 is the session.
//
//   - [?2, ?2||'0') holds the session and "?2/…" ('0' is the byte after '/'), and ids such as "?2-x", which the second
//     condition drops. Bytes are compared, so ids of any script work.
//   - Asking for a session that is not empty lets the partial index be used. +kind keeps the planner from taking the kind index instead; INDEXED BY
//     would fail on a DB without the index.
const learnInjectedSQL = `SELECT data FROM events WHERE session<>'' AND session>=?2 AND session<?2||'0' AND (session=?2 OR session>=?2||'/')
	AND +kind IN (?3,?4,?5,?6) AND host=?1 AND (?7='' OR COALESCE(json_extract(data,'$.agentType'),'')<>?7) AND (?8=0 OR at<=?8) ORDER BY id`

func learnInjectedArgs(host, session, skipAgent string, until int64) []any {
	return []any{host, session, learnInjectKinds[0], learnInjectKinds[1], learnInjectKinds[2], learnInjectKinds[3], skipAgent, until}
}

// learnInjected is the distinct memory ids injected into a host session or its subagents (request keys
// "<session>/<agent>") up to until (0: ever), in the order last injected, leaving out events of skipAgent.
func learnInjected(q querier, host, session, skipAgent string, until int64) ([]string, error) {
	rows, err := q.Query(learnInjectedSQL, learnInjectedArgs(host, session, skipAgent, until)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var d struct {
			MemoryIDs []string `json:"memoryIds"`
		}
		_ = json.Unmarshal([]byte(data), &d)
		for _, id := range d.MemoryIDs {
			if id == "" {
				continue
			}
			if i := slices.Index(out, id); i >= 0 {
				out = slices.Delete(out, i, i+1)
			}
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// savedAt is a memory a session saved and when, Unix ms.
type savedAt struct {
	id string
	at int64
}

// learnSaved is the memories saved in a session up to until (sighting_sessions keys a subagent's save by its parent).
func learnSaved(q querier, session string, until int64) ([]savedAt, error) {
	key := SessionKey(session)
	if key == "" {
		return nil, nil
	}
	rows, err := q.Query(`SELECT memory_id, MIN(at) FROM sighting_sessions WHERE session=? AND at<=? GROUP BY memory_id ORDER BY MIN(at), memory_id`, key, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []savedAt
	for rows.Next() {
		var one savedAt
		if err := rows.Scan(&one.id, &one.at); err != nil {
			return nil, err
		}
		out = append(out, one)
	}
	return out, rows.Err()
}

// learnSavedThere is the memories of the server's copy q that a session saved, by its ledger: the ones it made, and the
// ones a save of it wrote over or saw again under their title. The times of the lines are those of the server's clock, so
// none is left out by a time of this computer: naming one more is safer than having the cleanup save it again.
func learnSavedThere(q querier, session string) ([]savedAt, error) {
	key := SessionKey(session)
	if key == "" {
		return nil, nil
	}
	lines, err := ledgerLinesTx(q, `(session=?1 OR substr(session,1,length(?1)+1)=?1||'/') AND revert_of=''`, key)
	if err != nil {
		return nil, err
	}
	var out []savedAt
	for _, e := range lines {
		ids := e.Before.Created
		if len(ids) == 0 && (e.ProposalKind == ChangeSave || e.ProposalKind == ChangeSupersede) {
			id, err := answerOf(q, e)
			if err != nil {
				return nil, err
			}
			// 도구의 대체(memory_update)도 저장과 같은 종류의 줄이지만 저장한 것이 없다: 그 줄의 답은 대체된 옛 기억이다.
			if replaced, err := supersededByTx(q, e, id); err != nil {
				return nil, err
			} else if replaced {
				continue
			}
			ids = []string{id}
		}
		for _, id := range ids {
			if _, err := getTx(q, id); missing(err) {
				continue
			} else if err != nil {
				return nil, err
			}
			out = append(out, savedAt{id, e.madeAt()})
		}
	}
	return out, nil
}

// supersededByTx says whether line e put memory id out of date.
func supersededByTx(q querier, e LedgerEntry, id string) (bool, error) {
	for _, was := range e.Before.Memories {
		if was.ID != id {
			continue
		}
		after, ok := e.Before.After[id]
		if !ok {
			after = was.Version + 1 // 바꾼 뒤의 버전을 적지 않은 옛 줄
		}
		left, ok, err := versionSnapshotTx(q, id, after)
		return ok && left.State == StateSuperseded, err
	}
	return false, nil
}

// learnSavedBoth are the ids of the memories saved in a session, in this DB up to until and in space (nil: none), by the
// time of each, the latest last.
func (s *Store) learnSavedBoth(space *Store, session string, until int64) ([]string, error) {
	list, err := learnSaved(s.db, session, until)
	if err != nil {
		return nil, err
	}
	if space != nil {
		there, err := learnSavedThere(space.db, session)
		if err != nil {
			return nil, err
		}
		if len(there) > 0 {
			list = append(list, there...)
			slices.SortFunc(list, func(a, b savedAt) int { return cmp.Or(cmp.Compare(a.at, b.at), strings.Compare(a.id, b.id)) })
		}
	}
	var out []string
	for _, one := range list {
		if !slices.Contains(out, one.id) {
			out = append(out, one.id)
		}
	}
	return out, nil
}

// learnInjectedHas says whether memory id was injected into a host session (its subagents included,
// skipAgent's events left out).
func learnInjectedHas(q querier, host, session, id, skipAgent string) (bool, error) {
	ids, err := learnInjected(q, host, session, skipAgent, 0)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return slices.Contains(ids, id), nil
}
