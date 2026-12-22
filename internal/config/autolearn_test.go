package config

import (
	"os"
	"path/filepath"
	"testing"
)

// 배우는 정리 설정(autoLearn): 기본은 켬이고, 파일이 없거나 키가 없는 옛 설정 파일도 켬이며, 사용자가 끈 false는 끈 그대로 저장된다.
func TestAutoLearn_기본은_켬이고_키가_없어도_켬이며_끈_값은_그대로_저장된다(t *testing.T) {
	if !Default().AutoLearn {
		t.Fatal("기본이 꺼짐")
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if c, err := Load(p); err != nil || !c.AutoLearn {
		t.Fatalf("no file = autoLearn %v err %v", c.AutoLearn, err)
	}
	if err := os.WriteFile(p, []byte(`{"autoMode":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err != nil || !c.AutoLearn {
		t.Fatalf("old file = autoLearn %v err %v", c.AutoLearn, err)
	}
	if err := os.WriteFile(p, []byte(`{"autoLearn":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || c.AutoLearn {
		t.Fatalf("file = autoLearn %v err %v", c.AutoLearn, err)
	}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err != nil || c.AutoLearn {
		t.Fatalf("saved off = autoLearn %v err %v", c.AutoLearn, err)
	}
}
