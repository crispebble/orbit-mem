package memory

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 배우는 정리. 모델은 이 패키지가 부르지 않는다: 호스트의 정리
// 에이전트가 표(ticket)를 받아 재료(LearnMaterial)를 읽고 결과(LearnReport)를 내고 끝낸다(LearnDone). 이 파일은 때 판정과
// 잠금 표의 일생을, learn_reads.go는 세션마다 어디까지 읽었는지를, learn_material.go는 재료를, learn_report.go는 결과 검증과 적용을
// 맡는다.
//
// 불변식.
//   - 살아 있는 표(state open·material)는 DB 전체에 많아야 하나다. learn_runs_live 부분 유일 색인이 강제하고, 잡기는 쓰기
//     잠금을 먼저 쥔 트랜잭션(_txlock=immediate) 안에서 때를 다시 보고 넣는다.
//   - 표 원문은 DB·사건·오류 글 어디에도 남지 않는다. learn_runs.ticket_hash에는 SHA-256만 있다.
//   - 마지막 정리 시각은 끝난 정리(learnEndedSQL)의 끝난 때 가운데 가장 늦은 것이다. 끝난 정리는 완료(LearnDone)한 표(끝난
//     때 done_at)와, 재료를 받고 완료하지 않은 채 기한이 지난 표(끝난 때 expires_at)다. 재료를 받지 않고 만료된 표(미실행)는
//     그것을 바꾸지 않는다. 에이전트가 done을 건너뛰어도 24시간 간격이 걸리게 하려는 것이다(통합 검토 지적 M1).
//   - 세션마다 읽은 자리와 대상 세션의 하한(Since)은 완료한 표만 옮긴다(learn_reads.go). 끝내지 않은 표가 본 말은 다음 표가 다시
//     읽는다: 건너뛰어 잃지 않는 쪽이고, 이미 센 교정·판정은 learn_applied가, 이미 바꾼 기억은 대상 검사(살아 있지 않음)와 자동
//     변경 규칙이 막는다.
//   - 만료는 읽는 쪽이 판정한다(expires_at ≤ 지금). 쓰는 함수는 먼저 지난 표를 expired로 옮기고, 재료를 받지 않은 채
//     만료된 표마다 연속 미실행 수(meta learn.misses)를 하나 올린다. 재료를 받거나 완료하면 0이다.
//
// 실패 경로. 잡기가 겹치면 하나만 이기고 나머지는 ErrLearnBusy다. 표를 가진 에이전트가 재료를 받기 전에 사라지면 표는 기한에
// 만료되고 다음 세션에서 다시 잡힌다. 재료를 받은 뒤 사라지면 끝내지 않은 정리로 끝나 24시간 뒤에 다시 잡힌다. 결과를 반쯤 낸 뒤
// 만료되어도 적용된 변경은 원장에 자동 변경으로 남고(되돌릴 수 있다), 다음 세션 시작이 그 수를 한 번 알리며(learn_view.go),
// 센 교정·판정은 learn_applied에 남아 다음 표가 다시 세지 않는다.

// Learning cleanup timing and limits (계획 T6).
const (
	// LearnInterval is how long after the last cleanup ended the next one may start. A cleanup ends when it is
	// finished, or when it took its material and its time ran out unfinished (learnEndedSQL).
	LearnInterval = 24 * time.Hour
	// LearnMinSessions is how many human sessions must have had a request no cleanup has read yet.
	LearnMinSessions = 5
	// LearnFirstLookback is how far back the first cleanup (none finished yet) looks for sessions.
	LearnFirstLookback = 7 * 24 * time.Hour
	// LearnSettle is how long before a ticket is taken a word must have been said to be that ticket's: the ticket's
	// cutoff is its taking time minus this. Words said later (those of the session the cleanup was asked in among
	// them) are the next ticket's. By then every word up to the cutoff is in its session's record, and the words of a
	// session that goes on while the cleanup reads do not change what the cleanup is given.
	LearnSettle = 10 * time.Minute
	// LearnMaterialTTL is how long a ticket waits for its material after it is taken.
	LearnMaterialTTL = time.Hour
	// LearnRunTTL is how long after it is taken a ticket must be finished, once its material was taken.
	LearnRunTTL = 2 * time.Hour
	// LearnMaxItems is how many result items one ticket takes in all its LearnReport calls.
	LearnMaxItems = 50
	// LearnAlertMisses is how many tickets in a row expiring without their material raise the alert.
	LearnAlertMisses = 3
	// LearnLauncher is the activity launcher of the row a finished cleanup leaves.
	LearnLauncher = "learn"
)

// States of a learn_runs row.
const (
	LearnStateOpen     = "open"     // 잡혔고 재료를 아직 받지 않았다
	LearnStateMaterial = "material" // 재료를 받았다
	LearnStateDone     = "done"     // 끝냈다
	LearnStateExpired  = "expired"  // 기한이 지나 풀렸다
)

// metaLearnMisses is the meta key holding how many tickets in a row expired without their material.
const metaLearnMisses = "learn.misses"

// learnLiveSQL is the condition of a live row, the same expression the learn_runs_live index uses.
const learnLiveSQL = `state IN ('open','material')`

// learnEndedSQL is the condition of a run that ended as a cleanup, with one parameter, now: a finished run, or one that
// took its material and whose time ran out without done. A run whose time ran out before its material (a miss) is not
// one: the cleanup never ran. The second kind is matched by its deadline, not by the expired state, so a reader that
// writes nothing (learn_view.go) gets the answer a writer gets after expireLearnTx. A row with no deadline
// (expires_at 0, live before that column existed; learnSchemaTx expired it) never ran out, so it is not one either.
const learnEndedSQL = `(state='done' OR (material_at>0 AND state<>'done' AND expires_at>0 AND expires_at<=?))`

// learnEndAtSQL is when an ended run ended: done_at for a finished run, its deadline for one that ran out unfinished.
const learnEndAtSQL = `(CASE WHEN state='done' THEN done_at ELSE expires_at END)`

// learnLastEnd is when the last cleanup ended (learnEndedSQL), 0 when none did.
func learnLastEnd(q querier, now int64) (int64, error) {
	var at int64
	err := q.QueryRow(`SELECT COALESCE(MAX(`+learnEndAtSQL+`),0) FROM learn_runs WHERE `+learnEndedSQL, now).Scan(&at)
	return at, err
}

var (
	// ErrLearnNotDue means a ticket was asked for when the cleanup is not due.
	ErrLearnNotDue = errors.New("learn: not due")
	// ErrLearnBusy means another live ticket holds the cleanup.
	ErrLearnBusy = errors.New("learn: another cleanup holds the lock")
	// ErrLearnTicket means the ticket is not one this DB gave out.
	ErrLearnTicket = errors.New("learn: unknown ticket")
	// ErrLearnExpired means the ticket's time ran out; nothing more is taken with it.
	ErrLearnExpired = errors.New("learn: ticket expired")
	// ErrLearnFinished means the ticket's run was already finished; only LearnDone answers it again.
	ErrLearnFinished = errors.New("learn: ticket already finished")
	// ErrLearnNoMaterial means LearnDone was called on a ticket that never took its material.
	ErrLearnNoMaterial = errors.New("learn: material not taken")
)

// learnSchemaTx adds what the learning cleanup needs (the lock's indexes) to the schema 7 tables on a fresh DB and on one
// schema 7 already made: the columns come from addColumns, this makes the indexes. Rows that were live before
// the expires_at column existed have no deadline and no ticket anyone holds, so they are expired first; that
// also lets learn_runs_live be made where an older build left two of them.
func learnSchemaTx(tx *sql.Tx) error {
	if _, err := tx.Exec(`UPDATE learn_runs SET state='expired' WHERE ` + learnLiveSQL + ` AND expires_at=0`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS learn_runs_ticket ON learn_runs(ticket_hash)`); err != nil {
		return err
	}
	// 상수가 된 식에 거는 부분 유일 색인: 살아 있는 줄은 모두 식 값이 1이라 둘째 줄은 넣을 수도 바꿀 수도 없다.
	_, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS learn_runs_live ON learn_runs((` + learnLiveSQL + `)) WHERE ` + learnLiveSQL)
	return err
}

// LearnDueInfo is whether the learning cleanup is due and what the answer was read from.
type LearnDueInfo struct {
	Due        bool  `json:"due"`
	LastDoneAt int64 `json:"lastDoneAt,omitempty"` // 마지막 정리가 끝난 때(Unix ms, learnLastEnd), 없으면 0
	Since      int64 `json:"since"`                // 마지막 활동이 이 시각보다 앞선 세션은 세지 않는다(Unix ms, learnHorizon)
	Until      int64 `json:"until"`                // 이 시각까지 시작한 것만 센다: 지금 − LearnSettle
	Sessions   int   `json:"sessions"`             // 읽은 뒤에 요청이 더 있었던 사람 세션 수
	Live       bool  `json:"live"`                 // 살아 있는 표가 있다
}

// LearnDue says whether the learning cleanup is due on host: the last cleanup ended more than LearnInterval ago or
// none did (a run that took its material and ran out unfinished ended too; a miss did not), at least
// LearnMinSessions human sessions (activity rows of host started by a person) had a request since a finished cleanup
// read them, and no live ticket. Only sessions active since Since and started by Until count: the ones a ticket taken
// now would read. The caller gives the host whose sessions count; "" counts every host. It first expires
// the tickets whose time ran out (a write), as every learning call but LearnTicketValid does.
func (s *Store) LearnDue(host string) (LearnDueInfo, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return LearnDueInfo{}, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	if err := expireLearnTx(tx, now); err != nil {
		return LearnDueInfo{}, err
	}
	d, err := s.learnDueTx(tx, host, now)
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}

func (s *Store) learnDueTx(q querier, host string, now int64) (LearnDueInfo, error) {
	var d LearnDueInfo
	var err error
	if d.LastDoneAt, err = learnLastEnd(q, now); err != nil {
		return d, err
	}
	if d.Since, err = learnHorizon(q, now, host); err != nil {
		return d, err
	}
	d.Until = now - LearnSettle.Milliseconds()
	var live int
	if err := q.QueryRow(`SELECT COUNT(*) FROM learn_runs WHERE ` + learnLiveSQL).Scan(&live); err != nil {
		return d, err
	}
	d.Live = live > 0
	n, err := s.learnSessionCount(q, host, d.Since, d.Until)
	if err != nil {
		return d, err
	}
	d.Sessions = n
	d.Due = learnIsDue(d, now)
	return d, nil
}

// learnIsDue is the one rule of LearnDue and LearnDueReadOnly over the facts d holds: no live ticket, the last cleanup
// ended more than LearnInterval before now or none did, and at least LearnMinSessions sessions to read.
func learnIsDue(d LearnDueInfo, now int64) bool {
	return !d.Live && (d.LastDoneAt == 0 || now-d.LastDoneAt > LearnInterval.Milliseconds()) && d.Sessions >= LearnMinSessions
}

// LearnTicket is a taken lock. Ticket is the only copy of the secret: the DB keeps its hash, and nothing
// logs it.
type LearnTicket struct {
	Ticket    string `json:"ticket"`
	RunID     string `json:"runId"`
	CreatedAt int64  `json:"createdAt"`
	Since     int64  `json:"since"`     // 재료의 대상은 마지막 활동이 이 시각 뒤인 세션에서(learnHorizon)
	Cutoff    int64  `json:"cutoff"`    // 이 시각까지 한 말이다(CreatedAt − LearnSettle)
	ExpiresAt int64  `json:"expiresAt"` // 이때까지 재료를 받지 않으면 만료
}

// LearnAcquire takes the learning cleanup's lock on host when LearnDue says it is due, in one write
// transaction, and gives the ticket. Of several callers (other processes too) one wins; the others get
// ErrLearnBusy. ErrLearnNotDue when it is not due for another reason. The ticket expires LearnMaterialTTL
// later unless its material is taken.
func (s *Store) LearnAcquire(host string) (LearnTicket, error) { return s.learnAcquire(host, false) }

// LearnAcquireEarly is LearnAcquire without asking whether the cleanup is due: for a mark of split texts that brings it
// forward (LearnEarly). Only a live ticket stands in its way (ErrLearnBusy).
func (s *Store) LearnAcquireEarly(host string) (LearnTicket, error) {
	return s.learnAcquire(host, true)
}

func (s *Store) learnAcquire(host string, early bool) (LearnTicket, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return LearnTicket{}, err
	}
	tk := LearnTicket{Ticket: base64.RawURLEncoding.EncodeToString(raw), RunID: NewID("lr-")}
	tx, err := s.db.Begin()
	if err != nil {
		return LearnTicket{}, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	if err := expireLearnTx(tx, now); err != nil {
		return LearnTicket{}, err
	}
	d, err := s.learnDueTx(tx, host, now)
	if err != nil {
		return LearnTicket{}, err
	}
	switch {
	case d.Live:
		return LearnTicket{}, ErrLearnBusy
	case !d.Due && !early:
		return LearnTicket{}, ErrLearnNotDue
	}
	tk.CreatedAt, tk.Since, tk.Cutoff, tk.ExpiresAt = now, d.Since, d.Until, now+LearnMaterialTTL.Milliseconds()
	if _, err := tx.Exec(`INSERT INTO learn_runs(id, ticket_hash, state, created_at, host, since_at, cutoff_at, expires_at) VALUES(?,?,?,?,?,?,?,?)`,
		tk.RunID, learnTicketHash(tk.Ticket), LearnStateOpen, now, host, d.Since, tk.Cutoff, tk.ExpiresAt); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") { // 색인이 마지막 방어선이다: 트랜잭션 밖에서 넣은 줄과 겹쳤다
			return LearnTicket{}, ErrLearnBusy
		}
		return LearnTicket{}, err
	}
	return tk, tx.Commit()
}

func learnTicketHash(ticket string) string {
	h := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(h[:])
}

// learnRun is one learn_runs row.
type learnRun struct {
	id, hash, state, host string
	createdAt, materialAt int64
	doneAt, expiresAt     int64
	sinceAt, cutoffAt     int64
	items                 int
	counts                string
}

func (r learnRun) live(now int64) bool {
	return (r.state == LearnStateOpen || r.state == LearnStateMaterial) && r.expiresAt > now
}

const learnRunCols = `id, ticket_hash, state, host, created_at, material_at, done_at, expires_at, since_at, cutoff_at, items, counts`

func scanLearnRun(row interface{ Scan(...any) error }) (learnRun, error) {
	var r learnRun
	err := row.Scan(&r.id, &r.hash, &r.state, &r.host, &r.createdAt, &r.materialAt, &r.doneAt, &r.expiresAt, &r.sinceAt, &r.cutoffAt, &r.items, &r.counts)
	return r, err
}

// learnRunByTicket finds the run of a ticket. The lookup goes by the hash's index; the stored hash is
// compared again in constant time so no answer depends on how much of it matched.
func learnRunByTicket(q querier, ticket string) (learnRun, error) {
	if ticket == "" {
		return learnRun{}, ErrLearnTicket
	}
	h := learnTicketHash(ticket)
	r, err := scanLearnRun(q.QueryRow(`SELECT `+learnRunCols+` FROM learn_runs WHERE ticket_hash=?`, h))
	if errors.Is(err, sql.ErrNoRows) {
		return learnRun{}, ErrLearnTicket
	}
	if err != nil {
		return learnRun{}, err
	}
	if subtle.ConstantTimeCompare([]byte(r.hash), []byte(h)) != 1 {
		return learnRun{}, ErrLearnTicket
	}
	return r, nil
}

// liveRunTx finds the run of a ticket that may still take material or results, after expiring the runs
// whose time ran out.
func liveRunTx(tx *sql.Tx, ticket string, now int64) (learnRun, error) {
	if err := expireLearnTx(tx, now); err != nil {
		return learnRun{}, err
	}
	r, err := learnRunByTicket(tx, ticket)
	if err != nil {
		return r, err
	}
	switch r.state {
	case LearnStateDone:
		return r, ErrLearnFinished
	case LearnStateExpired:
		return r, ErrLearnExpired
	}
	return r, nil
}

// LearnTicketValid says whether ticket is live (taken, not finished, not expired) without using it up or
// writing anything: the check a host hook makes before it lets the cleanup agent start.
func (s *Store) LearnTicketValid(ticket string) bool {
	r, err := learnRunByTicket(s.db, ticket)
	return err == nil && r.live(s.nowMs())
}

// expireLearnTx moves every live run whose time ran out to expired, and adds the ones that never took their
// material to the run of misses.
func expireLearnTx(tx *sql.Tx, now int64) error {
	rows, err := tx.Query(`SELECT id, material_at FROM learn_runs WHERE `+learnLiveSQL+` AND expires_at<=?`, now)
	if err != nil {
		return err
	}
	type gone struct {
		id       string
		material int64
	}
	var list []gone
	for rows.Next() {
		var g gone
		if err := rows.Scan(&g.id, &g.material); err != nil {
			rows.Close()
			return err
		}
		list = append(list, g)
	}
	rows.Close()
	misses := 0
	for _, g := range list {
		res, err := tx.Exec(`UPDATE learn_runs SET state=? WHERE id=? AND `+learnLiveSQL, LearnStateExpired, g.id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 && g.material == 0 {
			misses++
		}
	}
	if misses == 0 {
		return nil
	}
	_, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=CAST(CAST(meta.value AS INTEGER)+? AS TEXT)`,
		metaLearnMisses, strconv.Itoa(misses), misses)
	return err
}

func resetLearnMissesTx(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,'0') ON CONFLICT(key) DO UPDATE SET value='0'`, metaLearnMisses)
	return err
}

// LearnRunInfo is one run as the status shows it.
type LearnRunInfo struct {
	ID         string         `json:"id"`
	State      string         `json:"state"`
	CreatedAt  int64          `json:"createdAt"`
	MaterialAt int64          `json:"materialAt,omitempty"`
	DoneAt     int64          `json:"doneAt,omitempty"`
	ExpiresAt  int64          `json:"expiresAt,omitempty"`
	Items      int            `json:"items"`
	Counts     map[string]int `json:"counts"`
}

func (r learnRun) info() LearnRunInfo {
	return LearnRunInfo{ID: r.id, State: r.state, CreatedAt: r.createdAt, MaterialAt: r.materialAt, DoneAt: r.doneAt,
		ExpiresAt: r.expiresAt, Items: r.items, Counts: learnCounts(r.counts)}
}

func learnCounts(raw string) map[string]int {
	out := map[string]int{}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil { // 「null」은 맵을 nil로 만든다: 부르는 쪽이 더해 쓴다
		out = map[string]int{}
	}
	delete(out, learnCountAt) // 수가 아니다
	return out
}

// learnCountAt is the counts key of where the DB was before the run's first page was read (learnPlaces). It is kept there
// because the table has no column for it.
const learnCountAt = "at"

// learnPlaces is what learnCountAt holds: a place for each DB the material came from, as the numbers of one mean nothing in
// another. Local is this DB, and Space the copy of the server's memories (LearnOptions.SpaceAt), on the server's numbers.
type learnPlaces struct {
	Local Position `json:"local"`
	Space Position `json:"space,omitzero"`
}

// learnReadAt are the places in counts, each the zero Position when the run's first page kept none.
func learnReadAt(counts string) learnPlaces {
	var c struct {
		At learnPlaces `json:"at"`
	}
	_ = json.Unmarshal([]byte(counts), &c)
	return c.At
}

// LearnState is the learning cleanup's state for the session start: the alert and the one result line.
type LearnState struct {
	// LastDoneAt is when the last cleanup ended (learnLastEnd), 0 when none did.
	LastDoneAt int64 `json:"lastDoneAt,omitempty"`
	// Misses is how many tickets in a row expired without taking their material (the cleanup was asked for and
	// never ran). Taking material or finishing sets it back to 0.
	Misses int `json:"misses"`
	// Alert is Misses ≥ LearnAlertMisses: the person should hear that the cleanup does not run.
	Alert bool `json:"alert"`
	// Live is the live run, if any.
	Live *LearnRunInfo `json:"live,omitempty"`
	// Unshown is the latest ended run (finished, or unfinished after its material) whose result line was not shown
	// yet (LearnMarkShown).
	Unshown *LearnRunInfo `json:"unshown,omitempty"`
}

// LearnStatus reads the learning cleanup's state after expiring the tickets whose time ran out.
func (s *Store) LearnStatus() (LearnState, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return LearnState{}, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	if err := expireLearnTx(tx, now); err != nil {
		return LearnState{}, err
	}
	var st LearnState
	if st.LastDoneAt, err = learnLastEnd(tx, now); err != nil {
		return st, err
	}
	var misses string
	if err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, metaLearnMisses).Scan(&misses); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	st.Misses, _ = strconv.Atoi(misses)
	st.Alert = st.Misses >= LearnAlertMisses
	if r, err := scanLearnRun(tx.QueryRow(`SELECT ` + learnRunCols + ` FROM learn_runs WHERE ` + learnLiveSQL)); err == nil {
		info := r.info()
		st.Live = &info
	} else if !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	if r, err := scanLearnRun(tx.QueryRow(`SELECT `+learnRunCols+` FROM learn_runs WHERE `+learnEndedSQL+` AND shown_at=0
		ORDER BY `+learnEndAtSQL+` DESC LIMIT 1`, now)); err == nil {
		info := r.info()
		st.Unshown = &info
	} else if !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	return st, tx.Commit()
}

// LearnMarkShown records that the result line of ended run id (learnEndedSQL) was shown, once: it says whether this
// call marked it (false when it was shown before, or id is not an ended run).
func (s *Store) LearnMarkShown(id string) (bool, error) {
	now := s.nowMs()
	res, err := s.db.Exec(`UPDATE learn_runs SET shown_at=? WHERE id=? AND shown_at=0 AND `+learnEndedSQL, now, id, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// LearnDoneResult is a finished run.
type LearnDoneResult struct {
	RunID  string         `json:"runId"`
	Counts map[string]int `json:"counts"`
	// Already says the run was finished by an earlier call: nothing changed this time.
	Already bool `json:"already,omitempty"`
}

// LearnDone finishes the run of ticket: the run becomes done (which moves the last cleanup time and frees
// the lock), the words its pages gave become read (confirmLearnReadsTx) and its lists shown
// (confirmLearnShownTx), the run of misses goes back to 0, and an activity row (launcher LearnLauncher, session
// "learn-<run id>") keeps the result counts in its summary. A second call with the same ticket changes nothing
// and answers Already. ErrLearnExpired when the time ran out, ErrLearnNoMaterial when the material was never
// taken.
func (s *Store) LearnDone(ticket string) (LearnDoneResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return LearnDoneResult{}, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	r, err := liveRunTx(tx, ticket, now)
	if errors.Is(err, ErrLearnFinished) {
		return LearnDoneResult{RunID: r.id, Counts: learnCounts(r.counts), Already: true}, nil
	}
	if err != nil {
		if errors.Is(err, ErrLearnExpired) {
			_ = tx.Commit() // 만료로 옮긴 것은 남긴다
		}
		return LearnDoneResult{}, err
	}
	if r.materialAt == 0 {
		return LearnDoneResult{}, ErrLearnNoMaterial
	}
	if err := confirmLearnReadsTx(tx, r); err != nil {
		return LearnDoneResult{}, err
	}
	if err := confirmLearnShownTx(tx, r.id, now); err != nil {
		return LearnDoneResult{}, err
	}
	res, err := tx.Exec(`UPDATE learn_runs SET state=?, done_at=? WHERE id=? AND `+learnLiveSQL, LearnStateDone, now, r.id)
	if err != nil {
		return LearnDoneResult{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return LearnDoneResult{}, ErrLearnExpired
	}
	if err := resetLearnMissesTx(tx); err != nil {
		return LearnDoneResult{}, err
	}
	counts := learnCounts(r.counts)
	delete(counts, learnCountMore)
	if _, err := tx.Exec(`INSERT INTO activity(host, session, launcher, started_at, last_at, ended_at, summary) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(host, session) DO NOTHING`, r.host, "learn-"+r.id, LearnLauncher, r.createdAt, now, now, learnSummary(counts)); err != nil {
		return LearnDoneResult{}, err
	}
	return LearnDoneResult{RunID: r.id, Counts: counts}, tx.Commit()
}

// learnSummary is the activity summary of a finished run: "learn" and its counts as key=value in key order.
// It is left in this neutral form so the reader (activity_find, the session start) words it in its language.
func learnSummary(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := []string{"learn"}
	for _, k := range keys {
		parts = append(parts, k+"="+strconv.Itoa(counts[k]))
	}
	return strings.Join(parts, " ")
}
