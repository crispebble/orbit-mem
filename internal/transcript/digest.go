package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 배우는 정리가 읽는 한 세션의 요지. 기록을 앞에서 뒤로 한 줄씩 흘려 읽는다: 기록은 수백 MB까지 자라고 사람의 말은 어디에나 있어서,
// 끝의 얼마만 읽으면 앞의 말을 잃는다. 메모리에는 고른 글만 남긴다(줄 하나와 사람의 말, 그 앞의 답, 마지막 답, 마지막 도구 호출들).
//
// 지킬 것.
//   - 창(memory.LearnWindow) 안에서 사람이 한 말은 모두 실리거나, 실리지 않은 첫 말 앞에서 Through가 멈춘다. 그래서 다음 창을
//     Through부터 열면 빠지는 말도 두 번 나오는 말도 없다. 시각이 같은 말은 그 경계에서 나누지 않는다.
//   - 같은 창은 같은 요지를 준다. 기록은 덧붙기만 하므로 Until 뒤에 이어진 줄은 요지를 바꾸지 않는다. 그 창에 다 싣지 못했을
//     때도 같다: 준 데까지(Through)를 끝으로 하는 창의 요지를 그대로 준다.
//   - 읽다가 실패하면 오류다. 반쯤 읽은 것을 다 읽은 것처럼 답하지 않는다.

// How much of one text a digest keeps, in runes; a cut one shows "…" where it was cut.
const (
	maxUserRunes      = 500 // 사람의 말 한 마디(앞)
	maxAssistantRunes = 200 // 사람의 말 바로 앞의 답(끝)
	maxFinalRunes     = 600 // 창의 마지막 답(앞)
	maxToolRunes      = 160 // 도구 호출 요지 하나(앞)
	maxToolsRunes     = 400 // 도구 호출 요지 모두(끝에서부터)
)

const (
	// keptTools is how many of the last tool calls a scan holds to make their gists from at its end: more than
	// maxToolsRunes has room for.
	keptTools = 64
	// maxLineBytes is the longest line a scan holds; a longer one is passed over. A request to the model is far
	// smaller, so no person's words are in one.
	maxLineBytes = 64 << 20
	// untimedMs is the time (Unix ms) of a line before which the record has no readable time at all: the earliest
	// one, so such lines are read with the first window and never again.
	untimedMs = 1
)

// toolKeys are the input fields that say what a tool call does, in the order they are looked for.
var toolKeys = []string{"command", "file_path", "path", "pattern", "url", "query", "skill", "description", "prompt"}

// Digest reads the transcript of session (host "" for any host) for a learning run and gives what w asks for. It
// finds the file through the cursor table only (memory.Store.TranscriptPath) and reads it from its start whatever
// the cursor says, so it does not depend on what a hook has read. It writes nothing.
//
// The turns are in the record's order: every word the person said (memory.LearnTurnUser), the end of the assistant's
// last answer before each (it may be from before the window), the start of the window's final answer, and the gists of
// its last tool calls. Secrets are masked (memory.MaskSecrets). Past w.MaxRunes the tool gists go first, then the
// assistant's texts from the oldest, and when the person's words alone are too long the oldest that fit are given.
//
// A session whose path is not known, or whose file is missing, not a regular file (it is not opened) or no record,
// gives a digest that is not Readable and no error. An error is the DB's, or a file that could not be opened or read to
// its end.
func (r Reader) Digest(s *memory.Store, host, session string, w memory.LearnWindow) (memory.LearnDigest, error) {
	f, size, err := openRecord(s, host, session)
	if err != nil || f == nil {
		return memory.LearnDigest{}, err
	}
	defer f.Close()
	d := memory.LearnDigest{Through: w.Until}
	sc, err := scanWindow(f, size, session, w.After, w.Until)
	if err != nil {
		return memory.LearnDigest{}, err
	}
	if cut := sc.cutAt(w.MaxRunes); cut > 0 {
		// 실을 수 있는 데까지를 끝으로 하는 창으로 다시 읽는다: 나중에 그 창을 다시 청해도 글자까지 같은 요지다.
		d.Through, d.Left = cut, true
		if sc, err = scanWindow(f, size, session, w.After, cut); err != nil {
			return memory.LearnDigest{}, err
		}
	}
	d.Turns, d.Rest, d.Readable, d.Spoke = sc.turns(w.MaxRunes), sc.later, sc.readable, sc.spoke
	return d, nil
}

// Said says whether the person said quote (white space folded) in the session's record, whenever that was: in one
// of their words whole, or as a digest shows it (secrets masked, cut with "…"). It reads the record to its end, so
// it does not depend on any window or on what fit in a digest. A session with no readable record holds nothing.
func (r Reader) Said(s *memory.Store, host, session, quote string) (bool, error) {
	quote = strings.Join(strings.Fields(quote), " ")
	if quote == "" {
		return false, nil
	}
	f, size, err := openRecord(s, host, session)
	if err != nil || f == nil {
		return false, err
	}
	defer f.Close()
	found := false
	h, asks := heard{}, map[string]bool{}
	err = eachLine(f, 0, size, func(l []byte, _, _ int64) error {
		var e entry
		if !mayKeep(l) || json.Unmarshal(l, &e) != nil {
			return nil
		}
		h.said = h.said[:0]
		h.take(&e, session, asks, time.Time{})
		for _, sd := range h.said {
			if text := folded(sd.Text); strings.Contains(text, quote) || strings.Contains(clip(text, maxUserRunes), quote) {
				found = true
				return errStop
			}
		}
		return nil
	})
	return found, err
}

// SpokeAt is when the person or the assistant last said something in the session's record up to until (Unix ms; 0 for no end),
// and 0 when that cannot be told: there is no such record or no such line, or the last one has no time. It goes by the times in the
// lines, never the file's: lines that hold no words are written long after a talk, as when it is opened again.
func (r Reader) SpokeAt(s *memory.Store, host, session string, until int64) (int64, error) {
	f, size, err := openRecord(s, host, session)
	if err != nil || f == nil {
		return 0, err
	}
	defer f.Close()
	last, past := int64(0), false // past: 바로 앞의 말이 until 뒤다. 때가 없는 말은 앞의 말에 이어진 것으로 본다
	h, asks := heard{}, map[string]bool{}
	err = eachLine(f, 0, size, func(l []byte, _, _ int64) error {
		var e entry
		if !mayKeep(l) && !bytes.Contains(l, assistantClue) || json.Unmarshal(l, &e) != nil {
			return nil
		}
		h.said = h.said[:0]
		h.take(&e, session, asks, time.Time{})
		if len(h.said) == 0 && (e.Type != "assistant" || e.IsSidechain) {
			return nil
		}
		at := stampOf(&e)
		if at > 0 {
			past = until > 0 && at > until
		}
		if !past {
			last = at
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return last, nil
}

// ChangedAt is when the session's record was last written (the file's time, Unix ms), and 0 when there is no such
// record (an empty file holds none) or its time cannot be read. It opens nothing: it says cheaply that a session may
// hold words no request count shows, such as the answers of a question card.
func (r Reader) ChangedAt(s *memory.Store, host, session string) (int64, error) {
	path, err := s.TranscriptPath(host, session)
	if err != nil || path == "" {
		return 0, err
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return 0, nil
	}
	return st.ModTime().UnixMilli(), nil
}

// openRecord opens the record of session and gives its size now; a nil file when there is none to read. A record that is
// there and could not be opened is an error, so a learning run does not count its words as read.
func openRecord(s *memory.Store, host, session string) (*os.File, int64, error) {
	path, err := s.TranscriptPath(host, session)
	if err != nil || path == "" {
		return nil, 0, err
	}
	f, st, err := openFile(path)
	if err != nil || f == nil {
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// piece is one text a scan kept, at its place in the record (seq).
type piece struct {
	seq    int
	at     int64 // Unix ms
	text   string
	person bool // 사람의 말(비밀값을 가리고 자른 글). 아니면 답의 글 그대로다
	before bool // 답: 사람의 말 바로 앞이다
	final  bool // 답: 창의 마지막 답이다
}

// scan is what one pass over a record found for a window.
type scan struct {
	readable, spoke bool
	later           int // 창의 끝 뒤에 사람이 보낸 요청의 수(카드 답은 요청으로 세지 않으므로 뺀다)
	pieces          []*piece
	tools           []toolCall // 창 안의 마지막 도구 호출들(많아야 keptTools)
}

type toolCall struct {
	seq   int
	name  string
	input json.RawMessage
}

// scanWindow reads the record's whole lines in [0, size) and keeps what a digest of (after, until] needs.
func scanWindow(f io.ReaderAt, size int64, session string, after, until int64) (*scan, error) {
	sc := &scan{}
	h, asks := heard{}, map[string]bool{}
	ck := clock{f: f}
	seq := 0
	var last, final *piece // 지금까지의 마지막 답, 창 안의 마지막 답
	inside := func(at int64) bool { return at > after && (until == 0 || at <= until) }
	err := eachLine(f, 0, size, func(l []byte, start, end int64) error {
		if l[0] == '{' {
			sc.readable = true
		}
		// 도구 결과가 기록의 대부분이다: 고를 것이 없는 줄은 풀지 않는다(mayKeep).
		if !mayKeep(l) && !bytes.Contains(l, assistantClue) {
			return nil
		}
		var e entry
		if json.Unmarshal(l, &e) != nil {
			return nil
		}
		at, err := ck.at(&e, start, end)
		if err != nil {
			return err
		}
		h.said = h.said[:0]
		h.take(&e, session, asks, time.Time{})
		for _, sd := range h.said {
			sc.spoke = true
			if until != 0 && at > until && (sd.Kind == KindTyped || sd.Kind == KindQueued) {
				sc.later++
			}
			if !inside(at) {
				continue
			}
			if last != nil && !last.before {
				last.before = true
				sc.pieces = append(sc.pieces, last)
			}
			seq++
			sc.pieces = append(sc.pieces, &piece{seq: seq, at: at, person: true, text: clip(folded(sd.Text), maxUserRunes)})
		}
		if e.Type != "assistant" || e.IsSidechain {
			return nil
		}
		for _, b := range blocks(e.Message) {
			switch {
			case b.Type == "text" && strings.TrimSpace(b.Text) != "":
				seq++
				last = &piece{seq: seq, at: at, text: b.Text}
				if inside(at) {
					final = last
				}
			case b.Type == "tool_use" && inside(at):
				seq++
				if sc.tools = append(sc.tools, toolCall{seq, b.Name, b.Input}); len(sc.tools) > keptTools {
					sc.tools = slices.Delete(sc.tools, 0, 1)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if final != nil {
		final.final = true
		if !final.before {
			sc.pieces = append(sc.pieces, final)
		}
	}
	slices.SortStableFunc(sc.pieces, func(a, b *piece) int { return a.seq - b.seq })
	return sc, nil
}

// cutAt is where the person's words must stop so that they alone fit in limit characters (the JSON of the turns):
// the time of the last word given. It is 0 when they all fit, or when one time holds them all. Words of one time stay
// together; when those of the earliest time are too long by themselves they are still all given (turns shortens them),
// so a run always moves on.
func (sc *scan) cutAt(limit int) int64 {
	var words []*piece
	for _, p := range sc.pieces {
		if p.person {
			words = append(words, p)
		}
	}
	slices.SortStableFunc(words, func(a, b *piece) int { return int(min(max(a.at-b.at, -1), 1)) })
	total, given := emptyListRunes, int64(0)
	for i := 0; i < len(words) && limit > 0; {
		j := i
		for ; j < len(words) && words[j].at == words[i].at; j++ {
			total += turnRunes(memory.LearnTurnUser + words[j].text)
		}
		if total > limit {
			if given == 0 && j < len(words) {
				given = words[i].at
			}
			return given
		}
		given, i = words[i].at, j
	}
	return 0
}

// turn is one line of a digest being put together.
type turn struct {
	seq    int
	person bool
	text   string
}

// turns are the digest's lines in the record's order, at most limit characters of JSON (0: no limit).
func (sc *scan) turns(limit int) []string {
	var tools, answers, words []turn
	for _, p := range sc.pieces {
		if p.person {
			words = append(words, turn{p.seq, true, memory.LearnTurnUser + p.text})
		} else if text := answerText(p); text != "" {
			answers = append(answers, turn{p.seq, false, memory.LearnTurnAssistant + text})
		}
	}
	left := maxToolsRunes
	for _, c := range slices.Backward(sc.tools) {
		gist := clip(folded(c.name+": "+toolGist(c.input)), maxToolRunes)
		if left -= utf8.RuneCountInString(gist); left < 0 {
			break
		}
		tools = slices.Insert(tools, 0, turn{c.seq, false, memory.LearnTurnTool + gist})
	}
	size := func() int {
		n := emptyListRunes
		for _, part := range [][]turn{tools, answers, words} {
			for _, t := range part {
				n += turnRunes(t.text)
			}
		}
		return n
	}
	for limit > 0 && size() > limit && len(tools) > 0 {
		tools = tools[1:]
	}
	for limit > 0 && size() > limit && len(answers) > 0 {
		answers = answers[1:]
	}
	for most := maxUserRunes; limit > 0 && size() > limit && most > 1; { // 한 시각의 말이 혼자서 넘친다: 모두 싣되 줄인다
		most /= 2
		for i := range words {
			words[i].text = clip(words[i].text, utf8.RuneCountInString(memory.LearnTurnUser)+most)
		}
	}
	for limit > 0 && size() > limit && len(words) > 0 {
		words = words[:len(words)-1]
	}
	all := slices.Concat(tools, answers, words)
	slices.SortStableFunc(all, func(a, b turn) int { return a.seq - b.seq })
	out := make([]string, 0, len(all))
	for _, t := range all {
		out = append(out, t.text)
	}
	return out
}

// answerText is what a digest keeps of an assistant's text: its end when a person's word follows it, its start when
// it is the window's final answer, and both around "…" when it is both.
func answerText(p *piece) string {
	text := folded(p.text)
	r := []rune(text)
	switch {
	case p.before && p.final && len(r) > maxFinalRunes+maxAssistantRunes:
		return string(r[:maxFinalRunes]) + "…" + string(r[len(r)-maxAssistantRunes:])
	case p.before && !p.final && len(r) > maxAssistantRunes:
		return "…" + string(r[len(r)-maxAssistantRunes:])
	case p.final && !p.before:
		return clip(text, maxFinalRunes)
	}
	return text
}

// emptyListRunes is the characters of a JSON list's brackets, less the comma its last item has not.
const emptyListRunes = 1

// turnRunes is the characters text takes in a JSON list of strings: its JSON and a comma.
func turnRunes(text string) int {
	b, _ := json.Marshal(text)
	return utf8.RuneCount(b) + 1
}

// folded is text with its secrets masked and its white space folded.
func folded(text string) string {
	return strings.Join(strings.Fields(memory.MaskSecrets(text)), " ")
}

// clip is the first n runes of text, with "…" when it was longer.
func clip(text string, n int) string {
	if r := []rune(text); len(r) > n {
		return string(r[:n]) + "…"
	}
	return text
}

// assistantClue is what a line of the assistant has in its JSON; the same word inside a text has its quotes escaped.
var assistantClue = []byte(`"assistant"`)

// clock gives the lines of a record their times.
type clock struct {
	f    io.ReaderAt
	last int64 // 마지막으로 읽은 시각(Unix ms), 없으면 0
	from int64 // 그 시각을 가진 줄의 끝: 여기부터의 줄은 아직 시각을 보지 않았다
}

// at is the time of the line e at [start, end) in the record. A line without a readable time takes the time of the
// line before it. The scan passes most lines undecoded, so that line is looked for only when it is needed.
func (c *clock) at(e *entry, start, end int64) (int64, error) {
	defer func() { c.from = end }()
	if t := stampOf(e); t > 0 {
		c.last = t
		return t, nil
	}
	err := eachLine(c.f, c.from, start, func(l []byte, _, _ int64) error {
		var before entry
		_ = json.Unmarshal(l, &before)
		if t := stampOf(&before); t > 0 {
			c.last = t
		}
		return nil
	})
	return max(c.last, untimedMs), err
}

// stampOf is when a line was written (Unix ms), 0 when it does not say. A message sent while a turn was running also
// has the time it was sent; the line's own time goes first, because a run that ended between the two did not see it.
func stampOf(e *entry) int64 {
	sent := ""
	if e.Attachment != nil {
		sent = e.Attachment.Timestamp
	}
	return max(0, timeOf(e.Timestamp, sent, time.UnixMilli(0)).UnixMilli())
}

// errStop ends eachLine early without an error.
var errStop = errors.New("stop")

// eachLine calls fn with each whole line of [from, to) in turn, without its newline, and where it is. It holds one
// line at a time (l is good only during the call); empty lines and lines over maxLineBytes are passed over, and so is
// a last line without its newline, which is still being written. A file that ends before to is an error.
func eachLine(f io.ReaderAt, from, to int64, fn func(l []byte, start, end int64) error) error {
	br := bufio.NewReaderSize(io.NewSectionReader(f, from, to-from), 256<<10)
	var long []byte // 버퍼보다 긴 줄을 모은다
	for start, at := from, from; at < to; {
		part, err := br.ReadSlice('\n')
		at += int64(len(part))
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(long) <= maxLineBytes {
				long = append(long, part...)
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			if at < to {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if err != nil {
			return err
		}
		l := part
		if len(long) > 0 {
			long = append(long, part...)
			l = long
		}
		if l = l[:len(l)-1]; len(l) > 0 && len(l) <= maxLineBytes {
			if err := fn(l, start, at); errors.Is(err, errStop) {
				return nil
			} else if err != nil {
				return err
			}
		}
		long, start = long[:0], at
	}
	return nil
}

// toolGist is what a tool call's input says it does: the first of toolKeys it has, else its string values
// in key order. A search may give only other phrases (queries, a list): where no query is given they are its
// gist, joined. Secrets are masked and the length is cut by turn.
func toolGist(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	for _, k := range toolKeys {
		if v, ok := in[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
		if k == "query" { // query의 자리에서 대신하므로, query보다 앞선 칸은 그대로 앞선다
			if v := phrasesOf(in["queries"]); v != "" {
				return v
			}
		}
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if v, ok := in[k].(string); ok && strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " ")
}

// phrasesOf joins the strings of a list, blank ones left out; "" for a value that is not a list.
func phrasesOf(v any) string {
	list, _ := v.([]any)
	var out []string
	for _, e := range list {
		if p, ok := e.(string); ok && strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}
