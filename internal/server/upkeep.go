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
)

// 돌보기: 공간마다 하루 한 번 사본과 정리. 클라우드 공간의 정리는 서버만 한다: 기기의 것은 읽기용 사본이다.
//
//	<data>/backups/server-YYYYMMDD.sqlite                         계정 DB
//	<data>/spaces/<공간>/backups/memory-YYYYMMDD.sqlite.gz        기억(로컬 제품의 하루 사본과 같은 꼴)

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
	if keep > 0 && backup.DueOf(s.accountCopies(), backup.PrefixAccounts, s.accounts.Now()) {
		if _, err := s.accounts.backup(s.accountCopies(), keep); err != nil {
			s.log.Printf("upkeep accounts backup: %v", err)
		}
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

// keepSpace copies one space when a day has passed, and then tidies it once a day: the copy is of before the tidy.
func (s *Server) keepSpace(space string, keep int) error {
	id := Identity{Space: space}
	if used, err := s.spaces.used(id); err != nil || !used {
		return err
	}
	return s.spaces.with(id, func(st *memory.Store) error {
		var errs []error
		if keep > 0 {
			if _, err := st.DailyBackup(memory.BackupOptions{Dir: s.spaces.copies(space), Keep: keep}); err != nil {
				errs = append(errs, err)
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
}

func (s *Server) accountCopies() string { return filepath.Join(s.spaces.dir, "backups") }

// Copied is one copy Backup made, or why it could not. User is "" for the accounts.
type Copied struct {
	User  string `json:"user,omitempty"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

// Backup copies the accounts and every space now, whatever the time of the last copies, and removes no older ones.
// One that fails does not stop the others. A space nobody has used yet has nothing to copy.
func (s *Server) Backup() ([]Copied, error) {
	one := func(user, path string, err error) Copied {
		if err != nil {
			return Copied{User: user, Error: err.Error()}
		}
		return Copied{User: user, Path: path}
	}
	path, err := s.accounts.backup(s.accountCopies(), 0)
	out := []Copied{one("", path, err)}
	users, err := s.accounts.Users()
	if err != nil {
		return out, err
	}
	for _, u := range users {
		id := Identity{Space: u.Space}
		used, err := s.spaces.used(id)
		if err == nil && !used {
			continue
		}
		var r memory.BackupResult
		if err == nil {
			err = s.spaces.with(id, func(st *memory.Store) error {
				r, err = st.DailyBackup(memory.BackupOptions{Dir: s.spaces.copies(u.Space), Force: true, Wait: backupWait})
				if err == nil && r.Skipped == memory.SkipBusy {
					err = i18n.Errorf("server.err.backup_busy")
				}
				return err
			})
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
	err = s.spaces.with(Identity{Space: u.Space}, func(st *memory.Store) error {
		r, err = st.RestoreCopy(ctx, c, s.spaces.copies(u.Space))
		return err
	})
	return r, err
}

func (s *spaces) copies(space string) string {
	return filepath.Join(s.dir, "spaces", space, "backups")
}

// used says whether id's space has a DB yet: looking after it must not make one.
func (s *spaces) used(id Identity) (bool, error) {
	file, err := s.file(id)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// backup copies server.db into dir as today's copy, in place of an earlier one of today, and keeps the copies of the
// newest keep days (0: all).
func (a *Accounts) backup(dir string, keep int) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	unlock, ok, err := backup.Lock(dir, backupWait)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", i18n.Errorf("server.err.backup_busy")
	}
	defer unlock()
	// 기기 토큰의 해시가 들어 있다: 처음부터 이 사용자만 읽는 폴더에 만든다.
	tmp, err := os.MkdirTemp(dir, ".server-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "server.db")
	if _, err := a.db.Exec(`VACUUM INTO ?`, file); err != nil {
		return "", err
	}
	if err := os.Chmod(file, 0o600); err != nil {
		return "", err
	}
	name := backup.PrefixAccounts + strings.TrimPrefix(backup.DailyName(a.Now()), backup.PrefixMemory)
	dst := filepath.Join(dir, name)
	if err := os.Rename(file, dst); err != nil {
		return "", err
	}
	_, _ = backup.Prune(dir, backup.PrefixAccounts, keep) // 못 지운 것은 다음 날 다시 지운다
	return dst, nil
}
