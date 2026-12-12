package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// 배우는 정리의 재료(계획 T6, D5c). DB에서 오는 것(세션에 넣은 기억, 세션이 저장한 기억, 중복 후보, 주제 없는 기억)은 여기서
// 읽고, 대화 기록에서 오는 것(사용자 발화 발췌·답·도구 호출 요지)은 호출하는 쪽이 넘긴 SessionDigest로 받는다. 이
// 패키지는 대화 기록을 읽지 않는다. 재료는 응답으로만 나가고 DB에는 쓰지 않는다(발화 원문을 남기지 않는다).

// LearnMaterialMaxRunes is the most characters the material's JSON has: past it the oldest sessions are left out.
//
// The host saves a tool response longer than about 50,000 characters to a file and replaces the result with a
// notice, and the cleanup agent has no tool that opens a file, so it would never read the material. Measured
// on the host: a response of 49,197 characters came through and one of 55,090 did not (characters, not bytes
// or tokens, are the edge). The response is this material plus the JSON around it, and the handler holds the
// whole response to 45,000 characters, so the limit sits well under the edge.
const LearnMaterialMaxRunes = 40000

const (
	// learnTopiclessLimit is how many memories without a topic the material lists, most recently changed first.
	learnTopiclessLimit = 100
	// learnDuplicateLimit is how many duplicate pairs the material lists, most alike first.
	learnDuplicateLimit = 50
	// learnTitleRunes is how much of a title the material carries.
	learnTitleRunes = 120
)

// LearnDigest is what a host's transcript says of one session, as the caller made it: the user's words
// (excerpts), the assistant's replies and the gist of its tool calls.
type LearnDigest struct {
	Prompts []string `json:"prompts,omitempty"`
	Replies []string `json:"replies,omitempty"`
	Tools   []string `json:"tools,omitempty"`
}

func (d LearnDigest) empty() bool { return len(d.Prompts)+len(d.Replies)+len(d.Tools) == 0 }

// SessionDigest gives the digest of one host session. A failure or an empty digest leaves that session's
// digest out; the rest of the material stays.
type SessionDigest func(host, session string) (LearnDigest, error)

// LearnOptions are what the caller decides for LearnMaterial and LearnReport.
type LearnOptions struct {
	// Digest reads a session's transcript digest. nil leaves every digest out.
	Digest SessionDigest
	// SkipAgent is the agent kind of the cleanup agent itself: an injection event whose data has this agentType
	// is not an injection into the session (the cleanup's own reading). "" skips nothing. The host hooks must
	// record agentType in the injection events for this to take effect.
	SkipAgent string
}

// LearnBrief is a memory as the material names it.
type LearnBrief struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	AppliesTo string `json:"appliesTo"`
}

func briefOf(m Memory) LearnBrief {
	return LearnBrief{ID: m.ID, Kind: m.Kind, Title: ClipRunes(m.Title, learnTitleRunes), AppliesTo: m.AppliesTo}
}

// LearnDuplicate is a pair of live memories of one scope alike enough to be one (similarity ≥ DefaultSimilarMin),
// one of them saved in a target session.
type LearnDuplicate struct {
	A     LearnBrief `json:"a"`
	B     LearnBrief `json:"b"`
	Score float64    `json:"score"`
}

// LearnSession is one target session.
type LearnSession struct {
	Host      string       `json:"host"`
	Session   string       `json:"session"`
	StartedAt int64        `json:"startedAt"`
	Injected  []string     `json:"injected,omitempty"` // 그 세션(과 그 서브에이전트)에 넣은 기억 id
	Saved     []string     `json:"saved,omitempty"`    // 그 세션이 저장한 기억 id
	Digest    *LearnDigest `json:"digest,omitempty"`
}

// LearnMaterial is what the cleanup agent works from.
type LearnMaterial struct {
	RunID      string           `json:"runId"`
	Since      int64            `json:"since"`
	Sessions   []LearnSession   `json:"sessions"` // 오래된 것부터
	Duplicates []LearnDuplicate `json:"duplicates,omitempty"`
	Topicless  []LearnBrief     `json:"topicless,omitempty"`
	// DroppedSessions is how many of the oldest sessions were left out to keep under LearnMaterialMaxRunes.
	DroppedSessions int `json:"droppedSessions,omitempty"`
	// DigestErrors is how many sessions' digests failed (left out).
	DigestErrors int `json:"digestErrors,omitempty"`
	// Runes is the characters of this material's JSON, this field's own value included (at most LearnMaterialMaxRunes).
	Runes int `json:"runes"`
}

// LearnMaterial gives the material of ticket's run: the human sessions of the run's host that started in
// (Since, Cutoff] of its ticket (Since is the last finished ticket's cutoff, or LearnFirstLookback before the
// ticket for the first; Cutoff is LearnSettle before the ticket), oldest first, each with the memories injected into it and saved in it and its digest
// (o.Digest), and the duplicate candidates and memories without a topic. The first call moves the run to
// the material state, its deadline to LearnRunTTL after the ticket was taken, and the run of misses to 0; a
// later call gives the material again. Only a live ticket gets it (ErrLearnTicket, ErrLearnExpired,
// ErrLearnFinished). It writes no part of the material.
func (s *Store) LearnMaterial(ticket string, o LearnOptions) (LearnMaterial, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return LearnMaterial{}, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	r, err := liveRunTx(tx, ticket, now)
	if err != nil {
		if errors.Is(err, ErrLearnExpired) {
			_ = tx.Commit()
		}
		return LearnMaterial{}, err
	}
	if r.state == LearnStateOpen {
		if _, err := tx.Exec(`UPDATE learn_runs SET state=?, material_at=?, expires_at=? WHERE id=? AND state=?`,
			LearnStateMaterial, now, r.createdAt+LearnRunTTL.Milliseconds(), r.id, LearnStateOpen); err != nil {
			return LearnMaterial{}, err
		}
		if err := resetLearnMissesTx(tx); err != nil {
			return LearnMaterial{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return LearnMaterial{}, err
	}
	m := LearnMaterial{RunID: r.id, Since: r.sinceAt, Sessions: []LearnSession{}}
	if m.Sessions, err = s.learnSessions(r, o); err != nil {
		return m, err
	}
	for i, ss := range m.Sessions {
		if o.Digest == nil {
			break
		}
		d, err := o.Digest(ss.Host, ss.Session)
		if err != nil {
			m.DigestErrors++
			continue
		}
		if !d.empty() {
			m.Sessions[i].Digest = &d
		}
	}
	if m.Duplicates, m.Topicless, err = s.learnDuplicatesAndTopicless(m.Sessions); err != nil {
		return m, err
	}
	m.fit()
	return m, nil
}

// fit leaves out the oldest sessions, then the tail of the topicless and duplicate lists, until the JSON is
// at most LearnMaterialMaxRunes characters with Runes filled in, and sets Runes to that length.
func (m *LearnMaterial) fit() { m.Refit(LearnMaterialMaxRunes) }

// Refit leaves out more of the material, the same way fit does, until its JSON is at most limit characters
// (limit is at most LearnMaterialMaxRunes in practice; a material already within it is left as it is).
// It sets Runes to the length. The caller uses it when the response around the material is longer than the
// limit allows.
func (m *LearnMaterial) Refit(limit int) {
	// 재는 동안 Runes는 상한 값이다: 상한 이하의 어떤 값도 이보다 자릿수가 많지 않으니, 잰 길이가 상한 이하면 실제 값을
	// 채운 뒤에도 상한 이하다.
	measure := func() int {
		m.Runes = limit
		b, _ := json.Marshal(m)
		return utf8.RuneCount(b)
	}
	defer func() {
		// 자기 길이를 담는 칸이라 자릿수가 줄면 길이도 준다: 같아질 때까지 다시 잰다(값은 줄기만 해서 몇 번 안에 멈춘다).
		for range 8 {
			b, _ := json.Marshal(m)
			if n := utf8.RuneCount(b); n != m.Runes {
				m.Runes = n
				continue
			}
			return
		}
	}()
	n := measure()
	for n > limit {
		switch {
		case len(m.Sessions) > 0:
			m.Sessions = m.Sessions[1:]
			m.DroppedSessions++
		case len(m.Topicless) > 0:
			m.Topicless = m.Topicless[:len(m.Topicless)-1]
		case len(m.Duplicates) > 0:
			m.Duplicates = m.Duplicates[:len(m.Duplicates)-1]
		default:
			m.Runes = n
			return
		}
		n = measure()
	}
	m.Runes = n
}

// learnInjectKinds are the events that put memories into a session.
var learnInjectKinds = []string{EventInjectSessionStart, EventInjectPrompt, EventInjectTool, EventInjectSubagent}

func (s *Store) learnSessions(r learnRun, o LearnOptions) ([]LearnSession, error) {
	rows, err := s.db.Query(`SELECT host, session, started_at FROM activity WHERE `+learnSessionsWhere+` ORDER BY started_at, session`,
		r.sinceAt, r.cutoffAt, r.host, r.host)
	if err != nil {
		return nil, err
	}
	var out []LearnSession
	for rows.Next() {
		var ss LearnSession
		if err := rows.Scan(&ss.Host, &ss.Session, &ss.StartedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, ss)
	}
	rows.Close()
	for i := range out {
		if out[i].Injected, err = learnInjected(s.db, out[i].Host, out[i].Session, o.SkipAgent); err != nil {
			return nil, err
		}
		if out[i].Saved, err = learnSaved(s.db, out[i].Session); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// learnInjected is the distinct memory ids injected into a host session or its subagents (request keys
// "<session>/<agent>"), in the order first injected, leaving out events of skipAgent.
func learnInjected(q querier, host, session, skipAgent string) ([]string, error) {
	// 접두 비교의 길이는 SQLite가 센다(length·substr 모두 글자 단위): Go의 바이트 길이를 넘기면 ASCII가 아닌 세션 id에서 어긋난다.
	rows, err := q.Query(`SELECT data FROM events WHERE kind IN (?,?,?,?) AND host=? AND (session=? OR substr(session,1,length(?)+1)=?||'/')
		AND (?='' OR COALESCE(json_extract(data,'$.agentType'),'')<>?) ORDER BY id`,
		learnInjectKinds[0], learnInjectKinds[1], learnInjectKinds[2], learnInjectKinds[3], host, session,
		session, session, skipAgent, skipAgent)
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
			if id != "" && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out, rows.Err()
}

// learnSaved is the memories saved in a session (sighting_sessions keys a subagent's save by its parent).
func learnSaved(q querier, session string) ([]string, error) {
	key := SessionKey(session)
	if key == "" {
		return nil, nil
	}
	rows, err := q.Query(`SELECT memory_id FROM sighting_sessions WHERE session=? GROUP BY memory_id ORDER BY MIN(at), memory_id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// learnDuplicatesAndTopicless reads the live memories once: the pairs where a memory saved in a target
// session is alike another live memory of its scope, and the live memories without a topic (journals aside).
func (s *Store) learnDuplicatesAndTopicless(sessions []LearnSession) ([]LearnDuplicate, []LearnBrief, error) {
	live, err := s.list([]string{StateCandidate, StateConfirmed})
	if err != nil {
		return nil, nil, err
	}
	byID := map[string]Memory{}
	tokens := map[string]tokenSet{}
	for _, m := range live {
		byID[m.ID] = m
	}
	tok := func(m Memory) tokenSet {
		t, ok := tokens[m.ID]
		if !ok {
			t = memoryTokens(m.Title, m.Topic, m.Tags, m.Body)
			tokens[m.ID] = t
		}
		return t
	}
	var dups []LearnDuplicate
	seen := map[string]bool{}
	for _, ss := range sessions {
		for _, id := range ss.Saved {
			a, ok := byID[id]
			if !ok {
				continue
			}
			for _, b := range live {
				if b.ID == a.ID || b.Scope != a.Scope {
					continue
				}
				pair := a.ID + "\x00" + b.ID
				if b.ID < a.ID {
					pair = b.ID + "\x00" + a.ID
				}
				if seen[pair] {
					continue
				}
				seen[pair] = true
				if sc := similarity(tok(a), tok(b)); sc >= DefaultSimilarMin {
					dups = append(dups, LearnDuplicate{A: briefOf(a), B: briefOf(b), Score: sc})
				}
			}
		}
	}
	slices.SortStableFunc(dups, func(x, y LearnDuplicate) int {
		switch {
		case x.Score > y.Score:
			return -1
		case x.Score < y.Score:
			return 1
		}
		return strings.Compare(x.A.ID+x.B.ID, y.A.ID+y.B.ID)
	})
	if len(dups) > learnDuplicateLimit {
		dups = dups[:learnDuplicateLimit]
	}
	var bare []Memory
	for _, m := range live {
		if m.Topic == "" && m.Kind != KindJournal {
			bare = append(bare, m)
		}
	}
	slices.SortStableFunc(bare, func(x, y Memory) int {
		switch {
		case x.UpdatedAt > y.UpdatedAt:
			return -1
		case x.UpdatedAt < y.UpdatedAt:
			return 1
		}
		return strings.Compare(x.ID, y.ID)
	})
	var topicless []LearnBrief
	for _, m := range bare {
		if len(topicless) == learnTopiclessLimit {
			break
		}
		topicless = append(topicless, briefOf(m))
	}
	return dups, topicless, nil
}

// learnInjectedHas says whether memory id was injected into a host session (its subagents included,
// skipAgent's events left out).
func learnInjectedHas(q querier, host, session, id, skipAgent string) (bool, error) {
	ids, err := learnInjected(q, host, session, skipAgent)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return slices.Contains(ids, id), nil
}
