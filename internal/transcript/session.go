package transcript

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 지금 세션 찾기와 저장 순간 따라잡기(계획 · 묻지 않고 알아서 하는 기억 관리 T3). MCP 서버는 뜰 때 받은 세션 id(A)만 안다.
// /clear 뒤에도 서버 프로세스는 그대로라 그 id는 낡는다(실측: 훅의 session_id는 새 값 B가 되고 서버의 환경 변수는 A 그대로).
// 새 세션의 기록 파일 머리에는 derived-from 줄(sessions[{id:A, via:clear}])이 있다. 그래서 A에서 시작해 이어진 세션을 따라간다.
//
// 따라가는 규칙:
//  1. 읽은 위치 표에서 parent_session=A이고 parent_via가 followVias인 세션을 찾는다(요청·Stop 훅이 기록을 읽을 때 적는다).
//  2. 표에 없으면 A의 기록 파일이 있는 폴더에서 머리의 derived-from이 id=A·via∈followVias인 다른 *.jsonl을 찾는다(새 세션의
//     첫 훅 때는 파일이 아직 없을 수 있어 표가 비어 있다). 파일 이름(확장자 앞)이 그 세션 id다.
//  3. 하나면 그 세션에서 다시 1부터, 없으면 지금 세션에서 멈춘다.
//
// 안전 실패: 한 세션에 이어진 세션이 둘 이상이거나, 고리가 있거나, maxHops를 넘으면 ErrSessionUnsure로 멈추고 아무 기록도
// 읽지 않는다. 추측해서 다른 대화의 기록을 읽지 않는다. 이어진 세션을 못 찾았을 때 A 그대로 읽는 것은 안전하다: A 자신의
// 기록이라 거기 있는 사람 말은 A에서 한 말이다(B의 말을 놓칠 뿐이고, 놓친 인용은 후보로 내려간다).
//
// fork·resume은 따르지 않는다: 이 둘은 새 프로세스로 뜨고 그 프로세스가 새 id를 받는다(실측). A를 이어받은 다른 대화의 기록은
// A를 아는 서버의 것이 아니다. compact는 따른다: -p에서는 id가 그대로였지만 실제 기록에 다른 파일로 이어진 compact 연결이 있어,
// 대화형 압축이 새 id를 만들고 서버는 그대로일 수 있다(확인 못 함). 이어진 쪽이 같은 서버의 대화라는 것은 clear와 같다.

// followVias are the derived-from words after which a conversation goes on under a new session id while a
// process started under the old one keeps running.
var followVias = []string{"clear", "compact"}

const (
	// maxHops bounds how many continuations Current follows.
	maxHops = 16
	// maxScanFiles bounds how many record files of a folder Current opens to find a continuation (the newest).
	maxScanFiles = 64
	// scanSlack is how much older than the parent's last read a continuation's file may look (clock steps).
	scanSlack = time.Minute
	// maxCatchUpRounds bounds the reads of one CatchUp when each stops at the record limits (Result.More).
	maxCatchUpRounds = 4
)

// ErrSessionUnsure means the session a conversation is in now could not be settled: more than one session
// carries it on, the continuations loop, or they go on past maxHops. Nothing is read then.
var ErrSessionUnsure = errors.New("transcript: the conversation's current session is not settled")

// Current gives the session the conversation that started as session (of host) is in now and its record
// file, by the rules in this file's head. It gives "" for both, with no error, when no record of session was
// read yet (its cursor holds the only path known). An unsettled session is ErrSessionUnsure; another error
// is the DB's. It writes nothing.
func (r Reader) Current(s *memory.Store, host, session string) (string, string, error) {
	if session == "" {
		return "", "", nil
	}
	c, found, err := s.TranscriptCursor(host, session)
	if err != nil || !found || c.Path == "" {
		return "", "", err
	}
	cur, path, since := session, c.Path, c.UpdatedAt
	seen := map[string]bool{session: true}
	for range maxHops {
		next, err := r.continuations(s, host, cur, path, since)
		if err != nil {
			return "", "", err
		}
		if len(next) == 0 {
			return cur, path, nil
		}
		if len(next) > 1 || seen[next[0].session] {
			return "", "", ErrSessionUnsure
		}
		cur, path, since = next[0].session, next[0].path, next[0].since
		seen[cur] = true
	}
	return "", "", ErrSessionUnsure
}

// child is a session that carries one on, with its record file and its last read (Unix ms, 0 if none).
type child struct {
	session, path string
	since         int64
}

// continuations are the sessions that carry session on: from the cursor table, else from the folder of
// path (the record of session).
func (r Reader) continuations(s *memory.Store, host, session, path string, since int64) ([]child, error) {
	kids, err := s.TranscriptChildren(host, session, followVias)
	if err != nil {
		return nil, err
	}
	var out []child
	for _, k := range kids {
		c, found, err := s.TranscriptCursor(host, k)
		if err != nil {
			return nil, err
		}
		if !found || c.Path == "" {
			return nil, ErrSessionUnsure // 표에 있으면서 경로가 없을 수는 없다: 어긋난 표를 믿지 않는다
		}
		out = append(out, child{session: k, path: c.Path, since: c.UpdatedAt})
	}
	if len(out) > 0 {
		return out, nil
	}
	return r.scan(session, path, since), nil
}

// scan finds in the folder of path the record files whose head names session as the one they carry on from
// by one of followVias. It looks at the newest maxScanFiles files changed since the parent's last read
// (less scanSlack); a file it cannot read is passed over.
func (r Reader) scan(session, path string, since int64) []child {
	if path == "" || !filepath.IsAbs(path) {
		return nil
	}
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type cand struct {
		name string
		mod  time.Time
	}
	var cands []cand
	floor := time.UnixMilli(since).Add(-scanSlack)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") || name == filepath.Base(path) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil || (since > 0 && info.ModTime().Before(floor)) {
			continue
		}
		cands = append(cands, cand{name, info.ModTime()})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })
	if len(cands) > maxScanFiles {
		cands = cands[:maxScanFiles]
	}
	var out []child
	for _, c := range cands {
		p := filepath.Join(dir, c.name)
		if carriesOn(p, session, orDefault(r.HeadBytes, DefaultHeadBytes)) {
			out = append(out, child{session: strings.TrimSuffix(c.name, ".jsonl"), path: p})
		}
	}
	return out
}

// carriesOn says whether the head (n bytes) of the record at path has a derived-from line naming parent with
// one of followVias.
func carriesOn(path, parent string, n int64) bool {
	f, _, ok := openRegular(path)
	if !ok {
		return false
	}
	defer f.Close()
	lines, err := headLines(f, n)
	if err != nil {
		return false
	}
	for _, l := range lines {
		if !bytes.Contains(l, []byte("derived-from")) {
			continue
		}
		var e entry
		if json.Unmarshal(l, &e) != nil || e.Type != "derived-from" || e.IsSidechain {
			continue
		}
		for _, d := range e.Sessions {
			if d.ID == parent && slices.Contains(followVias, d.Via) {
				return true
			}
		}
	}
	return false
}

// CatchUp reads what the record of the conversation that started as session has that was not read yet, and
// records the person's words in it under the session the record belongs to (Read), for a save whose quote was
// not found. The session is the one Current settles; a record not read before or an unsettled session reads
// nothing (ErrSessionUnsure is returned). It reads again while a read stops at its limits (Result.More), at
// most maxCatchUpRounds times: a save waits for it, and no hook time limit applies. It reports whether
// anything new was recorded.
func (r Reader) CatchUp(s *memory.Store, host, session string) (bool, error) {
	cur, trail, err := r.Current(s, host, session)
	if err != nil || trail == "" {
		return false, err
	}
	applied := false
	for range maxCatchUpRounds {
		res, err := r.Read(s, host, cur, trail)
		if err != nil {
			return applied, err
		}
		applied = applied || (res.Applied && res.Heard > 0)
		if !res.More {
			break
		}
	}
	return applied, nil
}

// ErrNoRecord means the conversation's record was not read yet or cannot be opened, so nothing says what the person
// said in it.
var ErrNoRecord = errors.New("transcript: the conversation's record is not available")

// ErrNotCaughtUp means the read stopped at its limits (maxCatchUpRounds) before the end of the record.
var ErrNotCaughtUp = errors.New("transcript: the conversation's record was not read to its end")

// CatchUpConfirmed is CatchUp for a caller that must know the record was read to its end (an exemption from asking
// the user trusts that nothing the person said is still unread): it gives the session the conversation is in now
// and nil only when the record of that session was found, opened and read to its end. A record not read before
// (ErrNoRecord), a file that cannot be opened (ErrNoRecord), an unsettled session (ErrSessionUnsure), a read that
// stops at its limits (ErrNotCaughtUp) and any error are failures: unlike CatchUp, none of them passes as
// "nothing new".
func (r Reader) CatchUpConfirmed(s *memory.Store, host, session string) (string, error) {
	cur, trail, err := r.Current(s, host, session)
	if err != nil {
		return "", err
	}
	if cur == "" || trail == "" || !filepath.IsAbs(trail) {
		return "", ErrNoRecord
	}
	f, _, ok := openRegular(trail)
	if !ok {
		return "", ErrNoRecord
	}
	for range maxCatchUpRounds {
		res, err := r.read(s, host, cur, trail, true)
		if err != nil {
			f.Close()
			return "", err
		}
		if res.Skipped || res.Failed { // 읽지 않고 건너뛴 바이트가 있다: 그 안의 사람 말을 모른다
			f.Close()
			return "", ErrNotCaughtUp
		}
		if !res.More {
			defer f.Close()
			if err := reachedEnd(s, host, cur, trail, f); err != nil {
				return "", err
			}
			return cur, nil
		}
	}
	f.Close()
	return "", ErrNotCaughtUp
}

// reachedEnd checks, after a read that reported nothing skipped, that the cursor of session stands at the end of
// the last whole line of the record (a line still being written is left for later): the check that catches a
// path of Read that moved on without covering the part, whatever it reports.
func reachedEnd(s *memory.Store, host, session, trail string, f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return ErrNotCaughtUp
	}
	end, err := wholeEnd(f, st.Size())
	if err != nil {
		return ErrNotCaughtUp
	}
	c, found, err := s.TranscriptCursor(host, session)
	switch {
	case err != nil:
		return err
	case !found:
		if end == 0 {
			return nil
		}
		return ErrNotCaughtUp
	case c.Path != trail || c.Offset < end:
		return ErrNotCaughtUp
	}
	return nil
}

// wholeEnd is the offset just after the last newline in the first size bytes of f, 0 when there is none.
func wholeEnd(f *os.File, size int64) (int64, error) {
	const block = 64 << 10
	buf := make([]byte, block)
	for hi := size; hi > 0; {
		lo := max(0, hi-block)
		n, err := f.ReadAt(buf[:hi-lo], lo)
		if err != nil && n != int(hi-lo) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return lo + int64(i) + 1, nil
		}
		hi = lo
	}
	return 0, nil
}
