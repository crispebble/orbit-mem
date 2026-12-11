package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// metaAutoModeMigrated is the database mark that the one-time auto mode migration (요구 A-2) was claimed.
// Its value is autoModeMigratedDone once claimed; a failed migration leaves it empty so the next start
// claims it again.
const (
	metaAutoModeMigrated = "automode.migrated"
	autoModeMigratedDone = "done"
)

// migrateAutoMode turns on the auto mode once for an install that an older version wrote: if the settings
// file at cfgPath holds "autoMode": false, it copies the file to config.json.bak-<YYYYMMDD of now> beside it
// and rewrites the file with autoMode true. It returns that copy's path, or "" when it changed nothing.
//
// Invariants:
//   - The mark metaAutoModeMigrated is claimed first, whatever the file holds, with one conditional
//     statement (memory.Store.ClaimDay): of processes starting together only the one that claims it
//     reads or writes the file, and once the mark is held nothing here touches the file again. A new
//     install (no file, no key, or true) therefore leaves the file as it is and only keeps the mark, so a
//     later `config set autoMode false` stays false.
//   - Only the autoMode value changes. The other keys keep their JSON values as they were, keys this
//     version does not know included; the file is not validated as a whole.
//   - The file is replaced by a rename of a finished temporary file in the same folder, so a reader sees
//     the old file or the new one, never a part. The copy is written before and never overwritten.
//
// Failure paths: if the file cannot be read or parsed, autoMode is not true or false, or the copy or the
// new file cannot be written, the file is left as it was and the mark is released (set empty) so the next
// start tries again; the error says what failed. If the mark cannot be claimed, nothing is touched.
// Limits: a process killed between the claim and the rename keeps the mark and leaves the file false; a
// `config set` landing between this read and the rename is overwritten by this write. Both windows are
// a few file operations long at startup.
//
// Way back: the copy holds the file as it was; restore it, or run `config set autoMode false`.
func migrateAutoMode(s *memory.Store, cfgPath string, now time.Time) (backup string, err error) {
	won, err := s.ClaimDay(metaAutoModeMigrated, autoModeMigratedDone)
	if err != nil || !won {
		return "", err
	}
	defer func() {
		if err != nil {
			backup = ""
			if rerr := s.SetMeta(metaAutoModeMigrated, ""); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	old, err := os.ReadFile(cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil // 파일이 없으면 기본값(켬)이다
	}
	if err != nil {
		return "", err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(old, &keys); err != nil {
		return "", fmt.Errorf("%s: %w", cfgPath, err)
	}
	raw, ok := keys["autoMode"]
	if !ok {
		return "", nil // 키가 없으면 기본값(켬)이다
	}
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return "", fmt.Errorf("%s: autoMode: %w", cfgPath, err)
	}
	if on {
		return "", nil
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(cfgPath); err == nil {
		mode = fi.Mode().Perm()
	}
	if backup, err = writeBackup(cfgPath, old, mode, now); err != nil {
		return "", err
	}
	keys["autoMode"] = json.RawMessage("true")
	b, err := json.MarshalIndent(keys, "", "  ") // config.Save와 같은 꼴: 키 순서, 두 칸 들여쓰기, 끝 줄바꿈
	if err != nil {
		return "", err
	}
	if err := replaceFile(cfgPath, append(b, '\n'), mode); err != nil {
		return "", err
	}
	return backup, nil
}

// writeBackup writes data to <path>.bak-<YYYYMMDD of now>, or to <that>-2, -3 … when the name is taken, and
// returns the name it used. It never overwrites a file.
func writeBackup(path string, data []byte, mode os.FileMode, now time.Time) (string, error) {
	base := path + ".bak-" + now.Format("20060102")
	for n := 1; n < 100; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		if serr := f.Sync(); werr == nil {
			werr = serr
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(name)
			return "", werr
		}
		return name, nil
	}
	return "", fmt.Errorf("%s: %w", base, os.ErrExist)
}

// replaceFile puts data at path through a temporary file in the same folder and a rename, so the file is
// never seen half written. The temporary file is removed when anything fails.
func replaceFile(path string, data []byte, mode os.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// migrateAutoModeOnce runs migrateAutoMode on the settings file of this home for install and the MCP
// server start, the two places a new executable first runs with a writable store (the session-start hook
// opens it read-only and does not call this). It never fails its caller: it writes to w what it changed
// (the copy's path) or why it could not, and when it turned the auto mode on it updates s.Policy, which
// was read from the file before.
func migrateAutoModeOnce(s *memory.Store, w io.Writer) {
	backup, err := migrateAutoMode(s, paths().Config(), time.Now())
	if err != nil {
		fmt.Fprintln(w, i18n.T("cli.automode.migrate_failed", err))
		return
	}
	if backup != "" {
		s.Policy.AutoMode = true
		fmt.Fprintln(w, i18n.T("cli.automode.migrated", backup))
	}
}
