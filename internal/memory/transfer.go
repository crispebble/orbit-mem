package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Import results (orbit-mem import).
const (
	ImportDone      = "imported"
	ImportExists    = "exists"    // 같은 id가 이미 있다: 그대로 두고 건너뛴다
	ImportDuplicate = "duplicate" // 같은 종류·범위·제목의 숨기지 않은 기억이 이미 있다
	ImportInvalid   = "invalid"   // 종류·상태·범위·제목이 틀렸다
	ImportForgotten = "forgotten" // 지운 기억이다(id나 legacy_id가 forgotten에 있다): 되살리지 않고 건너뛴다
)

// Export reads every memory in the given states (all when none are given) with its sources, days and links,
// oldest first.
func (s *Store) Export(states ...string) ([]Memory, error) {
	if len(states) == 0 {
		states = States
	}
	list, err := s.List(states...)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt < list[j].CreatedAt
		}
		return list[i].ID < list[j].ID
	})
	out := make([]Memory, 0, len(list))
	for _, m := range list {
		full, err := s.Get(m.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, full)
	}
	return out, nil
}

var memoryIDForm = regexp.MustCompile(`^m-[0-9A-Za-z]+$`)

// ValidMemoryID tells whether id has the form NewID("m-") gives (it is used as a file name on export).
func ValidMemoryID(id string) bool { return memoryIDForm.MatchString(id) }

// VersionImport is the Version.Action of a memory as ImportWith added it.
const VersionImport = "import"

// ImportResult is what ImportWith did with one memory.
type ImportResult struct {
	// Status is ImportDone, or why the memory was skipped (ImportExists and the others).
	Status string
	// PinDropped is the core place the memory that kept a shared topic seat could not take from the one it
	// replaced. A dry run writes nothing and so cannot tell it.
	PinDropped []PinDrop
}

// Import is ImportWith for a caller that needs only the status.
func (s *Store) Import(m Memory, reason string, dry bool) (string, error) {
	r, err := s.ImportWith(m, reason, dry)
	return r.Status, err
}

// ImportWith adds an exported memory as it was: the same id, kind, scope, state, texts, times
// and sources, with one history entry "import" (reason). A state of before schema 8 (an export of 0.22) is read
// by legacyState, as an old snapshot is. It never changes a memory that is already there, except one rule: the
// current value of a topic stays one (seat.go). When the imported memory and a memory already there are both
// current in the same place, the one changed later (updated_at) stays current and the other is superseded by it,
// and that change is kept as one ledger line (ChangeImportSeat, channel cli) that undoes it. A core place of the
// superseded one goes to the other as in a save's replacement, or the line and the result say why not. The error of
// Room is given as it is, and nothing was added then. With
// dry, it only says what it would do. Links are left to the caller (both ends must be there first).
func (s *Store) ImportWith(m Memory, reason string, dry bool) (ImportResult, error) {
	var res ImportResult
	if m.State == legacyCandidate { // 0.22의 후보는 이전처럼 「AI 추론」 표시를 단다(markInferred)
		m.Tags, m.Aliases, _ = markInferred(cleanTags(m.Tags), m.Aliases)
	}
	m.State = legacyState(m.State, m.SupersededBy != "")
	m.Title = strings.TrimSpace(m.Title)
	if !ValidMemoryID(m.ID) || !validKind(m.Kind) || m.Title == "" || strings.ContainsAny(m.Title, "\r\n") ||
		utf8.RuneCountInString(m.Title) > 200 || len(m.Body) > 32<<10 || !validScope(m.Scope) || !contains(States, m.State) {
		return ImportResult{Status: ImportInvalid}, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	// 지운 기억은 파일이 되살리지 못한다. ImportExists 앞에서 보는 까닭: 지운 id는 memories에 없어 그대로 두면 새로 들어온다.
	if forgotten, err := forgottenTx(tx, m.ID, m.LegacyID); err != nil {
		return res, err
	} else if forgotten {
		return ImportResult{Status: ImportForgotten}, nil
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE id=? OR (legacy_id IS NOT NULL AND legacy_id=?)`, m.ID, nullIfEmpty(m.LegacyID)).Scan(&n); err != nil {
		return res, err
	}
	if n > 0 {
		return ImportResult{Status: ImportExists}, nil
	}
	// 치운 기억(옛 숨김·만료 포함)은 같은 제목이 있어도 들인다: 어디에도 보이지 않아 겹쳐 보이지 않는다.
	if m.State != StateRemoved {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE kind=? AND `+sameScopeSQL+` AND title_key=? AND state<>?`, m.Kind, m.Scope, m.Project, TitleKey(m.Title), StateRemoved).Scan(&n); err != nil {
			return res, err
		}
		if n > 0 {
			return ImportResult{Status: ImportDuplicate}, nil
		}
	}
	if dry {
		return ImportResult{Status: ImportDone}, nil
	}
	// 대체한 새 판을 지웠으면 옛 판은 낡은 채로 들이고 대체 표시만 비운다(Forget의 clearSuccessorTx와 같다).
	if m.SupersededBy != "" {
		if gone, err := forgottenTx(tx, m.SupersededBy, ""); err != nil {
			return res, err
		} else if gone {
			m.SupersededBy, m.StaleReason = "", forgetSuccessorGone
		}
	}
	now := s.nowMs()
	if m.Version < 1 {
		m.Version = 1
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = now
	}
	if m.UpdatedAt == 0 {
		m.UpdatedAt = m.CreatedAt
	}
	m.Tags = cleanTags(m.Tags)
	tags, _ := json.Marshal(m.Tags)
	// 다른 곳에서 쓴 파일: 한도에 들어가는 것만 들이고, 비밀값으로 보이는 별칭은 저장과 같이 들이지 않는다.
	aliases, _ := NormalizeAliases(m.Aliases)
	aliases = slices.DeleteFunc(aliases, func(a string) bool { return MaskSecrets(a) != a })
	tools, err := cleanTools(m.Tools)
	if err != nil {
		tools = nil // 옛 판이 내보낸 줄에는 없고, 틀린 이름은 트리거 없이 들여온다
	}
	if _, err := tx.Exec(`INSERT INTO memories(id,kind,scope,project,state,title,title_key,body,tags,version,created_at,updated_at,superseded_by,stale_reason,legacy_id,
		retention,review_days,review_at,expires_at,topic,tools,aliases) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.Kind, m.Scope, m.Project, m.State, m.Title, TitleKey(m.Title), m.Body, string(tags), m.Version, m.CreatedAt, m.UpdatedAt, m.SupersededBy, m.StaleReason, nullIfEmpty(m.LegacyID),
		m.Retention, m.ReviewDays, m.ReviewAt, m.ExpiresAt, TopicKey(m.Topic), toolsJSON(tools), aliasesJSON(aliases)); err != nil {
		return res, err
	}
	if err := indexTx(tx, m.ID); err != nil {
		return res, err
	}
	for _, src := range m.Sources {
		if !contains(SourceKinds, src.Kind) {
			continue
		}
		if err := addSourceTx(tx, m.ID, src, now); err != nil {
			return res, err
		}
	}
	// 내보낸 줄은 다시 나온 날만 알고 세션은 모른다: 스키마 6 이행처럼 세션 하나(legacySession)로 들인다.
	for _, day := range m.Days {
		if err := recordSightingTx(tx, m.ID, "", day, now); err != nil {
			return res, err
		}
	}
	if err := versionTx(tx, m, VersionImport, reason, now); err != nil {
		return res, err
	}
	// 들여온 기억은 파일의 옛 날짜를 지니고 원장 줄이 없다. 이 DB에 언제 들어왔는지는 여기에만 남는다(importedSinceTx).
	if _, err := tx.Exec(`UPDATE memory_versions SET snapshot=json_set(snapshot,'$.entered',(SELECT epoch||':'||seq FROM space_clock WHERE id=1))
		WHERE memory_id=? AND version=?`, m.ID, m.Version); err != nil {
		return res, err
	}
	// 출처가 다 붙은 뒤에 주제 자리를 맞춘다: 믿을 수 없는 출처뿐인 기억은 자리를 차지하지 않는다.
	displaced, err := settleSeatTx(tx, m.ID, now)
	if err != nil {
		return res, err
	}
	for _, d := range displaced {
		before, drops, err := s.passSeatPinTx(tx, d.Before, d.Winner, Who{Actor: ActorUser, Channel: ChannelCLI})
		if err != nil {
			return res, err
		}
		var notes map[string]any
		if len(drops) > 0 {
			notes = map[string]any{NotePinDropped: drops}
			res.PinDropped = append(res.PinDropped, drops...)
		}
		id, err := s.recordChangeTx(tx, Change{Kind: ChangeImportSeat, Actor: ActorUser, Channel: ChannelCLI,
			Targets: []string{d.Before.ID, d.Winner}, Before: LedgerBefore{Memories: before}, Notes: notes,
			Summary: "들여오기: 같은 자리의 현재값 " + d.Before.ID + "를 더 새 " + d.Winner + "가 대체함",
			Basis:   "같은 범위·종류 무리·주제의 현재값은 하나다(최신이 이긴다): " + reason})
		if err != nil {
			return res, err
		}
		if err := s.settleSplitsTx(tx, changeLine{id: id, kind: ChangeImportSeat, before: before}, splitFacts{}); err != nil {
			return res, err
		}
	}
	if err := fitsOrYield(tx, s.Room); err != nil {
		return ImportResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ImportResult{}, err
	}
	res.Status = ImportDone
	return res, nil
}

// importedSinceTx gives the memories ImportWith added to this DB after at. One imported before it kept the place is not among
// them.
func importedSinceTx(tx *sql.Tx, at Position) (ids []string, err error) {
	rows, err := tx.Query(`SELECT memory_id FROM memory_versions WHERE memory_id IN (SELECT id FROM changed WHERE kind=? AND seq>?) AND action=?
		AND CASE WHEN json_valid(snapshot) THEN json_extract(snapshot,'$.entered') LIKE ? AND CAST(substr(json_extract(snapshot,'$.entered'),?) AS INTEGER)>? END`,
		ChangedMemory, at.Seq, VersionImport, at.Epoch+":%", len(at.Epoch)+2, at.Seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Exists says whether a memory id is there.
func (s *Store) Exists(id string) bool {
	var x string
	err := s.db.QueryRow(`SELECT id FROM memories WHERE id=?`, id).Scan(&x)
	return !errors.Is(err, sql.ErrNoRows) && err == nil
}
