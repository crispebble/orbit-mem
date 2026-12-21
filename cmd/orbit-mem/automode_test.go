package main

import (
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/config"
)

// autoLearn(배우는 정리 설정)도 설정 명령으로 켜고 끈다. 틀린 값은 거절하고, 모르는 키의 안내에 autoLearn이 있다.
func TestAutoLearn_설정_명령으로_켜고_끈다(t *testing.T) {
	home(t)
	if cfg, err := loadConfig(); err != nil || !cfg.AutoLearn {
		t.Fatalf("기본 %v %v", cfg.AutoLearn, err)
	}
	if _, errOut, code := run(t, "", "config", "set", "autoLearn", "false"); code != 0 {
		t.Fatalf("set false: %s", errOut)
	}
	if cfg, err := loadConfig(); err != nil || cfg.AutoLearn {
		t.Fatalf("끈 뒤 %v %v", cfg.AutoLearn, err)
	}
	if _, errOut, code := run(t, "", "config", "set", "autoLearn", "true"); code != 0 {
		t.Fatalf("set true: %s", errOut)
	}
	if cfg, err := loadConfig(); err != nil || !cfg.AutoLearn {
		t.Fatalf("켠 뒤 %v %v", cfg.AutoLearn, err)
	}
	if _, _, code := run(t, "", "config", "set", "autoLearn", "maybe"); code == 0 {
		t.Fatal("참·거짓이 아닌 값을 받았습니다")
	}
	if _, errOut, code := run(t, "", "config", "set", "nope", "1"); code == 0 || !strings.Contains(errOut, "autoLearn") {
		t.Fatalf("알려진 키 목록에 autoLearn이 없다: %d %s", code, errOut)
	}
}

// 자동 모드(명세 C-9)는 설정 명령으로 켜고 끈다. 기본은 켬(요구 A-1)이고, 연 저장소의 정책에 실린다.
func TestAutoMode_설정_명령으로_켜고_끄며_저장소_정책에_실린다(t *testing.T) {
	home(t)
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	if !s.Policy.AutoMode {
		t.Fatal("기본이 꺼짐")
	}
	s.Close()
	if _, errOut, code := run(t, "", "config", "set", "autoMode", "false"); code != 0 {
		t.Fatalf("set false first: %s", errOut)
	}
	if s, err = openStore(); err != nil {
		t.Fatal(err)
	}
	if s.Policy.AutoMode {
		t.Fatalf("끈 정책 = %+v", s.Policy)
	}
	s.Close()
	if _, errOut, code := run(t, "", "config", "set", "autoMode", "true"); code != 0 {
		t.Fatalf("set: %s", errOut)
	}
	if _, _, code := run(t, "", "config", "set", "autoMode", "maybe"); code == 0 {
		t.Fatal("참·거짓이 아닌 값을 받았습니다")
	}
	s, err = openStore()
	if err != nil {
		t.Fatal(err)
	}
	if !s.Policy.AutoMode {
		t.Fatalf("policy = %+v", s.Policy)
	}
	s.Close()
	if !policyOf(config.Config{AutoMode: true}).AutoMode || policyOf(config.Config{}).AutoMode {
		t.Fatal("policyOf가 autoMode를 옮기지 않는다")
	}
	if _, errOut, code := run(t, "", "config", "set", "autoMode", "false"); code != 0 {
		t.Fatalf("set false: %s", errOut)
	}
	if cfg, err := loadConfig(); err != nil || cfg.AutoMode {
		t.Fatalf("끈 뒤 %v %v", cfg.AutoMode, err)
	}
}

// T5 검토 F2: nudgeInterval은 저장소 메타에 있고(기억 뜻에 닿는 설정) config set/get/show가 그것을 읽고 쓴다.
func TestNudgeInterval_설정_명령이_저장소_메타를_읽고_쓴다(t *testing.T) {
	home(t)
	if out, errOut, code := run(t, "", "config", "get", "nudgeInterval"); code != 0 || strings.TrimSpace(out) != "10" {
		t.Fatalf("기본: %d %q %s", code, out, errOut)
	}
	for _, v := range []string{"3", "0"} {
		if _, errOut, code := run(t, "", "config", "set", "nudgeInterval", v); code != 0 {
			t.Fatalf("set %s: %s", v, errOut)
		}
		if out, _, _ := run(t, "", "config", "get", "nudgeInterval"); strings.TrimSpace(out) != v {
			t.Fatalf("get 뒤 %q, want %s", out, v)
		}
	}
	if out, _, _ := run(t, "", "config", "show"); !strings.Contains(out, `"nudgeInterval": 0`) {
		t.Fatalf("show에 nudgeInterval이 없다:\n%s", out)
	}
	for _, bad := range []string{"-1", "abc", "1.5", ""} {
		if _, _, code := run(t, "", "config", "set", "nudgeInterval", bad); code == 0 {
			t.Errorf("%q를 받았다", bad)
		}
	}
	if out, _, _ := run(t, "", "config", "get", "nudgeInterval"); strings.TrimSpace(out) != "0" {
		t.Fatalf("잘못된 값이 저장됐다: %q", out)
	}
	if _, errOut, code := run(t, "", "config", "set", "nope", "1"); code == 0 || !strings.Contains(errOut, "nudgeInterval") {
		t.Fatalf("알려진 키 목록에 nudgeInterval이 없다: %s", errOut)
	}
}
