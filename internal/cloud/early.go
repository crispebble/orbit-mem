package cloud

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 배우는 정리를 앞당기는 것과, 지금 시작해도 되는지. 훅이 부르는 것(Early, fresh)은 이 컴퓨터의 파일만 읽는다.

// freshFor is how old the last pull may be for a cleanup to start: its material is what the replica has.
const freshFor = 10 * time.Minute

// splitsLeft are the marks of split texts the writes ops left, by the replica. One that cannot be read brings nothing
// forward: the mark stays open and comes with a cleanup that is due anyway.
func (d Dir) splitsLeft(ops []string) (out []string) {
	s, info, err := memory.OpenRead(d.DB())
	if err != nil {
		return nil
	}
	defer s.Close()
	if info.State != memory.SchemaOK {
		return nil
	}
	for _, op := range ops {
		left, err := s.SplitsLeft(op)
		if err == nil {
			out = append(out, left...)
		}
	}
	return out
}

// keepEarly adds the marks the writes ops left to those that bring the next cleanup forward.
func (w *WaitingList) keepEarly(tx *sql.Tx, ops []string) error {
	if len(ops) == 0 || w.splitsOf == nil {
		return nil
	}
	left := w.splitsOf(ops)
	if len(left) == 0 {
		return nil
	}
	return changeEarly(tx, func(ids []string) []string {
		for _, id := range left {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		return ids
	})
}

// changeEarly keeps under MetaEarly what change makes of the ids that are there.
func changeEarly(tx *sql.Tx, change func([]string) []string) error {
	var raw string
	if err := tx.QueryRow(`SELECT value FROM meta WHERE key=?`, MetaEarly).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var ids []string
	_ = json.Unmarshal([]byte(raw), &ids)
	ids = change(ids)
	if len(ids) == 0 {
		return setMeta(tx, MetaEarly, "")
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return setMeta(tx, MetaEarly, string(b))
}

// Early are the ids of the marks of split texts that writes this computer sent left and no cleanup has dealt with yet.
func (d Dir) Early() (ids []string) {
	if !exists(d.WaitingDB()) {
		return nil
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return nil
	}
	defer w.Close()
	raw, err := w.Meta(MetaEarly)
	if err == nil {
		_ = json.Unmarshal([]byte(raw), &ids)
	}
	return ids
}

// SettleEarly drops ids from Early. One it cannot drop brings one more cleanup forward at most as often as the mark is
// given, so the error is left.
func (d Dir) SettleEarly(ids []string) {
	if !exists(d.WaitingDB()) {
		return
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return
	}
	defer w.Close()
	_ = w.write(func(tx *sql.Tx) error {
		return changeEarly(tx, func(there []string) []string {
			return slices.DeleteFunc(there, func(id string) bool { return slices.Contains(ids, id) })
		})
	})
}

// fresh says whether a cleanup may start as far as the space goes. With nothing kept on the server it always may; else
// the last pull has to be recent, without the server having been out of reach since.
func (d Dir) fresh(chosen Choice) bool {
	if !chosen.All && !chosen.Personal && len(chosen.Scopes) == 0 && !d.holdsMemories() {
		return true
	}
	st := d.State()
	if st.Error != "" || st.OK == 0 || time.Since(time.UnixMilli(st.OK)) > freshFor {
		return false
	}
	if !exists(d.WaitingDB()) {
		return true
	}
	w, err := d.OpenWaiting()
	if err != nil {
		return false
	}
	defer w.Close()
	away, err := w.time(MetaAway)
	return err == nil && away < st.OK
}

// holdsMemories says whether the replica has a current memory. A replica that cannot be read may have one.
func (d Dir) holdsMemories() bool {
	s, info, err := memory.OpenRead(d.DB())
	if err != nil || info.State != memory.SchemaOK {
		if s != nil {
			s.Close()
		}
		return info.State != memory.SchemaMissing
	}
	defer s.Close()
	list, err := s.List(memory.StateCurrent)
	return err != nil || len(list) > 0
}
