// Package backup knows the copies of the memory DB in the backups folder: their
// names, which of them the daily rotation may remove, when the next daily copy is
// due and the lock that keeps two processes from copying at once.
//
// The folder may hold files a person put there (before-0.3.0-memory.sqlite, notes):
// only names exactly as orbit-mem writes them are ever removed, the daily copies by
// Prune and the copies made before a change by PruneSnapshots.
package backup

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/filelock"
)

// Prefixes of the daily copies: memory-YYYYMMDD.sqlite.gz, or memory-YYYYMMDD.sqlite when it could not be
// compressed or an older orbit-mem made it, and work-YYYYMMDD.sqlite (the old work log).
const (
	PrefixMemory = "memory"
	PrefixWork   = "work"
	// PrefixAccounts names the copies orbit-mem-server keeps of server.db: server-YYYYMMDD.sqlite.
	PrefixAccounts = "server"
)

// Kinds of copies in a listing.
const (
	KindMemory   = "memory"   // 하루 사본(memory-YYYYMMDD.sqlite.gz, memory-YYYYMMDD.sqlite)
	KindWork     = "work"     // 옛 작업 기록 하루 사본(work-YYYYMMDD.sqlite)
	KindAccounts = "accounts" // 서버의 계정 DB 하루 사본(server-YYYYMMDD.sqlite)
	KindSnapshot = "snapshot" // 이름을 정한 사본(before-*.sqlite): 순환에서 빠진다
)

// Interval is how old the last daily memory copy may get before the next one is due.
const Interval = 24 * time.Hour

// LockName is the lock file in the backups folder.
const LockName = ".backup.lock"

// PackedExt is what the name of a compressed (gzip) copy ends with.
const PackedExt = ".gz"

var daily = regexp.MustCompile(`^(memory-[0-9]{8}\.sqlite(\.gz)?|(work|server)-[0-9]{8}\.sqlite)$`)

// DailyName is the name of the uncompressed daily memory copy of day's local date. The compressed one has
// PackedExt after it.
func DailyName(day time.Time) string {
	return PrefixMemory + "-" + day.Local().Format("20060102") + ".sqlite"
}

// dailyDate is the YYYYMMDD in the name of a daily copy.
func dailyDate(name string) string {
	_, rest, _ := strings.Cut(name, "-")
	return rest[:8]
}

// Copy is one copy in the backups folder.
type Copy struct {
	Name string    `json:"name"`
	Path string    `json:"path"`
	Kind string    `json:"kind"`
	At   time.Time `json:"at"` // 파일을 마지막으로 쓴 때
	Size int64     `json:"size"`
}

// IsDaily says whether name is a daily copy of prefix that the rotation may remove.
func IsDaily(name, prefix string) bool {
	return daily.MatchString(name) && strings.HasPrefix(name, prefix+"-")
}

func kindOf(name string) string {
	switch {
	case IsDaily(name, PrefixMemory):
		return KindMemory
	case IsDaily(name, PrefixWork):
		return KindWork
	case IsDaily(name, PrefixAccounts):
		return KindAccounts
	case strings.HasPrefix(name, "before-") && strings.HasSuffix(name, ".sqlite"):
		return KindSnapshot
	}
	return ""
}

// List is every orbit-mem copy in dir (daily copies and named snapshots), newest first.
// Other files and folders are left out. A missing dir is an empty list.
func List(dir string) ([]Copy, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []Copy{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Copy{}
	for _, e := range entries {
		kind := kindOf(e.Name())
		if kind == "" || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // 읽는 사이에 지워졌다
		}
		out = append(out, Copy{Name: e.Name(), Path: filepath.Join(dir, e.Name()), Kind: kind, At: info.ModTime(), Size: info.Size()})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// Last is the newest daily copy of prefix.
func Last(dir, prefix string) (Copy, bool) {
	list, _ := List(dir)
	for _, c := range list {
		if IsDaily(c.Name, prefix) {
			return c, true
		}
	}
	return Copy{}, false
}

// Count is the number of days with a daily copy of prefix, as the rotation counts them: a day that has both
// forms is one.
func Count(dir, prefix string) int {
	list, _ := List(dir)
	days := map[string]bool{}
	for _, c := range list {
		if IsDaily(c.Name, prefix) {
			days[dailyDate(c.Name)] = true
		}
	}
	return len(days)
}

// Due says whether a daily memory copy is due (DueOf).
func Due(dir string, now time.Time) bool { return DueOf(dir, PrefixMemory, now) }

// DueOf says whether a daily copy of prefix is due: there is none, or the newest is
// Interval or more away from now. A copy dated in the future (the clock went
// back) counts by the same distance, so it does not hold back copies forever.
func DueOf(dir, prefix string, now time.Time) bool {
	last, ok := Last(dir, prefix)
	if !ok {
		return true
	}
	age := now.Sub(last.At)
	if age < 0 {
		age = -age
	}
	return age >= Interval
}

// Prune removes the daily copies of prefix older than the newest keep days that have one, by the date in the
// name; both forms of a day go together. Only regular files with the exact daily name are touched; keep below 1
// removes nothing. It returns the removed names.
func Prune(dir, prefix string, keep int) ([]string, error) {
	removed := []string{}
	if keep < 1 {
		return removed, nil
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return removed, nil
	}
	if err != nil {
		return removed, err
	}
	byDay := map[string][]string{}
	var days []string
	for _, e := range entries { // 이름순이다
		if !IsDaily(e.Name(), prefix) || !e.Type().IsRegular() {
			continue
		}
		day := dailyDate(e.Name())
		if byDay[day] == nil {
			days = append(days, day)
		}
		byDay[day] = append(byDay[day], e.Name())
	}
	sort.Strings(days)
	var firstErr error
	for ; len(days) > keep; days = days[1:] {
		for _, name := range byDay[days[0]] {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			removed = append(removed, name)
		}
	}
	return removed, firstErr
}

// Lock takes the backups folder's lock (creating the folder), waiting up to wait.
// ok is false when another process still holds it after wait. The lock is the
// OS file lock, so a crashed holder never leaves it taken.
func Lock(dir string, wait time.Duration) (unlock func(), ok bool, err error) {
	return filelock.Lock(filepath.Join(dir, LockName), wait)
}
