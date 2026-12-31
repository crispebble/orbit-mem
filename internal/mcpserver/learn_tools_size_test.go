package mcpserver

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 호스트는 약 5만 자를 넘는 도구 응답을 파일로 저장하고, 정리 에이전트에는 그 파일을 열 도구가 없다. 그래서 응답의 content
// 글자 수가 늘 한도 안이어야 한다. 이 시험들은 한글 중심의 큰 재료로 그 글자 수를 잰다.

// bigDigestReader gives every session one digest of Korean words, as long as the window allows.
type bigDigestReader struct{}

func (bigDigestReader) Digest(_ *memory.Store, _, session string, w memory.LearnWindow) (memory.LearnDigest, error) {
	word := memory.LearnTurnUser + session + " " + strings.Repeat("가나다라마바사 ", 60)
	d := memory.LearnDigest{Through: w.Until, Readable: true, Spoke: true}
	for n := 0; n+utf8.RuneCountInString(word)+3 < w.MaxRunes; n += utf8.RuneCountInString(word) + 3 {
		d.Turns = append(d.Turns, word)
	}
	return d, nil
}

func (bigDigestReader) Said(*memory.Store, string, string, string) (bool, error) { return false, nil }

func (bigDigestReader) SpokeAt(*memory.Store, string, string, int64) (int64, error) { return 0, nil }

func (bigDigestReader) ChangedAt(*memory.Store, string, string) (int64, error) { return 0, nil }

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

func TestLearnTools_큰_재료도_쪽마다_응답_content가_4만5천_자_이하이다(t *testing.T) {
	e := newLearnEnv(t, Options{Host: learnTestHost, Session: "main", Transcript: bigDigestReader{}})
	e.addSessions(60)
	tk := e.ticket()
	seen := map[string]bool{}
	for page := 1; page <= memory.DefaultLearnPages+1; page++ {
		res := e.call("memory_learn_material", map[string]any{"ticket": tk, "page": page})
		if res.IsError {
			t.Fatalf("material: %s", text(res))
		}
		if n := utf8.RuneCountInString(text(res)); n > 45000 {
			t.Fatalf("%d쪽 응답 content %d자: 호스트가 파일로 저장해 에이전트가 읽지 못하는 크기입니다", page, n)
		}
		m := decodeMaterial(t, res)
		if m.Page != page || m.More != (page < memory.DefaultLearnPages) || (len(m.Sessions) > 0) != (page <= memory.DefaultLearnPages) {
			t.Fatalf("%d쪽: page %d more %v 세션 %d", page, m.Page, m.More, len(m.Sessions))
		}
		for _, ss := range m.Sessions {
			if seen[ss.Session] {
				t.Fatalf("%s가 두 쪽에 나왔습니다", ss.Session)
			}
			seen[ss.Session] = true
		}
	}
	// 오래 기다린 세션부터 실린다(addSessions가 더한 것이 처음 다섯보다 앞선다).
	for _, id := range e.sessions[memory.LearnMinSessions:][:len(seen)] {
		if !seen[id] {
			t.Fatalf("%d개를 실었는데 %s가 빠졌습니다", len(seen), id)
		}
	}
}

// 응답 한도가 재료 상한보다 낮으면(여기서는 한도를 낮춰, 껍데기가 재료의 자리를 쓰게) 재료를 처음부터 그 안에서 만든다: 준 것으로 적힌
// 세션은 모두 응답에 있다.
func TestLearnTools_응답_한도가_낮으면_재료를_그_안에서_만들고_실은_것만_적는다(t *testing.T) {
	old := learnResponseMaxRunes
	learnResponseMaxRunes = 30000
	t.Cleanup(func() { learnResponseMaxRunes = old })
	for name, o := range map[string]Options{
		"기록이 있을 때": {Host: learnTestHost, Session: "main", Transcript: bigDigestReader{}},
		"기록이 없을 때": {},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLearnEnv(t, o)
			e.addSessions(400)
			res := e.call("memory_learn_material", map[string]any{"ticket": e.ticket()})
			if res.IsError {
				t.Fatalf("material: %s", text(res))
			}
			if n := utf8.RuneCountInString(text(res)); n > 30000 || n < 20000 {
				t.Fatalf("응답 content %d자, 한도 30000", n)
			}
			m := decodeMaterial(t, res)
			var given int
			if err := e.s.DB().QueryRow(`SELECT COUNT(*) FROM learn_reads WHERE page=1`).Scan(&given); err != nil {
				t.Fatal(err)
			}
			if given != len(m.Sessions) || given == 0 {
				t.Fatalf("준 것으로 적은 세션 %d, 응답의 세션 %d", given, len(m.Sessions))
			}
		})
	}
}
