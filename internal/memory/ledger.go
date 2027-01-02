package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// What an approved change touched.
const (
	TargetMemory      = "memory"      // 기억
	TargetHarness     = "harness"     // orbit-code 하네스 플러그인 원본(스킬·역할)
	TargetInstruction = "instruction" // 지침 파일
)

// Effect verdicts of a change.
const (
	VerdictPending  = "pending"   // 관찰 중
	VerdictHelped   = "helped"    // 도움됨
	VerdictHarmful  = "harmful"   // 해로움
	VerdictNoEffect = "no_effect" // 효과 없음
	VerdictMixed    = "mixed"     // 섞임: 같은 대상을 같은 기간에 건드린 변경이 여럿
)

// FileBefore is a file as it was before a change, to undo it.
type FileBefore struct {
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	Absent    bool   `json:"absent,omitempty"`
	AfterHash string `json:"afterHash,omitempty"` // 바꾼 직후 hash. 되돌릴 때 그 뒤 바뀌었는지 본다
}

// LedgerBefore is what a change replaced.
type LedgerBefore struct {
	Memories []Memory       `json:"memories,omitempty"` // 바뀐 기억의 바꾸기 전 판본
	Created  []string       `json:"created,omitempty"`  // 새로 만든 기억
	File     *FileBefore    `json:"file,omitempty"`
	After    map[string]int `json:"after,omitempty"`    // 바꾼 직후 기억 판본. 되돌릴 때 그 뒤 바뀌었는지 본다
	Link     string         `json:"link,omitempty"`     // 승인으로 생긴 연결. 되돌릴 때 이 연결만 뗀다
	Activity string         `json:"activity,omitempty"` // 이 변경이 넣은 활동 기록 줄(host\x00session). 되돌릴 때 뺀다
	// ActivityGone is the activity row this change took out (a revert of a journal move); undoing it puts
	// the row back from the journal's title and body.
	ActivityGone string `json:"activityGone,omitempty"`
	// Forgotten are the memories Forget removed that this change held (a snapshot, a created memory or a
	// reference in a snapshot). The change cannot be undone any more (revertableErr).
	Forgotten []string `json:"forgotten,omitempty"`
	// SourceIDs are the sources this change attached (sources.id): undoing it takes them off again, so a change
	// of where a memory comes from is undone with its text (계획 P-1).
	SourceIDs []string `json:"sourceIds,omitempty"`
	// SourcesGone are the sources this change took off (an undo of a change that attached them), whole: undoing
	// this change puts the same rows back.
	SourcesGone []GoneSource `json:"sourcesGone,omitempty"`
	// Links are the links this change made (or brought back); undoing it removes them. Link is the one link a
	// line of before schema 8 made.
	Links []string `json:"links,omitempty"`
	// LinksGone are the links this change removed; undoing it brings them back unless the pair is linked again.
	LinksGone []string `json:"linksGone,omitempty"`
	// App says that an app made this change (Store.Guarded): the text it left is an app's (fitsTx), and what it put away an
	// app put away (claimedTx).
	App bool `json:"app,omitempty"`
}

// ErrMemoryChanged means a memory changed again after the change being undone.
var ErrMemoryChanged = i18n.Err("memory.err.memory_changed")

// ErrNothingToRevert is the ErrInvalid that a session has no change left to undo (Store.RevertSession).
var ErrNothingToRevert error = nothingToRevert{ErrInvalid}

type nothingToRevert struct{ error }

func (e nothingToRevert) Unwrap() error { return e.error }

// Window counts the signals about a change's memories in one period.
type Window struct {
	Bad        int `json:"bad"`        // 그 기억을 가리킨 교정 + 어김 판정
	Irrelevant int `json:"irrelevant"` // 상관없음 판정
	Sessions   int `json:"sessions"`   // 그 기억을 넣은 세션
}

// Observation compares the period before a change with the period after.
type Observation struct {
	From      int64    `json:"from"`
	Split     int64    `json:"split"`
	To        int64    `json:"to"`
	Before    Window   `json:"before"`
	After     Window   `json:"after"`
	MixedWith []string `json:"mixedWith,omitempty"`
}

// LedgerEntry is one approved change and its effect.
type LedgerEntry struct {
	ID           string       `json:"id"`
	At           int64        `json:"at"`
	Day          string       `json:"day"`
	ProposalID   string       `json:"proposalId"`
	ProposalKind string       `json:"proposalKind"`
	TargetKind   string       `json:"targetKind"`
	Targets      []string     `json:"targets"`
	Observe      []string     `json:"observe"` // 효과를 볼 기억
	Change       string       `json:"change"`
	Basis        string       `json:"basis"`
	Before       LedgerBefore `json:"-"`
	Verdict      string       `json:"verdict"`
	Evidence     bool         `json:"evidence"`
	Observation  Observation  `json:"observation"`
	JudgedAt     int64        `json:"judgedAt,omitempty"`
	LessonID     string       `json:"lessonId,omitempty"`
	RevertOf     string       `json:"revertOf,omitempty"`
	RevertedBy   string       `json:"revertedBy,omitempty"`
	// Actor, Channel, Session, Host and Connection say who made the change, by which way (ChannelConversation and
	// the others), in which session of which host, over which connection (ConnectionLocal in this version). The
	// lines of before schema 8 have empty values but the connection, which the migration set to local.
	Actor      string `json:"actor,omitempty"`
	Channel    string `json:"channel,omitempty"`
	Session    string `json:"session,omitempty"`
	Host       string `json:"host,omitempty"`
	Connection string `json:"connection,omitempty"`
	// Notes are facts about the change that are not memories, such as notes.pin_dropped (a JSON object).
	Notes map[string]any `json:"notes,omitempty"`
}

// Channels of a change: the way it came (계획 P-8). The write policy decides by them, and the ledger keeps them.
const (
	ChannelConversation = "conversation" // 대화 중 AI(주 대화·서브에이전트)
	ChannelLearnReport  = "learn_report" // 정리 에이전트의 보고
	ChannelDaily        = "daily"        // 하루 정리(모델 없음): 휘발 만료, 범위 옮기기, 스키마 이전의 조정
	ChannelCLI          = "cli"          // 사람의 명령
	ChannelWeb          = "web"          // 서버 웹에 로그인한 사람: 되돌리기와 두 글 고르기만
)

// ChangeChoose is the kind of the change that settles a split text by choosing one of the two (the one the memory
// has now, or the other one).
const ChangeChoose = "choose"

// ConnectionLocal is the connection of a change made by this computer's own orbit-mem (the only one in this
// version; the next one adds device tokens and connectors).
const ConnectionLocal = "local"

const (
	deviceConnection = "dev:"
	webConnection    = "web:"
)

// DeviceConnection is the connection of device id of a server's user (the ledger line of what it changed).
func DeviceConnection(id string) string { return deviceConnection + id }

// WebConnection is the connection of user id at a server's web page.
func WebConnection(id string) string { return webConnection + id }

// ConnectionDevice is the id of a DeviceConnection, "" for any other connection.
func ConnectionDevice(connection string) string {
	id, ok := strings.CutPrefix(connection, deviceConnection)
	if !ok {
		return ""
	}
	return id
}

// FileTarget says whether a file is part of the harness (the plugin's skills
// and roles) or an instruction file.
func FileTarget(path string) string {
	p := filepath.ToSlash(path)
	base := filepath.Base(p)
	if strings.Contains(p, "/skills/") || strings.Contains(p, "/agents/") || strings.Contains(p, "/knowledge/") || base == "agents-common.md" || base == "plugin.json" {
		return TargetHarness
	}
	return TargetInstruction
}

// ledgerCols are the ledger columns this version reads and writes, in the order scanLedger reads them.
// proposal_id is NULL on a change that no proposal made (schema 8, recordChangeTx).
const ledgerCols = `id,at,day,proposal_id,proposal_kind,target_kind,targets,observe,change,basis,before,verdict,evidence,observation,judged_at,lesson_id,revert_of,reverted_by,actor,channel,session,host,connection,notes`

func scanLedger(row interface{ Scan(...any) error }) (LedgerEntry, error) { return scanLedgerWith(row) }

// insertLedgerTx writes ledger line e as it is (its before as JSON, its notes as a JSON object or "").
func insertLedgerTx(q dbtx, e LedgerEntry) error {
	targets, _ := json.Marshal(nonNil(e.Targets))
	observe, _ := json.Marshal(nonNil(e.Observe))
	bb, _ := json.Marshal(e.Before)
	obs, _ := json.Marshal(e.Observation)
	notes := ""
	if len(e.Notes) > 0 {
		b, err := json.Marshal(e.Notes)
		if err != nil {
			return err
		}
		notes = string(b)
	}
	var proposal any
	if e.ProposalID != "" {
		proposal = e.ProposalID
	}
	if e.Connection == "" {
		e.Connection = ConnectionLocal
	}
	evidence := 0
	if e.Evidence {
		evidence = 1
	}
	_, err := q.Exec(`INSERT INTO ledger(`+ledgerCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.At, e.Day, proposal, e.ProposalKind, e.TargetKind, string(targets), string(observe), e.Change, e.Basis,
		string(bb), e.Verdict, evidence, string(obs), e.JudgedAt, e.LessonID, e.RevertOf, e.RevertedBy,
		e.Actor, e.Channel, e.Session, e.Host, e.Connection, notes)
	return err
}

// Change is one change of memories as recordChangeTx keeps it in the ledger: what kind of change it is (Kind, kept in
// proposal_kind), who made it and how, the memories it
// touched and what they were before. A change is written in the transaction of the change itself, so the two
// land together or not at all.
type Change struct {
	Kind       string // 변경 종류(예: ChangeMigrateSeat). 원장의 proposal_kind 칸에 남는다
	Actor      string // ActorUser·ActorAI·ActorAutomation
	Channel    string // ChannelConversation 등
	Session    string
	Host       string
	Connection string // 비우면 ConnectionLocal
	TargetKind string // 비우면 기억(TargetMemory). 내용 없이 파일만 가리키는 줄은 파일 종류로 남아 되돌릴 수 없다
	// Targets are the memories the change touched. The version each has after the change goes into
	// Before.After, so an undo sees whether one changed again since.
	Targets []string
	Before  LedgerBefore
	Summary string // 무엇이 바뀌었나(원장의 change 칸)
	Basis   string // 까닭(원장의 basis 칸)
	Notes   map[string]any
	// RevertOf is the change this one undoes; its line gets reverted_by.
	RevertOf string
	id       string // 정해 둔 줄의 id(Late.line). 비면 새로 만든다
}

// ChangeMigrateSeat is the kind of change the schema 8 migration keeps for each current value it superseded
// because a newer memory held the same place (schema8.go).
const ChangeMigrateSeat = "migrate_seat"

// ChangeImportSeat is the kind of change Import keeps when the memory it adds and a memory already there were
// both current in one place and the older one was superseded (transfer.go).
const ChangeImportSeat = "import_seat"

// recordChangeTx writes change c as one ledger line in tx and returns its id. The line has no proposal
// (proposal_id NULL) and no verdict (""): it is not judged. Before.After is filled with the version each target
// has in tx now. It fails, and so the caller's transaction with it, when a target cannot be read. The line's time is when
// it is recorded; that of a late write (Store.Late) keeps when it was made in its notes (NoteMade).
func (s *Store) recordChangeTx(tx dbtx, c Change) (string, error) {
	c.Before.App = s.Guarded
	now := s.nowMs()
	s.late(tx).line(&c, now)
	return insertChangeTx(tx, c, s.recordedAt(now))
}

// insertChangeTx is recordChangeTx at time now (ms), for the schema 8 migration, which has no Store.
func insertChangeTx(tx dbtx, c Change, now int64) (string, error) {
	if c.id == "" {
		c.id = NewID("l-")
	}
	e := LedgerEntry{ID: c.id, At: now, ProposalKind: c.Kind, TargetKind: TargetMemory, Targets: uniq(c.Targets),
		Change: c.Summary, Basis: c.Basis, Before: c.Before, RevertOf: c.RevertOf,
		Actor: c.Actor, Channel: c.Channel, Session: c.Session, Host: c.Host, Connection: c.Connection, Notes: c.Notes}
	e.Day = Day(time.UnixMilli(e.At))
	e.Observe = e.Targets
	e.Before.After = map[string]int{}
	for _, id := range e.Targets {
		m, err := getTx(tx, id)
		if err != nil {
			return "", err
		}
		e.Before.After[id] = m.Version
	}
	if c.TargetKind != "" {
		e.TargetKind = c.TargetKind
	}
	if f := c.Before.File; f != nil && len(e.Targets) == 0 {
		e.TargetKind = FileTarget(f.Path) // 파일만 되돌린 줄: 그 줄을 다시 되돌리면 파일을 쓴다
	}
	if err := insertLedgerTx(tx, e); err != nil {
		return "", err
	}
	if e.RevertOf != "" {
		if _, err := tx.Exec(`UPDATE ledger SET reverted_by=? WHERE id=?`, e.ID, e.RevertOf); err != nil {
			return "", err
		}
	}
	return e.ID, nil
}

// LedgerEntry reads one line of the ledger.
func (s *Store) LedgerEntry(id string) (LedgerEntry, error) {
	e, err := scanLedger(s.db.QueryRow(`SELECT `+ledgerCols+` FROM ledger WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, i18n.Errorf("memory.err.not_in_ledger", ErrInvalid, id)
	}
	return e, err
}

// LedgerFilter selects ledger lines by time (ms, [From, To)) and verdict.
type LedgerFilter struct {
	FromMs, ToMs int64
	Verdicts     []string
	Limit        int
}

// Ledger lists ledger lines, newest first.
func (s *Store) Ledger(f LedgerFilter) ([]LedgerEntry, error) {
	q := `SELECT ` + ledgerCols + ` FROM ledger WHERE 1=1`
	var args []any
	if f.FromMs > 0 {
		q += ` AND at>=?`
		args = append(args, f.FromMs)
	}
	if f.ToMs > 0 {
		q += ` AND at<?`
		args = append(args, f.ToMs)
	}
	if len(f.Verdicts) > 0 {
		q += ` AND verdict IN (?` + strings.Repeat(",?", len(f.Verdicts)-1) + `)`
		for _, v := range f.Verdicts {
			args = append(args, v)
		}
	}
	q += ` ORDER BY at DESC, rowid DESC`
	if f.Limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerEntry
	for rows.Next() {
		e, err := scanLedger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// LedgerSummary counts the changes made between two times and the verdicts given between them.
type LedgerSummary struct {
	Changes  int            `json:"changes"`
	Judged   map[string]int `json:"judged"`
	Pending  int            `json:"pending"` // 지금 관찰 중인 변경(기간과 무관)
	Evidence int            `json:"evidence"`
}

// LedgerKindLab marks a ledger line the harness lab wrote. Old lines
// stay in the database; they are not approved changes, so the ledger summary and judging skip them.
const LedgerKindLab = "lab"

// SummarizeLedger is the ledger part of the metrics.
func (s *Store) SummarizeLedger(fromMs, toMs int64) (LedgerSummary, error) {
	sum := LedgerSummary{Judged: map[string]int{}}
	// 옛 실험 줄(lab)은 승인한 변경이 아니다.
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE at>=? AND at<? AND proposal_kind<>?`, fromMs, toMs, LedgerKindLab).Scan(&sum.Changes); err != nil {
		return sum, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE verdict=? AND proposal_kind<>?`, VerdictPending, LedgerKindLab).Scan(&sum.Pending); err != nil {
		return sum, err
	}
	rows, err := s.db.Query(`SELECT verdict, evidence FROM ledger WHERE judged_at>=? AND judged_at<? AND proposal_kind<>?`, fromMs, toMs, LedgerKindLab)
	if err != nil {
		return sum, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var ev int
		if rows.Scan(&v, &ev) == nil {
			sum.Judged[v]++
			sum.Evidence += ev
		}
	}
	return sum, rows.Err()
}

func memoryText(m Memory) string {
	topic := ""
	if m.Topic != "" { // 주제가 없는 기억의 글은 예전 그대로다(원장의 옛 diff와 맞는다)
		topic = "주제: " + m.Topic + "\n"
	}
	return fmt.Sprintf("제목: %s\n종류: %s\n범위: %s\n%s상태: %s\n태그: %s\n\n%s\n", m.Title, m.Kind, m.Scope, topic, m.State, strings.Join(m.Tags, ", "), m.Body)
}

func uniq(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// snapshotFor captures what an approval is about to change, so the ledger can
// show the change and undo it later.
func (s *Store) snapshotFor(p Proposal) (LedgerBefore, error) {
	var b LedgerBefore
	ids := p.MemoryIDs
	switch p.Kind {
	case ProposalLink:
		ids = nil // 연결은 기억 판을 바꾸지 않는다
	case ProposalApplyFile:
		if !s.LocalFiles {
			return b, ErrNoLocalFiles
		}
		ids = nil
		b.File = fileBefore(p.Payload.Path)
	case ProposalRevert:
		return b, nil // 되돌리기는 제 원장 줄에 바꾸기 전 판을 남긴다(revert.go)
	}
	for _, id := range uniq(ids) {
		m, err := getTx(s.db, id)
		if err != nil {
			return b, err
		}
		b.Memories = append(b.Memories, m)
	}
	return b, nil
}

func fileBefore(path string) *FileBefore {
	f := &FileBefore{Path: path}
	if c, err := os.ReadFile(path); err == nil {
		f.Content = string(c)
	} else {
		f.Absent = true
	}
	return f
}

// recordLedger writes the line for an approved proposal applied by w.
func (s *Store) recordLedger(p Proposal, before LedgerBefore, res DecideResult, w Who) (string, error) {
	return s.recordLedgerTx(s.db, p, before, res, w)
}

// dbtx is a database or a transaction.
type dbtx interface {
	querier
	Exec(string, ...any) (sql.Result, error)
}

// recordLedgerTx writes the ledger line within q (a transaction, so a change and its line land together). The
// line's actor is the proposal's (who made the change), else w's; its channel, session and host are those of w,
// who applied it (「누가·세션·호스트·연결」).
func (s *Store) recordLedgerTx(q dbtx, p Proposal, before LedgerBefore, res DecideResult, w Who) (string, error) {
	e := LedgerEntry{ID: NewID("l-"), At: s.nowMs(), ProposalID: p.ID, ProposalKind: p.Kind, TargetKind: TargetMemory, Verdict: VerdictPending}
	e.Day = Day(time.UnixMilli(e.At))
	var change strings.Builder
	if before.File != nil {
		e.TargetKind = FileTarget(before.File.Path)
		e.Targets = []string{before.File.Path}
		after, _ := os.ReadFile(before.File.Path)
		before.File.AfterHash = FileHash(before.File.Path)
		change.WriteString("파일: " + before.File.Path + "\n" + LineDiff(before.File.Content, string(after), 3))
	}
	if res.Created != "" {
		before.Created = append(before.Created, res.Created)
	}
	// 승인이 한 쓰기들이 모은 것(Who.collect)을 이 한 줄에 합친다: 자리를 빼앗긴 기억, 붙인 출처, 이은 연결도 함께
	// 되돌려진다(T3 검토 6).
	var extraTargets []string
	if c := res.collect; c != nil {
		for _, id := range c.order {
			if !slices.ContainsFunc(before.Memories, func(m Memory) bool { return m.ID == id }) && !slices.Contains(before.Created, id) {
				before.Memories = append(before.Memories, c.before[id])
			}
		}
		for _, id := range c.created {
			if !slices.Contains(before.Created, id) {
				before.Created = append(before.Created, id)
			}
		}
		before.SourceIDs = append(before.SourceIDs, c.sources...)
		before.SourcesGone = append(before.SourcesGone, c.sourcesGone...)
		before.Links = append(before.Links, c.links...)
		before.LinksGone = append(before.LinksGone, c.linksGone...)
		for _, id := range c.sources {
			extraTargets = append(extraTargets, c.owners[id])
		}
		extraTargets = append(extraTargets, c.linkEnds...)
		if len(c.dropped) > 0 {
			e.Notes = map[string]any{NotePinDropped: c.dropped}
		}
	}
	if p.Kind != ProposalRevert && p.Payload.Activity != "" {
		before.Activity = p.Payload.Activity
		host, session, _ := strings.Cut(p.Payload.Activity, "\x00")
		fmt.Fprintf(&change, "활동 기록 %s %s에 옮김\n", host, session)
	}
	// 되돌림은 그 줄이 넣은 활동 줄을 뺐고 뺀 줄을 다시 넣었다: 이 되돌림을 다시 되돌릴 때 반대로 한다(S4-8).
	if p.Kind == ProposalRevert {
		if t, err := s.LedgerEntry(p.Payload.LedgerID); err == nil {
			before.Activity, before.ActivityGone = t.Before.ActivityGone, t.Before.Activity
		}
	}
	var memIDs []string
	for _, m := range before.Memories {
		memIDs = append(memIDs, m.ID)
		after, err := getTx(q, m.ID)
		if err != nil {
			continue
		}
		if d := LineDiff(memoryText(m), memoryText(after), 2); strings.TrimSpace(d) != "" {
			fmt.Fprintf(&change, "기억 %s\n%s", m.ID, d)
		}
	}
	for _, id := range before.Created {
		memIDs = append(memIDs, id)
		if m, err := getTx(q, id); err == nil {
			fmt.Fprintf(&change, "새 기억 %s\n%s", id, LineDiff("", memoryText(m), 0))
		}
	}
	if res.Link != "" {
		if l, err := s.linkByID(res.Link); err == nil {
			verb := "연결 추가"
			if p.Kind == ProposalRevert {
				verb = "연결 뗌"
			} else {
				before.Link = l.ID
			}
			fmt.Fprintf(&change, "%s %s: %s — %s", verb, l.ID, l.A, l.B)
			if l.Note != "" {
				change.WriteString(" (" + l.Note + ")")
			}
			change.WriteString("\n")
			memIDs = append(memIDs, l.A, l.B)
		}
	}
	memIDs = uniq(append(memIDs, extraTargets...))
	before.After = map[string]int{}
	for _, id := range memIDs {
		if m, err := getTx(q, id); err == nil {
			before.After[id] = m.Version
		}
	}
	if before.File == nil {
		e.Targets = memIDs
		e.Observe = memIDs
	} else {
		e.Observe = uniq(p.MemoryIDs)
	}
	e.Change = change.String()
	e.Basis = strings.TrimSpace(p.Title + "\n" + ClipRunes(p.Body, 600))
	if p.RetroID != "" {
		e.Basis += "\n회고 " + p.RetroID
	}
	if p.Kind == ProposalRevert {
		e.RevertOf = p.Payload.LedgerID
	}
	e.Before = before
	e.Actor, e.Channel, e.Session, e.Host = p.Payload.Actor, w.channel(), strings.TrimSpace(w.Session), strings.TrimSpace(w.Host)
	e.Connection = w.Connection
	if e.Actor == "" {
		e.Actor = w.actor()
	}
	if err := insertLedgerTx(q, e); err != nil {
		return "", err
	}
	if e.RevertOf != "" {
		if _, err := q.Exec(`UPDATE ledger SET reverted_by=? WHERE id=?`, e.ID, e.RevertOf); err != nil {
			return e.ID, err
		}
	}
	line := changeLine{id: e.ID, conn: e.Connection, kind: e.ProposalKind, revertOf: e.RevertOf, before: before.Memories, created: before.Created}
	if tx, ok := q.(*sql.Tx); ok {
		return e.ID, s.settleSplitsTx(tx, line, splitFacts{})
	}
	return e.ID, s.inTx(func(tx *sql.Tx) error { return s.settleSplitsTx(tx, line, splitFacts{}) })
}
