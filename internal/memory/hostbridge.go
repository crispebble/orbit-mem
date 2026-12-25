package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 읽기 다리 색인(명세 · orbit-mem 2판 17절, 계획 T8·P-10·P-11). Claude Code auto memory 파일을 찾기에 함께 보이려고,
// 그 파일을 훑은 결과를 기억 행이 아니라 별도 표(host_memory_files)에 둔다. 그래서 기억 수·id 집합·내보내기·이전·원장에
// 섞이지 않는다. 이 표는 스키마 8 안에서 더한 것이다(CREATE IF NOT EXISTS, 판 번호는 그대로).
//
// 이 파일은 표를 읽고 쓰는 저장 함수만 모은다. 파일을 훑고 거르는 일은 internal/hostbridge가 하고 이 함수들을 거쳐
// 저장한다(Store.DB()를 직접 쓰지 않는다, P-10). orbit-mem은 그 파일을 쓰지 않는다.

// bridgeSchema is the table of the read bridge. synced_at is when the row was last written; rejected is why the
// entry check refused the file ("" for an indexed one): such a row holds no words, so it is never found or read, and
// doctor lists it.
const bridgeSchema = `
CREATE TABLE IF NOT EXISTS host_memory_files (
  id TEXT PRIMARY KEY, path TEXT NOT NULL UNIQUE, dir TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '', tokens TEXT NOT NULL DEFAULT '', hash TEXT NOT NULL DEFAULT '',
  mtime INTEGER NOT NULL DEFAULT 0, rejected TEXT NOT NULL DEFAULT '', synced_at INTEGER NOT NULL DEFAULT 0);
`

// metaBridgeSyncedAt is the meta key of the last sync's time (Unix ms).
const (
	metaBridgeSyncedAt = "hostbridge.synced_at"
	metaBridgeCapped   = "hostbridge.capped"
	// metaBridgeTriedAt is when a rescan was last asked for or finished, whatever its outcome (Unix ms). It gates the
	// session-start launch; metaBridgeSyncedAt is only a rescan that succeeded.
	metaBridgeTriedAt = "hostbridge.tried_at"
)

// bridgeIDPrefix starts the id of a bridge file; the rest is a hash of its path.
const bridgeIDPrefix = "h-"

// BridgeID is the id of the host memory file at path: "h-" and 16 hex digits of the SHA-256 of the path.
func BridgeID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return bridgeIDPrefix + hex.EncodeToString(sum[:8])
}

// IsBridgeID says whether id is the id of a bridge file (BridgeID's shape).
func IsBridgeID(id string) bool {
	h, ok := strings.CutPrefix(id, bridgeIDPrefix)
	if !ok || len(h) != 16 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

// BridgeEntry is one host memory file the scan saw, as BridgeSync takes it. Text is what the words are made from
// (title and body); it is not stored, only its words. Hash tells a changed file from an unchanged one. Rejected is
// the entry check's reason (a Reject* value) when it refused the file: the entry is then kept without words.
type BridgeEntry struct {
	Path, Dir, Title, Summary, Text, Hash string
	MTime                                 int64 // Unix ms
	Rejected                              string
}

// BridgeFile is a bridge file as the index holds it.
type BridgeFile struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Dir      string `json:"dir,omitempty"` // the known folder its scope matched, "" when none matched (found with scope=all only)
	Title    string `json:"title"`
	Summary  string `json:"summary,omitempty"`
	MTime    int64  `json:"mtime"`
	Rejected string `json:"rejected,omitempty"`
}

// BridgeSyncResult says what a sync changed. New and Changed count indexed files only (a file the entry check
// refused counts in Rejected); Removed is the files the sync took out of the index (gone, or past the window).
type BridgeSyncResult struct {
	New, Changed, Removed, Indexed, Rejected int
}

// BridgeSync makes the index hold exactly entries, in one transaction: a path not seen before is new, a path whose
// hash differs is changed, a path in the index and not in entries is removed. The folder, title and time of an
// unchanged file are brought up to date without counting it as changed. capped are the paths of the files the scan
// left out over its file limit: they leave the index but are not counted removed, and their number is kept for doctor.
func (s *Store) BridgeSync(entries []BridgeEntry, capped []string) (BridgeSyncResult, error) {
	var r BridgeSyncResult
	err := s.inTx(func(tx *sql.Tx) error {
		r = BridgeSyncResult{}
		old := map[string]string{} // path → hash
		rows, err := tx.Query(`SELECT path, hash, rejected FROM host_memory_files`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var path, hash, rej string
			if err := rows.Scan(&path, &hash, &rej); err != nil {
				rows.Close()
				return err
			}
			if rej == "" {
				old[path] = hash
			} else {
				old[path] = ""
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		now := s.nowMs()
		seen := map[string]bool{}
		for _, e := range entries {
			if seen[e.Path] {
				continue
			}
			seen[e.Path] = true
			prev, had := old[e.Path]
			tokens := ""
			if e.Rejected == "" {
				tokens = indexText(e.Text)
				switch {
				case !had || prev == "":
					r.New++
				case prev != e.Hash:
					r.Changed++
				}
				r.Indexed++
			} else {
				e.Title, e.Summary = "", ""
				r.Rejected++
			}
			if _, err := tx.Exec(`INSERT INTO host_memory_files(id,path,dir,title,summary,tokens,hash,mtime,rejected,synced_at) VALUES(?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(path) DO UPDATE SET dir=excluded.dir,title=excluded.title,summary=excluded.summary,tokens=excluded.tokens,
				hash=excluded.hash,mtime=excluded.mtime,rejected=excluded.rejected,synced_at=excluded.synced_at`,
				BridgeID(e.Path), e.Path, e.Dir, e.Title, e.Summary, tokens, e.Hash, e.MTime, e.Rejected, now); err != nil {
				return err
			}
		}
		for path, hash := range old {
			if seen[path] {
				continue
			}
			if _, err := tx.Exec(`DELETE FROM host_memory_files WHERE path=?`, path); err != nil {
				return err
			}
			if hash != "" && !slices.Contains(capped, path) {
				r.Removed++
			}
		}
		for k, v := range map[string]string{metaBridgeSyncedAt: strconv.FormatInt(now, 10), metaBridgeCapped: strconv.Itoa(len(capped))} {
			if _, err = tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
				return err
			}
		}
		return nil
	})
	return r, err
}

// BridgeQuery selects bridge files for a find. Place is where the session works (its files are the ones whose
// matched folder is the session folder or a parent); All reads every file, matched or not (scope=all); a query
// with neither (global only) finds nothing, as no bridge file is a user-wide memory.
type BridgeQuery struct {
	Query      string
	Place      *place.Place
	All        bool
	GlobalOnly bool
	Limit      int
	// Keep, when set, is asked of the hits best first and drops the ones it refuses before Limit counts, so a caller
	// that checks the files can pass over any number of dead lines.
	Keep func(BridgeFile) bool
}

// BridgeFind finds bridge files by the words of the query, best first. A file needs at least half of the query's
// words (rounded up); a title word counts double. An empty or blank query gives the newest files; a query with text
// but no letter or digit in it (symbols, emoji) gives none. Equal scores go newest first.
func (s *Store) BridgeFind(q BridgeQuery) ([]BridgeFile, error) {
	if q.GlobalOnly || (!q.All && q.Place == nil) {
		return nil, nil
	}
	// 이모지의 변형 선택자(U+FE0F)는 결합 기호라 혼자 토큰이 된다. 낱말로 세면 그 이모지가 든 파일이 걸리므로 버린다.
	qt := slices.DeleteFunc(queryTokens(q.Query, findTokenLimit), func(tok string) bool {
		return strings.IndexFunc(tok, func(r rune) bool {
			return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Co, r)
		}) < 0
	})
	// 낱말이 없다고 빈 질의로 보면 모든 파일이 나온다. 기억 쪽 찾기(readFind)처럼 아무것도 주지 않는다.
	if len(qt) == 0 && strings.TrimSpace(q.Query) != "" {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id,path,dir,title,summary,tokens,mtime FROM host_memory_files WHERE rejected=''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type scored struct {
		f     BridgeFile
		score int
	}
	var hits []scored
	for rows.Next() {
		var f BridgeFile
		var tokens string
		if err := rows.Scan(&f.ID, &f.Path, &f.Dir, &f.Title, &f.Summary, &tokens, &f.MTime); err != nil {
			return nil, err
		}
		if !q.All && !(f.Dir != "" && q.Place.Sees(place.ScopeUnknown, f.Dir)) {
			continue
		}
		score := 0
		if len(qt) > 0 {
			have := map[string]bool{}
			for _, t := range strings.Fields(tokens) {
				have[t] = true
			}
			title := map[string]bool{}
			for _, t := range indexTokens(f.Title) {
				title[t] = true
			}
			matched := 0
			for _, t := range qt {
				if have[t] {
					matched++
					score++
					if title[t] {
						score++
					}
				}
			}
			if matched*2 < len(qt) {
				continue
			}
		}
		hits = append(hits, scored{f, score})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if hits[i].f.MTime != hits[j].f.MTime {
			return hits[i].f.MTime > hits[j].f.MTime
		}
		return hits[i].f.ID < hits[j].f.ID
	})
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	out := make([]BridgeFile, 0, min(limit, len(hits)))
	for i := 0; i < len(hits) && len(out) < limit; i++ {
		if q.Keep == nil || q.Keep(hits[i].f) {
			out = append(out, hits[i].f)
		}
	}
	return out, nil
}

// BridgeGet is the indexed bridge file with this id. A file the entry check refused, or one not in the index, is
// ErrNotFound.
func (s *Store) BridgeGet(id string) (BridgeFile, error) {
	var f BridgeFile
	err := s.db.QueryRow(`SELECT id,path,dir,title,summary,mtime FROM host_memory_files WHERE id=? AND rejected=''`, id).
		Scan(&f.ID, &f.Path, &f.Dir, &f.Title, &f.Summary, &f.MTime)
	if err == sql.ErrNoRows {
		return BridgeFile{}, ErrNotFound
	}
	return f, err
}

// BridgeStatus is what doctor shows of the read bridge.
type BridgeStatus struct {
	Indexed  int          `json:"indexed"`
	SyncedAt int64        `json:"syncedAt,omitempty"` // Unix ms of the last sync, 0 when none ran
	TriedAt  int64        `json:"triedAt,omitempty"`  // Unix ms of the last rescan attempt, successful or not
	Capped   int          `json:"capped,omitempty"`   // files the last sync left out over its file limit
	Rejected []BridgeFile `json:"rejected"`           // the files the entry check refused (path and reason, no text)
}

// BridgeStatus reads the index's size, the last sync's time and the refused files.
func (s *Store) BridgeStatus() (BridgeStatus, error) {
	st := BridgeStatus{Rejected: []BridgeFile{}}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM host_memory_files WHERE rejected=''`).Scan(&st.Indexed); err != nil {
		return st, err
	}
	rows, err := s.db.Query(`SELECT id,path,rejected,mtime FROM host_memory_files WHERE rejected<>'' ORDER BY path`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var f BridgeFile
		if err := rows.Scan(&f.ID, &f.Path, &f.Rejected, &f.MTime); err != nil {
			return st, err
		}
		st.Rejected = append(st.Rejected, f)
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	st.SyncedAt = s.BridgeSyncedAt()
	st.TriedAt, _ = strconv.ParseInt(s.Meta(metaBridgeTriedAt), 10, 64)
	st.Capped, _ = strconv.Atoi(s.Meta(metaBridgeCapped))
	return st, nil
}

// KnownFolders are the absolute folders orbit-mem knows from its own records: the folder a memory was saved in and
// the folder of every session in the activity log. The read bridge encodes them the way Claude Code names its
// project folders to tell which one a host memory file belongs to.
func (s *Store) KnownFolders() ([]string, error) {
	rows, err := s.db.Query(`SELECT project FROM memories WHERE project LIKE '/%' UNION SELECT cwd FROM activity WHERE cwd LIKE '/%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	sort.Strings(out)
	return out, rows.Err()
}

// BridgeSyncedAt is when the index was last synced (Unix ms), 0 when it never was.
func (s *Store) BridgeSyncedAt() int64 {
	n, _ := strconv.ParseInt(s.Meta(metaBridgeSyncedAt), 10, 64)
	return n
}

// BridgeClaimTry takes the right to start a rescan: in one statement it sets the attempt time to now when none is
// recorded or the last one is older than stale, and says whether this call set it. Of several sessions starting
// together only one gets true. prev is the value before and mine the one it set, for BridgeUnclaimTry.
func (s *Store) BridgeClaimTry(stale time.Duration) (claimed bool, prev, mine string, err error) {
	prev = s.Meta(metaBridgeTriedAt)
	now := s.Now()
	mine = strconv.FormatInt(now.UnixMilli(), 10)
	res, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE CAST(meta.value AS INTEGER) < ?`,
		metaBridgeTriedAt, mine, now.Add(-stale).UnixMilli())
	if err != nil {
		return false, prev, mine, err
	}
	n, err := res.RowsAffected()
	return n == 1, prev, mine, err
}

// BridgeUnclaimTry puts the attempt time back to prev when the rescan could not be started, so the next session
// tries again. It does so only while the value is still mine (what BridgeClaimTry set): a later attempt is left.
func (s *Store) BridgeUnclaimTry(prev, mine string) error {
	if prev == "" {
		_, err := s.db.Exec(`DELETE FROM meta WHERE key=? AND value=?`, metaBridgeTriedAt, mine)
		return err
	}
	_, err := s.db.Exec(`UPDATE meta SET value=? WHERE key=? AND value=?`, prev, metaBridgeTriedAt, mine)
	return err
}

// BridgeClearTried forgets the attempt time, so the next session start rescans at once.
func (s *Store) BridgeClearTried() error {
	_, err := s.db.Exec(`DELETE FROM meta WHERE key=?`, metaBridgeTriedAt)
	return err
}

// BridgeMarkTried records that a rescan was attempted just now, whatever came of it.
func (s *Store) BridgeMarkTried() error {
	return s.SetMeta(metaBridgeTriedAt, strconv.FormatInt(s.Now().UnixMilli(), 10))
}
