package pack

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sessionlink"
)

const (
	// checkTop is the number of hits of a find that asks for no other (memory_find's default).
	checkTop = 8
	// checkWindow is how long after a find a read still counts as its answer.
	checkWindow = 10 * time.Minute
	// Below checkMin searches one of them is over 3 percentage points, too coarse for a limit of 10.
	checkMin = 30
	// checkMax keeps a check within a minute: each search is two finds.
	checkMax = 300
)

// ErrNotApplied is what Check returns when it was given a meaning and no search it ran again showed a memory
// scored by it: such a check has compared the keywords with themselves and says nothing about the pack.
var ErrNotApplied = errors.New("pack: the meaning score was applied to none of the past searches")

// CheckResult is how this computer's past searches fare without and with a search pack. It holds counts only:
// nothing of what was asked or found.
type CheckResult struct {
	// Searches is the number of past searches that can be measured, at most the newest 300.
	Searches int
	// Without and With are how many of them have a memory that was read after them among the first 8 hits,
	// by the keywords alone and with the pack. Both are 0 when Skipped.
	Without, With int
	// Scored is the number of searches whose hits with the pack held a memory scored by meaning.
	Scored int
	// Skipped says there are fewer than 30 searches, too few to judge by.
	Skipped bool
	// Worse says the share of hits is more than 10 percentage points lower with the pack.
	Worse bool
}

// pastSearch is one search of the record and the ids read after it.
type pastSearch struct {
	key     string // what makes it one search
	query   string
	queries []string
	scope   string          // the scope asked for
	folder  string          // the project scope of the folder it was asked in
	at      int64           // of its latest repeat
	read    []string        // the ids read after its latest repeat
	answers []memory.Memory // the memories of read that are current values now
}

// Check runs the past searches of the record again, by the keywords alone and with mean, to tell whether a pack
// does clearly worse than no pack before it is switched on. A search is a memory_find of the record; its right
// answers are the memories it returned that were then read with memory_get within 10 minutes, in the same session or,
// where the record has none, in the same folder, and that are current values now. A search without any is not counted.
// One that is repeated counts once, with what was read after its last time.
// stripParticles is the setting memory_find follows (config findStripParticles). It only reads s.
//
// A nil mean makes both sides equal. ErrNotApplied when mean is not nil, the searches were run (not Skipped) and
// none of them got a meaning score from it.
func Check(s *memory.Store, mean memory.MeaningFunc, stripParticles bool) (CheckResult, error) {
	past, err := pastSearches(s)
	if err != nil {
		return CheckResult{}, err
	}
	past, err = answered(s, past)
	if err != nil {
		return CheckResult{}, err
	}
	out := CheckResult{Searches: len(past), Skipped: len(past) < checkMin}
	if out.Skipped {
		return out, nil
	}
	for _, p := range past {
		without, _, err := p.hit(s, nil, stripParticles)
		if err != nil {
			return CheckResult{}, err
		}
		with, scored, err := p.hit(s, mean, stripParticles)
		if err != nil {
			return CheckResult{}, err
		}
		if without {
			out.Without++
		}
		if with {
			out.With++
		}
		if scored {
			out.Scored++
		}
	}
	if mean != nil && out.Scored == 0 {
		return CheckResult{}, ErrNotApplied
	}
	out.Worse = (out.Without-out.With)*10 > out.Searches // 10%포인트를 정수로 비교한다
	return out, nil
}

// pastSearches are the searches of the record that a read followed, newest first. A read is linked to the latest find
// that returned the id among those with the same key (sessionlink.Calls).
func pastSearches(s *memory.Store) ([]*pastSearch, error) {
	events, err := s.Events(memory.EventFilter{FromDay: "0000-00-00", ToDay: "9999-99-99", KindPrefix: memory.EventToolPrefix})
	if err != nil {
		return nil, err
	}
	type returned struct {
		search *pastSearch
		at     int64
	}
	var calls sessionlink.Calls
	searches := map[string]*pastSearch{}
	found := map[string]map[string]returned{} // key of the calls → id → the latest find that returned it
	for _, e := range events {
		session := calls.Key(e)
		if session == "" {
			continue
		}
		var d struct {
			OK      *bool    `json:"ok"`
			Query   string   `json:"query"`
			Queries []string `json:"queries"`
			Scope   string   `json:"scope"`
			IDs     []string `json:"ids"`
			// 거름마다 준 값의 수
			Tags   int `json:"tags"`
			Kinds  int `json:"kinds"`
			States int `json:"states"`
		}
		if json.Unmarshal(e.Data, &d) != nil || (d.OK != nil && !*d.OK) {
			continue
		}
		switch e.Kind {
		case memory.EventToolPrefix + "memory_find":
			words := sameWords(d.Query, d.Queries)
			// 다시 찾아 견줄 수 없는 검색: 찾는 말이 없는 목록 보기에는 뜻 점수가 쓰이지 않고, 태그·종류·상태로 거른
			// 검색은 무엇으로 걸렀는지 남지 않는다. 그 뒤의 읽기는 이 호출의 것이므로 앞선 검색에 잇지 않는다.
			if len(words) == 0 || d.Tags+d.Kinds+d.States > 0 {
				for _, id := range d.IDs {
					delete(found[session], id)
				}
				continue
			}
			key := strings.Join(append([]string{session, d.Scope, e.Scope}, words...), "\x00")
			p := searches[key]
			if p == nil {
				p = &pastSearch{key: key, query: d.Query, queries: d.Queries, scope: d.Scope, folder: e.Scope}
				searches[key] = p
			}
			// 폴더로 이으면 몇 달 사이의 같은 질의가 한 건이 된다. 옛 정답까지 모으면 그 가운데 하나만 나와도 찾은 것이 된다.
			p.at, p.read = e.At, nil
			for id, r := range found[session] {
				if r.search == p {
					delete(found[session], id)
				}
			}
			if found[session] == nil {
				found[session] = map[string]returned{}
			}
			for _, id := range d.IDs {
				found[session][id] = returned{p, e.At}
			}
		case memory.EventToolPrefix + "memory_get":
			for _, id := range d.IDs {
				r, ok := found[session][id]
				if !ok {
					continue
				}
				if e.At-r.at <= checkWindow.Milliseconds() && !slices.Contains(r.search.read, id) {
					r.search.read = append(r.search.read, id)
				}
			}
		}
	}
	var out []*pastSearch
	for _, p := range searches {
		if len(p.read) > 0 {
			out = append(out, p)
		}
	}
	// 같은 시각이면 말의 순서로 정해, 300건에서 자르는 자리가 실행마다 같게 한다.
	slices.SortFunc(out, func(a, b *pastSearch) int {
		return cmp.Or(cmp.Compare(b.at, a.at), strings.Compare(a.key, b.key))
	})
	return out, nil
}

// sameWords are the phrases of a find as far as they tell it apart from another: blank ones and repeats left out,
// white space and letter forms normalized.
func sameWords(query string, queries []string) []string {
	var out []string
	for _, q := range append([]string{query}, queries...) {
		if w := memory.Normalize(strings.Join(strings.Fields(q), " ")); w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// answered keeps the first checkMax searches of past that read a memory that is a current value now.
func answered(s *memory.Store, past []*pastSearch) ([]*pastSearch, error) {
	v, err := s.Viewer()
	if err != nil {
		return nil, err
	}
	var out []*pastSearch
	for _, p := range past {
		for _, id := range p.read {
			m, err := s.Get(id)
			if errors.Is(err, memory.ErrNotFound) { // 지운 기억, 호스트 기억 파일 줄
				continue
			}
			if err != nil {
				return nil, err
			}
			if v.Why(m) == memory.WhyCurrent {
				p.answers = append(p.answers, m)
			}
		}
		if len(p.answers) > 0 {
			if out = append(out, p); len(out) == checkMax {
				break
			}
		}
	}
	return out, nil
}

// hit makes the search of p again, as memory_find makes it. found says whether an answer of p is among the hits,
// scored whether any hit was scored by mean.
func (p *pastSearch) hit(s *memory.Store, mean memory.MeaningFunc, stripParticles bool) (found, scored bool, err error) {
	query, queries := p.query, p.queries
	if stripParticles {
		query = memory.StripParticlesQuery(query)
		queries = slices.Clone(queries)
		for i, q := range queries {
			queries[i] = memory.StripParticlesQuery(q)
		}
	}
	in := memory.FindInput{Query: query, Queries: queries, Related: true, Current: true, Limit: checkTop, Meaning: mean}
	p.see(&in)
	hits, err := s.FindScored(in)
	if err != nil {
		return false, false, err
	}
	for _, h := range hits {
		scored = scored || h.Combined
		found = found || slices.ContainsFunc(p.answers, func(m memory.Memory) bool { return m.ID == h.Memory.ID })
	}
	return found, scored, nil
}

// see sets what in sees. The record keeps the project scope of the folder but not the folder itself nor the
// product map of then, so the place made from it can miss memories the search did see (a product's, a parent
// folder's). When it would hide an answer, or the record has no folder, the search looks everywhere: an answer
// no side can see would only thin out the difference between the two.
func (p *pastSearch) see(in *memory.FindInput) {
	switch p.scope {
	case "global":
		in.GlobalOnly = true
		return
	case "", "here": // 옛 판의 호스트 호출 기록에는 scope가 없다
		if p.folder == "" {
			break
		}
		here := place.In(place.Folder{Scope: p.folder, Machine: place.ThisMachine()}, nil)
		if !slices.ContainsFunc(p.answers, func(m memory.Memory) bool { return !here.Sees(m.Scope, m.Project) }) {
			in.Place = &here
			return
		}
	}
	in.AllProjects = true
}
