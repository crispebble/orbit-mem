package inject

// 어긋남·알림 표시(명세 C-2·C-5·C-6·C-8): 어긋남이 있는 기억 줄에만 새 사실을 나란히 붙이고, 확인 지시는 자동 모드가 꺼져 있을 때
// 세션마다 쌍마다 한 번이다. 자동 대체 알림 줄과 넘어간 어긋남 개수 줄은 0건이면 없다.

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const (
	conflictOldTitle = "배포는 금요일 오후에만 한다"
	conflictNewTitle = "배포는 화요일 오전에 한다"
	conflictPrompt   = "금요일 오후 배포 일정을 알려 줘"
	askMark          = "사용자에게 한 번 확인"
	sideMark         = "어긋나는 새 사실"
)

// conflictPair saves a user's fact and a session-learned fact on its topic: the save leaves them as a conflict.
func conflictPair(t *testing.T, s *memory.Store, tools ...string) (old, nw memory.Memory) {
	t.Helper()
	old, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: conflictOldTitle, Body: "릴리스는 금요일 오후 배포 창에서만 나간다", Topic: "배포 일정", Scope: here, Tools: tools,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: conflictOldTitle}})
	if err != nil {
		t.Fatal(err)
	}
	nw, rep, err := s.SaveWith(memory.SaveInput{Kind: memory.KindFact, Title: conflictNewTitle, Body: "오전 배포 창으로 바뀌었다", Topic: "배포 일정", Scope: here,
		// 새 쪽은 믿을 수 없는 출처(웹 글)다: 주제 자리를 차지하지 않는다. 믿을 수 있는 새 저장은 같은 자리의 옛 값을 대체한다(최신이
		// 이긴다, memory/seat.go).
		// supersedes로 지목해도 쓰기 규칙 표가 믿을 수 있는 옛 기억의 대체를 막아 어긋남 표시로 남는다(저장이 어긋남을 남기는 유일한 길).
		Who: memory.Who{Actor: memory.ActorAI}, Source: memory.Source{Kind: memory.SourceSession, Ref: "s", Trust: memory.TrustUntrusted},
		Supersedes: []string{old.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Conflicts) != 1 || rep.Conflicts[0] != old.ID {
		t.Fatalf("어긋남이 남지 않았습니다: %+v", rep)
	}
	return old, nw
}

// lineOf is the recall line that names id (a line starting with "- "), with the lines indented under it.
func lineOf(text, id string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "- ") && strings.Contains(l, id) {
			out := l
			for _, next := range lines[i+1:] {
				if !strings.HasPrefix(next, "  ") {
					break
				}
				out += "\n" + next
			}
			return out
		}
	}
	return ""
}

func TestRecallLine_어긋남이_있으면_새_사실을_나란히_보인다(t *testing.T) {
	s := store(t)
	old, nw := conflictPair(t, s)
	got := PromptInjectionFor(s, autoModeOff(), here, conflictPrompt, "claude", "A", Options{})
	line := lineOf(got.Text, old.ID)
	want := sideMark + ": 「" + conflictNewTitle + "」(" + nw.ID + ")"
	if !strings.Contains(line, want) {
		t.Fatalf("옛 기억 줄에 새 사실이 없습니다 (%q):\n%s", want, got.Text)
	}
	if nl := lineOf(got.Text, nw.ID); strings.Contains(nl, sideMark) {
		t.Fatalf("새 쪽 줄에는 붙지 않습니다:\n%s", got.Text)
	}
}

func TestRecallLine_자동_모드_켬이면_확인_지시가_없다(t *testing.T) {
	s := store(t)
	old, nw := conflictPair(t, s, "Bash")
	cfg := autoModeOff()
	cfg.AutoMode = true
	SessionBundle(s, cfg, here, "claude", "A")
	got := PromptInjectionFor(s, cfg, here, conflictPrompt, "claude", "A", Options{})
	line := lineOf(got.Text, old.ID)
	if !strings.Contains(line, sideMark+": 「"+conflictNewTitle+"」("+nw.ID+")") || strings.Contains(line, askMark) {
		t.Fatalf("켬: 나란히는 보이고 지시는 없어야 합니다:\n%s", got.Text)
	}
	tool := ToolInjection(s, cfg, here, "claude", "A", "Bash", "")
	if !strings.Contains(tool.Text, sideMark) || strings.Contains(tool.Text, askMark) {
		t.Fatalf("도구 줄:\n%s", tool.Text)
	}
}

func TestRecallLine_어긋남_없는_기억에는_아무것도_붙지_않는다(t *testing.T) {
	s := store(t)
	conflictPair(t, s)
	plain, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "점검은 월요일 새벽에 한다", Body: "정기 점검 창", Topic: "점검 일정", Scope: here,
		Tools: []string{"Bash"}, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "점검은 월요일 새벽에 한다"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := autoModeOff()
	req := PromptInjectionFor(s, cfg, here, "월요일 새벽 점검 일정을 알려 줘", "claude", "A", Options{})
	line := lineOf(req.Text, plain.ID)
	if line == "" || strings.Contains(line, sideMark) || strings.Contains(line, askMark) {
		t.Fatalf("어긋남 없는 줄:\n%s", req.Text)
	}
	tool := ToolInjection(s, cfg, here, "claude", "B", "Bash", "")
	if !strings.Contains(tool.Text, plain.ID) || strings.Contains(tool.Text, sideMark) || strings.Contains(tool.Text, askMark) {
		t.Fatalf("도구 줄:\n%s", tool.Text)
	}
}

func TestRecallLine_사용자_말로_정하면_표시가_사라진다(t *testing.T) {
	s := store(t)
	old, nw := conflictPair(t, s)
	body := "사용자가 확인한 본문"
	if _, err := s.Update(memory.UpdateInput{ID: nw.ID, Body: &body, Who: memory.Who{Actor: memory.ActorAI, UserQuote: "화요일이 맞아"},
		Sources: []memory.Source{{Kind: memory.SourceQuote, Excerpt: "화요일이 맞아"}}}); err != nil {
		t.Fatal(err)
	}
	got := PromptInjectionFor(s, autoModeOff(), here, conflictPrompt, "claude", "A", Options{})
	if strings.Contains(lineOf(got.Text, old.ID), sideMark) {
		t.Fatalf("풀린 어긋남이 남았습니다:\n%s", got.Text)
	}
}

// verifiedReplace saves a user's fact and a checked fact, and replaces the first by the second as an automatic change
// that names the new memory (an auto supersede kept in the ledger): the kind of line the auto mode of before 2판 wrote.
// Saves no longer write such lines, but a database keeps them and the session start still tells them.
func verifiedReplace(t *testing.T, s *memory.Store, topic string) (old, nw memory.Memory) {
	t.Helper()
	return autoReplaceIn(t, s, here, topic)
}

// autoReplaceIn is verifiedReplace in scope.
func autoReplaceIn(t *testing.T, s *memory.Store, scope, topic string) (old, nw memory.Memory) {
	t.Helper()
	old, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "빌드는 make all로 한다 " + topic, Topic: topic, Scope: scope,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "빌드는 make all로 한다 " + topic}})
	if err != nil {
		t.Fatal(err)
	}
	// 새 쪽은 다른 주제로 저장해 자리로는 대체하지 않고, 자동 변경(제안 + 원장 줄)이 대체하게 한다.
	nw, err = s.Save(memory.SaveInput{Kind: memory.KindFact, Title: "빌드는 go build로 한다 " + topic, Topic: topic + " 새 판", Scope: scope,
		Who:    memory.Who{Actor: memory.ActorAI},
		Source: memory.Source{Kind: memory.SourceVerification, Ref: "/repo/Makefile", Excerpt: "build: go build ./...", Rechecked: true}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.AutoApply(memory.AutoInput{Kind: memory.ProposalSupersede, Title: "자동 대체: " + old.Title + " → " + nw.Title,
		MemoryIDs: []string{old.ID, nw.ID}, Payload: memory.Payload{Actor: memory.ActorAI, NewID: nw.ID}, Who: memory.Who{Actor: memory.ActorAI}})
	if err != nil || res.LedgerID == "" {
		t.Fatalf("자동 대체가 일어나지 않았습니다: %v %+v", err, res)
	}
	if nw, err = s.Get(nw.ID); err != nil {
		t.Fatal(err)
	}
	return old, nw
}

func TestSessionStart_자동_대체_알림은_한_번만_나온다(t *testing.T) {
	s := store(t)
	old, nw := verifiedReplace(t, s, "빌드 명령")
	cfg := autoModeOff()
	want := "사용자 말 사실 1건을 검증된 사실로 바꿨다: 「" + old.Title + "」 → 「" + nw.Title + "」"
	first := SessionBundleWith(s, cfg, here, "claude", "A", nil)
	if !strings.Contains(first.Text, want) {
		t.Fatalf("알림이 없습니다 (%q):\n%s", want, first.Text)
	}
	// 같은 세션을 이어받으면 같은 글이고, 다른 새 세션에는 다시 나오지 않는다.
	if resumed := SessionBundleWith(s, cfg, here, "claude", "A", nil); resumed.Text != first.Text {
		t.Fatalf("이어받은 묶음이 달라졌습니다:\n%s", resumed.Text)
	}
	if next := SessionBundleWith(s, cfg, here, "claude", "B", nil); strings.Contains(next.Text, "검증된 사실로 바꿨다") {
		t.Fatalf("알린 뒤 다시 나왔습니다:\n%s", next.Text)
	}
	// 새로 자동 대체되면 그것만 나온다.
	later(s, time.Minute)
	old2, nw2 := verifiedReplace(t, s, "시험 명령")
	third := SessionBundleWith(s, cfg, here, "claude", "C", nil)
	if !strings.Contains(third.Text, "「"+old2.Title+"」 → 「"+nw2.Title+"」") || strings.Contains(third.Text, old.Title) {
		t.Fatalf("새 대체만 나와야 합니다:\n%s", third.Text)
	}
}

func TestSessionStart_자동_대체_알림은_요청과_도구_경로에서_표시를_쓰지_않는다(t *testing.T) {
	s := store(t)
	verifiedReplace(t, s, "빌드 명령")
	cfg := autoModeOff()
	// 묶음이 없는 세션의 요청 회상은 세션 시작이 넣을 것을 가늠하려 세션 시작 글을 만들지만 알림 표시는 쓰지 않는다.
	PromptInjectionFor(s, cfg, here, "빌드 명령을 알려 줘", "claude", "", Options{})
	SessionStart(s, cfg, here)
	SessionStartInjection(s, cfg, here)
	ToolInjection(s, cfg, here, "claude", "A", "Bash", "")
	if at := s.AutoNoticeAt(here); at != 0 {
		t.Fatalf("세션 시작 밖에서 표시를 썼습니다: %d", at)
	}
	if first := SessionBundleWith(s, cfg, here, "claude", "A", nil); !strings.Contains(first.Text, "검증된 사실로 바꿨다") {
		t.Fatalf("세션 시작에는 나와야 합니다:\n%s", first.Text)
	}
	if s.AutoNoticeAt(here) == 0 {
		t.Fatal("세션 시작이 표시를 쓰지 않았습니다")
	}
}

func TestSessionStart_넘어간_어긋남_개수_줄은_0건이면_없다(t *testing.T) {
	const countMark = "묻지 않고 넘어간 어긋남"
	s := store(t)
	on := config.Default()
	on.AutoMode = true
	if text := SessionBundleWith(s, on, here, "claude", "A", nil).Text; strings.Contains(text, countMark) {
		t.Fatalf("0건인데 줄이 있습니다:\n%s", text)
	}
	conflictPair(t, s)
	if text := SessionBundleWith(s, on, here, "claude", "B", nil).Text; !strings.Contains(text, countMark+" 1건") {
		t.Fatalf("1건 줄이 없습니다:\n%s", text)
	}
	// 자동 모드가 꺼져 있으면 어긋남은 작업에 걸릴 때 묻는다: 개수 줄은 없다.
	if text := SessionBundleWith(s, autoModeOff(), here, "claude", "C", nil).Text; strings.Contains(text, countMark) {
		t.Fatalf("끔인데 줄이 있습니다:\n%s", text)
	}
}

// 자동 대체가 한 건도 없으면 세션 시작에 자동 대체 알림 줄이 없다: 어긋남만 있어도(끔·켬 모두) 「바꿨다」고 알리지 않는다.
func TestSessionStart_자동_대체_알림_줄은_0건이면_없다(t *testing.T) {
	const replaceMark = "검증된 사실로 바꿨다"
	s := store(t)
	on := config.Default()
	on.AutoMode = true
	if text := SessionBundleWith(s, on, here, "claude", "A", nil).Text; strings.Contains(text, replaceMark) {
		t.Fatalf("0건인데 줄이 있습니다:\n%s", text)
	}
	conflictPair(t, s)
	for i, cfg := range []config.Config{on, autoModeOff()} {
		if text := SessionBundleWith(s, cfg, here, "claude", "B"+string(rune('0'+i)), nil).Text; strings.Contains(text, replaceMark) {
			t.Fatalf("어긋남만 있는데 대체 줄이 있습니다(자동 모드 %v):\n%s", cfg.AutoMode, text)
		}
	}
}

// autoModeOff is the default configuration with the auto mode off. The auto mode is on by default (요구 A-1);
// these tests check what happens when it is off, which is what the default was when they were written.
func autoModeOff() config.Config {
	c := config.Default()
	c.AutoMode = false
	return c
}
