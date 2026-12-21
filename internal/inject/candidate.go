package inject

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 요청 회상의 후보 단(계획 T11b). 확실한 단(recallEntries)에 들지 않았지만 관련 있을 수도 있는 기억을 제목과 id만 더 보이고,
// 맞는지는 대화 중인 AI가 제목을 보고 고른다. 기억이 1,000개를 넘는 저장소에서는 정답이 1위의 0.9배 밖에 있는 일이 많아
// 확실한 단만으로는 놓친다.

const (
	// candidateHead is the line before the candidate lines: they are not the recall's answer, only titles to pick from.
	candidateHead = "아래는 관련 있을 수도 있는 기억이다. 제목이 맞아 보이면 memory_get으로 읽는다"
	// candidateTitleRunes is how much of a title a candidate line shows.
	candidateTitleRunes = 60
	// candidateMinWords and candidateMinCoverage keep out the memories one word of a request met by chance: a
	// candidate has two matched words or this share of the request's words.
	candidateMinWords    = 2
	candidateMinCoverage = 0.3
)

// candidateGate is the gate of the candidate tier. It reads nothing but a hit and the best find score of the
// request, so the recall and its diagnosis judge alike.
type candidateGate struct {
	minScore, minRelative float64
	maxLines              int // of both tiers together; maxRecallLines or less turns the tier off
}

func candidateGateOf(cfg config.Config) candidateGate {
	lines := cfg.RecallMaxLines
	if lines <= 0 {
		lines = config.DefaultRecallMaxLines
	}
	return candidateGate{minScore: orDefault(cfg.RecallCandidateMinScore, config.DefaultRecallCandidateMinScore),
		minRelative: orDefault(cfg.RecallCandidateMinRelative, config.DefaultRecallCandidateMinRelative), maxLines: lines}
}

func (g candidateGate) on() bool { return g.maxLines > maxRecallLines }

// floor is the least find score of a candidate when the best of the request is top.
func (g candidateGate) floor(top float64) float64 {
	return max(g.minScore, g.minRelative*top) - 1e-9 // 같은 값의 부동소수점 오차로 빠지지 않게
}

func (g candidateGate) pass(h memory.RecallHit, top float64) bool {
	return h.Score > 0 && h.Score >= g.floor(top) && (len(h.Matched) >= candidateMinWords || h.Coverage >= candidateMinCoverage)
}

// topScore is the best find score of the memories visible here: those of byID and those the session's bundle
// holds (held). The ones the session was told count too, so the same request again does not bring out weaker ones.
func topScore(found []memory.RecallHit, byID map[string]memory.Memory, held map[string]bool) float64 {
	top := 0.0
	for _, h := range found {
		if _, ok := byID[h.Memory.ID]; ok || held[h.Memory.ID] {
			top = max(top, h.Score)
		}
	}
	return top
}

// candidates are the memories of byID that pass the candidate gate, less those of skip, best find score first
// (then this place's own, the newer edit, id). A domain has one line at most, and none when domains already
// has it (the sure tier named the domain).
func candidates(g candidateGate, pl place.Place, found []memory.RecallHit, byID map[string]memory.Memory, skip, domains map[string]bool, held map[string]bool) []memory.Memory {
	if !g.on() {
		return nil
	}
	top := topScore(found, byID, held)
	var hits []memory.RecallHit
	for _, h := range found {
		m, ok := byID[h.Memory.ID]
		if ok && !skip[m.ID] && g.pass(h, top) {
			h.Memory = m
			hits = append(hits, h)
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if x, y := math.Round(a.Score*1e9), math.Round(b.Score*1e9); x != y {
			return x > y
		}
		if x, y := pl.Local(a.Memory.Scope, a.Memory.Project, nil), pl.Local(b.Memory.Scope, b.Memory.Project, nil); x != y {
			return x
		}
		if a.Memory.UpdatedAt != b.Memory.UpdatedAt {
			return a.Memory.UpdatedAt > b.Memory.UpdatedAt
		}
		return a.Memory.ID < b.Memory.ID
	})
	seen := map[string]bool{}
	var out []memory.Memory
	for _, h := range hits {
		if d := memory.DomainOf(h.Memory); d != "" {
			if domains[d] || seen[d] {
				continue
			}
			seen[d] = true
		}
		out = append(out, h.Memory)
	}
	return out
}

// candidateLine is a candidate's title (60 characters at most), id and source, with the marks of a recall line
// (recallLine). It has no kind, body or conflict note: memory_get gives them.
func candidateLine(m memory.Memory, now time.Time) string {
	state := sourceWord(m)
	if m.Freshness(now) == memory.FreshReviewDue {
		state += " · " + reviewMark
	}
	if note := memory.TrustNoteIn(i18n.KO, m); note != "" {
		state += " · " + note
	}
	return fmt.Sprintf("- %s — %s · %s\n", clipTitle(m.Title, candidateTitleRunes), m.ID, state)
}

// CandidateShare is the candidate tier's share of a request hook's ids (PromptInjectionFor): the last ids, as many
// as the lines under candidateHead. A measure that tells the tiers apart uses it (internal/bench). A text without
// candidates gives none.
func CandidateShare(text string, ids []string) []string {
	_, rest, ok := strings.Cut(text, "\n"+candidateHead+"\n")
	if !ok {
		return nil
	}
	n := 0
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "- ") {
			break
		}
		n++
	}
	return slices.Clone(ids[len(ids)-min(n, len(ids)):])
}
