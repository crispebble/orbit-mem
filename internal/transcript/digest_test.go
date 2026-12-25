package transcript

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 정리 재료용 세션 요약(계획 T2·D2·D5c, L-5의 대화 기록 재료). DB에는 쓰지 않고, 읽은 위치 표에서 경로만 찾아 읽은 위치와
// 무관하게 파일 끝에서 상한만큼 읽는다.

func assistantText(text string) []byte {
	return line(map[string]any{"type": "assistant", "isSidechain": false, "timestamp": "2026-12-11T12:00:02.000Z",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "생각은 빼야 한다"},
			map[string]any{"type": "text", "text": text}}}})
}

func toolUse(name string, input map[string]any) []byte {
	return line(map[string]any{"type": "assistant", "isSidechain": false, "timestamp": "2026-12-11T12:00:03.000Z",
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu", "name": name, "input": input}}}})
}

func cursorAt(t *testing.T, s *memory.Store, session, path string) {
	t.Helper()
	if ok, err := s.AdvanceTranscript(host, session, nil, memory.TranscriptCursor{Path: path, Offset: 1, Anchor: "1:x"}); err != nil || !ok {
		t.Fatalf("cursor %v %v", ok, err)
	}
}

// 요약은 사람 말(요청 훅과 같은 규칙으로 고른 것), 어시스턴트 답의 글(생각은 뺀다), 도구 호출 요지(이름과 입력의 앞부분)를
// 파일 차례로 준다. 도구 결과·다른 에이전트 글·작업 알림은 넣지 않고, 비밀값은 가린다. 읽은 위치(이미 읽은 줄)와 무관하다.
func TestDigest_사람_말과_답과_도구_요지를_가려_준다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path,
		said("배포 전에 시험을 다 돌려 줘 password=hunter2", 1),
		assistantText("네, 시험부터 돌리겠습니다."),
		toolUse("Bash", map[string]any{"command": "export API_KEY=sk-abcdefghijklmnopqrstuvwxyz && go test ./...", "description": "시험"}),
		filler(300),
		userLine(map[string]any{"origin": map[string]any{"kind": "peer"}, "isMeta": true, "message": map[string]any{"role": "user", "content": "다른 에이전트의 보고 글"}}),
		queuedLine(map[string]any{"prompt": "끝나면 결과만 짧게 알려 줘"}, nil),
		toolUse("Edit", map[string]any{"file_path": "/w/app/main.go", "old_string": "a", "new_string": "b"}),
	)
	s := testStore(t)
	cursorAt(t, s, "s-1", path)
	before, _, _ := s.TranscriptCursor(host, "s-1")
	d, err := Reader{}.Digest(s, host, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []Turn{
		{Role: RoleUser, Text: "배포 전에 시험을 다 돌려 줘 password=[가림]"},
		{Role: RoleAssistant, Text: "네, 시험부터 돌리겠습니다."},
		{Role: RoleTool, Text: "Bash: export API_KEY=[가림] && go test ./..."},
		{Role: RoleUser, Text: "끝나면 결과만 짧게 알려 줘"},
		{Role: RoleTool, Text: "Edit: /w/app/main.go"},
	}
	if d.Session != "s-1" || d.Cut || len(d.Turns) != len(want) {
		t.Fatalf("digest %+v", d)
	}
	for i, w := range want {
		if d.Turns[i].Role != w.Role || d.Turns[i].Text != w.Text {
			t.Fatalf("turn %d = %+v, want %+v", i, d.Turns[i], w)
		}
	}
	text := d.Text()
	for _, no := range []string{"hunter2", "sk-abc", "생각은", "다른 에이전트", "가가가"} {
		if strings.Contains(text, no) {
			t.Fatalf("digest has %q:\n%s", no, text)
		}
	}
	if !strings.HasPrefix(text, "user: 배포 전에") {
		t.Fatalf("text:\n%s", text)
	}
	// DB에는 쓰지 않는다.
	if after, _, _ := s.TranscriptCursor(host, "s-1"); after != before {
		t.Fatalf("digest wrote: %+v → %+v", before, after)
	}
}

// 경로를 모르는 세션(읽은 위치가 없다)이나 파일이 없어진 세션은 빈 요약이다.
func TestDigest_경로를_모르면_빈_요약이다(t *testing.T) {
	s := testStore(t)
	if d, err := (Reader{}).Digest(s, host, "s-none"); err != nil || len(d.Turns) != 0 || d.Session != "s-none" || d.Text() != "" {
		t.Fatalf("digest %+v %v", d, err)
	}
	cursorAt(t, s, "s-gone", filepath.Join(t.TempDir(), "gone.jsonl"))
	if d, err := (Reader{}).Digest(s, host, "s-gone"); err != nil || len(d.Turns) != 0 {
		t.Fatalf("digest %+v %v", d, err)
	}
}

// 조각마다 길이를 자르고(사람 말·답·도구 요지), 모두 합친 길이가 상한을 넘으면 오래된 것부터 뺀다(Cut). 파일 끝에서
// 읽는 상한에 걸려 앞부분을 못 읽어도 Cut이다.
func TestDigest_길이_상한을_지킨다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	var lines [][]byte
	for i := range 40 {
		lines = append(lines, said(strings.Repeat("긴 요청 ", 200)+string(rune('가'+i)), i))
		lines = append(lines, assistantText(strings.Repeat("긴 답 ", 300)))
		lines = append(lines, toolUse("Bash", map[string]any{"command": strings.Repeat("echo x; ", 100)}))
	}
	writeLines(t, path, lines...)
	s := testStore(t)
	cursorAt(t, s, "s-1", path)
	r := Reader{DigestRunes: 3000}
	d, err := r.Digest(s, host, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Cut || len(d.Turns) == 0 {
		t.Fatalf("digest cut %v turns %d", d.Cut, len(d.Turns))
	}
	total := 0
	for _, tn := range d.Turns {
		n := utf8.RuneCountInString(tn.Text)
		total += n
		if limit := map[string]int{RoleUser: maxUserRunes, RoleAssistant: maxAssistantRunes, RoleTool: maxToolRunes}[tn.Role]; n > limit+1 {
			t.Fatalf("%s turn of %d runes", tn.Role, n)
		}
	}
	if total > 3000 {
		t.Fatalf("total %d runes", total)
	}
	if last := d.Turns[len(d.Turns)-1]; last.Role != RoleTool { // 최근 것이 남는다
		t.Fatalf("last turn %+v", last)
	}
	if !strings.HasSuffix(d.Turns[len(d.Turns)-3].Text, "…") {
		t.Fatalf("cut turn not marked: %q", d.Turns[len(d.Turns)-3].Text)
	}
	small, err := Reader{DigestBytes: 4000}.Digest(s, host, "s-1")
	if err != nil || !small.Cut {
		t.Fatalf("byte limit: %+v %v", small.Cut, err)
	}
}

// AC-31: 이전 뒤의 새 세션에서도 정리 재료의 대화 요지가 비어 있지 않다. 요지는 읽은 위치 표에서 경로만 찾는다: 훅이 남긴 경로로도,
// 옛 판이 남긴 믿을 수 없는 위치·앵커를 가진 줄로도 파일 끝에서 읽는다(P-6).
func TestDigest_이전_뒤에도_경로만으로_요지가_비어_있지_않다(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "memory.db")
	path := filepath.Join(dir, "s-new.jsonl")
	writeLines(t, path, said("롤백은 이전 태그로 해 줘", 1), assistantText("네."), said("배포 전에 시험부터 돌려", 2))
	s := newStore(t, dbPath)
	if err := (Reader{}).Record(s, host, "s-new", path); err != nil { // 훅 때 경로가 남는다
		t.Fatal(err)
	}
	// 옛 판이 남긴 위치: 파일과 맞지 않는 읽은 위치와 앵커.
	legacy := filepath.Join(dir, "s-old.jsonl")
	writeLines(t, legacy, said("옛 세션의 요청", 1))
	if _, err := s.DB().Exec(`INSERT INTO transcript_cursors(host, session, path, offset, anchor, updated_at) VALUES(?,?,?,?,?,?)`,
		host, "s-old", legacy, 999999, "9:zzzz", 1); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = newStore(t, dbPath) // 다시 연다
	for session, want := range map[string]string{"s-new": "user: 롤백은 이전 태그로 해 줘", "s-old": "user: 옛 세션의 요청"} {
		d, err := Reader{}.Digest(s, host, session)
		if err != nil || len(d.Turns) == 0 || !strings.Contains(d.Text(), want) {
			t.Fatalf("%s: digest %+v %v", session, d, err)
		}
	}
}

// 다른 표현(queries)만 준 찾기도 무엇을 찾았는지 요지에 남는다. query가 있으면 query가 요지다. queries가 글 목록이
// 아니면 없는 것과 같다. 비밀값과 길이는 다른 칸처럼 turn이 가리고 자른다.
func TestDigest_queries만_준_찾기도_요지에_남는다(t *testing.T) {
	for _, c := range []struct{ name, input, want string }{
		{"queries만", `{"queries":["배포 점검","deploy checklist"]}`, "배포 점검 deploy checklist"},
		{"scope와 함께", `{"queries":["배포 점검"],"scope":"all"}`, "배포 점검"},
		{"빈 query", `{"query":" ","queries":["배포 점검"]}`, "배포 점검"},
		{"query가 있으면 query", `{"query":"배포","queries":["deploy"]}`, "배포"},
		{"글 하나", `{"queries":"배포","scope":"all"}`, "배포 all"},
		{"글이 아닌 값", `{"queries":[1,null,{"a":"b"}],"scope":"all"}`, "all"},
		{"섞인 목록", `{"queries":[1,"","배포"],"scope":"all"}`, "배포"},
		{"객체", `{"queries":{"a":"b"},"scope":"all"}`, "all"},
		{"비밀값", `{"queries":["password=hunter2"]}`, "password=[가림]"},
		{"긴 표현", `{"queries":["` + strings.Repeat("가", maxToolRunes) + `"]}`, strings.Repeat("가", maxToolRunes-len("t: ")) + "…"},
	} {
		got := turn(RoleTool, "t: "+toolGist(json.RawMessage(c.input)), time.Time{}, maxToolRunes).Text
		if got != "t: "+c.want {
			t.Errorf("%s: %q, want %q", c.name, got, "t: "+c.want)
		}
	}
}
