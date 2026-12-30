package backup

// 바꾸기 전에 만든 사본(before-*.sqlite)의 보관. 하루 사본의 순환(Prune)과 따로 돈다: 언제 지울지는 하루 정리가 정하고
// (memory/retention.go), 여기서는 무엇이 지울 차례인지와 지우는 일만 맡는다.

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// SnapshotDays is how old a copy made before a change must be before it may be removed.
const SnapshotDays = 30

// ErrLocked says another process still held the backups folder's lock after the wait.
var ErrLocked = errors.New("the backups folder is in use")

// 제품이 붙이는 이름과 정확히 같은 꼴만 받는다(memory의 nameCopy: 같은 초의 둘째 사본부터 -2 … -100). 사람이 둔 파일이
// 비슷한 이름을 가질 수 있으므로 모르는 꼴은 남긴다.
var snapshotName = regexp.MustCompile(`^before-(schema(?:-v(?:0|[1-9][0-9]*))?|restore|import|migrate|push|keep)-([0-9]{8}T[0-9]{6})(?:-([2-9]|[1-9][0-9]|100))?\.sqlite$`)

// snapshot is a copy made before a change: what change, when, and which one of that second.
type snapshot struct {
	Copy
	change string
	made   time.Time
	nth    int
}

// parseSnapshot reads a name orbit-mem gives a copy made before a change. ok is false for any other name.
func parseSnapshot(name string) (s snapshot, ok bool) {
	m := snapshotName.FindStringSubmatch(name)
	if m == nil {
		return s, false
	}
	made, err := time.ParseInLocation("20060102T150405", m[2], time.Local)
	if err != nil {
		return s, false
	}
	s.change, s.made = m[1], made
	if len(s.change) > len("schema") && s.change[:len("schema")] == "schema" { // 이름에 붙은 스키마 버전이 달라도 한 종류다
		s.change = "schema"
	}
	s.nth, _ = strconv.Atoi(m[3])
	return s, true
}

// OldSnapshots lists the copies made before a change that are due to be removed at now: of each kind of change
// (a schema migration, a restore, an import, a move) all but the newest keep and those SnapshotDays old or
// younger. keep below 1 keeps everything. Files with any other name, folders and links are never listed, nor do
// they count towards keep. A missing dir is an empty list.
func OldSnapshots(dir string, keep int, now time.Time) ([]Copy, error) {
	if keep < 1 {
		return nil, nil
	}
	copies, err := List(dir)
	if err != nil {
		return nil, err
	}
	byChange := map[string][]snapshot{}
	for _, c := range copies {
		if s, ok := parseSnapshot(c.Name); ok {
			s.Copy = c
			byChange[s.change] = append(byChange[s.change], s)
		}
	}
	limit := now.AddDate(0, 0, -SnapshotDays)
	var out []Copy
	for _, all := range byChange {
		slices.SortFunc(all, func(a, b snapshot) int { // 새것부터
			if c := b.made.Compare(a.made); c != 0 {
				return c
			}
			return b.nth - a.nth
		})
		for i, s := range all {
			// 이름과 파일 시각이 모두 오래된 것만: 하나라도 새것이면 언제 만들었는지 확실하지 않다.
			if i >= keep && s.made.Before(limit) && s.At.Before(limit) {
				out = append(out, s.Copy)
			}
		}
	}
	return out, nil
}

// PruneSnapshots removes the copies OldSnapshots lists, under the folder's lock, and returns them. When another
// process keeps the lock for wait it removes nothing and returns ErrLocked. With nothing to remove it does not
// touch the folder.
func PruneSnapshots(dir string, keep int, now time.Time, wait time.Duration) ([]Copy, error) {
	if old, err := OldSnapshots(dir, keep, now); err != nil || len(old) == 0 {
		return nil, err
	}
	unlock, ok, err := Lock(dir, wait)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrLocked
	}
	defer unlock()
	old, err := OldSnapshots(dir, keep, now) // 기다리는 사이에 바뀌었을 수 있다
	if err != nil {
		return nil, err
	}
	var removed []Copy
	var firstErr error
	for _, c := range old {
		if err := os.Remove(filepath.Join(dir, c.Name)); err != nil {
			if !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed = append(removed, c)
	}
	return removed, firstErr
}
