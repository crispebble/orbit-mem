// Package inject builds what the host hooks add to a session: the always-on core
// and what other sessions changed since the person's last session (the 「바뀐 것」
// block) at session start, the few memories that strongly match a request (with
// what changed in the session, and the 갈무리 line every tenth request), and the
// memories a tool triggers right before its call.
package inject

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Lengths. The request hook keeps to MaxHookRunes:
// what changed in the session (B3, 3 lines and maxNewsRunes with its heading) and the work recall
// (B1, config.MaxPromptRecallChars or less). The session start, which stays for the whole session,
// keeps to MaxSessionStartRunes (D2) with the note lines saved in it (T-20). Memories outside the core are
// not listed at session start: they come through the work recall when a request matches them.
const (
	MaxHookRunes         = 2500
	MaxSessionStartRunes = 6000
	// maxNewsLines and maxNewsRunes bound the correction and new memory lines of one request, heading included.
	maxNewsLines = 3
	maxNewsRunes = 300
	// newsTitleRunes is how much of a title a correction or new memory line shows.
	newsTitleRunes = 40
	// oldTitleRunes is how much of the superseded title a correction line shows, so the session knows what to drop.
	oldTitleRunes = 24
	// maxRecallLines is how many memory (or domain) lines the work recall of one request lists.
	maxRecallLines = 3
	// recallTitleRunes and recallSummaryRunes bound a work recall line's title and the one summary line.
	recallTitleRunes   = 80
	recallSummaryRunes = 160
	// minSummaryRunes is the shortest summary worth a line when the length runs short.
	minSummaryRunes = 20
	// minRecallWords is how many meaningful words a request needs for the work recall: one word scores
	// every memory that has it 1 on both measures, so it says too little (공개 묶음 old-weak-word).
	minRecallWords = 2
)

// Headings of the request hook's two parts.
const (
	newsHead   = "[" + Label + " 기억 · 이 세션 중 바뀐 것] 옛 판은 따르지 않는다"
	recallHead = "[" + Label + " 관련 기억] 본문은 memory_get"
)

// Label is the name every memory context heading carries: the memory system's own name.
const Label = "orbit-mem"

func inScope(m memory.Memory, pl place.Place) bool { return pl.Sees(m.Scope, m.Project) }

// Options are the choices of one injection that the settings do not carry. The brief
// form of the confirmed rules (Brief) is gone (설계 보완 T-27, 진행 결정 D3), and every host gets the
// full form.
type Options struct {
	// Meaning scores the memories for the request by meaning (the search model pack); nil is keywords alone. Only
	// the work recall of a request calls it, once, with the request as written: not with recall off or on_demand,
	// for NewsOnly, or for a request with fewer than two meaningful words.
	Meaning memory.MeaningFunc
	// NewsOnly leaves the recall for the request out and keeps the session news
	// (correction and new memory lines): the request is a trivial one.
	NewsOnly bool
	// Reserve is how many runes of MaxHookRunes the caller keeps for lines it adds after the injection (the
	// cleanup instruction): the work recall gets that much less, so the whole stays within MaxHookRunes. 0 is
	// the injection as it was before the instruction existed, character for character.
	Reserve int
	// Cloud is the space the recall reads beside this computer's own memories; nil is none.
	Cloud *Cloud
}

// Not eligible for recall (subject): a volatile memory past its days, or an older value of a topic. The
// words are the ones memory.Viewer gives (memory.WhyExpired, memory.WhyOlder), which judges them.
const (
	ExcludedExpired    = string(memory.WhyExpired)
	ExcludedSuperseded = string(memory.WhyOlder)
)

// excludedHeld is why a current value is not put in: it waits to be confirmed (memory.Memory.HeldForReview).
const excludedHeld = "held_for_review"

// Injection is what a hook adds and which memories it named, for the metrics.
type Injection struct {
	Text      string
	MemoryIDs []string // 전문이든 제목이든 문맥에 넣은 기억
	Chars     int
	Omitted   int // 늘 0이다(2판은 세션 시작에 상시 핵심 밖 규칙을 채우지 않는다). 주입 사건의 모양을 지키려 남긴 칸
	// ChangesShown is how many 「바뀐 것」 lines this injection showed (not the saved bundle a resume hands back); a
	// metric reads it (계획 T10). NudgeShown says the 갈무리 line is in the text. Each is set where the thing is
	// made (changesBlock, NudgeLine): the one place a count can be taken.
	ChangesShown int
	NudgeShown   bool
	// TitleIDs are the ids among MemoryIDs given by their title alone, not their words: the tool recall's pointer
	// line, the request's 정정·새 기억 lines, a subagent's role lines and its task recall without a summary. The metrics
	// read it.
	TitleIDs []string
	// SureLines and CandidateLines are how many lines of the work recall came from each tier, and CandidateIDs the
	// memories of the candidate lines (title and id only), the last ids of MemoryIDs. A metric reads them: how many
	// candidates were later read with memory_get in the same session (계획 T10).
	SureLines      int
	CandidateLines int
	CandidateIDs   []string
	// RecallTitleIDs are the memories of the sure lines given by their title alone: every sure line but the one that
	// got the summary. They are not in TitleIDs, whose lines are no recall.
	RecallTitleIDs []string
	// marks are what the session is told once (memory.Mark*), kept by RecordShown.
	marks map[string][]string
	// cloud are the marks of the cloud space's memories, kept with them (RecordCloud) and not by RecordShown.
	cloud map[string]bool
}

func (in *Injection) mark(kind string, ids ...string) {
	if in.marks == nil {
		in.marks = map[string][]string{}
	}
	in.marks[kind] = append(in.marks[kind], ids...)
}

// RecordShown keeps what the injection told the session, so the corrections, the new
// memories and the tool recall are given once per session.
func RecordShown(s *memory.Store, host, session string, in Injection) {
	in.record(s, host, session, false)
}

func (in Injection) record(s *memory.Store, host, session string, cloud bool) {
	for kind, ids := range in.marks {
		if in.cloud != nil {
			ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return in.cloud[id] != cloud })
		}
		if len(ids) > 0 {
			_ = s.MarkSession(host, session, kind, ids...)
		}
	}
}

// ResetSession drops the session's bundle and marks: a compaction or /clear starts
// the session over with a bundle made anew.
func ResetSession(s *memory.Store, host, session string) { _ = s.ResetSession(host, session) }

func (in Injection) done(b *strings.Builder) Injection {
	in.Text = strings.TrimSpace(b.String())
	in.Chars = utf8.RuneCountInString(in.Text)
	if in.MemoryIDs == nil {
		in.MemoryIDs = []string{}
	}
	return in
}

// afterBuild is a test's hook between making a new bundle and keeping it: a change another session makes there is
// not in the bundle, so the request hook must tell it (the row kept is the one read before the bundle was made).
var afterBuild func()

// SessionBundle is the fixed session-start bundle: built once per session and handed back unchanged when the same
// session resumes, so the host's prompt cache holds. A compaction or /clear calls
// ResetSession first. Without a session id it is built afresh. When a memory in the
// saved bundle no longer shows as a current value (stale, rejected, expired, an older
// value of its topic, or forgotten), a resume builds the bundle anew in its place and
// the cache is lost once (명세 F-1).
func SessionBundle(s *memory.Store, cfg config.Config, f place.Folder, host, session string) Injection {
	return SessionBundleWith(s, cfg, f, host, session, nil)
}

// savedBundle is a saved bundle handed back as it was made.
func savedBundle(text string, ids []string) Injection {
	var b strings.Builder
	b.WriteString(text)
	return Injection{MemoryIDs: ids}.done(&b)
}

// SessionBundleWith is SessionBundle with the note lines of the session (the version, update and
// overlapping memory notes, 설계 보완 T-20). notes is called only when the bundle is built anew (a new
// session, or a resume whose bundle holds a memory no longer current); its lines go at the end of the
// bundle and are saved with it, so a resumed session gets the same bytes. The bundle keeps to
// MaxSessionStartRunes with them. notes may be nil. With recall off no memory is put in, but the note
// lines still are (as with the old inject=off). A notes that panics leaves only the note lines out; the
// bundle is made and saved as usual (원칙 6).
//
// A resume reads the saved bundle's memories once (memory.Viewer.NotCurrent). When they cannot be read the
// saved bundle is handed back as it is. A rebuilt bundle keeps the session's start time and marks, and the
// memories it took out are marked memory.MarkBundle, so the next request tells the session once that they
// no longer hold (sessionNews).
func SessionBundleWith(s *memory.Store, cfg config.Config, f place.Folder, host, session string, notes func() []string) Injection {
	return SessionBundles(s, nil, false, cfg, f, host, session, notes)
}

// bundleForm is what tells the bundle of the cloud space from this computer's own: the room the other one left, and
// whether the line on where to look first is still to be said.
type bundleForm struct {
	limit int
	cloud bool
	told  bool                     // 찾는 곳 줄을 로컬 묶음이 이미 말했다
	skip  func(memory.Memory) bool // 싣지 않을 기억(로컬에 같은 주제가 있다). nil이면 없다
	// judged: 저장된 묶음이 아직 맞는지 밖에서 판정했다. lapsed면 다시 만든다. joint는 두 공간을 함께 다시 만드는 것이다.
	judged, lapsed, joint bool
	// stale: 바뀐 기억이 이 공간의 것이다. 원장 자리를 지금으로 옮긴다. joint에서 아니면 자리를 둔다(SessionBundles).
	stale bool
	// readOnly: Cloud.ReadOnly.
	readOnly bool
	// unmarked: 실을 기억의 id만 필요하다. 갈라짐·기다림 표시를 읽지 않는다.
	unmarked bool
	// startedAt: 이어 여는 세션이 시작한 때(ms). 이때 처음 저장하는 사본 묶음의 원장 자리는 이때의 것이다. 0이면 지금이다.
	startedAt int64
	// later가 있으면 다시 만든 묶음을 쓰지 않고 쓰는 일을 여기 둔다. failed에는 묶음을 쓰지 못했는지를 적는다(SessionBundles).
	later  *func()
	failed *bool
}

func bundleIn(s *memory.Store, cfg config.Config, f place.Folder, host, session string, notes func() []string, form bundleForm) Injection {
	if session != "" {
		if text, ids, ok := s.SessionBundle(host, session); ok && (form.lapsed || runes(text) <= form.limit) {
			if inj, rebuilt := rebuildBundle(s, cfg, f, host, session, ids, notes, form); rebuilt {
				return inj
			}
			if runes(text) <= form.limit {
				return savedBundle(text, ids)
			}
			_ = s.ResetSession(host, session)
		} else if ok { // 한도 넘는 옛 묶음은 다시 만든다
			_ = s.ResetSession(host, session)
		}
	}
	head, _ := s.LedgerHead() // 묶음을 만들기 전의 원장 자리: 요청 훅은 이 뒤의 상시 핵심 변경을 알린다
	inj, told := buildBundle(s, cfg, f, host, session, notes, form)
	if form.cloud && form.startedAt != 0 && !form.stale {
		head, _ = s.LedgerRowBefore(form.startedAt)
	}
	if afterBuild != nil {
		afterBuild()
	}
	if session != "" { // 빈 묶음도 남긴다: 세션이 언제 시작했는지가 정정·새 기억 줄의 기준이다
		_ = s.SaveSessionBundleAt(host, session, inj.Text, inj.MemoryIDs, head)
		heardUnsent(s, host, session, inj.MemoryIDs)
		if form.failed != nil { // 쓰지 못했거나 다른 훅의 묶음이 먼저 있다
			_, kept, ok := s.SessionBundle(host, session)
			*form.failed = !ok || !slices.Equal(kept, inj.MemoryIDs)
		}
	}
	told.keep(s, inj.Text) // 묶음이 정해진 뒤에 알린 것으로 센다
	inj.ChangesShown = told.changes.shownIn(inj.Text)
	return inj
}

// rebuildBundle builds the session's bundle anew and puts it in place of the saved one when a memory of ids, the
// saved bundle's, no longer shows as a current value. false hands the saved bundle back: every memory of it is
// current, they cannot be read, or the new bundle takes none of them out (one came back meanwhile).
func rebuildBundle(s *memory.Store, cfg config.Config, f place.Folder, host, session string, ids []string, notes func() []string, form bundleForm) (Injection, bool) {
	if form.judged { // 두 공간을 함께 본 판정을 따른다(SessionBundles)
		if !form.lapsed {
			return Injection{}, false
		}
	} else if len(ids) == 0 { // 기억 없는 묶음(안내 줄뿐)은 판정할 것이 없다: 주제 머리도 읽지 않는다
		return Injection{}, false
	} else {
		vw, err := s.Viewer()
		if err != nil { // 주제 머리를 못 읽으면 옛 버전을 가를 수 없다: 판정하지 않고 저장된 묶음을 준다
			return Injection{}, false
		}
		if changed, err := vw.NotCurrent(ids); err != nil || len(changed) == 0 {
			return Injection{}, false
		}
	}
	head, _ := s.LedgerHead()
	if form.joint && !form.stale {
		head = -1
	}
	inj, told := buildBundle(s, cfg, f, host, session, notes, form)
	var dropped []string
	for _, id := range ids {
		if !slices.Contains(inj.MemoryIDs, id) {
			dropped = append(dropped, id)
		}
	}
	// 두 공간을 함께 다시 만들 때는 옮겨 온 기억이 더해지기만 해도 바꾼다.
	if len(dropped) == 0 && !form.joint { // 만든 글은 버린다: 거기 든 알림은 알린 것이 아니다(표시를 옮기지 않는다)
		return Injection{}, false
	}
	// 다른 훅이 먼저 바꿨거나 쓰기가 실패하면(잠금 대기 초과 등) 저장은 건너뛰고 방금 만든 글을 돌려준다. 그때 저장된 글은
	// 먼저 들어간 다시 만들기이거나 옛 묶음일 수 있다: 옛 묶음이면 다음 재개가 다시 판정해 다시 만든다.
	// 새 묶음이 이미 반영한 변경은 요청 훅이 다시 알리지 않는다: 바꾼 쪽만, 그 묶음을 만들기 전에 읽은 원장 자리를 한 트랜잭션에 남긴다.
	write := func() {
		if !form.joint {
			_, _ = s.ReplaceSessionBundleAt(host, session, inj.Text, inj.MemoryIDs, dropped, head)
			heardUnsent(s, host, session, inj.MemoryIDs)
			return
		}
		done, _ := s.SwapSessionBundleAt(host, session, ids, inj.Text, inj.MemoryIDs, dropped, head)
		if done { // 바꾸지 못한 묶음은 이 세션이 받은 것으로 치지 않는다
			heardUnsent(s, host, session, inj.MemoryIDs)
		}
		if form.failed != nil {
			*form.failed = !done
		}
	}
	if form.later != nil {
		*form.later = write
	} else {
		write()
	}
	told.keep(s, inj.Text) // 이 글은 세션이 받는다
	inj.ChangesShown = told.changes.shownIn(inj.Text)
	return inj, true
}

// buildBundle is a new session-start bundle with the note lines at its end, within MaxSessionStartRunes: the
// notices of the session start itself (noticeLines) and the lines of notes. It is the only place that tells the
// changes: a request or a tool call builds no bundle, so the block is told once per viewer, at a session start,
// and a replay of session starts alone sees the same as a replay of everything. It keeps nothing itself: the
// caller calls the returned noticeTold's keep once the bundle is settled (kept for the session or handed back), so
// a bundle that is thrown away does not use up the notice. A note element is added whole or not at all, so a block
// is never cut in the middle; a bundle too long for it drops it and the next session start tells it. Only the changes block is
// made shorter first (noticeTold.fitChanges).
func buildBundle(s *memory.Store, cfg config.Config, f place.Folder, host, session string, notes func() []string, form bundleForm) (Injection, noticeTold) {
	noticeCfg := cfg
	if form.readOnly { // 읽기만 하는 연결의 사본 알림이다: 이 컴퓨터의 정리는 그 갈라짐을 합치지 못한다(클라우드 알림에서 이 설정을 보는 것은 갈라짐 줄뿐이다)
		noticeCfg.AutoLearn = false
	}
	own, told := noticeLines(s, noticeCfg, place.In(f, cfg.Products), host, session, form.cloud)
	elements := own
	for _, l := range noteLines(notes) { // 호출한 쪽의 안내 줄은 한 줄씩 자른다: 한도가 모자라면 뒤 줄부터 빠진다
		elements = append(elements, strings.Split(l, "\n")...)
	}
	limit := form.limit
	if n := noteLen(elements); n > 0 {
		limit -= n + 1 // 묶음과 안내 줄 사이 줄바꿈
	}
	inj := sessionStartFor(s, cfg, f, limit, form)
	if len(elements) > 0 {
		var b strings.Builder
		b.WriteString(inj.Text)
		for _, el := range elements { // 핵심이 길어 남는 자리가 모자라면 뒤 안내 줄부터 뺀다
			el = strings.TrimSpace(el)
			if el == "" {
				continue
			}
			room := form.limit - runes(b.String()) - 1
			if runes(el) > room && el == told.changes.block {
				if el = told.fitChanges(room); el == "" {
					break
				}
			}
			if runes(el) > room {
				break
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(el)
		}
		inj = inj.done(&b)
	}
	return inj, told
}

// noteLines calls notes, if any; one that panics gives no lines.
func noteLines(notes func() []string) (lines []string) {
	if notes == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			lines = nil
		}
	}()
	return notes()
}

// noteLen is the runes of the non-empty note elements, one per line.
func noteLen(elements []string) int {
	n, kept := 0, 0
	for _, el := range elements {
		if el = strings.TrimSpace(el); el != "" {
			n += runes(el)
			kept++
		}
	}
	if kept > 1 {
		n += kept - 1
	}
	return n
}

// SessionStart is the session-start context: the core layers, one line on where to look first and one
// line about harmful automatic changes undone lately.
func SessionStart(s *memory.Store, cfg config.Config, f place.Folder) string {
	return SessionStartInjection(s, cfg, f).Text
}

// SessionStartInjection is SessionStart with the memories it named.
func SessionStartInjection(s *memory.Store, cfg config.Config, f place.Folder) Injection {
	return sessionStart(s, cfg, f, MaxSessionStartRunes)
}

// sessionStart is sessionStartFor for a caller with no session: what a request without a bundle takes the
// session start to put in. It tells no instruction to ask (the session cannot count it once) and keeps nothing.
func sessionStart(s *memory.Store, cfg config.Config, f place.Folder, limit int) Injection {
	return sessionStartFor(s, cfg, f, limit, bundleForm{})
}

// SessionStartInjectionWith is SessionStartInjection; Options carries no choice any more.
func SessionStartInjectionWith(s *memory.Store, cfg config.Config, f place.Folder, _ Options) Injection {
	return SessionStartInjection(s, cfg, f)
}

// findLine says where to look first. It names no count, so it is the same all through a session.
const findLine = "[" + Label + " 기억 · 먼저 찾는 곳] 규칙·결정이 일에 닿으면 memory_find로 먼저 찾는다.\n"

// sessionStartFor is the session start within limit runes (S3-R6, 7판 4절 A층): the core layers and the find line.
// The other memories come through the request recall, the tool recall and memory_find (S3-R7). The 「최근 결정」 line
// and the confirmed rules that filled the rest are gone: a decision that was overturned
// kept coming in through them. With recall=on_demand, which has no request recall, only the core layers come.
// Nothing with recall=off.
func sessionStartFor(s *memory.Store, cfg config.Config, f place.Folder, limit int, form bundleForm) Injection {
	var inj Injection
	var b strings.Builder
	mode := cfg.RecallMode()
	if mode == config.RecallOff {
		return inj.done(&b)
	}
	confirmed, err := s.List(memory.StateCurrent)
	if err != nil {
		return inj.done(&b)
	}
	pl := place.In(f, cfg.Products)
	vw, _ := s.Viewer()
	conflicts := newConflictReaderAll(s, pl) // 열린 어긋남이 없으면 한 번 읽고 끝이다
	var marks recallMarks
	if !form.unmarked {
		marks = marksOf(s)
	}
	// 갈라짐·기다림 줄은 핵심을 모두 고른 뒤 남은 자리에 넣는다: 이 줄 때문에 핵심이 빠지지 않는다.
	type pending struct {
		at   int // core에서의 바이트 자리
		text string
	}
	var waiting []pending
	// 상시 핵심(S3 명세 2.7): user 핵심, 그리고 한 제품 폴더면 그 제품의 핵심. 여러 제품 폴더는 제품 핵심을 넣지 않는다.
	var core strings.Builder
	room := limit // 클라우드 묶음은 로컬 묶음이 남긴 자리만 쓴다
	layer := func(scope, heading string) {
		ms, err := s.Core(scope)
		if err != nil || len(ms) == 0 {
			return
		}
		var body strings.Builder
		used, limit := 0, memory.CoreLimit(scope)
		var mine []pending
		for _, m := range ms {
			if vis := vw.Of(m); !vis.Current() || vis.HeldForReview || form.skip != nil && form.skip(m) {
				continue
			}
			entry := memory.CoreEntry(m)
			if used+runes(entry) > limit || form.cloud && runes(core.String())+runes(heading)+runes(body.String())+runes(entry) > room { // 한도는 승격할 때 지킨다. 설정이 바뀐 옛 묶음만 여기서 멈춘다
				continue
			}
			body.WriteString(entry)
			used += runes(entry)
			// 어긋남 줄은 핵심 한도에 세지 않는다: 한도는 사용자가 늘 지키라고 한 글의 몫이고, 이 줄은 그 글을 믿어도 되는지 알린다.
			body.WriteString(conflicts.note(m.ID))
			if mark := marks.note(m.ID); mark != "" {
				mine = append(mine, pending{body.Len(), mark})
			}
			inj.MemoryIDs = append(inj.MemoryIDs, m.ID)
		}
		if used > 0 {
			for _, p := range mine {
				waiting = append(waiting, pending{core.Len() + len(heading) + p.at, p.text})
			}
			core.WriteString(heading)
			core.WriteString(body.String())
		}
	}
	layer(memory.ScopeGlobal, "["+Label+" 기억 · 상시 핵심] 모든 일에 늘 지키는 사용자의 방식이다.\n")
	if p := pl.Product(); p != "" {
		layer("product:"+p, fmt.Sprintf("["+Label+" 기억 · %s 핵심] 이 제품에서 늘 지키는 결정이다.\n", p))
	}
	if len(waiting) > 0 {
		text, taken, from := core.String(), runes(core.String()), 0
		core.Reset()
		for _, p := range waiting {
			if taken+runes(p.text) <= room {
				core.WriteString(text[from:p.at])
				core.WriteString(p.text)
				from, taken = p.at, taken+runes(p.text)
			}
		}
		core.WriteString(text[from:])
	}
	b.WriteString(core.String())
	if mode == config.RecallOnDemand {
		return inj.done(&b) // 요청 회상이 없는 판: 상시 핵심만 든다(명세 6절)
	}
	if form.told {
		return inj.done(&b)
	}
	inCore := map[string]bool{}
	for _, id := range inj.MemoryIDs {
		inCore[id] = true
	}
	// 묶음 핵심 층 밖에 이 폴더에서 보이는 확정 규칙·결정(여러 제품 폴더의 제품 핵심 포함)이 있는가: 찾는 곳 줄을 붙인다.
	others := false
	for _, m := range confirmed {
		// 분야 지식은 요청에 맞을 때 신호로만 넣는다. 이 묶음의 핵심 층에 든 것은 세지 않는다.
		if !inScope(m, pl) || memory.DomainOf(m) != "" || inCore[m.ID] {
			continue
		}
		if vw.Of(m).Current() && (m.Kind == memory.KindRule || m.Kind == memory.KindDecision) {
			others = true
			break
		}
	}
	// 상시 핵심 밖 본문은 세션 시작에 넣지 않는다(S3-R6). 먼저 찾을 곳만 알리고, 나머지는 요청 회상·도구 직전·memory_find로
	// 들어온다(S3-R7). 찾는 곳 줄·꼬리 줄은 한도 안에 들 때만 쓴다.
	footer := "기억은 " + Label + " MCP(memory_find·memory_get·memory_save)로 찾고 남긴다."
	room = limit - runes(core.String()) - runes(footer)
	find := ""
	if core.Len() > 0 || others {
		find = findLine
	}
	if runes(find) > room {
		find = ""
	}
	b.WriteString(find)
	if b.Len() > 0 && runes(b.String())+runes(footer) <= limit {
		b.WriteString(footer)
	}
	return inj.done(&b)
}

func runes(s string) int { return utf8.RuneCountInString(s) }

// Prompt is the per-request context: the memories that pass both recall thresholds, ranked and
// packed within the work recall's length. A weak match adds nothing.
func Prompt(s *memory.Store, cfg config.Config, f place.Folder, prompt string) string {
	return PromptInjection(s, cfg, f, prompt).Text
}

// PromptInjection is the work recall of a request outside a
// session: see PromptInjectionFor.
func PromptInjection(s *memory.Store, cfg config.Config, f place.Folder, prompt string) Injection {
	return PromptInjectionWith(s, cfg, f, prompt, Options{})
}

// CandidatesAt is CandidatesFor at a place resolved by the product map. A memory of the session's core
// layers is in the bundle and left out like a session rule.
func CandidatesAt(s *memory.Store, pl place.Place, opts Options, bundle []string) (map[string]memory.Memory, map[string]string, error) {
	byID, out, _, err := candidatesAt(s, pl, opts, bundle)
	return byID, out, err
}

// candidatesAt is CandidatesAt with what the work recall judges by: opts.Meaning, the kinds of the memories and the
// current memories themselves, so the find does not read them again.
func candidatesAt(s *memory.Store, pl place.Place, opts Options, bundle []string) (map[string]memory.Memory, map[string]string, memory.RecallBy, error) {
	active, err := s.List(memory.StateCurrent)
	if err != nil {
		return nil, nil, memory.RecallBy{Mean: opts.Meaning}, err
	}
	vw, _ := s.Viewer()
	byID, out, by := candidatesOf(active, vw, pl, opts, bundle)
	return byID, out, by, nil
}

// candidatesOf is candidatesAt of the current memories active, judged by vw. vw is read after active: a memory
// saved on a topic in between would else not be its topic's head and be left out as an older value.
func candidatesOf(active []memory.Memory, vw memory.Viewer, pl place.Place, opts Options, bundle []string) (map[string]memory.Memory, map[string]string, memory.RecallBy) {
	by := memory.RecallBy{Mean: opts.Meaning}
	if by.Mean != nil {
		by.Kinds = vw.RecallKinds(active)
	}
	by.Known = make(map[string]memory.Memory, len(active))
	for _, m := range active {
		by.Known[m.ID] = m
	}
	inBundle := map[string]bool{}
	for _, id := range bundle {
		inBundle[id] = true
	}
	byID := map[string]memory.Memory{}
	out := map[string]string{}
	for _, m := range active {
		// 일지는 대화 맥락이 아니다.
		switch vis := vw.Of(m); {
		case !inScope(m, pl):
			out[m.ID] = "scope"
		case m.Kind == memory.KindJournal:
			out[m.ID] = "journal"
		case !vis.Current():
			out[m.ID] = string(vis.Why)
		case vis.HeldForReview: // 묶음에 든 것보다 먼저 가른다: 진단이 지금 넣지 않는 까닭을 말한다
			out[m.ID] = excludedHeld
		case inBundle[m.ID]: // 세션 묶음(A층)에 든 기억은 이 세션에 이미 들어갔다(설계 5.1 3단계)
			out[m.ID] = "session_rule"
		default:
			byID[m.ID] = m
		}
	}
	return byID, out, by
}

// PromptInjectionWith is PromptInjection in the given form.
func PromptInjectionWith(s *memory.Store, cfg config.Config, f place.Folder, prompt string, opts Options) Injection {
	return PromptInjectionFor(s, cfg, f, prompt, "", "", opts)
}

// PromptInjectionFor is the request hook of a host session.
// It tells the session, once, what changed since its bundle was made (B3, sessionNews): a memory of the
// session superseded meanwhile (a correction line), one that no longer holds with nothing live in its place
// (a void line: stale or rejected, expired, forgotten) and memories confirmed elsewhere after the session
// started (new memory lines), 3 lines and maxNewsRunes at most. Then the work recall (B1, planRecall):
// the memories that pass both thresholds, leaving out what the session already has (its bundle and what
// the work recall, the news or a tool call gave it). The whole stays within
// MaxHookRunes. RecordShown keeps what it told; a compaction or /clear (ResetSession) forgets it.
func PromptInjectionFor(s *memory.Store, cfg config.Config, f place.Folder, prompt, host, session string, opts Options) Injection {
	inj, _ := requestInjection(s, cfg, f, prompt, host, session, opts)
	return inj
}

// requestInjection is PromptInjectionFor with what the work recall decided, which the diagnosis reads (Diagnose).
func requestInjection(s *memory.Store, cfg config.Config, f place.Folder, prompt, host, session string, opts Options) (Injection, recallPlan) {
	var inj Injection
	var plan recallPlan
	var b strings.Builder
	if cfg.RecallMode() != config.RecallAuto || (strings.TrimSpace(prompt) == "" && !opts.NewsOnly) {
		return inj.done(&b), plan
	}
	own, err := requestSpaceOf(s, cfg, f, host, session, opts)
	if err != nil {
		return inj.done(&b), plan
	}
	spaces := []*requestSpace{own}
	if c := opts.Cloud; c != nil {
		inj.cloud = map[string]bool{}
		// 뜻 묶음은 로컬 기억의 벡터만 가진다: 클라우드 기억은 단어로 찾는다.
		if other, err := requestSpaceOf(c.Store, cfg, c.Folder, host, session, Options{}); err == nil {
			other.shadow(own)
			for id := range other.byID {
				inj.cloud[id] = true
			}
			spaces = append(spaces, other)
		}
	}
	stores := make([]*memory.Store, len(spaces))
	for i, sp := range spaces {
		stores[i] = sp.s
	}
	state := marksOf(stores...)
	news := sessionNews(spaces, &inj, host, session, state)
	if news != "" {
		news = newsHead + "\n" + news
	}
	b.WriteString(news)
	if !opts.NewsOnly {
		pl, byID := own.pl, own.byID
		se := recallSession{told: toldInSession(s, host, session), named: idSet(inj.MemoryIDs), offered: s.SessionMarks(host, session, memory.MarkCandidate), held: idSet(own.bundle), marks: state}
		var more []recallStore
		for _, sp := range spaces[1:] {
			pl, byID = pl.With(sp.pl), maps.Clone(byID)
			maps.Copy(byID, sp.byID)
			maps.Copy(se.told, toldInSession(sp.s, host, session))
			maps.Copy(se.offered, sp.s.SessionMarks(host, session, memory.MarkCandidate))
			maps.Copy(se.held, idSet(sp.bundle))
			more = append(more, recallStore{sp.s, sp.by})
		}
		plan = planRecall(s, cfg, own.by, pl, prompt, byID, se, max(0, MaxHookRunes-opts.Reserve-runes(news)), more...)
		b.WriteString(plan.put(&inj))
	}
	return inj.done(&b), plan
}

// requestSpace is what one space has for a request before anything is looked for.
type requestSpace struct {
	s       *memory.Store
	pl      place.Place
	bundle  []string // 세션 묶음에 든 기억
	bundled bool     // 저장된 묶음이 있다: 세션이 언제 시작했는지 안다
	byID    map[string]memory.Memory
	out     map[string]string
	by      memory.RecallBy
}

func requestSpaceOf(s *memory.Store, cfg config.Config, f place.Folder, host, session string, opts Options) (*requestSpace, error) {
	sp := &requestSpace{s: s, pl: place.In(f, cfg.Products)}
	_, sp.bundle, sp.bundled = s.SessionBundle(host, session)
	if !sp.bundled { // 묶음을 모르면 지금 세션 시작이 넣을 것으로 본다
		sp.bundle = sessionStartFor(s, cfg, f, MaxSessionStartRunes, bundleForm{unmarked: true}).MemoryIDs
	}
	var err error
	if sp.byID, sp.out, sp.by, err = candidatesAt(s, sp.pl, opts, sp.bundle); err != nil {
		return nil, err
	}
	sp.by.Cover = coverNeeded(cfg, sp.byID, idSet(sp.bundle))
	return sp, nil
}

// givenByMarks are the memories the marks of s say the session was given.
func givenByMarks(s *memory.Store, host, session string) map[string]bool {
	given := map[string]bool{}
	// 다시 만든 묶음에서 뺀 기억(MarkBundle)은 묶음 id에 없지만 세션은 옛 묶음으로 이미 받았다.
	for _, kind := range []string{memory.MarkShown, memory.MarkCandidate, memory.MarkNew, memory.MarkTool, memory.MarkBundle} {
		maps.Copy(given, s.SessionMarks(host, session, kind))
	}
	return given
}

// toldInSession are the memories the session was given by an earlier work recall, session news line or tool call:
// the same memory is not put into a session twice (the tool recall leaves out
// what the request recall told, ToolInjection).
func toldInSession(s *memory.Store, host, session string) map[string]bool {
	told := toldByRequest(s, host, session)
	for id := range s.SessionMarks(host, session, memory.MarkTool) {
		told[id] = true
	}
	return told
}

// toldByRequest are the memories an earlier work recall or session news line of the session put in.
func toldByRequest(s *memory.Store, host, session string) map[string]bool {
	told := map[string]bool{}
	for _, kind := range []string{memory.MarkShown, memory.MarkNew, memory.MarkCorrection} {
		for id := range s.SessionMarks(host, session, kind) {
			told[id] = true
		}
	}
	return told
}

// idSet is ids as a set.
func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// clipTitle folds a title's spaces and cuts it to n characters at most (an ellipsis included).
func clipTitle(title string, n int) string {
	r := []rune(strings.Join(strings.Fields(title), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// voidPrefix starts a session news line that says a memory the session was given no longer holds and has no
// live value in its place (명세 F-2). The line names no memory of the injection: NewsShare skips it.
const voidPrefix = "- 무효("

// Why a void line's memory no longer holds, in the state names a person reads.
const (
	voidStale   = "낡음"
	voidHidden  = "숨김"
	voidExpired = "만료"
	voidGone    = "지움"
)

// voidLine says the memory id (title, cut to oldTitleRunes) no longer holds, for why. A forgotten memory has no
// title: the line names only its id, so the words that were forgotten do not come back.
func voidLine(id, title, why string) string {
	if title == "" {
		return fmt.Sprintf("%s%s): %s\n", voidPrefix, why, id)
	}
	return fmt.Sprintf("%s%s): 「%s」(%s)\n", voidPrefix, why, clipTitle(title, oldTitleRunes), id)
}

// sessionNews is the correction, void and new memory lines of a session (B3), heading included, or "".
// Lines that do not fit wait for a later request: only what was told is marked.
//
// What the session was given (its bundle, what the work recall (candidate titles too), the news and a tool call put in, and what a
// rebuilt bundle took out) and has changed since is told once a memory (MarkCorrection): a correction line when
// a live value replaces it, else a void line when it went stale or rejected after the session started, expired
// after then, or was deleted for good.
//
// A memory held for review is not named as anything new: a successor that is held leaves a void line for the old
// value, and a core line of a held memory is not told.
//
// spaces are this computer's and then the replica's, judged as one (both): a memory given in one may be in the other
// now. The session started when this computer's bundle was made.
func sessionNews(spaces []*requestSpace, inj *Injection, host, session string, state recallMarks) string {
	first := slices.IndexFunc(spaces, func(sp *requestSpace) bool { return sp.bundled })
	if first < 0 {
		return ""
	}
	own := spaces[0].s
	at := spaces[first].s.SessionBundleAt(host, session)
	now := own.Now()
	stores := make([]*memory.Store, len(spaces))
	for i, sp := range spaces {
		stores[i] = sp.s
	}
	all := readAsOne(stores...)
	// given은 세션에 넣은 것 전부, told[i]는 그 가운데 앞 공간에 없어 i번째 공간의 것으로 판정할 것이다.
	given := map[string]bool{}
	told := make([][]string, len(spaces))
	for i, sp := range spaces {
		mine := givenByMarks(sp.s, host, session)
		if sp.bundled {
			maps.Copy(mine, idSet(sp.bundle))
		}
		for id := range mine {
			if !given[id] {
				told[i] = append(told[i], id)
			}
		}
		maps.Copy(given, mine)
		sort.Strings(told[i])
	}
	corrected := all.marks(host, session, memory.MarkCorrection)
	named := map[string]bool{}
	held := func(id string) bool {
		return slices.ContainsFunc(spaces, func(sp *requestSpace) bool { return sp.by.Known[id].HeldForReview(now) })
	}
	// cloud marks what belongs to the replica: it is recorded there (RecordCloud).
	cloud := func(i int, id string) {
		if i > 0 {
			inj.cloud[id] = true
		}
	}
	used, count := runes(newsHead+"\n"), 0
	var lines strings.Builder
	add := func(line string) bool {
		if count == maxNewsLines || used+runes(line) > maxNewsRunes {
			return false
		}
		lines.WriteString(line)
		used += runes(line)
		count++
		return true
	}
told:
	for i, ids := range told {
		for _, id := range ids {
			if corrected[id] {
				continue
			}
			old, _, err := all.get(spaces[i].s, id)
			var line string
			switch {
			case errors.Is(err, memory.ErrNotFound):
				// 지운 기록이 없으면 옮겼는데 옮긴 곳을 읽지 못하는 것일 수 있다: 표시하지 않고 다음 요청에 다시 본다
				if deleted, err := all.deleted(id); err != nil || !deleted {
					continue
				}
				line = voidLine(id, "", voidGone)
			case err != nil: // 읽지 못한 것은 지운 것이 아니다: 다음 요청에 다시 본다
				continue
			case old.ExpiresAt > at && old.Freshness(now) == memory.FreshExpired:
				// 사용자 말의 휘발 기억은 만료돼도 상태·고친 시각이 그대로라 만료 시각으로 가른다
				line = voidLine(old.ID, old.Title, voidExpired)
			case old.UpdatedAt <= at || old.State == memory.StateCurrent:
				continue
			default:
				if old.SupersededBy != "" {
					cur, from, live, err := all.successor(old)
					if err != nil { // 후계를 읽지 못한 것은 후계가 없는 것이 아니다: 표시하지 않고 다음 요청에 다시 본다
						continue
					}
					if live && !cur.HeldForReview(now) {
						if !add(fmt.Sprintf("- 정정: 「%s」(%s) → %s — %s%s\n", clipTitle(old.Title, oldTitleRunes), old.ID, clipTitle(cur.Title, newsTitleRunes), cur.ID, state.tail(cur.ID))) {
							break told
						}
						inj.mark(memory.MarkCorrection, old.ID)
						cloud(i, old.ID)
						corrected[old.ID] = true
						inj.mark(memory.MarkNew, cur.ID) // 바뀐 버전의 제목은 이 세션에 들어갔다: 요청 회상이 다시 내지 않는다(본문은 도구 직전이 줄 수 있다)
						cloud(slices.Index(stores, from), cur.ID)
						inj.MemoryIDs = append(inj.MemoryIDs, cur.ID)
						inj.TitleIDs = append(inj.TitleIDs, cur.ID)
						named[cur.ID] = true
						continue
					}
				}
				why := voidStale
				if old.State == memory.StateRemoved {
					why = voidHidden
				}
				line = voidLine(old.ID, old.Title, why)
			}
			if !add(line) {
				break told
			}
			inj.mark(memory.MarkCorrection, id)
			cloud(i, id)
			corrected[id] = true
		}
	}
	// 상시 핵심의 바뀜(명세 12절·AC-25): 이 세션의 묶음을 만든 뒤 다른 세션이 바꾼 상시 핵심을 한 번 알린다. 정정·무효 줄이 이미
	// 말한 기억과, 이 줄들이 이름 붙인 기억은 다시 말하지 않는다.
	toldCore := all.marks(host, session, markCoreChange)
	heard := all.marks(host, session, markHeardUnsent)
	heardNew := all.marks(host, session, markHeardNew)
	// said는 이 바뀜을 끊긴 동안 이미 들었는가다(conflict.go의 markHeardUnsent).
	said := func(l memory.ChangeLine) bool {
		key := l.ChangeID + "|" + l.As
		return heard[key] || l.Label == memory.ChangeLabelAdd && heardNew[key]
	}
	toldChange := map[string]bool{}
	for i, sp := range spaces {
		others := slices.DeleteFunc(slices.Clone(stores), func(st *memory.Store) bool { return st == sp.s })
		core, err := sp.s.CoreChangesAcross(host, session, at, toldCore, others...)
		if err != nil {
			continue
		}
		// 끊긴 동안 받은 그대로인 변경은 서버에 적힌 뒤에 다시 말하지 않는다. 내용이 달라졌으면 말한다. 한 변경의 줄이 모두
		// 그럴 때만 말한 것으로 적는다.
		again := map[string]bool{}
		for _, l := range core {
			again[l.ChangeID] = again[l.ChangeID] || !said(l)
		}
		for _, l := range core {
			if !again[l.ChangeID] {
				inj.mark(markCoreChange, l.ChangeID)
				cloud(i, l.ChangeID)
				continue
			}
			if said(l) || corrected[l.Memory] || named[l.Memory] || held(l.Memory) {
				continue
			}
			if !add(fmt.Sprintf("- 상시 핵심 바뀜: %s — %s (변경 %s)%s\n", coreChangeWhat(l), clipTitle(l.Title, newsTitleRunes), l.ChangeID, state.tail(l.Memory))) {
				break
			}
			if !toldChange[l.ChangeID] {
				toldChange[l.ChangeID] = true
				inj.mark(markCoreChange, l.ChangeID)
				cloud(i, l.ChangeID)
			}
			named[l.Memory] = true
		}
	}
	// 새 기억: 다른 세션이 저장한 사용자 말 출처 기억만 센다(명세 12절). AI가 추론해 저장한 것과 이 세션 자신의 저장은 아니다.
	type candidate struct {
		m     memory.Memory
		since int64
		space int
	}
	var fresh []candidate
	var mine map[string]bool // 이 세션 자신의 저장은 새 기억이 아니다. 후보가 있을 때만 읽는다
	for i, sp := range spaces {
		confirmed := sp.s.ConfirmedSince
		if i > 0 { // 사본에는 서버가 올려 받아 새로 생긴 버전이 있다: 옮겨 온 것은 새 기억이 아니다
			confirmed = sp.s.ConfirmedNotBroughtSince
		}
		since, _ := confirmed(at)
		var candidates []string
		for id := range since {
			m, live := sp.byID[id]
			// 묶음이 없는 공간의 session_rule은 지금 세션 시작이라면 넣을 것일 뿐, 이 세션은 받지 않았다.
			if !live && !sp.bundled && sp.out[id] == "session_rule" {
				m, live = sp.by.Known[id], true
			}
			if live && m.State == memory.StateCurrent && !given[id] && !named[id] && memory.DomainOf(m) == "" {
				candidates = append(candidates, id)
			}
		}
		userWords, _ := sp.s.HaveUserWords(candidates) // 사용자 말 출처만 센다
		if len(userWords) > 0 && mine == nil {
			mine = all.touched(host, session, at)
		}
		for _, id := range candidates {
			if userWords[id] && !mine[id] {
				fresh = append(fresh, candidate{sp.by.Known[id], since[id], i})
			}
		}
	}
	sort.Slice(fresh, func(i, j int) bool {
		if fresh[i].since != fresh[j].since {
			return fresh[i].since > fresh[j].since
		}
		return fresh[i].m.ID < fresh[j].m.ID
	})
	for _, c := range fresh {
		m := c.m
		if !add(fmt.Sprintf("- 새 기억: %s — %s · %s %s%s\n", clipTitle(m.Title, newsTitleRunes), m.ID, kindName(m.Kind), sourceWord(m), state.tail(m.ID))) {
			break
		}
		inj.mark(memory.MarkNew, m.ID)
		cloud(c.space, m.ID)
		for _, key := range heardKeys(spaces[c.space].s, m) {
			inj.mark(markHeardNew, key)
			cloud(c.space, key)
		}
		inj.MemoryIDs = append(inj.MemoryIDs, m.ID)
		inj.TitleIDs = append(inj.TitleIDs, m.ID)
		named[m.ID] = true
	}
	return lines.String()
}

// markCoreChange marks, per session, the change ids a core line of the session news has told.
const markCoreChange = "core_change"

// coreChangeWhat is what a core line says happened to the memory.
func coreChangeWhat(l memory.ChangeLine) string {
	switch l.Label {
	case memory.ChangeLabelSupersede:
		return "대체됨"
	case memory.ChangeLabelRemove:
		return "치움"
	case memory.ChangeLabelAdd:
		return "추가됨"
	case memory.ChangeLabelPin:
		return "핵심에 올림"
	case memory.ChangeLabelUnpin:
		return "핵심에서 내림"
	case memory.ChangeLabelPinDropped:
		return "한도로 빠짐(" + pinDropWord(l.Reason) + ")"
	}
	return "고침"
}

// NewsShare is the session news (B3) share of a request hook's text and ids (PromptInjectionFor): the ids its
// lines name and the characters of the block. The block leads the text and names one memory a line, in the order
// of the ids, but for the void lines, which name a memory the injection does not put in; the work recall (B1)
// follows it. A text with no news gives none. A measure that tells the news apart from the recall uses it
// (internal/bench, 1-6 b6r 3차).
func NewsShare(text string, ids []string) ([]string, int) {
	if !strings.HasPrefix(text, newsHead) {
		return nil, 0
	}
	block := text
	if i := strings.Index(text, "\n"+recallHead); i >= 0 {
		block = text[:i]
	}
	n := 0
	for _, line := range strings.Split(block, "\n")[1:] {
		if strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, voidPrefix) {
			n++
		}
	}
	return slices.Clone(ids[:min(n, len(ids))]), runes(block)
}

// thresholds are the gate of a recall (설계 5.1 4단계, 설계 보완 1-6 b6).
//
//   - 요청 회상(B1, R1): 찾기 점수 ≥ score, 맞은 비율 ≥ cover(맞은 낱말이 둘 이상) 또는 ≥ coverOne(하나뿐), 1위 점수의
//     relative배 이상. 한 낱말 문턱을 따로 두는 까닭: 맞은 비율은 낱말 수에 따라 1/3·1/4처럼 띄엄띄엄한 값이고, 「낱말 넷 중
//     흔한 낱말 하나」는 주제 밖 요청과 가를 수 없다.
//   - 위임 회상(T1): 위임 글은 길고 여러 주제라 맞은 비율을 쓰지 않는다. 시키는 말을 뺀 내용 낱말(memory.TaskWords)
//     minWords개 이상이 맞고, 찾기 점수 ≥ score, 1위 점수의 relative배 이상(5개까지 넣으니 둘째·셋째 주제를 살리게 낮다).
//     그리고 제목 몫(memory.RecallHit.TitleShare, 맞은 낱말 가운데 기억의 제목·주제에 나온 드문 낱말 몫을 내용 낱말 수로
//     나눈 값) ≥ title(설계 보완, 1-6 b7f): 긴 위임 글에서는 아무 기억이나 낱말 서넛이 맞으니, 그 기억이 무엇인지를 말하는
//     자리에 드문 낱말이 위임 글 길이만큼 맞아야 그 기억에 대한 일로 본다. 맞는 것이 없으면 넣지 않는다(역할 지침 제목 줄만).
type thresholds struct {
	score, cover, coverOne, relative, title float64
	minWords                                int
	task                                    bool
	// mean scores the text by meaning, for a request only: the recall of a task never looks at it (hits).
	mean memory.RecallBy
}

// 쓸 벡터가 있는 기억(RecallHit.Combined)의 두 단 문턱. 합친 점수는 저장소가 이 눈금에 맞춰 주므로(memory의 meaning.go) 설정의
// 문턱과 상관없는 고정값이다. 후보 단에 남은 줄을 채우는 바닥은 기억의 점수와 함께 온다
// (memory.RecallMeaning.FloorScore). 맞은 비율, 맞은 낱말 수, 1위와의 비율은 낱말이 안 맞은 기억을 찾으려는 점수에는 보지 않는다.
const (
	sureCombined      = 0.3
	candidateCombined = 0.2
	// scoreSlack keeps a score that equals its threshold from failing by the rounding of floating point.
	scoreSlack = 1e-9
)

// wordScore is the find score h has without its vector: the score every rule about words reads, so a memory with
// a vector changes nothing for one without.
func wordScore(h memory.RecallHit) float64 {
	if h.Combined {
		return h.Keyword
	}
	return h.Score
}

// requestThresholds are the thresholds of the work recall of a request (B1), the defaults where the settings carry none.
func requestThresholds(cfg config.Config) thresholds {
	score, cover := recallThresholds(cfg)
	return thresholds{score: score, cover: cover, coverOne: orDefault(cfg.RecallMinCoverageOneWord, config.DefaultRecallMinCoverageOneWord),
		relative: recallRelative(cfg)}
}

// taskThresholds are the thresholds of the recall of a delegated task (T1), the defaults where the settings carry none.
func taskThresholds(cfg config.Config) thresholds {
	words := cfg.TaskRecallMinWords
	if words <= 0 {
		words = config.DefaultTaskRecallMinWords
	}
	return thresholds{score: orDefault(cfg.TaskRecallMinScore, config.DefaultTaskRecallMinScore), minWords: words,
		relative: orDefault(cfg.TaskRecallMinRelative, config.DefaultTaskRecallMinRelative),
		title:    orDefault(cfg.TaskRecallMinTitleShare, config.DefaultTaskRecallMinTitleShare), task: true}
}

func orDefault(v, d float64) float64 {
	if v <= 0 {
		return d
	}
	return v
}

// pass says whether a hit passes the gate, before the relative floor (reaches).
func (th thresholds) pass(h memory.RecallHit) bool {
	if h.Combined {
		return h.Score >= sureCombined-scoreSlack
	}
	return th.passWords(h)
}

// passWords is pass by the words alone, whether or not h has a vector.
func (th thresholds) passWords(h memory.RecallHit) bool {
	if score := wordScore(h); score <= 0 || score < th.score {
		return false
	}
	if th.task {
		return len(h.Matched) >= th.minWords && h.TitleShare >= th.title
	}
	return h.Coverage >= th.coverFor(len(h.Matched))
}

// coverFor is the share-of-words threshold of a request hit with n matched words.
func (th thresholds) coverFor(n int) float64 {
	if n == 1 {
		return th.coverOne
	}
	return th.cover
}

// words are the words of a request the recall matches (memory.Store.RecallWords). When the store cannot be read
// they are the words without it (the recall fails then anyway). The recall of a task takes its words and its
// memories from memory.TaskSearch instead (taskRecall).
func (th thresholds) words(s *memory.Store, text string) []string {
	words, err := s.RecallWords(text)
	if err != nil {
		return memory.MeaningfulWords(text)
	}
	return words
}

// hits are the current memories a request matches, measured as th.mean says.
func (th thresholds) hits(s *memory.Store, text string) ([]memory.RecallHit, error) {
	return s.RecallHitsMeaning(text, th.mean)
}

// recallThresholds are the score and share thresholds of the work recall of a request (matched words two or
// more), the defaults where the settings carry none.
func recallThresholds(cfg config.Config) (score, cover float64) {
	return orDefault(cfg.RecallMinScore, config.DefaultRecallMinScore), orDefault(cfg.RecallMinCoverage, config.DefaultRecallMinCoverage)
}

// recallRelative is the relative threshold of the work recall (설계 보완, 1-6 b6), the default where the
// settings carry none.
func recallRelative(cfg config.Config) float64 {
	return orDefault(cfg.RecallMinRelative, config.DefaultRecallMinRelative)
}

// recallHitsOf are the memories of byID among found (the live memories prompt matched, thresholds.found), less
// those the session was told, that pass both thresholds (설계 5.1 3·4단계) and the relative floor (floorOf),
// best first by the rank rule (rankPolicy: with rankByScore on, the find score in steps with the user's words
// favored by the margin, then the review day, this place, the user's words and the raw score, else the user's
// words before an AI inference), then find score, share of the request's words, this place's own before the
// user's (S3 명세 2.8), age (newer first), last edit, id.
func recallHitsOf(s *memory.Store, cfg config.Config, th thresholds, pl place.Place, prompt string, found []memory.RecallHit, byID map[string]memory.Memory, told, held map[string]bool) []memory.RecallHit {
	kept := slices.DeleteFunc(sureHits(th, found, byID, held), func(h memory.RecallHit) bool { return told[h.Memory.ID] })
	return rankHits(s, cfg, memory.Viewer{}, pl, prompt, kept) // 순위는 Viewer를 읽지 않는다(rankHits): 요청마다 주제 표를 읽지 않는다
}

// found are the live memories a request matches, as this recall measures them: none when prompt has fewer words
// than the recall needs or the find fails.
func (th thresholds) found(s *memory.Store, prompt string) []memory.RecallHit {
	if len(th.words(s, prompt)) < max(minRecallWords, th.minWords) {
		return nil
	}
	found, err := th.hits(s, prompt)
	if err != nil {
		return nil
	}
	return found
}

// floorOf is the hits of byID that pass the gate (thresholds.pass) among found (thresholds.found), and the relative
// floor (설계 보완, 1-6 b6): recallMinRelative times the best word score of those that pass it by their words, less a
// rounding margin. A hit is held to it by reaches. The best counts the memories the session was already told, and
// those its bundle holds (held, 1-6 b6r), which are not among the hits: a memory weak next to the best match of the
// request stays out when that one was told before or is in the bundle (L-2: the same request again is 0 characters).
func floorOf(th thresholds, found []memory.RecallHit, byID map[string]memory.Memory, held map[string]bool) ([]memory.RecallHit, float64) {
	var hits []memory.RecallHit
	top := 0.0
	for _, h := range found {
		m, ok := byID[h.Memory.ID]
		if (ok || held[h.Memory.ID]) && th.passWords(h) {
			top = max(top, wordScore(h))
		}
		if ok && th.pass(h) {
			h.Memory = m
			hits = append(hits, h)
		}
	}
	return hits, th.relative*top - scoreSlack
}

// sureHits are the hits of byID that pass the gate and are at the relative floor (floorOf), in the order of found.
func sureHits(th thresholds, found []memory.RecallHit, byID map[string]memory.Memory, held map[string]bool) []memory.RecallHit {
	hits, floor := floorOf(th, found, byID, held)
	return slices.DeleteFunc(hits, func(h memory.RecallHit) bool { return !reaches(h, floor) })
}

// coverNeeded says for which hits of the request recall the matched words are measured (memory.RecallBy.Cover):
// matching the words reads the whole text of a memory, so only the hits a rule reads pay for it. byID are the candidates of
// this request and held the session's bundle: no rule reads another memory. Two rules read the words: the sure tier
// (passWords, which the relative floor and wordLines also ask of a hit with a vector, by its keyword score) and the
// candidate gate, both only from their least word score up; and the order of the sure lines (rankHits), which also
// holds a hit that passed by its combined score alone. A diagnosis does not set it: it names the words of memories
// below every threshold.
func coverNeeded(cfg config.Config, byID map[string]memory.Memory, held map[string]bool) func(memory.Hit) bool {
	least := min(requestThresholds(cfg).score, candidateGateOf(cfg).minScore-scoreSlack)
	return func(h memory.Hit) bool {
		id := h.Memory.ID
		if _, ok := byID[id]; !ok && !held[id] {
			return false
		}
		word := h.Score
		if h.Combined {
			word = h.Keyword
		}
		return word > 0 && word >= least || h.Combined && h.Score >= sureCombined-scoreSlack
	}
}

// reaches says whether a hit that passed the gate is at the relative floor, which is for the hits without a vector.
func reaches(h memory.RecallHit, floor float64) bool { return h.Combined || h.Score >= floor }

// reviewMark marks a recall line of a memory due for review (L-2): 90 days past its last confirmation, or its own
// review period past it. Only its rank falls (rankHits), unless that period is shorter than 90 days: then nothing
// puts it in until it is confirmed (memory.Memory.HeldForReview).
const reviewMark = "재검토 후보"

// recallLine is a work recall line: title (80 characters at most), id, kind and state, with the marks of
// a memory due for review and of one whose sources are all untrusted (D7). conflict is the note line of
// a memory with an open conflict (conflictInfo.line), "" for one without; it goes right under the title line.
func recallLine(m memory.Memory, now time.Time, conflict string) string {
	state := sourceWord(m)
	if m.Freshness(now) == memory.FreshReviewDue {
		state += " · " + reviewMark
	}
	if note := memory.TrustNoteIn(i18n.KO, m); note != "" {
		state += " · " + note
	}
	return fmt.Sprintf("- %s — %s · %s %s\n", clipTitle(m.Title, recallTitleRunes), m.ID, kindName(m.Kind), state) + conflict
}

// sourceWord says where a current memory comes from, on a recall line: the user's own words, or what an AI inferred.
// There is no confirmed state any more, so the line does not say 「확정」.
func sourceWord(m memory.Memory) string {
	if userWordsOf(m) {
		return "사용자 말"
	}
	return "AI 추론"
}

func kindName(k string) string {
	return map[string]string{memory.KindRule: "규칙", memory.KindFact: "사실", memory.KindDecision: "결정", memory.KindLesson: "교훈", memory.KindJournal: "일지"}[k]
}

// HookOutput is the JSON both Claude Code and Codex read from a hook's stdout.
// An empty context prints nothing.
func HookOutput(event, context string) string {
	if context == "" {
		return ""
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": context}})
	return string(b)
}
