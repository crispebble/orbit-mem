package memory

// 보존 등급·재검토일·주제(기획 · Orbit Code K15). 휘발 기억은 정한 날이 지나면 회상에서 빠지고,
// 재검토일이 지난 기억(마지막 확인 뒤 90일, 보통 기억도)은 회상에 「재검토 후보」로 표시되며, 같은 범위·주제의 여러 버전은 최신 하나만 회상한다.
// 오래 쓰지 않은 후보는 낡음이 된다(설계 · orbit-mem 2판 18.4).

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// Retention classes. Normal is stored as "".
const (
	RetentionVolatile = "volatile" // 휘발: 1~7일 뒤 회상에서 빠진다
	RetentionNormal   = ""         // 보통(기본): 만료·재검토일 없음(주면 둔다)
	RetentionDurable  = "durable"  // 영구: 만료 없음, 재검토일(기본 90일)이 지나면 낡음 후보
)

// Lifecycle defaults.
const (
	DefaultVolatileDays = 7
	MaxVolatileDays     = 7
	DefaultReviewDays   = 90
	maxReviewDays       = 3650
)

// Freshness verdicts of a live memory.
const (
	FreshOK        = ""
	FreshExpired   = "expired"    // 휘발 기억의 날이 지남: 회상하지 않는다
	FreshReviewDue = "review_due" // 재검토일이 지남: 회상은 하되 낡음 후보로 표시한다
)

const dayMs = int64(24 * time.Hour / time.Millisecond)

// NormalizeRetention maps the names a caller may give to the stored class.
func NormalizeRetention(r string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "", "normal", "standard":
		return RetentionNormal, true
	case RetentionVolatile:
		return RetentionVolatile, true
	case RetentionDurable:
		return RetentionDurable, true
	}
	return "", false
}

// TopicKey is the stored form of a topic: normalized, spaces collapsed.
func TopicKey(topic string) string { return TitleKey(topic) }

func (in *SaveInput) validateLifecycle() error {
	r, ok := NormalizeRetention(in.Retention)
	if !ok {
		return i18n.Errorf("memory.err.retention", ErrInvalid)
	}
	in.Retention = r
	if r == RetentionVolatile {
		if in.TTLDays == 0 {
			in.TTLDays = DefaultVolatileDays
		}
		if in.TTLDays < 1 || in.TTLDays > MaxVolatileDays {
			return i18n.Errorf("memory.err.volatile_days", ErrInvalid, MaxVolatileDays)
		}
	} else if in.TTLDays != 0 {
		return i18n.Errorf("memory.err.ttl_volatile_only", ErrInvalid)
	}
	if r == RetentionDurable && in.ReviewAfterDays == 0 {
		in.ReviewAfterDays = DefaultReviewDays
	}
	if in.ReviewAfterDays < 0 || in.ReviewAfterDays > maxReviewDays {
		return i18n.Errorf("memory.err.review_days", ErrInvalid, maxReviewDays)
	}
	in.Topic = TopicKey(in.Topic)
	if len([]rune(in.Topic)) > 200 {
		return i18n.Errorf("memory.err.topic_size", ErrInvalid)
	}
	return nil
}

// lifecycle puts the checked lifecycle of in on a new memory made at at.
func (in SaveInput) lifecycle(m *Memory, at int64) {
	m.Retention, m.Topic, m.ReviewDays = in.Retention, in.Topic, in.ReviewAfterDays
	if in.Retention == RetentionVolatile {
		m.ExpiresAt = at + int64(in.TTLDays)*dayMs
	}
	switch {
	case in.ReviewAfterDays > 0:
		m.ReviewAt = at + int64(in.ReviewAfterDays)*dayMs
	case in.Retention != RetentionVolatile:
		// 만든 것이 첫 확인이다: 마지막 확인은 재검토일이 기억하고, 확인일 때만 밀린다(confirm).
		m.ReviewAt = at + DefaultReviewDays*dayMs
	}
}

// confirm records a confirmation of m at now (생성·사용자 말의 수정·다른 세션에서 다시 나옴·유지로 정함): the review
// date moves to now plus the memory's cadence, 90 days when it has none. The review date is where the last
// confirmation is kept, so a write that is no confirmation (an alias or tag fix by the AI, a state change, a
// migration or re-index) leaves it. A volatile memory has its expiry instead and keeps no review date of its own.
func (m *Memory) confirm(now int64) {
	if m.Retention == RetentionVolatile && m.ReviewAt == 0 {
		return
	}
	days := m.ReviewDays
	if days <= 0 {
		days = DefaultReviewDays
	}
	m.ReviewAt = now + int64(days)*dayMs
}

// holdReview fixes the review date of a live, not volatile memory that has none at its last change plus 90
// days, before a write that is no confirmation moves the last change: otherwise the fallback of Freshness would
// follow the change and an alias fix by the AI would rewind the clock. Call it before UpdatedAt is moved.
func (m *Memory) holdReview() {
	if m.ReviewAt == 0 && m.Retention != RetentionVolatile && m.UpdatedAt > 0 && (m.State == StateCurrent) {
		m.ReviewAt = m.UpdatedAt + DefaultReviewDays*dayMs
	}
}

// confirmCheckTx says whether memory id coming up again in session is a confirmation: it is when the session
// is a known one and the memory was not seen in it before (recordSightingTx and the creation of a confirmed
// memory write the session). A session not known (legacySession of before schema 6, or none) and a subagent
// of the session (SessionKey) are not another session. Call it before the sighting is written.
func confirmCheckTx(tx *sql.Tx, id, session string) (bool, error) {
	key := SessionKey(session)
	if key == "" || key == legacySession {
		return false, nil
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sighting_sessions WHERE memory_id=? AND session=?`, id, key).Scan(&n); err != nil {
		return false, err
	}
	return n == 0, nil
}

// Freshness says whether a memory has run out (volatile past its days) or is
// due for review at now (L-1: 90 days after its last confirmation, a normal memory too). Expiry comes first.
// The review date holds the last confirmation; without one a non-volatile memory counts from its last change.
func (m Memory) Freshness(now time.Time) string {
	t := now.UnixMilli()
	switch {
	case m.ExpiresAt > 0 && t >= m.ExpiresAt:
		return FreshExpired
	case m.ReviewAt > 0 && t >= m.ReviewAt:
		return FreshReviewDue
	case m.ReviewAt == 0 && m.Retention != RetentionVolatile && m.UpdatedAt > 0 && t >= m.UpdatedAt+DefaultReviewDays*dayMs:
		// 재검토일이 없는 기억(후보·확정이 아니던 때 만들어져 이행이 채우지 못한 것)은 마지막으로 고친 시각이 기준이다.
		return FreshReviewDue
	}
	return FreshOK
}

// AgeWeight is the age decay of recall ranking: full weight for 30 days since
// the memory last changed or came up again, half to 180 days, then a quarter.
// Relevance still leads; the weight only reorders memories of equal relevance.
func AgeWeight(m Memory, now time.Time) float64 {
	age := now.Sub(time.UnixMilli(m.UpdatedAt))
	switch {
	case age <= 30*24*time.Hour:
		return 1
	case age <= 180*24*time.Hour:
		return 0.5
	}
	return 0.25
}

// TopicHeads maps each (scope, kind group, topic) to its newest memory: the current value. The key has the kind
// group as the topic seat has (seatOf): a fact and a rule of one topic are two places, and neither hides the other.
type TopicHeads map[string]string

func topicKeyOf(scope, kind, topic string) string {
	return scope + "\x00" + KindGroup(kind) + "\x00" + topic
}

// Superseding is the newer memory of m's topic that recall serves instead of
// m, or "" when m is the current value or has no topic.
func (h TopicHeads) Superseding(m Memory) string {
	if m.Topic == "" {
		return ""
	}
	if head := h[topicKeyOf(m.Scope, m.Kind, m.Topic)]; head != m.ID {
		return head
	}
	return ""
}

// TopicHeads reads the current value of every place (scope, kind group, topic): the newest current memory there,
// which is the topic seat's holder (seat.go) or a newer volatile one that lies over it while it lasts. A place
// with no current memory takes its newest superseded or removed one, so an older value does not come back when
// the newest one is put away. Volatile memories past their days do not count. A memory whose sources are all untrusted or system never leads (명세 · orbit-mem 2판
// 10절: it takes no topic's place): saves are confirmed whatever their source, so without this a web page saved
// last would hide the user's rule of the same topic, pinned or not.
func (s *Store) TopicHeads() (TopicHeads, error) {
	// 출처 등급을 먼저 다 읽는다: 줄을 연 채 다른 질의를 하면 연결 하나에서 막힌다.
	trusts, err := readTrusts(s.db, `memory_id IN (SELECT id FROM memories WHERE topic<>'')`)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT scope, kind, topic, id FROM memories WHERE topic<>''
		AND NOT (expires_at>0 AND expires_at<=?) ORDER BY state=? DESC, created_at DESC, id`, s.nowMs(), StateCurrent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h := TopicHeads{}
	for rows.Next() {
		var scope, kind, topic, id string
		if err := rows.Scan(&scope, &kind, &topic, &id); err != nil {
			return nil, err
		}
		if t, ok := trusts[id]; ok && Untrusted(t) {
			continue
		}
		if k := topicKeyOf(scope, kind, topic); h[k] == "" {
			h[k] = id
		}
	}
	return h, rows.Err()
}

// ReviewResult counts what ReviewDue did.
type ReviewResult struct {
	Expired int `json:"expired"` // 날이 지난 휘발 기억을 낡음으로 바꿈
}

// ReviewDue settles the lifecycle: an expired volatile memory is marked stale
// as an automatic change (in the ledger), the user's words included. A memory
// past its review date gets no proposal; recall marks it 「재검토 후보」 and the
// AI checks it with the user while working (설계 · orbit-mem 2판 18.3).
func (s *Store) ReviewDue() (ReviewResult, error) {
	var res ReviewResult
	live, err := s.List(StateCurrent)
	if err != nil {
		return res, err
	}
	now := s.Now()
	var errs []error
	for _, m := range live {
		if m.Freshness(now) != FreshExpired {
			continue
		}
		out, err := s.SubmitChange(ProposalInput{Kind: ProposalStale, Title: "휘발 기억의 날이 지남: " + m.Title,
			Body: fmt.Sprintf("휘발 기억(%s)이 %s에 끝났습니다.", m.ID, Day(time.UnixMilli(m.ExpiresAt))), MemoryIDs: []string{m.ID}},
			Who{Actor: ActorAutomation})
		switch {
		case err == nil && out.Applied:
			res.Expired++
		case err == nil: // 적용되지 않은 까닭이 있으면(자동 변경 규칙이 건너뜀) 다음 날 다시 본다
		case !errors.Is(err, ErrDuplicateProposal) && !errors.Is(err, ErrAutoSkip):
			errs = append(errs, err)
		}
	}
	return res, errors.Join(errs...)
}

// Reviewed records that a memory was looked at and still holds: its review
// date moves on by its cadence (90 days when it has none) from now. It keeps
// the memory's content. Any writer may mark it (명세 · orbit-mem 2판 6절: 「reviewed는 아무나」).
func (s *Store) Reviewed(id string, w Who) (Memory, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	m, err := getTx(tx, id)
	if err != nil {
		return m, err
	}
	if m.State != StateCurrent {
		return m, i18n.Errorf("memory.err.review_live_only", ErrInvalid, id, m.State)
	}
	if m.ReviewDays <= 0 {
		m.ReviewDays = DefaultReviewDays
	}
	now := s.nowMs()
	m.ReviewAt = now + int64(m.ReviewDays)*dayMs
	m.Version++
	m.UpdatedAt = now
	reason := "재검토함"
	if w.actor() != ActorUser {
		reason += " (" + w.actor() + ")"
	}
	if err := writeTx(tx, m, "reviewed", reason, now); err != nil {
		return m, err
	}
	if err := tx.Commit(); err != nil {
		return m, err
	}
	return s.Get(id)
}
