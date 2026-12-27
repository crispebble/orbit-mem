package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// oldRecords leaves three injection records 60 days old and five copies made before schema migrations long ago.
func oldRecords(t *testing.T, h string, s *memory.Store) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -60)
	for range 3 {
		if err := s.RecordEvent(memory.Event{Kind: memory.EventInjectPrompt, Host: "claude", Session: "old", At: at.UnixMilli(), Day: memory.Day(at)}, map[string]any{"memoryIds": []string{"m-a"}, "chars": 3}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(h, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		made := time.Now().AddDate(0, 0, -100-i)
		path := filepath.Join(h, "backups", "before-schema-v7-"+made.Format("20060102T150405")+".sqlite")
		if err := os.WriteFile(path, make([]byte, 1<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, made, made); err != nil {
			t.Fatal(err)
		}
	}
}

// readable runs a command as a person at a terminal sees it.
func readable(t *testing.T, args ...string) string {
	t.Helper()
	old := outputIsTerminal
	defer func() { outputIsTerminal = old }()
	outputIsTerminal = func(io.Writer) bool { return true }
	out, errOut, code := run(t, "", args...)
	if code != 0 {
		t.Fatalf("%v: %d %s", args, code, errOut)
	}
	return out
}

func tidyJSON(t *testing.T) memory.TidyResult {
	t.Helper()
	out, errOut, code := run(t, "", "tidy", "--json")
	var r memory.TidyResult
	if code != 0 || json.Unmarshal([]byte(out), &r) != nil || len(r.Errors) != 0 {
		t.Fatalf("tidy: %d %s %s", code, out, errOut)
	}
	return r
}

func doctorRetention(t *testing.T) map[string]memory.RetentionStatus {
	t.Helper()
	out, errOut, code := run(t, "", "doctor", "--json")
	var rep struct {
		Tidy struct {
			Retention []memory.RetentionStatus `json:"retention"`
		} `json:"tidy"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("doctor: %d %s", code, errOut)
	}
	m := map[string]memory.RetentionStatus{}
	for _, st := range rep.Tidy.Retention {
		m[st.Kind] = st
	}
	return m
}

func TestTidy_오래된_기록은_세션_시작이_사흘_알린_뒤에_지우고_doctor가_보인다(t *testing.T) {
	h := home(t)
	s := seedRule(t)
	fakeTidy(t)
	oldRecords(t, h, s)
	copies := func() int {
		n, _ := filepath.Glob(filepath.Join(h, "backups", "before-schema-*"))
		return len(n)
	}

	if r := tidyJSON(t); r.Totaled != 0 || r.Snapshots != 0 || copies() != 5 {
		t.Fatalf("알리기 전에 지웠다: %+v", r)
	}
	if st := doctorRetention(t); st["inject"].Waiting != 3 || st["snapshots"].Waiting != 2 || st["snapshots"].Bytes != 2<<20 || st["inject"].From != "" || st["inject"].Released {
		t.Fatalf("doctor = %+v", st)
	}
	out, _, code := run(t, startInput, "hook", "session-start", "--host", "claude")
	if text := hookContext(t, out); code != 0 || !strings.Contains(text, "orbit-mem config set historyDays 0, orbit-mem config set snapshotKeep 0") {
		t.Fatalf("세션 시작이 알리지 않는다:\n%s", text)
	}
	if st := doctorRetention(t); len(st["inject"].ToldDays) != 1 || st["inject"].From != memory.Day(time.Now().AddDate(0, 0, 7)) {
		t.Fatalf("알린 뒤 doctor = %+v", st)
	}
	if out := readable(t, "tidy"); !strings.Contains(out, "Due to be removed") || !strings.Contains(out, "1 of 3 days") {
		t.Fatalf("tidy가 기다리는 것을 말하지 않는다:\n%s", out)
	}

	// 앞선 날들에 알린 것으로 둔다.
	if err := s.SetMeta("retention.state", `{}`); err != nil {
		t.Fatal(err)
	}
	tidyJSON(t)
	now := s.Now
	for _, ago := range []int{9, 8, 7} {
		s.Now = func() time.Time { return time.Now().AddDate(0, 0, -ago) }
		if err := s.RetentionTold([]string{memory.RetainInject, memory.RetainSnapshots}); err != nil {
			t.Fatal(err)
		}
	}
	s.Now = now
	if out := readable(t, "tidy"); !strings.Contains(out, "Removed old records: injection records older than 30 days (3, daily totals stay) · 2 old copies made before a change (2.0MB)") {
		t.Fatalf("tidy가 지운 것을 말하지 않는다:\n%s", out)
	}
	if copies() != 3 {
		t.Fatalf("남은 사본 = %d", copies())
	}
	st := doctorRetention(t)
	if l := st["inject"].Last; l == nil || l.Count != 3 || l.Day != memory.Day(time.Now()) || st["inject"].Waiting != 0 {
		t.Fatalf("지운 뒤 doctor = %+v", st["inject"])
	}
	if out := readable(t, "doctor"); !strings.Contains(out, "Last removed (") {
		t.Fatalf("doctor가 마지막으로 지운 것을 말하지 않는다:\n%s", out)
	}
}

func TestTidy_auto도_설정을_따라_남긴다(t *testing.T) {
	h := home(t)
	s := seedRule(t)
	oldRecords(t, h, s)
	for _, key := range []string{"historyDays", "snapshotKeep"} {
		if _, errOut, code := run(t, "", "config", "set", key, "0"); code != 0 {
			t.Fatal(errOut)
		}
	}
	if err := s.SetMeta("retention.state", `{"inject":{"released":true},"snapshots":{"released":true}}`); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := run(t, "", "tidy", "auto"); code != 0 {
		t.Fatal(errOut)
	}
	if log, _ := os.ReadFile(filepath.Join(h, "logs", "tidy.log")); !strings.Contains(string(log), "totaled 0 marks 0 snapshots 0") {
		t.Fatalf("tidy.log = %s", log)
	}
	if n, _ := filepath.Glob(filepath.Join(h, "backups", "before-schema-*")); len(n) != 5 {
		t.Fatalf("남은 사본 = %d", len(n))
	}
}

// 세션 시작은 줄을 낸 바로 뒤에 하루 정리를 띄운다. 셋째 알림을 낸 그 정리가 지우면 사람은 지운 뒤에야 읽는다.
func TestTidy_auto는_셋째로_알린_세션_시작_바로_뒤에_지우지_않는다(t *testing.T) {
	h := home(t)
	s := seedRule(t)
	auto := fakeTidy(t)
	oldRecords(t, h, s)
	tidyJSON(t)
	toldAgo := func(days ...int) {
		t.Helper()
		defer func(now func() time.Time) { s.Now = now }(s.Now)
		for _, ago := range days {
			s.Now = func() time.Time { return time.Now().AddDate(0, 0, -ago) }
			if err := s.RetentionTold([]string{memory.RetainInject, memory.RetainSnapshots}); err != nil {
				t.Fatal(err)
			}
		}
	}
	tidyAfter := func() int {
		t.Helper()
		if _, errOut, code := run(t, "", "tidy", "auto"); code != 0 {
			t.Fatal(errOut)
		}
		var n int
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM events WHERE kind='inject.prompt' AND session='old'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		copies, _ := filepath.Glob(filepath.Join(h, "backups", "before-schema-*"))
		return n + len(copies)
	}
	toldAgo(20, 10)
	if err := s.SetMeta(memory.MetaTidyDay, ""); err != nil { // 오늘의 정리는 아직이다
		t.Fatal(err)
	}
	out, _, _ := run(t, startInput, "hook", "session-start", "--host", "claude")
	text, day := hookContext(t, out), time.Now().AddDate(0, 0, 3).Format("January 2")
	if len(*auto) != 1 || !strings.Contains(text, "from "+day+" ") {
		t.Fatalf("정리 %v, 줄에 %s가 없다:\n%s", *auto, day, text)
	}
	if n := tidyAfter(); n != 8 {
		t.Fatalf("알린 바로 뒤에 지웠다: 남은 것 %d", n)
	}
	// 같은 순서로 알리고 3일이 지났으면 지운다.
	if err := s.SetMeta("retention.state", `{}`); err != nil {
		t.Fatal(err)
	}
	tidyJSON(t)
	toldAgo(23, 13, 3)
	if err := s.SetMeta(memory.MetaTidyDay, ""); err != nil {
		t.Fatal(err)
	}
	if n := tidyAfter(); n != 3 {
		t.Fatalf("3일이 지났는데 남았다: %d", n)
	}
}

func TestBackup_복구한_기록은_다음_정리가_말없이_지우지_않는다(t *testing.T) {
	h := home(t)
	s := seedRule(t)
	fakeTidy(t)
	oldRecords(t, h, s)
	if err := s.SetMeta("retention.state", `{"inject":{"released":true}}`); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := run(t, "", "backup"); code != 0 {
		t.Fatal(errOut)
	}
	if r := tidyJSON(t); r.Totaled != 3 {
		t.Fatalf("준비: %+v", r)
	}
	if _, errOut, code := run(t, "", "backup", "restore", backup.DailyName(time.Now()), "--yes"); code != 0 {
		t.Fatal(errOut)
	}
	if r := tidyJSON(t); r.Totaled != 0 {
		t.Fatalf("되살린 기록을 말없이 지웠다: %+v", r)
	}
	if st := doctorRetention(t)["inject"]; st.Waiting != 3 || st.Released {
		t.Fatalf("doctor = %+v", st)
	}
	out, _, _ := run(t, startInput, "hook", "session-start", "--host", "claude")
	if text := hookContext(t, out); !strings.Contains(text, "Please tell the user") {
		t.Fatalf("다시 알리지 않는다:\n%s", text)
	}
}
