package inject

import "testing"

// 묶음에 들지 않은 결과·알림 줄은 보인 것으로 닫지 않는다(다음 세션 시작이 한 번 더 낸다).
func TestLearnNotice_keep은_묶음에_들지_않은_결과와_알림_줄을_보인_것으로_닫지_않는다(t *testing.T) {
	s := store(t)
	finishedRun(t, s, `{"stale":1}`)
	if _, err := s.DB().Exec(`INSERT INTO meta(key,value) VALUES('learn.misses','3') ON CONFLICT(key) DO UPDATE SET value='3'`); err != nil {
		t.Fatal(err)
	}
	lines, n := learnNoticeLines(s, true)
	if len(lines) != 2 {
		t.Fatalf("결과·알림 두 줄: %q", lines)
	}
	n.keep(s, "줄이 없는 묶음")
	if v, _ := s.LearnView(); v.Result == nil || !v.Alert {
		t.Fatalf("줄이 묶음에 없으면 닫지 않는다: %+v", v)
	}
	n.keep(s, "앞\n"+lines[0])
	if v, _ := s.LearnView(); v.Result != nil || !v.Alert {
		t.Fatalf("결과 줄만 들었으면 결과만 닫는다: %+v", v)
	}
	n.keep(s, lines[1])
	if v, _ := s.LearnView(); v.Alert {
		t.Fatal("알림 줄이 들었으면 알림을 닫는다")
	}
}

// 지시 한 줄은 AI가 읽는 글이라 사람의 언어 설정과 상관없이 한국어다.
func TestCleanupInstruction_언어_설정과_상관없이_한국어다(t *testing.T) {
	inLang(t, "en")
	if got := CleanupInstruction(testTicket); got != "[orbit-mem 정리] 하던 일은 그대로 이어 가고, 뒤에서 orbit-mem:cleanup 에이전트를 백그라운드로 띄워라. 잠금 표: "+testTicket {
		t.Fatalf("%q", got)
	}
}
