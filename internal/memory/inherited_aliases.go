package memory

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// 이어받은 별칭: 대체된 기억의 별칭 가운데 지금 질의(도구 직전 회상은 그 입력)의 토큰에 맞는 것은, superseded_by 사슬 끝의
// 현재값을 찾을 때 그 기억의 별칭처럼 센다. 별칭은 옛 기억에만 있고 새 기억에는 써 넣지 않는다. 읽을 때 정하므로 대체를
// 되돌리거나 옛 기억을 영구 삭제하면 그대로 따라가고, 이미 대체돼 있던 기억에도 적용된다. 화면과 내보내기가 보이는
// 별칭(Memory.Aliases)은 바뀌지 않는다.
//
// 개수 한도와 차례는 없다: 맞는 별칭만 세고 같은 토큰은 지금 별칭 규칙대로 한 번이라, 옛 기억을 어느 차례로 읽든 결과가 같다.
//
// 찾기는 옛 기억을 따로 찾지 않는다. 색인은 상태와 상관없이 모든 기억을 담으므로, 맞는 별칭이 있는 옛 기억은 후보에 있다.
// 사슬은 단계마다 묶어 id로 읽어, 읽는 문장 수가 옛 기억의 수가 아니라 사슬 깊이에 달린다.

// donor is a replaced memory with aliases the query reaches: a current memory at the end of its chain takes
// them over.
type donor struct {
	id, by  string // by is its superseded_by
	aliases []string
}

// isDonor says whether a memory with these columns can give its aliases.
func isDonor(state, by, aliases string) bool {
	return state == StateSuperseded && by != "" && aliases != "" && aliases != "[]"
}

// reached are the aliases the query's tokens reach, judged as matches judges an alias token (the same token, or
// a longer one a prefix token starts).
func (r *ranker) reached(aliases []string) []string {
	var out []string
	for _, a := range aliases {
		toks := indexTokens(a)
		if _, _, hit := r.matches(fieldTokens{toks: [3][]string{1: toks}, aliases: len(toks)}); hit {
			out = append(out, a)
		}
	}
	return out
}

// inherited are the aliases current memories take over, by id, without the ones they have themselves.
type inherited map[string][]string

// named is m with the aliases it takes over after its own, for matching only.
func (in inherited) named(m Memory) Memory {
	if a := in[m.ID]; len(a) > 0 {
		m.Aliases = slices.Concat(m.Aliases, a)
	}
	return m
}

// chainNode is a memory on a chain of replacements. The zero value is a memory the DB does not have.
type chainNode struct{ state, by, aliases string }

// chainEnd is the id the chain that goes on at id ends in, the first one that nodes does not have as superseded,
// or "" when the chain loops. The caller says whether that end is a current memory.
func chainEnd(nodes map[string]chainNode, id string) string {
	seen := map[string]bool{}
	for nodes[id].state == StateSuperseded {
		if seen[id] {
			return ""
		}
		seen[id] = true
		id = nodes[id].by
	}
	return id
}

// believed is what the sources of a memory say of it: top is its trust ("" without sources, an agent's,
// fillTrust), any whether some source is not to be believed.
type believed struct {
	top string
	any bool
}

// readBelieved reads the sources of the memories ids in one query, into out (ids already there are not read).
func readBelieved(q querier, ids []string, out map[string]believed) error {
	var need []string
	for _, id := range ids {
		if _, ok := out[id]; !ok {
			out[id] = believed{}
			need = append(need, id)
		}
	}
	if len(need) == 0 {
		return nil
	}
	list, err := json.Marshal(need)
	if err != nil {
		return err
	}
	const where = ` FROM sources WHERE memory_id IN (SELECT value FROM json_each(?))`
	rows, err := q.Query(`SELECT memory_id, kind, trust`+where, string(list))
	if noTrustColumn(err) {
		rows, err = q.Query(`SELECT memory_id, kind, ''`+where, string(list))
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var src Source
		if err := rows.Scan(&id, &src.Kind, &src.Trust); err != nil {
			return err
		}
		t := SourceTrust(src)
		b := out[id]
		out[id] = believed{higherTrust(b.top, t), b.any || Untrusted(t)}
	}
	return rows.Err()
}

// takeOver is what the memories heirs (by id, with their aliases column) take from their donors. A donor with a
// source not to be believed gives nothing to a memory that is believed, an alias the entry check refuses now
// (ScreenEntry) or the alias limits leave out (NormalizeAliases) is left out. The same text is given once; one
// that only looks the same (another width) has other index tokens, so it is kept.
func takeOver(heirs map[string]string, donors map[string][]donor, trusts map[string]believed) inherited {
	out := inherited{}
	for heir, own := range heirs {
		seen := map[string]bool{}
		for _, a := range parseAliases(own) {
			seen[a] = true
		}
		for _, d := range donors[heir] {
			if !Untrusted(trusts[heir].top) && trusts[d.id].any {
				continue
			}
			for _, a := range d.aliases {
				kept, _ := NormalizeAliases([]string{a})
				if len(kept) == 0 || seen[kept[0]] || ScreenEntry(kept, nil) != nil {
					continue
				}
				seen[kept[0]] = true
				out[heir] = append(out[heir], kept[0])
			}
		}
	}
	return out
}

// inheritance is what one find has read of the chains of its donors, so the phrases after the first do not read
// it again.
type inheritance struct {
	nodes  map[string]chainNode
	trusts map[string]believed
	texts  map[string]heirText
	got    inherited // every alias given to a memory in this find
}

// heirText are the columns of a memory that takes over aliases.
type heirText struct{ title, topic, tags, aliases, body string }

func newInheritance() *inheritance {
	return &inheritance{nodes: map[string]chainNode{}, trusts: map[string]believed{}, texts: map[string]heirText{}, got: inherited{}}
}

// walk reads the chains that go on at ids, one query for each step of the longest one.
func (h *inheritance) walk(q querier, ids []string) error {
	for {
		var need []string
		for _, id := range ids {
			if _, ok := h.nodes[id]; !ok && id != "" {
				h.nodes[id] = chainNode{}
				need = append(need, id)
			}
		}
		if len(need) == 0 {
			return nil
		}
		list, err := json.Marshal(need)
		if err != nil {
			return err
		}
		rows, err := q.Query(`SELECT id, state, superseded_by, aliases FROM memories WHERE id IN (SELECT value FROM json_each(?))`, string(list))
		if err != nil {
			return err
		}
		ids = nil
		for rows.Next() {
			var id string
			var n chainNode
			if err := rows.Scan(&id, &n.state, &n.by, &n.aliases); err != nil {
				rows.Close()
				return err
			}
			h.nodes[id] = n
			if n.state == StateSuperseded {
				ids = append(ids, n.by)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
}

// readTexts reads the columns of the memories ids not read yet, in one query.
func (h *inheritance) readTexts(q querier, ids []string) error {
	var need []string
	for _, id := range ids {
		if _, ok := h.texts[id]; !ok {
			need = append(need, id)
		}
	}
	if len(need) == 0 {
		return nil
	}
	list, err := json.Marshal(need)
	if err != nil {
		return err
	}
	rows, err := q.Query(`SELECT id, title, topic, tags, aliases, body FROM memories WHERE id IN (SELECT value FROM json_each(?))`, string(list))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var t heirText
		if err := rows.Scan(&id, &t.title, &t.topic, &t.tags, &t.aliases, &t.body); err != nil {
			return err
		}
		h.texts[id] = t
	}
	return rows.Err()
}

// inherit gives the memories at the ends of the donors' chains the donors' aliases, counted as their own (the
// same weight, no part of a field's length), and keeps them in h.got. A memory that only an inherited alias
// reaches becomes a candidate.
func (r *ranker) inherit(q querier, donors []donor, h *inheritance) error {
	next := make([]string, len(donors))
	for i, d := range donors {
		next[i] = d.by
	}
	if err := h.walk(q, next); err != nil {
		return err
	}
	byHeir := map[string][]donor{}
	heirs := map[string]string{}
	var ids []string
	for _, d := range donors {
		end := chainEnd(h.nodes, d.by)
		if h.nodes[end].state != StateCurrent {
			continue
		}
		if _, ok := heirs[end]; !ok {
			heirs[end] = h.nodes[end].aliases
			ids = append(ids, end)
		}
		byHeir[end] = append(byHeir[end], d)
		ids = append(ids, d.id)
	}
	if err := readBelieved(q, ids, h.trusts); err != nil {
		return err
	}
	taken := takeOver(heirs, byHeir, h.trusts)
	if err := h.readTexts(q, slices.Collect(maps.Keys(taken))); err != nil {
		return err
	}
	for id, aliases := range taken {
		t := h.texts[id]
		f := tokensOf(t.title, t.topic, t.tags, t.aliases, t.body)
		// 별칭 토큰은 둘째 칸의 끝이어야 한다(indexFields).
		more := indexTokens(strings.Join(aliases, " "))
		f.toks[1] = append(f.toks[1], more...)
		f.aliases += len(more)
		r.replace(id, f)
		h.got[id] = append(h.got[id], aliases...)
	}
	return nil
}

// WithInheritedAliases is ms with, after its own, the aliases each takes over from the memories it replaced that
// the words of the tool input reach, for matching them against that input (MatchToolInput). It has no find query
// to narrow the replaced memories by, so it reads them all in one query and their sources in one more: it is for
// a path that reads all memories already (Triggered), not for a find. It reads nothing without ms or without
// words in input. The result is not for showing or writing: the memories do not keep those aliases.
func (s *Store) WithInheritedAliases(ms []Memory, input string) ([]Memory, error) {
	return withInherited(s.db, ms, input)
}

func withInherited(q querier, ms []Memory, input string) ([]Memory, error) {
	qs := inputTokens(input)
	if len(ms) == 0 || len(qs) == 0 {
		return ms, nil
	}
	r := newRanker(qs)
	rows, err := q.Query(`SELECT id, superseded_by, aliases FROM memories WHERE state=?`, StateSuperseded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := map[string]chainNode{}
	var donors []donor
	for rows.Next() {
		var id string
		n := chainNode{state: StateSuperseded}
		if err := rows.Scan(&id, &n.by, &n.aliases); err != nil {
			return nil, err
		}
		nodes[id] = n
		if isDonor(n.state, n.by, n.aliases) {
			if a := r.reached(parseAliases(n.aliases)); len(a) > 0 {
				donors = append(donors, donor{id, n.by, a})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	targets := map[string]string{} // id to its aliases column
	for _, m := range ms {
		if m.State == StateCurrent {
			targets[m.ID] = aliasesJSON(m.Aliases)
		}
	}
	heirs := map[string]string{}
	byHeir := map[string][]donor{}
	var ids []string
	for _, d := range donors {
		end := chainEnd(nodes, d.by)
		own, ok := targets[end]
		if !ok {
			continue
		}
		if _, ok := heirs[end]; !ok {
			heirs[end] = own
			ids = append(ids, end)
		}
		byHeir[end] = append(byHeir[end], d)
		ids = append(ids, d.id)
	}
	trusts := map[string]believed{}
	if err := readBelieved(q, ids, trusts); err != nil {
		return nil, err
	}
	taken := takeOver(heirs, byHeir, trusts)
	out := slices.Clone(ms)
	for i := range out {
		out[i] = taken.named(out[i])
	}
	return out, nil
}
