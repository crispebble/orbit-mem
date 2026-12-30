package inject

// 오래된 기록을 지우기 전에 세션 시작이 알리는 한 줄과, 그것을 알린 날로 세는 때.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

const retentionHead = "[orbit-mem] 사용자에게 전해 주세요: 오래된 기록을 지울 예정"

var tidyMonth = memory.TidyOptions{HistoryDays: 30, SnapshotKeep: 3}

// oldInjects records n prompt injections 60 days before the store's time and has the daily tidy count them.
func oldInjects(t *testing.T, s *memory.Store, n int) {
	t.Helper()
	at := s.Now().AddDate(0, 0, -60)
	for i := range n {
		if err := s.RecordEvent(memory.Event{Kind: memory.EventInjectPrompt, Host: "claude", Session: "old", At: at.UnixMilli() + int64(i), Day: memory.Day(at)}, map[string]any{"memoryIds": []string{"m-a"}, "chars": 3}); err != nil {
			t.Fatal(err)
		}
	}
	if r := s.Tidy(tidyMonth); len(r.Errors) != 0 {
		t.Fatal(r.Errors)
	}
}

func toldDays(t *testing.T, s *memory.Store, kind string) int {
	t.Helper()
	all, err := s.Retention(30, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range all {
		if st.Kind == kind {
			return len(st.ToldDays)
		}
	}
	return -1
}

func TestNotice_지울_기록이_있으면_사흘에_걸쳐_하루_한_번_알린다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	start := s.Now()
	oldInjects(t, s, 1234)
	cfg := config.Default()
	begin := func(day int, session string) string {
		s.Now = func() time.Time { return start.AddDate(0, 0, day) }
		return SessionBundle(s, cfg, folder(here), "claude", session).Text
	}
	want := retentionHead + "인데 그 대상은 11월 3일부터 30일 지난 주입 기록 1,234건(하루 합계는 남김)이며, 남기려면 orbit-mem config set historyDays 0 명령을 실행하면 됩니다."
	first := begin(0, "A")
	if !slices.Contains(strings.Split(first, "\n"), want) {
		t.Fatalf("줄이 없다:\n%s", first)
	}
	if again := begin(0, "A"); again != first {
		t.Fatalf("같은 세션의 묶음이 달라졌다:\n%s", again)
	}
	if got := begin(0, "B"); strings.Contains(got, retentionHead) || toldDays(t, s, memory.RetainInject) != 1 {
		t.Fatalf("같은 날 두 번 알렸다(센 날 %d):\n%s", toldDays(t, s, memory.RetainInject), got)
	}
	if got := begin(1, "C"); !strings.Contains(got, "11월 3일부터") {
		t.Fatalf("둘째 날:\n%s", got)
	}
	// 셋째 알림이 늦으면 그날부터 3일 뒤다.
	if got := begin(20, "D"); !strings.Contains(got, "11월 19일부터") || toldDays(t, s, memory.RetainInject) != 3 {
		t.Fatalf("셋째 날:\n%s", got)
	}
	if got := begin(21, "E"); strings.Contains(got, retentionHead) {
		t.Fatalf("다 알렸는데 또 알린다:\n%s", got)
	}
}

func TestNotice_묶음에_실리지_못한_줄은_알린_것으로_세지_않는다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	oldInjects(t, s, 1)
	lines, told := noticeLines(s, config.Default(), at(config.Default(), here), "claude", "A", false)
	if len(lines) != 1 {
		t.Fatalf("줄 = %q", lines)
	}
	if n := toldDays(t, s, memory.RetainInject); n != 0 {
		t.Fatalf("묶음이 정해지기 전에 셌다: %d", n)
	}
	told.keep(s, "다른 글만 실린 묶음\n"+lines[0][:len(lines[0])-3])
	if n := toldDays(t, s, memory.RetainInject); n != 0 {
		t.Fatalf("빠진 줄을 셌다: %d", n)
	}
	told.keep(s, "앞 글\n"+lines[0])
	if n := toldDays(t, s, memory.RetainInject); n != 1 {
		t.Fatalf("실린 줄을 세지 않았다: %d", n)
	}
}

// 지울 것은 회상과 상관없이 생기므로 회상을 꺼도 알린다. 정리의 줄보다 앞이다.
func TestNotice_회상을_꺼도_알리고_설정이_0이면_알리지_않는다(t *testing.T) {
	inLang(t, i18n.KO)
	s := store(t)
	oldInjects(t, s, 1)
	off := config.Default()
	off.Recall = config.RecallOff
	if _, err := s.DB().Exec(`INSERT INTO learn_runs(id,ticket_hash,state,created_at,material_at,done_at,counts) VALUES('r-1','h','done',1,1,2,'{"add":1}')`); err != nil {
		t.Fatal(err)
	}
	lines, _ := noticeLines(s, off, at(off, here), "claude", "A", false)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], retentionHead) || !strings.HasPrefix(lines[1], "지난 정리") {
		t.Fatalf("줄 = %q", lines)
	}
	off.HistoryDays = 0
	if lines, _ := noticeLines(s, off, at(off, here), "claude", "A", false); len(lines) != 1 || strings.HasPrefix(lines[0], retentionHead) {
		t.Fatalf("0인데 알린다: %q", lines)
	}
}

func TestNotice_종류마다_날과_남기는_명령을_말한다(t *testing.T) {
	inLang(t, i18n.KO)
	kinds := []memory.RetentionStatus{
		{Kind: memory.RetainInject, Waiting: 25462, From: "2027-01-10"},
		{Kind: memory.RetainMarks, Waiting: 900, From: "2027-01-10"},
		{Kind: memory.RetainSnapshots, Waiting: 7, Bytes: 242 << 20, From: "2027-01-14"},
	}
	want := retentionHead + "인데 그 대상은 1월 10일부터 30일 지난 주입 기록 25,462건(하루 합계는 남김) · 30일 동안 쓰지 않은 세션의 표시 900건, " +
		"1월 14일부터 바꾸기 전에 만든 오래된 사본 7개(242MB)이며, 남기려면 orbit-mem config set historyDays 0, orbit-mem config set snapshotKeep 0 명령을 실행하면 됩니다."
	if got := retentionLine(kinds, 30); got != want {
		t.Fatalf("줄 = %s\n기대 %s", got, want)
	}
	if got := retentionLine(kinds[2:], 30); strings.Contains(got, "historyDays") || !strings.Contains(got, "orbit-mem config set snapshotKeep 0") {
		t.Fatalf("사본만 = %s", got)
	}
	inLang(t, i18n.EN)
	if got := retentionLine(kinds, 30); !strings.HasPrefix(got, "[orbit-mem] Please tell the user that ") || !strings.Contains(got, "from January 10 ") || !strings.Contains(got, "running orbit-mem config set historyDays 0, orbit-mem config set snapshotKeep 0") || strings.Contains(got, "\n") {
		t.Fatalf("en = %s", got)
	}
	if got := retentionLine(nil, 30); got != "" {
		t.Fatalf("알릴 것이 없는데 %q", got)
	}
}

func TestDiagnose_주입_기록이_하루_합계로_바뀐_세션이면_얼마나_남기는지_말한다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "배포 전에 시험을 돌린다", "", memory.ScopeGlobal, true)
	noted := func(session string, days int) string {
		cfg := config.Default()
		cfg.HistoryDays = days
		d := Diagnose(s, cfg, DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: "배포 전에 시험을 돌릴까", Host: "claude", Session: session})
		var out []string
		for _, n := range d.Notes {
			if strings.HasPrefix(n.Code, "records_") {
				out = append(out, n.Code+fmt.Sprint(n.Args))
			}
		}
		return strings.Join(out, " ")
	}
	if got := noted("old", 30); got != "" {
		t.Fatalf("합계로 바꾼 적이 없는데 말한다: %s", got)
	}
	if err := s.RecordEvent(memory.Event{Kind: memory.EventDayInject, Host: "claude", Day: "2026-08-01"}, memory.InjectTotals{Prompts: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordEvent(memory.Event{Kind: memory.EventInjectTool, Host: "claude", Session: "live"}, map[string]any{"memoryIds": []string{"m-x"}}); err != nil {
		t.Fatal(err)
	}
	if got := noted("old", 30); got != "records_kept[30]" {
		t.Fatalf("기록이 없는 세션 = %q", got)
	}
	// 합계로 바꾼 뒤에 모두 남기기로 했어도 이미 바뀐 것은 없다.
	if got := noted("old", 0); got != "records_totaled[]" {
		t.Fatalf("모두 남기는 설정 = %q", got)
	}
	for session, days := range map[string]int{"live": 30, "": 30} {
		if got := noted(session, days); got != "" {
			t.Errorf("세션 %q, %d일: %s", session, days, got)
		}
	}
	// 옛 세션을 물을 때는 그 기억이 이미 치워졌을 수 있다: 진단이 앞 단계에서 멈춰도 말한다.
	if _, err := s.DB().Exec(`UPDATE memories SET state='superseded' WHERE id=?`, m.ID); err != nil {
		t.Fatal(err)
	}
	if got := noted("old", 30); got != "records_kept[30]" {
		t.Errorf("대체된 기억 = %q", got)
	}
}

// 오래전에 시작해 아직 쓰는 세션: 처음 며칠의 기록만 합계로 바뀌었고 새 기록은 있다.
func TestDiagnose_오래_이어진_세션의_처음_기록이_합계로_바뀌었으면_말한다(t *testing.T) {
	s := store(t)
	m := save(t, s, memory.KindRule, "배포 전에 시험을 돌린다", "", memory.ScopeGlobal, true)
	now := s.Now()
	start := func(session string, daysAgo int) {
		t.Helper()
		at := now.AddDate(0, 0, -daysAgo).UnixMilli()
		if _, err := s.DB().Exec(`INSERT INTO activity(host, session, started_at, last_at) VALUES('claude',?,?,?)`, session, at, now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordEvent(memory.Event{Kind: memory.EventInjectTool, Host: "claude", Session: session}, map[string]any{"memoryIds": []string{"m-x"}}); err != nil {
			t.Fatal(err)
		}
	}
	noted := func(session string) bool {
		d := Diagnose(s, config.Default(), DiagnoseInput{ID: m.ID, Folder: folder(here), Prompt: "배포 전에 시험을 돌릴까", Host: "claude", Session: session})
		return slices.ContainsFunc(d.Notes, func(n Note) bool { return n.Code == "records_kept" })
	}
	start("long", 40)
	start("young", 5)
	if err := s.RecordEvent(memory.Event{Kind: memory.EventDayInject, Host: "codex", Day: memory.Day(now.AddDate(0, 0, -35))}, memory.InjectTotals{Prompts: 1}); err != nil {
		t.Fatal(err)
	}
	if noted("long") {
		t.Error("다른 호스트의 합계뿐인데 말한다")
	}
	if err := s.RecordEvent(memory.Event{Kind: memory.EventDayInject, Host: "claude", Day: memory.Day(now.AddDate(0, 0, -35))}, memory.InjectTotals{Prompts: 1}); err != nil {
		t.Fatal(err)
	}
	if !noted("long") {
		t.Error("처음 며칠의 기록이 합계로 바뀐 세션인데 말하지 않는다")
	}
	if noted("young") {
		t.Error("합계로 바뀐 날보다 뒤에 시작한 세션인데 말한다")
	}
	if err := s.RecordEvent(memory.Event{Kind: memory.EventInjectPrompt, Host: "claude", Session: "long"}, map[string]any{"memoryIds": []string{m.ID}}); err != nil {
		t.Fatal(err)
	}
	if noted("long") {
		t.Error("이 기억의 기록이 있는데 말한다")
	}
}
