package server

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 돌보기: 공간마다 하루 한 번 사본과 정리. 클라우드 공간의 정리는 서버만 한다: 기기의 것은 읽기용 사본이다.
//
//	<data>/backups/server-YYYYMMDD.sqlite                         계정 DB
//	<data>/spaces/<공간>/backups/memory-YYYYMMDD.sqlite.gz        기억(로컬 제품의 하루 사본과 같은 꼴)
//
// 하루 사본은 만들고도 디스크에 1GB가 넘게 남을 때만 만든다(copyFits): 사본이 자리를 다 써 모두의 저장이 멈추지 않게 한다. 사람이
// 시킨 백업(Backup)은 자리를 보지 않는다.
//
// 계정이 하나도 없으면 계정 사본을 쓰지도 지우지도 않는다: server.db를 잃은 서버는 앞의 사본으로 되살려야 하므로, 빈 것으로 덮거나
// 날수로 지우지 않는다.

// BackupKeep is how many days of daily copies a server keeps unless it is told another number.
const BackupKeep = 14

const (
	upkeepEvery = time.Hour   // 하루가 지났는지 보는 간격
	backupWait  = time.Minute // 사람이 시킨 백업이 도는 백업을 기다리는 시간
)

// Upkeep makes the daily copies and runs the daily tidy of every space, now and then as each day passes, until ctx
// ends. keep is the days of copies that stay; 0 makes none. What fails is logged and tried again: a copy in an hour,
// a tidy the next day.
func (s *Server) Upkeep(ctx context.Context, keep int) {
	tick := time.NewTicker(upkeepEvery)
	defer tick.Stop()
	for {
		s.upkeep(ctx, keep)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) upkeep(ctx context.Context, keep int) {
	// 첫 설정을 기다리는 서버에는 돌볼 것이 없다. 여기서 사본을 만들면 다시 켤 때 자료가 있는 서버와 헷갈린다.
	if st, err := s.gate.state(); err != nil || st != stateOpen {
		if err != nil {
			s.log.Printf("upkeep: %v", err)
		}
		return
	}
	some, err := s.accounts.hasAccounts()
	if err != nil {
		s.log.Printf("upkeep accounts backup: %v", err)
	}
	if some && keep > 0 && backup.DueOf(s.accountCopies(), backup.PrefixAccounts, s.accounts.Now()) {
		used, err := s.accounts.used()
		pruned := dropOldCopies(s.accountCopies(), backup.PrefixAccounts, keep)
		if err == nil {
			err = s.copyFits(used)
		}
		if err == nil {
			_, err = s.accounts.backup(s.accountCopies(), keep)
		}
		if err := errors.Join(pruned, err); err != nil {
			s.log.Printf("upkeep accounts backup: %v", err)
		}
	}
	if err := s.accounts.dropExpired(); err != nil {
		s.log.Printf("upkeep tokens: %v", err)
	}
	if err := s.accounts.dropOldRequests(); err != nil {
		s.log.Printf("upkeep signup requests: %v", err)
	}
	users, err := s.accounts.Users()
	if err != nil {
		s.log.Printf("upkeep: %v", err)
		return
	}
	for _, u := range users { // 멈춘 계정도 돌본다: 기억은 그대로 있다
		if ctx.Err() != nil {
			return
		}
		if err := s.keepSpace(u.Space, keep); err != nil {
			s.log.Printf("upkeep %s: %v", u.Space, err)
		}
	}
}

// DiskShort says with an error why nothing is saved now for any account: ErrDiskLow, or ErrNoMeasure. nil is a disk with room.
// It is what a save is refused with, so that a page or a signup tells the same.
func (s *Server) DiskShort() error { return s.spaces.spare(leastFree) }

// WithLang gives the language of what the server writes in its log for people. Without it that is the current one (i18n).
func WithLang(l i18n.Lang) Option { return func(s *Server) { s.lang = l } }

// WarnDisk tells in the log, in its language (WithLang), that the server starts with a disk that has no room for a save. An older
// server, which measured nothing, saved on such a disk.
func (s *Server) WarnDisk() {
	switch err := s.DiskShort(); {
	case errors.Is(err, ErrDiskLow):
		s.log.Print(i18n.TIn(s.lang, "server.disk.low", s.spaces.dir))
	case err != nil:
		_, why := s.spaces.free(s.spaces.dir)
		s.log.Print(i18n.TIn(s.lang, "server.disk.unknown", s.spaces.dir, why))
	}
}

// copyFits says with nil that a daily copy of a DB that uses used bytes leaves more than leastFree on the disk.
// Its error is for the log, in the language of the people who read it.
func (s *Server) copyFits(used int64) error {
	switch err := s.spaces.spare(leastFree + used + 1); {
	case errors.Is(err, ErrDiskLow):
		return errors.New(i18n.TIn(s.lang, "server.copy.disk_low", used))
	case err != nil:
		return errors.New(i18n.TIn(s.lang, "server.copy.no_measure"))
	}
	return nil
}

// dropOldCopies removes the daily copies of prefix past the newest keep days. 새 사본을 만들기 전에, 그리고 만들 자리가 없어도
// 한다: 디스크가 모자랄 때 자리를 비우는 길이다. 다른 백업이 잠금을 쥐고 있으면 그것이 끝에 지운다.
func dropOldCopies(dir, prefix string, keep int) error {
	unlock, ok, err := backup.Lock(dir, 0)
	if err != nil || !ok {
		return err
	}
	defer unlock()
	_, err = backup.Prune(dir, prefix, keep)
	return err
}

// keepSpace copies one space when a day has passed and the disk has room for it, and then tidies it once a day: the copy is of
// before the tidy, which does not wait for one that did not fit. The old records of tool calls go every time.
func (s *Server) keepSpace(space string, keep int) error {
	if used, err := s.spaces.used(space); err != nil || !used {
		return err
	}
	err := s.spaces.maintain(space, func(st *memory.Store) error {
		var errs []error
		if err := st.EraseLeft(); err != nil { // 지울 때 누가 읽는 중이어서 못 비운 것
			errs = append(errs, err)
		}
		if dir := s.spaces.copies(space); keep > 0 && backup.Due(dir, s.accounts.Now()) { // 오늘 것이 있으면 자리를 볼 까닭이 없다
			used, err := st.Used()
			errs = append(errs, dropOldCopies(dir, backup.PrefixMemory, keep))
			if err == nil {
				err = s.copyFits(used)
			}
			if err == nil {
				_, err = st.DailyBackup(memory.BackupOptions{Dir: dir, Keep: keep})
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
		// 날마다가 아니라 돌 때마다 한다: 앞의 서버에서 쌓인 기록은 부르기를 기다리지 않고 여기서 다 없어진다
		for more := true; more; {
			var err error
			if more, err = st.PruneToolRecords(); err != nil {
				errs = append(errs, err)
				break
			}
		}
		mine, err := st.ClaimDay(memory.MetaTidyDay, memory.Day(s.accounts.Now()))
		if err != nil || !mine {
			return errors.Join(append(errs, err)...)
		}
		// 오래된 기록을 지우는 정리(보관)는 사람에게 먼저 알린 뒤에만 한다. 서버는 알릴 세션이 없으니 켜지 않는다.
		for _, e := range st.Tidy(memory.TidyOptions{}).Errors {
			errs = append(errs, errors.New("tidy: "+e))
		}
		return errors.Join(errs...)
	})
	// 그사이 계정이 지워졌으면, 열어 둔 DB의 사본이 폴더를 다시 만들었을 수 있다
	return errors.Join(err, s.accounts.dropDeleted(space))
}

func (s *Server) accountCopies() string { return filepath.Join(s.spaces.dir, "backups") }

// Copied is one copy Backup made, or why it could not. User is "" for the accounts.
type Copied struct {
	User  string `json:"user,omitempty"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
	// Skipped says why a copy was not made when that is not a failure: then Path is "".
	Skipped string `json:"skipped,omitempty"`
}

// Backup copies the accounts and every space now, whatever the time of the last copies, and removes no older ones.
// One that fails does not stop the others. A space nobody has used yet has nothing to copy. Without any account the
// accounts are not copied, so that an earlier copy of today stays: their entry is Skipped.
func (s *Server) Backup() ([]Copied, error) {
	one := func(user, path string, err error) Copied {
		if err != nil {
			return Copied{User: user, Error: err.Error()}
		}
		return Copied{User: user, Path: path}
	}
	out := []Copied{{Skipped: i18n.T("server.backup.no_accounts")}}
	if some, err := s.accounts.hasAccounts(); err != nil {
		out[0] = one("", "", err)
	} else if some {
		path, err := s.accounts.backup(s.accountCopies(), 0)
		out[0] = one("", path, err)
	}
	users, err := s.accounts.Users()
	if err != nil {
		return out, err
	}
	for _, u := range users {
		used, err := s.spaces.used(u.Space)
		if err == nil && !used {
			continue
		}
		var r memory.BackupResult
		if err == nil {
			err = s.spaces.maintain(u.Space, func(st *memory.Store) error {
				r, err = st.DailyBackup(memory.BackupOptions{Dir: s.spaces.copies(u.Space), Force: true, Wait: backupWait})
				if err == nil && r.Skipped == memory.SkipBusy {
					err = i18n.Errorf("server.err.backup_busy")
				}
				return err
			})
			err = errors.Join(err, s.accounts.dropDeleted(u.Space)) // keepSpace와 같은 까닭
		}
		out = append(out, one(u.Name, r.Memory, err))
	}
	return out, nil
}

// Copies are the copies of u's memories, newest first.
func (s *Server) Copies(u User) ([]backup.Copy, error) { return backup.List(s.spaces.copies(u.Space)) }

// OpenCopy opens the copy called name, one of Copies(u). The caller closes it.
func (s *Server) OpenCopy(ctx context.Context, u User, name string) (*memory.OpenedCopy, error) {
	list, err := s.Copies(u)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		if c.Name == name || c.Name == name+backup.PackedExt {
			return memory.OpenCopy(ctx, c.Path, s.spaces.copies(u.Space))
		}
	}
	return nil, i18n.Errorf("server.err.backup_name", u.Name)
}

// Restore replaces u's memories with the copy. The server may be running: the space gets a new epoch, so every device
// reads it anew (memory.Position). The memories as they are now are kept as a copy first.
func (s *Server) Restore(ctx context.Context, u User, c *memory.OpenedCopy) (r memory.RestoreResult, err error) {
	err = s.spaces.maintain(u.Space, func(st *memory.Store) error {
		r, err = st.RestoreCopy(ctx, c, s.spaces.copies(u.Space))
		return err
	})
	return r, err
}

func (s *spaces) copies(space string) string {
	return filepath.Join(s.dir, "spaces", space, "backups")
}

// used says whether space has a DB yet: looking after it must not make one.
func (s *spaces) used(space string) (bool, error) {
	file, err := s.file(space)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// hasAccounts says whether server.db has an account, whatever its state.
func (a *Accounts) hasAccounts() (some bool, err error) {
	err = a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM users)`).Scan(&some)
	return some, err
}

// used is how many bytes server.db uses.
func (a *Accounts) used() (int64, error) { return sqlitedb.Used(a.db) }

// backup copies server.db into dir as today's copy, in place of an earlier one of today, and keeps the copies of the
// newest keep days (0: all).
func (a *Accounts) backup(dir string, keep int) (string, error) {
	unlock, ok, err := backup.Lock(dir, backupWait)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", i18n.Errorf("server.err.backup_busy")
	}
	defer unlock()
	file, remove, err := copyAccounts(a.db, dir)
	if err != nil {
		return "", err
	}
	defer remove()
	name := backup.PrefixAccounts + strings.TrimPrefix(backup.DailyName(a.Now()), backup.PrefixMemory)
	dst := filepath.Join(dir, name)
	if err := os.Rename(file, dst); err != nil {
		return "", err
	}
	_, _ = backup.Prune(dir, backup.PrefixAccounts, keep) // 못 지운 것은 다음 날 다시 지운다
	return dst, nil
}
