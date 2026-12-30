package inject

// 어긋남 표시(명세 C-5·C-6): 사용자 말 기억과 어긋나는 새 사실이 있으면, 그 옛 기억이 실린 줄 밑에 새 사실을 나란히
// 붙인다. 사용자에게 확인하라는 지시는 붙이지 않는다(「사용자 말끼리 어긋나면 묻기」를 걷어냄).

import (
	"fmt"
	"slices"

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
