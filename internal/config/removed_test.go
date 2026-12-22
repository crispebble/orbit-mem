package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// removedInV2 are the settings of 0.22 that decide nothing any more (명세 · orbit-mem 2판 AC-41).
var removedInV2 = []string{"autoMode", "candidateExpiryDays", "confirmFollowedVerified", "confirmSeenDays", "hostMemory", "hosts",
	"ledgerWindowDays", "recentDecisions", "saveSimilarMin"}

// fileMembers reads a settings file as its members, each value in compact JSON.
func fileMembers(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range m {
		c, _ := json.Marshal(v)
		out[k] = string(c)
	}
	return out
}

// config-v0.22.json은 0.22가 아는 키가 모두 든 설정 파일이다(값은 꾸며 낸 것). 걷어낸 키가 있어도 읽히고, 남은 키는 파일의
// 값이며, 다시 써도 걷어낸 키의 값은 모르는 키처럼 그대로 남는다.
func TestRemoved_0_22_설정_파일은_읽히고_다시_써도_걷어낸_키의_값이_남는다(t *testing.T) {
	want := fileMembers(t, filepath.Join("testdata", "config-v0.22.json"))
	c, err := Load(filepath.Join("testdata", "config-v0.22.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.BackupKeep != 9 || c.RecallChars != 400 || c.CorrectionRepeatSessions != 5 || c.SaveNearMin != 0.24 {
		t.Fatalf("남은 키를 파일대로 읽지 않았다: %+v", c)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	raw, err := os.ReadFile(filepath.Join("testdata", "config-v0.22.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c.BackupKeep = 10
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got := fileMembers(t, p)
	want["backupKeep"] = "10"
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %s, want %s", k, got[k], v)
		}
	}
}

// 걷어낸 키는 값을 검사하지 않는다: 그때는 거절하던 값이 들어 있어도 읽힌다.
func TestRemoved_걷어낸_키의_값은_검사하지_않는다(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	raw := `{"autoMode":"no","candidateExpiryDays":-1,"confirmFollowedVerified":0,"confirmSeenDays":99,"hostMemory":"off","hosts":"claude","ledgerWindowDays":0,"recentDecisions":500,"saveSimilarMin":0}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

// 새 설정 파일에는 걷어낸 키가 없고, Removed가 그 키들만 참이다.
func TestRemoved_새_파일에는_걷어낸_키가_없다(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := Save(p, Default()); err != nil {
		t.Fatal(err)
	}
	got := fileMembers(t, p)
	for _, k := range removedInV2 {
		if v, ok := got[k]; ok {
			t.Errorf("%s = %s가 남았다", k, v)
		}
		if !Removed(k) {
			t.Errorf("Removed(%q) = false", k)
		}
	}
	for _, k := range []string{"correctionRepeatSessions", "recallChars", "saveNearMin", "nope", ""} {
		if Removed(k) {
			t.Errorf("Removed(%q) = true", k)
		}
	}
}
