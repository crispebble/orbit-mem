package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 정리 재료용 세션 요지(계획 T2·D2·D5c, L-5의 대화 기록 재료). DB에는 쓰지 않고, 읽은 위치 표에서 경로만 찾아 읽은 위치와
// 무관하게 파일을 앞에서부터 읽는다.

func assistantText(text string) []byte { return answerAt(text, "2026-12-11T12:00:02.000Z") }

func toolUse(name string, input map[string]any) []byte {
	return toolAt(name, input, "2026-12-11T12:00:03.000Z")
}

func answerAt(text, stamp string) []byte {
	return line(map[string]any{"type": "assistant", "isSidechain": false, "timestamp": stamp,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "생각은 빼야 한다"},
			map[string]any{"type": "text", "text": text}}}})
}

func toolAt(name string, input map[string]any, stamp string) []byte {
	return line(map[string]any{"type": "assistant", "isSidechain": false, "timestamp": stamp,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu", "name": name, "input": input}}}})
}

func cursorAt(t *testing.T, s *memory.Store, session, path string) {
	t.Helper()
	if ok, err := s.AdvanceTranscript(host, session, nil, memory.TranscriptCursor{Path: path, Offset: 1, Anchor: "1:x"}); err != nil || !ok {
		t.Fatalf("cursor %v %v", ok, err)
	}
}

// minute is the time said gives a line of minute m, as a record writes it and in Unix ms.
func minute(m int) (string, int64) {
	at := now.Add(time.Duration(m-60) * time.Minute)
	return at.Format(time.RFC3339Nano), at.UnixMilli()
}

func ms(m int) int64 { _, at := minute(m); return at }

func answer1(text string, m int) []byte { at, _ := minute(m); return answerAt(text, at) }

func tool1(name, path string, m int) []byte {
	at, _ := minute(m)
	return toolAt(name, map[string]any{"file_path": path}, at)
}

// record writes lines as the record of session s-1 in a new store.
func record(t *testing.T, lines ...[]byte) (*memory.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s-1.jsonl")
	writeLines(t, path, lines...)
	s := testStore(t)
	cursorAt(t, s, "s-1", path)
	return s, path
}

func digestOf(t *testing.T, s *memory.Store, w memory.LearnWindow) memory.LearnDigest {
	t.Helper()
	d, err := Reader{}.Digest(s, host, "s-1", w)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(d.Turns); w.MaxRunes > 0 && len(d.Turns) > 0 && utf8.RuneCount(b) > w.MaxRunes {
		t.Fatalf("turns of %d runes, limit %d", utf8.RuneCount(b), w.MaxRunes)
	}
	return d
}

func wantTurns(t *testing.T, d memory.LearnDigest, want ...string) {
	t.Helper()
	if !slices.Equal(d.Turns, want) {
		t.Fatalf("turns:\n%s\nwant:\n%s", strings.Join(d.Turns, "\n"), strings.Join(want, "\n"))
	}
}

// 요지는 사람 말(요청 훅과 같은 규칙으로 고른 것), 그 앞의 답, 마지막 답, 도구 호출 요지(이름과 입력의 앞부분)를 대화의 차례대로
// 준다. 도구 결과·다른 에이전트 글·작업 알림·생각은 넣지 않고, 비밀값은 가린다. 읽은 위치(이미 읽은 줄)와 무관하다.
func TestDigest_사람_말과_답과_도구_요지를_차례대로_가려_준다(t *testing.T) {
	s, _ := record(t,
		said("배포 전에 시험을 다 돌려 줘 password=hunter2", 1),
		assistantText("네, 시험부터 돌리겠습니다."),
		toolUse("Bash", map[string]any{"command": "export API_KEY=sk-abcdefghijklmnopqrstuvwxyz && go test ./...", "description": "시험"}),
		filler(300),
		userLine(map[string]any{"origin": map[string]any{"kind": "peer"}, "isMeta": true, "message": map[string]any{"role": "user", "content": "다른 에이전트의 보고 글"}}),
		queuedLine(map[string]any{"prompt": "끝나면 결과만 짧게 알려 줘"}, nil),
		toolUse("Edit", map[string]any{"file_path": "/w/app/main.go", "old_string": "a", "new_string": "b"}),
		assistantText("모두 통과했습니다."),
	)
	before, _, _ := s.TranscriptCursor(host, "s-1")
	d := digestOf(t, s, memory.LearnWindow{})
	wantTurns(t, d,
		"U: 배포 전에 시험을 다 돌려 줘 password=[가림]",
		"A: 네, 시험부터 돌리겠습니다.",
		"T: Bash: export API_KEY=[가림] && go test ./...",
		"U: 끝나면 결과만 짧게 알려 줘",
		"T: Edit: /w/app/main.go",
		"A: 모두 통과했습니다.",
	)
	if !d.Readable || !d.Spoke || d.Left || d.Rest != 0 {
		t.Fatalf("digest %+v", d)
	}
	// DB에는 쓰지 않는다.
	if after, _, _ := s.TranscriptCursor(host, "s-1"); after != before {
		t.Fatalf("digest wrote: %+v → %+v", before, after)
	}
}

// 답은 사람의 말 바로 앞의 것(끝 200자)과 마지막 것(앞 600자)만 싣는다. 하나가 둘 다이면 한 줄이다. 도구 요지는 끝의 400자까지다.
func TestDigest_답은_말_앞의_끝과_마지막의_앞만_싣는다(t *testing.T) {
	long := strings.Repeat("가", 1000) + strings.Repeat("나", 1000)
	last := strings.Repeat("다", 1000) + strings.Repeat("라", 1000)
	s, _ := record(t,
		answer1("묻히는 답", 1), answer1(long, 2), said("첫 말", 3), said("이어서 한 말", 4),
		answer1("중간 보고", 5), answer1(last, 6))
	d := digestOf(t, s, memory.LearnWindow{})
	wantTurns(t, d, "A: …"+strings.Repeat("나", 200), "U: 첫 말", "U: 이어서 한 말", "A: "+strings.Repeat("다", 600)+"…")

	s, _ = record(t, answer1(last, 1), said("답이 없는 말", 2))
	wantTurns(t, digestOf(t, s, memory.LearnWindow{}), "A: "+strings.Repeat("다", 600)+"…"+strings.Repeat("라", 200), "U: 답이 없는 말")

	var lines [][]byte
	for i := range 100 {
		lines = append(lines, tool1("Edit", fmt.Sprintf("/w/%s/%02d.go", strings.Repeat("x", 80), i), i+1))
	}
	s, _ = record(t, append(lines, said("말", 200))...)
	d = digestOf(t, s, memory.LearnWindow{})
	total := 0
	for _, turn := range d.Turns[:len(d.Turns)-1] {
		total += utf8.RuneCountInString(strings.TrimPrefix(turn, memory.LearnTurnTool))
	}
	if total > 400 || total < 300 || !strings.HasSuffix(d.Turns[len(d.Turns)-2], "/99.go") {
		t.Fatalf("tool gists of %d runes: %v", total, d.Turns)
	}
}

// 기준 10·16(기록 쪽): 창 밖의 말은 싣지 않고, 창 뒤에 남은 요청의 수를 준다. 창 앞의 답도 첫 말의 앞이면 싣는다. 세션이 더 이어져도
// 같은 창은 같은 요지다.
func TestDigest_창_안의_말만_주고_이어진_세션에서도_같다(t *testing.T) {
	s, path := record(t, said("읽은 말", 1), answer1("읽은 답", 2), said("새 말", 3), answer1("새 답", 4), said("창 뒤의 말", 5))
	w := memory.LearnWindow{After: ms(2), Until: ms(4), MaxRunes: 8000}
	d := digestOf(t, s, w)
	wantTurns(t, d, "A: 읽은 답", "U: 새 말", "A: 새 답")
	if d.Through != ms(4) || d.Left || d.Rest != 1 || !d.Spoke {
		t.Fatalf("digest %+v", d)
	}
	appendBytes(t, path, append(said("더 한 말", 6), '\n'))
	appendBytes(t, path, append(answer1("더 한 답", 7), '\n'))
	again := digestOf(t, s, w)
	wantTurns(t, again, d.Turns...)
	if again.Rest != 2 || again.Through != d.Through {
		t.Fatalf("digest %+v", again)
	}
	// 새 말이 없는 창: 사람이 말한 세션이라는 것은 안다.
	if d := digestOf(t, s, memory.LearnWindow{After: ms(3), Until: ms(4)}); len(d.Turns) != 1 || !d.Spoke || !d.Readable {
		t.Fatalf("digest %+v", d)
	}
}

// 기준 12: 2MB보다 큰 기록에서도 앞에서 한 말까지 모두 나온다. 말은 도구 호출과 결과 사이에 흩어져 있다.
func TestDigest_큰_기록의_앞에서_한_말도_모두_준다(t *testing.T) {
	var lines [][]byte
	var want []string
	for i := range 30 {
		w := fmt.Sprintf("%d번째 말", i)
		want = append(want, memory.LearnTurnUser+w)
		lines = append(lines, said(w, 2*i), tool1("Read", "/w/a.go", 2*i), filler(150_000), answer1("답", 2*i+1))
	}
	s, path := record(t, lines...)
	if st, err := os.Stat(path); err != nil || st.Size() < 4<<20 {
		t.Fatalf("fixture %v %v", st.Size(), err)
	}
	d := digestOf(t, s, memory.LearnWindow{MaxRunes: 8000})
	got := slices.DeleteFunc(slices.Clone(d.Turns), func(turn string) bool { return !strings.HasPrefix(turn, memory.LearnTurnUser) })
	if !slices.Equal(got, want) || d.Left {
		t.Fatalf("%d of %d words, left %v", len(got), len(want), d.Left)
	}
}

// 상한을 넘으면 도구 요지, 오래된 답의 차례로 빠지고 사람의 말은 남는다.
func TestDigest_상한을_넘으면_도구_요지와_오래된_답부터_빠진다(t *testing.T) {
	s, _ := record(t,
		answer1("첫 답 "+strings.Repeat("가", 150), 1), said("첫 말", 2),
		answer1("둘째 답 "+strings.Repeat("나", 150), 3), said("둘째 말", 4), tool1("Edit", "/w/a.go", 5))
	whole := digestOf(t, s, memory.LearnWindow{})
	b, _ := json.Marshal(whole.Turns)
	all := utf8.RuneCount(b)
	if d := digestOf(t, s, memory.LearnWindow{MaxRunes: all}); len(d.Turns) != 5 {
		t.Fatalf("at the limit: %v", d.Turns)
	}
	d := digestOf(t, s, memory.LearnWindow{MaxRunes: all - 1})
	wantTurns(t, d, whole.Turns[:4]...)
	d = digestOf(t, s, memory.LearnWindow{MaxRunes: all - 100})
	wantTurns(t, d, whole.Turns[1:4]...)
	d = digestOf(t, s, memory.LearnWindow{MaxRunes: 60})
	wantTurns(t, d, "U: 첫 말", "U: 둘째 말")
	if d.Left {
		t.Fatalf("every word is given: %+v", d)
	}
}

// 기준 12: 사람의 말만으로 상한을 넘으면 오래된 것부터 주고, 준 데서 이어 읽으면 빠지는 말도 두 번 나오는 말도 없다. 시각이 같은
// 말은 그 경계에서 나뉘지 않는다. 준 데까지를 창으로 다시 청하면 글자까지 같다.
func TestDigest_말이_상한을_넘으면_준_데서_이어지고_빠지는_말이_없다(t *testing.T) {
	var lines [][]byte
	var want []string
	for i := range 60 {
		w := fmt.Sprintf("%02d ", i) + strings.Repeat("말", 400)
		want = append(want, memory.LearnTurnUser+w)
		lines = append(lines, answer1("답", i/4), said(w, i/4)) // 네 마디씩 같은 시각
	}
	s, _ := record(t, lines...)
	var got []string
	after, rounds := int64(0), 0
	for {
		rounds++
		d := digestOf(t, s, memory.LearnWindow{After: after, Until: ms(100), MaxRunes: 8000})
		words := 0
		for _, turn := range d.Turns {
			if strings.HasPrefix(turn, memory.LearnTurnUser) {
				got = append(got, turn)
				words++
			}
		}
		if words%4 != 0 {
			t.Fatalf("round %d split words of one time: %d", rounds, words)
		}
		if d.Rest != len(want)-len(got) || d.Left != (d.Rest > 0) {
			t.Fatalf("round %d: rest %d left %v after %d words", rounds, d.Rest, d.Left, len(got))
		}
		if again := digestOf(t, s, memory.LearnWindow{After: after, Until: d.Through, MaxRunes: 8000}); !slices.Equal(again.Turns, d.Turns) || again.Left {
			t.Fatalf("round %d: the window given is not the same digest", rounds)
		}
		if !d.Left {
			break
		}
		after = d.Through
	}
	if rounds != 4 || !slices.Equal(got, want) {
		t.Fatalf("%d rounds, %d of %d words", rounds, len(got), len(want))
	}
}

// 한 시각의 말이 혼자서 상한을 넘으면 줄여서라도 모두 준다: 멈춰 서지 않는다.
func TestDigest_한_시각의_말이_상한을_넘으면_줄여_모두_준다(t *testing.T) {
	var lines [][]byte
	for i := range 30 {
		lines = append(lines, said(fmt.Sprintf("%02d ", i)+strings.Repeat("말", 450), 1))
	}
	s, _ := record(t, append(lines, said("다음 말", 2))...)
	d := digestOf(t, s, memory.LearnWindow{Until: ms(9), MaxRunes: 8000})
	if len(d.Turns) != 30 || d.Through != ms(1) || !d.Left || d.Rest != 1 || !strings.HasPrefix(d.Turns[29], "U: 29 말") {
		t.Fatalf("%d turns through %d left %v", len(d.Turns), d.Through, d.Left)
	}
	d = digestOf(t, s, memory.LearnWindow{After: d.Through, Until: ms(9), MaxRunes: 8000})
	wantTurns(t, d, "U: 다음 말")
}

// 시각을 읽을 수 없는 줄은 앞줄의 시각으로 본다. 앞줄이 고르지 않는 줄(도구 결과)이어도 그 줄의 시각이다.
func TestDigest_시각이_없는_줄은_앞줄의_시각이다(t *testing.T) {
	bare := func(text string) []byte {
		return userLine(map[string]any{"timestamp": "어제", "message": map[string]any{"role": "user", "content": text}})
	}
	at, _ := minute(5)
	result := line(map[string]any{"type": "user", "timestamp": at, "toolUseResult": "x", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t", "content": "결과"}}}})
	s, _ := record(t, bare("맨 앞의 말"), said("첫 말", 1), result, bare("시각 없는 말"), said("다음 말", 7))
	d := digestOf(t, s, memory.LearnWindow{Until: ms(4)})
	wantTurns(t, d, "U: 맨 앞의 말", "U: 첫 말")
	d = digestOf(t, s, memory.LearnWindow{After: ms(4), Until: ms(5)})
	wantTurns(t, d, "U: 시각 없는 말")
	d = digestOf(t, s, memory.LearnWindow{After: ms(5), Until: ms(9)})
	wantTurns(t, d, "U: 다음 말")
}

// 작업 도중 보낸 말의 시각은 보낸 때가 아니라 기록에 쓰인 때다: 그 사이에 읽은 정리는 이 말을 보지 못했다.
func TestDigest_작업_도중_보낸_말은_쓰인_때의_말이다(t *testing.T) {
	sent, _ := minute(1)
	written, _ := minute(30)
	s, _ := record(t, queuedLine(map[string]any{"prompt": "끼어든 말", "timestamp": sent}, map[string]any{"timestamp": written}))
	d := digestOf(t, s, memory.LearnWindow{After: ms(10), Until: ms(40)})
	wantTurns(t, d, "U: 끼어든 말")
}

// 사람의 말이 없는 기록은 마지막 답과 도구 요지만 주고 그렇다고 말한다. 기록이 없거나, 비었거나, 기록의 꼴이 아니면 읽을 수 없는 것이다.
func TestDigest_말이_없는_기록과_읽을_수_없는_기록을_가른다(t *testing.T) {
	s, _ := record(t, filler(300), tool1("Edit", "/w/a.go", 1), answer1("다 했습니다", 2))
	d := digestOf(t, s, memory.LearnWindow{})
	wantTurns(t, d, "T: Edit: /w/a.go", "A: 다 했습니다")
	if d.Spoke || !d.Readable {
		t.Fatalf("digest %+v", d)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"empty": "", "text": "글일 뿐이다\n", "half": `{"type":"user"`} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cursorAt(t, s, name, path)
	}
	cursorAt(t, s, "gone", filepath.Join(dir, "gone.jsonl"))
	for _, session := range []string{"none", "gone", "empty", "text", "half"} {
		d, err := Reader{}.Digest(s, host, session, memory.LearnWindow{})
		if err != nil || d.Readable || d.Spoke || len(d.Turns) != 0 {
			t.Errorf("%s: %+v %v", session, d, err)
		}
	}
}

// 읽지 못한 기록을 없는 기록으로 답하지 않는다: 파일이 없거나, 일반 파일이 아니거나, 비었을 때만 기록이 없는 것이고 나머지는 오류다.
func TestDigest_열지_못한_기록은_오류다(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens every file")
	}
	for name, lock := range map[string]func(path string) string{
		"파일을 열 권한이 없다":   func(path string) string { return path },
		"폴더에 들어갈 권한이 없다": filepath.Dir,
	} {
		t.Run(name, func(t *testing.T) {
			s, path := record(t, said("말", 1))
			locked := lock(path)
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(locked, 0o700) })
			if d, err := (Reader{}).Digest(s, host, "s-1", memory.LearnWindow{}); err == nil {
				t.Errorf("digest %+v without an error", d)
			}
			if said, err := (Reader{}).Said(s, host, "s-1", "말"); err == nil || said {
				t.Errorf("said %v %v", said, err)
			}
			os.Chmod(locked, 0o700)
			wantTurns(t, digestOf(t, s, memory.LearnWindow{}), "U: 말")
		})
	}
}

// 인용 대조는 창과 상한에 매이지 않는다: 그 세션에서 사람이 한 말이면 언제 한 말이든, 요지가 자른 뒤쪽이든 받는다. 답·도구 결과의
// 글과 한 적 없는 말은 받지 않는다.
func TestSaid_그_세션에서_한_말이면_언제_한_말이든_받는다(t *testing.T) {
	long := strings.Repeat("가", 600) + " 끝에 한 말"
	s, _ := record(t, said("처음에   한\n말", 1), said(long, 2), answer1("답에만 있는 글", 3), filler(3<<20), said("password=hunter2 로 해", 4), said("마지막 말", 5))
	for quote, want := range map[string]bool{
		"처음에 한 말": true, "처음에   한 말": true, "끝에 한 말": true, "마지막": true, "password=[가림] 로 해": true,
		strings.Repeat("가", 500) + "…": true, "답에만 있는 글": false, "한 적 없는 말": false, "": false, " ": false,
	} {
		got, err := Reader{}.Said(s, host, "s-1", quote)
		if err != nil || got != want {
			t.Errorf("%.40q: %v %v, want %v", quote, got, err, want)
		}
	}
	if got, err := (Reader{}).Said(s, host, "none", "처음에 한 말"); err != nil || got {
		t.Errorf("unknown session: %v %v", got, err)
	}
}

// reopened are the lines the host adds at minute m when a session is opened again: none of them is a word of anyone.
func reopened(m int) [][]byte {
	at, _ := minute(m)
	return [][]byte{
		userLine(map[string]any{"timestamp": at, "isMeta": true, "origin": nil, "message": map[string]any{"role": "user", "content": "Continue from where you left off."}}),
		line(map[string]any{"type": "assistant", "timestamp": at, "message": map[string]any{"role": "assistant", "model": "<synthetic>",
			"content": []any{map[string]any{"type": "text", "text": "No response requested."}}}}),
	}
}

// 호스트가 답의 꼴로 적은 줄은 요지에도 답으로 실리지 않는다: 근거의 때(SpokeAt)와 같은 것을 말로 친다.
func TestDigest_다시_열_때_붙은_줄은_답이_아니다(t *testing.T) {
	s, _ := record(t, slices.Concat([][]byte{said("말", 1), answer1("답", 2)}, reopened(5), [][]byte{said("이어 한 말", 6)}, reopened(8))...)
	wantTurns(t, digestOf(t, s, memory.LearnWindow{}), "U: 말", "A: 답", "U: 이어 한 말")
}

// ranInside is the line the host writes at minute m for a tool call that ran inside another one (REPL): a real call, in a line of
// the host's own.
func ranInside(name, path string, m int) []byte {
	at, _ := minute(m)
	return line(map[string]any{"type": "assistant", "isVirtual": true, "ranByToolUseId": "tu", "timestamp": at, "message": map[string]any{"role": "assistant", "model": "<synthetic>",
		"content": []any{map[string]any{"type": "text", "text": "호스트가 적은 글"}, map[string]any{"type": "tool_use", "id": "in", "name": name, "input": map[string]any{"file_path": path}}}}})
}

func TestDigest_다른_도구_안에서_실행한_호출도_실린다(t *testing.T) {
	s, _ := record(t, said("고쳐 줘", 1), tool1("REPL", "/w/run.js", 2), ranInside("Edit", "/w/config.go", 3))
	wantTurns(t, digestOf(t, s, memory.LearnWindow{}), "U: 고쳐 줘", "T: REPL: /w/run.js", "T: Edit: /w/config.go")
}

// 근거의 때는 끝으로 삼은 시각까지 사람이나 AI가 마지막으로 말한 줄의 것이다. 말이 아닌 줄은 언제 붙어도 때를 옮기지 않는다.
func TestSpokeAt_끝까지의_마지막_말의_때다(t *testing.T) {
	system := func(m int) []byte {
		at, _ := minute(m)
		return line(map[string]any{"type": "system", "subtype": "informational", "content": "다시 열었다", "timestamp": at})
	}
	timed := func(m int, fields map[string]any) []byte {
		fields["timestamp"], _ = minute(m)
		return userLine(fields)
	}
	untimed := func(l []byte) []byte {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "timestamp")
		return line(m)
	}
	side := func(m int) []byte {
		at, _ := minute(m)
		return line(map[string]any{"type": "assistant", "isSidechain": true, "timestamp": at,
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "서브에이전트의 답"}}}})
	}
	thinking := func(m int) []byte {
		at, _ := minute(m)
		return line(map[string]any{"type": "assistant", "timestamp": at,
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "생각"}, map[string]any{"type": "text", "text": " "}}}})
	}
	for name, c := range map[string]struct {
		lines [][]byte
		want  int64
	}{
		"세션을 다시 열기만 했다":          {append([][]byte{said("말", 1), answer1("답", 2)}, reopened(5)...), ms(2)},
		"다른 도구 안에서 실행한 호출로 끝난다":  {append([][]byte{said("말", 1), tool1("REPL", "/w/run.js", 2), ranInside("Edit", "/w/config.go", 3)}, reopened(5)...), ms(3)},
		"생각만 적힌 줄이 붙었다":          {[][]byte{said("말", 1), answer1("답", 2), thinking(5)}, ms(2)},
		"사람의 말로 끝난다":             {[][]byte{answer1("답", 1), said("말", 2)}, ms(2)},
		"답으로 끝난다":                {[][]byte{said("말", 1), answer1("답", 2)}, ms(2)},
		"도구 호출로 끝난다":             {[][]byte{said("말", 1), tool1("Edit", "/w/a.go", 2)}, ms(2)},
		"말이 아닌 줄이 붙었다":           {[][]byte{said("말", 1), answer1("답", 2), system(5), side(6), timed(7, map[string]any{"isMeta": true})}, ms(2)},
		"끝 뒤에 말이 이어졌다":           {[][]byte{said("말", 1), answer1("답", 2), said("새 말", 11), answer1("새 답", 12)}, ms(2)},
		"끝과 같은 때의 말":             {[][]byte{said("말", 1), answer1("답", 10)}, ms(10)},
		"마지막 말에 때가 없다":           {[][]byte{said("말", 1), untimed(answer1("답", 2))}, 0},
		"때가 없는 말 뒤에 때가 있는 말이 온다": {[][]byte{untimed(said("말", 1)), answer1("답", 2)}, ms(2)},
		"끝 뒤에 이어진 말에 때가 없다":      {[][]byte{said("말", 1), said("새 말", 11), untimed(answer1("새 답", 12))}, ms(1)},
		"모두 끝 뒤의 말이다":            {[][]byte{said("말", 11)}, 0},
		"말이 없다":                  {[][]byte{system(1)}, 0},
		"다른 호스트의 기록이다": {[][]byte{ // Codex의 줄
			line(map[string]any{"timestamp": "2026-12-11T12:00:00.000Z", "type": "session_meta", "payload": map[string]any{"id": "s-1", "originator": "codex_cli_rs"}}),
			line(map[string]any{"timestamp": "2026-12-11T12:00:01.000Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "human answers"}}}}),
			line(map[string]any{"timestamp": "2026-12-11T12:00:02.000Z", "type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "답"}}}}),
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, path := record(t, c.lines...)
			if err := os.Chtimes(path, now.Add(time.Hour), now.Add(time.Hour)); err != nil { // 파일의 때는 쓰지 않는다
				t.Fatal(err)
			}
			if got, err := (Reader{}).SpokeAt(s, host, "s-1", ms(10)); err != nil || got != c.want {
				t.Fatalf("%d %v, want %d", got, err, c.want)
			}
		})
	}
	s, path := record(t, said("말", 1))
	if got, err := (Reader{}).SpokeAt(s, host, "none", ms(10)); err != nil || got != 0 {
		t.Fatalf("경로를 모르는 세션(Codex의 세션이 그렇다): %d %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, err := (Reader{}).SpokeAt(s, host, "s-1", ms(10)); err != nil || got != 0 {
		t.Fatalf("없어진 기록: %d %v", got, err)
	}
}

func TestChangedAt_기록_파일이_바뀐_때다(t *testing.T) {
	s, path := record(t, said("말", 1))
	at := time.UnixMilli(1_700_000_000_123)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	if got, err := (Reader{}).ChangedAt(s, host, "s-1"); err != nil || got != at.UnixMilli() {
		t.Fatalf("changed at %d %v", got, err)
	}
	if got, err := (Reader{}).ChangedAt(s, host, "none"); err != nil || got != 0 {
		t.Fatalf("unknown session: %d %v", got, err)
	}
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := (Reader{}).ChangedAt(s, host, "s-1"); err != nil || got != 0 {
		t.Fatalf("빈 파일은 기록이 아니다: %d %v", got, err)
	}
}

// AC-31: 이전 뒤의 새 세션에서도 정리 재료의 대화 요지가 비어 있지 않다. 요지는 읽은 위치 표에서 경로만 찾는다: 훅이 남긴 경로로도,
// 옛 버전이 남긴 믿을 수 없는 위치·앵커를 가진 줄로도 파일을 읽는다(P-6).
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
	for session, want := range map[string]string{"s-new": "U: 롤백은 이전 태그로 해 줘", "s-old": "U: 옛 세션의 요청"} {
		d, err := Reader{}.Digest(s, host, session, memory.LearnWindow{})
		if err != nil || len(d.Turns) == 0 || d.Turns[0] != want {
			t.Fatalf("%s: digest %+v %v", session, d, err)
		}
	}
}

// 줄을 하나씩 읽는다: 버퍼보다 긴 줄과 빈 줄이 섞여도 자리가 맞고, 쓰는 중인 마지막 줄은 주지 않으며, 도중에 짧아진 파일은 오류다.
func TestEachLine_온전한_줄만_자리와_함께_준다(t *testing.T) {
	long := strings.Repeat("x", 600<<10)
	text := "a\n\n" + long + "\nb\n쓰는 중"
	r := strings.NewReader(text)
	var got []string
	err := eachLine(r, 0, int64(len(text)), func(l []byte, start, end int64) error {
		if text[start:end] != string(l)+"\n" {
			t.Errorf("line of %d bytes at [%d, %d)", len(l), start, end)
		}
		got = append(got, string(l))
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"a", long, "b"}) {
		t.Fatalf("%d lines %v", len(got), err)
	}
	if err := eachLine(r, 0, int64(len(text))+10, func([]byte, int64, int64) error { return nil }); err == nil {
		t.Fatal("a file that ends early must be an error")
	}
}

// 다른 표현(queries)만 준 찾기도 무엇을 찾았는지 요지에 남는다. query가 있으면 query가 요지다. queries가 글 목록이
// 아니면 없는 것과 같다. 비밀값과 길이는 다른 칸처럼 가리고 자른다.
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
		got := clip(folded("t: "+toolGist(json.RawMessage(c.input))), maxToolRunes)
		if got != "t: "+c.want {
			t.Errorf("%s: %q, want %q", c.name, got, "t: "+c.want)
		}
	}
}
