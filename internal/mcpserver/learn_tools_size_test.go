package mcpserver

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/transcript"
)

// 호스트는 약 5만 자를 넘는 도구 응답을 파일로 저장하고, 정리 에이전트에는 그 파일을 열 도구가 없다. 그래서 응답의 content
// 글자 수가 늘 한도 안이어야 한다. 이 시험들은 한글 중심의 큰 재료로 그 글자 수를 잰다.

// bigDigestReader gives every session a digest of Korean words: a long prompt, reply and tool gist.
type bigDigestReader struct{}

func (bigDigestReader) CatchUp(*memory.Store, string, string) (bool, error) { return false, nil }

func (bigDigestReader) Digest(_ *memory.Store, _, session string) (transcript.Digest, error) {
	long := strings.Repeat("가나다라마바사 ", 150)
	return transcript.Digest{Session: session, Turns: []transcript.Turn{
		{Role: transcript.RoleUser, Text: session + " " + long},
		{Role: transcript.RoleAssistant, Text: long},
		{Role: transcript.RoleTool, Text: "Edit " + long},
	}}, nil
}

// addSessions makes the env hold n human sessions in all.
func (e *learnEnv) addSessions(n int) {
	e.t.Helper()
	for i := len(e.sessions); i < n; i++ {
		id := fmt.Sprintf("sess-%d", i)
		at := e.now.Add(-time.Hour - time.Duration(n-i)*time.Minute).UnixMilli()
		if err := e.s.RecordActivity(memory.ActivityEvent{Kind: memory.ActivityPrompt, Host: learnTestHost, Session: id, Prompt: "요청 " + id, At: at}); err != nil {
			e.t.Fatal(err)
		}
		e.sessions = append(e.sessions, id)
	}
}

func TestLearnTools_큰_재료도_응답_content가_4만5천_자_이하이다(t *testing.T) {
	e := newLearnEnv(t, Options{Host: learnTestHost, Session: "main", Transcript: bigDigestReader{}})
	e.addSessions(60)
	tk := e.ticket()
	res := e.call("memory_learn_material", map[string]any{"ticket": tk})
	if res.IsError {
		t.Fatalf("material: %s", text(res))
	}
	n := utf8.RuneCountInString(text(res))
	t.Logf("응답 content %d자", n)
	if n > 45000 {
		t.Fatalf("응답 content %d자: 호스트가 파일로 저장해 에이전트가 읽지 못하는 크기입니다", n)
	}
	m, _ := e.material(tk)
	if m.DroppedSessions == 0 || len(m.Sessions) == 0 {
		t.Fatalf("상한에 걸려 오래된 세션이 빠져야 합니다: dropped %d kept %d", m.DroppedSessions, len(m.Sessions))
	}
}

// 재료 상한 계산이 어긋나도(여기서는 응답 한도를 재료 상한보다 낮춰) 응답이 한도 안으로 다시 만들어진다.
func TestLearnTools_응답이_한도를_넘으면_재료를_더_줄여_한도_안으로_다시_만든다(t *testing.T) {
	old := learnResponseMaxRunes
	learnResponseMaxRunes = 30000
	t.Cleanup(func() { learnResponseMaxRunes = old })
	e := newLearnEnv(t, Options{Host: learnTestHost, Session: "main", Transcript: bigDigestReader{}})
	e.addSessions(60)
	tk := e.ticket()
	res := e.call("memory_learn_material", map[string]any{"ticket": tk})
	if res.IsError {
		t.Fatalf("material: %s", text(res))
	}
	n := utf8.RuneCountInString(text(res))
	if n > 30000 {
		t.Fatalf("응답 content %d자가 한도 30000을 넘습니다", n)
	}
	m, _ := e.material(tk)
	if m.DroppedSessions == 0 || m.DroppedSessions+len(m.Sessions) != 60 {
		t.Fatalf("dropped %d kept %d", m.DroppedSessions, len(m.Sessions))
	}
	// 남은 것은 가장 최근 세션들이다(자르는 방향이 같다).
	if last := m.Sessions[len(m.Sessions)-1]; last.Session != e.sessions[59] {
		t.Fatalf("마지막 세션 %s", last.Session)
	}
}
