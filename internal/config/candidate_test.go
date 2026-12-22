package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCandidate_옛_설정_파일은_후보_단의_기본값이다(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"inject":"full"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.RecallCandidateMinScore != 0.2 || c.RecallCandidateMinRelative != 0.6 || c.RecallMaxLines != 5 {
		t.Errorf("%v %v %v", c.RecallCandidateMinScore, c.RecallCandidateMinRelative, c.RecallMaxLines)
	}
}

func TestCandidate_후보_단_설정의_범위를_검사한다(t *testing.T) {
	for name, edit := range map[string]func(*Config){
		"score 0":      func(c *Config) { c.RecallCandidateMinScore = 0 },
		"score 1.1":    func(c *Config) { c.RecallCandidateMinScore = 1.1 },
		"relative 0":   func(c *Config) { c.RecallCandidateMinRelative = 0 },
		"relative 1.1": func(c *Config) { c.RecallCandidateMinRelative = 1.1 },
		"max lines 2":  func(c *Config) { c.RecallMaxLines = 2 },
		"max lines 11": func(c *Config) { c.RecallMaxLines = 11 },
	} {
		c := Default()
		edit(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, n := range []int{3, 10} {
		c := Default()
		c.RecallMaxLines = n
		if err := c.Validate(); err != nil {
			t.Errorf("max lines %d: %v", n, err)
		}
	}
}
