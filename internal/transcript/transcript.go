// Package transcript knows the hosts' own files. It finds the hosts' data directories and the memory
// files the hosts keep themselves (Claude Code's automatic memory, Codex's memories), for the
// host-memory check. It reads Claude Code's conversation records (JSONL): Reader takes from them
// what the person said, for the user's-words check of a quote (a host.UtteranceSource), and for a
// learning run gives the digest of a window of a session (memory.LearnWindow) and says whether the person
// said a quote in it. The record's format is known here only; the memory package gets cursors and words,
// never the format.
package transcript

import (
	"os"
	"path/filepath"
	"sort"
)

// Roots are the hosts' data directories (~/.claude and ~/.codex).
type Roots struct{ Claude, Codex string }

// DefaultRoots uses CLAUDE_CONFIG_DIR and CODEX_HOME when set.
func DefaultRoots() Roots {
	home, _ := os.UserHomeDir()
	r := Roots{Claude: filepath.Join(home, ".claude"), Codex: filepath.Join(home, ".codex")}
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		r.Claude = v
	}
	if v := os.Getenv("CODEX_HOME"); v != "" {
		r.Codex = v
	}
	return r
}

// HostMemoryFiles lists the hosts' own memory files: Claude's automatic memory
// (projects/*/memory/*.md) and Codex's memories (memories/*.md).
func HostMemoryFiles(r Roots) []string {
	var files []string
	if r.Claude != "" {
		m, _ := filepath.Glob(filepath.Join(r.Claude, "projects", "*", "memory", "*.md"))
		files = append(files, m...)
	}
	if r.Codex != "" {
		m, _ := filepath.Glob(filepath.Join(r.Codex, "memories", "*.md"))
		files = append(files, m...)
	}
	sort.Strings(files)
	return files
}
