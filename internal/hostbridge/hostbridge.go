// Package hostbridge is the read bridge to the other memory orbit-mem lives beside (명세 · orbit-mem 2판 17절,
// 계획 T8): it reads Claude Code's auto memory files (<config>/projects/*/memory/*.md) so that memory_find can show
// them next to orbit-mem's own memories.
//
// The bridge only reads. It never writes, moves or deletes a host file, and it keeps what it saw in the memory
// package's own index table (memory.Store.BridgeSync), not in memory rows: the files are not counted, exported,
// migrated or injected. Only the entry check's survivors are indexed (secrets, injection and threat phrases,
// invisible characters), and a file is checked again when memory_get reads it.
//
// The package reaches the store through the memory package's bridge functions and never through Store.DB() (계획 P-10),
// so a later storage port moves one set of functions.
package hostbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// Window is how recent a file must be to be read: changed within the last 30 days.
const Window = 30 * 24 * time.Hour

// maxFileBytes is the largest file the bridge reads; a bigger file is kept out of the index as refused (RejectSize).
const maxFileBytes = 256 << 10

// RejectSize is the reason a file too big to read is kept out of the index.
const RejectSize = "size"

// summaryRunes is how much of a file's description or first line the index keeps as its summary.
const summaryRunes = 300

// Index is the part of the memory store the bridge uses; *memory.Store is one.
type Index interface {
	BridgeSync(entries []memory.BridgeEntry, capped []string) (memory.BridgeSyncResult, error)
	BridgeGet(id string) (memory.BridgeFile, error)
}

// Options are what a scan and a read need besides the index. ConfigDir is Claude Code's settings folder (empty:
// ConfigDir()). Known are the folders orbit-mem knows (a product's or repository's folder), matched to a file's
// project folder by EncodeDir. Now is the clock (zero: the real one).
type Options struct {
	ConfigDir string
	Known     []string
	Now       time.Time
}

func (o Options) dir() string {
	if o.ConfigDir != "" {
		return o.ConfigDir
	}
	return ConfigDir()
}

func (o Options) now() time.Time {
	if o.Now.IsZero() {
		return time.Now()
	}
	return o.Now
}

// ConfigDir is Claude Code's settings folder: $CLAUDE_CONFIG_DIR, else ~/.claude.
func ConfigDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// EncodeDir is the name Claude Code gives the folder of a project's data: every character that is not an ASCII
// letter or digit becomes "-" (a character outside the basic plane, two UTF-16 units in Claude Code, becomes two).
func EncodeDir(path string) string {
	var b strings.Builder
	for _, r := range path {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// MaxFiles is the most files the index holds: the most recently changed ones. The ones over it are counted in
// Result.Capped and shown by doctor.
const MaxFiles = 500

// futureSlack is how far ahead of now a file's modified time may be before the file is skipped (clock skew).
const futureSlack = time.Hour

// Result is what a rescan did, for the daily tidy's log and for the later count of new and changed files.
type Result struct {
	New      int // files the bridge saw for the first time
	Changed  int // indexed files whose content changed since the last rescan
	Removed  int // files taken out of the index (deleted, or past the window)
	Indexed  int // files in the index now
	Rejected int // files the entry check refused, kept out of the index
	Capped   int // recent files left out because the index holds MaxFiles
}

// candidate is a file the scan may read.
type candidate struct {
	path  string
	mtime time.Time
}

// isDir says whether path is a directory itself, not a link to one.
func isDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

// inWindow says whether a file modified at t is read at now: within the window and not in the future.
func inWindow(t, now time.Time) bool {
	return now.Sub(t) <= Window && t.Sub(now) <= futureSlack
}

// Alive says whether the host memory file at path can still be read: a regular file (not a link) directly in a
// memory folder of a project folder (neither a link), changed within the window and not in the future.
func Alive(path string, now time.Time) bool {
	mem := filepath.Dir(path)
	proj := filepath.Dir(mem)
	if filepath.Ext(path) != ".md" || filepath.Base(mem) != "memory" || filepath.Base(filepath.Dir(proj)) != "projects" || !isDir(mem) || !isDir(proj) {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular() && inWindow(fi.ModTime(), now)
}

// Rescan reads the host memory files changed within the window and makes the index hold exactly them (the MaxFiles
// most recent). A file the entry check refuses is kept out of the index and listed for doctor. A file that cannot
// be read is skipped, and so is a file dated in the future. The config folder is resolved once (a link to it is
// followed); below it only real directories are walked. When the projects folder cannot be read at all the index is
// left as it is and an error comes back, so a missing folder is not mistaken for no files.
func Rescan(idx Index, o Options) (Result, error) {
	now := o.now()
	known := knownByName(o.Known)
	base, err := filepath.EvalSymlinks(o.dir())
	if err != nil {
		return Result{}, err
	}
	projects := filepath.Join(base, "projects")
	if !isDir(projects) {
		return Result{}, fs.ErrNotExist
	}
	pdirs, err := os.ReadDir(projects)
	if err != nil {
		return Result{}, err
	}
	var cands []candidate
	for _, pd := range pdirs {
		mem := filepath.Join(projects, pd.Name(), "memory")
		if !pd.IsDir() || !isDir(mem) {
			continue
		}
		files, err := os.ReadDir(mem)
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || filepath.Ext(f.Name()) != ".md" {
				continue
			}
			fi, err := f.Info()
			if err != nil || !inWindow(fi.ModTime(), now) {
				continue
			}
			cands = append(cands, candidate{filepath.Join(mem, f.Name()), fi.ModTime()})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].mtime.Equal(cands[j].mtime) {
			return cands[i].mtime.After(cands[j].mtime)
		}
		return cands[i].path < cands[j].path
	})
	var cappedPaths []string
	if len(cands) > MaxFiles {
		for _, c := range cands[MaxFiles:] {
			cappedPaths = append(cappedPaths, c.path)
		}
		cands = cands[:MaxFiles]
	}
	var entries []memory.BridgeEntry
	for _, c := range cands {
		p := c.path
		e := memory.BridgeEntry{Path: p, MTime: c.mtime.UnixMilli(), Dir: known[filepath.Base(filepath.Dir(filepath.Dir(p)))]}
		f, err := readFile(p)
		switch {
		case errors.Is(err, errTooBig):
			e.Rejected, e.Hash = RejectSize, "size"
		case err != nil:
			continue
		default:
			e.Title, e.Summary, e.Text, e.Hash = f.Title, f.summary(), f.Title+"\n"+f.Description+"\n"+f.Body, f.hash
			e.Rejected = screen(f)
		}
		entries = append(entries, e)
	}
	r, err := idx.BridgeSync(entries, cappedPaths)
	return Result{New: r.New, Changed: r.Changed, Removed: r.Removed, Indexed: r.Indexed, Rejected: r.Rejected, Capped: len(cappedPaths)}, err
}

// knownByName maps the encoded name of each known folder to the folder. The folder is kept as a real path (a session
// folder is one, so the place of a find compares real paths), and its name is made from the path as given and from
// the real path, as Claude Code may have named its data folder from either. A name two different folders share
// (/a-b and /a/b both encode to -a-b) maps to "": the file's folder cannot be told, so it is found with scope=all only.
func knownByName(known []string) map[string]string {
	out := map[string]string{}
	for _, d := range known {
		d = filepath.Clean(d)
		if !filepath.IsAbs(d) {
			continue
		}
		real := d
		if r, err := filepath.EvalSymlinks(d); err == nil {
			real = r
		}
		for _, n := range []string{EncodeDir(d), EncodeDir(real)} {
			if prev, ok := out[n]; ok && prev != real {
				out[n] = ""
				continue
			}
			if _, ok := out[n]; !ok {
				out[n] = real
			}
		}
	}
	return out
}

// File is a host memory file as memory_get gives it.
type File struct {
	ID    string
	Path  string
	Dir   string
	Title string
	Body  string
	MTime time.Time
}

// ErrGone says the file is no longer there to read: deleted, past the window, or refused by the entry check now.
var ErrGone = i18n.Err("hostbridge.err.gone")

// Read gives the body of the host memory file with this id. It reads the file itself, not a copy, so the answer is
// what the host wrote last; the file is checked again, and a deleted file, one past the window or one the entry check
// refuses now is not given (ErrGone).
func Read(idx Index, id string, o Options) (File, error) {
	bf, err := idx.BridgeGet(id)
	if err != nil {
		return File{}, err
	}
	if !Alive(bf.Path, o.now()) {
		return File{}, ErrGone
	}
	fi, err := os.Lstat(bf.Path)
	if err != nil {
		return File{}, ErrGone
	}
	f, err := readFile(bf.Path)
	if err != nil || screen(f) != "" {
		return File{}, ErrGone
	}
	return File{ID: bf.ID, Path: bf.Path, Dir: bf.Dir, Title: f.Title, Body: f.Body, MTime: fi.ModTime()}, nil
}

var (
	errTooBig     = errors.New("file too big")
	errNotRegular = errors.New("not a regular file")
)

type parsed struct {
	Title, Description, Body, hash string
}

// summary is the description when the file has one, else its first non-empty body line, in one line.
func (p parsed) summary() string {
	s := p.Description
	if s == "" {
		for _, l := range strings.Split(p.Body, "\n") {
			if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#")); l != "" {
				s = l
				break
			}
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > summaryRunes {
		s = string([]rune(s)[:summaryRunes-1]) + "…"
	}
	return s
}

// readFile reads and parses a host memory file: its front matter (name, description) and body. The title is the
// front matter's name, else the first "# " heading, else the file name.
func readFile(path string) (parsed, error) {
	// 이름을 확인한 뒤 파일이 링크나 FIFO로 바뀌어도 따르거나 멈추지 않는다: 링크를 따르지 않고 열고(openNoFollow),
	// 연 파일이 앞서 본 일반 파일 그대로인지 본다.
	seen, err := os.Lstat(path)
	if err != nil || !seen.Mode().IsRegular() {
		return parsed{}, errNotRegular
	}
	fh, err := openNoFollow(path)
	if err != nil {
		return parsed{}, err
	}
	defer fh.Close()
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() || !os.SameFile(seen, st) {
		return parsed{}, errNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(fh, maxFileBytes+1))
	if err != nil {
		return parsed{}, err
	}
	if len(b) > maxFileBytes {
		return parsed{}, errTooBig
	}
	sum := sha256.Sum256(b)
	p := parsed{hash: hex.EncodeToString(sum[:8])}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	name := ""
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if end := strings.Index(rest, "\n---"); end >= 0 {
			for _, l := range strings.Split(rest[:end], "\n") {
				k, v, ok := strings.Cut(l, ":")
				if !ok {
					continue
				}
				switch strings.TrimSpace(k) {
				case "name":
					name = unquote(v)
				case "description":
					p.Description = unquote(v)
				}
			}
			text = strings.TrimPrefix(rest[end+len("\n---"):], "\n")
		}
	}
	p.Body = strings.TrimSpace(text)
	p.Title = name
	if p.Title == "" {
		for _, l := range strings.Split(p.Body, "\n") {
			if t, ok := strings.CutPrefix(strings.TrimSpace(l), "# "); ok {
				p.Title = strings.TrimSpace(t)
				break
			}
		}
	}
	if p.Title == "" {
		p.Title = strings.TrimSuffix(filepath.Base(path), ".md")
	}
	return p, nil
}

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		v = v[1 : len(v)-1]
	}
	return v
}

// screen is the entry check of a host memory file: the reason (a memory.Reject* value) when it holds a secret, a
// phrase aimed at the model, a threat pattern or an invisible character, else "". The front matter and the body
// are both checked.
func screen(p parsed) string {
	err := memory.ScreenEntry([]string{p.Title, p.Description, p.Body}, nil)
	var rej *memory.RejectError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &rej):
		return rej.Reason
	}
	return "error"
}
