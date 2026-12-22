package inject

// 갈무리 줄(명세 · orbit-mem 2판 12절, 계획 T5): 한 세션의 사람 요청 10번째·20번째…마다 요청 훅이 붙이는 한 줄이다. 세션이
// 스스로 다시 쓸 것을 남기게 한다. 서브에이전트에는 붙이지 않고(부르는 쪽이 정한다), 간격은 저장소 설정 nudgeInterval이다
// (memory.Store.NudgeInterval, 기본 10, 0이면 끔). 줄은 200자 이하이고 요청 훅의 한도(MaxHookRunes) 안에서 회상 몫을 줄여(Reserve)
// 한도를 늘리지 않는다. 보이는 자리는 이 함수 하나다: 지표가 셀 때(계획 T10)는 Injection.NudgeShown을 읽는다.

import "strings"

// MaxNudgeRunes is the most a nudge line has (명세 12절).
const MaxNudgeRunes = 200

// nudgeText is the line: ask for what is worth keeping from the conversation so far, and for a stale core to be
// fixed. It names the tools, since the line is for the AI.
const nudgeText = "[" + Label + " 갈무리] 지난 대화에 다시 쓸 사실·결정·교정이 있으면 memory_save로 남기고, 상시 핵심이 낡았으면 memory_update로 고친다."

// NudgeLine is the line the request after promptsBefore requests of the session carries, or "" when it is not one
// of the interval's (the 10th, 20th, ... with interval 10) or the interval is 0 (off). promptsBefore is the count
// the session had before this request (memory.Store.SessionPromptCount): the request is the next one.
func NudgeLine(interval, promptsBefore int) string {
	if interval <= 0 || promptsBefore < 0 || (promptsBefore+1)%interval != 0 {
		return ""
	}
	return nudgeText
}

// NudgeReserve is the runes the host keeps for a nudge line (with the line break before it) when it will add one.
func NudgeReserve() int { return runes(nudgeText) + 1 }

// WithNudge is the injection with the nudge line added after its text, and NudgeShown set. An empty line leaves
// it as it was.
func (in Injection) WithNudge(line string) Injection {
	if strings.TrimSpace(line) == "" {
		return in
	}
	in = in.WithLine(line)
	in.NudgeShown = true
	return in
}
