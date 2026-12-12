package memory

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// TranscriptChildren gives the sessions of host whose cursor says they carry on from parent by one of vias
// (TranscriptCursor.ParentVia), in session order. It is how a reader follows a conversation whose session id
// changed while a process that knows only the old id kept running. It writes nothing.
func (s *Store) TranscriptChildren(host, parent string, vias []string) ([]string, error) {
	if parent == "" || len(vias) == 0 {
		return nil, nil
	}
	q := `SELECT session FROM transcript_cursors WHERE host=? AND parent_session=? AND parent_via IN (?` +
		strings.Repeat(",?", len(vias)-1) + `) ORDER BY session`
	args := []any{host, parent}
	for _, v := range vias {
		args = append(args, v)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}

// 대화 기록의 읽은 위치(계획 · 묻지 않고 알아서 하는 기억 관리 D2, 표 transcript_cursors는 스키마 7). 호스트가 남긴 대화
// 기록 파일에서 사람의 말을 읽는 쪽(internal/transcript)이 세션마다 어디까지 읽었는지를 여기 둔다. 이 패키지는 기록의
// 형식을 모르고 대화 기록 읽기를 가져오지 않는다(순환 방지): 위치와 들은 발언만 받는다.
//
// 불변식: 한 (host, session)의 위치는 앞으로만 가고, 같은 구간은 한 번만 반영된다. 읽는 쪽은 읽기 전에 본 위치를 from으로
// 주고, AdvanceTranscript는 위치가 아직 그대로일 때만(비교 후 갱신, ClaimDay 꼴) 새 위치와 그 구간의 발언을 한 트랜잭션에
// 쓴다. 두 프로세스가 같은 구간을 함께 읽으면 먼저 쓴 쪽만 반영되고 늦은 쪽은 아무것도 쓰지 않는다. 발언 하나라도 쓰지
// 못하면 위치도 옮기지 않으므로 다음 읽기가 그 구간을 다시 읽는다(발언은 (host, session, 전체 글 해시)로 한 행이라 다시
// 읽어도 늘지 않는다).

// ErrNoSession is the error of AdvanceTranscript for an empty session: one cursor row would then be shared
// by every session of the host.
var ErrNoSession = errors.New("transcript cursor needs a session")

// TranscriptCursor is how far a reader of a host's conversation record (transcript) has read it for one
// session. It holds no words of the record: Anchor identifies the last line read (the reader's own form,
// such as its length and a hash), so a reader can tell that the file at Path still has that line at Offset.
type TranscriptCursor struct {
	Path   string // 읽은 기록 파일
	Offset int64  // 읽은 바이트: 마지막으로 읽은 온전한 줄의 끝
	Anchor string // 마지막으로 읽은 줄의 표지(원문이 아니다). Offset 0이면 빈 값
	// ParentSession and ParentVia are the session this one carries on from and how (the record's own
	// word, such as clear, compact, fork or resume), as the reader found them in the record; empty when
	// none was found.
	ParentSession, ParentVia string
	UpdatedAt                int64 // Unix ms, AdvanceTranscript가 쓴 때
}

// Heard is one thing the user said, as a reader of the transcript told it from the host's lines: the
// words and when they were said (the line's time, not when it was read).
type Heard struct {
	Text string
	At   time.Time
}

// TranscriptCursor gives the cursor of host and session and whether there is one.
func (s *Store) TranscriptCursor(host, session string) (TranscriptCursor, bool, error) {
	var c TranscriptCursor
	err := s.db.QueryRow(`SELECT path, offset, anchor, parent_session, parent_via, updated_at FROM transcript_cursors
		WHERE host=? AND session=?`, host, session).Scan(&c.Path, &c.Offset, &c.Anchor, &c.ParentSession, &c.ParentVia, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return TranscriptCursor{}, false, nil
	}
	if err != nil {
		return TranscriptCursor{}, false, err
	}
	return c, true, nil
}

// TranscriptPath gives the record file a reader last read for session, or "" when none was read. An empty
// host means any host (the one read most recently). It is how the material of a learning run finds a
// session's transcript without reading the cursor's position.
func (s *Store) TranscriptPath(host, session string) (string, error) {
	q, args := `SELECT path FROM transcript_cursors WHERE session=?`, []any{session}
	if host != "" {
		q, args = q+` AND host=?`, append(args, host)
	}
	var p string
	err := s.db.QueryRow(q+` ORDER BY updated_at DESC LIMIT 1`, args...).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

// AdvanceTranscript moves the cursor of host and session from from (nil: there was none when the reading
// began) to to, and records heard (RecordUtterance under the same host and session) in the same
// transaction. It reports whether it did: false, with nothing written, when the cursor is no longer from
// (another process read the same part first, or made the first cursor). Two cursors are the same when their
// path, offset and anchor are; the parent and the time are not compared. to.UpdatedAt is ignored: the
// store's clock sets it. An error writes nothing either. An empty session is ErrNoSession.
func (s *Store) AdvanceTranscript(host, session string, from *TranscriptCursor, to TranscriptCursor, heard []Heard) (bool, error) {
	if session == "" {
		return false, ErrNoSession
	}
	tx, err := s.db.Begin() // _txlock=immediate: 비교와 쓰기 사이에 다른 프로세스가 끼지 못한다
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := s.nowMs()
	var res sql.Result
	if from == nil {
		res, err = tx.Exec(`INSERT INTO transcript_cursors(host, session, path, anchor, offset, updated_at, parent_session, parent_via)
			VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(host, session) DO NOTHING`,
			host, session, to.Path, to.Anchor, to.Offset, now, to.ParentSession, to.ParentVia)
	} else {
		res, err = tx.Exec(`UPDATE transcript_cursors SET path=?, anchor=?, offset=?, updated_at=?, parent_session=?, parent_via=?
			WHERE host=? AND session=? AND path=? AND anchor=? AND offset=?`,
			to.Path, to.Anchor, to.Offset, now, to.ParentSession, to.ParentVia, host, session, from.Path, from.Anchor, from.Offset)
	}
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	for _, h := range heard {
		if err := recordUtteranceTx(tx, host, session, h.Text, h.At); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
