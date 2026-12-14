package memory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 명시 지시(명세 U-11·U-12, 계획 ORBIT-96 T3). 사용자 말을 담은 규칙·결정을 AI가 바꾸면 먼저 묻는데(confirm.go), 사용자가
// 바꾸라고 직접 말한 때까지 묻는 것은 번거롭다. 묻지 않고 지나가는 길은 둘이며, 어느 쪽이든 낱말의 뜻은 부르는 AI가 판단하고
// orbit-mem은 뜻을 판단하지도 모델을 부르지도 않는다. 시각과 기록만 본다.
//
//   - 스킬(U-11): 사람이 `/orbit-mem:memory <인자>`를 직접 친 요청 훅이 그 발언 시각으로 표시를 남긴다(meta 표, 스키마 변경 없음).
//     표시는 그 뒤로 그 대화의 어느 세션에도 표시보다 늦은 사람 발언이 없고 1시간 안일 때만 쓰인다(ExplicitTurn).
//   - 말(U-12): 호출이 지시 문장을 대고 그 문장이 그 대화의 가장 최근 사람 발언과 맞을 때다(서버가 LatestUtterance로 판정).
//
// 두 길 모두 ConfirmWords.Explicit이 표시하고, 원장에는 「명시 지시: 스킬·말」로 남는다(recordConfirmed*Tx).

// ExplicitKind is which exemption let a change of the user's rule or decision go without asking.
type ExplicitKind string

const (
	// ExplicitSkill: the person typed the memory skill with arguments this turn (U-11).
	ExplicitSkill ExplicitKind = "skill"
	// ExplicitSaid: the call named the user's instruction and it is the conversation's latest person utterance (U-12).
	ExplicitSaid ExplicitKind = "said"
)

// ExplicitTTL is how long a skill-call mark stays good.
const ExplicitTTL = time.Hour

const metaExplicitPrefix = "explicit."

// skillName is the skill whose typed call is the mark; the host sends it as typed, `/<plugin>:<skill> <args>`.
const skillName = "orbit-mem:memory"

// reminderBlock is a system notice the host appends to a prompt (the same shape inject.PersonWords strips).
var reminderBlock = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

var skillTagCall = regexp.MustCompile(`(?s)^(?:<command-message>[^<]*</command-message>\s*)?<command-name>/` + regexp.QuoteMeta(skillName) +
	`</command-name>\s*(?:<command-args>(.*?)</command-args>)?\s*$`)

// skillArgs gives the arguments of a typed call of the memory skill and whether the prompt is one. The hook
// receives the line as typed ("/orbit-mem:memory 인자", hooks docs); the conversation record shows the
// `<command-name>` form, which is read too. The prompt is judged as the host sent it, before inject.PersonWords
// strips any tag blocks.
func skillArgs(prompt string) (string, bool) {
	// 호스트가 요청 뒤에 붙이는 알림 블록은 사람 글이 아니다: 걷어낸 글로 판정하고 인자에도 넣지 않는다(PersonWords와 같다).
	p := strings.TrimSpace(reminderBlock.ReplaceAllString(prompt, ""))
	if m := skillTagCall.FindStringSubmatch(p); m != nil {
		return strings.TrimSpace(m[1]), true
	}
	if rest, ok := strings.CutPrefix(p, "/"+skillName); ok && rest != "" && strings.TrimLeft(rest, " \t\r\n") != rest {
		return strings.TrimSpace(rest), true
	}
	return "", false
}

// IsSkillCall says whether prompt, as the request hook received it, is the person's typed call of the memory
// skill with arguments. A bare call without arguments is not a mark: the person told nothing to change.
func IsSkillCall(prompt string) bool {
	args, ok := skillArgs(prompt)
	return ok && args != ""
}

// skillEcho is how the conversation record shows the typed call (its `<command-name>` lines).
func skillEcho(args string) string {
	return "<command-message>" + skillName + "</command-message>\n<command-name>/" + skillName + "</command-name>\n<command-args>" + args + "</command-args>"
}

func explicitKey(host, session string) string { return metaExplicitPrefix + host + "." + session }

// MarkExplicitTurn keeps that the person typed the memory skill with arguments in session of host at at (Unix ms,
// the time the same request's utterance is recorded with). It also keeps which utterance the conversation record
// will show the same call as (skillEcho): the record's line is read a little later than the hook ran, so without
// this the call's own record would count as a later person utterance and spoil its mark. A prompt that is not a
// skill call marks nothing.
func (s *Store) MarkExplicitTurn(host, session string, at int64, prompt string) error {
	args, ok := skillArgs(prompt)
	if !ok || args == "" || host == "" || session == "" {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	own := ""
	if words, _ := quoteWords(MaskSecrets(skillEcho(args))); len(words) > 0 {
		salt, err := utteranceSaltTx(tx, true)
		if err != nil {
			return err
		}
		own = pieceHash(salt, fullKey(words))
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		explicitKey(host, session), strconv.FormatInt(at, 10)+":"+own); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearExplicitTurn drops the mark of session: a later person request that is not a skill call ends it.
func (s *Store) ClearExplicitTurn(host, session string) error {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM meta WHERE key=?`, explicitKey(host, session)).Scan(&n); err != nil || n == 0 {
		return err // 표시가 없으면 쓰기 잠금을 잡지 않는다(대부분의 요청이다)
	}
	_, err := s.db.Exec(`DELETE FROM meta WHERE key=?`, explicitKey(host, session))
	return err
}

// ExplicitTurn says whether the person's typed skill call is still the last thing the person said in this
// conversation (U-11): one of sessions (the sessions the conversation went on in) carries a mark not older than
// ExplicitTTL at now, and none of them has a person utterance later than the latest mark. The call's own record
// in the conversation record is not later. The caller catches up with the conversation record first, so
// messages sent while the turn ran are among the utterances. A failure is false.
func (s *Store) ExplicitTurn(host string, sessions []string, now int64) (bool, error) {
	if host == "" || len(sessions) == 0 {
		return false, nil
	}
	var mark int64
	var own string
	for _, sess := range sessions {
		var v string
		err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, explicitKey(host, sess)).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return false, err
		}
		a, h, _ := strings.Cut(v, ":")
		at, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			continue
		}
		if at > mark {
			mark, own = at, h
		}
	}
	if mark == 0 || now-mark > ExplicitTTL.Milliseconds() || s.ExplicitGapAfter(host, sessions, mark) {
		return false, nil
	}
	b, _ := json.Marshal(sessions)
	var later int
	if err := s.db.QueryRow(`SELECT count(*) FROM utterances WHERE host=? AND session IN (SELECT value FROM json_each(?)) AND at > ?
		AND (full_hash = '' OR full_hash <> ?)`, host, string(b), mark, own).Scan(&later); err != nil {
		return false, err
	}
	return later == 0, nil
}

// LatestUtterance gives the time (Unix ms) and the salted identity hash of the latest person utterance recorded in
// sessions of host, 0 and "" when there is none. It writes nothing.
func (s *Store) LatestUtterance(host string, sessions []string) (int64, string, error) {
	if host == "" || len(sessions) == 0 {
		return 0, "", nil
	}
	b, _ := json.Marshal(sessions)
	var at int64
	var hash string
	err := s.db.QueryRow(`SELECT at, full_hash FROM utterances WHERE host=? AND session IN (SELECT value FROM json_each(?))
		ORDER BY at DESC LIMIT 1`, host, string(b)).Scan(&at, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return at, hash, err
}

// PruneExplicitTurns deletes the marks older than ExplicitTTL at now (the daily tidy).
func (s *Store) PruneExplicitTurns(now int64) error {
	_, err := s.db.Exec(`DELETE FROM meta WHERE key LIKE 'explicit.%' AND CAST(substr(value, 1, instr(value||':', ':')-1) AS INTEGER) < ?`,
		now-ExplicitTTL.Milliseconds())
	return err
}

// HasExplicitMark says whether any session of host has a skill-call mark not older than ExplicitTTL at now: the
// cheap check before the conversation is looked at (ExplicitTurn).
func (s *Store) HasExplicitMark(host string, now int64) (bool, error) {
	prefix := metaExplicitPrefix + host + "."
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM meta WHERE substr(key,1,?)=? AND CAST(substr(value, 1, instr(value||':', ':')-1) AS INTEGER) >= ?`,
		len(prefix), prefix, now-ExplicitTTL.Milliseconds()).Scan(&n)
	return n > 0, err
}

// metaGapPrefix keys the notes of a conversation record read past a part it did not look at (NoteTranscriptGap). It
// starts with metaExplicitPrefix so the daily tidy drops it after ExplicitTTL, and its tilde keeps it out of a
// host's own marks (explicitKey).
const metaGapPrefix = metaExplicitPrefix + "~gap."

// NoteTranscriptGap keeps that a read of the record of session (of host) moved its cursor past bytes it never
// looked at, now: the person may have said something there that no utterance record has. An explicit instruction
// (ExplicitTurn, ExplicitGapAfter) then cannot be sure of what the person said since, as a strict read alone
// cannot see a gap an earlier read already covered.
func (s *Store) NoteTranscriptGap(host, session string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		metaGapPrefix+host+"."+session, strconv.FormatInt(s.nowMs(), 10)+":")
	return err
}

// ExplicitGapAfter says whether a read of the record of any of sessions skipped a part at or after ref (Unix ms).
// A failure is true (closed).
func (s *Store) ExplicitGapAfter(host string, sessions []string, ref int64) bool {
	for _, sess := range sessions {
		var v string
		err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaGapPrefix+host+"."+sess).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return true
		}
		a, _, _ := strings.Cut(v, ":")
		if at, err := strconv.ParseInt(a, 10, 64); err != nil || at >= ref {
			return true
		}
	}
	return false
}
