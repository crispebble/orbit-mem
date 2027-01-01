package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/memory"
)

func forgetSeed(t *testing.T, s *memory.Store, title string) memory.Memory {
	t.Helper()
	m, err := s.Save(memory.SaveInput{Kind: "fact", Title: title, Source: memory.Source{Kind: "quote", Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestForgetCmd_터미널이_아니고_yes가_없으면_지우지_않고_종료_1(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "지울 기억")
	_, errOut, code := run(t, "", "forget", m.ID)
	if code != 1 || !strings.Contains(errOut, "--yes") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if _, err := s.Get(m.ID); err != nil {
		t.Fatalf("지워졌다: %v", err)
	}
}

func TestForgetCmd_yes면_지우고_id를_보인다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "지울 기억")
	keep := forgetSeed(t, s, "남길 기억")
	out, errOut, code := run(t, "", "forget", m.ID, "--yes", "--reason", "잘못 적었다")
	if code != 0 || !strings.Contains(out, m.ID) {
		t.Fatalf("code %d, out %q, err %q", code, out, errOut)
	}
	if _, err := s.Get(m.ID); err == nil {
		t.Fatal("지우지 않았다")
	}
	if _, err := s.Get(keep.ID); err != nil {
		t.Fatalf("다른 기억이 지워졌다: %v", err)
	}
	if ok, err := s.IsForgotten(m.ID, ""); err != nil || !ok {
		t.Fatalf("forgotten에 없다: %v %v", ok, err)
	}
	var got struct {
		Forgotten []string `json:"forgotten"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Forgotten) != 1 || got.Forgotten[0] != m.ID {
		t.Fatalf("JSON %q: %v %+v", out, err, got)
	}
}

func TestForgetCmd_없는_id가_있으면_아무것도_지우지_않고_알린다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "지울 기억")
	_, errOut, code := run(t, "", "forget", m.ID, "m-없는id", "--yes")
	if code != 1 || !strings.Contains(errOut, "m-없는id") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if _, err := s.Get(m.ID); err != nil {
		t.Fatalf("일부만 지워졌다: %v", err)
	}
}

// 영구 삭제는 사람만 한다: ORBIT_ACTOR가 ai·automation이면 --quote·--yes가 있어도
// 아무것도 지우지 않고 사람 터미널에서 하라고 알린다.
func TestForgetCmd_ORBIT_ACTOR가_사람이_아니면_quote가_있어도_거절한다(t *testing.T) {
	home(t)
	s := seed(t)
	m := forgetSeed(t, s, "지울 기억")
	for _, actor := range []string{memory.ActorAI, memory.ActorAutomation} {
		t.Setenv("ORBIT_ACTOR", actor)
		for _, args := range [][]string{{"forget", m.ID, "--yes"}, {"forget", m.ID, "--yes", "--quote", "지워"}} {
			_, errOut, code := run(t, "", args...)
			if code == 0 || !strings.Contains(errOut, "ORBIT_ACTOR") {
				t.Fatalf("%s %v: code %d, stderr %q", actor, args, code, errOut)
			}
			if _, err := s.Get(m.ID); err != nil {
				t.Fatalf("%s %v: 지워졌다: %v", actor, args, err)
			}
		}
	}
	t.Setenv("ORBIT_ACTOR", memory.ActorUser)
	if _, errOut, code := run(t, "", "forget", m.ID, "--yes"); code != 0 {
		t.Fatalf("사람은 지운다: %d %q", code, errOut)
	}
	if _, err := s.Get(m.ID); err == nil {
		t.Fatal("사람이 지웠는데 남았다")
	}
}

func TestForgetCmd_지우기_전에_id와_제목을_보인다(t *testing.T) {
	home(t)
	old := outputIsTerminal
	outputIsTerminal = func(io.Writer) bool { return true } // 사람이 읽는 글로 본다
	t.Cleanup(func() { outputIsTerminal = old })
	s := seed(t)
	m := forgetSeed(t, s, "미리 보일 제목")
	out, _, code := run(t, "", "forget", m.ID) // --yes 없이: 보이기만 하고 지우지 않는다
	if code != 1 || !strings.Contains(out, m.ID) || !strings.Contains(out, "미리 보일 제목") {
		t.Fatalf("code %d, out %q", code, out)
	}
	if _, err := s.Get(m.ID); err != nil {
		t.Fatalf("지워졌다: %v", err)
	}
}

func TestBackupRestore_지운_기억이_사본에_있으면_돌아온다고_알린다(t *testing.T) {
	h := home(t)
	s := seed(t)
	m := forgetSeed(t, s, "사본에 있던 기억")
	forgetSeed(t, s, "그대로인 기억")
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	if _, _, code := run(t, "", "forget", m.ID, "--yes"); code != 0 {
		t.Fatal(code)
	}
	out, _, _ := run(t, "", "backup", "restore", cp.Name) // --yes 없이: 미리 보기만
	if !strings.Contains(out, "forgotten memories (1)") {
		t.Fatalf("복구 미리 보기에 지운 기억 안내가 없다: %q", out)
	}
}

func TestBackupRestore_지운_기억이_없으면_안내하지_않는다(t *testing.T) {
	h := home(t)
	s := seed(t)
	forgetSeed(t, s, "a")
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	out, _, _ := run(t, "", "backup", "restore", cp.Name)
	if strings.Contains(out, "forgotten memories") {
		t.Fatalf("안내가 나왔다: %q", out)
	}
}

func TestForgetCmd_JSON이면_확인_질문과_취소_글이_stdout에_나오지_않는다(t *testing.T) {
	home(t)
	old := stdinIsTerminal
	stdinIsTerminal = func(any) bool { return true } // 터미널에서 묻는 길을 탄다
	t.Cleanup(func() { stdinIsTerminal = old })
	s := seed(t)
	m := forgetSeed(t, s, "지울 기억")
	out, errOut, code := run(t, "n\n", "forget", m.ID, "--json")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if out != "" {
		t.Fatalf("JSON 모드 stdout에 글이 나왔다: %q", out)
	}
	if !strings.Contains(errOut, "Cancelled") {
		t.Fatalf("취소 글이 stderr에 없다: %q", errOut)
	}
	if _, err := s.Get(m.ID); err != nil {
		t.Fatalf("취소했는데 지워졌다: %v", err)
	}
}

func TestBackupRestore_지운_기억_확인이_실패해도_미리_보기를_보이고_경고만_낸다(t *testing.T) {
	h := home(t)
	s := seed(t)
	forgetSeed(t, s, "a")
	if _, _, code := run(t, "", "backup"); code != 0 {
		t.Fatal(code)
	}
	cp, _ := backup.Last(filepath.Join(h, "backups"), backup.PrefixMemory)
	if _, err := s.DB().Exec(`DROP TABLE forgotten; CREATE TABLE forgotten(legacy_id TEXT)`); err != nil { // 지운 기억 대조가 실패하는 상황(id 열 없음)
		t.Fatal(err)
	}
	out, errOut, code := run(t, "", "backup", "restore", cp.Name) // --yes 없이: 미리 보기만
	if !strings.Contains(out, cp.Path) {
		t.Fatalf("복구 미리 보기가 막혔다: out %q, err %q", out, errOut)
	}
	if !strings.Contains(errOut, "forgotten") || !strings.Contains(errOut, "--yes") {
		t.Fatalf("경고와 --yes 안내가 stderr에 없다: %q", errOut)
	}
	if code != 1 {
		t.Fatalf("code %d", code)
	}
}

// F-1·P-13: 에이전트 셸(CLAUDECODE=1·AI_AGENT·CODEX_THREAD_ID 가운데 하나)에서는 --yes가 있어도 영구 삭제하지 않고 「사람 터미널에서 실행하세요」로 거절한다.
func TestForgetCmd_에이전트_셸이면_거절하고_아무것도_지우지_않는다(t *testing.T) {
	for _, env := range [][2]string{{"CLAUDECODE", "1"}, {"AI_AGENT", "claude-code/2.1"}, {"CODEX_THREAD_ID", "t-1"}} {
		t.Run(env[0], func(t *testing.T) {
			home(t)
			s := seed(t)
			m := forgetSeed(t, s, "지울 기억")
			t.Setenv(env[0], env[1])
			out, errOut, code := run(t, "", "forget", m.ID, "--yes")
			if code != 1 || out != "" || !strings.Contains(errOut, "CLAUDECODE") {
				t.Fatalf("code %d out %q err %q", code, out, errOut)
			}
			if _, err := s.Get(m.ID); err != nil {
				t.Fatalf("지워졌다: %v", err)
			}
		})
	}
}

// 지울 때 다른 프로세스가 읽는 중이면 지운 글이 파일에 남는다. 그 뒤 처음 부르는 명령이 비운다.
func TestForgetCmd_읽는_중이라_못_비운_글은_다음_명령이_비운다(t *testing.T) {
	home(t)
	s := seed(t)
	const words = "qzxwvkjhgq"
	m := forgetSeed(t, s, words)
	left := func() (found bool) {
		for _, p := range []string{s.Path(), s.Path() + "-wal"} {
			raw, err := os.ReadFile(p)
			found = found || err == nil && bytes.Contains(raw, []byte(words))
		}
		return found
	}
	reader, _, err := memory.OpenReadOnly(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := run(t, "", "forget", m.ID, "--yes"); code != 0 {
		t.Fatalf("code %d, err %q", code, errOut)
	}
	if !left() {
		t.Fatal("읽는 중인데 비워져 시험하지 못한다")
	}
	tx.Rollback()
	if _, errOut, code := run(t, "", "list"); code != 0 {
		t.Fatalf("code %d, err %q", code, errOut)
	}
	if left() {
		t.Error("지운 글이 남았다")
	}
}
