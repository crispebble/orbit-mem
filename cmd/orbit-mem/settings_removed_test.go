package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

var removedKeys = []string{"autoMode", "candidateExpiryDays", "confirmFollowedVerified", "confirmSeenDays", "hostMemory", "hosts",
	"ledgerWindowDays", "recentDecisions", "saveSimilarMin"}

// v022Home is a home whose settings file is the one 0.22 wrote with every key.
func v022Home(t *testing.T) (file string, before []byte) {
	t.Helper()
	h := home(t)
	before, err := os.ReadFile(filepath.Join("..", "..", "internal", "config", "testdata", "config-v0.22.json"))
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(h, "config.json")
	if err := os.WriteFile(file, before, 0o600); err != nil {
		t.Fatal(err)
	}
	return file, before
}

// AC-41: 걷어낸 키를 config set하면 「없어진 설정」 오류이고 파일은 그대로다. 두 언어 모두 키 이름과 함께 알린다.
func TestConfig_걷어낸_키는_없어진_설정이라고_알리고_파일을_바꾸지_않는다(t *testing.T) {
	file, before := v022Home(t)
	for lang, want := range map[string]string{"en": "removed setting", "ko": "없어진 설정"} {
		t.Setenv("ORBIT_LANG", lang)
		for _, k := range removedKeys {
			_, errOut, code := run(t, "", "config", "set", k, "1")
			if code != 1 || !strings.Contains(errOut, want) || !strings.Contains(errOut, k) {
				t.Errorf("%s %s: code %d, %q", lang, k, code, errOut)
			}
		}
	}
	i18n.Set(i18n.EN)
	if b, err := os.ReadFile(file); err != nil || string(b) != string(before) {
		t.Fatalf("파일이 바뀌었다: %v\n%s", err, b)
	}
}

// config show와 모르는 키 안내에는 걷어낸 키가 없다.
func TestConfig_show와_키_목록에_걷어낸_키가_없다(t *testing.T) {
	v022Home(t)
	show, errOut, code := run(t, "", "config", "show")
	if code != 0 {
		t.Fatalf("show: %s", errOut)
	}
	_, unknown, _ := run(t, "", "config", "set", "nope", "1")
	for _, k := range removedKeys {
		if strings.Contains(show, `"`+k+`"`) {
			t.Errorf("show에 %s가 있다", k)
		}
		if strings.Contains(unknown, k) {
			t.Errorf("키 목록에 %s가 있다: %s", k, unknown)
		}
	}
}

// 0.22 설정 파일로 다른 값을 바꾸거나 install해도 걷어낸 키의 값은 그대로다(옛 autoMode false를 켜던 옮김도 없다).
func TestConfig_0_22_설정_파일은_set과_install_뒤에도_걷어낸_키의_값이_남는다(t *testing.T) {
	file, _ := v022Home(t)
	if _, errOut, code := run(t, "", "config", "set", "backupKeep", "10"); code != 0 {
		t.Fatalf("set: %s", errOut)
	}
	if _, errOut, code := run(t, "", "install", "--no-hosts", "--bin-dir", t.TempDir()); code != 0 {
		t.Fatalf("install: %s", errOut)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"autoMode": false`, `"recentDecisions": 12`, `"saveSimilarMin": 0.77`, `"confirmSeenDays": 6`, `"candidateExpiryDays": 61`, `"hostMemory": "keep"`, `"ledgerWindowDays": 11`, `"backupKeep": 10`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s가 없다:\n%s", want, b)
		}
	}
}
