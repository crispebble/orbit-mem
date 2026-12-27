package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 대화 기록 읽기. 요청 훅이 훅 입력의 기록 경로(host.Request.Trail)를 주면 그 세션의
// 기록에서 아직 읽지 않은 줄을 읽고, 어디까지 읽었는지와 기록 파일 경로·앞 세션을 세션마다 읽은 위치 표(memory.TranscriptCursor)에
// 둔다. 정리 재료의 대화 요지(Digest)와 지금 세션 찾기(Current)가 이 표에 기댄다. 사람의 말은 더 남기지 않는다(사용자 말
// 대조를 걷어냄).
//
// 읽은 위치는 바이트 위치(offset)와 그 앞 줄의 표지(anchor, 줄 길이와 해시)다. 다음 읽기는 그 자리에 같은 줄이 있을 때만
// 이어 읽고, 없으면(파일이 새로 쓰였거나 줄었거나 경로가 바뀌었다) 처음 읽기처럼 끝에서 읽는다. 처음 읽기는 파일 끝에서
// FirstBytes만큼만 거슬러 읽어 최근 줄부터 처리하고(요청 훅의 시간 한도 안), 이어 읽을 새 줄이 ReadBytes보다 많아도 끝에서
// 그만큼만 읽는다.
//
// 세션의 첫 요청 때는 기록 파일이 대개 아직 없다. 요청이 하나뿐인 세션은 다시 읽을 때가 없으므로, 읽은 위치가 없던 세션이면 읽을 것이
// 없어도 경로만 남긴다(offset 0, 표지 없음). 그 뒤의 첫 읽기는 남은 것이 없던 세션의 처음 읽기와 똑같다.
//
// 같은 구간을 두 프로세스가 함께 읽으면 먼저 쓴 쪽만 반영된다(memory.AdvanceTranscript의 비교 후 갱신). 쓰는 중인 마지막
// 줄(줄바꿈 전)은 읽지 않고 다음 읽기에 넘긴다.
//
// 한 번의 읽기가 위치를 옮기는 양에도 상한(MaxHeard 발언, MaxWords 낱말)이 있다. 상한에 걸리면 마지막으로 센 발언의 줄까지만
// 위치를 옮기고(줄 경계, 한 줄의 발언은 나누지 않는다) 나머지는 다음 읽기에 넘긴다. 첫 줄의 발언은 상한보다 많아도 세어 위치가
// 늘 앞으로 간다.

// Default limits of a Reader (its zero fields).
const (
	DefaultFirstBytes = 4 << 20  // 처음 읽기: 파일 끝에서 거슬러 읽는 바이트
	DefaultReadBytes  = 16 << 20 // 이어 읽기: 한 번에 읽는 새 바이트(넘으면 끝에서 이만큼)
	DefaultHeadBytes  = 64 << 10 // 처음 읽기가 앞 세션(derived-from)을 찾으려고 따로 보는 파일 머리
	DefaultMaxHeard   = 32       // 한 번의 읽기가 위치를 옮기며 세는 발언 수
	DefaultMaxWords   = 8000     // 한 번의 읽기가 위치를 옮기며 세는 발언의 낱말 수
)

// Reader reads Claude Code's conversation records (one JSONL file per session). The zero Reader uses the
// default limits. It keeps no state: the cursors are in the memory DB it is given.
type Reader struct {
	FirstBytes int64 // 0: DefaultFirstBytes
	ReadBytes  int64 // 0: DefaultReadBytes
	HeadBytes  int64 // 0: DefaultHeadBytes
	MaxHeard   int   // 0: DefaultMaxHeard
	MaxWords   int   // 0: DefaultMaxWords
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
	Heard    int   // 그 구간에서 고른 사람 말의 수
	Applied  bool  // 읽은 위치를 옮겼다(같은 구간을 먼저 반영한 다른 프로세스가 있으면 false)
	More     bool  // 세는 양의 상한에 걸려 To 뒤에 읽은 줄을 남겼다: 다음 읽기가 To부터 이어 읽는다
	// Skipped: the read began after where the unread part starts (the cursor's offset, or the file's start when
	// the cursor could not be trusted), so some bytes were never looked at: the cursor fell too far behind, its
	// anchor no longer matched (the file was rewritten) or there was none. Failed: the part could not be read.
	// Hooks live with both: the record is a hint.
	Skipped, Failed bool
}

// Record is Read for the hosts' port (host.UtteranceSource): it keeps only the error.
func (r Reader) Record(s *memory.Store, host, session, trail string) error {
	_, err := r.Read(s, host, session, trail)
	return err
}

// Read reads the part of the record at trail that the cursor of host and session has not covered and moves
// the cursor past it, keeping the record's path and the session it carries on from. It counts at most MaxHeard
// person utterances and MaxWords words in one call: past them it moves the cursor only to the end of the last
// line it counted and says More.
// A record that cannot be read is skipped with no error and nothing written: an empty or relative trail, an
// empty session, a path that is not a regular file's (it is not opened: a FIFO would block). Where the file is
// missing (it appears only after the session's first request) or has no whole line yet, a session without a
// cursor gets one that holds the path alone. An error is the DB's; the cursor then has not moved and the next
// Read reads the same part again.
func (r Reader) Read(s *memory.Store, host, session, trail string) (Result, error) {
	if session == "" || trail == "" || !filepath.IsAbs(trail) {
		return Result{}, nil
	}
	f, st, ok := openRegular(trail)
	if !ok {
		return Result{}, keepPath(s, host, session, trail)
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
	if len(lines) == 0 { // 새 온전한 줄이 없다
		if !found {
			err = keepPath(s, host, session, trail)
		}
		return Result{From: from, To: to, Skipped: skipped}, err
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
		last := said[keep-1].line // 마지막으로 셀 발언의 줄 바로 뒤에서 자른다: 다음 발언의 카드 호출 줄은 다음 읽기가 본다
		to = from + lineEnd(lines, last)
		lines, said, more = lines[:last+1], said[:keep], true
	}
	next := memory.TranscriptCursor{Path: trail, Offset: to, Anchor: anchorOf(lines[len(lines)-1]), ParentSession: p.session, ParentVia: p.via}
	var prev *memory.TranscriptCursor
	if found {
		prev = &cur
	}
	applied, err := s.AdvanceTranscript(host, session, prev, next)
	if err != nil {
		return Result{From: from, To: to, Skipped: skipped}, err
	}
	return Result{From: from, To: to, Heard: len(said), Applied: applied, More: more, Skipped: skipped}, nil
}

// keepPath gives a session without a cursor one that holds only where its record will be. It writes at most once
// for a session, and nothing for a path that something other than a regular file takes.
func keepPath(s *memory.Store, host, session, trail string) error {
	if st, err := os.Stat(trail); err != nil && !errors.Is(err, fs.ErrNotExist) || err == nil && !st.Mode().IsRegular() {
		return nil
	}
	if _, found, err := s.TranscriptCursor(host, session); err != nil || found {
		return err
	}
	_, err := s.AdvanceTranscript(host, session, nil, memory.TranscriptCursor{Path: trail})
	return err
}

// within is how many of said (in line order) one Read counts: whole lines while their utterances stay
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

// openRegular opens path for reading only when it is a regular file that is not empty. A file that could not be
// opened is as one there is none of; openFile tells the two apart.
func openRegular(path string) (*os.File, os.FileInfo, bool) {
	f, st, err := openFile(path)
	return f, st, err == nil && f != nil
}

// openFile opens path for reading. It gives a nil file and no error when there is nothing to read there: no file, one
// that is not regular, or an empty one. Any other failure (no permission, too many open files) is an error: what the
// file holds is not known. It looks before it opens: opening a FIFO for reading blocks until a writer comes, past any
// hook's time limit. The file is checked again once open (it may have been replaced in between).
func openFile(path string) (*os.File, os.FileInfo, error) {
	missing := func(err error) (*os.File, os.FileInfo, error) {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if st, err := os.Stat(path); err != nil {
		return missing(err)
	} else if !st.Mode().IsRegular() {
		return nil, nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return missing(err)
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		f.Close()
		return nil, nil, err
	}
	return f, st, nil
}

// anchorOf is the mark of a line (without its newline) a cursor keeps: its length with the newline and the
// start of its SHA-256. It does not hold the line's words.
func anchorOf(l []byte) string {
	sum := sha256.Sum256(append(append([]byte{}, l...), '\n'))
	return strconv.Itoa(len(l)+1) + ":" + hex.EncodeToString(sum[:16])
}

// anchorHolds says whether the file of size size still has, just before the cursor's offset, the line the
// cursor's anchor marks. A cursor that holds only a path marks none: nothing was read yet.
func anchorHolds(f *os.File, c memory.TranscriptCursor, size int64) bool {
	if c.Offset <= 0 || c.Offset > size {
		return false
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
