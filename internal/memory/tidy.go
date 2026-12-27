package memory

import "github.com/crispebble/orbit-mem/internal/place"

// 하루 한 번 정리: 모델 없이 도는 정리 단계다. 예전에는 회고 마무리
// (Keeper.Judge·Settle)가 돌렸고, 이제는 세션 시작 훅이 하루 한 번 뒤 프로세스(orbit-mem tidy auto)로 돌린다.

// MetaTidyDay is the meta key holding the last day (YYYY-MM-DD) the daily tidy ran.
const MetaTidyDay = "tidy.day"

// SessionStateDays is how many days the pinned session bundles are kept. Claude Code keeps
// conversation logs 30 days by default (cleanupPeriodDays), so an older session is not resumed.
const SessionStateDays = 30

// TidyOptions are the settings the daily tidy reads.
type TidyOptions struct {
	Products place.Map // product:? 기억을 옮길 제품 지도
	// 보관(retention.go): 0이면 그 종류는 세지도 알리지도 지우지도 않는다.
	HistoryDays  int    // 주입 기록과 쉬는 세션의 표시를 남기는 날수
	SnapshotKeep int    // 바꾸기 전 사본(before-*)을 종류마다 남기는 개수
	Backups      string // 그 사본이 있는 폴더. 비면 사본을 건드리지 않는다
}

// TidyResult is what one tidy did. A failed step does not stop the others.
type TidyResult struct {
	// Judged and Reverted counted the effect judging and its automatic undo, removed in 2판(명세 6절). They are
	// always 0 and stay so that a reader of the JSON output still finds them.
	Judged    int `json:"judged"`
	Reverted  int `json:"reverted"`
	Closed    int `json:"closed"`    // 닫은 끝난 제안
	Reviewed  int `json:"reviewed"`  // 기한이 지나 치운 휘발 기억
	Moved     int `json:"moved"`     // 제품 지도로 옮긴 product:? 기억
	DeadLinks int `json:"deadLinks"` // 현재 기억이 대체된·치운 기억을 가리키는 연결(DeadLinkCount)
	// 보관(retention.go): 이번에 줄인 것. 알림을 마치지 않은 종류는 0이다.
	Totaled       int      `json:"totaled"`       // 하루 합계로 바꾼 주입 기록
	Marks         int      `json:"marks"`         // 지운 세션 표시
	Snapshots     int      `json:"snapshots"`     // 지운 바꾸기 전 사본
	SnapshotBytes int64    `json:"snapshotBytes"` // 그 사본의 크기
	Errors        []string `json:"errors"`
}

// Tidy runs the model-free tidy: it closes the settled proposals, removes expired volatile memories, moves
// product:? memories onto the product map, drops old session bundles and idempotency keys, and removes the old
// records the user was told of (retention.go). Every change it
// makes to a memory is a ledger line of the daily channel (ChannelDaily), which the person or the conversation
// AI reverts. It judges nothing and undoes nothing by itself.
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
	for _, err := range s.tidyRetention(o, &r) { // 지표를 켠 기간을 닫은 뒤에 돈다: 그 기간의 기록은 더 오래 남긴다
		fail(err)
	}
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
