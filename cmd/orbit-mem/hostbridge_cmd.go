package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// rescanBridge is the read bridge's part of the daily tidy (명세 · orbit-mem 2판 17절): it reads the Claude auto
// memory files changed in the last 30 days again, so a file that was deleted or has passed 30 days leaves the index
// and a new or changed one joins it. It writes nothing to the host's folder. The result carries the number of files
// the bridge saw new or changed, which the usage metrics count later (this change records no event).
func rescanBridge(s *memory.Store, cfg config.Config) (hostbridge.Result, error) {
	known, _ := s.KnownFolders() // 못 읽어도 폴더를 못 맞출 뿐이다: 파일은 scope=all로 찾힌다
	return hostbridge.Rescan(s, hostbridge.Options{Known: append(known, productFolders(cfg.Products)...)})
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
