package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/inject"
)

// 대화 기록에서 사람 글 고르기(계획 · 묻지 않고 알아서 하는 기억 관리 T2, 명세 V-2·V-3·V-4). 고정 자료(testdata/fixtures)는 실제
// 대화 기록에서 줄 구조만 남기고 글자를 <TEXT len=N>으로 가린 것이다(실측 measure-a). 시험은 가린 자리를 지어낸 글로 채워 읽는다.

var placeholder = regexp.MustCompile(`^<TEXT len=(\d+)(?: head="(.*)")?>$|^<QUESTION (\d+)>$`)

// unmask fills a masked string: a host shape keeps its shape (a closed host block, the interruption line),
// any other text becomes made-up words unique to the fixture and the masked length. The same masked
// string in one fixture gets the same words (a picked answer equals its option label), different
// fixtures never share words.
func unmask(tag, s string) string {
	m := placeholder.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	if m[3] != "" {
		return "질문 " + m[3] + " 의 글"
	}
	words := fmt.Sprintf("가린 말 %s %s 자리 글이다", tag, m[1])
	head := m[2]
	switch {
	case head == "":
		return words
	case strings.HasPrefix(head, "<system-reminder"):
		return "<system-reminder>" + words + "</system-reminder>"
	case strings.HasPrefix(head, "<task-notification"):
		return "<task-notification>" + words + "</task-notification>"
	case strings.HasPrefix(head, "<agent-message"):
		return "<agent-message>" + words + "</agent-message>"
	case strings.HasPrefix(head, "<local-command"):
		return "<local-command-caveat>" + words + "</local-command-caveat>"
	case strings.HasPrefix(head, "<command-name"):
		return "<command-name>/model</command-name>"
	case strings.HasPrefix(head, "[Request interrupted"):
		return "[Request interrupted by user]"
	case strings.HasPrefix(head, "Another Claude session sent"):
		return "Another Claude session sent a message:\n<agent-message>" + words + "</agent-message>"
	}
	return head + " " + words
}

func unmaskValue(tag string, v any) any {
	switch x := v.(type) {
	case string:
		return unmask(tag, x)
	case []any:
		for i := range x {
			x[i] = unmaskValue(tag, x[i])
		}
		return x
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			out[unmask(tag, k)] = unmaskValue(tag, val)
		}
		return out
	}
	return v
}

// fixture is the lines of testdata/fixtures/<name>.jsonl with the masked text filled in.
func fixture(t *testing.T, name string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "fixtures", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	tag := strings.SplitN(name, "_", 2)[0]
	var out [][]byte
	for _, l := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		var v any
		if err := json.Unmarshal(l, &v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		nb, err := json.Marshal(unmaskValue(tag, v))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, nb)
	}
	return out
}

// askLine is an assistant line calling the question card tool with id: the fixtures of card answers were cut
// after it (the line before the answer is that call in the records, measure-a).
func askLine(id string) []byte {
	return line(map[string]any{"type": "assistant", "isSidechain": false, "uuid": "a-" + id, "timestamp": "2026-12-11T10:18:40.000Z",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": "AskUserQuestion",
			"input": map[string]any{"questions": []any{}}}}}})
}

func line(v map[string]any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func texts(said []Said) []string {
	out := []string{}
	for _, s := range said {
		out = append(out, s.Text)
	}
	return out
}

var now = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// 고정 자료마다 기록할 사람 글(V-2·V-3·V-4). 사람이 친 글(origin.kind=human), 작업 도중 보낸 글(queued_command humanTurn),
// 질문 카드 답(선택지 이름·직접 쓴 글)만 남고 도구 결과·훅 문맥·작업 알림·압축 요약·다른 에이전트 글·서브에이전트·시스템
// 알림·슬래시 명령·origin 없는 평문(-p로 보낸 글, 이어받은 대화의 sdk 줄)은 남지 않는다.
func TestTranscriptHear_고정_자료마다_사람_글만_고른다(t *testing.T) {
	cases := []struct {
		name string
		pre  [][]byte // 고정 자료 앞에 붙이는 줄
		want []string
		kind []string
	}{
		{"01_human_typed", nil, []string{"가린 말 01 249 자리 글이다"}, []string{KindTyped}},
		{"02_human_with_image", nil, []string{"가린 말 02 16 자리 글이다"}, []string{KindTyped}}, // 그림은 빼고 글만
		{"03a_ask_answer_option", [][]byte{askLine("id12")}, []string{"가린 말 03a 10 자리 글이다"}, []string{KindOption}},
		{"03b_ask_answer_free", [][]byte{askLine("id25")}, []string{"가린 말 03b 25 자리 글이다"}, []string{KindAnswer}},
		// 카드를 부른 줄을 못 보면 답을 남기지 않는다(안전한 쪽): 고정 자료는 그 줄 앞에서 잘렸다.
		{"03a_ask_answer_option", nil, nil, nil},
		{"03b_ask_answer_free", nil, nil, nil},
		// queued_command와 queue-operation remove에 같은 글이 있다: 한 번만, queued_command에서.
		{"04_midturn_human", nil, []string{"가린 말 04 21 자리 글이다"}, []string{KindQueued}},
		{"04b_midturn_probe_sdk", nil, nil, nil},
		{"05_tool_result", nil, nil, nil},
		{"06a_hook_additional_context", nil, nil, nil},
		{"06b_hook_success", nil, nil, nil},
		{"06c_user_system_reminder_synthetic", nil, nil, nil},
		{"07a_task_notification_user", nil, nil, nil},
		{"07b_task_notification_queued", nil, nil, nil},
		{"08_compact_summary", nil, nil, nil},
		{"09a_peer_message", nil, nil, nil},
		{"09b_subagent_sidechain", nil, nil, nil},
		{"10a_system_stop_hook_summary", nil, nil, nil},
		{"10b_system_informational", nil, nil, nil},
		{"10c_user_interrupt", nil, nil, nil},
		{"10d_local_command_caveat", nil, nil, nil},
		{"10e_slash_command", nil, nil, nil},
		{"10f_attachment_system_notices", nil, nil, nil},
		{"11_fork_copied_lines", nil, nil, nil},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s/%d", c.name, len(c.pre)), func(t *testing.T) {
			lines := append(slices.Clone(c.pre), fixture(t, c.name)...)
			got := hear(lines, "id-own", now, false)
			if !slices.Equal(texts(got.said), append([]string{}, c.want...)) {
				t.Fatalf("heard %q, want %q", texts(got.said), c.want)
			}
			for i, s := range got.said {
				if s.Kind != c.kind[i] {
					t.Fatalf("kind %q, want %q", s.Kind, c.kind[i])
				}
			}
		})
	}
}

// 위 시험이 빈 결과를 줄 구조로 얻는지 확인한다: 거른 줄의 글 상당수는 inject.PersonWords만으로는 사람 글로 통과한다
// (실측의 어긋남 표: 도구 결과·서브에이전트 일 설명·-p 글·이어받은 대화의 sdk 줄). 그래서 줄 종류부터 거른다.
func TestTranscriptHear_거른_줄의_글은_PersonWords만으로는_통과한다(t *testing.T) {
	for _, c := range []struct{ name, text string }{
		{"05_tool_result", "가린 말 05 21 자리 글이다"},
		{"09b_subagent_sidechain", "가린 말 09b 456 자리 글이다"},
		{"04b_midturn_probe_sdk", "가린 말 04b 27 자리 글이다"},
		{"11_fork_copied_lines", "가린 말 11 53 자리 글이다"},
	} {
		joined := string(bytes.Join(fixture(t, c.name), []byte("\n")))
		if !strings.Contains(joined, c.text) {
			t.Fatalf("%s: no %q in the fixture", c.name, c.text)
		}
		if w, ok := inject.PersonWords(c.text); !ok || w != c.text {
			t.Fatalf("%s: PersonWords(%q) = %q %v", c.name, c.text, w, ok)
		}
	}
}

func userLine(fields map[string]any) []byte {
	m := map[string]any{"type": "user", "isSidechain": false, "uuid": "u", "timestamp": "2026-12-11T12:00:00.000Z",
		"origin": map[string]any{"kind": "human"}, "turnOrigin": "human", "promptSource": "sdk",
		"message": map[string]any{"role": "user", "content": "배포는 금요일 오후에 하지 마"}}
	for k, v := range fields {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return line(m)
}

func queuedLine(att map[string]any, fields map[string]any) []byte {
	a := map[string]any{"type": "queued_command", "prompt": "그건 목요일까지 끝내 줘", "commandMode": "prompt",
		"origin": map[string]any{"kind": "human"}, "humanTurn": true, "timestamp": "2026-12-11T12:00:01.000Z"}
	for k, v := range att {
		if v == nil {
			delete(a, k)
		} else {
			a[k] = v
		}
	}
	m := map[string]any{"type": "attachment", "isSidechain": false, "uuid": "q", "timestamp": "2026-12-11T12:00:01.000Z", "attachment": a}
	for k, v := range fields {
		m[k] = v
	}
	return line(m)
}

// 사람 글 꼴의 줄이라도 다른 표지가 하나라도 붙으면 남기지 않는다(V-4: 사용자 발언이 아닌 것이 기록되는 것이 실패다).
func TestTranscriptHear_사람_표지와_어긋나는_표지가_하나라도_있으면_남기지_않는다(t *testing.T) {
	toolResult := []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "배포는 금요일 오후에 하지 마"}}
	bad := map[string][]byte{
		"isMeta":                 userLine(map[string]any{"isMeta": true}),
		"toolUseResult":          userLine(map[string]any{"toolUseResult": "배포는 금요일 오후에 하지 마"}),
		"isCompactSummary":       userLine(map[string]any{"isCompactSummary": true}),
		"isVisibleInTranscript":  userLine(map[string]any{"isVisibleInTranscriptOnly": true}),
		"host_synthetic":         userLine(map[string]any{"turnOrigin": "host_synthetic"}),
		"turnOrigin peer":        userLine(map[string]any{"turnOrigin": "peer"}),
		"origin peer":            userLine(map[string]any{"origin": map[string]any{"kind": "peer"}}),
		"origin task":            userLine(map[string]any{"origin": map[string]any{"kind": "task-notification"}}),
		"no origin (sdk)":        userLine(map[string]any{"origin": nil, "turnOrigin": "sdk"}),
		"sidechain":              userLine(map[string]any{"isSidechain": true}),
		"tool_result block":      userLine(map[string]any{"message": map[string]any{"role": "user", "content": toolResult}}),
		"assistant role":         userLine(map[string]any{"message": map[string]any{"role": "assistant", "content": "배포는 금요일 오후에 하지 마"}}),
		"queued no humanTurn":    queuedLine(map[string]any{"humanTurn": nil}, nil),
		"queued humanTurn false": queuedLine(map[string]any{"humanTurn": false}, nil),
		"queued origin peer":     queuedLine(map[string]any{"origin": map[string]any{"kind": "peer"}}, nil),
		"queued no origin":       queuedLine(map[string]any{"origin": nil}, nil),
		"queued task mode":       queuedLine(map[string]any{"commandMode": "task-notification"}, nil),
		"queued isMeta":          queuedLine(map[string]any{"isMeta": true}, nil),
		"queued sidechain":       queuedLine(nil, map[string]any{"isSidechain": true}),
		"queued line isMeta":     queuedLine(nil, map[string]any{"isMeta": true}),
		"queue-operation":        line(map[string]any{"type": "queue-operation", "operation": "remove", "content": "배포는 금요일 오후에 하지 마", "reason": "absorbed_mid_turn"}),
		"system":                 line(map[string]any{"type": "system", "subtype": "informational", "content": "배포는 금요일 오후에 하지 마"}),
		"broken field type":      userLine(map[string]any{"isMeta": "yes"}),
	}
	for name, l := range bad {
		if got := hear([][]byte{l}, "s-1", now, false); len(got.said) != 0 {
			t.Errorf("%s: heard %q", name, texts(got.said))
		}
	}
	// 같은 꼴에서 표지만 바로잡으면 남는다(위 거름이 꼴 전체를 막는 것이 아님을 확인).
	good := [][]byte{userLine(nil), queuedLine(nil, nil),
		userLine(map[string]any{"turnOrigin": nil}),
		queuedLine(map[string]any{"commandMode": nil}, nil)}
	if got := hear(good, "s-1", now, false); len(got.said) != 4 {
		t.Fatalf("heard %q", texts(got.said))
	}
}

// 사람 글 후보도 요청 훅과 같은 inject.PersonWords를 거친다: 호스트 틀만 있으면 남기지 않고, 붙여 넣은 틀 뒤의 말만 남긴다.
func TestTranscriptHear_사람_글도_PersonWords를_거친다(t *testing.T) {
	lines := [][]byte{
		userLine(map[string]any{"message": map[string]any{"role": "user", "content": "<task-notification>\n작업 끝\n</task-notification>"}}),
		userLine(map[string]any{"message": map[string]any{"role": "user", "content": "<task-notification>\n작업 끝\n</task-notification>\n\n로그 파일은 7일 지나면 지워도 돼"}}),
		userLine(map[string]any{"message": map[string]any{"role": "user", "content": "<system-reminder>알림</system-reminder>"}}),
		queuedLine(map[string]any{"prompt": "[Request interrupted by user]"}, nil),
		userLine(map[string]any{"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "<system-reminder>알림</system-reminder>"},
			map[string]any{"type": "text", "text": "그림 보고 고쳐 줘"}}}}),
	}
	got := hear(lines, "s-1", now, false)
	want := []string{"로그 파일은 7일 지나면 지워도 돼", "그림 보고 고쳐 줘"}
	if !slices.Equal(texts(got.said), want) {
		t.Fatalf("heard %q, want %q", texts(got.said), want)
	}
}

func cardAnswer(id string, toolUseResult map[string]any, fields map[string]any) []byte {
	m := map[string]any{"type": "user", "isSidechain": false, "uuid": "c-" + id, "timestamp": "2026-12-11T10:18:52.014Z",
		"message":       map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "The user answered."}}},
		"toolUseResult": toolUseResult, "permissionDecision": map[string]any{"decision": "accept", "source": "user_temporary"}}
	for k, v := range fields {
		m[k] = v
	}
	return line(m)
}

func question(q string, multi bool, labels ...string) map[string]any {
	var opts []any
	for _, l := range labels {
		opts = append(opts, map[string]any{"label": l, "description": "설명"})
	}
	return map[string]any{"question": q, "header": "머리", "multiSelect": multi, "options": opts}
}

// 질문 카드 답은 toolUseResult.answers 값을 questions[].options[].label과 대조해 가른다(실측: 줄 키로는 못 가른다). 고른
// 선택지 이름(「(추천)」 표시는 떼고 비교, 여럿 고르면 하나씩)과 직접 쓴 글 둘 다 사용자 말이다(V-2).
func TestTranscriptHear_질문_카드_답은_선택지_이름과_직접_쓴_글을_가른다(t *testing.T) {
	res := map[string]any{
		"questions": []any{
			question("언제 배포할까요?", false, "목요일 오전 배포 (추천)", "금요일 오후 배포"),
			question("무엇을 함께 고칠까요?", true, "로그 정리", "시험 보강", "문서 고침"),
			question("이름은 어떻게 할까요?", false, "새 이름 쓰기", "옛 이름 그대로"),
		},
		"answers": map[string]any{
			"언제 배포할까요?":    "목요일 오전 배포",
			"무엇을 함께 고칠까요?": "로그 정리, 문서 고침",
			"이름은 어떻게 할까요?": "둘 다 아니고 다음 주에 다시 정하자",
			"카드에 없던 질문 열쇠": "",
		},
	}
	got := hear([][]byte{askLine("t-1"), cardAnswer("t-1", res, nil)}, "s-1", now, false)
	want := []Said{
		{Text: "목요일 오전 배포", Kind: KindOption},
		{Text: "로그 정리", Kind: KindOption},
		{Text: "문서 고침", Kind: KindOption},
		{Text: "둘 다 아니고 다음 주에 다시 정하자", Kind: KindAnswer},
	}
	if len(got.said) != len(want) {
		t.Fatalf("heard %+v", got.said)
	}
	at, _ := time.Parse(time.RFC3339Nano, "2026-12-11T10:18:52.014Z")
	for i, w := range want {
		if got.said[i].Text != w.Text || got.said[i].Kind != w.Kind || !got.said[i].At.Equal(at) {
			t.Fatalf("said[%d] = %+v, want %+v", i, got.said[i], w)
		}
	}
	// 카드가 아닌 도구의 결과, 짝이 안 맞는 호출, 서브에이전트 안의 카드, 답 칸이 글이 아닌 결과는 남기지 않는다. 다른 도구의
	// 호출 줄에는 카드 도구 이름을 입력 글로 넣는다: 빠른 거름을 지나 이름 판정까지 가야 걸러지게 한다(거름을 끈 경로로도 돈다).
	other := line(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
		map[string]any{"type": "tool_use", "id": "t-2", "name": "mcp__forms__ask", "input": map[string]any{"note": "AskUserQuestion 흉내"}}}}})
	for name, lines := range map[string][][]byte{
		"another tool":       {other, cardAnswer("t-2", res, nil)},
		"unmatched id":       {askLine("t-1"), cardAnswer("t-9", res, nil)},
		"sidechain answer":   {askLine("t-1"), cardAnswer("t-1", res, map[string]any{"isSidechain": true})},
		"sidechain call":     {line(map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t-1", "name": "AskUserQuestion"}}}}), cardAnswer("t-1", res, nil)},
		"answers not text":   {askLine("t-1"), cardAnswer("t-1", map[string]any{"questions": res["questions"], "answers": []any{"목요일 오전 배포"}}, nil)},
		"no questions":       {askLine("t-1"), cardAnswer("t-1", map[string]any{"answers": res["answers"]}, nil)},
		"meta answer":        {askLine("t-1"), cardAnswer("t-1", res, map[string]any{"isMeta": true})},
		"answer after write": {cardAnswer("t-1", res, nil), askLine("t-1")}, // 부른 줄보다 앞선 답
	} {
		for _, all := range []bool{false, true} {
			if got := hear(lines, "s-1", now, all); len(got.said) != 0 {
				t.Errorf("%s (all %v): heard %q", name, all, texts(got.said))
			}
		}
	}
}

// 발언의 시각은 줄의 timestamp다(이어받은 대화에서 복사된 줄은 원래 시각을 지닌다). 작업 도중 글은 그 글이 들어온 시각
// (attachment.timestamp)이다. 시각이 없거나 못 읽으면 읽은 시각으로 대신한다(영 시각이면 30일 대조에서 빠진다).
func TestTranscriptHear_시각은_줄의_시각이고_없으면_읽은_시각이다(t *testing.T) {
	got := hear([][]byte{
		userLine(map[string]any{"timestamp": "2026-12-01T01:02:03.004Z"}),
		userLine(map[string]any{"timestamp": nil, "message": map[string]any{"role": "user", "content": "시각이 없는 줄의 발언이다"}}),
		userLine(map[string]any{"timestamp": "어제", "message": map[string]any{"role": "user", "content": "시각을 못 읽는 줄의 발언이다"}}),
		queuedLine(map[string]any{"timestamp": "2026-12-02T00:00:00Z"}, map[string]any{"timestamp": "2026-12-03T00:00:00Z"}),
		queuedLine(map[string]any{"timestamp": nil, "prompt": "줄 시각만 있는 작업 도중 글"}, map[string]any{"timestamp": "2026-12-04T00:00:00Z"}),
	}, "s-1", now, false)
	want := []time.Time{
		time.Date(2026, 12, 1, 1, 2, 3, 4e6, time.UTC), now, now,
		time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC),
	}
	if len(got.said) != len(want) {
		t.Fatalf("heard %+v", got.said)
	}
	for i, w := range want {
		if !got.said[i].At.Equal(w) {
			t.Fatalf("said[%d] at %v, want %v", i, got.said[i].At, w)
		}
	}
}

// /clear·압축·이어받기 뒤 새 세션의 기록에는 derived-from 줄이 있다: 이어받은 앞 세션과 그 근거를 찾는다. 자기 세션을 가리키는
// 항목(-p의 압축)과 대화 이어받기가 아닌 항목(launch·subprocess: 어느 세션이 띄웠는지)은 앞 세션이 아니다.
func TestTranscriptHear_derived_from에서_앞_세션을_찾는다(t *testing.T) {
	got := hear(fixture(t, "11_fork_copied_lines"), "id134", now, false)
	if got.parent != (parent{session: "id132", via: "fork"}) {
		t.Fatalf("parent %+v", got.parent)
	}
	derived := func(entries ...map[string]any) []byte {
		var s []any
		for _, e := range entries {
			s = append(s, e)
		}
		return line(map[string]any{"type": "derived-from", "v": 1, "sessionId": "s-new", "sessions": s})
	}
	for _, c := range []struct {
		name  string
		lines [][]byte
		want  parent
	}{
		{"clear", [][]byte{derived(map[string]any{"id": "s-old", "via": "clear"})}, parent{"s-old", "clear"}},
		{"clear and compact", [][]byte{derived(map[string]any{"id": "s-old", "via": "clear"}, map[string]any{"id": "s-older", "via": "compact"})}, parent{"s-old", "clear"}},
		{"own compact", [][]byte{derived(map[string]any{"id": "s-new", "via": "compact"})}, parent{}},
		{"launch only", [][]byte{derived(map[string]any{"id": "s-x", "via": "launch"}, map[string]any{"id": "s-y", "via": "subprocess"})}, parent{}},
		{"first line wins", [][]byte{derived(map[string]any{"id": "s-old", "via": "resume"}), derived(map[string]any{"id": "s-other", "via": "clear"})}, parent{"s-old", "resume"}},
		{"sidechain", [][]byte{line(map[string]any{"type": "derived-from", "isSidechain": true, "sessions": []any{map[string]any{"id": "s-old", "via": "clear"}}})}, parent{}},
	} {
		if got := hear(c.lines, "s-new", now, false); got.parent != c.want {
			t.Errorf("%s: parent %+v, want %+v", c.name, got.parent, c.want)
		}
	}
}

// 기록 쪽의 빠른 거름(낱말이 없는 줄은 풀지 않는다)은 결과를 바꾸지 않는다: 모든 고정 자료에서 거름을 켜고 끈 결과가 같다.
func TestTranscriptHear_빠른_거름은_결과를_바꾸지_않는다(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	var all [][]byte
	all = append(all, askLine("id12"), askLine("id25"))
	for _, e := range entries {
		all = append(all, fixture(t, strings.TrimSuffix(e.Name(), ".jsonl"))...)
	}
	full, quick := hear(all, "id134", now, true), hear(all, "id134", now, false)
	if !slices.Equal(texts(full.said), texts(quick.said)) || full.parent != quick.parent || len(quick.said) != 5 {
		t.Fatalf("full %q %+v\nquick %q %+v", texts(full.said), full.parent, texts(quick.said), quick.parent)
	}
}
