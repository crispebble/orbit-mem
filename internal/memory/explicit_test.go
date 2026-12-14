package memory

// 명시 지시 표시(명세 U-11, 계획 ORBIT-96 T3). 사람이 `/orbit-mem:memory <인자>`를 직접 친 턴에는 그 발언 시각으로 표시를 남기고,
// 그 대화의 어느 세션에도 표시보다 늦은 사람 발언이 없고 1시간 안일 때만 묻지 않는 길이 열린다. 실패는 닫힌 쪽이다.

import (
	"testing"
	"time"
)

func TestIsSkillCall_인자가_있는_스킬_호출만_표시다(t *testing.T) {
	for in, want := range map[string]bool{
		"/orbit-mem:memory 반말로 바꿔줘":    true,
		"  /orbit-mem:memory\n여러 줄 인자": true,
		"/orbit-mem:memory":            false, // 인자 없는 호출은 표시가 아니다
		"/orbit-mem:memory   ":         false,
		"/orbit-mem:memoryx 인자":        false,
		"/orbit-mem:proposals 인자":      false,
		"앞에 글 /orbit-mem:memory 인자":    false, // 줄머리가 아니면 사람이 언급한 것이다
		"반말로 바꿔줘":                      false,
		"<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args>반말로 바꿔줘</command-args>": true,
		"<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args></command-args>":        false,
		"<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>":                                       false,
		"": false,
		"/orbit-mem:memory\n<system-reminder>x</system-reminder>":    false, // 알림 블록은 인자가 아니다
		"/orbit-mem:memory 인자\n<system-reminder>x</system-reminder>": true,
		"<system-reminder>x</system-reminder>\n/orbit-mem:memory 인자": true,
	} {
		if got := IsSkillCall(in); got != want {
			t.Errorf("IsSkillCall(%q) = %v, want %v", in, got, want)
		}
	}
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func explicitEnv(t *testing.T) (*Store, time.Time) {
	s := supStore(t)
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return at }
	return s, at
}

func TestExplicitTurn_표시_뒤_사람_발언이_없을_때만_참이다(t *testing.T) {
	s, at := explicitEnv(t)
	sessions := []string{"A", "B"} // /clear로 이어진 대화: 처음 세션과 지금 세션
	if ok, err := s.ExplicitTurn("claude", sessions, ms(at)); err != nil || ok {
		t.Fatalf("표시 없음 = %v, %v", ok, err)
	}
	if err := s.MarkExplicitTurn("claude", "B", ms(at), "/orbit-mem:memory 반말로 바꿔줘"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUtterance("claude", "B", "/orbit-mem:memory 반말로 바꿔줘", at); err != nil {
		t.Fatal(err)
	}
	now := ms(at.Add(time.Minute))
	if ok, err := s.ExplicitTurn("claude", sessions, now); err != nil || !ok {
		t.Fatalf("스킬 턴 = %v, %v", ok, err)
	}
	// 같은 호스트의 다른 대화(세션)는 이 표시를 쓰지 못한다.
	if ok, _ := s.ExplicitTurn("claude", []string{"Z"}, now); ok {
		t.Fatal("다른 대화가 표시를 썼다")
	}
	if ok, _ := s.ExplicitTurn("codex", sessions, now); ok {
		t.Fatal("다른 호스트가 표시를 썼다")
	}
	// 같은 턴의 기록 줄(훅보다 10ms 늦은 시각의 태그 꼴)은 표시를 깨지 않는다.
	echo := "<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args>반말로 바꿔줘</command-args>"
	if err := s.RecordUtterance("claude", "B", echo, at.Add(10*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ExplicitTurn("claude", sessions, now); err != nil || !ok {
		t.Fatalf("자기 기록 줄이 표시를 깼다 = %v, %v", ok, err)
	}
	// 턴 도중 사람이 보낸 글(대화 기록 따라잡기로만 들어온다)이 있으면 닫힌다.
	if err := s.RecordUtterance("claude", "B", "아니 잠깐 그건 빼", at.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ExplicitTurn("claude", sessions, now); ok {
		t.Fatal("표시보다 늦은 발언이 있는데 참이다")
	}
}

func TestExplicitTurn_처음_세션의_늦은_발언과_1시간_넘은_표시는_닫는다(t *testing.T) {
	s, at := explicitEnv(t)
	if err := s.MarkExplicitTurn("claude", "B", ms(at), "/orbit-mem:memory 인자"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUtterance("claude", "A", "다른 세션의 늦은 말", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"A", "B"}, ms(at.Add(time.Minute))); ok {
		t.Fatal("처음 세션의 늦은 발언이 있는데 참이다")
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"B"}, ms(at.Add(time.Minute))); !ok {
		t.Fatal("대화에 속하지 않는 세션의 발언이 표시를 깼다")
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"B"}, ms(at.Add(time.Hour))); !ok {
		t.Fatal("정확히 1시간은 아직 안이다")
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"B"}, ms(at.Add(time.Hour+time.Millisecond))); ok {
		t.Fatal("1시간이 지난 표시가 참이다")
	}
}

func TestClearExplicitTurn_표시를_지운다(t *testing.T) {
	s, at := explicitEnv(t)
	_ = s.MarkExplicitTurn("claude", "B", ms(at), "/orbit-mem:memory 인자")
	if err := s.ClearExplicitTurn("claude", "B"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"B"}, ms(at)); ok {
		t.Fatal("지운 표시가 참이다")
	}
}

func TestLatestUtterance_대화의_가장_늦은_발언을_준다(t *testing.T) {
	s, at := explicitEnv(t)
	_ = s.RecordUtterance("claude", "A", "처음 말", at)
	_ = s.RecordUtterance("claude", "B", "나중 말", at.Add(time.Minute))
	_ = s.RecordUtterance("claude", "C", "다른 대화의 더 늦은 말", at.Add(time.Hour))
	got, hash, err := s.LatestUtterance("claude", []string{"A", "B"})
	if err != nil || got != ms(at.Add(time.Minute)) || hash == "" {
		t.Fatalf("latest = %d %q %v", got, hash, err)
	}
	if got, _, _ := s.LatestUtterance("claude", []string{"Q"}); got != 0 {
		t.Fatalf("없는 대화 = %d", got)
	}
}

func TestTidy_한_시간_지난_명시_지시_표시를_지운다(t *testing.T) {
	s, at := explicitEnv(t)
	_ = s.MarkExplicitTurn("claude", "old", ms(at.Add(-2*time.Hour)), "/orbit-mem:memory a")
	_ = s.MarkExplicitTurn("claude", "new", ms(at.Add(-10*time.Minute)), "/orbit-mem:memory b")
	if err := s.PruneExplicitTurns(ms(at)); err != nil {
		t.Fatal(err)
	}
	var keys []string
	rows, err := s.db.Query(`SELECT key FROM meta WHERE key LIKE 'explicit.%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		keys = append(keys, k)
	}
	if len(keys) != 1 || keys[0] != "explicit.claude.new" {
		t.Fatalf("남은 표시 = %v", keys)
	}
	s.Tidy(TidyOptions{LedgerWindowDays: 1})
}

// 알림 블록이 붙은 호출의 인자에는 알림 글이 들어가지 않아, 기록의 같은 호출 줄(알림 없음)이 표시를 깨지 않는다.
func TestExplicitTurn_알림_블록은_자기_기록_줄_해시에_들어가지_않는다(t *testing.T) {
	s, at := explicitEnv(t)
	prompt := "/orbit-mem:memory 반말로 바꿔줘\n<system-reminder>호스트 알림</system-reminder>"
	if err := s.MarkExplicitTurn("claude", "B", ms(at), prompt); err != nil {
		t.Fatal(err)
	}
	echo := "<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args>반말로 바꿔줘</command-args>"
	if err := s.RecordUtterance("claude", "B", echo, at.Add(10*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ExplicitTurn("claude", []string{"B"}, ms(at)); err != nil || !ok {
		t.Fatalf("알림이 해시를 어긋나게 했다 = %v, %v", ok, err)
	}
}

func TestClearExplicitTurn_다른_세션의_표시는_그대로다(t *testing.T) {
	s, at := explicitEnv(t)
	_ = s.MarkExplicitTurn("claude", "B", ms(at), "/orbit-mem:memory 인자")
	if err := s.ClearExplicitTurn("claude", "none"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ExplicitTurn("claude", []string{"B"}, ms(at)); !ok {
		t.Fatal("다른 세션의 표시가 지워졌다")
	}
}
