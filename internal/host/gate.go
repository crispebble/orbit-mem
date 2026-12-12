package host

import (
	"encoding/base64"
	"strings"
)

// 정리 에이전트 허용(계획 · 묻지 않고 알아서 하는 기억 관리 T3, 사용자 결정 「플러그인 훅으로 허용」). 호스트의 자동 권한
// 판정은 훅이 시킨 백그라운드 에이전트 실행을 사용자 요청 밖의 일로 보아 막는다. 호스트가 에이전트를 띄우기 직전에 gate op를
// 부르면, 그 호출이 orbit-mem이 발급한 살아 있는 정리 잠금 표를 가진 정리 에이전트일 때만 허용을 돌려준다. 이 op는 사용자의
// 권한 판정을 건너뛰게 하므로 허용 조건을 좁게 둔다:
//
//   - 에이전트 종류가 정확히 CleanupAgentKind다(대소문자·앞뒤 글자·접두가 다르면 아니다).
//   - 위임 글(task)에서 뽑은 표 후보 가운데 하나가 memory.Store.LearnTicketValid로 살아 있다(발급됨·끝나지 않음·만료 안 됨).
//
// 그 밖의 모든 경우(다른 종류, 표 없음·만료·형식 틀림, DB 없음·옛 버전·새 버전, 시간 초과)는 허용하지 않는다(Gate.Allow false 또는
// 오류). 거부를 내지는 않는다: 결정을 하지 않는 것이고, 호스트는 평소 권한 판정대로 간다. 실패는 늘 허용하지 않는 쪽이다.
// 이 허용이 안전한 것은 정리 에이전트 정의의 도구 허용 목록이 그 에이전트가 할 수 있는 일을 묶기 때문이다. 그래서 어댑터는 측정한
// 호출 꼴(도구 입력의 정해진 칸)만 gate에 넘기고, 에이전트의 실행 방식을 바꿀 수 있는 다른 칸이 있는 호출은 넘기지 않는다.
//
// 표 원문이 남지 않는 범위: 이 op의 결과·사건·오류(오류 사건은 op와 코드만)에는 없다. 정리 에이전트 종류(대소문자 무시)의 위임
// 글은 tool-context가 저장하지 않는다(delegate). 호스트가 남기는 대화 기록과 다른 종류의 에이전트에게 준 위임 글은 이 범위 밖이다.

// CleanupAgentKind is the agent kind of orbit-mem's learning cleanup agent, the one kind gate may allow.
const CleanupAgentKind = "orbit-mem:cleanup"

// Gate is the result of gate: whether the host may start the agent without asking.
type Gate struct {
	Allow bool `json:"allow"`
}

const (
	// ticketRunes is the length of a learning ticket (memory.LearnAcquire: 32 random bytes, unpadded base64url).
	ticketRunes = 43
	ticketBytes = 32
	// maxTicketTries bounds how many candidates of one task gate looks up.
	maxTicketTries = 4
)

// ticketCandidates are the learning ticket candidates of a task: each maximal run of base64url letters
// (A-Z a-z 0-9 - _) that is exactly ticketRunes long and decodes strictly to ticketBytes, in the order they
// come, at most maxTicketTries. So a ticket after 「잠금 표:」, in backticks or alone is found, and one glued
// to other letters of its alphabet is not (it is then a longer run).
func ticketCandidates(task string) []string {
	var out []string
	isTicket := func(r rune) bool {
		return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_'
	}
	for _, run := range strings.FieldsFunc(task, func(r rune) bool { return !isTicket(r) }) {
		if len(run) != ticketRunes {
			continue
		}
		if b, err := base64.RawURLEncoding.Strict().DecodeString(run); err != nil || len(b) != ticketBytes {
			continue
		}
		out = append(out, run)
		if len(out) == maxTicketTries {
			break
		}
	}
	return out
}

// gate decides whether the agent of the request may start without the host asking (the rules in this
// file's head). A request of another kind or without a ticket candidate is not allowed without opening
// the DB. A DB this binary does not read is an error: no decision.
func (c *call) gate() (any, *Error) {
	if c.req.AgentKind != CleanupAgentKind {
		return Gate{}, nil
	}
	tickets := ticketCandidates(c.req.Task)
	if len(tickets) == 0 {
		return Gate{}, nil
	}
	if err := c.openRead(); err != nil {
		return nil, err
	}
	for _, t := range tickets {
		if c.store.LearnTicketValid(t) {
			return Gate{Allow: true}, nil
		}
	}
	return Gate{}, nil
}

// trail reads the part of the conversation record at the request's trail that was not read yet and records
// what the person said there under the request's session (Setup.Utterances, the same reader recall's record
// stage uses), for a host that reads it when a turn ends. It injects, recalls and logs nothing. A request
// without a session or a trail, or a Service without a reader, reads nothing. A trail that is missing or
// unreadable is skipped by the reader (V-10); a read that fails is the error of the op.
//
// It reads once. A read that stops at its limits (32 utterances, 8,000 words) has moved the cursor past what
// it recorded, and the next read (the next request's recall, the next turn's trail or a save's catch-up) goes
// on from there: a turn's end holds the session's newest words, and one read keeps within the op's limit.
func (c *call) trail() (any, *Error) {
	src := c.svc.setup.Utterances
	if src == nil || strings.TrimSpace(c.req.Trail) == "" || c.req.Session == "" {
		return OK{OK: true}, nil
	}
	if err := c.openRead(); err != nil {
		return nil, err
	}
	if err := src.Record(c.store, c.req.Host, c.req.Session, c.req.Trail); err != nil {
		return nil, &Error{Code: CodeInternal, Message: err.Error()}
	}
	if c.late() {
		return nil, fail(CodeTimeout)
	}
	return OK{OK: true}, nil
}
