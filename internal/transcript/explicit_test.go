package transcript

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// 명시 지시(계획 ORBIT-96 T3·검토 H1·M4): 따라잡기는 기록을 끝까지 읽었을 때만 확인된다. 사람이 친 스킬 호출의 기록 줄은 훅보다
// 늦게 읽혀도 표시를 깨지 않는다(진짜 읽는 쪽을 지난다).

func TestCatchUpConfirmed_읽지_못하면_모두_실패다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	if _, err := (Reader{}).CatchUpConfirmed(s, host, "A"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("읽은 적 없는 기록 = %v", err)
	}
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("첫 세션", 1))
	readAs(t, s, "A", a)
	cur, err := Reader{}.CatchUpConfirmed(s, host, "A")
	if err != nil || cur != "A" {
		t.Fatalf("읽은 기록 = %q %v", cur, err)
	}
	// 기록 파일이 사라지면 읽었다고 하지 못한다.
	b := filepath.Join(dir, "B.jsonl")
	writeLines(t, b, derivedFrom("A", "clear"), said("두 번째", 2))
	readAs(t, s, "B", b)
	if cur, err := (Reader{}).CatchUpConfirmed(s, host, "A"); err != nil || cur != "B" {
		t.Fatalf("clear 뒤 = %q %v", cur, err)
	}
	// 이어진 세션이 둘이면 불확실이다.
	c := filepath.Join(dir, "C.jsonl")
	writeLines(t, c, derivedFrom("A", "clear"), said("또 다른 이음", 3))
	readAs(t, s, "C", c)
	if _, err := (Reader{}).CatchUpConfirmed(s, host, "A"); !errors.Is(err, ErrSessionUnsure) {
		t.Fatalf("이음이 둘 = %v", err)
	}
}

func TestCatchUpConfirmed_기록의_상한에_걸리면_실패다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("처음", 1))
	readAs(t, s, "A", a)
	var lines [][]byte
	for i := 0; i < 20; i++ {
		lines = append(lines, said("말 "+string(rune('가'+i))+" 번째 발언입니다", 2))
	}
	writeLines(t, a, append([][]byte{said("처음", 1)}, lines...)...)
	r := Reader{MaxHeard: 1}
	if _, err := r.CatchUpConfirmed(s, host, "A"); !errors.Is(err, ErrNotCaughtUp) {
		t.Fatalf("한도에서 멈춤 = %v", err)
	}
}

// 진짜 읽는 쪽: 훅이 남긴 표시와 기록의 호출 줄(태그 꼴, 훅보다 10ms 늦은 시각)을 따라잡은 뒤에도 표시가 산다. 뒤이은 사람 글은 깬다.
func TestCatchUpConfirmed_스킬_호출의_기록_줄은_표시를_깨지_않고_뒤의_발언은_깬다(t *testing.T) {
	s, dir := testStore(t), t.TempDir()
	a := filepath.Join(dir, "A.jsonl")
	writeLines(t, a, said("앞선 요청", 1))
	readAs(t, s, "A", a)
	hook := time.Now().Truncate(time.Millisecond)
	s.Now = func() time.Time { return hook }
	prompt := "/orbit-mem:memory 반말로 바꿔줘"
	if err := s.RecordUtterance(host, "A", prompt, hook); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkExplicitTurn(host, "A", hook.UnixMilli(), prompt); err != nil {
		t.Fatal(err)
	}
	echo := userLine(map[string]any{"timestamp": hook.Add(10 * time.Millisecond).UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "user", "content": "<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args>반말로 바꿔줘</command-args>"}})
	writeLines(t, a, said("앞선 요청", 1), echo)
	sessions, err := (Reader{}).CatchUpConfirmed(s, host, "A")
	if err != nil {
		t.Fatal(err)
	}
	if at, _, _ := s.LatestUtterance(host, []string{sessions}); at != hook.Add(10*time.Millisecond).UnixMilli() {
		t.Fatalf("기록 줄이 발언으로 읽히지 않았다(시험이 아무것도 보지 않는다): %d", at)
	}
	if ok, err := s.ExplicitTurn(host, []string{sessions}, hook.UnixMilli()); err != nil || !ok {
		t.Fatalf("자기 기록 줄이 표시를 깼다 = %v %v", ok, err)
	}
	later := userLine(map[string]any{"timestamp": hook.Add(time.Minute).UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "user", "content": "아 잠깐 그건 빼 줘"}})
	writeLines(t, a, said("앞선 요청", 1), echo, later)
	if _, err := (Reader{}).CatchUpConfirmed(s, host, "A"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ExplicitTurn(host, []string{"A"}, hook.UnixMilli()); ok {
		t.Fatal("턴 도중 보낸 글이 있는데 표시가 산다")
	}
}
