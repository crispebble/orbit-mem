package transcript

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// Roles of a digest turn.
const (
	RoleUser      = "user"      // 사람의 말(요청 훅이 고르는 것과 같은 규칙으로 고른 것)
	RoleAssistant = "assistant" // 어시스턴트 답의 글(생각은 뺀다)
	RoleTool      = "tool"      // 도구 호출 요지: 이름과 입력의 앞부분(결과는 넣지 않는다)
)

// How much of one turn a digest keeps, in runes; a longer one is cut and ends with "…".
const (
	maxUserRunes      = 500
	maxAssistantRunes = 400
	maxToolRunes      = 160
)

// toolKeys are the input fields that say what a tool call does, in the order they are looked for.
var toolKeys = []string{"command", "file_path", "path", "pattern", "url", "query", "skill", "description", "prompt"}

// Turn is one piece of a digest.
type Turn struct {
	Role string
	Text string // 비밀값을 가리고 빈칸을 한 칸으로 줄여 자른 글
	At   time.Time
}

// Digest is the material a learning run gets from one session's transcript (계획 D2·D5c): the person's
// words, the assistant's answers and what its tool calls were, in the record's order, cut and with
// secrets masked (memory.MaskSecrets).
type Digest struct {
	Session string
	Turns   []Turn
	// Cut says that older turns were left out: the file was read from its end only (DigestBytes), or the
	// turns ran past DigestRunes and the oldest were dropped.
	Cut bool
}

// Text is the digest as lines "role: text", oldest first; "" when it has no turns.
func (d Digest) Text() string {
	var b strings.Builder
	for i, t := range d.Turns {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(t.Role + ": " + t.Text)
	}
	return b.String()
}

// Digest reads the transcript of session (host "" for any host) for a learning run. It finds the file
// through the cursor table only (memory.Store.TranscriptPath) and reads its last DigestBytes whatever the
// cursor says, so it does not depend on what a hook has read. It writes nothing. A session whose path is
// not known, or whose file cannot be read or is not a regular file (it is not opened), gives an empty
// digest and no error; an error is the DB's.
func (r Reader) Digest(s *memory.Store, host, session string) (Digest, error) {
	d := Digest{Session: session}
	path, err := s.TranscriptPath(host, session)
	if err != nil || path == "" {
		return d, err
	}
	f, st, ok := openRegular(path)
	if !ok {
		return d, nil
	}
	defer f.Close()
	start := max(0, st.Size()-orDefault(r.DigestBytes, DefaultDigestBytes))
	lines, from, _, err := readLines(f, start, st.Size(), true)
	if err != nil {
		return d, nil
	}
	d.Cut = from > 0
	d.Turns = turns(lines, session, s.Now())
	limit := r.DigestRunes
	if limit <= 0 {
		limit = DefaultDigestRunes
	}
	total, keep := 0, len(d.Turns)
	for keep > 0 {
		n := utf8.RuneCountInString(d.Turns[keep-1].Text)
		if total+n > limit {
			break
		}
		total += n
		keep--
	}
	if keep > 0 {
		d.Turns, d.Cut = d.Turns[keep:], true
	}
	return d, nil
}

// turns are the digest turns of lines: the person's words by the same rule as the records (hear), the
// text of the assistant's answers and the gist of its tool calls.
func turns(lines [][]byte, session string, now time.Time) []Turn {
	var out []Turn
	var h heard
	asks := map[string]bool{}
	for _, l := range lines {
		var e entry
		if json.Unmarshal(l, &e) != nil {
			continue
		}
		before := len(h.said)
		h.take(&e, session, asks, now)
		for _, sd := range h.said[before:] {
			out = append(out, turn(RoleUser, sd.Text, sd.At, maxUserRunes))
		}
		if e.Type != "assistant" || e.IsSidechain {
			continue
		}
		at := timeOf(e.Timestamp, "", now)
		for _, b := range blocks(e.Message) {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					out = append(out, turn(RoleAssistant, b.Text, at, maxAssistantRunes))
				}
			case "tool_use":
				out = append(out, turn(RoleTool, b.Name+": "+toolGist(b.Input), at, maxToolRunes))
			}
		}
	}
	return out
}

// turn masks secrets, folds white space and cuts text to limit runes.
func turn(role, text string, at time.Time, limit int) Turn {
	text = strings.Join(strings.Fields(memory.MaskSecrets(text)), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "…"
	}
	return Turn{Role: role, Text: text, At: at}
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
