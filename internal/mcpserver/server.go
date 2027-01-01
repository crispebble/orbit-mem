// Package mcpserver is orbit-mem's MCP server: memory_find and memory_get to read, memory_save and memory_update to
// write without asking, memory_revert to undo any change, activity_find over the activity log and the cleanup agent's
// three tools. It has no tool that deletes for good (that is the person's command, orbit-mem forget).
package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/activity"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
	"github.com/crispebble/orbit-mem/internal/sessionlink"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options says where the server runs.
type Options struct {
	Project      string // 이 세션의 프로젝트 범위("project:<키>")
	ProjectLabel string
	Version      string
	// Actor is who writes through this server (A2): ai for a host's AI (the
	// default), user for a person at a terminal, automation for a job. A tool
	// argument never changes it.
	Actor string
	// TrustLimit is the highest trust a source saved through this connection may get (the channel it came
	// by): the assembly point sets it, never the actor or a tool argument. Empty is agent; the thin CLI of
	// a person sets owner.
	TrustLimit string
	// Dir is the session folder (a real slash path), whose parents' memories the session sees (S3-R2),
	// Git says it is in a git checkout and Temp under a temporary folder: they pick the default appliesTo
	// (S3-R1·R4). Empty, the folder of a folder scope is used.
	Dir       string
	Git, Temp bool
	// Top is the top folder of the git work tree Dir is in (project.Project.Top): the one folder whose files
	// memory_save may read to recheck a verification source. Empty outside git or when it is not known: nothing
	// is read.
	Top string
	// Folder is the session folder as the caller's computer resolved it (host contract 3), its products included. nil: it
	// is Project and Dir on this computer.
	Folder *place.Folder
	// Evidence is what the caller's computer read of the file a save's source names, set by the assembly point only and
	// never by a tool argument. It counts only where the store may not read files (memory.Store.LocalFiles).
	Evidence *Evidence
	// Products is the product map (config products): which product this session's folder belongs to,
	// the default of appliesTo and what memory_find sees here.
	Products place.Map
	// LoadProducts, when set, reads the product map on every call instead of Products: a long-lived server
	// follows a config.json changed after it started, like the hooks do.
	LoadProducts func() (place.Map, error)
	// SaveNearMin is the floor (0~1, the same score) of the close memories memory_save shows beside a save it
	// does not stop (config saveNearMin, 1-6 b6dn). 0 or less is memory.DefaultNearMin. LoadSaveNearMin, when
	// set, reads it on every save instead.
	SaveNearMin     float64
	LoadSaveNearMin func() float64
	// Unread says that nobody reads the answers: a save does not look for the close memories, and how full the core is is not
	// counted.
	Unread bool
	// LoadFindStripParticles, when set, says on every memory_find whether the stems of the query's words are
	// added (config findStripParticles, 명세 Q-2), so a long-lived server follows config.json. Unset, they are
	// not (the setting's default).
	LoadFindStripParticles func() bool
	// LoadLearnPages, when set, says on every learning call how many pages of material one cleanup gets (config
	// autoLearnPages). Unset, it is memory.DefaultLearnPages.
	LoadLearnPages func() int
	// Session is the conversation this connection's saves come from (memory.SaveInput.Session): the assembly
	// point sets it, never a tool argument. The MCP server takes the host's session id from its process, or its
	// own run id; Tools.Call takes the request's session. Empty is a session not known (E-1). With the run id,
	// a server started again in the same conversation counts as another session (only the day condition holds).
	Session string
	// Host is the host whose conversation this connection serves (the key the hooks keep its record's cursor
	// under), set by the assembly point only when the host gave the conversation's session id (Session is then
	// the host's). Empty: the conversation is not known.
	Host string
	// Connection is what the changes of this connection come over (memory.Who.Connection), set by the assembly point only.
	Connection string
	// ConnectionNames gives the names of the connections that wrote the memories of the store, by id (host.Options). Those of
	// the space are in its replica (memory.Store.ConnectionNames).
	ConnectionNames func() map[string]string
	// Transcript reads a session's conversation record for the cleanup material's digest and the check of a
	// correction's quote (learn_tools.go). nil: the material leaves every digest out and no quote is accepted.
	Transcript Transcript
	// Meaning scores the memories by meaning for memory_find (the search model pack); nil, or a nil answer, finds
	// by the keywords alone. A find that also asks for replaced or removed memories does not call it: it keeps the
	// order of the keywords. It is called on every find, so a long-lived server follows the settings.
	Meaning memory.MeaningFunc
	// Cloud, when set, gives the account's space on a server (cloud.go), false while the device is not connected. It is
	// asked on every call, so a long-lived server follows a connection made or ended after it started.
	Cloud func() (Cloud, bool)
	// Changed, when set, is called once after each write tool that succeeded (memory_save, memory_update,
	// memory_revert, memory_learn_report, memory_learn_done), before its answer is sent, so it must return at once.
	Changed func()
}

// Evidence is what another computer found in the file of a source (Options.Evidence).
type Evidence struct {
	Rechecked bool   // 검증 출처의 발췌가 파일에 있었다(memory.RecheckExcerpt)
	Hash      string // 파일 출처의 해시(memory.FileHash)
}

// RunSessionPrefix starts the session id an MCP server gives itself when the host gave none (one run of the
// server).
const RunSessionPrefix = sessionlink.RunPrefix

// Transcript is the port of a reader of the host's conversation records (transcript.Reader): what the cleanup material
// and its report need to know of a session.
type Transcript interface {
	// Digest gives the user's words of a window and what stands around them (memory.SessionDigest).
	Digest(s *memory.Store, host, session string, w memory.LearnWindow) (memory.LearnDigest, error)
	// Said says whether the user said quote in the session, whenever that was.
	Said(s *memory.Store, host, session, quote string) (bool, error)
	// ChangedAt is when the session's record last changed (Unix ms), 0 when there is none.
	ChangedAt(s *memory.Store, host, session string) (int64, error)
	// SpokeAt is when the user or the assistant last said something in the session up to until (Unix ms), 0 when that is not known.
	SpokeAt(s *memory.Store, host, session string, until int64) (int64, error)
}

// maxExcerpts bounds the excerpts of one quote source.
const maxExcerpts = 20

// quoteTexts are the excerpts of a quote source: excerpt, then each of more, without the blank ones.
func quoteTexts(excerpt string, more []string) []string {
	var out []string
	for _, t := range append([]string{excerpt}, more...) {
		if strings.TrimSpace(t) != "" {
			out = append(out, t)
		}
	}
	return out
}

// nearWait is how long a save looks for close memories to show beside it (tests change it). A device waits no longer than
// cloud.toolWait for the server, which looks for them in that time too.
var nearWait = 500 * time.Millisecond

// checkMins is the floor of the close memories memory_save shows now, and how long it looks for them. A save stops on no
// similar memory, so the threshold of the similar ones is set where it is used.
func (o Options) checkMins() memory.CheckMins {
	m := memory.CheckMins{Near: o.SaveNearMin, For: nearWait}
	if o.LoadSaveNearMin != nil {
		m.Near = o.LoadSaveNearMin()
	}
	return m
}

// products is the product map now, and why it could not be read.
func (o Options) products() (place.Map, error) {
	if o.LoadProducts != nil {
		return o.LoadProducts()
	}
	return o.Products, nil
}

// here is the place of this connection's folder.
func (o Options) here() place.Place {
	m, _ := o.products()
	return o.placeIn(m)
}

// placeIn is the place of this connection's folder by the product map m.
func (o Options) placeIn(m place.Map) place.Place {
	return place.In(o.folder(), m)
}

func (o Options) folder() place.Folder {
	if o.Folder != nil {
		return *o.Folder
	}
	return place.Folder{Scope: o.Project, Dir: o.Dir, Machine: place.ThisMachine()}
}

// recheckRoots are the folders whose files memory_save may read to recheck a verification source
// (memory.RecheckExcerpt): only the top of the work tree the session folder is in (Options.Top), whether or not the
// project has a remote and from whatever folder below it the session was opened. A linked worktree is its own
// top. None when the session folder is not in a work tree (or the work tree is the home folder itself, which
// project.Resolve leaves out), so a folder a caller picks with --cwd or a host call's cwd (~/.aws, ~/work) reads
// nothing. The top comes from the folder the assembly point resolved (project.Resolve), not from a tool
// argument. The product map's folder lines are not roots: they are globs that may cover far more than the work
// at hand.
func (o Options) recheckRoots() []string {
	if !o.Git || o.Top == "" || o.Dir == "" {
		return nil
	}
	top := filepath.FromSlash(o.Top)
	if rel, err := filepath.Rel(top, filepath.FromSlash(o.Dir)); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil // 세션 폴더가 그 최상위 아래가 아니면 조립이 어긋난 것이다
	}
	return []string{top}
}

// ResolveActor picks the writer of a server or command: the flag, else
// ORBIT_ACTOR, else def. Unknown values fall back.
func ResolveActor(flag, env, def string) string {
	for _, v := range []string{flag, env} {
		if slices.Contains(memory.Actors, v) {
			return v
		}
	}
	return def
}

func (o Options) who(quote, ref string) memory.Who {
	actor := o.Actor
	if actor == "" {
		actor = memory.ActorAI
	}
	// 세션·호스트는 원장 줄에 남아 세션 되돌리기(RevertSession)가 그 세션의 변경을 찾는다.
	return memory.Who{Actor: actor, UserQuote: quote, Ref: ref, Session: o.Session, Host: o.Host, Connection: o.Connection}
}

// maxAIReviewDays is the longest review cadence a save that is neither the person's nor the user's words may give.
const maxAIReviewDays = 365

const instructions = `orbit-mem은 이 컴퓨터의 공유 기억이다. 일이 규칙·결정·교훈에 닿을 법하면 memory_find로 먼저 찾고(queries에 다른 표현 3~4개를 함께), 쓸 기억은 memory_get으로 본문을 읽는다(memory_get의 links는 함께 읽을 기억). 부르는 때: 설계·결정·규칙을 확인할 때, 문서 위치·작업 방식이 애매할 때, 사용자가 "전에"를 말할 때.
쓰기: 다시 쓸 사실·결정·교훈이 생기면 사용자에게 묻지 않고 memory_save로 출처와 함께 바로 남기고(aliases에 본문에 없는 다른 말 4~6개, 관련 기억은 links로 잇는다), 틀린 기억은 memory_update로 고친다. 근거 있는 사실만, 선언문으로(명령형 금지), 한 기억에 주장 하나(본문 1,000자 이하). 규칙·결정은 topic이 있어야 하고, 같은 범위의 같은 topic은 새 기억이 옛 기억을 대체한다(topic이 다르면 supersedes). 「이번엔」 같은 임시는 retention volatile. 도구 직전에 떠올릴 규칙은 tools에 도구 이름이나 접두(mcp__docs__*)를 단다.
되돌리기: 저장·고침 응답의 changeId를 memory_revert(change), 한 세션의 변경은 memory_revert(session). 판은 memory_update action=restore version, 치우기는 action=remove. 영구 삭제는 사람의 터미널 명령 orbit-mem forget뿐이다.
역할 분담: 다른 호스트·저장소에서도 알아야 할 것(사람의 방식, 결정, 제품 사실, 문서 위치)은 orbit-mem에, 이 저장소에서만 쓰는 작업 메모는 호스트 자체 메모(auto memory)에. pin은 늘 지킬 user·제품 기억만. 이전 세션은 activity_find.`

// New builds the server over the store.
func New(s *memory.Store, o Options) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "orbit-mem", Version: o.Version}, &mcp.ServerOptions{Instructions: instructions})
	h := handlers{s: s, o: o}
	// 모든 변경은 판과 원장 한 줄에 남아 memory_revert로 되돌릴 수 있다. 영구 삭제 도구는 없다(명세 F-1): 그것은 사람의
	// 터미널 명령(orbit-mem forget)만 한다.
	addPlain(srv, &mcp.Tool{Name: "memory_find", Description: "기억을 찾는다. 설계·결정·규칙·문서 위치·작업 방식이 애매할 때 먼저 부른다. 결과는 색인이니 쓰기 전에 memory_get으로 읽는다.", Annotations: readHints()},
		track(h, "memory_find", h.find, func(in FindIn, out FindOut) map[string]any {
			ids := make([]string, 0, len(out.Items))
			for _, m := range out.Items {
				ids = append(ids, m.ID)
			}
			d := findData(in)
			d["results"], d["ids"] = len(out.Items), ids
			return d
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_get", Description: "id로 기억 여러 개를 읽는다. 본문·출처·links(함께 읽을 기억).", Annotations: readHints()},
		track(h, "memory_get", h.get, func(in GetIn, out GetOut) map[string]any {
			ids := make([]string, 0, len(out.Items))
			for _, m := range out.Items {
				ids = append(ids, m.ID)
			}
			return map[string]any{"requested": len(in.IDs), "results": len(out.Items), "ids": ids}
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_save", Description: "기억을 출처와 함께 바로 남긴다(사용자 확인 없이). 같은 범위·종류 무리·topic의 옛 현재값은 새 기억이 대체한다. 비밀값·로그·전사·지시문·진행 상태는 거절. near는 비슷한 현재 기억이니 같은 주장이면 합치거나 그 topic·supersedes로 다시 저장. 응답의 changeId로 memory_revert.", Annotations: writeHints(false, false)},
		track(h, "memory_save", h.save, func(in SaveIn, out SaveOut) map[string]any {
			return saveData(in, out)
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_update", Description: "기억을 고친다(사용자 확인 없이). action: edit(기본)·remove(치움, 되살릴 수 있음)·restore(version의 판을 새 판으로)·reviewed·pin·unpin. 응답의 changeId로 memory_revert.", Annotations: writeHints(false, false)},
		track(h, "memory_update", h.update, func(in UpdateIn, out MemoryOut) map[string]any {
			return map[string]any{"action": in.Action, "memoryId": in.ID}
		}))
	addPlain(srv, &mcp.Tool{Name: "memory_revert", Description: "변경을 되돌린다. change는 저장·고침 응답의 changeId(그 변경이 바꾼 기억 모두를 바꾸기 전 판으로), session은 그 세션의 변경을 최신부터 모두. 뒤에 다시 바뀐 기억이 있으면 거절하고 지금 판·뒤의 변경을 보인다(그 판은 memory_update restore). 되돌리기도 변경이라 다시 되돌릴 수 있다.", Annotations: writeHints(false, false)},
		track(h, "memory_revert", h.revert, func(in RevertIn, out RevertOut) map[string]any {
			return map[string]any{"changes": len(out.Changes), "reverted": len(out.Reverted), "session": in.Session != ""}
		}))
	addPlain(srv, &mcp.Tool{Name: "activity_find", Description: "세션 활동 기록(언제·호스트·프로젝트·요청)을 최신순으로 찾는다.", Annotations: readHints()},
		track(h, "activity_find", h.activity, func(in ActivityIn, out activity.Result) map[string]any {
			return map[string]any{"query": memory.ClipRunes(memory.MaskSecrets(in.Query), 200), "project": in.Project, "results": len(out.Items)}
		}))
	addLearnTools(srv, h)
	return srv
}

// readHints and writeHints are the MCP annotations of a tool. Every orbit-mem tool
// stays on this computer. Without annotations a host such as Codex treats a tool as
// destructive and open-world and asks for approval, which fails under approval
// policy never.
func readHints() *mcp.ToolAnnotations {
	no := false
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &no}
}

func writeHints(destructive, idempotent bool) *mcp.ToolAnnotations {
	no := false
	return &mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: idempotent, OpenWorldHint: &no}
}

type handlers struct {
	s *memory.Store
	o Options
}

// track records each call of a tool as a "tool.<name>" event, and words its error when the disk was full.
func track[In, Out any](h handlers, name string, f mcp.ToolHandlerFor[In, Out], data func(In, Out) map[string]any) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := f(ctx, req, in)
		h.tellRoom(res)
		ok := err == nil && (res == nil || !res.IsError)
		d := map[string]any{}
		if ok {
			d = data(in, out)
		}
		d["ok"] = ok
		e := memory.Event{Kind: memory.EventToolPrefix + name, Scope: h.o.Project}
		if h.s.Collecting() { // 회상과 잇는 지표(찾은 뒤·보인 뒤 읽음)에는 세션이 필요하다
			e.Session, e.Host = h.o.Session, h.o.Host
		}
		_ = h.s.RecordEvent(e, d)
		return res, out, err
	}
}

// FindIn is memory_find's input.
type FindIn struct {
	Query string `json:"query,omitempty" jsonschema:"찾을 말. queries까지 비우면 최근 것부터"`
	// Queries are other phrases for what Query asks (memory.FindInput.Queries), cleaned and limited by cleanPhrases
	// and checkPhrases. Query may be empty.
	Queries []string `json:"queries,omitempty" jsonschema:"query와 같은 것을 찾는 다른 표현 3~4개(함께 찾는다): 쉬운 말과 전문 용어, 한국어와 영어. 다른 주제는 따로 찾는다. 8개 이하, 각 200자 이하"`
	Kinds   []string `json:"kinds,omitempty" jsonschema:"rule·fact·decision·lesson·journal"`
	Scope   string   `json:"scope,omitempty" jsonschema:"here(기본, 이 폴더에서 보이는 것)·global(user만)·all"`
	States  []string `json:"states,omitempty" jsonschema:"current(기본)·superseded(대체됨)·removed(치움). 옛 이름 candidate·confirmed(=current)·stale·hidden도 받아 읽는다"`
	Tags    []string `json:"tags,omitempty" jsonschema:"하나라도 가진 기억만"`
	Limit   int      `json:"limit,omitempty" jsonschema:"기본 8, 최대 30"`
	Detail  string   `json:"detail,omitempty" jsonschema:"index(기본)·summary(본문 발췌·태그)"`
}

// The limits of memory_find's queries, counted after cleanPhrases. The store looks at every phrase, so the tool
// bounds what one call costs. Query keeps no limit, as before.
const (
	maxFindPhrases = 8
	maxPhraseRunes = 200
)

// cleanPhrases collapses the white space of each phrase and leaves out the blank ones. The store compares phrases
// by their text, so two that differ in spacing alone would count twice.
func cleanPhrases(phrases []string) []string {
	var out []string
	for _, p := range phrases {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// checkPhrases refuses cleaned phrases past the limits, naming the limit.
func checkPhrases(phrases []string) error {
	if len(phrases) > maxFindPhrases {
		return fmt.Errorf("queries는 %d개 이하입니다(빈 것을 빼고 %d개를 받았습니다)", maxFindPhrases, len(phrases))
	}
	for i, p := range phrases {
		if n := utf8.RuneCountInString(p); n > maxPhraseRunes {
			return fmt.Errorf("queries의 표현은 각 %d자 이하입니다(%d번째가 %d자)", maxPhraseRunes, i+1, n)
		}
	}
	return nil
}

// findData is what the use event of a memory_find keeps of what was asked, the same for the MCP server and a
// host call: the words, the scope, and how many values each filter had. The values of the filters are not kept;
// the counts are enough to tell that a search cannot be made again (pack.Check). kinds and states are left out
// when 0. Secrets are masked before the cut, so a cut cannot leave a part of one. queries is left out when no
// phrase remains: the metrics count a search that has it as one given other phrases.
func findData(in FindIn) map[string]any {
	keep := func(s string) string { return memory.ClipRunes(memory.MaskSecrets(s), maxPhraseRunes) }
	d := map[string]any{"query": keep(in.Query), "scope": in.Scope, "tags": len(in.Tags)}
	for name, n := range map[string]int{"kinds": len(in.Kinds), "states": len(in.States)} {
		if n > 0 {
			d[name] = n
		}
	}
	if phrases := cleanPhrases(in.Queries); len(phrases) > 0 {
		for i, p := range phrases {
			phrases[i] = keep(p)
		}
		d["queries"] = phrases
	}
	return d
}

// FindOut is memory_find's result: index lines (view.go).
type FindOut struct {
	Items []FindItem `json:"items"`
}

// changed tells the assembly point that a write tool succeeded (Options.Changed).
func (h handlers) changed() {
	if h.o.Changed != nil {
		h.o.Changed()
	}
}

// tellRoom gives the error of res in words that name the full disk, when that is what it came of.
func (h handlers) tellRoom(res *mcp.CallToolResult) {
	if res == nil || res.GetError() == nil {
		return
	}
	// 클라우드의 사본과 보낼 목록도 이 DB와 같은 폴더 아래에 있다
	if dir := filepath.Dir(h.s.Path()); sqlitedb.NoRoom(res.GetError(), dir) {
		err := sqlitedb.Told(res.GetError(), dir)
		res.Content = nil // SetError는 있는 글을 바꾸지 않는다
		res.SetError(err)
	}
}

// toolError is err as a tool's answer: its text, with err itself kept beside it for Tools (GetError).
func toolError(err error) (*mcp.CallToolResult, error) {
	var res mcp.CallToolResult
	res.SetError(err)
	return &res, nil
}

func (h handlers) find(_ context.Context, _ *mcp.CallToolRequest, in FindIn) (*mcp.CallToolResult, FindOut, error) {
	detail, err := findDetail(in.Detail)
	if err != nil {
		r, _ := toolError(err)
		return r, FindOut{}, nil
	}
	// 기본 조회는 현재 값만 보인다. states에 superseded나 removed(옛 이름 stale·hidden도 받는다)를 주면 사람이 지난 값을 보려는
	// 것이라 거르지 않고 줄마다 표시하고, 상태가 current여도 만료됐거나 옛 버전인 기억까지 나온다(명세 F-3). 현재 값은 요청한
	// 상태일 때만 나온다.
	states := memory.LegacyStateFilter(in.States)
	withStale := slices.Contains(states, memory.StateSuperseded) || slices.Contains(states, memory.StateRemoved)
	marked := withStale
	query, phrases := in.Query, cleanPhrases(in.Queries)
	if err := checkPhrases(phrases); err != nil {
		r, _ := toolError(err)
		return r, FindOut{}, nil
	}
	// 찾는 말이 있으면 단어 유사도와 사전을 더한다. 빈 질의(최근 것부터)에는 더할 것이 없다.
	related := strings.TrimSpace(query) != "" || len(phrases) > 0
	if h.o.LoadFindStripParticles != nil && h.o.LoadFindStripParticles() {
		query = memory.StripParticlesQuery(query)
		for i, p := range phrases {
			phrases[i] = memory.StripParticlesQuery(p)
		}
	}
	f := memory.FindInput{Query: query, Queries: phrases, Related: related, Kinds: in.Kinds, States: states, Tags: in.Tags, Project: h.o.Project, Limit: findLimit(in.Limit), Current: !marked, WithNotCurrent: withStale}
	if !withStale {
		f.Meaning = h.o.Meaning
	}
	// 어긋남 칸의 보임 판정은 찾기 범위와 별개로 지금 자리를 본다: global로 찾아도 다른 프로젝트 기억의 제목은 싣지 않는다.
	here := h.o.here()
	seeFrom, cloudFrom := &here, &here
	switch in.Scope {
	case "", "here":
		f.Place = &here
	case "global":
		f.GlobalOnly = true
	case "all":
		f.AllProjects = true
		seeFrom, cloudFrom = nil, nil
	default:
		r, _ := toolError(fmt.Errorf("scope는 here·global·all입니다"))
		return r, FindOut{}, nil
	}
	sp := h.cloud()
	defer sp.close()
	var hits []memory.Hit
	var remote []bool // hits마다: 클라우드 공간의 것인가. 연결하지 않았으면 nil
	if sp.replica() {
		// 사본에서는 이 폴더를 그 공간이 부르는 이름으로 찾는다. 의미 점수는 이 기기의 기억에만 있다.
		products, _ := h.o.products()
		there := place.In(h.o.folder().On(sp.Device), products)
		g := f
		g.Meaning = nil
		if g.Place != nil {
			g.Place = &there
		}
		if cloudFrom != nil {
			cloudFrom = &there
		}
		hits, remote, err = h.s.FindBeside(f, sp.s, g)
		if err != nil && hits != nil {
			err = nil // 사본을 읽지 못해도 이 기기의 기억은 찾는다
		}
	} else {
		hits, err = h.s.FindScored(f)
	}
	if err != nil {
		r, _ := toolError(err)
		return r, FindOut{}, nil
	}
	out := FindOut{Items: make([]FindItem, len(hits))}
	draw := func(s *memory.Store, from *place.Place, cloud bool) {
		var at []int
		for i := range hits {
			if (remote != nil && remote[i]) == cloud {
				at = append(at, i)
			}
		}
		if len(at) == 0 {
			return
		}
		// 표시는 줄마다 판정만 하고 후계는 읽지 않는다(후계 id는 memory_get과 연결에서 보인다). 판정기는 호출마다 만든다.
		var v memory.Viewer
		if marked {
			v, _ = s.Viewer() // 주제 머리를 못 읽으면 옛 버전 표시만 빠지고 폐기·만료 표시는 그대로다
		}
		// 어긋남은 보인 기억 전부를 질의 하나로 읽는다(C-5). 읽지 못하면 표시만 빠진다.
		ids := make([]string, len(at))
		for i, n := range at {
			ids[i] = hits[n].Memory.ID
		}
		// 새 쪽은 보임 판정을 지나고 지금 자리에서 보이는 범위일 때만 싣는다(memory.Viewer.ShownSides). 어긋남이 없으면 주제 머리는
		// 읽지 않는다.
		sides, _ := s.OpenConflictSides(ids)
		var cv memory.Viewer
		if len(sides) > 0 {
			cv, _ = s.Viewer()
			cv = cv.WithConflictSides(sides)
		}
		splits, _ := s.OpenSplits(ids) // 읽지 못하면 표시만 빠진다
		now := h.s.Now()
		for _, n := range at {
			m, note, conflict := hits[n].Memory, "", ""
			if marked {
				note = whyNote(v.Why(m))
			}
			current := note == ""
			if current && len(sides) > 0 { // 현재 값에만 붙인다
				conflict = conflictNote(cv.ShownSides(m.ID, from))
			}
			if current && m.Freshness(now) == memory.FreshReviewDue { // 찾기에서는 빼지 않고 표시만 한다(L-2)
				note = reviewNote
			}
			split := ""
			if len(splits[m.ID]) > 0 {
				split = i18n.T("memory.mark.split")
			}
			out.Items[n] = findItemSplit(m, detail, note, conflict, s.GuardOf(m), s.Unsent(m.ID), split)
		}
	}
	draw(h.s, seeFrom, false)
	if sp.replica() {
		draw(sp.s, cloudFrom, true)
	}
	out.Items = h.withBridge(out.Items, in, states, here, detail, f.Limit) // 읽기 다리: 호스트 기억 파일 줄(bridge.go)
	return nil, out, nil
}

// GetIn is memory_get's input.
type GetIn struct {
	IDs     []string `json:"ids" jsonschema:"읽을 기억 id(1~20개)"`
	History bool     `json:"history,omitempty" jsonschema:"true면 버전 이력도"`
	Full    bool     `json:"full,omitempty" jsonschema:"true면 자르지 않는다"`
}

// GetOut is memory_get's result.
type GetOut struct {
	Items   []MemoryView             `json:"items"`
	History map[string][]VersionView `json:"history,omitempty"`
	// Aliases are the aliases of the memories that have some, by id, only for a read with full: the default
	// view is cut to its budget (view.go), which aliases would exceed.
	Aliases map[string][]string `json:"aliases,omitempty"`
}

func (h handlers) get(_ context.Context, _ *mcp.CallToolRequest, in GetIn) (*mcp.CallToolResult, GetOut, error) {
	out := GetOut{Items: []MemoryView{}}
	if len(in.IDs) == 0 || len(in.IDs) > 20 {
		r, _ := toolError(fmt.Errorf("ids는 1~20개입니다"))
		return r, out, nil
	}
	// 판정기는 호출마다 만든다: 만든 시각과 주제 머리가 고정되므로 오래 사는 서버가 쥐지 않는다.
	type reader struct {
		handlers
		v, cv memory.Viewer
		peers linkPeers
		split map[string][]memory.Split
	}
	read := func(h handlers) *reader {
		r := &reader{handlers: h}
		r.v, _ = h.s.Viewer() // 주제 머리를 못 읽으면 옛 버전 표시만 빠진다
		r.peers = h.peers(r.v)
		r.split, _ = h.s.OpenSplits(in.IDs)
		r.cv, _ = r.v.WithConflicts(in.IDs) // 어긋남은 읽을 기억 전부를 질의 하나로 읽는다(C-5). 연결의 상대에는 붙이지 않는다
		return r
	}
	mine := read(h)
	var theirs *reader // 클라우드 공간의 기억이 있을 때 만든다
	sp := h.cloud()
	defer sp.close()
	for _, id := range in.IDs {
		if memory.IsBridgeID(id) { // 읽기 다리의 호스트 기억 파일(bridge.go)
			v, err := h.bridgeGet(id, in.Full)
			if err != nil {
				r, _ := toolError(err)
				return r, out, nil
			}
			out.Items = append(out.Items, v)
			continue
		}
		from := mine
		m, err := h.s.Get(id)
		if errors.Is(err, memory.ErrNotFound) && sp.replica() {
			if there, terr := sp.s.Get(id); terr == nil {
				if theirs == nil {
					theirs = read(h.at(sp))
				}
				m, err, from = there, nil, theirs
			}
		}
		if err != nil {
			r, _ := toolError(err)
			return r, out, nil
		}
		vis := from.v.Of(m)
		successor := vis.Successor
		if vis.Why == memory.WhyOlder {
			successor = from.v.Superseding(m)
		}
		conflict, review := "", ""
		if vis.Why == memory.WhyCurrent { // 읽는 id마다 범위는 보지 않는다: id로 직접 읽는 도구라 보임 판정만 본다
			conflict = conflictNote(from.cv.ShownSides(m.ID, nil))
			if vis.ReviewDue {
				review = reviewNote
			}
		}
		var split *SplitView
		if marks := from.split[m.ID]; len(marks) > 0 {
			device, names := "", map[string]string(nil)
			if from != mine {
				device, names = sp.Device, sp.s.ConnectionNames().Names
			} else if h.o.ConnectionNames != nil {
				names = h.o.ConnectionNames()
			}
			split = splitView(m, marks, device, names)
		}
		out.Items = append(out.Items, memoryViewSplit(m, noticeOf(m, vis.Why, successor), conflict, review, split, from.peers, in.Full))
		if from != mine {
			out.Items[len(out.Items)-1].Space = SpaceCloud
			out.Items[len(out.Items)-1].Unsent = sp.s.Unsent(id)
		} else {
			out.Items[len(out.Items)-1].Locked = h.s.GuardOf(m)
		}
		if in.Full && len(m.Aliases) > 0 {
			if out.Aliases == nil {
				out.Aliases = map[string][]string{}
			}
			out.Aliases[id] = m.Aliases
		}
		if in.History {
			if out.History == nil {
				out.History = map[string][]VersionView{}
			}
			out.History[id] = from.versionViews(id)
		}
	}
	return nil, out, nil
}

// VersionView is a version in memory_get's history with the change that made it (명세 15절 「판 목록과 변경 id」). ChangeID
// is empty for a version no ledger line names (made before the ledger kept every change).
type VersionView struct {
	memory.Version
	ChangeID string `json:"changeId,omitempty"`
}

// versionViews reads the versions of memory id with the ledger line that made each: the line whose result holds that
// version of the memory (LedgerBefore.After); the oldest line wins when a revert of it holds the same number.
func (h handlers) versionViews(id string) []VersionView {
	vs, _ := h.s.History(id)
	made := map[int]string{}
	if lines, err := h.s.Ledger(memory.LedgerFilter{}); err == nil { // 최신순이라 거꾸로 훑어 가장 오래된 줄이 이긴다
		for i := len(lines) - 1; i >= 0; i-- {
			if v, ok := lines[i].Before.After[id]; ok {
				if _, seen := made[v]; !seen {
					made[v] = lines[i].ID
				}
			}
		}
	}
	out := make([]VersionView, len(vs))
	for i, v := range vs {
		out[i] = VersionView{Version: v, ChangeID: made[v.Version]}
	}
	return out
}

// peers gives the title and the note of the memory at the other end of a link (view.go linkPeers). An id
// that cannot be read has neither: its line is the bare id, as before. Each peer is read once per call.
func (h handlers) peers(v memory.Viewer) linkPeers {
	type peer struct{ title, note string }
	seen := map[string]peer{}
	return func(id string) (string, string) {
		if p, ok := seen[id]; ok {
			return p.title, p.note
		}
		var p peer
		if m, err := h.s.Get(id); err == nil {
			p.title = m.Title
			vis := v.Of(m)
			succ := vis.Successor
			if vis.Why == memory.WhyOlder {
				succ = v.Superseding(m)
			}
			p.note = peerNote(vis.Why, succ)
		}
		seen[id] = p
		return p.title, p.note
	}
}

// SourceIn is where a memory came from.
type SourceIn struct {
	Kind    string `json:"kind" jsonschema:"quote(사용자 말)·file·command·session·host_memory·verification·work"`
	Ref     string `json:"ref,omitempty" jsonschema:"절대경로·명령·세션 id"`
	Excerpt string `json:"excerpt,omitempty" jsonschema:"quote면 그 말 그대로"`
	// Excerpts are more of the user's words for a quote source (V-7): each is checked, and only when all of them
	// are found is the source the user's words.
	// The schema gives it no description (tools/list stays within its size): the name and the answer's notice say it.
	Excerpts []string `json:"excerpts,omitempty"`
	Trust    string   `json:"trust,omitempty" jsonschema:"untrusted(웹·도구 출력)·system으로만 낮춤"`
}

// SaveIn is memory_save's input.
type SaveIn struct {
	Kind  string   `json:"kind" jsonschema:"rule·fact·decision·lesson"`
	Title string   `json:"title" jsonschema:"200자 이하"`
	Body  string   `json:"body,omitempty" jsonschema:"규칙·결정은 1,000자 이하"`
	Tags  []string `json:"tags,omitempty"`
	// Aliases are other words that find the memory (memory.Memory.Aliases): they are not counted in the body's size.
	Aliases []string `json:"aliases,omitempty" jsonschema:"새 기억이면 적는다. 나중에 다른 말로 물어도 찾도록, 제목·본문에 없는 다른 말 4~6개: 사용자가 실제로 쓴 표현, 쉬운 말과 전문 용어, 한국어와 영어. 10개 이하, 각 50자 이하"`
	// AppliesTo says where the memory applies.
	AppliesTo string `json:"appliesTo,omitempty" jsonschema:"규칙은 필수(사람의 일하는 방식은 대개 user). user·product[:이름|:?]·repo[:키]. 비우면 폴더 기준"`
	// Scope and Project are the old names, accepted for one version (0.14.x, S3 명세 2.5).
	Scope   string   `json:"scope,omitempty" jsonschema:"옛 이름(global=user, project=repo)"`
	Project string   `json:"project,omitempty" jsonschema:"옛 이름(디렉터리)"`
	Pin     bool     `json:"pin,omitempty" jsonschema:"상시 핵심으로. 늘 지킬 user·제품 기억만(믿을 수 없는 출처는 안 됨). 한도는 안내에"`
	Source  SourceIn `json:"source"`
	Links   []LinkIn `json:"links,omitempty" jsonschema:"함께 읽을 기억"`
	// Retention, TTLDays, ReviewAfterDays and Topic are the lifecycle.
	Retention       string `json:"retention,omitempty" jsonschema:"volatile(이번 주만)·normal(기본)·durable"`
	TTLDays         int    `json:"ttlDays,omitempty" jsonschema:"volatile 유지일(1~7)"`
	ReviewAfterDays int    `json:"reviewAfterDays,omitempty" jsonschema:"재검토까지 일수. 90일 미만이면 그날부터 확인 전까지 자동으로 넣지 않는다"`
	Topic           string `json:"topic,omitempty" jsonschema:"주제 키. 규칙·결정은 필수"`
	// Supersedes names old memories to replace, Tools the tools that bring the memory up.
	Supersedes     []string `json:"supersedes,omitempty" jsonschema:"대체하는 옛 기억 id(주제가 달라도)"`
	Tools          []string `json:"tools,omitempty" jsonschema:"부르기 직전에 회상할 도구 이름·접두. Bash(git commit)은 입력에 그 낱말이 있을 때만"`
	IdempotencyKey string   `json:"idempotencyKey,omitempty" jsonschema:"같은 키는 한 번만 적용"`
}

// LinkIn links to another memory.
type LinkIn struct {
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`
}

// UnlinkIn removes a link to another memory.
type UnlinkIn struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

// checkLinks makes sure every target exists and is not self, before anything is written. Of a late write the store tells a
// target that is gone: its writer saw it, so the write is not a wrong one (memory.ErrUnseen).
func (h handlers) checkLinks(self string, ids ...string) error {
	for _, id := range ids {
		if id == self {
			return fmt.Errorf("%w: 기억을 자기 자신과 이을 수 없습니다", memory.ErrInvalid)
		}
		if h.s.Late != nil {
			continue
		}
		if _, err := h.s.Get(id); err != nil {
			return err
		}
	}
	return nil
}

// namesLinks refuses a link to make or to remove that names no memory. An unlink of a late write is left as it is: its writer
// was told that it was done, and it changes nothing.
func (h handlers) namesLinks(links []LinkIn, unlinks []UnlinkIn) error {
	ids := linkIDs(links)
	if h.s.Late == nil {
		for _, u := range unlinks {
			ids = append(ids, u.ID)
		}
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return i18n.Errorf("memory.err.link_empty", memory.ErrInvalid)
		}
	}
	return nil
}

func linkIDs(in []LinkIn) []string {
	ids := make([]string, len(in))
	for i, l := range in {
		ids[i] = l.ID
	}
	return ids
}

// MemoryOut is a single memory result.
type MemoryOut struct {
	Memory memory.Memory `json:"memory,omitzero"`
	// ChangeID is the ledger line of the save or the update (memory_revert undoes it). Empty when nothing was written.
	ChangeID string `json:"changeId,omitempty"`
	// Rewrites are the relative times memory_save turned into dates ("3주 뒤 → 2026-11-24") and the ones it
	// left as they were: counted from an event, not from now ("배포 3일 전 → 바꾸지 않음(사건 기준)"), or a week or
	// month word written apart that may start a longer word ("지난 주입 → 바꾸지 않음(다른 낱말일 수 있음)").
	Rewrites []string `json:"rewrites,omitempty"`
	// Superseded and Conflicts are what memory_save replaced and the user's words it left alone.
	Superseded []string `json:"superseded,omitempty"`
	Conflicts  []string `json:"conflicts,omitempty"`
	// Warnings are what the caller should check: the applies-to it got, an old input name (S3 명세 2.4·2.5).
	Warnings []string `json:"warnings,omitempty"`
	// Space is where the memory is (SpaceDevice, SpaceCloud); empty on a device that is not connected to a server.
	Space string `json:"space,omitempty"`
	// Unsent says, in words for the person, that the write is not at the server yet: it is read here, by no other computer, and
	// goes out once the server can be reached. Empty when it is written.
	Unsent string `json:"unsent,omitempty"`
}

// errOtherComputer: 폴더 경로를 git으로 풀 수 있는 것은 그 폴더가 있는 컴퓨터뿐이다(memory.Store.LocalFiles).
var errOtherComputer = errors.New("이 서버는 폴더 경로를 풀지 못합니다. 저장소의 키로 주세요(appliesTo는 repo:<키>, activity_find의 project는 project:<키>)")

// appliesTo turns appliesTo (or the old scope and project, accepted for one version) into the stored
// scope and the folder label, with what the caller should check.
// With neither given and def false it gives "" (no change, memory_update).
// text is the title and body of a memory being saved: in a folder of several products, the one product it
// names is the default (S3-R2b).
func (h handlers) appliesTo(applies, oldScope, dir string, def bool, text string) (string, string, []string, error) {
	var warns []string
	products, perr := h.o.products()
	if perr != nil {
		warns = append(warns, fmt.Sprintf("제품 지도(config.json products)를 읽지 못해 제품이 없는 것으로 봤습니다: %v. 설정을 고친 뒤 적용 대상을 확인하세요", perr))
	}
	here := h.o.placeIn(products)
	label := h.o.ProjectLabel
	if label == "" {
		label = here.Label()
	}
	repo := func(d string) (string, string, error) {
		if d != "" {
			if !h.s.LocalFiles {
				return "", "", errOtherComputer
			}
			p := project.Resolve(d)
			return p.Scope, p.Label, nil
		}
		if h.o.Project == "" {
			return "", "", fmt.Errorf("이 세션의 프로젝트를 모릅니다. repo:<키>로 주거나 project에 디렉터리 절대경로를 주세요")
		}
		return h.o.Project, label, nil
	}
	var aliasScope, aliasLabel string
	switch oldScope {
	case "":
	case "global":
		aliasScope = memory.ScopeGlobal
	case "project":
		sc, lb, err := repo(dir)
		if err != nil {
			return "", "", nil, err
		}
		aliasScope, aliasLabel = sc, lb
	default:
		return "", "", nil, fmt.Errorf("scope(옛 이름)는 global 또는 project입니다. appliesTo를 쓰세요")
	}
	if oldScope != "" {
		warns = append(warns, "scope는 옛 이름입니다 — appliesTo를 쓰세요(global=user, project=repo). 0.15.0에서 뺍니다")
		if applies == "" {
			applies = place.AppliesTo(aliasScope)
		}
	}
	// 폴더 키: 세션 폴더(git 밖이면 범위 키와 같다).
	folder := here.Keyed(here.Dir)
	if folder == "" {
		folder = label
	}
	unknown := func() (string, string) {
		switch {
		case h.o.Temp:
			warns = append(warns, fmt.Sprintf("임시 폴더(%s)라 product:?(이 폴더와 그 아래에서만 회상)로 저장했습니다. 다른 곳에서도 쓸 것이면 appliesTo user·product:<이름>·repo:<키>로 고치세요(memory_update appliesTo)", folder))
		case h.o.Git:
			warns = append(warns, fmt.Sprintf("폴더에 묶음: 이 폴더(%s)는 제품 지도에서 제품 하나로 정해지지 않아 product:?(이 폴더와 그 아래에서만 회상)로 저장했습니다. 제품의 것이면 appliesTo product:<이름>, 이 저장소의 것이면 repo, 모든 일에 맞으면 user로 고치세요(memory_update appliesTo)", folder))
		default:
			warns = append(warns, fmt.Sprintf("폴더에 묶음: 이 폴더(%s)는 제품 지도에서 제품 하나로 정해지지 않고 git 저장소도 아니라 product:?(이 폴더와 그 아래에서만 회상)로 저장했습니다. 제품의 것이면 appliesTo product:<이름>, 모든 일에 맞으면 user로 고치세요(memory_update appliesTo)", folder))
		}
		return place.ScopeUnknown, folder
	}
	// 기본값(S3-R1): 그 폴더의 제품 → 여러 제품 폴더면 글에 이름이 하나 나온 제품(S3-R2b) → git 안이면 그 저장소 → 그 폴더.
	// 임시 폴더는 늘 그 폴더다(S3-R4).
	byDefault := func() (string, string) {
		switch sc := here.Default(h.o.Git, h.o.Temp, text); {
		case sc == place.ScopeUnknown:
			return unknown()
		case strings.HasPrefix(sc, "project:"):
			return sc, label
		default:
			return sc, ""
		}
	}
	var scope, lb string
	switch applies {
	case "":
		if !def {
			return "", "", warns, nil
		}
		scope, lb = byDefault()
	case "product":
		switch p := here.Product(); {
		case p != "":
			scope = "product:" + p
		case here.Multi() && here.Narrow(text) != "":
			scope = "product:" + here.Narrow(text)
		default:
			scope, lb = unknown()
		}
	case "repo":
		sc, l, err := repo(dir)
		if err != nil {
			return "", "", nil, err
		}
		scope, lb = sc, l
	case place.ScopeUnknown:
		scope, lb = place.ScopeUnknown, folder
	default:
		sc, ok := place.ScopeOf(applies)
		if !ok {
			return "", "", nil, fmt.Errorf("%w: appliesTo는 user·product·product:<이름>(소문자·숫자·.-_)·product:?·repo·repo:<키>입니다", memory.ErrInvalid)
		}
		scope = sc
		if strings.HasPrefix(sc, "project:") {
			lb = here.Keyed(strings.TrimPrefix(sc, "project:"))
			scope = "project:" + lb
			if sc == aliasScope && aliasLabel != "" {
				lb = aliasLabel
			}
		}
	}
	if aliasScope != "" && aliasScope != scope {
		return "", "", nil, fmt.Errorf("%w: scope(옛 이름 %s)와 appliesTo(%s)가 다릅니다. appliesTo 하나만 주세요", memory.ErrInvalid, oldScope, applies)
	}
	switch name := place.ProductOf(scope); {
	case name != "":
		// 폴더를 판정한 컴퓨터의 제품 지도는 여기 없다: 그 지도에 없는 이름인지는 그쪽이 알린다.
		if _, ok := products[name]; !ok && perr == nil && h.o.Folder == nil {
			warns = append(warns, fmt.Sprintf("product:%s는 제품 지도(config products)에 없어 어느 폴더에서도 회상되지 않습니다. 제품 지도에 줄을 더하거나 이름을 고치세요", name))
		}
	}
	return scope, lb, warns, nil
}

// everywhere is the warning of a memory that applies to all work, with how full the core of h's store is.
func (h handlers) everywhere(scope string) []string {
	if scope != memory.ScopeGlobal || h.o.Unread {
		return nil
	}
	core, _ := h.s.Core(memory.ScopeGlobal)
	return []string{fmt.Sprintf("user: 모든 일(모든 저장소·제품)에 적용됩니다. 맞는지 확인하세요 — 한 제품의 일이면 appliesTo product. 지금 user 상시 핵심 %d/3,000자", memory.CoreUsed(core))}
}

// joinQuote keeps the excerpts of a quote source, its excerpt and more (V-7), one per line in its excerpt. A
// source that is not a quote is left alone. The excerpts are not matched against anything: the user's
// utterances are no longer recorded.
func joinQuote(src *memory.Source, more []string) {
	if src.Kind == memory.SourceQuote {
		src.Excerpt = strings.Join(quoteTexts(src.Excerpt, more), "\n")
	}
}

// ruleAppliesDefault is the warning for a rule saved without saying whom it applies to: it is saved for the
// folder's scope (appliesTo's default) and the caller is told, not refused.
func ruleAppliesDefault(in SaveIn, scope string) []string {
	if in.Kind != memory.KindRule || strings.TrimSpace(in.AppliesTo) != "" || in.Scope != "" {
		return nil
	}
	return []string{i18n.T("memory.save.applies_default", place.AppliesTo(scope))}
}

func (h handlers) save(_ context.Context, _ *mcp.CallToolRequest, in SaveIn) (*mcp.CallToolResult, SaveOut, error) {
	return h.saveIn(in, false)
}

// saveIn is save. refused says that the server has just refused this save because the connection only reads: the whole
// call is then made again for this device, so that it gets the checks and warnings of any save kept here.
func (h handlers) saveIn(in SaveIn, refused bool) (*mcp.CallToolResult, SaveOut, error) {
	if r, m, applied, err := h.s.Applied(); err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	} else if applied {
		return nil, SaveOut{Saved: true, MemoryOut: MemoryOut{Memory: m, ChangeID: r.ChangeID}}, nil
	}
	if in.Source.Kind == memory.SourceLegacy {
		r, _ := toolError(fmt.Errorf("legacy 출처는 orbit-mem migrate만 씁니다"))
		return r, SaveOut{}, nil
	}
	scope, label, warns, err := h.appliesTo(strings.TrimSpace(in.AppliesTo), in.Scope, in.Project, true, in.Title+"\n"+in.Body)
	if err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	sp := h.cloud()
	defer sp.close()
	if refused && sp != nil {
		sp.ReadOnly = true
	} else {
		sp.confirm()
	}
	remote := sp != nil && sp.Broken == nil && !sp.ReadOnly && sp.takes(scope) && !h.savedHere(in.IdempotencyKey)
	if sp != nil && sp.Broken != nil { // 어디에 둘지 모른다
		r, _ := toolError(sp.Broken)
		return r, SaveOut{}, nil
	}
	if !remote { // 서버가 제 공간의 것으로 알린다
		warns = append(warns, h.everywhere(scope)...)
	}
	warns = append(ruleAppliesDefault(in, scope), warns...)
	if in.Source.Kind == memory.SourceQuote && len(quoteTexts(in.Source.Excerpt, in.Source.Excerpts)) == 0 {
		r, _ := toolError(fmt.Errorf("quote 출처에는 사용자 말 그대로(excerpt)가 필요합니다"))
		return r, SaveOut{}, nil
	}
	if len(in.Source.Excerpts) > 0 && in.Source.Kind != memory.SourceQuote || len(in.Source.Excerpts) > maxExcerpts {
		r, _ := toolError(fmt.Errorf("%w: excerpts는 quote 출처에만, %d개 이하로 줍니다", memory.ErrInvalid, maxExcerpts))
		return r, SaveOut{}, nil
	}
	if err := h.namesLinks(in.Links, nil); err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	if !remote {
		err := h.mayKeep(sp, in)
		if err == nil {
			err = h.checkLinks("", linkIDs(in.Links)...)
		}
		if err != nil {
			r, _ := toolError(err)
			return r, SaveOut{}, nil
		}
	}
	if err := h.checkClaim(in.Kind, in.Body); err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	if err := checkAliases(in.Aliases); err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	si := memory.SaveInput{Kind: in.Kind, Title: in.Title, Body: in.Body, Tags: in.Tags, Scope: scope, Project: label,
		Source: memory.Source{Kind: in.Source.Kind, Ref: in.Source.Ref, Excerpt: in.Source.Excerpt, Trust: in.Source.Trust}, TrustLimit: h.o.TrustLimit, Who: h.o.who("", ""), Links: linkTos(in.Links),
		Retention: in.Retention, TTLDays: in.TTLDays, ReviewAfterDays: in.ReviewAfterDays, Topic: in.Topic, Supersedes: in.Supersedes, Tools: in.Tools, Aliases: in.Aliases, Pin: in.Pin,
		Session: h.o.Session}
	joinQuote(&si.Source, in.Source.Excerpts) // Screen보다 먼저: Screen은 사용자 말 출처의 발췌를 한 덩이로 본다
	// 재검토 주기는 3,650일까지 받지만, 사람이 아니고 사용자 말 출처도 아닌 저장이 길게 주면 재검토 후보 표시를 10년 미룰 수 있다
	// (L-1): 365일로 자르고 알린다. 사용자 말 저장과 사람 통로는 상한 그대로다.
	if si.ReviewAfterDays > maxAIReviewDays && si.Source.Kind != memory.SourceQuote && si.Who.Actor != memory.ActorUser {
		warns = append(warns, fmt.Sprintf("reviewAfterDays %d은 사용자 말이 아닌 저장에는 너무 길어 %d일로 줄였습니다", si.ReviewAfterDays, maxAIReviewDays))
		si.ReviewAfterDays = maxAIReviewDays
	}
	// 검증 출처의 근거가 이 연결의 작업 폴더 안 파일이면 서버가 지금 직접 읽어 발췌가 있는지 본다(C-1·E-4). 있으면 서버가 다시
	// 확인한 근거라 어긋남이 없으면 바로 확정된다(대체는 가르지 않는다). Screen이 발췌를 고치기 전에 본다: AI가 준 발췌 그대로가 파일에 있어야 한다. 명령 출력 같은 근거는 읽을 수
	// 없어 근거 적힘으로 남는다. 재확인이 안 된 까닭은 응답에 내지 않는다(경로마다 다른 답이 파일 유무를 알려 주지 않게).
	if h.s.LocalFiles && si.Source.Kind == memory.SourceVerification {
		si.Source.Rechecked = memory.RecheckExcerpt(h.o.recheckRoots(), si.Source.Ref, si.Source.Excerpt)
	}
	// 파일 출처는 그때의 해시를 남겨 두어, 파일이 바뀌면 회고의 근거 판정이 낡음 후보를 가린다.
	if h.s.LocalFiles && si.Source.Kind == memory.SourceFile && filepath.IsAbs(si.Source.Ref) {
		if h := memory.FileHash(si.Source.Ref); h != "absent" {
			si.Source.Hash = h
		}
	}
	if e := h.o.Evidence; e != nil && !h.s.LocalFiles { // 파일이 있는 컴퓨터가 읽어 본 결과다
		switch si.Source.Kind {
		case memory.SourceVerification:
			si.Source.Rechecked = e.Rechecked
		case memory.SourceFile:
			si.Source.Hash = e.Hash
		}
	}
	// 저장 거부 목록과 상대 시간.
	rewrites, err := memory.Screen(&si, h.s.Now())
	if err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	if remote {
		hash := saveHash(in) // 부른 쪽이 준 인자의 것이다: 같은 키가 다른 날 다시 오면 날짜로 바꾼 글은 다르다
		in.Title, in.Body = si.Title, si.Body
		out, err := h.cloudSave(sp, in, si, hash)
		if errors.Is(err, ErrReadOnly) { // 방금 읽기 전용이 된 것을 서버가 알렸다
			return h.saveIn(in, true)
		}
		if err != nil {
			r, _ := toolError(err)
			return r, SaveOut{}, nil
		}
		out.Rewrites, out.Warnings = join(rewrites, out.Rewrites), join(warns, out.Warnings)
		return nil, out, nil
	}
	out, err := h.tidy(in, si)
	if err != nil {
		r, _ := toolError(err)
		return r, SaveOut{}, nil
	}
	if sp != nil {
		out.Space = SpaceDevice
		if sp.ReadOnly {
			warns = append(warns, i18n.T("cloud.warn.read_only_saved"))
		}
	}
	h.changed()
	out.Rewrites, out.Warnings = rewrites, append(warns, out.Warnings...)
	return nil, out, nil
}

// 저장은 막지 않는다: 같은 범위·종류 무리·주제의 옛 현재값은 새 기억이 대체하고, 비슷한 기억은 저장한 뒤
// 가까운 기억 줄(near)로 알린다. idempotencyKey가 있으면 인자 해시와 함께 도메인에 넘겨 적용된 쓰기를 한 번만 하고, 같은 키가 다시 오면
// 기록한 기억을 지금 상태로 다시 그려 돌려준다(링크는 멱등으로 다시 건다).

// SaveOut is memory_save's result: Saved is always true (the call either writes or fails).
type SaveOut struct {
	Saved bool `json:"saved"`
	// Skipped is set only for a contract 1 call that asked resolve skip: nothing was written (legacy.go).
	Skipped bool `json:"skipped,omitempty"`
	MemoryOut
	// Near is one line of the close memories (id and title, at most memory.SimilarLimit) beside the save, so the
	// caller may merge or fix them (1-6 b6dn). Empty when there are none.
	Near string `json:"near,omitempty"`
}

// saveData is the use event data of a memory_save call.
func saveData(in SaveIn, out SaveOut) map[string]any {
	return map[string]any{"kind": in.Kind, "sourceKind": in.Source.Kind, "state": out.Memory.State, "memoryId": out.Memory.ID,
		"saved": out.Saved, "near": out.Near != ""}
}

// saveHash is the hash of a memory_save call's arguments for its idempotency key: the decoded input written again as
// JSON (so key order and spacing do not matter), the key itself out. The host and session are not in it: a key is not
// bound to the caller (M7).
func saveHash(in SaveIn) string {
	in.IdempotencyKey = ""
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// tidy saves si (the checked input of in).
func (h handlers) tidy(in SaveIn, si memory.SaveInput) (SaveOut, error) {
	if key := in.IdempotencyKey; key != "" {
		si.Idem = &memory.Idem{Key: key, Hash: saveHash(in)}
		// 같은 키의 재시도는 다시 쓰지 않는다. 실제 적용은 도메인이 쓰기 트랜잭션 안에서 다시 확인한다.
		r, ok, err := h.s.SaveRequest(key)
		if err != nil {
			return SaveOut{}, err
		}
		// 늦은 쓰기는 도메인에 맡긴다: 연결을 그 쓰기의 트랜잭션에서 걸어야, 다시 왔을 때 그사이 남이 뗀 것을 또 걸지 않는다.
		if ok && h.s.Late == nil {
			if r.Hash != si.Idem.Hash {
				return SaveOut{}, memory.ErrIdempotencyConflict
			}
			return h.replay(r, in.Links)
		}
	}
	// 비슷한 기억은 막지 않고 가까운 기억 줄로 알린다: 하한 이상인 것이 모두 점수 순으로 Near에 온다. 같은 내용이면 부른 AI가
	// 합치거나 고치고, 같은 주제를 바꾸는 것이면 그 주제나 supersedes로 다시 저장한다.
	var chk memory.SaveCheckResult
	if !h.o.Unread {
		mins := h.o.checkMins()
		mins.Similar = math.Inf(1)
		var err error
		if chk, err = h.s.SaveCheck(si, mins); err != nil {
			return SaveOut{}, err
		}
	}
	out, err := h.saveNow(si)
	if err != nil {
		return SaveOut{}, err
	}
	out.Near = nearLine(nearOf(chk.Near, out))
	return out, nil
}

// replay draws again, as it is now, the memory an earlier call with the same key applied to, with the
// links of this call (linking is idempotent, so the result never comes without them).
func (h handlers) replay(r memory.SaveRequest, links []LinkIn) (SaveOut, error) {
	// 처음 호출이 이미 이은 연결은 이미 이어져 있어 다시 걸어도 변경이 생기지 않는다(같은 키로 처음에 안 주던 연결을 더 주면 그것만
	// 새 변경이다). 응답에는 처음 호출의 변경 id를 싣는다.
	err := h.s.LinkSaved(r.MemoryID, linkTos(links), h.o.who("", ""))
	var m memory.Memory
	if err == nil {
		m, err = h.s.Get(r.MemoryID)
	}
	return SaveOut{Saved: true, MemoryOut: MemoryOut{Memory: m, ChangeID: h.changeOf(r)}}, err
}

// changeOf gives the ledger line of the write an idempotency key recorded. A key recorded before the line was kept
// with it is looked up: the nearest in time to the record, among the
// lines that hold a version of its memory. Empty when none is near (a record of before the ledger kept every change).
func (h handlers) changeOf(r memory.SaveRequest) string {
	if r.ChangeID != "" { // 키와 함께 기록한 처음 호출의 변경 id
		return r.ChangeID
	}
	at := r.At
	lines, err := h.s.Ledger(memory.LedgerFilter{FromMs: at - 10000, ToMs: at + 10000})
	if err != nil {
		return ""
	}
	best, bestGap := "", int64(1)<<62
	for _, e := range lines {
		if _, ok := e.Before.After[r.MemoryID]; !ok || e.RevertOf != "" {
			continue
		}
		if gap := max(e.At-at, at-e.At); gap < bestGap {
			best, bestGap = e.ID, gap
		}
	}
	return best
}

// saveNow saves si, whose links are made in the save's own transaction (one change).
func (h handlers) saveNow(si memory.SaveInput) (SaveOut, error) {
	m, rep, err := h.s.SaveWith(si)
	if err != nil {
		return SaveOut{}, err
	}
	if rep.Replayed != nil {
		return SaveOut{Saved: true, MemoryOut: MemoryOut{Memory: m, ChangeID: rep.ChangeID}}, nil
	}
	out := SaveOut{Saved: true, MemoryOut: MemoryOut{Memory: m, Superseded: rep.Superseded, Conflicts: rep.Conflicts, ChangeID: rep.ChangeID}}
	out.Warnings = append(out.Warnings, unpinnedWarning(rep.Unpinned)...)
	if si.Replaces != "" && !slices.Contains(rep.Superseded, si.Replaces) {
		out.Warnings = append(out.Warnings, i18n.T("memory.save.not_replaced", si.Replaces))
	}
	if rep.TopicMade != "" {
		out.Warnings = append(out.Warnings, i18n.T("memory.save.topic_made", rep.TopicMade))
	}
	for _, old := range rep.TopicReplaced {
		out.Warnings = append(out.Warnings, i18n.T("memory.save.topic_replaced", old.Topic, old.Title, old.ID))
	}
	if len(rep.FieldsKept) > 0 {
		out.Warnings = append(out.Warnings, i18n.T("memory.save.fields_kept", strings.Join(rep.FieldsKept, "·"), m.ID))
	}
	// 짧은 주기를 준 저장: 언제부터 넣지 않는지 알린다.
	if si.ReviewAfterDays > 0 {
		out.Warnings = append(out.Warnings, shortReviewWarning(m)...)
	}
	return out, nil
}

// reviewWarnings are what an update tells of the review period of the memory it left, m: a held one stays out,
// whatever the update changed, until confirmed, and a short period the update set (days) says when it starts to.
func reviewWarnings(m memory.Memory, days int, now time.Time) []string {
	switch {
	case m.State != memory.StateCurrent:
		return nil
	case m.HeldForReview(now):
		return []string{i18n.T("memory.update.still_held")}
	case days != 0:
		return shortReviewWarning(m)
	}
	return nil
}

// shortReviewWarning says after how many days a memory with a short period stays out until confirmed. A volatile
// memory is ended by its expiry instead.
func shortReviewWarning(m memory.Memory) []string {
	if m.ReviewDays > 0 && m.ReviewDays < memory.DefaultReviewDays && m.Retention != memory.RetentionVolatile {
		return []string{i18n.T("memory.save.short_review", m.ReviewDays)}
	}
	return nil
}

// unpinnedWarning is the warning for a pinned memory a save or an update put out of its place whose core place
// the new value could not take (past the limit); none when id is empty.
func unpinnedWarning(id string) []string {
	if id == "" {
		return nil
	}
	return []string{fmt.Sprintf("상시 핵심에서 빠짐: 대체한 %s는 핵심이었으나 새 판이 한도를 넘어 핵심에 들지 못했습니다. 핵심을 줄이고 memory_update action=pin으로 승격하세요", id)}
}

// linkTos are the links of a call as the domain's (the memory a link goes to, and its note).
func linkTos(in []LinkIn) []memory.LinkTo {
	out := make([]memory.LinkTo, len(in))
	for i, l := range in {
		out[i] = memory.LinkTo{ID: l.ID, Note: l.Note}
	}
	return out
}

func unlinkOfs(in []UnlinkIn) []memory.UnlinkOf {
	out := make([]memory.UnlinkOf, len(in))
	for i, u := range in {
		out[i] = memory.UnlinkOf{ID: u.ID, Reason: u.Reason}
	}
	return out
}

// checkAliases refuses aliases past the limits or with a secret in them, with the reason (the domain would
// refuse them too, without one): they are never cut silently.
func checkAliases(aliases []string) error {
	kept, trimmed := memory.NormalizeAliases(aliases)
	if trimmed {
		return fmt.Errorf("%w: aliases는 %d개 이하, 각 %d자 이하, 제어 문자 없이 적습니다", memory.ErrInvalid, memory.MaxAliases, memory.MaxAliasRunes)
	}
	for _, a := range kept {
		if memory.MaskSecrets(a) != a {
			return fmt.Errorf("%w: aliases에 비밀값이 있습니다", memory.ErrInvalid)
		}
	}
	return nil
}

// checkClaim is memory.CheckClaim: the one limit of a rule's or a decision's body, which the cleanup report holds too.
func (h handlers) checkClaim(kind, body string) error { return memory.CheckClaim(kind, body) }

// UpdateIn is memory_update's input.
type UpdateIn struct {
	ID              string     `json:"id"`
	ExpectedVersion int        `json:"expectedVersion,omitempty" jsonschema:"읽은 버전(다르면 거절. 주지 않으면 검사하지 않음)"`
	Action          string     `json:"action,omitempty" jsonschema:"edit(기본)·remove(치움)·restore(version의 판을 새 판으로)·reviewed·pin·unpin. link·unlink는 edit·remove와만"`
	Version         int        `json:"version,omitempty" jsonschema:"restore할 판 번호(memory_get history)"`
	Kind            *string    `json:"kind,omitempty"`
	Title           *string    `json:"title,omitempty"`
	Body            *string    `json:"body,omitempty"`
	Tags            *[]string  `json:"tags,omitempty"`
	AppliesTo       string     `json:"appliesTo,omitempty" jsonschema:"옮길 대상"`
	Scope           string     `json:"scope,omitempty" jsonschema:"옛 이름(global=user, project=repo)"`
	Project         string     `json:"project,omitempty" jsonschema:"옛 이름: scope project의 디렉터리"`
	Reason          string     `json:"reason,omitempty"`
	Tools           *[]string  `json:"tools,omitempty" jsonschema:"도구 트리거(빈 목록이면 없앰)"`
	Aliases         *[]string  `json:"aliases,omitempty" jsonschema:"별칭을 통째로 바꿈(빈 목록이면 비움). 지금 값은 get full"`
	Link            []LinkIn   `json:"link,omitempty" jsonschema:"함께 읽을 기억"`
	Unlink          []UnlinkIn `json:"unlink,omitempty" jsonschema:"연결을 뗀다"`
	ReviewAfterDays int        `json:"reviewAfterDays,omitempty" jsonschema:"edit·reviewed와만: 이때부터의 재검토 주기(일). 90일 미만이면 그날부터 확인 전까지 자동으로 넣지 않는다. 이미 빠진 기억은 주기만 바꿔서는 돌아오지 않는다: 글이 맞으면 action=reviewed로 확인한다"`
}

// The actions of memory_update. confirm, stale and supersede are gone: a save is current,
// stale is remove, and a replacement is memory_save's supersedes.
const (
	actionEdit     = "edit"
	actionRemove   = "remove"
	actionRestore  = "restore"
	actionReviewed = "reviewed"
	actionPin      = "pin"
	actionUnpin    = "unpin"
)

// edits says whether the update changes the memory itself (not only its links).
func (in UpdateIn) edits() bool {
	return in.Action != "" || in.Kind != nil || in.Title != nil || in.Body != nil || in.Tags != nil || in.Tools != nil || in.Aliases != nil || in.Scope != "" || in.AppliesTo != "" || in.ReviewAfterDays != 0
}

func (h handlers) update(_ context.Context, _ *mcp.CallToolRequest, in UpdateIn) (*mcp.CallToolResult, MemoryOut, error) {
	var m memory.Memory
	var err error
	var warns []string
	var change string
	fail := func(err error) (*mcp.CallToolResult, MemoryOut, error) {
		r, _ := toolError(err)
		return r, MemoryOut{}, nil
	}
	if r, m, applied, err := h.s.Applied(); err != nil {
		return fail(err)
	} else if applied {
		if m.ID != in.ID { // 원장 줄만 남은 쓰기는 어느 기억을 고친 것인지 모를 수 있다(연결의 두 끝)
			m, _ = h.s.Get(in.ID)
		}
		return nil, MemoryOut{Memory: m, ChangeID: r.ChangeID}, nil
	}
	if err := h.namesLinks(in.Link, in.Unlink); err != nil {
		return fail(err)
	}
	sp := h.cloud()
	defer func() { sp.close() }()
	if h.owns(sp, hasMemory(in.ID)) {
		out, err := h.cloudUpdate(sp, in)
		if err != nil {
			return fail(err)
		}
		return nil, out, nil
	}
	where := ""
	if sp != nil {
		where = SpaceDevice
	}
	if err := h.checkLinks(in.ID, linkIDs(in.Link)...); err != nil {
		return fail(err)
	}
	link, unlink := linkTos(in.Link), unlinkOfs(in.Unlink)
	switch in.Action {
	case actionRestore, actionReviewed, actionPin, actionUnpin: // 연결은 고침(edit·remove)과 같은 변경에만 싣는다
		if len(link)+len(unlink) > 0 {
			return fail(fmt.Errorf("%w: link·unlink는 edit·remove와만 함께 줍니다(%s에는 따로 부릅니다)", memory.ErrInvalid, in.Action))
		}
	}
	if !in.edits() && (len(link) > 0 || len(unlink) > 0) { // 연결만 바꾸는 호출도 변경 하나다
		if change, err = h.s.Relink(in.ID, link, unlink, h.o.who("", "")); err != nil {
			return fail(err)
		}
		m, err = h.s.Get(in.ID)
		if err != nil {
			return fail(err)
		}
		h.changed()
		return nil, MemoryOut{Memory: m, ChangeID: change, Space: where}, nil
	}
	who := h.o.who("", "")
	if in.ReviewAfterDays != 0 {
		switch in.Action {
		case "", actionEdit, actionReviewed:
		default:
			return fail(fmt.Errorf("%w: reviewAfterDays는 action edit·reviewed와만 함께 줍니다", memory.ErrInvalid))
		}
		// 저장과 같다: 사용자 말이 아니면 긴 주기를 줄인다.
		if in.ReviewAfterDays > maxAIReviewDays && who.UserQuote == "" && who.Actor != memory.ActorUser {
			warns = append(warns, fmt.Sprintf("reviewAfterDays %d은 사용자 말이 아닌 고침에는 너무 길어 %d일로 줄였습니다", in.ReviewAfterDays, maxAIReviewDays))
			in.ReviewAfterDays = maxAIReviewDays
		}
	}
	before, _ := h.s.Get(in.ID)
	if in.ExpectedVersion != 0 && before.ID != "" && before.Version != in.ExpectedVersion {
		return fail(memory.ErrVersionConflict)
	}
	switch in.Action {
	case "", actionEdit, actionRemove:
		if in.Aliases != nil {
			if err := checkAliases(*in.Aliases); err != nil {
				return fail(err)
			}
		}
		u := memory.UpdateInput{ID: in.ID, ExpectedVersion: in.ExpectedVersion, Kind: in.Kind, Title: in.Title, Body: in.Body, Tags: in.Tags, Tools: in.Tools, Aliases: in.Aliases, Reason: in.Reason, Action: in.Action,
			Who: who, TrustLimit: h.o.TrustLimit, Link: link, Unlink: unlink, ReviewAfterDays: in.ReviewAfterDays}
		if in.Body != nil || in.Kind != nil { // 고친 뒤의 종류·본문으로 본다
			if cur, gerr := h.s.Get(in.ID); gerr == nil {
				kind, body := cur.Kind, cur.Body
				if in.Kind != nil {
					kind = *in.Kind
				}
				if in.Body != nil {
					body = *in.Body
				}
				if err := h.checkClaim(kind, body); err != nil {
					return fail(err)
				}
			}
		}
		if in.Scope != "" || in.AppliesTo != "" {
			text := before.Title + "\n" + before.Body // 여러 제품 폴더에서 product는 이 기억의 글로 좁힌다(S3-R2b)
			if in.Title != nil {
				text = *in.Title + "\n" + before.Body
			}
			if in.Body != nil {
				text = strings.SplitN(text, "\n", 2)[0] + "\n" + *in.Body
			}
			sc, label, w, serr := h.appliesTo(strings.TrimSpace(in.AppliesTo), in.Scope, in.Project, false, text)
			if serr != nil {
				return fail(serr)
			}
			u.Scope, u.Project = &sc, &label
			warns = append(append(warns, w...), h.everywhere(sc)...)
		}
		if in.Action == actionRemove {
			state := memory.StateRemoved
			u.State = &state
		}
		var urep memory.UpdateReport
		m, urep, err = h.s.UpdateWith(u)
		change = urep.ChangeID
		warns = append(warns, unpinnedWarning(urep.Unpinned)...)
	case actionRestore:
		if in.Version <= 0 {
			return fail(fmt.Errorf("%w: restore에는 되살릴 판 번호(version)가 필요합니다(memory_get history로 본다)", memory.ErrInvalid))
		}
		var vr memory.VersionRestore
		vr, err = h.s.RestoreVersion(in.ID, in.Version, who)
		m, change = vr.Memory, vr.ChangeID
		if err == nil && vr.PinReason != "" {
			warns = append(warns, i18n.T("memory.update.restore_unpinned", in.ID, in.Version, vr.PinReason))
		}
	case actionReviewed:
		m, change, err = h.s.ReviewedWith(in.ID, in.ReviewAfterDays, who)
	case actionPin:
		m, change, err = h.s.SetPin(in.ID, true, who)
	case actionUnpin:
		m, change, err = h.s.SetPin(in.ID, false, who)
	default:
		err = fmt.Errorf("%w: action은 edit·remove·restore·reviewed·pin·unpin입니다", memory.ErrInvalid)
	}
	if err != nil {
		return fail(err)
	}
	moved := before.ID != "" && (m.Scope != before.Scope || m.Project != before.Project)
	if before.Pinned && !m.Pinned && in.Action != actionUnpin && in.Action != actionRemove {
		why := "이 변경으로 user·제품 기억이 아니게 됐거나 핵심 한도(user 3,000자·제품마다 2,000자)를 넘었습니다"
		if moved {
			why = fmt.Sprintf("적용 대상을 %s에서 %s로 옮겨 상시 핵심이 없는 층이 됐거나 그 층의 한도를 넘었습니다", place.AppliesTo(before.Scope), place.AppliesTo(m.Scope))
		}
		warns = append(warns, "상시 핵심에서 빠짐: "+why+". 되돌리려면 memory_revert, 다시 올리려면 줄인 뒤 memory_update action=pin")
	}
	warns = append(warns, reviewWarnings(m, in.ReviewAfterDays, h.s.Now())...)
	h.changed()
	return nil, MemoryOut{Memory: m, Warnings: warns, ChangeID: change, Space: where}, nil
}

// RevertIn is memory_revert's input: a change (the changeId of a save or an update) or a session, one of them.
type RevertIn struct {
	Change  string `json:"change,omitempty" jsonschema:"되돌릴 변경 id(저장·고침 응답의 changeId)"`
	Session string `json:"session,omitempty" jsonschema:"그 세션의 변경을 최신부터 모두 되돌린다(하나라도 못 하면 아무것도 안 함)"`
}

// RevertOut is memory_revert's result.
type RevertOut struct {
	memory.RevertResult
	Unsent string `json:"unsent,omitempty"` // MemoryOut.Unsent
}

// revert undoes a change or a session's changes through Store.Revert and Store.RevertSession, which check the write
// policy, refuse a change a later one built on (with the version now, the version the revert would put back and the
// later change ids) and write the revert as a change of its own.
func (h handlers) revert(_ context.Context, _ *mcp.CallToolRequest, in RevertIn) (*mcp.CallToolResult, RevertOut, error) {
	change, session := strings.TrimSpace(in.Change), strings.TrimSpace(in.Session)
	if (change == "") == (session == "") {
		r, _ := toolError(fmt.Errorf("%w: change와 session 가운데 하나만 줍니다", memory.ErrInvalid))
		return r, RevertOut{}, nil
	}
	who := h.o.who("", "")
	var res RevertOut
	var err error
	sp := h.cloud()
	defer func() { sp.close() }()
	switch {
	case change != "" && h.owns(sp, hasChange(change)):
		res, err = h.cloudRevert(sp, RevertIn{Change: change})
	case change != "":
		res.RevertResult, err = h.s.Revert(change, who)
	case sp.replica() && hasSession(session)(sp.s) && hasSession(session)(h.s):
		res, err = h.revertBoth(sp, session)
	case h.owns(sp, hasSession(session)):
		res, err = h.cloudRevert(sp, RevertIn{Session: session})
	default:
		res.RevertResult, err = h.s.RevertSession(session, who)
	}
	if err != nil {
		r, _ := toolError(err)
		return r, RevertOut{}, nil
	}
	h.changed()
	return nil, res, nil
}
