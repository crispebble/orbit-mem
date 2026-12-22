package memory

import "github.com/crispebble/orbit-mem/internal/place"

// 하루 한 번 정리(기획 · orbit-mem 4.3 H1~H4): 모델 없이 도는 정리 단계다. 예전에는 회고 마무리
// (Keeper.Judge·Settle)가 돌렸고, 이제는 세션 시작 훅이 하루 한 번 뒤 프로세스(orbit-mem tidy auto)로 돌린다.

// MetaTidyDay is the meta key holding the last day (YYYY-MM-DD) the daily tidy ran.
const MetaTidyDay = "tidy.day"

// SessionStateDays is how many days the pinned session bundles are kept. Claude Code keeps
// conversation logs 30 days by default (cleanupPeriodDays), so an older session is not resumed.
const SessionStateDays = 30

// TidyOptions are the settings the daily tidy reads.
type TidyOptions struct {
	// LedgerWindowDays was the period the change effects were judged over. The judging was removed (명세 · orbit-mem
	// 2판 6절); the setting stays read until the settings cleanup (계획 T9) and the tidy ignores it.
	LedgerWindowDays int
	Products         place.Map // product:? 기억을 옮길 제품 지도
}

// TidyResult is what one tidy did. A failed step does not stop the others.
type TidyResult struct {
	// Judged and Reverted counted the effect judging and its automatic undo, removed in 2판(명세 6절). They stay 0
	// until the tidy's output is reworded with the CLI (계획 T9).
	Judged    int      `json:"judged"`
	Reverted  int      `json:"reverted"`
	Closed    int      `json:"closed"`    // 닫은 끝난 제안
	Reviewed  int      `json:"reviewed"`  // 기한이 지나 낡음으로 바꾼 휘발 기억
	Moved     int      `json:"moved"`     // 제품 지도로 옮긴 product:? 기억
	DeadLinks int      `json:"deadLinks"` // 살아 있는 기억이 낡음·숨김 기억을 가리키는 연결(DeadLinkCount)
	Errors    []string `json:"errors"`
}

// Tidy runs the model-free tidy: it closes the settled proposals, removes expired volatile memories, moves
// product:? memories onto the product map and drops old session bundles and idempotency keys. Every change it
// makes to a memory is a ledger line of the daily channel (ChannelDaily), which the person or the conversation
// AI reverts. It judges nothing and undoes nothing by itself (명세 · orbit-mem 2판 6절).
func (s *Store) Tidy(o TidyOptions) TidyResult {
	r := TidyResult{Errors: []string{}}
	fail := func(err error) {
		if err != nil {
			r.Errors = append(r.Errors, err.Error())
		}
	}
	var err error
	r.Closed, err = s.CloseSettled()
	fail(err)
	rev, err := s.ReviewDue()
	r.Reviewed = rev.Expired
	fail(err)
	moved, err := s.MoveUnknown(o.Products)
	r.Moved = len(moved)
	fail(err)
	r.DeadLinks, err = s.DeadLinkCount()
	fail(err)
	fail(s.PruneSessionState(SessionStateDays))
	_, err = s.PruneSaveRequests(SaveRequestDays)
	fail(err)
	_, err = s.PruneMetricEvents(MetricEventDays)
	fail(err)
	fail(s.CloseOffMetrics())
	return r
}

// ClaimDay marks day under key unless it is already marked, in one statement, and says
// whether this call marked it. Of several processes claiming the same day only the first
// wins, so a daily job runs once even when two sessions start together.
func (s *Store) ClaimDay(key, day string) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE meta.value<>excluded.value`, key, day)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
