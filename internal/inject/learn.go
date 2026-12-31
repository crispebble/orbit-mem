package inject

// 배우는 정리의 문맥 줄. 세 줄이다.
//
//   - 지시(CleanupInstruction): 첫 사람 요청의 훅 주입 끝에 붙는 한 줄. 뒤에서 정리 에이전트를 백그라운드로 띄우라는 말과 잠금
//     표를 담는다. 표 원문이 사는 곳은 이 줄뿐이다(DB에는 해시만 있다). 표는 앞뒤가 공백·구두점인 낱말로 둔다: 호스트의 허용 훅
//     (host.gate)은 base64url 글자가 이어진 덩이 가운데 정확히 43자인 것을 표로 찾는다.
//   - 지난 결과(learnResultLine): 정리가 끝난 뒤 처음 시작하는 세션의 알림 줄. 끝낸 정리는 바뀐 것이 0이면 줄이 없다. 재료를
//     받고 끝내지 않은 채 만료된 정리는 바뀐 것이 있으면 끝내지 않았다는 결과 줄, 없으면 멈췄다는 줄이 늘 나온다: 에이전트가
//     done을 건너뛰어도 사람이 그 정리를 한 번은 알게 한다(통합 검토 지적 M1). 어느 줄이든 정리마다 한 번이다(shown_at).
//   - 미실행 알림(learnAlertLine): 정리를 시켰는데 에이전트가 세 번 연속 시작되지 않았을 때 한 번.
//
// 글은 i18n(learn.*)에서 읽어 사람의 언어를 따른다. 결과·알림 줄은 세션 시작의 알림 줄(notice.go)과 같은 자리·같은 글자 한도
// (묶음의 안내 줄 몫)를 쓰고, 지시는 요청 훅의 한도(MaxHookRunes) 안에서 회상 몫을 줄여(Options.Reserve) 늘지 않게 한다.

import (
	"strings"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// CleanupInstruction is the one line that tells the session to start the cleanup agent in the background and
// carries the lock ticket. It has no line break, asks nothing of the person and names no tool.
//
// The line is for the AI, not the person, so its language does not follow the person's setting: it is always the
// Korean wording (the one measured in T0b, and the one the conductor's exception rule matches), through TIn as the
// package's other AI-facing text is. The English value of the key is a translation kept so the catalogs match.
func CleanupInstruction(ticket string) string {
	return i18n.TIn(i18n.KO, "learn.instruction", ticket)
}

// WithLine is the injection with line added after its text (on its own line). The ids and marks stay: a line
// names no memory.
func (in Injection) WithLine(line string) Injection {
	line = strings.TrimSpace(line)
	if line == "" {
		return in
	}
	if in.Text != "" {
		in.Text += "\n"
	}
	in.Text += line
	in.Chars = utf8.RuneCountInString(in.Text)
	if in.MemoryIDs == nil {
		in.MemoryIDs = []string{}
	}
	return in
}

// learnResultLine is the line of the last cleanup's result, "" when there is nothing to tell: a finished run that
// changed nothing the line counts. A run that stopped unfinished always has a line, with its counts when it has any.
func learnResultLine(r memory.LearnResult) string {
	var parts []string
	for _, kind := range memory.LearnKinds {
		if n := r.Counts[kind]; n > 0 {
			parts = append(parts, learnCountPart(kind, n))
		}
	}
	counts := strings.Join(parts, " · ")
	switch {
	case r.Unfinished && r.Total() == 0:
		return i18n.T("learn.unfinished")
	case r.Unfinished:
		return i18n.T("learn.result_unfinished", counts)
	case r.Total() == 0:
		return ""
	}
	return i18n.T("learn.result", counts)
}

// learnCountPart is how the result line names n applied items of one kind of the cleanup's report.
func learnCountPart(kind string, n int) string {
	switch kind {
	case memory.LearnAdd:
		return i18n.T("learn.count.add", n)
	case memory.LearnSupersede:
		return i18n.T("learn.count.supersede", n)
	case memory.LearnEdit:
		return i18n.T("learn.count.edit", n)
	case memory.LearnRemove:
		return i18n.T("learn.count.remove", n)
	case memory.LearnMerge:
		return i18n.T("learn.count.merge", n)
	case memory.LearnPin:
		return i18n.T("learn.count.pin", n)
	case memory.LearnUnpin:
		return i18n.T("learn.count.unpin", n)
	case memory.LearnTopic:
		return i18n.T("learn.count.topic", n)
	case memory.LearnLink:
		return i18n.T("learn.count.link", n)
	case memory.LearnResolve:
		return i18n.T("learn.count.resolve", n)
	default: // memory.LearnCorrection
		return i18n.T("learn.count.correction", n)
	}
}

// learnAlertLine is the line that says the cleanup was asked for misses times in a row and never started.
func learnAlertLine(misses int) string {
	return i18n.T("learn.alert", misses)
}

// learnNotice is what a session start's learning lines keep once the bundle is settled.
type learnNotice struct {
	runID      string // 보일 결과가 있는 정리(바뀐 것이 0이어도 닫는다)
	resultLine string // "" = 줄이 없다
	alertToken string
	alertLine  string
}

// learnNoticeLines are the result and alert lines of a session start that is making a bundle. They are read
// without a write (memory.Store.LearnView), so they work on a connection that cannot write; a read that fails
// gives no line. The result line comes whatever autoLearn says (it tells what already happened); the alert only
// while the cleanup is asked for.
func learnNoticeLines(s *memory.Store, autoLearn bool) ([]string, learnNotice) {
	var n learnNotice
	v, err := s.LearnView()
	if err != nil {
		return nil, n
	}
	var lines []string
	if v.Result != nil {
		n.runID = v.Result.RunID
		if n.resultLine = learnResultLine(*v.Result); n.resultLine != "" {
			lines = append(lines, n.resultLine)
		}
	}
	if autoLearn && v.Alert {
		n.alertToken, n.alertLine = v.AlertToken, learnAlertLine(v.Misses)
		lines = append(lines, n.alertLine)
	}
	return lines, n
}

// keep records what the bundle's text told. A write that fails is dropped: the line comes once more at the next
// session start, never the other way round.
func (n learnNotice) keep(s *memory.Store, text string) {
	if n.runID != "" && (n.resultLine == "" || strings.Contains(text, n.resultLine)) {
		_ = s.LearnShownThrough(n.runID)
	}
	if n.alertLine != "" && strings.Contains(text, n.alertLine) {
		_ = s.LearnAlertTold(n.alertToken)
	}
}
