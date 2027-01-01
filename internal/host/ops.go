package host

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/version"
)

// call is one operation's state: the store it opened, the session's place and the records it
// leaves for after the result.
type call struct {
	svc       *Service
	req       Request
	opts      Options
	cfg       config.Config
	deadline  time.Time
	store     *memory.Store // 이 실행 파일이 읽는 판(ok)으로 열었을 때만
	cloud     *inject.Cloud // 클라우드 사본. 연결하지 않았거나 읽지 못하면 없다
	cloudAway bool          // 연결했지만 사본을 읽지 못한다
	space     *Cloud        // 연결한 계정의 공간. 연결하지 않았거나 묻지 못했으면 없다
	early     bool          // 정리가 밀린 글 때문에 앞당겨진다
	p         project.Project
	folder    place.Folder
	request   string // 사람이 쓴 요청 글(recall 판정 뒤): 사용 사건의 「빈 요청」 판정이 본다
	after     []func()
}

func (c *call) late() bool { return !time.Now().Before(c.deadline) }

// meaning is Setup.Meaning kept inside this operation: a find or a recall goes on by the keywords when it panics or has
// not answered in half of the time left, so there is time for the keywords. One that is still running then is left to
// end on its own; Service.Wait waits for it.
func (c *call) meaning() memory.MeaningFunc {
	ask := c.svc.setup.Meaning
	if ask == nil {
		return nil
	}
	return func(phrases []string) *memory.Meaning {
		got := make(chan *memory.Meaning, 1) // 기다리는 쪽이 떠난 뒤에도 보내는 쪽이 막히지 않는다
		c.svc.wg.Add(1)
		go func() {
			defer c.svc.wg.Done()
			var m *memory.Meaning
			defer func() {
				if recover() != nil {
					m = nil
				}
				got <- m
			}()
			m = ask(phrases)
		}()
		timer := time.NewTimer(time.Until(c.deadline) / 2)
		defer timer.Stop()
		select {
		case m := <-got:
			return m
		case <-timer.C:
			return nil
		}
	}
}

func (c *call) close() {
	if c.store != nil {
		c.store.Close()
	}
	if c.cloud != nil {
		c.cloud.Store.Close()
	}
}

// openCloud opens the replica of the cloud space beside the DB, once the session's folder is known. A replica that is
// not there yet, or of a schema this binary does not read, is left out: the sync brings it up to date.
func (c *call) openCloud() {
	ask := c.svc.setup.Cloud
	if ask == nil {
		return
	}
	if c.late() { // 연결을 확인할 시간이 없다: 옮긴 기억이 있을 수 있는 것으로 본다
		c.cloudAway = true
		return
	}
	where, ok := ask()
	if !ok {
		return
	}
	c.space = &where
	c.cloudAway = true // 열리면 아래에서 지운다
	s, info, err := where.View()
	if err != nil {
		return
	}
	if stateCode(info.State) != "" {
		s.Close()
		return
	}
	c.setUp(s)
	s.LocalFiles = false // 사본의 기억이 적은 파일은 다른 기기의 것일 수 있다
	s.Beside, c.store.Beside = c.store, s
	c.cloud, c.cloudAway = &inject.Cloud{Store: s, Folder: c.folder.On(where.Device), ReadOnly: where.ReadOnly}, false
}

func (c *call) compute(op string) (any, *Error) {
	switch op {
	case OpVersion:
		return c.version()
	case OpContext:
		return c.context()
	case OpRecall:
		return c.recall()
	case OpToolContext:
		return c.toolContext()
	case OpCall:
		return c.tool()
	case OpDelivered:
		return c.delivered()
	case OpReset:
		return c.reset()
	case OpSessionEnd:
		return c.sessionEnd()
	case OpTrail:
		return c.trail()
	case OpGate:
		return c.gate()
	}
	return nil, fail(CodeUsage)
}

// record runs the records the computing left, each while time is left. Their errors are dropped
// (설계 10.2: a mark that cannot be written is skipped, at the cost of one more injection).
func (c *call) record() {
	for _, f := range c.after {
		if c.late() {
			return
		}
		func() {
			defer func() { _ = recover() }()
			f()
		}()
	}
}

// fail keeps the diagnostic event of an operation that ended in an error or a timeout.
func (c *call) fail(op, code string) {
	if c.store == nil {
		return
	}
	defer func() { _ = recover() }()
	_ = c.store.RecordEvent(memory.Event{Kind: EventFail, Host: c.req.Host, Session: c.req.key(), Scope: c.p.Scope}, map[string]any{"op": op, "code": code})
}

func (c *call) adopt(s *memory.Store) {
	c.setUp(s)
	c.store = s
}

func (c *call) setUp(s *memory.Store) {
	s.Policy = memory.Policy{CorrectionSessions: c.cfg.CorrectionRepeatSessions}
	if c.svc.setup.Now != nil {
		s.Now = c.svc.setup.Now
	}
	if s.Late = c.opts.Late; s.Late != nil {
		made := time.UnixMilli(c.opts.At)
		s.Now = func() time.Time { return made }
	}
	on := c.cfg.Metrics
	s.Metrics = func() bool { return on }
	s.LocalFiles = c.svc.setup.LocalFiles
	s.Guarded = c.opts.Guarded
	s.Room, s.RemovalRoom = c.opts.Room, c.opts.RemovalRoom
}

// stateCode is the error code of a DB this binary does not read ("" for one it reads).
func stateCode(st memory.SchemaState) string {
	switch st {
	case memory.SchemaOK:
		return ""
	case memory.SchemaNewer:
		return CodeSchemaNewer
	case memory.SchemaOlder:
		return CodeSchemaOlder
	default: // empty, missing
		return CodeNoDB
	}
}

// internal is err as an error of the operation itself. One of a full disk says so in words.
func (c *call) internal(err error) *Error {
	err = sqlitedb.Told(err, filepath.Dir(c.svc.setup.DB))
	return &Error{Code: CodeInternal, Message: err.Error(), NoRoom: errors.Is(err, sqlitedb.ErrNoRoom)}
}

// openRead opens the DB for a read operation: no migration, no copy, no new file.
func (c *call) openRead() *Error {
	if open := c.svc.setup.Open; open != nil {
		c.adopt(open())
		return c.inTime()
	}
	s, info, err := memory.OpenRead(c.svc.setup.DB)
	if err != nil {
		if info.State == memory.SchemaMissing {
			return fail(CodeNoDB)
		}
		return c.internal(err)
	}
	if code := stateCode(info.State); code != "" {
		s.Close()
		return fail(code)
	}
	c.adopt(s)
	return c.inTime()
}

// openWrite opens the DB for a write tool: it migrates an older DB and makes a missing one,
// and never touches a newer one.
func (c *call) openWrite() *Error {
	if open := c.svc.setup.Open; open != nil {
		c.adopt(open())
		return c.inTime()
	}
	s, err := memory.Open(c.svc.setup.DB)
	if errors.Is(err, memory.ErrSchemaNewer) {
		return &Error{Code: CodeSchemaNewer, Message: err.Error()}
	}
	if err != nil {
		return c.internal(err)
	}
	c.adopt(s)
	return c.inTime()
}

// inTime stops an operation whose time ran out while it opened the DB.
func (c *call) inTime() *Error {
	if c.late() {
		return fail(CodeTimeout)
	}
	return nil
}

// locate resolves the session folder afresh to the place the recall reads: the session's start (its
// activity row keeps the result for the session's later operations) and an end whose start was missed
// or could not tell the project. A project git gave no answer for (Unsure) is not kept in the row.
func (c *call) locate() {
	c.at(project.Resolve)
}

// relocate is locate for an operation inside a session: a folder the session's open activity row was
// resolved for is taken from that row without git (the hook time limits leave git no room under load).
// A row without a project (a start git gave no answer) has nothing to take: git is asked again.
// gitNeeded asks git again when the row cannot tell whether the folder is in git (a key that is the
// folder itself): the writing tools pick their default scope by it.
func (c *call) relocate(gitNeeded bool) {
	c.at(func(cwd string) project.Project {
		p, gitKnown := project.Again(cwd, c.earlier)
		if !gitKnown && gitNeeded {
			return project.Resolve(cwd)
		}
		return p
	})
}

// earlier is the folder and project the session's open activity row keeps.
func (c *call) earlier() (project.Earlier, bool) {
	if c.req.Session == "" || c.store == nil {
		return project.Earlier{}, false
	}
	a, ok := c.store.SessionProject(c.req.Host, c.req.Session)
	return project.Earlier{Cwd: a.Cwd, Scope: a.ProjectScope, Label: a.ProjectLabel}, ok
}

func (c *call) at(resolve func(cwd string) project.Project) {
	if w := c.req.where; w != nil { // 부른 쪽의 컴퓨터가 이미 판정했다: 여기서 경로를 풀지 않는다
		device := memory.ConnectionDevice(c.opts.Connection)
		c.p, c.folder = w.project(device), w.folder(device)
		return
	}
	if c.req.Cwd != "" {
		c.p = resolve(c.req.Cwd)
	}
	c.folder = place.FolderOf(c.p)
}

func recallOf(inj inject.Injection, limit int) Recall {
	ids := inj.MemoryIDs
	if ids == nil {
		ids = []string{}
	}
	return Recall{Text: inj.Text, MemoryIDs: ids, Budget: Budget{Chars: inj.Chars, Limit: limit}}
}

func skipped(why string, limit int) Recall {
	return Recall{MemoryIDs: []string{}, Budget: Budget{Limit: limit}, Skipped: why}
}

// openRecall opens the DB for a recall-shaped operation. A DB this binary does not read gives an
// empty result with the reason (it is not an error: the host goes on without memories).
func (c *call) openRecall(limit int) (any, *Error, bool) {
	err := c.openRead()
	if err == nil {
		return nil, nil, false
	}
	switch err.Code {
	case CodeNoDB, CodeSchemaNewer, CodeSchemaOlder:
		return skipped(err.Code, limit), nil, true
	}
	return nil, err, true
}

// shown leaves the marks and the use event of an injection (marks and events under the session key).
func (c *call) shown(kind string, inj inject.Injection) {
	c.after = append(c.after, func() {
		inject.RecordShown(c.store, c.req.Host, c.req.key(), inj)
		if c.cloud != nil {
			inject.RecordCloud(*c.cloud, c.req.Host, c.req.key(), inj)
		}
		c.injected(kind, inj)
	})
}

// injected counts one injection as a use event. Levels that inject nothing and empty requests are
// not use; a tool call or a subagent counts only when something was put in.
func (c *call) injected(kind string, inj inject.Injection) {
	mode := c.cfg.RecallMode()
	if mode == config.RecallOff ||
		(kind == memory.EventInjectPrompt && (mode != config.RecallAuto || strings.TrimSpace(c.request) == "")) ||
		((kind == memory.EventInjectTool || kind == memory.EventInjectSubagent) && len(inj.MemoryIDs) == 0) {
		c.unusedShown(inj)
		return
	}
	data := map[string]any{"memoryIds": inj.MemoryIDs, "chars": inj.Chars}
	if agent := c.agentType(); agent != "" { // 서브에이전트 안의 주입: 정리 재료가 정리 에이전트 자신의 주입을 가려내는 표지다
		data["agentType"] = agent
	}
	if kind == memory.EventInjectSessionStart {
		data["omitted"] = inj.Omitted
	}
	if states := c.statesOf(inj.MemoryIDs); len(states) > 0 {
		data["states"] = states
	}
	if c.store.Collecting() { // 지표 칸은 이미 쓰는 사건에 더한다: 훅의 쓰기 수가 늘지 않는다
		if ids := shownChanges(inj); len(ids) > 0 {
			data["changeIds"] = ids
		}
		if inj.NudgeShown {
			data["nudge"] = true
		}
		if len(inj.TitleIDs) > 0 {
			data["titleIds"] = inj.TitleIDs
		}
		if len(inj.RecallTitleIDs) > 0 {
			data["recallTitleIds"] = inj.RecallTitleIDs
		}
		if len(inj.CandidateIDs) > 0 {
			data["candidates"] = inj.CandidateIDs
		}
	}
	_ = c.store.RecordEvent(memory.Event{Kind: kind, Host: c.req.Host, Session: c.req.key(), Scope: c.p.Scope}, data)
}

// unusedShown keeps, for the metrics, a 갈무리 line or a 「바뀐 것」 block of an injection that leaves no use event.
func (c *call) unusedShown(inj inject.Injection) {
	e := memory.Event{Host: c.req.Host, Session: c.req.key()}
	if inj.NudgeShown {
		e.Kind = memory.EventMetricNudge
		c.store.RecordMetric(e, nil)
	}
	if ids := shownChanges(inj); len(ids) > 0 {
		e.Kind = memory.EventMetricChanges
		c.store.RecordMetric(e, map[string]any{"changeIds": ids})
	}
}

// changeLineID is the change id at the end of a line of the 「바뀐 것」 block (「제목」 — l-…).
var changeLineID = regexp.MustCompile(`」 — (l-[0-9a-f]+)`)

// shownChanges are the ids of the changes the injection's 「바뀐 것」 block showed, nil when it showed none. Only
// the text from the block's head on is read: a memory above it may quote a line of the same form.
func shownChanges(inj inject.Injection) []string {
	if inj.ChangesShown == 0 {
		return nil
	}
	_, block, found := strings.Cut(inj.Text, inject.ChangedHead)
	if !found {
		return nil
	}
	var ids []string
	for _, m := range changeLineID.FindAllStringSubmatch(block, inj.ChangesShown) {
		ids = append(ids, m[1])
	}
	return ids
}

// statesOf is the state each memory had when the event was recorded (id to state), kept in the use
// event so the lateness of a retired memory can be measured later. It runs after the answer is sent
// (c.after), one read for all the ids. An id the DB does not have is left out. A volatile memory past its
// days keeps the state it was saved with, so it stays confirmed here. A failed read leaves states out of
// the event; the event is still kept.
func (c *call) statesOf(ids []string) map[string]string {
	states, err := c.store.StatesOf(ids)
	if err != nil {
		return nil
	}
	if c.cloud != nil {
		more, err := c.cloud.Store.StatesOf(ids)
		if err != nil {
			return nil
		}
		for id, state := range more {
			if _, own := states[id]; !own {
				states[id] = state
			}
		}
	}
	return states
}

// hear has the assembly point's reader (Setup.Utterances) read the conversation record the request points to
// (Trail) and keep how far it read with the record's path, which the cleanup material's digest reads. It runs
// last in the record stage, after the marks and the activity, so a slow read delays nothing else; like the
// other records it runs only while the operation's time is left. Its error is dropped (V-10: a trail that is missing or unreadable leaves the
// result as it is). A request without a session has no cursor to keep, so it is not read.
func (c *call) hear() {
	src := c.svc.setup.Utterances
	if src == nil || strings.TrimSpace(c.req.Trail) == "" || c.req.Session == "" {
		return
	}
	c.after = append(c.after, func() { _ = src.Record(c.store, c.req.Host, c.req.Session, c.req.Trail) })
}

// activity keeps the session in the activity log (under the session, not the subagent).
func (c *call) activity(kind, prompt string) {
	c.after = append(c.after, func() {
		if c.req.Session == "" {
			return
		}
		_ = c.store.RecordActivity(c.activityEvent(kind, prompt))
	})
}

// endActivity keeps the end of the session in the activity log. A session whose row the start
// made gets only its end time (no project resolving: git stays out of the end's time limit);
// a session whose start was missed, or could not tell the project, resolves its project here.
func (c *call) endActivity() {
	c.after = append(c.after, func() {
		if c.req.Session == "" {
			return
		}
		e := c.activityEvent(memory.ActivityEnd, "")
		if found, err := c.store.EndActivity(e); err != nil || found {
			return
		}
		c.locate()
		e.ProjectScope, e.ProjectLabel, e.ProjectUnknown = c.p.Scope, c.p.Label, c.p.Unsure
		_ = c.store.RecordActivity(e)
	})
}

// activityEvent is this call as an activity log event, with the session's project as located
// (a guess git gave no answer for clears the row's project) and the request words the call keeps (empty: none).
func (c *call) activityEvent(kind, prompt string) memory.ActivityEvent {
	parent := c.req.Parent
	if parent == "" {
		parent = c.svc.setup.Parent
	}
	return memory.ActivityEvent{Kind: kind, Host: c.req.Host, Session: c.req.Session, Cwd: c.req.Cwd,
		ProjectScope: c.p.Scope, ProjectLabel: c.p.Label, ProjectUnknown: c.p.Unsure, Launcher: c.svc.setup.Launcher, Parent: parent, Prompt: prompt, At: c.opts.At}
}

func (c *call) version() (any, *Error) {
	out := VersionOut{Binary: version.Version, Contract: c.req.Contract, Contracts: Contracts, Schema: memory.SchemaVersion} // 부른 쪽이 말한 판(1·2)
	s, info, err := memory.OpenReadOnly(c.svc.setup.DB)
	if err != nil && info.State != memory.SchemaMissing {
		return nil, c.internal(err)
	}
	if s != nil {
		s.Close()
	}
	out.DB = DBSchema{Schema: info.DB, State: string(info.State)}
	return out, nil
}

func (c *call) context() (any, *Error) {
	if c.req.Audience == AudienceSubagent {
		limit := inject.MaxSubagentRunes
		if isCleanupAgent(c.req.AgentKind) { // DB도 열지 않는다: 그 에이전트가 읽는 재료에 자기 주입이 섞이지 않게 한다
			return skipped(SkippedCleanup, limit), nil
		}
		if out, err, done := c.openRecall(limit); done {
			return out, err
		}
		c.relocate(false)
		c.openCloud()
		inj := inject.SubagentStartWith(c.store, c.cfg, c.folder, c.subagentTask(), c.cloud)
		c.shown(memory.EventInjectSubagent, inj)
		return recallOf(inj, limit), nil
	}
	limit := inject.MaxSessionStartRunes
	if out, err, done := c.openRecall(limit); done {
		return out, err
	}
	c.locate()
	c.openCloud()
	inj := inject.SessionBundles(c.store, c.cloud, c.cloudAway, c.cfg, c.folder, c.req.Host, c.req.Session, c.opts.SessionNotes)
	if c.opts.SessionTold != nil {
		c.opts.SessionTold(inj.Text)
	}
	c.shown(memory.EventInjectSessionStart, inj)
	c.activity(memory.ActivityStart, "")
	if u := c.svc.setup.Upkeep; u != nil {
		cfg := c.cfg
		c.after = append(c.after, func() { u.AfterSessionStart(c.store, cfg) })
	}
	return recallOf(inj, limit), nil
}

func (c *call) recall() (any, *Error) {
	limit := inject.MaxHookRunes
	if c.req.Origin != "" && c.req.Origin != OriginUser {
		return skipped(SkippedOrigin, limit), nil
	}
	// 훅 입력에는 출처 칸이 없어 호스트는 prompt 칸을 사람 글 후보로 넘긴다. 사람 요청인지는 여기서 꼴로 판정한다(DB를 열기 전).
	words, person := inject.PersonWords(c.req.Prompt)
	if !person {
		return skipped(SkippedNotPerson, limit), nil
	}
	text, trivial := inject.RequestText(words)
	if !trivial { // 요청 회상이 돌지 않으면 요청 회상 사용도 아니다
		c.request = text
	}
	out, err, done := c.openRecall(limit)
	if done {
		return out, err
	}
	c.relocate(false)
	c.openCloud()
	// 정리 지시는 회상 몫에서 그 줄만큼 빼서(Reserve) 훅 한도를 늘리지 않는다. 줄 길이는 표(43자)가 정하므로 자리표시 표로 몫을 먼저
	// 계산하고, 잠금은 회상을 다 계산한 뒤 마지막에 잡는다: 계산이 한도를 넘겨 시간 초과가 되면 표만 잡혀 1시간 뒤 만료되는 일이 없다.
	// 지시를 줄 때가 아니면 Reserve 0이라 이 변경 전과 글자 그대로다. 읽기 전용 판정은 참이었는데 잠금이 그새 남에게 간 드문 경우에만
	// 비워 둔 몫(줄 길이)이 회상에 쓰이지 않고 남아, 그 요청의 회상 글이 옛것보다 짧을 수 있다(한도 안이고 지시만 빠진다).
	wantInstruction := c.cleanupInstructionWanted()
	reserve := 0
	if wantInstruction {
		reserve = utf8.RuneCountInString(inject.CleanupInstruction(strings.Repeat("A", ticketRunes))) + 1 // 회상 글과 줄 사이 줄바꿈
	}
	// 갈무리 줄(명세 12절)도 회상 몫에서 그 줄만큼 빼서 훅 한도를 늘리지 않는다. 한 요청이 정리 지시와 갈무리 줄을 함께 받을
	// 수도 있어 둘의 몫을 더한다.
	nudge := c.nudgeLine()
	if nudge != "" {
		reserve += inject.NudgeReserve()
	}
	// 사소한 요청은 요청 회상만 건너뛰고 세션 중 바뀐 것은 싣는다.
	inj := inject.PromptInjectionFor(c.store, c.cfg, c.folder, text, c.req.Host, c.req.Session, inject.Options{NewsOnly: trivial, Reserve: reserve, Meaning: c.meaning(), Cloud: c.cloud})
	if wantInstruction && !c.late() {
		acquire := c.store.LearnAcquire
		if c.early {
			acquire = c.store.LearnAcquireEarly
		}
		if tk, err := acquire(c.req.Host); err == nil { // 잡은 표는 곧바로 이 출력에 싣는다
			inj = inj.WithLine(inject.CleanupInstruction(tk.Ticket))
		}
	}
	inj = inj.WithNudge(nudge)
	c.shown(memory.EventInjectPrompt, inj)
	c.activity(memory.ActivityPrompt, words)
	c.hear()
	return recallOf(inj, limit), nil
}

// nudgeLine is the 갈무리 line this request carries, "" when it is not one of the session's interval (inject.NudgeLine).
// It is for a main session's request (not a subagent's) of a session that has an activity row (its start was seen):
// that row's request count, read before this request is added to it, tells which request this is. With the recall
// off nothing is put in, so no line either. Every failure is "no line".
func (c *call) nudgeLine() string {
	if c.cfg.RecallMode() == config.RecallOff || c.req.Agent != "" || c.req.Session == "" || c.late() {
		return ""
	}
	n, found, err := c.store.SessionPromptCount(c.req.Host, c.req.Session)
	if err != nil || !found {
		return ""
	}
	return inject.NudgeLine(c.store.NudgeInterval(), n)
}

// cleanupInstructionWanted says whether this request is the one to carry the cleanup instruction (계획 D4·D5b, 명세
// L-2·L-3), before the lock is taken. All of these hold:
//
//   - the hook may give it (Options.CleanupAgent: a host with the cleanup agent, a plugin that carries it) and the
//     setting autoLearn is on; the recall setting does not matter;
//   - the request is a main session's (not a subagent's) and the session has an activity row with no request in it
//     yet. The row's request count goes up in the record stage, after this is computed, so 0 here is the session's
//     first person's request; a session whose start was missed has no row and is left alone, and a compaction or a
//     resume finds the requests the row already holds;
//   - the cleanup is due, read without a write. The lock itself is taken by the caller (LearnAcquire) at the end.
//
// Every failure is "no instruction".
func (c *call) cleanupInstructionWanted() bool {
	if !c.opts.CleanupAgent || !c.cfg.AutoLearn || c.req.Agent != "" || c.req.Session == "" || c.late() {
		return false
	}
	if n, found, err := c.store.SessionPromptCount(c.req.Host, c.req.Session); err != nil || !found || n != 0 {
		return false
	}
	// 서버에 둔 것이 있으면 사본이 최근 것일 때만 시작한다: 옛 사본을 재료로 정리하지 않는다.
	if w := c.space; w != nil && w.Fresh != nil && !w.Fresh() {
		return false
	}
	d, err := c.store.LearnDueReadOnly(c.req.Host)
	if err != nil || d.Due {
		return err == nil
	}
	c.early = !d.Live && c.splitsEarly()
	return c.early
}

// splitsEarly says whether split texts this computer's writes left bring the cleanup forward.
func (c *call) splitsEarly() bool {
	w := c.space
	if w == nil || w.Early == nil || c.cloud == nil {
		return false
	}
	ids := w.Early()
	return len(ids) > 0 && c.store.LearnEarly(memory.LearnOptions{Space: c.cloud.Store, SpaceReadOnly: w.ReadOnly, Early: ids})
}

// isCleanupAgent says whether kind names the cleanup agent, as gate's delegation skip does: spaces around it and
// letter case do not matter.
func isCleanupAgent(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), CleanupAgentKind)
}

// agentType is the kind of the subagent this request runs for: the kind a subagent start carries, or the type of
// the subagent a tool call runs inside. "" for a main session.
func (c *call) agentType() string {
	if t := strings.TrimSpace(c.req.AgentType); t != "" {
		return t
	}
	if c.req.Audience == AudienceSubagent {
		return strings.TrimSpace(c.req.AgentKind)
	}
	return ""
}

func (c *call) toolContext() (any, *Error) {
	limit := inject.MaxToolRunes
	if isCleanupAgent(c.req.AgentType) {
		return skipped(SkippedCleanup, limit), nil
	}
	if out, err, done := c.openRecall(limit); done {
		return out, err
	}
	c.delegate()
	c.relocate(false)
	c.openCloud()
	inj := inject.ToolInjectionWith(c.store, c.cfg, c.folder, c.req.Host, c.req.key(), c.req.Tool, c.req.ToolInput, c.cloud)
	c.shown(memory.EventInjectTool, inj)
	return recallOf(inj, limit), nil
}

// writeTools are the call tools that write: they open the DB for writing (migrating it).
var writeTools = []string{"memory_save", "memory_update", "memory_revert"}

func (c *call) tool() (any, *Error) {
	name := c.req.Name
	if !slices.Contains(mcpserver.HostTools, name) {
		return nil, &Error{Code: CodeUnknownTool, Message: CodeUnknownTool + ": " + name, Name: name}
	}
	var err *Error
	switch {
	case !slices.Contains(writeTools, name):
		err = c.openRead()
	case name == "memory_save": // 첫 저장은 DB를 만든다
		err = c.openWrite()
	default:
		if _, serr := os.Stat(c.svc.setup.DB); errors.Is(serr, fs.ErrNotExist) {
			err = fail(CodeNoDB)
		} else {
			err = c.openWrite()
		}
	}
	if err != nil {
		if err.Code == CodeSchemaNewer || err.Code == CodeSchemaOlder || err.Code == CodeNoDB {
			err.Name = name
		}
		return nil, err
	}
	c.relocate(true)
	actor := c.opts.Actor
	if actor == "" {
		actor = memory.ActorAI
	}
	// 재확인의 루트인 작업 트리 최상위: 방금 git으로 푼 프로젝트가 가지고 있다. 세션의 활동 줄에서 다시 쓴 프로젝트는 최상위를
	// 담지 않으므로 memory_save만 한 번 묻는다(project.GitTop은 재확인의 1초 안에서 끝낸다).
	top := c.p.Top
	var sent *place.Folder
	if c.req.where != nil || !c.svc.setup.LocalFiles { // 서버의 폴더와 제품 지도는 부른 쪽의 것이 아니다
		sent = &c.folder
	} else if top == "" && c.p.Git && name == "memory_save" {
		top = project.GitTop(c.p.Dir)
	}
	var changed func()
	if f := c.svc.setup.Changed; f != nil {
		changed = func() { c.after = append(c.after, f) } // 알리는 일이 답을 늦추지 않게 기록 단계로 미룬다
	}
	t := mcpserver.NewTools(c.store, mcpserver.Options{Project: c.p.Scope, ProjectLabel: c.p.Label, Dir: c.p.Dir, Git: c.p.Git, Temp: c.p.Temp, Top: top, Folder: sent, Evidence: c.req.evidence.sent(), Connection: c.opts.Connection,
		ConnectionNames: c.opts.ConnectionNames, Actor: actor, TrustLimit: c.opts.TrustLimit, Products: c.cfg.Products, SaveNearMin: c.cfg.SaveNearMin, Unread: c.opts.Unread,
		LoadFindStripParticles: func() bool { return c.cfg.FindStripParticles }, Meaning: c.meaning(), Changed: changed, Cloud: c.svc.setup.Cloud})
	if lvl, _ := c.req.trustLevel(); lvl != "" { // check가 이미 걸러 냈다
		var lerr error
		if t, lerr = t.Lower(lvl); lerr != nil {
			return nil, c.internal(lerr)
		}
	}
	callTool := t.Call
	if c.req.Contract == ContractV1 { // 계약 1: 옛 인자(확인 필드·resolve·옛 action)를 받아 경고한다(mcpserver/legacy.go)
		callTool = t.CallV1
	}
	out, terr := callTool(name, c.req.callArgs(), c.req.Host, c.req.key())
	if terr != nil {
		return nil, &Error{Code: CodeTool, Message: terr.Error(), Name: name, NoRoom: errors.Is(terr, sqlitedb.ErrNoRoom)}
	}
	return CallOut{Name: name, Result: out}, nil
}

func (c *call) delivered() (any, *Error) {
	if err := c.openRead(); err != nil {
		return nil, err
	}
	if err := c.store.RecordEvent(memory.Event{Kind: memory.EventInjectDelivered, Host: c.req.Host, Session: c.req.key()}, map[string]any{"memoryIds": c.req.MemoryIDs}); err != nil {
		return nil, c.internal(err)
	}
	return OK{OK: true}, nil
}

// maxTaskRunes is how much of a delegation's text is kept: its start, enough for the recall's query
// (at most 40 meaningful words) and the reasons.
const maxTaskRunes = 2000

// delegate keeps the task of a tool-context request (a call that hands work to a subagent) for the
// subagent of its kind that starts next in the session. It is written before the
// result, so a subagent that starts right after finds it. A task that cannot be kept is dropped: that
// subagent gets the core title lines alone. Only the task recall reads it, and it runs at recall auto only:
// at on_demand and off the task is not kept.
func (c *call) delegate() {
	task := strings.TrimSpace(c.req.Task)
	if task == "" || c.cfg.RecallMode() != config.RecallAuto {
		return
	}
	// 정리 에이전트에게 주는 글에는 잠금 표 원문이 든다(gate.go): 저장하지 않는다. 그 에이전트는 위임 회상이 필요 없다.
	if isCleanupAgent(c.req.AgentKind) {
		return
	}
	if r := []rune(task); len(r) > maxTaskRunes {
		task = string(r[:maxTaskRunes])
	}
	_ = c.store.SaveDelegation(c.req.Host, c.req.Session, c.req.AgentKind, task)
}

// subagentTask is the task of a starting subagent: the request's own, else the delegation of the session
// and kind that came first and no other subagent took (it takes it), else none.
func (c *call) subagentTask() string {
	if task := strings.TrimSpace(c.req.Task); task != "" {
		return task
	}
	task, _, _ := c.store.TakeDelegation(c.req.Host, c.req.Session, c.req.AgentKind, c.req.Agent)
	return task
}

// resetWait is how long a reset waits for another process's lock: emptying deleted text out of a large file holds it for about a
// second (memory.Forget). The session start hook runs the reset and then the context, and has more time than both.
const resetWait = 2 * time.Second

// untilFree runs write again while another process holds the DB, until until at most.
func (c *call) untilFree(until time.Time, write func() error) error {
	for { // 한 번마다 SQLite가 readBusy만큼 기다린다
		if err := write(); !sqlitedb.IsBusy(err) || c.late() || time.Now().After(until) {
			return err
		}
	}
}

func (c *call) reset() (any, *Error) {
	if err := c.openRead(); err != nil {
		return nil, err
	}
	// 표시를 지우지 못한 reset을 성공으로 숨기지 않는다: 숨기면 압축 뒤 회상에서 기억이 「이미 보인 것」으로 빠진다.
	until := time.Now().Add(resetWait) // 두 저장소가 함께 쓴다: 연산의 한도를 넘긴 쓰기는 뒤이은 문맥의 것을 지운다
	if err := c.untilFree(until, func() error { return c.store.ResetSession(c.req.Host, c.req.Session) }); err != nil {
		return nil, c.internal(err)
	}
	if c.openCloud(); c.cloud != nil {
		if err := c.untilFree(until, func() error { return c.cloud.Store.ResetSession(c.req.Host, c.req.Session) }); err != nil {
			return nil, c.internal(err)
		}
	}
	// 지표: 압축 뒤에 같은 기억이 다시 들어가는 것은 재주입이 아니다.
	c.store.RecordMetric(memory.Event{Kind: memory.EventMetricReset, Host: c.req.Host, Session: c.req.Session}, nil)
	return OK{OK: true}, nil
}

func (c *call) sessionEnd() (any, *Error) {
	if err := c.openRead(); err != nil {
		return nil, err
	}
	// 이 세션이 맡기고 아무도 가져가지 않은 위임 글도, 가져간 글도 세션과 함께 끝난다.
	if err := c.store.DropDelegations(c.req.Host, c.req.Session); err != nil {
		return nil, c.internal(err)
	}
	c.endActivity()
	return OK{OK: true}, nil
}
