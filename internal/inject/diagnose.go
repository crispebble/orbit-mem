package inject

// 「왜 안 나왔나」 진단. 기억 하나가 요청에
// 들어가지 않은 까닭을 여섯 단계로 나눠 각 단계를 따로 판정한다: 저장됨 → 적격 → 선택됨 → 주입됨 → 전달됨 → 사용됨.
// 한 단계의 통과가 다음 단계를 증명하지 않는다. 읽기만 하고 아무것도 고치지 않으며 사건도 남기지 않는다.

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Stage names, in order.
const (
	StageStored    = "stored"
	StageEligible  = "eligible"
	StageSelected  = "selected"
	StageInjected  = "injected"
	StageDelivered = "delivered"
	StageUsed      = "used"
)

// Stage verdicts.
const (
	Yes     = "yes"
	No      = "no"
	Unknown = "unknown" // 증거가 없어 판정하지 못함
	Skipped = "skipped" // 앞 단계에서 멈춰 보지 않음
)

// Stage is one claim of the chain, its verdict and why (a code a person's
// screen renders, with its arguments).
type Stage struct {
	Name   string   `json:"name"`
	Status string   `json:"status"`
	Code   string   `json:"code"`
	Args   []string `json:"args,omitempty"`
}

// Note is something worth knowing that does not stop the chain.
type Note struct {
	Code string   `json:"code"`
	Args []string `json:"args,omitempty"`
}

// Diagnosis is the answer to "why was this memory not used?".
type Diagnosis struct {
	MemoryID   string  `json:"memoryId"`
	Title      string  `json:"title,omitempty"`
	Path       string  `json:"path"` // recall(요청 회상) · session_rules(세션 시작 확정 규칙)
	Stages     []Stage `json:"stages"`
	Notes      []Note  `json:"notes,omitempty"`
	LastProven string  `json:"lastProven"` // 증거로 통과한 마지막 단계(none이면 없음)
	StoppedAt  string  `json:"stoppedAt,omitempty"`
}

// DiagnoseInput says which memory and which request and session to look at.
type DiagnoseInput struct {
	ID, Prompt, Host, Session string
	Folder                    place.Folder
	Options                   Options
}

// Diagnose walks one memory through the six stages for a request (prompt)
// and, when given, a host session. Without a prompt the selection is unknown;
// without a session delivery and use are unknown.
// hookHosts are the hosts that take the hook context into the request as it is (Claude Code, Codex).
// Any other host calls orbit-mem inject and reports what it put in with inject delivered.
var hookHosts = []string{"claude", "codex"}

func Diagnose(s *memory.Store, cfg config.Config, in DiagnoseInput) (d Diagnosis) {
	d = Diagnosis{MemoryID: in.ID, Path: "recall"}
	mean := &askedMeaning{ask: in.Options.Meaning}
	if cfg.RecallMode() != config.RecallAuto { // 요청 회상이 없는 설정에서는 진단도 요청 글로 뜻 점수를 재지 않는다
		mean.ask = nil
	}
	in.Options.Meaning = mean.score
	add := func(name, status, code string, args ...string) {
		d.Stages = append(d.Stages, Stage{Name: name, Status: status, Code: code, Args: args})
	}
	defer d.finish()
	// 어느 단계에서 멈추든 말한다: 옛 세션을 물을 때는 그 기억이 이미 대체됐거나 범위 밖일 수 있다.
	if in.Session != "" && recordsGone(s, in.Session, in.ID) {
		note := Note{Code: "records_kept", Args: []string{strconv.Itoa(cfg.HistoryDays)}}
		if cfg.HistoryDays <= 0 { // 합계로 바꾼 뒤에 모두 남기기로 했다
			note = Note{Code: "records_totaled"}
		}
		d.Notes = append(d.Notes, note)
	}
	m, err := s.Get(in.ID)
	switch {
	case err != nil:
		add(StageStored, No, "not_found")
		return d
	case m.State == memory.StateRemoved:
		d.Title = m.Title
		add(StageStored, No, "hidden")
		return d
	case m.State == memory.StateSuperseded:
		d.Title = m.Title
		add(StageStored, No, "stale", m.StaleReason, m.SupersededBy)
		return d
	}
	d.Title = m.Title
	add(StageStored, Yes, "stored", m.State, m.Kind)

	bundle := SessionStartInjectionWith(s, cfg, in.Folder, in.Options).MemoryIDs
	if in.Session != "" {
		if _, ids, ok := s.SessionBundle(in.Host, in.Session); ok {
			bundle = ids
		}
	}
	byID, why, by, _ := candidatesAt(s, place.In(in.Folder, cfg.Products), in.Options, bundle)
	vw, _ := s.Viewer()
	// 세션 묶음에 든 상시 핵심과 확정 규칙(recall=on_demand 판, 분야 규칙 빼고)은 세션 시작으로 들어간다(S3-R6).
	// 묶음에 없는 규칙은 요청 회상 길로 본다.
	sessionRule := m.State == memory.StateCurrent && slices.Contains(bundle, m.ID) &&
		(m.Pinned || m.Kind == memory.KindRule && memory.DomainOf(m) == "")
	switch reason := why[m.ID]; {
	case sessionRule && (reason == "" || reason == "session_rule"):
		d.Path = "session_rules"
		add(StageEligible, Yes, "session_rule")
	case reason == "":
		add(StageEligible, Yes, "eligible")
	case reason == "scope":
		add(StageEligible, No, "out_of_scope", m.Scope, cmp.Or(in.Folder.Dir, in.Folder.Scope))
	case reason == "journal":
		add(StageEligible, No, "journal")
	case reason == ExcludedExpired:
		add(StageEligible, No, "expired", day(m.ExpiresAt))
	case reason == excludedHeld:
		add(StageEligible, No, excludedHeld, strconv.Itoa(m.ReviewDays), day(memory.ReviewDate(m)))
	case reason == ExcludedSuperseded:
		add(StageEligible, No, "superseded", vw.Superseding(m), m.Topic)
	default:
		add(StageEligible, No, why[m.ID])
	}
	if vw.Of(m).ReviewDue && why[m.ID] != excludedHeld { // 확인 전이라 뺀 것은 위 단계가 이미 말했다
		d.Notes = append(d.Notes, Note{Code: "review_due", Args: []string{day(memory.ReviewDate(m))}})
	}
	for _, src := range m.Sources {
		if s.LocalFiles && src.Kind == memory.SourceFile && src.Hash != "" && memory.FileHash(src.Ref) != src.Hash {
			d.Notes = append(d.Notes, Note{Code: "source_changed", Args: []string{src.Ref}})
		}
	}
	if d.Stages[len(d.Stages)-1].Status != Yes {
		return d
	}

	observedKind := memory.EventInjectPrompt
	if d.Path == "session_rules" {
		observedKind = memory.EventInjectSessionStart
		inj := SessionStartInjectionWith(s, cfg, in.Folder, in.Options)
		if slices.Contains(inj.MemoryIDs, m.ID) {
			add(StageSelected, Yes, "in_bundle")
		} else {
			add(StageSelected, No, "not_in_bundle")
		}
	} else if strings.TrimSpace(in.Prompt) == "" {
		add(StageSelected, Unknown, "no_prompt")
	} else {
		d.selected(s, cfg, by, place.In(in.Folder, cfg.Products), m, in.Prompt, byID, idSet(bundle))
	}

	// 주입됨: 이 세션에 넣은 기록이 있으면 그것이 증거다. 없으면 지금 같은 요청으로 묶음을 다시 만들어 본다(넣지 않음).
	var observed []sessionEvent
	if in.Session != "" {
		observed = sessionEvents(s, in.Session, in.Host, m.ID, observedKind)
	}
	selected := d.Stages[len(d.Stages)-1].Status
	switch {
	case len(observed) > 0:
		add(StageInjected, Yes, "observed", stamp(observed[len(observed)-1].at))
	case selected == Yes && d.Path == "session_rules":
		add(StageInjected, Unknown, "would_inject_rules")
	case selected == Yes:
		inj, plan := requestInjection(s, cfg, in.Folder, in.Prompt, in.Host, in.Session, in.Options)
		if i := slices.Index(inj.MemoryIDs, m.ID); i >= 0 {
			code := "would_inject"
			if plan.passed[m.ID] && slices.Contains(inj.CandidateIDs, m.ID) { // 확실한 단 문턱은 넘었지만 확실한 줄이 다 찼다
				code = "would_inject_title"
			}
			add(StageInjected, Unknown, code, fmt.Sprint(i+1))
			break
		}
		code := "already_shown" // 같은 기억은 세션당 한 번(compact·clear 뒤에는 다시)
		if !toldInSession(s, in.Host, in.Session)[m.ID] {
			code = plan.heldBack(m, s.SessionMarks(in.Host, in.Session, memory.MarkCandidate)[m.ID])
		}
		var args []string
		switch code {
		case "domain_line":
			args = []string{memory.DomainOf(m)}
		case "over_budget":
			args = []string{fmt.Sprint(max(maxRecallLines, candidateGateOf(cfg).maxLines)), fmt.Sprint(min(cfg.PromptRecallChars(), MaxHookRunes))}
		}
		add(StageInjected, No, code, args...)
	case selected == Unknown:
		add(StageInjected, Unknown, "no_prompt")
	default:
		add(StageInjected, Skipped, "skipped")
	}

	if in.Session == "" {
		add(StageDelivered, Unknown, "no_session")
		add(StageUsed, Unknown, "no_session")
		return d
	}
	if delivered := sessionEvents(s, in.Session, in.Host, m.ID, memory.EventInjectDelivered); len(delivered) > 0 {
		add(StageDelivered, Yes, "delivered", stamp(delivered[len(delivered)-1].at))
	} else if len(observed) > 0 && slices.Contains(hookHosts, observed[0].host) {
		// Claude Code·Codex 훅은 돌려준 문맥을 호스트가 그대로 요청에 넣는다. 다른 호스트(orbit-mem inject를
		// 부르는 쪽)는 넣었음을 inject delivered로 알려야 한다.
		add(StageDelivered, Yes, "hook_returned", observed[0].host)
	} else if len(observed) > 0 {
		add(StageDelivered, No, "not_delivered")
	} else {
		add(StageDelivered, Unknown, "no_record")
	}

	used := sessionEvents(s, in.Session, "", m.ID, memory.EventMemoryUsed)
	opened := sessionEvents(s, in.Session, in.Host, m.ID, memory.EventToolPrefix+"memory_get")
	switch {
	case len(used) > 0:
		var v struct {
			Verdict string `json:"verdict"`
		}
		_ = json.Unmarshal([]byte(used[len(used)-1].data), &v)
		status := No
		if v.Verdict == memory.UsageFollowed {
			status = Yes
		}
		add(StageUsed, status, "verdict_"+v.Verdict)
	case len(opened) > 0:
		add(StageUsed, Yes, "opened", stamp(opened[len(opened)-1].at))
	default:
		add(StageUsed, Unknown, "no_evidence")
	}
	return d
}

// selected adds the selection stage of m for a request: the sure tier (both thresholds and the relative floor),
// else the candidate tier. A memory neither takes keeps the sure tier's reason, with a note on the candidate tier.
// A memory with a usable vector is judged by its combined score alone, and its reason carries the numbers of it
// (meaningArgs). Whether one below the candidate score fills a line is read from the recall of a session shown
// nothing.
func (d *Diagnosis) selected(s *memory.Store, cfg config.Config, by memory.RecallBy, pl place.Place, m memory.Memory, prompt string, byID map[string]memory.Memory, held map[string]bool) {
	add := func(status, code string, args ...string) {
		d.Stages = append(d.Stages, Stage{Name: StageSelected, Status: status, Code: code, Args: args})
	}
	num := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	th := requestThresholds(cfg)
	th.mean = by
	words, found, hit := recallMeasures(s, th, m, prompt)
	score, cover, matched := hit.Score, hit.Coverage, hit.Matched
	strong := len(words) >= minRecallWords && th.pass(hit)
	_, floor := floorOf(th, found, byID, held)
	gate := candidateGateOf(cfg)
	if !gate.on() && !(strong && reaches(hit, floor)) {
		d.Notes = append(d.Notes, Note{Code: "candidate_off", Args: []string{fmt.Sprint(gate.maxLines)}})
	}
	if hit.Combined {
		args := meaningArgs(*hit.Meaning)
		candidate, fills := gate.pass(hit, 0), gate.fills(hit)
		switch {
		case strong:
			add(Yes, "meaning_sure", args...)
		case !candidate && !fills:
			add(No, "meaning_low", args...)
		case !gate.on(): // 바닥은 넘었다: 안 보인 까닭은 점수가 아니라 꺼진 후보 단이다
			add(No, "meaning_below_sure", args...)
		case candidate:
			add(Yes, "meaning_candidate", args...)
		default:
			plan := planRecall(s, cfg, by, pl, prompt, byID, recallSession{held: held, marks: marksOf(s)}, MaxHookRunes)
			switch lines := plan.eligibles(); {
			case lines.filled[m.ID]:
				add(Yes, "meaning_filled", args...)
			case lines.sameDomain[m.ID]:
				add(No, "meaning_domain", append(args, memory.DomainOf(m))...)
			default:
				add(No, "meaning_full", append(args, fmt.Sprint(plan.want))...)
			}
		}
		return
	}
	if strong && reaches(hit, floor) {
		add(Yes, "matched", num(score))
		return
	}
	top := topScore(found, byID, held)
	switch {
	case !gate.on():
	case len(words) >= minRecallWords && gate.pass(hit, top):
		add(Yes, "candidate", num(score))
		return
	default:
		d.Notes = append(d.Notes, Note{Code: "candidate_miss", Args: []string{num(score), num(max(0, gate.floor(top))), fmt.Sprint(len(matched)), num(cover)}})
	}
	if !strong {
		add(No, "weak_match", strings.Join(matched, " "), strings.Join(words, " "),
			num(score), num(th.score), num(cover), num(th.coverFor(len(matched))))
		return
	}
	add(No, "below_top", num(score), num(floor), num(recallRelative(cfg)))
}

func (d *Diagnosis) finish() {
	d.LastProven = "none"
	for _, st := range d.Stages {
		if st.Status == Yes {
			d.LastProven = st.Name
		}
		if st.Status == No && d.StoppedAt == "" {
			d.StoppedAt = st.Name
		}
	}
}

// recordsGone says whether session has no injection record of memory id although it may have had one that the daily
// tidy turned into totals (memory.EventDayInject): the session has no injection record at all while there are totals,
// or it is a long one, begun on its host no later than a day that became totals, whose newer records are still there.
func recordsGone(s *memory.Store, session, id string) bool {
	for _, kind := range []string{memory.EventInjectSessionStart, memory.EventInjectPrompt, memory.EventInjectTool, memory.EventInjectSubagent} {
		if len(sessionEvents(s, session, "", id, kind)) > 0 {
			return false
		}
	}
	var left bool
	if err := s.DB().QueryRow(`SELECT EXISTS (SELECT 1 FROM events WHERE session=? AND kind IN (?,?,?,?))`,
		session, memory.EventInjectSessionStart, memory.EventInjectPrompt, memory.EventInjectTool, memory.EventInjectSubagent).Scan(&left); err != nil {
		return false
	}
	totaled := lastTotals(s)
	if !left {
		return len(totaled) > 0
	}
	rows, err := s.DB().Query(`SELECT host, started_at FROM activity WHERE session=?`, session)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		var at int64
		if rows.Scan(&host, &at) == nil && at > 0 && totaled[host] >= memory.Day(time.UnixMilli(at)) {
			return true
		}
	}
	return false
}

// lastTotals is the latest day of each host whose injection records became totals.
func lastTotals(s *memory.Store) map[string]string {
	rows, err := s.DB().Query(`SELECT COALESCE(host,''), MAX(day) FROM events WHERE kind=? GROUP BY 1`, memory.EventDayInject)
	if err != nil {
		return nil
	}
	defer rows.Close()
	last := map[string]string{}
	for rows.Next() {
		var host, day string
		if rows.Scan(&host, &day) == nil {
			last[host] = day
		}
	}
	return last
}

type sessionEvent struct {
	at   int64
	host string
	data string
}

// sessionEvents are the events of kind in a session (of a host, if given) that name memory id.
func sessionEvents(s *memory.Store, session, host, id, kind string) []sessionEvent {
	q := `SELECT at, host, data FROM events WHERE session=? AND kind=? AND data LIKE ?`
	args := []any{session, kind, `%"` + id + `"%`}
	if host != "" {
		q += ` AND host=?`
		args = append(args, host)
	}
	rows, err := s.DB().Query(q+` ORDER BY id`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []sessionEvent
	for rows.Next() {
		var e sessionEvent
		var h sql.NullString
		if rows.Scan(&e.at, &h, &e.data) == nil {
			e.host = h.String
			out = append(out, e)
		}
	}
	return out
}

// askedMeaning asks for the meaning scores of one diagnosis once and keeps the answer: every stage of it judges by
// the same scores, whatever is filled or switched meanwhile. ask may be nil.
type askedMeaning struct {
	ask  memory.MeaningFunc
	done bool
	got  *memory.Meaning
}

// score is a memory.MeaningFunc. The phrases of a diagnosis are always its one request.
func (a *askedMeaning) score(phrases []string) *memory.Meaning {
	if !a.done && a.ask != nil {
		a.got = a.ask(phrases)
	}
	a.done = true
	return a.got
}

// meaningArgs are the numbers a meaning_* reason shows, before the scale of the find: the combined score and what it
// is made of (the vector score, the base score, the factor of the keyword score, the keyword score, the value of the
// kind), then the scores a sure line, a candidate and a memory that fills a line need. A negative number is in
// parentheses where it follows a minus sign.
func meaningArgs(r memory.RecallMeaning) []string {
	num := func(v float64) string {
		if n := fmt.Sprintf("%.2f", v); n != "-0.00" {
			return n
		}
		return "0.00"
	}
	taken := func(v float64) string {
		if n := num(v); strings.HasPrefix(n, "-") {
			return "(" + n + ")"
		}
		return num(v)
	}
	return []string{num(r.Value), num(r.Vector), taken(r.Base), strconv.FormatFloat(r.Factor, 'g', -1, 64), num(r.Keyword), taken(r.Kind),
		num(r.Sure), num(r.Candidate), num(r.Floor)}
}

// recallMeasures are the words the recall of the request matches (thresholds.words), the hits that recall judges,
// and m's own hit (설계 5.1 4단계). A request with too few words has no hits to judge and no meaning scores, but
// the words m has are still measured, so the diagnosis can name them.
func recallMeasures(s *memory.Store, th thresholds, m memory.Memory, prompt string) (words []string, found []memory.RecallHit, hit memory.RecallHit) {
	words = th.words(s, prompt)
	few := len(words) < minRecallWords
	if few {
		th.mean.Mean = nil
	}
	th.mean.Keep = []string{m.ID} // 바닥에 못 미쳐 회상이 버리는 기억도 점수를 말한다
	found, _ = th.hits(s, prompt)
	hit.Memory = m
	hit.Coverage, hit.Matched = memory.Coverage(m, words)
	for _, h := range found {
		if h.Memory.ID == m.ID { // 회상이 잰 값: 이어받은 별칭까지 센다
			hit = h
		}
	}
	if few {
		found = nil
	}
	return words, found, hit
}

func day(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02") }

func stamp(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02 15:04") }
