package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 두 글 고르기: 사람이 갈라짐 표시 하나에서 지금 글과 밀린 글 가운데 하나를 고른다. 어느 쪽을 골라도 지키는 것은 같다.
//
//   - 글과 표시와 원장 줄은 함께 바뀌거나 하나도 바뀌지 않는다. 고른 줄을 되돌리면 앞의 글과 표시가 함께 돌아온다.
//   - 그 기억 하나의 제목과 본문만 바뀐다. 다른 기억을 대체하지 않는다.
//   - 믿을 수 없는 글은 골라도 지금 글이 되지 않는다(trustTable의 OpChoose).
//
// 표시는 배우는 정리와 같은 길(settleSplitTx)로 닫는다. ResolveFlag는 닫은 사람을 적어 표시를 굳히고 원장 줄을 남기지 않아,
// 되돌릴 수 없다.

// SplitChoice is the text a person chose of the two of one mark (Split). It names no text: the store takes the one it has.
type SplitChoice struct {
	// Mark is the id of the mark, and Memory the memory it is open beside.
	Mark, Memory string
	// Lost is true to put the text that lost in the place of the current one, false to leave the current one as it is.
	Lost bool
	// Seen is the version of Memory the two texts were shown with: a memory that has another by now is not changed.
	Seen int
}

// ChooseSplit settles the mark of two split texts by the one the person chose, and gives the id of the change: reverting it
// brings back the text and opens the mark again. Other marks of the memory stay open.
//
// A losing text that is chosen becomes the title and body of a new version, with the sources it was written with added to those
// of the memory, so that the user's words stay theirs. That is an edit like any other: it counts as a confirmation for the review
// date, and a pinned memory whose new text does not fit the core leaves it until the change is reverted. No other memory changes.
//
// Nothing is written with an error: ErrNotAllowed on a channel other than the web, or when the sources of the chosen text would
// have the memory take the topic seat of another one; ErrUntrusted for a losing text that is not to be believed, or of which it is
// not known who wrote it, whatever the trust of the current one; ErrForgotten and ErrNotFound when the memory is gone;
// ErrSplitSettled when the mark is closed by now; ErrVersionConflict when the memory is not at Seen; ErrInvalid when it has no such
// mark.
func (s *Store) ChooseSplit(in SplitChoice, who Who) (changeID string, err error) {
	// 지금 글을 두는 것은 그 글의 등급을 묻지 않는다. 밀린 글의 등급은 takeLostTx가 묻는다.
	if _, err := checkWrite(who, OpChoose, ""); err != nil {
		return "", err
	}
	err = s.changeTx(func(tx *sql.Tx) (err error) {
		changeID, err = s.chooseSplitTx(tx, in, who)
		return err
	})
	if err != nil {
		return "", err
	}
	return changeID, nil
}

func (s *Store) chooseSplitTx(tx *sql.Tx, in SplitChoice, who Who) (string, error) {
	mark, err := chosenMarkTx(tx, in)
	if err != nil {
		return "", err
	}
	cs := beginChange(tx)
	defer cs.close(tx)
	how, what := splitKept, "지금 글을 그대로 둠"
	if in.Lost {
		how, what = splitMerged, "밀린 글로 바꿈"
		err = s.takeLostTx(tx, cs, in, mark, who)
	} else {
		err = noteBeforeTx(tx, in.Memory) // 바뀌는 글이 없어도 원장 줄은 그 기억의 것이다
	}
	if err != nil {
		return "", err
	}
	ended, err := s.settleSplitTx(tx, mark.ID, how)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(ended, func(m *splitMark) bool { return m.ID == mark.ID }) { // 밀린 글이 이력에 없어 닫지 못했다
		return "", noSplitError(in)
	}
	return s.finishChangeTx(tx, cs, Change{Kind: ChangeChoose, Basis: "두 글 고르기: " + what, Summary: "갈라짐 표시 " + mark.ID + " 닫음: " + what}, who)
}

// chosenMarkTx is the open mark of in, or why there is none to choose from.
func chosenMarkTx(tx *sql.Tx, in SplitChoice) (splitMark, error) {
	m, err := getTx(tx, in.Memory)
	if missing(err) {
		if forgotten, err := forgottenTx(tx, in.Memory, ""); err != nil {
			return splitMark{}, err
		} else if forgotten {
			return splitMark{}, ErrForgotten
		}
	}
	if err != nil {
		return splitMark{}, err
	}
	// 닫힌 것을 버전보다 먼저 본다: 먼저 고른 쪽이 글도 바꿨으면 둘 다 맞고, 표시가 없어진 까닭은 앞의 것이다.
	var closed bool
	err = tx.QueryRow(`SELECT resolved_at<>0 FROM audit_flags WHERE id=? AND kind=?`, in.Mark, FlagSplit).Scan(&closed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return splitMark{}, err
	}
	if closed {
		return splitMark{}, ErrSplitSettled
	}
	if m.Version != in.Seen {
		return splitMark{}, ErrVersionConflict
	}
	marks, err := openSplitsTx(tx, ` AND id=? AND memory_id=?`, in.Mark, in.Memory)
	if err != nil {
		return splitMark{}, err
	}
	if len(marks) == 0 {
		return splitMark{}, noSplitError(in)
	}
	return marks[0], nil
}

func noSplitError(in SplitChoice) error {
	return i18n.Errorf("memory.err.no_flag", ErrInvalid, in.Mark)
}

// takeLostTx makes the losing text of mark the current one of its memory, as part of the change cs.
func (s *Store) takeLostTx(tx *sql.Tx, cs *changeSet, in SplitChoice, mark splitMark, who Who) error {
	lost, err := lostTextTx(tx, mark)
	if err != nil {
		return err
	}
	trust := lost.Trust
	if !believedText(lost) {
		trust = TrustUntrusted // 누가 썼는지 모르는 글의 빈 등급을 표는 AI의 것으로 읽는다
	}
	if _, err := checkWrite(who, OpChoose, trust); err != nil {
		return err
	}
	srcs, err := lostSourcesTx(tx, mark)
	if err != nil {
		return err
	}
	// 이 고침의 뒤처리(settleUpdateTx)는 부르지 않는다: 딸려 온 사용자의 말은 지금 한 말이 아니므로 어긋남 쌍을 풀지 않는다.
	_, post, err := s.update(tx, UpdateInput{ID: in.Memory, ExpectedVersion: in.Seen, ExpectState: StateCurrent, Title: &lost.Title, Body: &lost.Body,
		Action: "edit", Reason: "두 글 고르기: 밀린 글로 바꿈", Who: who, Sources: srcs, TrustLimit: TrustOwner, op: OpChoose, merges: true})
	if err != nil {
		return err
	}
	if post == nil { // 두 글이 같다: 고를 것이 없다
		return ErrSplitSettled
	}
	// 딸려 온 출처로 믿는 기억이 되면 주제의 자리를 얻어, 그 자리의 기억이 물러날 수 있다.
	if slices.ContainsFunc(cs.order, func(id string) bool { return id != in.Memory }) {
		if _, err := checkWrite(who, OpSupersede, trust); err != nil {
			return err
		}
	}
	return nil
}

// lostSourcesTx are the sources the losing text of mark was written with, those writtenTextTx tells its trust by: none for a
// text written without one of its own. They are to be attached anew, so they have neither id nor time.
//
// 밀린 글이 같은 기억의 것이라 출처가 이미 붙어 있어도 준다: 글의 등급은 그 글을 쓴 줄이 붙인 출처로 읽는다. 때를 그대로 옮기지 않는 까닭은
// 그사이 출처 없이 쓴 바깥 글이 먼저 있던 출처를 따라 믿는 글이 되기 때문이다(trustByThenTx).
func lostSourcesTx(tx *sql.Tx, mark splitMark) ([]Source, error) {
	id := mark.holder()
	vs, err := historyTx(tx, id)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(vs, func(v Version) bool { return v.Version == mark.Lost })
	if i < 0 {
		return nil, nil
	}
	var out []Source
	add := func(src Source) { // 등급을 적어 둔다: 비우면 고침의 상한(사용자)이 된다
		out = append(out, Source{Kind: src.Kind, Ref: src.Ref, Excerpt: src.Excerpt, Hash: src.Hash, Trust: SourceTrust(src)})
	}
	if vs[i].Action == actionSplitLost {
		for _, src := range vs[i].Memory.Sources {
			add(src)
		}
		return out, nil
	}
	lines, err := linesOfTx(tx, id)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range lines {
		if l.version >= vs[textSince(vs, i)].Version && l.version <= mark.Lost {
			ids = append(ids, l.Before.SourceIDs...)
		}
	}
	list, err := json.Marshal(nonNil(ids))
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT kind, ref, excerpt, hash, trust FROM sources WHERE memory_id=? AND id IN (SELECT value FROM json_each(?)) ORDER BY at, rowid`, id, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.Kind, &src.Ref, &src.Excerpt, &src.Hash, &src.Trust); err != nil {
			return nil, err
		}
		add(src)
	}
	return out, rows.Err()
}
