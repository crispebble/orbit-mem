package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRetention_키가_없는_설정_파일은_기본값이다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"inject":"full"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.HistoryDays != 30 || c.SnapshotKeep != 3 {
		t.Fatalf("historyDays %d snapshotKeep %d %v", c.HistoryDays, c.SnapshotKeep, err)
	}
}

// 0은 모두 남긴다는 뜻이고, 30일보다 짧은 보관은 받지 않는다.
func TestRetention_범위_밖의_값은_거절한다(t *testing.T) {
	for _, c := range []struct {
		days, keep int
		ok         bool
	}{
		{0, 0, true}, {30, 1, true}, {3650, 100, true},
		{-1, 3, false}, {1, 3, false}, {29, 3, false}, {3651, 3, false}, {30, -1, false}, {30, 101, false},
	} {
		cfg := Default()
		cfg.HistoryDays, cfg.SnapshotKeep = c.days, c.keep
		if err := cfg.Validate(); (err == nil) != c.ok {
			t.Errorf("historyDays %d snapshotKeep %d: %v", c.days, c.keep, err)
		}
	}
}
