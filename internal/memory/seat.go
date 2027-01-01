package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// 주제 자리(계획 P-5): 같은 범위 + 같은 종류 무리 + 같은 주제의 새 기억은 옛 기억을 그
// 자리에서 대체한다. memories.topic_seat에는 자리를 차지한 기억만 「범위|종류 무리|주제」를 갖고(seatOf), 빈 값이
// 아닐 때의 부분 유일 색인 memories_topic_seat가 한 자리에 기억 하나만 두게 한다. 그래서 코드 어느 경로가 빠뜨려도
// 같은 자리 현재값 둘은 DB에 남지 못한다.
//
// 자리는 기억을 쓴 같은 트랜잭션 안에서 settleSeatTx가 맞춘다. 자리가 다른 기억에 있으면 나중에 바뀐 쪽(updated_at이
// 큰 쪽, 같으면 지금 쓰는 쪽)이 이기고 진 쪽은 superseded가 되어 이긴 쪽을 SupersededBy로 가리킨다. 저장·고침·
// 되살림·들여오기 모두 같은 규칙이므로 「최신이 이긴다」가 경로마다 따로 구현되지 않는다. 이전(schema8.go)은 겹침을
// 먼저 정리한 뒤 색인을 만들어, 정리가 빠뜨린 겹침이 있으면 이전 전체가 실패한다.

// seatReason is the stale reason of a memory a newer one took the seat of.
const seatReason = "같은 주제의 새 판: "

// Displaced is a memory that lost its topic seat to a newer one in the same transaction: Before is it as it was
// (current), Winner the memory now in the seat. A caller that keeps a ledger line for the change puts Before in it.
type Displaced struct {
	Before Memory
	Winner string
}

// settleSeatTx makes memory id's topic seat what seatOf says for it as it is in tx, now that it was written.
// When another memory holds that seat, the one changed later wins (updated_at; a tie goes to id, the memory
// being written) and the other is superseded by it with a new version (action "supersede", at now). It returns
// the memory that lost, if any: id itself when the holder was newer. A memory that is gone does nothing.
func settleSeatTx(tx *sql.Tx, id string, now int64) ([]Displaced, error) {
	m, err := getTx(tx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	want := seatOf(m, m.Trust)
	var have string
	if err := tx.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, id).Scan(&have); err != nil {
		return nil, err
	}
	var out []Displaced
	if want != "" {
		holderID, err := seatHolderTx(tx, want, id)
		if err != nil {
			return nil, err
		}
		if holderID != "" {
			holder, err := getTx(tx, holderID)
			if err != nil {
				return nil, err
			}
			if seatOf(holder, holder.Trust) != want {
				// 자리 칸이 기억과 어긋난 줄(이 판의 쓰기 밖에서 바뀐 줄): 자리만 비운다.
				if err := setSeatTx(tx, holder.ID, ""); err != nil {
					return nil, err
				}
			} else {
				winner, loser := m, holder
				if holder.UpdatedAt > m.UpdatedAt {
					winner, loser = holder, m
				}
				if err := displaceTx(tx, loser, winner, now); err != nil {
					return nil, err
				}
				out = append(out, Displaced{Before: loser, Winner: winner.ID})
				if loser.ID == id {
					return out, nil // 진 쪽은 displaceTx의 writeTx가 자리를 비웠다
				}
			}
		}
	}
	if want != have {
		if err := setSeatTx(tx, id, want); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// outOfStepTx says whether memory id holds another topic seat than seatOf says for it as it is in tx: its sources changed, and
// with them its trust, and it was not written since. A memory that is gone does not.
func outOfStepTx(tx *sql.Tx, id string) (bool, error) {
	m, err := getTx(tx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var seat string
	err = tx.QueryRow(`SELECT topic_seat FROM memories WHERE id=?`, id).Scan(&seat)
	return seat != seatOf(m, m.Trust), err
}

// seatHolderTx is the memory other than id in the topic seat, "" when there is none or seat is "".
func seatHolderTx(q querier, seat, id string) (string, error) {
	if seat == "" {
		return "", nil
	}
	var holder string
	err := q.QueryRow(`SELECT id FROM memories WHERE topic_seat=? AND id<>?`, seat, id).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return holder, err
}

// seatedAtTx is when m came to the topic seat it holds: when its place took the value it has, or when a save first gave it a
// source a seat needs, whichever is later. A text of the web alone stands beside the seat of its topic until then.
func seatedAtTx(q querier, m Memory) (int64, error) {
	times, err := bundleTimesTx(q, m)
	if err != nil {
		return 0, err
	}
	rows, err := q.Query(`SELECT id, kind, trust FROM sources WHERE memory_id=?`, m.ID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	gives := map[string]bool{} // 자리를 가질 수 있게 하는 출처
	for rows.Next() {
		var id string
		var src Source
		if err := rows.Scan(&id, &src.Kind, &src.Trust); err != nil {
			return 0, err
		}
		if seatOf(m, SourceTrust(src)) != "" {
			gives[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close() // 연결 하나를 쥔 채 다시 읽으면 막힌다
	lines, err := linesOfTx(q, m.ID)
	if err != nil {
		return 0, err
	}
	came := int64(0)
	for _, e := range lines {
		for _, id := range e.Before.SourceIDs {
			if gives[id] {
				delete(gives, id)
				if at := e.madeAt(); came == 0 || at < came {
					came = at
				}
			}
		}
	}
	if len(gives) > 0 { // 붙인 줄을 모르는 출처는 처음부터 있던 것으로 본다
		came = 0
	}
	return max(times.PlaceAt, came), nil
}

// seatTakenTx says whether a memory other than m holds the topic seat m, as it is given, would come to: writing m would have
// settleSeatTx supersede one of the two.
func seatTakenTx(q querier, m Memory) (bool, error) {
	seat := seatOf(m, m.Trust)
	id, err := seatHolderTx(q, seat, m.ID)
	if err != nil || id == "" {
		return false, err
	}
	holder, err := getTx(q, id)
	return err == nil && seatOf(holder, holder.Trust) == seat, err
}

// displaceTx supersedes loser by winner: the same change a save's replacement makes (writeTx action "supersede").
func displaceTx(tx *sql.Tx, loser, winner Memory, now int64) error {
	reason := seatReason + winner.Title
	loser.State, loser.SupersededBy, loser.StaleReason = StateSuperseded, winner.ID, reason
	loser.Version++
	loser.UpdatedAt = max(now, loser.UpdatedAt)
	return writeTx(tx, loser, "supersede", reason, now)
}

// setSeatTx writes memory id's topic_seat. The UPDATE marks the memory late for the index (the trigger of
// index.go marks every update); when its index row is as new as the memory the mark is taken out again, since
// the seat is not indexed.
func setSeatTx(tx *sql.Tx, id, seat string) error {
	if _, err := tx.Exec(`UPDATE memories SET topic_seat=? WHERE id=?`, seat, id); err != nil {
		if isSeatTaken(err) {
			return fmt.Errorf("%w: %s", ErrSeatTaken, seat)
		}
		return err
	}
	_, err := tx.Exec(`DELETE FROM memory_index_late WHERE memory_id=? AND EXISTS (SELECT 1 FROM memory_index i JOIN memories m ON m.id=i.memory_id
		WHERE i.memory_id=? AND i.indexed_at=CAST(m.updated_at AS TEXT))`, id, id)
	if noIndexTable(err) {
		return nil
	}
	return err
}

// isSeatTaken says whether err is SQLite refusing a second holder of a topic seat (the unique index
// memories_topic_seat).
func isSeatTaken(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: memories.topic_seat")
}
