package memory

import (
	"database/sql"
	"errors"
	"strconv"
)

// 배우는 정리의 읽기 쪽(계획 · 묻지 않고 알아서 하는 기억 관리 T8). learn.go의 LearnDue·LearnStatus는 읽기처럼 보여도 먼저
// 만료 처리를 쓴다. 세션 시작과 첫 요청의 훅은 짧은 잠금 대기(readBusy) 안에서 일하고 읽기 전용으로 열릴 수도 있어, 거기서
// 쓰기가 막히면 오류가 난다. 이 파일의 조회는 아무것도 쓰지 않는다: 만료는 「지금 시각이 expires_at 이후인가」로 읽는 쪽이
// 판정하고, 연속 미실행 수(meta learn.misses)는 읽기만 한다. 만료를 쓰는 일은 표를 잡는 LearnAcquire가 이어서 맡는다.
//
// 쓰기는 두 가지뿐이고 둘 다 사실을 알린 뒤에만 부른다: 결과를 보였다(LearnShownThrough), 미실행 알림을 보였다(LearnAlertTold).
// 쓰지 못하면 오류를 돌려주고, 호출한 쪽은 그것을 삼킨다: 다음 세션이 같은 줄을 한 번 더 낸다(줄이 없어지는 쪽이 아니다).

// metaLearnAlertTold is the meta key holding the alert token the miss alert was last shown for.
const metaLearnAlertTold = "learn.alert_told"

// LearnDueReadOnly is LearnDue without its write: the answer a ticket taken now would get, except that a
// live run whose time ran out is not counted as live (it is expired by the next LearnAcquire). It can run
// on a store opened read only.
func (s *Store) LearnDueReadOnly(host string) (LearnDueInfo, error) {
	now := s.nowMs()
	d, err := learnDueTx(s.db, host, now)
	if err != nil {
		return d, err
	}
	var live int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM learn_runs WHERE `+learnLiveSQL+` AND expires_at>?`, now).Scan(&live); err != nil {
		return d, err
	}
	d.Live = live > 0
	d.Due = !d.Live && (d.LastDoneAt == 0 || now-d.LastDoneAt > LearnInterval.Milliseconds()) && d.Sessions >= LearnMinSessions
	return d, nil
}

// SessionPromptCount is how many requests of a person the activity log holds for the session, and whether
// the session has a row at all. A request is added to the row after its recall is computed, so the count a
// recall reads is the number of requests before the one it is answering: 0 with a row is the session's first.
func (s *Store) SessionPromptCount(host, session string) (prompts int, found bool, err error) {
	err = s.db.QueryRow(`SELECT prompts FROM activity WHERE host=? AND session=?`, host, session).Scan(&prompts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return prompts, err == nil, err
}

// LearnResult is what the latest finished cleanup that was not shown yet changed, for the one result line.
// Followed and Violated are the use verdicts written while that run was open (the cleanup agent is what writes
// them then); the run's own counts keep the verdicts together as judgment.
type LearnResult struct {
	RunID       string
	DoneAt      int64
	Corrections int
	Followed    int
	Violated    int
	Merged      int
	Stale       int
}

// Total is the changes the line counts. Zero means there is nothing to tell.
func (r LearnResult) Total() int {
	return r.Corrections + r.Followed + r.Violated + r.Merged + r.Stale
}

// LearnView is the cleanup's state as a session start tells it, read without a write.
type LearnView struct {
	LastDoneAt int64
	// Misses is the run of tickets that expired without taking their material, as the last write counted it.
	Misses int
	// Alert is true when Misses reached LearnAlertMisses and this run of misses was not told yet.
	Alert bool
	// AlertToken names the run of misses (the newest run that took its material): LearnAlertTold with it
	// keeps the alert from showing again until a cleanup takes its material and then misses again.
	AlertToken string
	// Result is the latest finished run whose result was not shown, nil when there is none.
	Result *LearnResult
}

// LearnView reads the state. It writes nothing and runs on a store opened read only.
func (s *Store) LearnView() (LearnView, error) {
	var v LearnView
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(done_at),0) FROM learn_runs WHERE state=?`, LearnStateDone).Scan(&v.LastDoneAt); err != nil {
		return v, err
	}
	var misses string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaLearnMisses).Scan(&misses); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	v.Misses, _ = strconv.Atoi(misses)
	var token int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(created_at),0) FROM learn_runs WHERE material_at>0`).Scan(&token); err != nil {
		return v, err
	}
	v.AlertToken = strconv.FormatInt(token, 10)
	var told string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaLearnAlertTold).Scan(&told); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	v.Alert = v.Misses >= LearnAlertMisses && told != v.AlertToken
	var r LearnResult
	var created int64
	var counts string
	err := s.db.QueryRow(`SELECT id, created_at, done_at, counts FROM learn_runs WHERE state=? AND shown_at=0 ORDER BY done_at DESC LIMIT 1`,
		LearnStateDone).Scan(&r.RunID, &created, &r.DoneAt, &counts)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	c := learnCounts(counts)
	r.Corrections, r.Merged, r.Stale = c[LearnCorrection], c[LearnMerge], c[LearnStale]
	rows, err := s.db.Query(`SELECT COALESCE(json_extract(data,'$.verdict'),''), COUNT(*) FROM events WHERE kind=? AND at>=? AND at<=? GROUP BY 1`,
		EventMemoryUsed, created, r.DoneAt)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var verdict string
		var n int
		if err := rows.Scan(&verdict, &n); err != nil {
			return v, err
		}
		switch verdict {
		case UsageFollowed:
			r.Followed = n
		case UsageViolated:
			r.Violated = n
		}
	}
	v.Result = &r
	return v, rows.Err()
}

// LearnShownThrough records that the result of finished run id, and of every finished run before it, was
// shown: one write. ErrLearnTicket when id is not a finished run.
func (s *Store) LearnShownThrough(id string) error {
	var doneAt int64
	if err := s.db.QueryRow(`SELECT done_at FROM learn_runs WHERE id=? AND state=?`, id, LearnStateDone).Scan(&doneAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLearnTicket
		}
		return err
	}
	_, err := s.db.Exec(`UPDATE learn_runs SET shown_at=? WHERE state=? AND shown_at=0 AND done_at<=?`, s.nowMs(), LearnStateDone, doneAt)
	return err
}

// LearnAlertTold records that the miss alert was shown for the run of misses token names (LearnView.AlertToken).
func (s *Store) LearnAlertTold(token string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaLearnAlertTold, token)
	return err
}
