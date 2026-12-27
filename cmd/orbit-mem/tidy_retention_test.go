package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
