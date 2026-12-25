package inject

// 「왜 안 나왔나」 진단(기획 · Orbit Code K15). 기억 하나가 요청에
// 들어가지 않은 까닭을 여섯 단계로 나눠 각 단계를 따로 판정한다: 저장됨 → 적격 → 선택됨 → 주입됨 → 전달됨 → 사용됨.
// 한 단계의 통과가 다음 단계를 증명하지 않는다. 읽기만 하고 아무것도 고치지 않으며 사건도 남기지 않는다.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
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
	ID, Scope, Prompt, Host, Session string
	Options                          Options
}

// Diagnose walks one memory through the six stages for a request (prompt)
// and, when given, a host session. Without a prompt the selection is unknown;
// without a session delivery and use are unknown.
// hookHosts are the hosts that take the hook context into the request as it is (Claude Code, Codex).
// Any other host calls orbit-mem inject and reports what it put in with inject delivered.
var hookHosts = []string{"claude", "codex"}

func Diagnose(s *memory.Store, cfg config.Config, in DiagnoseInput) (d Diagnosis) {
	d = Diagnosis{MemoryID: in.ID, Path: "recall"}
	add := func(name, status, code string, args ...string) {
		d.Stages = append(d.Stages, Stage{Name: name, Status: status, Code: code, Args: args})
	}
	defer d.finish()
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

	bundle := SessionStartInjectionWith(s, cfg, in.Scope, in.Options).MemoryIDs
	if in.Session != "" {
		if _, ids, ok := s.SessionBundle(in.Host, in.Session); ok {
			bundle = ids
		}
	}
	byID, why, _ := CandidatesAt(s, at(cfg, in.Scope), in.Options, bundle)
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
		add(StageEligible, No, "out_of_scope", m.Scope, in.Scope)
	case reason == "journal":
		add(StageEligible, No, "journal")
	case reason == ExcludedExpired:
		add(StageEligible, No, "expired", day(m.ExpiresAt))
	case reason == ExcludedSuperseded:
		add(StageEligible, No, "superseded", vw.Superseding(m), m.Topic)
	default:
		add(StageEligible, No, why[m.ID])
	}
	if vw.Of(m).ReviewDue {
		d.Notes = append(d.Notes, Note{Code: "review_due", Args: []string{day(memory.ReviewDate(m))}})
	}
	for _, src := range m.Sources {
		if src.Kind == memory.SourceFile && src.Hash != "" && memory.FileHash(src.Ref) != src.Hash {
			d.Notes = append(d.Notes, Note{Code: "source_changed", Args: []string{src.Ref}})
		}
	}
	if d.Stages[len(d.Stages)-1].Status != Yes {
		return d
	}

	observedKind := memory.EventInjectPrompt
	if d.Path == "session_rules" {
		observedKind = memory.EventInjectSessionStart
		inj := SessionStartInjectionWith(s, cfg, in.Scope, in.Options)
		if slices.Contains(inj.MemoryIDs, m.ID) {
			add(StageSelected, Yes, "in_bundle")
		} else {
			add(StageSelected, No, "not_in_bundle")
		}
	} else if strings.TrimSpace(in.Prompt) == "" {
		add(StageSelected, Unknown, "no_prompt")
	} else {
		d.selected(s, cfg, m, in.Prompt, byID, idSet(bundle))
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
		inj, plan := requestInjection(s, cfg, in.Scope, in.Prompt, in.Host, in.Session, in.Options)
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
		// 부르는 쪽)는 넣었음을 inject delivered로 알려야 한다(기획 · orbit-mem M-4).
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
func (d *Diagnosis) selected(s *memory.Store, cfg config.Config, m memory.Memory, prompt string, byID map[string]memory.Memory, held map[string]bool) {
	add := func(status, code string, args ...string) {
		d.Stages = append(d.Stages, Stage{Name: StageSelected, Status: status, Code: code, Args: args})
	}
	num := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	th := requestThresholds(cfg)
	words, score, cover, matched := recallMeasures(s, m, prompt)
	strong := passes(cfg, words, score, cover, matched)
	_, floor := recallFloor(s, th, prompt, byID, held)
	if strong && score >= floor {
		add(Yes, "matched", num(score))
		return
	}
	gate := candidateGateOf(cfg)
	top := topScore(th.found(s, prompt), byID, held)
	switch {
	case !gate.on():
		d.Notes = append(d.Notes, Note{Code: "candidate_off", Args: []string{fmt.Sprint(gate.maxLines)}})
	case len(words) >= minRecallWords && gate.pass(memory.RecallHit{Score: score, Coverage: cover, Matched: matched}, top):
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

// recallMeasures are the words the recall of the request matches (thresholds.words), m's find score and
// share of them (설계 5.1 4단계), and the words m has.
func recallMeasures(s *memory.Store, m memory.Memory, prompt string) (words []string, score, cover float64, matched []string) {
	words = thresholds{}.words(s, prompt) // 요청 회상의 낱말(위임이 아님): 문턱 값과 무관하다
	cover, matched = memory.Coverage(m, words)
	hits, _ := s.RecallHits(prompt)
	for _, h := range hits {
		if h.Memory.ID == m.ID { // 회상이 잰 값: 이어받은 별칭까지 센다
			score, cover, matched = h.Score, h.Coverage, h.Matched
		}
	}
	return words, score, cover, matched
}

// passes says whether the measures pass the gate of the work recall of a request (thresholds.pass).
func passes(cfg config.Config, words []string, score, cover float64, matched []string) bool {
	return len(words) >= minRecallWords &&
		requestThresholds(cfg).pass(memory.RecallHit{Score: score, Coverage: cover, Matched: matched})
}

func day(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02") }

func stamp(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02 15:04") }
