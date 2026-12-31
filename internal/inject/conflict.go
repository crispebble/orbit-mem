package inject

// 어긋남 표시(명세 C-5·C-6): 사용자 말 기억과 어긋나는 새 사실이 있으면, 그 옛 기억이 실린 줄 밑에 새 사실을 나란히
// 붙인다. 사용자에게 확인하라는 지시는 붙이지 않는다(「사용자 말끼리 어긋나면 묻기」를 걷어냄).

import (
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// conflictTitleRunes is how much of the newer value's title a conflict note shows.
const conflictTitleRunes = 40

// conflictReader tells which of the memories a recall shows have open conflicts, from one read of them (the ids
// the recall is about to show), and what each note says. A newer value is named only when the session may see it:
// it is a current value (or only the older value of a topic the old memory heads) and inside the session's place
// (memory.Viewer.ShownSides), so a note never carries the title of a memory that is stale, expired, or from
// another project, nor of one held for review. A pair that fails that gets no line. The zero value says nothing.
type conflictReader struct {
	vw memory.Viewer
	pl place.Place
}

// newConflictReader reads the open conflicts of ids (two queries: the pairs and their newer values). A failed read
// gives a reader that says nothing: a recall line is never held back by it.
func newConflictReader(s *memory.Store, ids []string, pl place.Place) conflictReader {
	if len(ids) == 0 {
		return conflictReader{}
	}
	sides, err := s.OpenConflictSides(ids)
	return readerOf(s, sides, err, pl)
}

// newConflictReaderAll is newConflictReader over every open conflict: the session start looks at the whole core
// layer and the recent decisions, so it takes all of them instead of binding their ids.
func newConflictReaderAll(s *memory.Store, pl place.Place) conflictReader {
	sides, err := s.OpenConflictSidesAll()
	return readerOf(s, sides, err, pl)
}

func readerOf(s *memory.Store, sides map[string][]memory.Memory, err error, pl place.Place) conflictReader {
	if err != nil || len(sides) == 0 {
		return conflictReader{}
	}
	vw, _ := s.Viewer()
	return conflictReader{vw: vw.WithConflictSides(sides), pl: pl}
}

// of is the note for memory id without its frame (「어긋나는 새 사실: 「제목」(id)」, with 「 외 N건」), false when
// it has no open conflict whose newer value may be shown.
func (c conflictReader) of(id string) (string, bool) {
	shown := slices.DeleteFunc(c.vw.ShownSides(id, &c.pl), func(m memory.Memory) bool { return c.vw.Of(m).HeldForReview })
	if len(shown) == 0 {
		return "", false
	}
	first := shown[0]
	text := fmt.Sprintf("어긋나는 새 사실: 「%s」(%s)", clipTitle(first.Title, conflictTitleRunes), first.ID)
	if n := len(shown) - 1; n > 0 {
		text += fmt.Sprintf(" 외 %d건", n)
	}
	return text, true
}

// note is the note for memory id as its own line under a recall line, "" when it has none.
func (c conflictReader) note(id string) string {
	text, ok := c.of(id)
	if !ok {
		return ""
	}
	return "  ※ " + text + "\n"
}

// conflictReaders are the readers of the stores a recall reads: a memory is in one of them, and so is its conflict.
type conflictReaders []conflictReader

func conflictsIn(stores []*memory.Store, ids []string, pl place.Place) conflictReaders {
	var all conflictReaders
	for _, s := range stores {
		all = append(all, newConflictReader(s, ids, pl))
	}
	return all
}

func (c conflictReaders) note(id string) string {
	for _, r := range c {
		if n := r.note(id); n != "" {
			return n
		}
	}
	return ""
}

// 갈라짐과 아직 보내지 않음: 덮인 글이 있는 기억과 서버에 없는 쓰기가 있는 기억은 회상의 줄에서 알아본다. 두 글을 싣지는
// 않는다: memory_get이 준다. 표시와 기다리는 쓰기는 기억이 있는 저장소에만 있어, 다른 저장소의 것은 걸리지 않는다.

// recallMarks say what a recall line is to add about its memory.
type recallMarks []recallMark

type recallMark struct {
	s     *memory.Store
	split map[string]bool
}

// marksOf reads which memories of stores have an open split, once a hook. A failed read says nothing of them: a recall line is
// never held back by it.
func marksOf(stores ...*memory.Store) recallMarks {
	all := make(recallMarks, len(stores))
	for i, s := range stores {
		split, _ := s.SplitMemories()
		all[i] = recallMark{s, split}
	}
	return all
}

func (m recallMarks) words(id string) string {
	var split, unsent bool
	for _, one := range m {
		split = split || one.split[id]
		unsent = unsent || one.s.Unsent(id)
	}
	var words []string
	if split {
		words = append(words, i18n.TIn(i18n.KO, "memory.mark.split"))
	}
	if unsent {
		words = append(words, i18n.TIn(i18n.KO, "memory.mark.unsent"))
	}
	return strings.Join(words, " · ")
}

// tail is the words for the end of a line, "" for a memory with nothing to say.
func (m recallMarks) tail(id string) string {
	if w := m.words(id); w != "" {
		return " · " + w
	}
	return ""
}

// note is the words as a line of their own under a recall line, as conflictReader.note.
func (m recallMarks) note(id string) string {
	if w := m.words(id); w != "" {
		return "  ※ " + w + "\n"
	}
	return ""
}

// 끊긴 동안 받은 것을 보낸 뒤에 다시 말하지 않는 것은 둘뿐이다: 세션 묶음에 본문이 실린 핵심의 모든 바뀜, 「새 기억」 줄로
// 들은 것의 「추가됨」. 잘린 줄, 도구 줄, 가리키기 줄, 후보 줄은 무엇이 바뀌었는지 다 주지 않으므로 아무것도 누르지 않는다.
// 값은 "<change id>|<fingerprint>"다.
const (
	markHeardUnsent = "heard_unsent" // 본문 전체를 받았다
	markHeardNew    = "heard_new"    // 새 기억이라고 들었다
)

// heardKeys are the marks of the changes of m in s that are not at the server yet, as s shows m now.
func heardKeys(s *memory.Store, m memory.Memory) (keys []string) {
	if !s.Unsent(m.ID) {
		return nil
	}
	for _, change := range s.UnsentChanges(m.ID) {
		keys = append(keys, change+"|"+memory.Fingerprint(m))
	}
	return keys
}

// heardUnsent keeps that the session's bundle carried the text of the memories of ids, its core entries, as s shows them: once
// their changes are sent, the news of the session does not tell them again.
func heardUnsent(s *memory.Store, host, session string, ids []string) {
	for _, id := range ids {
		if !s.Unsent(id) {
			continue
		}
		m, err := s.Get(id)
		if err != nil {
			continue
		}
		if keys := heardKeys(s, m); len(keys) > 0 {
			_ = s.MarkSession(host, session, markHeardUnsent, keys...)
		}
	}
}
