package main

import (
	"bufio"
	"context"
	"io"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
)

// isTerminal says whether v is a terminal: a character device that is not the
// null device. It keeps to the standard library; a serial port or another
// character device would still count.
func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}

// outputIsTerminal decides the thin commands' output: tables and text for a
// person on a terminal, JSON for a pipe or a file. Tests replace it.
var outputIsTerminal = func(w io.Writer) bool { return isTerminal(w) }

// wantJSON says whether a thin command prints JSON: --json, or stdout is not a terminal.
func (a *app) wantJSON(asJSON bool) bool { return asJSON || !outputIsTerminal(a.stdout) }

// exposedAddress says whether what is sent to address can be read on the way. Tests replace it: their servers are on
// this computer.
var exposedAddress = func(address string) bool {
	u, err := url.Parse(address)
	return err == nil && cloudapi.NewOrigin(u.Scheme, u.Host).Exposed()
}

// atTerminal says whether a person can be asked here: stdin is a terminal and no AI agent runs the command.
func (a *app) atTerminal() bool { return stdinIsTerminal(a.stdin) && !agentShell() }

// typedQuiet is how long drop waits for one more line: what was typed earlier is there at once.
const typedQuiet = 50 * time.Millisecond

// typed are the lines typed for one command. A command reads its input through one typed only: a second reader would
// lose what the first has read ahead. Nothing is read before all, next or drop. After close no line is given; a read that
// waits for the person cannot be stopped and ends with the program.
type typed struct {
	in    io.Reader
	start sync.Once
	lines chan string
	done  chan struct{}
}

func newTyped(in io.Reader) *typed {
	return &typed{in: in, lines: make(chan string), done: make(chan struct{})}
}

// all gives every line with its end, and is closed when the input ends.
func (k *typed) all() <-chan string {
	k.start.Do(func() { go k.read() })
	return k.lines
}

func (k *typed) read() {
	defer close(k.lines)
	r := bufio.NewReader(k.in)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			select {
			case k.lines <- line:
			case <-k.done:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// next waits for a line; false when the input ended or ctx did.
func (k *typed) next(ctx context.Context) (string, bool) {
	select {
	case line, ok := <-k.all():
		return line, ok
	case <-ctx.Done():
		return "", false
	}
}

// drop discards what was typed before a question is put, so that none of it answers it: what the terminal still holds,
// a line without its Enter too, and the lines already read.
func (k *typed) drop() {
	if f, ok := k.in.(*os.File); ok {
		flushInput(f)
	}
	for {
		select {
		case _, ok := <-k.all():
			if !ok {
				return
			}
		case <-time.After(typedQuiet):
			return
		}
	}
}

func (k *typed) close() { close(k.done) }

// grouped is n, which is not negative, with a comma every three digits.
func grouped(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
