package memory

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// OpenedOnce is a memory DB kept open for many Stores one after another, each for one late write (Store.Late). It gives the
// same as opening the file for each, and is not for use by several goroutines at once.
type OpenedOnce struct {
	path string
	one  *sqlitedb.One
	// unsynced says that the file is thrown away unless Settle ends well.
	unsynced bool

	made   map[string]int64 // 연결 madeBy가 기억마다 마지막으로 바꾼 때. 원장의 rowid가 madeTo인 줄까지 읽었다
	madeBy string
	madeTo int64
}

// OpenOnce opens the DB at path, which is there and has this binary's schema, as OpenRead does. With unsynced nothing waits for
// the disk: the file is one that nobody else has open and that is made again after any trouble, and Settle ends the writing.
func OpenOnce(path string, unsynced bool) (*OpenedOnce, SchemaInfo, error) {
	s, info, err := OpenRead(path)
	if err != nil {
		return nil, info, err
	}
	s.Close()
	pragmas := storePragmas
	if unsynced {
		pragmas = append([]string{storePragmas[0]}, sqlitedb.Making...)
	}
	one, err := sqlitedb.OpenOne(path, sqlitedb.Options{Busy: writeBusy, Pragmas: pragmas})
	if err != nil {
		return nil, info, i18n.Errorf("memory.err.db_open", err)
	}
	return &OpenedOnce{path: path, one: one}, info, nil
}

// Store is a store on the open file, as new as OpenRead gives it. Close it before asking for the next one: closing it leaves the
// file open.
func (o *OpenedOnce) Store() *Store {
	return &Store{db: o.one.DB(), path: o.path, Now: time.Now, Policy: DefaultPolicy()}
}

// Try runs do and throws away all it writes to the file (sqlitedb.One.Try).
func (o *OpenedOnce) Try(do func() error) error { return o.one.Try(do) }

// Close closes the file.
func (o *OpenedOnce) Close() error { return o.one.Close() }

// Settle closes a file opened with unsynced, with all that was written in it and on the disk.
func (o *OpenedOnce) Settle() error { return o.one.Settle() }

// LateAt is Store.LateAt of s, a store of this file. It reads only the ledger lines written since the last call for connection,
// so none may have been changed or taken away meanwhile, and it is not called in Try after a write.
func (o *OpenedOnce) LateAt(s *Store, connection string, sent int64, l *Late) (int64, error) {
	if o.madeBy != connection || o.made == nil {
		o.made, o.madeBy, o.madeTo = map[string]int64{}, connection, 0
	}
	if err := o.readMade(s.db); err != nil {
		return 0, err
	}
	var last int64
	for _, id := range l.about() {
		last = max(last, o.made[id])
	}
	return s.lateAt(sent, l, last), nil
}

func (o *OpenedOnce) readMade(db *sql.DB) error {
	rows, err := db.Query(`SELECT rowid, at, targets, notes FROM ledger WHERE connection=? AND rowid>? ORDER BY rowid`, o.madeBy, o.madeTo)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e LedgerEntry
		var targets, notes string
		if err := rows.Scan(&o.madeTo, &e.At, &targets, &notes); err != nil {
			return err
		}
		_ = json.Unmarshal([]byte(targets), &e.Targets)
		if notes != "" {
			_ = json.Unmarshal([]byte(notes), &e.Notes)
		}
		for _, id := range e.Targets {
			o.made[id] = max(o.made[id], e.madeAt())
		}
	}
	return rows.Err()
}

// AppliedOf are those of the late writes ops (Late.Op) that the DB holds.
func (s *Store) AppliedOf(ops []string) (map[string]bool, error) {
	list, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT value FROM json_each(?) WHERE value IN (SELECT id FROM ledger)
		OR ?||value IN (SELECT key FROM save_requests WHERE action=?)
		OR value IN (SELECT json_extract(notes,'$.`+NoteOp+`') FROM ledger WHERE notes LIKE '%"`+NoteOp+`":"%')`, string(list), opKey, ApplyLate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var op string
		if err := rows.Scan(&op); err != nil {
			return nil, err
		}
		out[op] = true
	}
	return out, rows.Err()
}
