package memory

// 보존 등급·재검토일·주제. 휘발 기억은 정한 날이 지나면 회상에서 빠지고,
// 재검토일이 지난 기억(마지막 확인 뒤 90일, 보통 기억도)은 회상에 「재검토 후보」로 표시되며, 같은 범위·주제의 여러 버전은 최신 하나만 회상한다.
// 그 가운데 주기를 90일보다 짧게 정한 것은 확인 전까지 자동으로 넣지 않는다(HeldForReview).
// 오래 쓰지 않은 후보는 낡음이 된다.

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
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
	FreshReviewDue = "review_due" // 재검토일이 지남: 낡음 후보로 표시한다. 자동 주입에서 빼는지는 HeldForReview가 가른다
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
	if in.ReviewAfterDays != 0 {
		if err := checkReviewDays(in.ReviewAfterDays); err != nil {
			return err
		}
	}
	in.Topic = TopicKey(in.Topic)
	if len([]rune(in.Topic)) > 200 {
		return i18n.Errorf("memory.err.topic_size", ErrInvalid)
	}
	return nil
}

// checkReviewDays refuses a review period outside 1 to maxReviewDays days.
func checkReviewDays(days int) error {
	if days < 1 || days > maxReviewDays {
		return i18n.Errorf("memory.err.review_days", ErrInvalid, maxReviewDays)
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

// confirm records a confirmation of m at now: its making, a save of its title once more, an edit of what it says by
// anyone (confirmsReview), a reviewed mark or a version put back. The review date moves to now plus the memory's
// cadence, 90 days when it has none. The review date is where the last confirmation is kept, so a write that is no
// confirmation (a state change, a pin, a link, a migration or re-index, and for a held memory any change that leaves
// its title and body) leaves it. A volatile memory with no period of its own has its expiry instead and no review
// date.
func (m *Memory) confirm(now int64) {
	if m.Retention == RetentionVolatile && m.ReviewAt == 0 && m.ReviewDays <= 0 {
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

// HeldForReview says whether m is kept out of everything that is put into a session on its own until someone
// confirms it: it was given a review period shorter than DefaultReviewDays and it is due for review at now. A
// short period says that the memory may stop being true soon. One with no period of its own, or a period of
// DefaultReviewDays or longer, is only marked and ranked lower. A volatile memory is never held: its expiry
// (MaxVolatileDays at most) already ends it, and holding it would leave its topic empty, as it stays the topic's
// head and hides the older value. A held memory stays findable: nothing about it changes, and a confirmation
// moves its review date (confirm).
func (m Memory) HeldForReview(now time.Time) bool {
	return m.hasShortPeriod() && m.Freshness(now) == FreshReviewDue
}

// hasShortPeriod says whether m is one that is held once its review date has passed (HeldForReview).
func (m Memory) hasShortPeriod() bool {
	return m.Retention != RetentionVolatile && m.ReviewDays > 0 && m.ReviewDays < DefaultReviewDays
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

func topicKeyOf(scope, project, kind, topic string) string {
	if scope == place.ScopeUnknown { // seatOf와 같다: 「이 폴더에서만」은 폴더마다 다른 자리다
		scope += "\x00" + project
	}
	return scope + "\x00" + KindGroup(kind) + "\x00" + topic
}

// TopicSeat names the place a memory of a topic takes, the same in every DB: two memories of one seat say the same
// thing at different times. "" for a memory without a topic.
func (m Memory) TopicSeat() string {
	if m.Topic == "" {
		return ""
	}
	return topicKeyOf(m.Scope, m.Project, m.Kind, m.Topic)
}

// Superseding is the newer memory of m's topic that recall serves instead of
// m, or "" when m is the current value or has no topic.
func (h TopicHeads) Superseding(m Memory) string {
	if m.Topic == "" {
		return ""
	}
	if head := h[topicKeyOf(m.Scope, m.Project, m.Kind, m.Topic)]; head != m.ID {
		return head
	}
	return ""
}

// TopicHeads reads the current value of every place (scope, kind group, topic): the newest current memory there,
// which is the topic seat's holder (seat.go) or a newer volatile one that lies over it while it lasts. A place
// with no current memory takes its newest superseded or removed one, so an older value does not come back when
// the newest one is put away. Volatile memories past their days do not count. A memory whose sources are all untrusted or
// system never leads (it takes
// no topic's place): saves are confirmed whatever their source, so without this a web page saved
// last would hide the user's rule of the same topic, pinned or not.
func (s *Store) TopicHeads() (TopicHeads, error) { return topicHeadsTx(s.db, s.nowMs(), "") }

// topicHeadsTx is TopicHeads at now, of the memories that where picks (SQL that begins with AND, with its
// args; "" is all).
func topicHeadsTx(q querier, now int64, where string, args ...any) (TopicHeads, error) {
	// 출처 등급을 먼저 다 읽는다: 줄을 연 채 다른 질의를 하면 연결 하나에서 막힌다. 믿지 않는 기억만 건너뛰니, 사용자 말도
	// owner·agent도 아닌 출처가 있는 기억의 등급만 읽는다. 등급 칸이 없는 DB에는 믿지 않는 출처가 없다(종류가 주는 등급은
	// owner나 agent다).
	trusts, err := readTrusts(q, `memory_id IN (SELECT memory_id FROM sources WHERE kind<>'quote' AND trust NOT IN ('','owner','agent'))`)
	if noTrustColumn(err) {
		trusts, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT scope, project, kind, topic, id FROM memories WHERE topic<>''
		AND NOT (expires_at>0 AND expires_at<=?) `+where+` ORDER BY state=? DESC, created_at DESC, id`, append(append([]any{now}, args...), StateCurrent)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h := TopicHeads{}
	for rows.Next() {
		var scope, project, kind, topic, id string
		if err := rows.Scan(&scope, &project, &kind, &topic, &id); err != nil {
			return nil, err
		}
		if t, ok := trusts[id]; ok && Untrusted(t) {
			continue
		}
		if k := topicKeyOf(scope, project, kind, topic); h[k] == "" {
			h[k] = id
		}
	}
	return h, rows.Err()
}

// ReviewResult counts what ReviewDue did.
type ReviewResult struct {
	Expired int `json:"expired"` // 날이 지난 휘발 기억을 낡음으로 바꿈
}

// ReviewDue settles the lifecycle: an expired volatile memory is removed by the daily tidy (ChannelDaily, one
// ledger line each, kind ChangeExpire), the user's words included (「만료되면 removed」). A
// memory past its review date gets no proposal and keeps its state; recall marks it 「재검토 후보」 (or leaves it
// out, HeldForReview) and the AI checks it with the user while working.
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
		removed := StateRemoved
		_, err := s.Update(UpdateInput{ID: m.ID, State: &removed, Action: StateRemoved, ExpectState: StateCurrent,
			Reason: fmt.Sprintf("휘발 기억의 날이 지남: %s에 끝났습니다.", Day(time.UnixMilli(m.ExpiresAt))),
			Who:    Who{Actor: ActorAutomation, Channel: ChannelDaily}, changeKind: ChangeExpire})
		switch {
		case err == nil:
			res.Expired++
		case !errors.Is(err, ErrAutoSkip): // 그사이 다른 쪽이 바꿨으면 할 일이 없다
			errs = append(errs, err)
		}
	}
	return res, errors.Join(errs...)
}

// Reviewed records that a memory was looked at and still holds: its review
// date moves on by its cadence (90 days when it has none) from now. It keeps
// the memory's content. Any writer whose channel may edit may mark it (「reviewed는 아무나」); the web page may
// not (ErrNotAllowed).
func (s *Store) Reviewed(id string, w Who) (Memory, error) {
	m, _, err := s.ReviewedWith(id, 0, w)
	return m, err
}

// ReviewedWith is Reviewed that also gives the ledger line of the change. days, when not 0, is the memory's review
// period from now on (1 to 3,650).
func (s *Store) ReviewedWith(id string, days int, w Who) (Memory, string, error) {
	if _, err := checkWrite(w, OpEdit, ""); err != nil {
		return Memory{}, "", err
	}
	if days != 0 {
		if err := checkReviewDays(days); err != nil {
			return Memory{}, "", err
		}
	}
	var m Memory
	var change string
	reason := "재검토함"
	if w.actor() != ActorUser {
		reason += " (" + w.actor() + ")"
	}
	err := s.changeThenTx(func(tx *sql.Tx) error {
		err := s.late(tx).edits(id)
		if err != nil {
			return err
		}
		if m, err = getTx(tx, id); err != nil {
			return err
		}
		if m.State != StateCurrent {
			return i18n.Errorf("memory.err.review_live_only", ErrInvalid, id, m.State)
		}
		now := s.nowMs()
		confirmed := s.late(tx).confirmed(m, m, now)
		if days != 0 {
			m.ReviewDays = days
		}
		if m.ReviewDays <= 0 {
			m.ReviewDays = DefaultReviewDays
		}
		m.ReviewAt = confirmed + int64(m.ReviewDays)*dayMs
		m.Version++
		m.UpdatedAt = now
		cs := beginChange(tx)
		defer cs.close(tx)
		if err := writeTx(tx, m, "reviewed", reason, now); err != nil {
			return err
		}
		if err := s.closeSeenSplitsTx(tx, id, splitReviewed); err != nil {
			return err
		}
		change, err = s.finishChangeTx(tx, cs, Change{Kind: ChangeReviewed, Basis: reason}, w)
		return err
	}, func(*sql.Tx) error { return nil }, func(tx *sql.Tx) error {
		done, err := s.writeJudgedTx(tx, lateWrite{main: id, change: Change{Kind: ChangeReviewed, Basis: reason}, who: w, action: "reviewed", reason: reason, looked: true,
			only: func(seen, mine Content) Content {
				seen.ReviewDays, seen.ReviewDue = mine.ReviewDays, mine.ReviewDue
				return seen
			}})
		change = done.change
		return err
	})
	if err != nil {
		return m, "", err
	}
	if r := s.Late.again(); r != nil {
		change = r.ChangeID
	}
	m, err = s.getWritten(id)
	return m, change, err
}
