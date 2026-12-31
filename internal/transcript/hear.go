package transcript

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/inject"
)

// Claude Code 대화 기록(JSONL, 세션마다 한 파일)에서 사람이 한 말을 고르는 규칙. 줄의 모양은 Claude Code
// 2.1.322~2.1.340에서 확인한 것을 따랐고, 시험 자료(testdata/fixtures)는 그 줄 구조만 남기고 글자를 가린 고정 자료다.
//
// 실패 조건은 사람이 하지 않은 말(도구 결과, 훅 문맥, 작업 알림, 다른 세션·에이전트 글, 시스템 알림)이 사용자 발언으로
// 기록되는 것이다. 놓치는 것(기록하지 않음)은 안전하다: 그 말을 인용한 저장이 후보로 내려갈 뿐이다. 그래서 줄 구조가 사람
// 글이라고 확정하는 세 꼴만 후보로 보고, 후보도 요청 훅과 같은 inject.PersonWords를 거친다.
//
//  1. 사람이 친 글: type=user, origin.kind=human, turnOrigin은 없거나 human. isMeta·toolUseResult·isCompactSummary·
//     isVisibleInTranscriptOnly·isSidechain이 붙은 줄과 tool_result 조각이 든 줄은 뺀다. 글 조각만 읽는다(그림은 뺀다).
//  2. 작업 도중 보낸 글: type=attachment, attachment.type=queued_command, humanTurn=true, attachment.origin.kind=human,
//     commandMode는 없거나 prompt. 같은 글이 queue-operation(remove.content)에도 남지만 그 줄에는 누가 보냈는지가 없어
//     읽지 않는다(사람 글에는 queued_command가 곁에 있다).
//  3. 질문 카드 답: 앞서 본 assistant 줄의 AskUserQuestion 호출(tool_use id)에 대한 tool_result 줄의 toolUseResult.answers.
//     답 값이 그 카드의 선택지 이름(「(추천)」 표시는 뗀다)이면 고른 선택지, 여럿 고른 답(「, 」로 이은 이름들)은 이름마다,
//     아니면 직접 쓴 글이다. 둘 다 사용자 말이다. 부른 줄을 보지 못한 답은 남기지 않는다. 그래서 부른 줄과
//     답 줄이 서로 다른 읽기 구간에 걸리면(앞 읽기가 부른 줄까지 읽고 멈췄거나, 처음 읽기가 그 사이에서 시작했다) 그 답은 놓친다.
//
// 그 밖의 줄은 모두 남기지 않는다. 특히 origin이 없는 평문 user 줄(turnOrigin=sdk 등)은 사람 글인지 줄 구조로 확정할 수
// 없어(실측: 같은 버전에서도 origin이 없는 줄이 있다) 남기지 않는다. 요청 훅이 그 요청을 따로 기록한다.

// Kinds of what a person said in the record.
const (
	KindTyped  = "typed"  // 사람이 친 요청
	KindQueued = "queued" // 작업 도중 보낸 글
	KindOption = "option" // 질문 카드에서 고른 선택지 이름
	KindAnswer = "answer" // 질문 카드에서 직접 쓴 글
)

// askTool is the host's question card tool.
const askTool = "AskUserQuestion"

// continuations are the derived-from words of a session that carries a conversation on (the others, launch
// and subprocess, say which session started it).
var continuations = []string{"clear", "compact", "fork", "resume"}

// recommendMarks are what a card puts after the label it recommends; an answer may come without it.
var recommendMarks = []string{"(추천)", "(Recommended)", "(recommended)"}

// Said is one thing a person said, as the record shows it: the person's words (inject.PersonWords), when
// (the line's time), and which kind of line held it.
type Said struct {
	Text string
	At   time.Time
	Kind string
	line int // 읽은 줄들 가운데 몇 번째 줄인가(한 번에 기록하는 양을 줄 경계에서 자를 때 쓴다)
}

// parent is the session a record carries on from (derived-from) and how; zero when none was found.
type parent struct{ session, via string }

// heard is what hear found in some lines.
type heard struct {
	said   []Said
	parent parent
	at     int // 지금 읽는 줄의 차례
}

// entry is the part of a record line the reader looks at. Lines of other shapes leave it mostly empty.
type entry struct {
	Type                      string          `json:"type"`
	IsSidechain               bool            `json:"isSidechain"`
	IsMeta                    bool            `json:"isMeta"`
	IsCompactSummary          bool            `json:"isCompactSummary"`
	IsVisibleInTranscriptOnly bool            `json:"isVisibleInTranscriptOnly"`
	TurnOrigin                string          `json:"turnOrigin"`
	Origin                    *origin         `json:"origin"`
	Timestamp                 string          `json:"timestamp"`
	Message                   *message        `json:"message"`
	ToolUseResult             json.RawMessage `json:"toolUseResult"`
	Attachment                *attachment     `json:"attachment"`
	Sessions                  []derived       `json:"sessions"`
}

type origin struct {
	Kind string `json:"kind"`
}

type message struct {
	Role    string          `json:"role"`
	Model   string          `json:"model"`
	Content json.RawMessage `json:"content"`
}

type attachment struct {
	Type        string          `json:"type"`
	Prompt      json.RawMessage `json:"prompt"`
	CommandMode string          `json:"commandMode"`
	Origin      *origin         `json:"origin"`
	HumanTurn   bool            `json:"humanTurn"`
	IsMeta      bool            `json:"isMeta"`
	Timestamp   string          `json:"timestamp"`
}

type derived struct {
	ID  string `json:"id"`
	Via string `json:"via"`
}

// block is one piece of a message's content.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
}

// cardResult is the result of a question card call.
type cardResult struct {
	Questions []struct {
		Question string `json:"question"`
		Options  []struct {
			Label string `json:"label"`
		} `json:"options"`
	} `json:"questions"`
	Answers map[string]string `json:"answers"`
}

// clues are words one of the lines hear keeps has in its JSON (a human origin or turn, a card's answers or
// call, a derived-from line). A line without any cannot be kept, so it is not decoded (a record is mostly
// tool results). A line that spells one with JSON escapes is missed, never wrongly kept.
var clues = [][]byte{[]byte("human"), []byte("answers"), []byte(askTool), []byte("derived-from")}

func mayKeep(l []byte) bool {
	for _, c := range clues {
		if bytes.Contains(l, c) {
			return true
		}
	}
	return false
}

// hear finds what a person said in lines (whole record lines, in file order) and the session the record
// carries on from. session is the record's own session (a derived-from entry naming it is not a parent).
// now stands in for a line without a readable time. all decodes every line (the digest); otherwise lines
// without a clue are skipped unread, with the same result.
func hear(lines [][]byte, session string, now time.Time, all bool) heard {
	var h heard
	asks := map[string]bool{}
	for i, l := range lines {
		if !all && !mayKeep(l) {
			continue
		}
		var e entry
		if json.Unmarshal(l, &e) != nil { // 칸의 꼴이 다른 줄은 사람 글로 확정할 수 없다
			continue
		}
		h.at = i
		h.take(&e, session, asks, now)
	}
	return h
}

// take reads one decoded line into h. asks are the ids of the card calls seen so far.
func (h *heard) take(e *entry, session string, asks map[string]bool, now time.Time) {
	if e.IsSidechain {
		return
	}
	switch e.Type {
	case "derived-from":
		if h.parent == (parent{}) {
			h.parent = parentOf(e.Sessions, session)
		}
	case "assistant":
		for _, b := range blocks(e.Message) {
			if b.Type == "tool_use" && b.Name == askTool && b.ID != "" {
				asks[b.ID] = true
			}
		}
	case "user":
		at := timeOf(e.Timestamp, "", now)
		if text, ok := typed(e); ok {
			h.add(text, at, KindTyped)
			return
		}
		for _, a := range answers(e, asks) {
			h.add(a.text, at, a.kind)
		}
	case "attachment":
		if text, ok := queued(e); ok {
			h.add(text, timeOf(e.Attachment.Timestamp, e.Timestamp, now), KindQueued)
		}
	}
}

// add keeps text when inject.PersonWords finds a person's words in it.
func (h *heard) add(text string, at time.Time, kind string) {
	words, ok := inject.PersonWords(text)
	if words = strings.TrimSpace(words); !ok || words == "" {
		return
	}
	h.said = append(h.said, Said{Text: words, At: at, Kind: kind, line: h.at})
}

// parentOf is the session a derived-from line says this one carries on from: the first entry that is not
// the session itself and whose via is one of continuations. With several such entries (a /clear of a session
// that was compacted had clear and compact together) the first is taken; the measurements did not settle
// which one is the parent.
func parentOf(sessions []derived, own string) parent {
	for _, d := range sessions {
		if d.ID != "" && d.ID != own && slices.Contains(continuations, d.Via) {
			return parent{session: d.ID, via: d.Via}
		}
	}
	return parent{}
}

// typed gives the text of a line a person typed (rule 1).
func typed(e *entry) (string, bool) {
	if e.IsMeta || e.IsCompactSummary || e.IsVisibleInTranscriptOnly || present(e.ToolUseResult) ||
		e.Origin == nil || e.Origin.Kind != "human" || (e.TurnOrigin != "" && e.TurnOrigin != "human") ||
		e.Message == nil || (e.Message.Role != "" && e.Message.Role != "user") {
		return "", false
	}
	return textOf(e.Message.Content)
}

// queued gives the text of a message a person sent while a turn was running (rule 2).
func queued(e *entry) (string, bool) {
	a := e.Attachment
	if e.IsMeta || a == nil || a.Type != "queued_command" || !a.HumanTurn || a.IsMeta ||
		a.Origin == nil || a.Origin.Kind != "human" || (a.CommandMode != "" && a.CommandMode != "prompt") {
		return "", false
	}
	return textOf(a.Prompt)
}

type answer struct{ text, kind string }

// answers gives what a person answered on a question card (rule 3): the line must be the result of a card
// call seen before it.
func answers(e *entry, asks map[string]bool) []answer {
	if e.IsMeta || e.Message == nil || !present(e.ToolUseResult) {
		return nil
	}
	bs := blocks(e.Message)
	if len(bs) != 1 || bs[0].Type != "tool_result" || !asks[bs[0].ToolUseID] {
		return nil
	}
	var r cardResult
	if json.Unmarshal(e.ToolUseResult, &r) != nil || len(r.Questions) == 0 || len(r.Answers) == 0 {
		return nil
	}
	labels := map[string]bool{}
	var keys []string
	for _, q := range r.Questions {
		for _, o := range q.Options {
			if l := plainLabel(o.Label); l != "" {
				labels[l] = true
			}
		}
		keys = append(keys, q.Question)
	}
	var rest []string // 질문 글과 맞지 않는 열쇠: 정한 차례로
	for k := range r.Answers {
		if !slices.Contains(keys, k) {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	var out []answer
	for _, k := range append(keys, rest...) {
		v := strings.TrimSpace(r.Answers[k])
		if v == "" {
			continue
		}
		if picked := options(v, labels); picked != nil {
			for _, p := range picked {
				out = append(out, answer{p, KindOption})
			}
			continue
		}
		out = append(out, answer{v, KindAnswer})
	}
	return out
}

// options gives the labels answer v picked (one, or several joined by ", "), or nil when v is not made of
// labels (the person wrote it).
func options(v string, labels map[string]bool) []string {
	if labels[plainLabel(v)] {
		return []string{plainLabel(v)}
	}
	parts := strings.Split(v, ", ")
	if len(parts) < 2 {
		return nil
	}
	var out []string
	for _, p := range parts {
		p = plainLabel(p)
		if !labels[p] {
			return nil
		}
		out = append(out, p)
	}
	return out
}

// plainLabel is a label without the card's recommendation mark.
func plainLabel(s string) string {
	s = strings.TrimSpace(s)
	for _, m := range recommendMarks {
		s = strings.TrimSpace(strings.TrimSuffix(s, m))
	}
	return s
}

// present says whether a JSON field is there and not null.
func present(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && !bytes.Equal(t, []byte("null"))
}

// blocks are the pieces of a message's content; a string content is one text piece.
func blocks(m *message) []block {
	if m == nil || !present(m.Content) {
		return nil
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	if json.Unmarshal(m.Content, &bs) != nil {
		return nil
	}
	return bs
}

// hostModel is the model of an assistant line the host wrote itself. A text in one is the host's: what it puts in when a session is
// opened again, or an error of the service. A tool call in one is real: it ran inside another call (REPL).
const hostModel = "<synthetic>"

// answered are the pieces of a line in which the assistant spoke (a text) or worked (a tool call); none for any other line.
func answered(e *entry) []block {
	if e.Type != "assistant" || e.IsSidechain || e.Message == nil {
		return nil
	}
	return slices.DeleteFunc(blocks(e.Message), func(b block) bool {
		spoke := b.Type == "text" && e.Message.Model != hostModel && strings.TrimSpace(b.Text) != ""
		return b.Type != "tool_use" && !spoke
	})
}

// textOf is the text of a content (a string, or pieces of which the text ones are read), and false when it
// holds a tool result or is not one of those shapes.
func textOf(raw json.RawMessage) (string, bool) {
	bs := blocks(&message{Content: raw})
	if bs == nil {
		return "", false
	}
	var parts []string
	for _, b := range bs {
		switch b.Type {
		case "tool_result", "tool_use":
			return "", false
		case "text":
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n"), true
}

// timeOf is the first readable time of first and second, or now.
func timeOf(first, second string, now time.Time) time.Time {
	for _, s := range []string{first, second} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && !t.IsZero() {
			return t
		}
	}
	return now
}
