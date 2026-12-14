package host_test

import (
	"testing"

	"github.com/crispebble/orbit-mem/internal/host"
)

// 명시 지시 표시(명세 U-11, 계획 ORBIT-96 T3): 요청 훅이 사람이 친 `/orbit-mem:memory <인자>`를 원문 그대로 보고 그 발언 시각으로
// 표시를 남긴다. 인자 없는 호출은 표시가 아니고, 스킬이 아닌 사람 요청은 표시를 지운다. 사람이 아닌 요청은 건드리지 않는다.

func explicitNow(t *testing.T, e *env, session string) bool {
	t.Helper()
	s := e.store()
	ok, err := s.ExplicitTurn("host-x", []string{session}, s.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestRecall_스킬_호출은_명시_지시_표시를_남기고_다음_사람_요청이_지운다(t *testing.T) {
	e := newEnv(t)
	e.store() // 요청 훅은 DB를 만들지 않는다
	a := e.adapter("s-1")
	a.recall(host.OpRecall, map[string]any{"prompt": "/orbit-mem:memory 이제 답은 존댓말로 바꿔줘"})
	e.svc.Wait()
	if !explicitNow(t, e, "s-1") {
		t.Fatal("스킬 호출이 표시를 남기지 않았다")
	}
	if explicitNow(t, e, "s-2") {
		t.Fatal("다른 세션에 표시가 생겼다")
	}
	// 사람이 아닌 요청은 표시를 건드리지 않는다.
	a.recall(host.OpRecall, map[string]any{"prompt": "서브에이전트 보고", "origin": "agent"})
	e.svc.Wait()
	if !explicitNow(t, e, "s-1") {
		t.Fatal("사람이 아닌 요청이 표시를 지웠다")
	}
	a.recall(host.OpRecall, map[string]any{"prompt": "다음 요청은 그냥 말로 할게 로그는 짧게"})
	e.svc.Wait()
	if explicitNow(t, e, "s-1") {
		t.Fatal("스킬이 아닌 사람 요청이 표시를 지우지 않았다")
	}
}

func TestRecall_인자_없는_스킬_호출은_표시가_아니다(t *testing.T) {
	e := newEnv(t)
	e.store() // 요청 훅은 DB를 만들지 않는다
	a := e.adapter("s-1")
	for _, p := range []string{"/orbit-mem:memory", "/orbit-mem:memory   ", "/orbit-mem:proposals 목록"} {
		a.recall(host.OpRecall, map[string]any{"prompt": p})
	}
	e.svc.Wait()
	if explicitNow(t, e, "s-1") {
		t.Fatal("표시가 아닌 호출이 표시를 남겼다")
	}
}

// 호스트가 태그 꼴로 넘겨도(대화 기록의 모양) 같은 호출이다. 태그 블록을 벗기기 전의 원문으로 판정한다.
func TestRecall_태그_꼴의_스킬_호출도_표시를_남긴다(t *testing.T) {
	e := newEnv(t)
	e.store() // 요청 훅은 DB를 만들지 않는다
	a := e.adapter("s-1")
	a.recall(host.OpRecall, map[string]any{"prompt": "<command-message>orbit-mem:memory</command-message>\n<command-name>/orbit-mem:memory</command-name>\n<command-args>반말로 바꿔줘</command-args>"})
	e.svc.Wait()
	if !explicitNow(t, e, "s-1") {
		t.Fatal("태그 꼴 호출이 표시를 남기지 않았다")
	}
}
