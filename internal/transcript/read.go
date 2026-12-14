package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 대화 기록 읽기(계획 · 묻지 않고 알아서 하는 기억 관리 D2). 요청 훅이 훅 입력의 기록 경로(host.Request.Trail)를 주면 그 세션의
// 기록에서 아직 읽지 않은 줄을 읽어 사람의 말을 발언 기록에 남긴다(조각 해시만, memory.RecordUtterance). 어디까지 읽었는지는
// 세션마다 읽은 위치 표(memory.TranscriptCursor)에 둔다.
//
// 읽은 위치는 바이트 위치(offset)와 그 앞 줄의 표지(anchor, 줄 길이와 해시)다. 다음 읽기는 그 자리에 같은 줄이 있을 때만
// 이어 읽고, 없으면(파일이 새로 쓰였거나 줄었거나 경로가 바뀌었다) 처음 읽기처럼 끝에서 읽는다. 처음 읽기는 파일 끝에서
// FirstBytes만큼만 거슬러 읽어 최근 줄부터 처리하고(요청 훅의 시간 한도 안), 이어 읽을 새 줄이 ReadBytes보다 많아도 끝에서
// 그만큼만 읽는다: 사용자가 곧 인용할 말은 최근 말이다. 건너뛴 앞부분의 말은 기록되지 않는다(놓침은 안전하다).
//
// 같은 구간을 두 프로세스가 함께 읽으면 먼저 쓴 쪽만 반영된다(memory.AdvanceTranscript의 비교 후 갱신). 같은 세션의 같은
// 글은 어차피 한 행이라(요청 훅이 이미 기록한 요청도) 다시 읽어도 행이 늘지 않는다. 쓰는 중인 마지막 줄(줄바꿈 전)은 읽지
// 않고 다음 읽기에 넘긴다.
//
// 한 번의 읽기가 기록하는 양에도 상한(MaxHeard 발언, MaxWords 낱말)이 있다. 읽기와 기록은 요청 훅의 기록 단계에서 그 op의 시간
// 한도(recall 기본 1초) 안에 돈다. 한도를 넘겨 프로세스가 끝나면 트랜잭션이 되돌려져 위치가 그대로이고, 다음 요청이 같은 큰
// 구간을 다시 읽다 또 넘기기를 되풀이하며 그 말은 끝내 기록되지 않는다. 그래서 상한에 걸리면 마지막으로 기록한 발언의 줄까지만
// 위치를 옮기고(줄 경계, 한 줄의 발언은 나누지 않는다) 나머지는 다음 읽기에 넘긴다. 첫 줄의 발언은 상한보다 많아도 기록해 위치가
// 늘 앞으로 간다.

// Default limits of a Reader (its zero fields).
const (
	DefaultFirstBytes  = 4 << 20  // 처음 읽기: 파일 끝에서 거슬러 읽는 바이트
	DefaultReadBytes   = 16 << 20 // 이어 읽기: 한 번에 읽는 새 바이트(넘으면 끝에서 이만큼)
	DefaultHeadBytes   = 64 << 10 // 처음 읽기가 앞 세션(derived-from)을 찾으려고 따로 보는 파일 머리
	DefaultMaxHeard    = 32       // 한 번의 읽기가 기록하는 발언 수
	DefaultMaxWords    = 8000     // 한 번의 읽기가 기록하는 발언의 낱말 수(조각 해시 수와 비슷하다)
	DefaultDigestBytes = 2 << 20  // 요약: 파일 끝에서 읽는 바이트
	DefaultDigestRunes = 12000    // 요약: 모든 조각을 합친 글자 수
)

// Reader reads Claude Code's conversation records (one JSONL file per session). The zero Reader uses the
// default limits. It keeps no state: the cursors are in the memory DB it is given.
type Reader struct {
	FirstBytes  int64 // 0: DefaultFirstBytes
	ReadBytes   int64 // 0: DefaultReadBytes
	HeadBytes   int64 // 0: DefaultHeadBytes
	MaxHeard    int   // 0: DefaultMaxHeard
	MaxWords    int   // 0: DefaultMaxWords
	DigestBytes int64 // 0: DefaultDigestBytes
	DigestRunes int   // 0: DefaultDigestRunes
}

func orDefault(v, d int64) int64 {
	if v > 0 {
		return v
	}
	return d
}

// Result is what one Read did.
type Result struct {
	From, To int64 // 읽은 바이트 구간(줄 경계)
	Heard    int   // 그 구간에서 고른 사람 말의 수(같은 글은 한 행이라 새 행 수와 다를 수 있다)
	Applied  bool  // 읽은 위치를 옮기고 발언을 기록했다(같은 구간을 먼저 반영한 다른 프로세스가 있으면 false)
	More     bool  // 기록하는 양의 상한에 걸려 To 뒤에 읽은 줄을 남겼다: 다음 읽기가 To부터 이어 읽는다
	// Skipped: the read began after where the unread part starts (the cursor's offset, or the file's start when
	// the cursor could not be trusted), so some bytes were never looked at: the cursor fell too far behind, its
	// anchor no longer matched (the file was rewritten) or there was none. Failed: the part could not be read.
	// Hooks live with both (the record is a hint); a caller that must know nothing is unread (CatchUpConfirmed)
	// does not.
	Skipped, Failed bool
}

// Record is Read for the hosts' port (host.UtteranceSource): it keeps only the error.
func (r Reader) Record(s *memory.Store, host, session, trail string) error {
	_, err := r.Read(s, host, session, trail)
	return err
}

// Read reads the part of the record at trail that the cursor of host and session has not covered, records
// the person's words it holds under host and session (memory.RecordUtterance, with the line's time), and
// moves the cursor, both in one transaction. It records at most MaxHeard utterances and MaxWords words in
// one call: past them it moves the cursor only to the end of the last line it recorded from and says More.
// A record that cannot be read is skipped with no error and nothing written: an empty or relative trail, an
// empty session, a file that is missing (it appears only after the session's first request), not a regular
// file (it is not opened: a FIFO would block) or empty. An error is the DB's; the cursor then has not moved
// and the next Read reads the same part again.
func (r Reader) Read(s *memory.Store, host, session, trail string) (Result, error) {
	return r.read(s, host, session, trail, false)
}

// read is Read; with strict a read that would skip bytes (Result.Skipped) writes nothing and leaves the cursor where
// it was, so the same gap is found again by the next strict read instead of being covered over by the cursor
// moving past it (CatchUpConfirmed).
func (r Reader) read(s *memory.Store, host, session, trail string, strict bool) (Result, error) {
	if session == "" || trail == "" || !filepath.IsAbs(trail) {
		return Result{}, nil
	}
	f, st, ok := openRegular(trail)
	if !ok {
		return Result{}, nil
	}
	defer f.Close()
	size := st.Size()
	cur, found, err := s.TranscriptCursor(host, session)
	if err != nil {
		return Result{}, err
	}
	start, fromEnd := int64(0), true
	baseline := int64(0) // 아직 읽지 않은 곳이 시작하는 자리: 믿을 수 있는 읽은 위치, 아니면 파일 머리
	if found && cur.Path == trail && anchorHolds(f, cur, size) {
		start, fromEnd, baseline = cur.Offset, false, cur.Offset
	}
	if fromEnd {
		start = max(0, size-orDefault(r.FirstBytes, DefaultFirstBytes))
	} else if size-start > orDefault(r.ReadBytes, DefaultReadBytes) {
		start, fromEnd = size-orDefault(r.ReadBytes, DefaultReadBytes), true
	}
	lines, from, to, err := readLines(f, start, size, fromEnd)
	if err != nil {
		return Result{Failed: true}, nil
	}
	skipped := from > baseline
	if strict && skipped {
		return Result{From: from, To: to, Skipped: true}, nil
	}
	if len(lines) == 0 {
		return Result{From: from, To: to, Skipped: skipped}, nil // 새 온전한 줄이 없다
	}
	now := s.Now()
	h := hear(lines, session, now, false)
	p := parent{}
	if found {
		p = parent{cur.ParentSession, cur.ParentVia} // 한 번 찾은 앞 세션은 그대로 둔다
	}
	if p == (parent{}) && fromEnd && from > 0 { // 앞 세션 줄은 대개 파일 머리에 있는데 끝에서 읽으면 못 본다
		if head, err := headLines(f, orDefault(r.HeadBytes, DefaultHeadBytes)); err == nil {
			p = hear(head, session, now, false).parent
		}
	}
	if p == (parent{}) {
		p = h.parent
	}
	said, more := h.said, false
	if keep := r.within(said); keep < len(said) {
		last := said[keep-1].line // 마지막으로 기록할 발언의 줄 바로 뒤에서 자른다: 다음 발언의 카드 호출 줄은 다음 읽기가 본다
		to = from + lineEnd(lines, last)
		lines, said, more = lines[:last+1], said[:keep], true
	}
	next := memory.TranscriptCursor{Path: trail, Offset: to, Anchor: anchorOf(lines[len(lines)-1]), ParentSession: p.session, ParentVia: p.via}
	heard := make([]memory.Heard, 0, len(said))
	for _, sd := range said {
		heard = append(heard, memory.Heard{Text: sd.Text, At: sd.At})
	}
	var prev *memory.TranscriptCursor
	if found {
		prev = &cur
	}
	// 읽은 위치가 건너뛴 곳을 넘어가면 뒤의 엄격한 읽기는 이 구멍을 볼 수 없으니 남긴다. 위치를 옮기기 전에 쓴다: 표시를 쓰지
	// 못하면 위치를 옮기지 않아(Failed) 다음 읽기가 같은 구멍을 다시 보고, 표시만 쓰고 위치를 못 옮기면 과하게 묻는 쪽이다.
	if skipped {
		if err := s.NoteTranscriptGap(host, session); err != nil {
			return Result{From: from, To: to, Skipped: skipped, Failed: true}, nil
		}
	}
	applied, err := s.AdvanceTranscript(host, session, prev, next, heard)
	if err != nil {
		return Result{From: from, To: to, Skipped: skipped}, err
	}
	return Result{From: from, To: to, Heard: len(said), Applied: applied, More: more, Skipped: skipped}, nil
}

// within is how many of said (in line order) one Read records: whole lines while their utterances stay
// within MaxHeard and their words within MaxWords, and always the first line's.
func (r Reader) within(said []Said) int {
	maxHeard, maxWords := r.MaxHeard, r.MaxWords
	if maxHeard <= 0 {
		maxHeard = DefaultMaxHeard
	}
	if maxWords <= 0 {
		maxWords = DefaultMaxWords
	}
	n, words := 0, 0
	for i := 0; i < len(said); {
		j, w := i, 0
		for ; j < len(said) && said[j].line == said[i].line; j++ {
			w += len(strings.Fields(said[j].Text))
		}
		if i > 0 && (n+j-i > maxHeard || words+w > maxWords) {
			return i
		}
		n, words, i = n+j-i, words+w, j
	}
	return len(said)
}

// lineEnd is how many bytes lines[0..last] take with their newlines.
func lineEnd(lines [][]byte, last int) int64 {
	var n int64
	for _, l := range lines[:last+1] {
		n += int64(len(l)) + 1
	}
	return n
}

// openRegular opens path for reading only when it is a regular file that is not empty. It looks before it
// opens: opening a FIFO for reading blocks until a writer comes, past any hook's time limit. The file is
// checked again once open (it may have been replaced in between).
func openRegular(path string) (*os.File, os.FileInfo, bool) {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return nil, nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		f.Close()
		return nil, nil, false
	}
	return f, st, true
}

// anchorOf is the mark of a line (without its newline) a cursor keeps: its length with the newline and the
// start of its SHA-256. It does not hold the line's words.
func anchorOf(l []byte) string {
	sum := sha256.Sum256(append(append([]byte{}, l...), '\n'))
	return strconv.Itoa(len(l)+1) + ":" + hex.EncodeToString(sum[:16])
}

// anchorHolds says whether the file of size size still has, just before the cursor's offset, the line the
// cursor's anchor marks.
func anchorHolds(f *os.File, c memory.TranscriptCursor, size int64) bool {
	if c.Offset == 0 || c.Offset > size {
		return c.Offset == 0 && c.Anchor == ""
	}
	n, err := strconv.ParseInt(strings.SplitN(c.Anchor, ":", 2)[0], 10, 64)
	if err != nil || n <= 0 || n > c.Offset {
		return false
	}
	b := make([]byte, n)
	if _, err := f.ReadAt(b, c.Offset-n); err != nil || b[n-1] != '\n' {
		return false
	}
	return anchorOf(b[:n-1]) == c.Anchor
}

// readLines reads the whole lines of [start, size): from where the first whole line starts (when fromEnd
// and start is inside a line, after that line's end) to the end of the last line with its newline. A line
// still being written (no newline yet) is left for the next read.
func readLines(f *os.File, start, size int64, fromEnd bool) (lines [][]byte, from, to int64, err error) {
	at := start
	if fromEnd && start > 0 {
		at = start - 1 // 앞 바이트가 줄바꿈이면 start에서 온전한 줄이 시작한다
	}
	buf := make([]byte, size-at)
	if _, err := f.ReadAt(buf, at); err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, 0, err
	}
	from = at
	if fromEnd && start > 0 {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return nil, size, size, nil
		}
		buf, from = buf[i+1:], at+int64(i)+1
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, from, from, nil
	}
	return bytes.Split(buf[:end], []byte("\n")), from, from + int64(end) + 1, nil
}

// headLines are the whole lines of the first n bytes of f.
func headLines(f *os.File, n int64) ([][]byte, error) {
	buf := make([]byte, n)
	k, err := f.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	buf = buf[:k]
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, nil
	}
	return bytes.Split(buf[:end], []byte("\n")), nil
}
