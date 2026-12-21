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

// Lengths (설계 · 지연 회상·호스트 계약·어댑터 4절 표, 수용 기준 L-4). The request hook keeps to MaxHookRunes:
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

// at is the place of a session working in scope, by the product map of cfg (S3 명세 2.2·2.3).
func at(cfg config.Config, scope string) place.Place { return place.Resolve(scope, cfg.Products) }

func inScope(m memory.Memory, pl place.Place) bool { return pl.Sees(m.Scope, m.Project) }

// Options are the choices of one injection that the settings do not carry. None is left: the brief
// form of the confirmed rules (Brief) is gone (설계 보완 T-27, 진행 결정 D3), and every host gets the
// full form. The type stays so the callers keep their shape.
type Options struct {
	// NewsOnly leaves the recall for the request out and keeps the session news
	// (correction and new memory lines): the request is a trivial one.
	NewsOnly bool
	// Reserve is how many runes of MaxHookRunes the caller keeps for lines it adds after the injection (the
	// cleanup instruction): the work recall gets that much less, so the whole stays within MaxHookRunes. 0 is
	// the injection as it was before the instruction existed, character for character.
	Reserve int
}

// Not eligible for recall (subject): a volatile memory past its days, or an older value of a topic. The
// words are the ones memory.Viewer gives (memory.WhyExpired, memory.WhyOlder), which judges them.
const (
	ExcludedExpired    = string(memory.WhyExpired)
	ExcludedSuperseded = string(memory.WhyOlder)
)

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
	// SureLines and CandidateLines are how many lines of the work recall came from each tier, and CandidateIDs the
	// memories of the candidate lines (title and id only), the last ids of MemoryIDs. A metric reads them: how many
	// candidates were later read with memory_get in the same session (계획 T10).
	SureLines      int
	CandidateLines int
	CandidateIDs   []string
	// marks are what the session is told once (memory.Mark*), kept by RecordShown.
	marks map[string][]string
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
	for kind, ids := range in.marks {
		_ = s.MarkSession(host, session, kind, ids...)
	}
}

// ResetSession drops the session's bundle and marks: a compaction or /clear starts
// the session over with a bundle made anew (설계 · orbit-mem 2판 AC-4).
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

// SessionBundle is the fixed session-start bundle (설계 「작업 기준 회상」의
// 고정 묶음): built once per session and handed back unchanged when the same
// session resumes, so the host's prompt cache holds. A compaction or /clear calls
// ResetSession first. Without a session id it is built afresh. When a memory in the
// saved bundle no longer shows as a current value (stale, rejected, expired, an older
// value of its topic, or forgotten), a resume builds the bundle anew in its place and
// the cache is lost once (명세 F-1).
func SessionBundle(s *memory.Store, cfg config.Config, scope, host, session string) Injection {
	return SessionBundleWith(s, cfg, scope, host, session, nil)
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
func SessionBundleWith(s *memory.Store, cfg config.Config, scope, host, session string, notes func() []string) Injection {
	if session != "" {
		if text, ids, ok := s.SessionBundle(host, session); ok && runes(text) <= MaxSessionStartRunes {
			if inj, rebuilt := rebuildBundle(s, cfg, scope, host, session, ids, notes); rebuilt {
				return inj
			}
			var b strings.Builder
			b.WriteString(text)
			return Injection{MemoryIDs: ids}.done(&b)
		} else if ok { // 한도 넘는 옛 묶음은 다시 만든다
			_ = s.ResetSession(host, session)
		}
	}
	head, _ := s.LedgerHead() // 묶음을 만들기 전의 원장 자리: 요청 훅은 이 뒤의 상시 핵심 변경을 알린다
	inj, told := buildBundle(s, cfg, scope, host, session, notes)
	if afterBuild != nil {
		afterBuild()
	}
	if session != "" { // 빈 묶음도 남긴다: 세션이 언제 시작했는지가 정정·새 기억 줄의 기준이다
		_ = s.SaveSessionBundleAt(host, session, inj.Text, inj.MemoryIDs, head)
	}
	told.keep(s, inj.Text) // 묶음이 정해진 뒤에 알린 것으로 센다
	inj.ChangesShown = told.changes.shownIn(inj.Text)
	return inj
}

// rebuildBundle builds the session's bundle anew and puts it in place of the saved one when a memory of ids, the
// saved bundle's, no longer shows as a current value. false hands the saved bundle back: every memory of it is
// current, they cannot be read, or the new bundle takes none of them out (one came back meanwhile).
func rebuildBundle(s *memory.Store, cfg config.Config, scope, host, session string, ids []string, notes func() []string) (Injection, bool) {
	if len(ids) == 0 { // 기억 없는 묶음(안내 줄뿐)은 판정할 것이 없다: 주제 머리도 읽지 않는다
		return Injection{}, false
	}
	vw, err := s.Viewer()
	if err != nil { // 주제 머리를 못 읽으면 옛 버전을 가를 수 없다: 판정하지 않고 저장된 묶음을 준다
		return Injection{}, false
	}
	if changed, err := vw.NotCurrent(ids); err != nil || len(changed) == 0 {
		return Injection{}, false
	}
	head, _ := s.LedgerHead()
	inj, told := buildBundle(s, cfg, scope, host, session, notes)
	var dropped []string
	for _, id := range ids {
		if !slices.Contains(inj.MemoryIDs, id) {
			dropped = append(dropped, id)
		}
	}
	if len(dropped) == 0 { // 만든 글은 버린다: 거기 든 알림은 알린 것이 아니다(표시를 옮기지 않는다)
		return Injection{}, false
	}
	// 다른 훅이 먼저 바꿨거나 쓰기가 실패하면(잠금 대기 초과 등) 저장은 건너뛰고 방금 만든 글을 돌려준다. 그때 저장된 글은
	// 먼저 들어간 다시 만들기이거나 옛 묶음일 수 있다: 옛 묶음이면 다음 재개가 다시 판정해 다시 만든다.
	// 새 묶음이 이미 반영한 변경은 요청 훅이 다시 알리지 않는다: 바꾼 쪽만, 그 묶음을 만들기 전에 읽은 원장 자리를 한 트랜잭션에 남긴다.
	_, _ = s.ReplaceSessionBundleAt(host, session, inj.Text, inj.MemoryIDs, dropped, head)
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
// is never cut in the middle; a bundle too long for it drops it and the next session start tells it.
func buildBundle(s *memory.Store, cfg config.Config, scope, host, session string, notes func() []string) (Injection, noticeTold) {
	own, told := noticeLines(s, cfg, at(cfg, scope), host, session)
	elements := own
	for _, l := range noteLines(notes) { // 호출한 쪽의 안내 줄은 한 줄씩 자른다: 한도가 모자라면 뒤 줄부터 빠진다
		elements = append(elements, strings.Split(l, "\n")...)
	}
	limit := MaxSessionStartRunes
	if n := noteLen(elements); n > 0 {
		limit -= n + 1 // 묶음과 안내 줄 사이 줄바꿈
	}
	inj := sessionStartFor(s, cfg, scope, limit, host, session)
	if len(elements) > 0 {
		var b strings.Builder
		b.WriteString(inj.Text)
		for _, el := range elements { // 핵심이 길어 남는 자리가 모자라면 뒤 안내 줄부터 뺀다
			el = strings.TrimSpace(el)
			if el == "" {
				continue
			}
			if runes(b.String())+1+runes(el) > MaxSessionStartRunes {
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
func SessionStart(s *memory.Store, cfg config.Config, scope string) string {
	return SessionStartInjection(s, cfg, scope).Text
}

// SessionStartInjection is SessionStart with the memories it named.
func SessionStartInjection(s *memory.Store, cfg config.Config, scope string) Injection {
	return sessionStart(s, cfg, scope, MaxSessionStartRunes)
}

// sessionStart is sessionStartFor for a caller with no session: what a request without a bundle takes the
// session start to put in. It tells no instruction to ask (the session cannot count it once) and keeps nothing.
func sessionStart(s *memory.Store, cfg config.Config, scope string, limit int) Injection {
	return sessionStartFor(s, cfg, scope, limit, "", "")
}

// SessionStartInjectionWith is SessionStartInjection; Options carries no choice any more.
func SessionStartInjectionWith(s *memory.Store, cfg config.Config, scope string, _ Options) Injection {
	return SessionStartInjection(s, cfg, scope)
}

// findLine says where to look first. It names no count, so it is the same all through a session
// (설계 · orbit-mem 지연 회상 7판 4절).
const findLine = "[" + Label + " 기억 · 먼저 찾는 곳] 규칙·결정이 일에 닿으면 memory_find로 먼저 찾는다.\n"

// sessionStartFor is the session start within limit runes (S3-R6, 7판 4절 A층): the core layers and the find line.
// The other memories come through the request recall, the tool recall and memory_find (S3-R7). The 「최근 결정」 line
// and the confirmed rules that filled the rest are gone (명세 · orbit-mem 2판 6절): a decision that was overturned
// kept coming in through them. With recall=on_demand, which has no request recall, only the core layers come.
// Nothing with recall=off.
func sessionStartFor(s *memory.Store, cfg config.Config, scope string, limit int, host, session string) Injection {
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
	pl := at(cfg, scope)
	vw, _ := s.Viewer()
	conflicts := newConflictReaderAll(s, pl) // 열린 어긋남이 없으면 한 번 읽고 끝이다
	// 상시 핵심(S3 명세 2.7): user 핵심, 그리고 한 제품 폴더면 그 제품의 핵심. 여러 제품 폴더는 제품 핵심을 넣지 않는다.
	var core strings.Builder
	layer := func(scope, heading string) {
		ms, err := s.Core(scope)
		if err != nil || len(ms) == 0 {
			return
		}
		var body strings.Builder
		used, limit := 0, memory.CoreLimit(scope)
		for _, m := range ms {
			if !vw.Of(m).Current() {
				continue
			}
			entry := memory.CoreEntry(m)
			if used+runes(entry) > limit { // 한도는 승격할 때 지킨다. 설정이 바뀐 옛 묶음만 여기서 멈춘다
				continue
			}
			body.WriteString(entry)
			used += runes(entry)
			// 어긋남 줄은 핵심 한도에 세지 않는다: 한도는 사용자가 늘 지키라고 한 글의 몫이고, 이 줄은 그 글을 믿어도 되는지 알린다.
			body.WriteString(conflicts.note(m.ID))
			inj.MemoryIDs = append(inj.MemoryIDs, m.ID)
		}
		if used > 0 {
			core.WriteString(heading)
			core.WriteString(body.String())
		}
	}
	layer(memory.ScopeGlobal, "["+Label+" 기억 · 상시 핵심] 모든 일에 늘 지키는 사용자의 방식이다.\n")
	if p := pl.Product(); p != "" {
		layer("product:"+p, fmt.Sprintf("["+Label+" 기억 · %s 핵심] 이 제품에서 늘 지키는 결정이다.\n", p))
	}
	b.WriteString(core.String())
	if mode == config.RecallOnDemand {
		return inj.done(&b) // 요청 회상이 없는 판: 상시 핵심만 든다(명세 6절)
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
	room := limit - runes(core.String()) - runes(footer)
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
func Prompt(s *memory.Store, cfg config.Config, scope, prompt string) string {
	return PromptInjection(s, cfg, scope, prompt).Text
}

// PromptInjection is the work recall (설계 · 지연 회상·호스트 계약·어댑터 5.1) of a request outside a
// session: see PromptInjectionFor.
func PromptInjection(s *memory.Store, cfg config.Config, scope, prompt string) Injection {
	return PromptInjectionWith(s, cfg, scope, prompt, Options{})
}

// CandidatesAt is CandidatesFor at a place resolved by the product map. A memory of the session's core
// layers is in the bundle and left out like a session rule.
func CandidatesAt(s *memory.Store, pl place.Place, opts Options, bundle []string) (map[string]memory.Memory, map[string]string, error) {
	active, err := s.List(memory.StateCurrent)
	if err != nil {
		return nil, nil, err
	}
	vw, _ := s.Viewer()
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
		case inBundle[m.ID]: // 세션 묶음(A층)에 든 기억은 이 세션에 이미 들어갔다(설계 5.1 3단계)
			out[m.ID] = "session_rule"
		default:
			byID[m.ID] = m
		}
	}
	return byID, out, nil
}

// PromptInjectionWith is PromptInjection in the given form.
func PromptInjectionWith(s *memory.Store, cfg config.Config, scope, prompt string, opts Options) Injection {
	return PromptInjectionFor(s, cfg, scope, prompt, "", "", opts)
}

// PromptInjectionFor is the request hook of a host session (설계 · 지연 회상·호스트 계약·어댑터 5.1, 4절 표).
// It tells the session, once, what changed since its bundle was made (B3, sessionNews): a memory of the
// session superseded meanwhile (a correction line), one that no longer holds with nothing live in its place
// (a void line: stale or rejected, expired, forgotten) and memories confirmed elsewhere after the session
// started (new memory lines), 3 lines and maxNewsRunes at most. Then the work recall (B1, recallEntries):
// the memories that pass both thresholds, leaving out what the session already has (its bundle and what
// the work recall or the news told it; not what a tool call brought). The whole stays within
// MaxHookRunes. RecordShown keeps what it told; a compaction or /clear (ResetSession) forgets it.
func PromptInjectionFor(s *memory.Store, cfg config.Config, scope, prompt, host, session string, opts Options) Injection {
	var inj Injection
	var b strings.Builder
	if cfg.RecallMode() != config.RecallAuto || (strings.TrimSpace(prompt) == "" && !opts.NewsOnly) {
		return inj.done(&b)
	}
	_, bundleIDs, ok := s.SessionBundle(host, session)
	if !ok { // 묶음을 모르면 지금 세션 시작이 넣을 것으로 본다
		bundleIDs = SessionStartInjectionWith(s, cfg, scope, opts).MemoryIDs
	}
	pl := at(cfg, scope)
	byID, _, err := CandidatesAt(s, pl, opts, bundleIDs)
	if err != nil {
		return inj.done(&b)
	}
	news := ""
	if ok {
		news = sessionNews(s, &inj, host, session, bundleIDs, byID)
	}
	b.WriteString(news)
	if !opts.NewsOnly {
		b.WriteString(recallEntries(s, cfg, pl, prompt, byID, &inj, toldInSession(s, host, session), idSet(bundleIDs), host, session, max(0, MaxHookRunes-opts.Reserve-runes(news))))
	}
	return inj.done(&b)
}

// toldInSession are the memories the session was given by an earlier work recall, session news line or tool call:
// the same memory is not put into a session twice (명세 · orbit-mem 2판 6절·목표 8; the tool recall leaves out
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
// after then, or was forgotten.
func sessionNews(s *memory.Store, inj *Injection, host, session string, bundleIDs []string, byID map[string]memory.Memory) string {
	at := s.SessionBundleAt(host, session)
	now := s.Now()
	// Viewer는 주제 머리를 읽으니, 낡은 기억의 후계를 찾을 때만 만든다(요청 훅마다 질의를 늘리지 않는다).
	var vw memory.Viewer
	haveViewer := false
	told := map[string]bool{}
	for _, id := range bundleIDs {
		told[id] = true
	}
	// 다시 만든 묶음에서 뺀 기억(MarkBundle)은 묶음 id에 없지만 세션은 옛 묶음으로 이미 받았다.
	for _, kind := range []string{memory.MarkShown, memory.MarkCandidate, memory.MarkNew, memory.MarkTool, memory.MarkBundle} {
		for id := range s.SessionMarks(host, session, kind) {
			told[id] = true
		}
	}
	corrected := s.SessionMarks(host, session, memory.MarkCorrection)
	head := newsHead + "\n"
	var lines strings.Builder
	used, n := runes(head), 0
	add := func(line string) bool {
		if n == maxNewsLines || used+runes(line) > maxNewsRunes {
			return false
		}
		lines.WriteString(line)
		used += runes(line)
		n++
		return true
	}
	ids := make([]string, 0, len(told))
	for id := range told {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	named := map[string]bool{}
told:
	for _, id := range ids {
		if corrected[id] {
			continue
		}
		old, err := s.Get(id)
		var line string
		switch {
		case errors.Is(err, memory.ErrNotFound):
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
				if !haveViewer {
					vw, _ = s.Viewer()
					haveViewer = true
				}
				cur, live, err := vw.LiveSuccessor(old)
				if err != nil { // 후계를 읽지 못한 것은 후계가 없는 것이 아니다: 표시하지 않고 다음 요청에 다시 본다
					continue
				}
				if live {
					if !add(fmt.Sprintf("- 정정: 「%s」(%s) → %s — %s\n", clipTitle(old.Title, oldTitleRunes), old.ID, clipTitle(cur.Title, newsTitleRunes), cur.ID)) {
						break told
					}
					inj.mark(memory.MarkCorrection, old.ID)
					inj.mark(memory.MarkNew, cur.ID) // 바뀐 버전의 제목은 이 세션에 들어갔다: 요청 회상이 다시 내지 않는다(본문은 도구 직전이 줄 수 있다)
					inj.MemoryIDs = append(inj.MemoryIDs, cur.ID)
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
			break
		}
		inj.mark(memory.MarkCorrection, id)
	}
	// 상시 핵심의 바뀜(명세 12절·AC-25): 이 세션의 묶음을 만든 뒤 다른 세션이 바꾼 상시 핵심을 한 번 알린다. 정정·무효 줄이 이미
	// 말한 기억과, 이 줄들이 이름 붙인 기억은 다시 말하지 않는다.
	said := map[string]bool{}
	for id := range corrected {
		said[id] = true
	}
	for _, id := range inj.marks[memory.MarkCorrection] {
		said[id] = true
	}
	if core, err := s.CoreChangesSince(host, session, s.SessionMarks(host, session, markCoreChange)); err == nil {
		toldChange := map[string]bool{}
		for _, l := range core {
			if said[l.Memory] || named[l.Memory] {
				continue
			}
			if !add(fmt.Sprintf("- 상시 핵심 바뀜: %s — %s (변경 %s)\n", coreChangeWhat(l), clipTitle(l.Title, newsTitleRunes), l.ChangeID)) {
				break
			}
			if !toldChange[l.ChangeID] {
				toldChange[l.ChangeID] = true
				inj.mark(markCoreChange, l.ChangeID)
			}
			named[l.Memory] = true
		}
	}
	// 새 기억: 다른 세션이 저장한 사용자 말 출처 기억만 센다(명세 12절). AI가 추론해 저장한 것과 이 세션 자신의 저장은 아니다.
	since, _ := s.ConfirmedSince(at)
	var candidates []string
	for id := range since {
		if m, live := byID[id]; live && m.State == memory.StateCurrent && !told[id] && !named[id] && memory.DomainOf(m) == "" {
			candidates = append(candidates, id)
		}
	}
	userWords, _ := s.HaveUserWords(candidates) // 사용자 말 출처만 센다
	var own map[string]bool
	if len(userWords) > 0 {
		own, _ = s.TouchedBySession(host, session) // 이 세션 자신의 저장은 새 기억이 아니다
	}
	for id := range userWords {
		if own[id] {
			delete(userWords, id)
		}
	}
	var fresh []memory.Memory
	for _, id := range candidates {
		if userWords[id] {
			fresh = append(fresh, byID[id])
		}
	}
	sort.Slice(fresh, func(i, j int) bool {
		if since[fresh[i].ID] != since[fresh[j].ID] {
			return since[fresh[i].ID] > since[fresh[j].ID]
		}
		return fresh[i].ID < fresh[j].ID
	})
	for _, m := range fresh {
		if !add(fmt.Sprintf("- 새 기억: %s — %s · %s %s\n", clipTitle(m.Title, newsTitleRunes), m.ID, kindName(m.Kind), sourceWord(m))) {
			break
		}
		inj.mark(memory.MarkNew, m.ID)
		inj.MemoryIDs = append(inj.MemoryIDs, m.ID)
		named[m.ID] = true
	}
	if n == 0 {
		return ""
	}
	return head + lines.String()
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

// pass says whether a hit passes the gate, before the relative floor.
func (th thresholds) pass(h memory.RecallHit) bool {
	if h.Score <= 0 || h.Score < th.score {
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

// words are the words of text the recall matches, as s's recall takes them (memory.Store.RecallWords): a
// request's meaningful words, a task's content words. When the store cannot be read they are the words
// without it (the recall fails then anyway).
func (th thresholds) words(s *memory.Store, text string) []string {
	var words []string
	var err error
	if th.task {
		if words, err = s.TaskRecallWords(text); err != nil {
			return memory.TaskWords(text)
		}
		return words
	}
	if words, err = s.RecallWords(text); err != nil {
		return memory.MeaningfulWords(text)
	}
	return words
}

// hits are the memories in states that text matches, measured as this recall measures them.
func (th thresholds) hits(s *memory.Store, text string, states ...string) ([]memory.RecallHit, error) {
	if th.task {
		return s.TaskRecallHitsIn(text, states...)
	}
	return s.RecallHitsIn(text, states...)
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

// recallHits are the memories of byID, less those the session was told, that pass both thresholds
// (설계 5.1 3·4단계) and the relative floor (recallFloor), best first by the rank rule (rankPolicy: a find
// score gap beyond the margin first when rankByScore is on, else the user's words before an AI inference),
// then find score, share of the request's words, this place's own before the user's (S3 명세 2.8), age
// (newer first), net usage (followed − irrelevant) over the ledger window, last edit, id.
func recallHits(s *memory.Store, cfg config.Config, th thresholds, pl place.Place, prompt string, byID map[string]memory.Memory, told, held map[string]bool) []memory.RecallHit {
	return recallHitsOf(s, cfg, th, pl, prompt, th.found(s, prompt), byID, told, held)
}

// recallHitsOf is recallHits over found, the live memories prompt matched (thresholds.found).
func recallHitsOf(s *memory.Store, cfg config.Config, th thresholds, pl place.Place, prompt string, found []memory.RecallHit, byID map[string]memory.Memory, told, held map[string]bool) []memory.RecallHit {
	hits, floor := floorOf(th, found, byID, held)
	kept := hits[:0]
	for _, h := range hits {
		if !told[h.Memory.ID] && h.Score >= floor {
			kept = append(kept, h)
		}
	}
	return rankHits(s, cfg, memory.Viewer{}, pl, prompt, kept) // 순위는 Viewer를 읽지 않는다(rankHits): 요청마다 주제 표를 읽지 않는다
}

// recallFloor is the hits of byID that pass the gate (thresholds.pass), and the relative floor (설계 보완, 1-6 b6):
// recallMinRelative times the best of their find scores, less a rounding margin. The best counts the memories
// the session was already told, and those its bundle holds (held, 1-6 b6r): a memory weak next to the best
// match of the request stays out when that one was told before or is in the bundle (L-2: the same request
// again is 0 characters).
func recallFloor(s *memory.Store, th thresholds, prompt string, byID map[string]memory.Memory, held map[string]bool) ([]memory.RecallHit, float64) {
	return floorOf(th, th.found(s, prompt), byID, held)
}

// found are the live memories prompt matches, as this recall measures them: none when prompt has fewer words
// than the recall needs or the find fails. One find serves the recall and its old-version count (oldVersions).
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

// floorOf is recallFloor over found (thresholds.found). A held memory that passes the gate counts toward the
// best but is not among the hits.
func floorOf(th thresholds, found []memory.RecallHit, byID map[string]memory.Memory, held map[string]bool) ([]memory.RecallHit, float64) {
	var hits []memory.RecallHit
	top := 0.0
	for _, h := range found {
		m, ok := byID[h.Memory.ID]
		if !ok && held[h.Memory.ID] && th.pass(h) {
			top = max(top, h.Score)
		}
		if !ok || !th.pass(h) {
			continue
		}
		h.Memory = m
		hits = append(hits, h)
		top = max(top, h.Score)
	}
	return hits, th.relative*top - 1e-9 // 같은 값의 부동소수점 오차로 빠지지 않게
}

// reviewMark marks a recall line of a memory due for review (L-2): 90 days past its last confirmation. The memory is
// not left out; only its rank falls (rankHits).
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

// recallEntries is the work recall of a request (B1, 설계 5.1 5단계, 계획 T11b) in two tiers under one heading. The
// sure tier: at most maxRecallLines lines in rank order of the memories that pass both thresholds (recallHits), a
// domain's memories as one line that counts its signals and says how to find them, and under the first memory
// line one summary line (its body's start). The candidate tier: under candidateHead, the titles and ids of the
// memories that may bear on the request (candidates), cfg.RecallMaxLines lines with the sure ones at most. All of
// it stays within cfg.PromptRecallChars and limit: the sure lines take their room first, the summary gives way to
// the candidates down to minSummaryRunes, and a candidate that still does not fit is left out. Memories already
// named in this injection or told in the session are left out. What a sure line brought is marked shown; a
// candidate is marked memory.MarkCandidate, so it is not offered as a candidate again, a sure line of a later
// request and the tool recall can still bring its body.
func recallEntries(s *memory.Store, cfg config.Config, pl place.Place, prompt string, byID map[string]memory.Memory, inj *Injection, told, held map[string]bool, host, session string, limit int) string {
	skip := map[string]bool{}
	for id := range told {
		skip[id] = true
	}
	for _, id := range inj.MemoryIDs {
		skip[id] = true
	}
	th := requestThresholds(cfg)
	found := th.found(s, prompt)
	hits := recallHitsOf(s, cfg, th, pl, prompt, found, byID, skip, held)
	// 분야 지식은 본문 대신 분야 한 줄(가장 맞은 기억 하나의 제목·id)로 든다(분야 순서는 그 분야의 가장 앞선 기억 자리).
	type item struct {
		m      memory.Memory
		domain string
		ids    []string
	}
	var items []item
	domainAt := map[string]int{}
	for _, h := range hits {
		d := memory.DomainOf(h.Memory)
		if d == "" {
			items = append(items, item{m: h.Memory})
			continue
		}
		if i, ok := domainAt[d]; ok {
			items[i].ids = append(items[i].ids, h.Memory.ID)
			continue
		}
		domainAt[d] = len(items)
		items = append(items, item{domain: d, ids: []string{h.Memory.ID}})
	}
	// 어긋남은 줄로 실릴 기억(앞 maxRecallLines개)만 한 번에 읽는다: 어긋남이 없으면 질의 하나가 늘 뿐이다.
	var shownIDs []string
	for _, it := range items {
		if it.domain == "" && len(shownIDs) < maxRecallLines {
			shownIDs = append(shownIDs, it.m.ID)
		}
	}
	conflicts := newConflictReader(s, shownIDs, pl)
	budget := min(cfg.PromptRecallChars(), limit)
	head := recallHead + "\n"
	used := runes(head)
	now := s.Now()
	var lines []string
	first := -1 // 요약을 붙일 첫 기억 줄
	var top memory.Memory
	inSure, sureDomains := map[string]bool{}, map[string]bool{}
	for _, it := range items {
		if len(lines) == maxRecallLines {
			break
		}
		var line string
		if it.domain != "" {
			n := 0
			for _, m := range byID {
				if memory.DomainOf(m) == it.domain {
					n++
				}
			}
			best := byID[it.ids[0]] // 그 분야에서 가장 앞선(가장 맞은) 기억: 제목과 id만, 본문은 넣지 않는다
			line = fmt.Sprintf("- 분야 「%s」 신호 %d개 · 가장 맞은 것 「%s」 %s — memory_find tags=%s%s\n",
				it.domain, n, clipTitle(best.Title, newsTitleRunes), best.ID, memory.DomainPrefix, it.domain)
		} else {
			line = recallLine(it.m, now, conflicts.note(it.m.ID))
		}
		if used+runes(line) > budget {
			break
		}
		used += runes(line)
		lines = append(lines, line)
		if it.domain != "" {
			inj.MemoryIDs = append(inj.MemoryIDs, it.ids[0]) // 줄이 제목과 id를 든 기억
			inj.mark(memory.MarkShown, it.ids...)            // 분야 줄이 가리킨 기억: 같은 세션에 같은 줄을 다시 내지 않는다
			sureDomains[it.domain] = true
			for _, id := range it.ids {
				inSure[id] = true
			}
			continue
		}
		inj.MemoryIDs = append(inj.MemoryIDs, it.m.ID)
		inj.mark(memory.MarkShown, it.m.ID)
		inSure[it.m.ID] = true
		if first < 0 {
			first, top = len(lines)-1, it.m
		}
	}
	// 가장 맞은 기억 하나만 요약 한 줄(본문 앞부분)을 남는 글자 수 안에서 붙인다.
	summary := ""
	if first >= 0 {
		summary = strings.Join(strings.Fields(top.Body), " ")
		if budget-used-3 < minSummaryRunes {
			summary = ""
		}
	}
	keep := 0 // 후보가 늘어도 요약에 남겨 둘 글자 수
	if summary != "" {
		keep = minSummaryRunes + 3
	}
	gate := candidateGateOf(cfg)
	offered := map[string]bool{}
	for id := range skip {
		offered[id] = true
	}
	for id := range s.SessionMarks(host, session, memory.MarkCandidate) {
		offered[id] = true
	}
	for id := range inSure {
		offered[id] = true
	}
	var more strings.Builder
	for _, m := range candidates(gate, pl, found, byID, offered, sureDomains, held) {
		if len(lines)+inj.CandidateLines == gate.maxLines {
			break
		}
		line := candidateLine(m, now)
		cost := runes(line)
		if inj.CandidateLines == 0 {
			cost += runes(candidateHead) + 1
		}
		if used+cost > budget-keep {
			break
		}
		used += cost
		more.WriteString(line)
		inj.CandidateLines++
		inj.CandidateIDs = append(inj.CandidateIDs, m.ID)
		inj.MemoryIDs = append(inj.MemoryIDs, m.ID)
		inj.mark(memory.MarkCandidate, m.ID)
	}
	inj.SureLines = len(lines)
	if len(lines) == 0 && inj.CandidateLines == 0 {
		return ""
	}
	if summary != "" {
		lines[first] += "  " + clipTitle(summary, min(recallSummaryRunes, budget-used-3)) + "\n"
	}
	out := head + strings.Join(lines, "")
	if inj.CandidateLines > 0 {
		out += candidateHead + "\n" + more.String()
	}
	return out
}

// sourceWord says where a current memory comes from, on a recall line: the user's own words, or what an AI inferred.
// There is no confirmed state any more (명세 · orbit-mem 2판 6절), so the line does not say 「확정」.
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
