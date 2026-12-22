package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// rescanBridge is the read bridge's part of the daily tidy (명세 · orbit-mem 2판 17절): it reads the Claude auto
// memory files changed in the last 30 days again, so a file that was deleted or has passed 30 days leaves the index
// and a new or changed one joins it. It writes nothing to the host's folder. The number of files the bridge saw new
// or changed is kept for the usage metrics.
func rescanBridge(s *memory.Store, cfg config.Config) (hostbridge.Result, error) {
	known, _ := s.KnownFolders() // 못 읽어도 폴더를 못 맞출 뿐이다: 파일은 scope=all로 찾힌다
	r, err := hostbridge.Rescan(s, hostbridge.Options{Known: append(known, productFolders(cfg.Products)...)})
	if err == nil && r.New+r.Changed > 0 {
		s.RecordMetric(memory.Event{Kind: memory.EventMetricBridge}, map[string]any{"new": r.New, "changed": r.Changed})
	}
	return r, err
}

// productFolders are the folder lines of the product map that name one folder (no glob): the folder of a product
// is known by its path, so its host memory files can be tied to it. A remote key line and a glob name no one folder.
func productFolders(m place.Map) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, p := range m {
		for _, line := range p.Match {
			line = strings.TrimSpace(line)
			if strings.ContainsAny(line, "*?[") {
				continue
			}
			switch {
			case line == "~" || strings.HasPrefix(line, "~/"):
				line = filepath.Join(home, line[1:])
			case !filepath.IsAbs(line):
				continue
			}
			out = append(out, filepath.Clean(line))
		}
	}
	return out
}

// bridgeStale is how long the index may go unsynced before a session start asks for a rescan.
const bridgeStale = 6 * time.Hour

// autoBridge is the session-start hook's part of the read bridge (명세 · orbit-mem 2판 17절): when the last rescan
// attempt is missing or older than bridgeStale it takes the attempt time in one conditional statement and starts `orbit-mem tidy bridge` as its own process and does not wait; the
// hook never reads the host's files itself. It runs whatever autoTidy says: the bridge is not part of the tidy
// setting. Checking costs one meta read; nothing here can fail the hook.
func autoBridge(s *memory.Store) {
	claimed, prev, mine, err := s.BridgeClaimTry(bridgeStale) // 하나만 이긴다: 동시에 시작한 세션이 여럿이어도 프로세스는 하나다
	if err != nil || !claimed {
		return // DB 잠금 같은 실패도 훅을 막지 않는다
	}
	if err := startBackground("tidy", "bridge"); err != nil {
		_ = s.BridgeUnclaimTry(prev, mine) // 못 띄웠으면 다음 세션이 다시 시도한다
	}
}

// tidyBridge is the background run autoBridge starts: it rescans and logs the result to logs/tidy.log. It never fails.
func tidyBridge(a *app, args []string) error {
	if len(args) != 0 {
		return errUsage
	}
	p := paths()
	if _, err := os.Stat(p.DB()); err != nil { // 설치 전: 기억 DB를 만들지 않는다
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		tidyLog(p, "config: "+err.Error())
		return nil
	}
	s, err := openStore()
	if err != nil {
		tidyLog(p, "open: "+err.Error())
		return nil
	}
	defer s.Close()
	logBridge(p, s, cfg)
	return nil
}

// logBridge rescans, marks the attempt and writes one line to logs/tidy.log. A host with no config folder (or no
// projects folder) has nothing to scan: that is no error and logs nothing, and the index it already holds is left as
// it was. Any other failure to read is logged as an error; the attempt time is kept either way, so the session start
// does not launch another scan for six hours.
func logBridge(p config.Paths, s *memory.Store, cfg config.Config) {
	b, err := rescanBridge(s, cfg)
	_ = s.BridgeMarkTried()
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		tidyLog(p, "bridge: "+err.Error())
	default:
		tidyLog(p, fmt.Sprintf("bridge new %d changed %d removed %d indexed %d rejected %d capped %d", b.New, b.Changed, b.Removed, b.Indexed, b.Rejected, b.Capped))
	}
}
