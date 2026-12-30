package memory

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 배우는 정리가 세션마다 어디까지 읽었나(learn_reads). 정리의 대상은 시작한 때가 아니라 「읽은 자리 뒤에 한 말이 있는가」로 정한다.
// 그래서 자리가 없어 빠진 세션도, 읽은 뒤에 이어진 세션도 다음 정리에 다시 나온다.
//
// 한 줄에는 두 벌이 있다. 확정한 것(read_at까지의 말을 읽었고 그때의 요청 수가 prompts)과, 지금 표에 준 것(run_id의 page쪽에
// given_at까지, 그때의 요청 수 given_prompts)이다.
//
// 불변식.
//   - 확정한 자리는 완료(LearnDone)만 옮긴다. 표를 done으로 바꾸는 트랜잭션이 그 표가 준 줄을 함께 확정한다. 끝내지 않은 표가 준
//     것은 확정되지 않고, 다음 표가 덮어쓴다: 같은 말이 다시 나온다.
//   - 준 것으로 적힌 데까지의 말은 모두 응답에 실려 있다. 쪽을 먼저 끝까지 만든 뒤(상한에 맞춰 덜어 낸 뒤) 그 쪽에 남은 것만
//     적는다. 적은 뒤에 덜어 내지 않는다.
//   - 한 쪽은 한 번만 적힌다. 적는 트랜잭션은 표가 살아 있고 이 쪽이 아직 없는지(learn_runs.counts.pages)를 쓰기 잠금 안에서
//     다시 본다. 겹쳐 만든 둘째는 만든 것을 버리고 적힌 것에서 같은 쪽을 다시 만든다.
//   - 한 표는 표를 잡기 LearnSettle 전(cutoff_at)까지의 말만 다룬다. 준 자리는 이 시각을 넘지 않으므로, 읽는 동안 이어진 말과 아직
//     파일에 쓰이지 않은 말은 다음 표의 것이다.
//   - 세션은 그것을 읽을 수 있었던 정리가 LearnBacklogRuns번 끝나도록 자리가 나지 않아야 하한 밖으로 나간다(learnHorizon). 그 전에는
//     버려지지 않는다. 날이 아니라 끝난 정리로 세므로, 정리가 없던 동안은 앞 정리가 남긴 세션에도 기다린 것이 아니다.
//   - 앞 세션을 이어받은 세션의 기록에 베껴진 앞 세션의 말은, 그 앞 세션이 이미 주었거나 줄 수 있을 때만(정리가 읽는
//     세션이고, 하한 안이고, 기록 파일이 있다) 빼고 앞 세션에서 준다(ownAfter). 줄 수 없으면 이어받은 세션이 준다: 빼기만 하면 아무도 주지 않은
//     말이 읽은 것이 된다. 어느 쪽인지 모르면 두 번 주는 쪽을 고른다.
//   - 요청 수는 기록을 읽기 전에 읽고, 준 자리 뒤에 남은 요청 수만큼 뺀다. 그 사이에 온 요청이 읽은 것으로 세어지지 않는다.
//
// 실패 경로.
//   - 재료를 받은 뒤 사라진 에이전트: 표가 기한에 끝나고 아무것도 확정되지 않는다.
//   - 쪽을 만들다 오류나 강제 종료: 적은 것이 없다. 같은 쪽을 다시 청하면 처음부터 만든다.
//   - 한 세션의 기록을 읽다가 실패: 그 세션은 id만 실리고 읽은 것으로 적히지 않는다.
//   - 완료와 재료가 겹침: 완료가 먼저면 재료를 적는 트랜잭션이 표가 끝난 것을 보고 아무것도 적지 않는다. 재료가 먼저면 완료가 그것까지
//     확정한다.
//   - 이 표를 모르는 옛 실행 파일이 재료를 주거나 완료함: 확정되는 것이 없다. 이 버전이 재료를 준 표를 옛 버전이 완료하면 그 표는 하한을
//     정할 때 끝난 정리로 치지 않는다(learnCountMore가 남아 있다). 옛 버전이 재료까지 준 표도 치지 않는다(learnReadRunSQL).
//
// 되돌아가는 길. 표 하나와 meta 키 하나를 더할 뿐이고 스키마 버전은 그대로다. 옛 실행 파일은 둘을 모른 채 전처럼 돈다. 이 표의
// 줄을 지우면 그 세션을 처음부터 다시 읽을 뿐, 기억은 달라지지 않는다.

// learnReadsSchema adds a table without raising user_version, as forgottenSchema does.
const learnReadsSchema = `
CREATE TABLE IF NOT EXISTS learn_reads (
  host TEXT NOT NULL, session TEXT NOT NULL,
  read_at INTEGER NOT NULL DEFAULT 0, prompts INTEGER NOT NULL DEFAULT 0,
  run_id TEXT NOT NULL DEFAULT '', page INTEGER NOT NULL DEFAULT 0,
  given_at INTEGER NOT NULL DEFAULT 0, given_prompts INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(host, session)) WITHOUT ROWID;
`

// LearnBacklogRuns is how many finished cleanups that could have read a session may leave it out for want of room before
// it is let go; the first one that could have read it is the first of them. Cleanups are at least LearnInterval apart,
// so with one a day it is as many days. The time without a cleanup counts for nothing.
const LearnBacklogRuns = 14

// Pages one run gives.
const (
	DefaultLearnPages = 3
	MinLearnPages     = 1
	MaxLearnPages     = 5
)

// Keys of learn_runs.counts that say what a run read, beside the counts of its items (LearnKinds). No one of them is
// a change, so the session start's result line does not count them.
const (
	LearnCountPages    = "pages"    // 준 쪽 수
	LearnCountSessions = "sessions" // 재료에 실은 세션 수
	// 읽지 않고 남은 세션 수(못 실은 것과 다 싣지 못한 것). 기록을 아직 보지 않은 세션도 세므로, 사람의 말이 없는 세션이 들 수 있다.
	LearnCountLeft = "left"
	// LearnBacklogRuns번을 기다리고 이 정리부터 읽지 않게 된 세션 수. 한 세션은 한 번만 센다. 요청 수로 세므로, 사람의 말이 없는 세션이 들 수 있다.
	LearnCountAged = "aged"
	// learnCountMore is 1 when the last page left sessions with the user's words, for the next page to give. It is there
	// from the first page until LearnDone confirms the run: a finished run that still has it was finished by a binary
	// that knows nothing of learn_reads.
	learnCountMore = "more"
)

// metaLearnReadsFloor is the meta key holding the horizon of the first run that gave material by learn_reads. The
// horizon never goes before it: without it the second run would suddenly reach further back, over sessions the
// first one left out on purpose.
const metaLearnReadsFloor = "learn.reads_floor"

// learnConfirmedSQL is the condition of a finished run that left nothing unconfirmed: all but those whose words were
// given by learn_reads and never confirmed. With learnReadRunSQL it is a run that made words read, the only kind that
// moves the horizon.
const learnConfirmedSQL = `state='done' AND CASE WHEN json_valid(counts) THEN json_extract(counts,'$.` + learnCountMore + `') END IS NULL`

// learnReadRunSQL is the condition of a run that gave material by learn_reads.
const learnReadRunSQL = `CASE WHEN json_valid(counts) THEN json_extract(counts,'$.` + LearnCountPages + `') END > 0`

// learnHorizon is the time before which a session's last activity must not be for a run of host taken at now to read
// it.
//
// The first run that gives material by learn_reads sets the floor: LearnFirstLookback before now, or the cutoff of the
// last finished run when that is earlier. From then on the horizon is the cutoff of the LearnBacklogRuns-th newest
// finished run, and the floor while there are fewer. A session last active before that cutoff was in reach of that run
// and of every run since. Only the runs that could have read it count: a run of a binary that knows nothing of
// learn_reads gave no waiting session its turn, and a run of another host reads that host's sessions alone.
func learnHorizon(q querier, now int64, host string) (int64, error) {
	var raw string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, metaLearnReadsFloor).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if floor, perr := strconv.ParseInt(raw, 10, 64); err == nil && perr == nil {
		var waited int64
		err := q.QueryRow(`SELECT cutoff_at FROM learn_runs WHERE `+learnConfirmedSQL+` AND `+learnReadRunSQL+`
			AND (host='' OR host=?) ORDER BY created_at DESC LIMIT 1 OFFSET ?`, host, LearnBacklogRuns-1).Scan(&waited)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		return max(floor, waited), nil
	}
	first := now - LearnFirstLookback.Milliseconds()
	var cutoff int64
	err = q.QueryRow(`SELECT CASE WHEN cutoff_at>0 THEN cutoff_at ELSE done_at END FROM learn_runs WHERE ` + learnConfirmedSQL + `
		ORDER BY done_at DESC LIMIT 1`).Scan(&cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return first, nil
	}
	return min(first, cutoff), err
}

// keepLearnFloorTx keeps horizon as the floor unless there is one.
func keepLearnFloorTx(tx *sql.Tx, horizon int64) error {
	_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`, metaLearnReadsFloor, strconv.FormatInt(horizon, 10))
	return err
}

// learnUnreadFrom are the human sessions a run on a host (every host when it is "") may read: rows the request hooks
// keep (launcher human) with at least one request, active since the horizon and started by the cutoff. Its parameters
// are learnUnreadArgs.
const learnUnreadFrom = ` FROM activity a LEFT JOIN learn_reads r ON r.host=a.host AND r.session=a.session
	WHERE a.last_at>=? AND a.started_at<=? AND a.launcher='human' AND a.prompts>0 AND (?='' OR a.host=?)`

func learnUnreadArgs(horizon, cutoff int64, host string) []any {
	return []any{horizon, cutoff, host, host}
}

// learnSkipped is the condition that leaves the sessions of the folders LearnSkips names out of learnUnreadFrom, with
// its parameters; it is added right after it. Such a session stays as it was: read again once its folder is no longer
// named, when it is still within the horizon.
func (s *Store) learnSkipped(q querier) (string, []any, error) {
	if s.LearnSkips == nil {
		return "", nil, nil
	}
	skips := s.LearnSkips()
	if skips == nil {
		return "", nil, nil
	}
	rows, err := q.Query(`SELECT DISTINCT project_scope FROM activity WHERE launcher='human' AND prompts>0`)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return "", nil, err
		}
		if skips(scope) {
			out = append(out, scope)
		}
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return "", nil, err
	}
	return ` AND a.project_scope NOT IN (?` + strings.Repeat(",?", len(out)-1) + `)`, out, nil
}

// learnSessionCount is how many sessions had a request since they were read. The hook asks this, and it has no time to
// open a record, so what was said is judged by the activity log's request counts.
func (s *Store) learnSessionCount(q querier, host string, horizon, cutoff int64) (int, error) {
	skip, args, err := s.learnSkipped(q)
	if err != nil {
		return 0, err
	}
	var n int
	err = q.QueryRow(`SELECT COUNT(*)`+learnUnreadFrom+skip+` AND a.prompts>COALESCE(r.prompts,0)`, append(learnUnreadArgs(horizon, cutoff, host), args...)...).Scan(&n)
	return n, err
}

// learnRead is one session as a run sees it: its activity, what was confirmed of it, and what this run gave.
type learnRead struct {
	host, session     string
	startedAt, lastAt int64
	requests          int   // 활동 기록의 요청 수
	readAt            int64 // 확정한 자리
	prompts           int   // 그때의 요청 수
	runID             string
	page              int // 이 표가 실은 쪽, 0은 싣지 않고 읽은 것으로만 적었다
	givenAt           int64
	givenPrompts      int
	parent            string // 이어받은 앞 세션(정리가 읽는 세션일 때만, 아니면 빈 값)
	ownAfter          int64  // 이 시각까지의 말은 parent에서 베껴진 것이다. parent의 기록이 있으면 거기서 준다(LearnOptions.digest)
}

// unreadFrom is when the words not read yet start, at the earliest.
func (r learnRead) unreadFrom() int64 {
	if r.readAt > 0 {
		return r.readAt
	}
	return r.startedAt
}

// unrecorded says that the run gave the session's ids only and counts nothing of it as read, because its record failed
// to be read. A record there is none of keeps its request count, so it is told apart by that.
func (r learnRead) unrecorded() bool { return r.givenAt == r.readAt && r.givenPrompts == r.prompts }

// learnStartSlack is how much earlier than its activity row a session's first own word may be dated: the hook of the
// first request makes the row when the start of the session was missed, a moment after the record has the request.
const learnStartSlack = time.Second

// learnParentFrom is the session p that session a carries on from, when it is one a learning run reads (as
// learnUnreadFrom has it, whatever the horizon), with what was read of it (pr). The record of a starts with the lines
// of p, copied with their old times.
const learnParentFrom = ` FROM transcript_cursors t JOIN activity p ON p.host=t.host AND p.session=t.parent_session
	LEFT JOIN learn_reads pr ON pr.host=p.host AND pr.session=p.session
	WHERE t.host=a.host AND t.session=a.session AND p.session<>a.session AND p.launcher='human' AND p.prompts>0`

// learnReadsOf are the sessions within horizon and cutoff and the ones run gave (whatever they are), those with the
// oldest unread words first.
func (s *Store) learnReadsOf(q querier, run learnRun, horizon int64) ([]learnRead, error) {
	skip, args, err := s.learnSkipped(q)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT a.host, a.session, a.started_at, a.last_at, a.prompts, COALESCE(r.read_at,0), COALESCE(r.prompts,0),
		COALESCE(r.run_id,''), COALESCE(r.page,0), COALESCE(r.given_at,0), COALESCE(r.given_prompts,0),
		COALESCE((SELECT p.session`+learnParentFrom+`),''), COALESCE((SELECT p.last_at`+learnParentFrom+`),0),
		COALESCE((SELECT pr.read_at`+learnParentFrom+`),0)`+learnUnreadFrom+skip, append(learnUnreadArgs(horizon, run.cutoffAt, run.host), args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []learnRead
	for rows.Next() {
		var r learnRead
		var parentLast, parentRead int64
		if err := rows.Scan(&r.host, &r.session, &r.startedAt, &r.lastAt, &r.requests, &r.readAt, &r.prompts, &r.runID, &r.page, &r.givenAt, &r.givenPrompts, &r.parent, &parentLast, &parentRead); err != nil {
			return nil, err
		}
		if r.parent != "" {
			// 활동 줄은 세션의 시작보다 늦게 생기기도 한다(시작과 첫 요청의 쓰기가 실패했다). 베껴진 말은 앞 세션의 마지막 활동보다
			// 늦을 수 없으니 둘 가운데 이른 쪽에서 자른다.
			r.ownAfter = min(r.startedAt-learnStartSlack.Milliseconds(), parentLast+learnStartSlack.Milliseconds())
			if parentLast < horizon { // 앞 세션은 더 읽지 않는다: 거기서 읽은 데까지만 뺀다
				r.ownAfter = min(r.ownAfter, parentRead)
			}
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b learnRead) int {
		if a.unreadFrom() != b.unreadFrom() {
			return int(min(max(a.unreadFrom()-b.unreadFrom(), -1), 1))
		}
		if a.host+"\x00"+a.session < b.host+"\x00"+b.session {
			return -1
		}
		return 1
	})
	return out, rows.Err()
}

// mayHaveWords says whether the session can hold words not read yet: it had requests, activity or a changed record
// since. A session read without a record has no read time; only new requests bring it back.
func (r learnRead) mayHaveWords(o LearnOptions) (bool, error) {
	if r.requests > r.prompts {
		return true, nil
	}
	if r.readAt == 0 {
		return false, nil
	}
	if r.lastAt > r.readAt {
		return true, nil
	}
	if o.ChangedAt == nil {
		return false, nil
	}
	at, err := o.ChangedAt(r.host, r.session)
	return at > r.readAt, err
}

// recordLearnPageTx writes what page of run gave: the sessions of given, the page count, whether sessions with the
// user's words remain for the next page (more), and how many sessions are left with words not read, the waiting ones
// the page did not reach among them. On page 1 it also keeps the run's horizon. It says false, having written nothing,
// when that page is already there.
func recordLearnPageTx(tx *sql.Tx, run learnRun, page int, horizon int64, given []learnRead, waiting int, more bool) (bool, error) {
	if learnCounts(run.counts)[LearnCountPages] != page-1 {
		return false, nil
	}
	for _, r := range given {
		if _, err := tx.Exec(`INSERT INTO learn_reads(host, session, run_id, page, given_at, given_prompts) VALUES(?,?,?,?,?,?)
			ON CONFLICT(host, session) DO UPDATE SET run_id=excluded.run_id, page=excluded.page, given_at=excluded.given_at, given_prompts=excluded.given_prompts`,
			r.host, r.session, run.id, r.page, r.givenAt, r.givenPrompts); err != nil {
			return false, err
		}
	}
	if page == 1 {
		if err := keepLearnFloorTx(tx, horizon); err != nil {
			return false, err
		}
		aged, err := learnAged(tx, run, horizon)
		if err != nil {
			return false, err
		}
		// 옛 버전이 잡은 표의 since_at은 세션을 시작한 때의 하한이었다: 이 표가 실제로 쓴 하한으로 고쳐 다음 표가 aged를 센다.
		if _, err := tx.Exec(`UPDATE learn_runs SET since_at=?, counts=json_set(counts, '$.`+LearnCountAged+`', ?) WHERE id=?`, horizon, aged, run.id); err != nil {
			return false, err
		}
	}
	hasMore := 0
	if more {
		hasMore = 1
	}
	_, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountPages+`', ?2, '$.`+learnCountMore+`', ?3,
		'$.`+LearnCountSessions+`', (SELECT COUNT(*) FROM learn_reads WHERE run_id=?1 AND page>0),
		'$.`+LearnCountLeft+`', ?4+(SELECT COUNT(*) FROM learn_reads WHERE run_id=?1 AND page>0 AND given_at<?5
			AND NOT (given_at=read_at AND given_prompts>prompts))) WHERE id=?1`, run.id, page, hasMore, waiting, run.cutoffAt)
	return err == nil, err
}

// learnAged is how many sessions with requests no run read fell behind the horizon since the last run that read by
// learn_reads and could have read them: they were in its reach and are not in this one's.
func learnAged(q querier, run learnRun, horizon int64) (int, error) {
	var since int64
	err := q.QueryRow(`SELECT since_at FROM learn_runs WHERE `+learnConfirmedSQL+` AND `+learnReadRunSQL+`
		AND (host='' OR host=?) ORDER BY done_at DESC LIMIT 1`, run.host).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) || err == nil && since >= horizon {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var n int
	err = q.QueryRow(`SELECT COUNT(*)`+learnUnreadFrom+` AND a.prompts>COALESCE(r.prompts,0) AND a.last_at<?`,
		append(learnUnreadArgs(since, run.cutoffAt, run.host), horizon)...).Scan(&n)
	return n, err
}

// ungiveLearnTx takes back what run recorded of sessions a repeated page could not give again: nothing of them is
// counted as read, so their words come again.
func ungiveLearnTx(tx *sql.Tx, run learnRun, sessions []learnRead) error {
	for _, r := range sessions {
		res, err := tx.Exec(`UPDATE learn_reads SET given_at=read_at, given_prompts=prompts WHERE host=? AND session=? AND run_id=? AND given_at>=?`,
			r.host, r.session, run.id, run.cutoffAt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 { // 다 읽은 것으로 세었던 세션이 남은 세션이 된다
			if _, err := tx.Exec(`UPDATE learn_runs SET counts=json_set(counts, '$.`+LearnCountLeft+`', COALESCE(json_extract(counts,'$.`+LearnCountLeft+`'),0)+1) WHERE id=?`, run.id); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE learn_reads SET given_at=read_at, given_prompts=prompts WHERE host=? AND session=? AND run_id=?`,
			r.host, r.session, run.id); err != nil {
			return err
		}
	}
	return nil
}

// confirmLearnReadsTx makes what run gave read. It is called by the transaction that finishes the run.
func confirmLearnReadsTx(tx *sql.Tx, run learnRun) error {
	horizon, err := learnHorizon(tx, run.createdAt, run.host) // 이 표는 아직 done이 아니라 하한을 옮기지 않는다
	if err != nil {
		return err
	}
	if err := keepLearnFloorTx(tx, horizon); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE learn_reads SET read_at=MAX(read_at,given_at), prompts=MAX(prompts,given_prompts),
		run_id='', page=0, given_at=0, given_prompts=0 WHERE run_id=?`, run.id); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE learn_runs SET counts=json_remove(counts,'$.`+learnCountMore+`') WHERE id=?`, run.id)
	return err
}
