package memory

import (
	"encoding/json"
	"slices"
	"strings"
)

// 이어받은 별칭: 대체된 기억의 별칭은 superseded_by 사슬 끝의 현재값을 찾을 때 그 기억의 별칭처럼 센다. 별칭은 옛 기억에만
// 있고 새 기억에는 써 넣지 않는다. 읽을 때 정하므로 대체를 되돌리거나 옛 기억을 영구 삭제하면 그대로 따라가고, 이미 대체돼
// 있던 기억에도 적용된다. 화면과 내보내기가 보이는 별칭(Memory.Aliases)은 바뀌지 않는다.

// heir is a current memory with the aliases it takes over from the memories it replaced.
type heir struct {
	// title, topic, tags, own and body are the columns of the memory, for a find that only an inherited alias
	// reaches: the search index has no row with those names.
	title, topic, tags, own, body string
	aliases                       []string // the ones taken over, not among its own
	tokens                        []string // the index tokens of aliases
	fields                        *fieldTokens
}

// heirs are the memories that take over aliases, by id. A nil map takes none over.
type heirs map[string]*heir

// inheritedSQL is, for every memory that takes over aliases, its columns, the aliases of one memory it replaced
// and the sources of both, the memory replaced later first. It follows superseded_by from each superseded memory
// with aliases through superseded memories only: UNION drops a step already taken, so a loop ends, and a chain
// that leads to nothing or to a memory that is not current gives no row. %trust% is the trust column of sources.
const inheritedSQL = `WITH RECURSIVE chain(donor, node) AS (
	SELECT id, superseded_by FROM memories WHERE state='superseded' AND superseded_by<>'' AND aliases NOT IN ('','[]')
	UNION
	SELECT c.donor, m.superseded_by FROM chain c CROSS JOIN memories m ON m.id=c.node
		WHERE m.state='superseded' AND m.superseded_by<>'')
SELECT h.id, h.title, h.topic, h.tags, h.aliases, h.body, d.aliases,
	(SELECT json_group_array(json_array(kind, %trust%)) FROM sources WHERE memory_id=d.id),
	(SELECT json_group_array(json_array(kind, %trust%)) FROM sources WHERE memory_id=h.id)
FROM chain c CROSS JOIN memories h ON h.id=c.node CROSS JOIN memories d ON d.id=c.donor
WHERE h.state='current' ORDER BY h.id, d.updated_at DESC, d.id`

// readHeirs reads which current memories take over which aliases, in one query. A replaced memory with a source
// not to be believed gives nothing to a memory that is believed, and an alias the entry check refuses now
// (ScreenEntry) is left out. A memory keeps its own aliases first and takes others up to MaxAliases in all, each
// once (NormalizeAliases).
func readHeirs(q querier) (heirs, error) {
	rows, err := q.Query(strings.ReplaceAll(inheritedSQL, "%trust%", "trust"))
	if noTrustColumn(err) {
		rows, err = q.Query(strings.ReplaceAll(inheritedSQL, "%trust%", "''"))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := heirs{}
	for rows.Next() {
		var id, donor, donorSources, sources string
		var h heir
		if err := rows.Scan(&id, &h.title, &h.topic, &h.tags, &h.own, &h.body, &donor, &donorSources, &sources); err != nil {
			return nil, err
		}
		if anyUntrusted(donorSources) && !allUntrusted(sources) {
			continue
		}
		if out[id] == nil {
			out[id] = &h
		}
		for _, a := range parseAliases(donor) {
			if ScreenEntry([]string{a}, nil) == nil {
				out[id].aliases = append(out[id].aliases, a)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id, h := range out {
		own, _ := NormalizeAliases(parseAliases(h.own))
		all, _ := NormalizeAliases(slices.Concat(own, h.aliases))
		if h.aliases = all[len(own):]; len(h.aliases) == 0 {
			delete(out, id)
			continue
		}
		h.tokens = indexTokens(strings.Join(h.aliases, " "))
	}
	return out, nil
}

// sourceTrusts are the trusts of the sources in col, a JSON array of [kind, trust].
func sourceTrusts(col string) []string {
	var rows [][2]string
	if json.Unmarshal([]byte(col), &rows) != nil {
		return []string{TrustUntrusted}
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = SourceTrust(Source{Kind: r[0], Trust: r[1]})
	}
	return out
}

func anyUntrusted(col string) bool { return slices.ContainsFunc(sourceTrusts(col), Untrusted) }

// allUntrusted says whether a memory with the sources in col is not to be believed: it has sources and none is
// of the owner or an agent (a memory without sources is an agent's, fillTrust).
func allUntrusted(col string) bool {
	top := ""
	for _, t := range sourceTrusts(col) {
		top = higherTrust(top, t)
	}
	return Untrusted(top)
}

// named is m with the aliases it takes over after its own, for matching only.
func (hs heirs) named(m Memory) Memory {
	if h := hs[m.ID]; h != nil {
		m.Aliases = slices.Concat(m.Aliases, h.aliases)
	}
	return m
}

// extend is f, the field tokens of h's own text, with the tokens of the aliases taken over: at the end of the
// second field and counted with the aliases, so they weigh as its own do and lengthen no field.
func (h *heir) extend(f fieldTokens) fieldTokens {
	f.toks[1] = slices.Concat(f.toks[1], h.tokens)
	f.aliases += len(h.tokens)
	return f
}

// addHeirs adds the memories only an inherited alias makes candidates: the ones the query's tokens reach by their
// own text are added already.
func (r *ranker) addHeirs() {
	for id, h := range r.heirs {
		if _, ok := r.docs[id]; ok {
			continue
		}
		if _, _, hit := r.matches(fieldTokens{toks: [3][]string{1: h.tokens}, aliases: len(h.tokens)}); !hit {
			continue
		}
		if h.fields == nil {
			f := tokensOf(h.title, h.topic, h.tags, h.own, h.body)
			h.fields = &f
		}
		r.add(id, *h.fields)
	}
}

// WithInheritedAliases is ms with the aliases each takes over from the memories it replaced after its own, for
// matching them against a text (MatchToolInput). The result is not for showing or writing: the memories do not
// keep those aliases.
func (s *Store) WithInheritedAliases(ms []Memory) ([]Memory, error) {
	hs, err := readHeirs(s.db)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(ms)
	for i := range out {
		out[i] = hs.named(out[i])
	}
	return out, nil
}
