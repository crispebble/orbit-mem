package memory

import (
	"cmp"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// 이어받은 별칭: 대체된 기억의 별칭은 superseded_by 사슬 끝의 현재값을 찾을 때 그 기억의 별칭처럼 센다. 별칭은 옛 기억에만
// 있고 새 기억에는 써 넣지 않는다. 읽을 때 정하므로 대체를 되돌리거나 옛 기억을 영구 삭제하면 그대로 따라가고, 이미 대체돼
// 있던 기억에도 적용된다. 화면과 내보내기가 보이는 별칭(Memory.Aliases)은 바뀌지 않는다.
//
// 찾기는 옛 기억을 따로 찾지 않는다. 색인은 상태와 상관없이 모든 기억을 담으므로, 질의에 걸린 후보 가운데 대체된 것만 이어
// 줄 기억(donor)으로 삼고 그 사슬을 id로 따라간다. 질의에 걸리지 않은 옛 기억은 점수에 줄 것이 없어 읽지 않고, 별칭의 자리도
// 차지하지 않는다.

// donor is a replaced memory with aliases: a current memory at the end of its chain may take them over.
type donor struct {
	id, by  string // by is its superseded_by
	aliases string // the aliases column
	at      int64  // updated_at: when it was replaced
}

// isDonor says whether a memory with these columns can give its aliases.
func isDonor(state, by, aliases string) bool {
	return state == StateSuperseded && by != "" && aliases != "" && aliases != "[]"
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

// inheritFrom is what the memories at the ends of the donors' chains take over from them. A memory keeps its
// own aliases first and takes the donors' up to MaxAliases in all, the donor replaced later first, each alias
// once (NormalizeAliases). A donor with a source not to be believed gives nothing to a memory that is believed,
// and an alias the entry check refuses now (ScreenEntry) is left out. It reads by id only.
func inheritFrom(q querier, donors []donor) (inherited, error) {
	slices.SortFunc(donors, func(a, b donor) int { return cmp.Or(cmp.Compare(b.at, a.at), strings.Compare(a.id, b.id)) })
	ends := map[string]string{}
	byHeir := map[string][]donor{}
	for _, d := range donors {
		heir, err := chainEnd(q, d.by, ends)
		if err != nil {
			return nil, err
		}
		if heir != "" {
			byHeir[heir] = append(byHeir[heir], d)
		}
	}
	out := inherited{}
	for heir, from := range byHeir {
		taken, err := takenOver(q, heir, from)
		if err != nil {
			return nil, err
		}
		if len(taken) > 0 {
			out[heir] = taken
		}
	}
	return out, nil
}

// chainEnd is the current memory the chain that goes on at id ends in, or "" when it ends in nothing, in a memory
// that is neither current nor superseded, or loops. ends keeps the answers of the ids already walked.
func chainEnd(q querier, id string, ends map[string]string) (string, error) {
	var walked []string
	seen := map[string]bool{}
	end := ""
	for id != "" && !seen[id] {
		if known, ok := ends[id]; ok {
			end = known
			break
		}
		seen[id] = true
		walked = append(walked, id)
		var state, by string
		err := q.QueryRow(`SELECT state, superseded_by FROM memories WHERE id=?`, id).Scan(&state, &by)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
		if state == StateCurrent {
			end = id
		}
		if state != StateSuperseded {
			break
		}
		id = by
	}
	for _, w := range walked {
		ends[w] = end
	}
	return end, nil
}

// takenOver are the aliases memory heir takes from the donors, in their order (see inheritFrom).
func takenOver(q querier, heir string, donors []donor) ([]string, error) {
	var column string
	if err := q.QueryRow(`SELECT aliases FROM memories WHERE id=?`, heir).Scan(&column); err != nil {
		return nil, err
	}
	trusts, err := sourceTrusts(q, heir)
	if err != nil {
		return nil, err
	}
	top := "" // 출처가 없는 기억은 AI의 것이다(fillTrust): 빈 값은 믿는다
	for _, t := range trusts {
		top = higherTrust(top, t)
	}
	var offered []string
	for _, d := range donors {
		if !Untrusted(top) {
			from, err := sourceTrusts(q, d.id)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(from, Untrusted) {
				continue
			}
		}
		for _, a := range parseAliases(d.aliases) {
			if ScreenEntry([]string{a}, nil) == nil {
				offered = append(offered, a)
			}
		}
	}
	own, _ := NormalizeAliases(parseAliases(column))
	all, _ := NormalizeAliases(slices.Concat(own, offered))
	return all[len(own):], nil
}

// sourceTrusts are the trusts of the sources of memory id (SourceTrust).
func sourceTrusts(q querier, id string) ([]string, error) {
	rows, err := q.Query(`SELECT kind, trust FROM sources WHERE memory_id=?`, id)
	if noTrustColumn(err) {
		rows, err = q.Query(`SELECT kind, '' FROM sources WHERE memory_id=?`, id)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var src Source
		if err := rows.Scan(&src.Kind, &src.Trust); err != nil {
			return nil, err
		}
		out = append(out, SourceTrust(src))
	}
	return out, rows.Err()
}

// inherit gives the memories at the ends of the donors' chains their inherited aliases, counted as their own
// (the same weight, no part of a field's length), and adds what it gave to into. A memory that only an
// inherited alias reaches becomes a candidate.
func (r *ranker) inherit(q querier, donors []donor, into inherited) error {
	taken, err := inheritFrom(q, donors)
	if err != nil {
		return err
	}
	for id, aliases := range taken {
		var title, topic, tags, own, body string
		if err := q.QueryRow(`SELECT title, topic, tags, aliases, body FROM memories WHERE id=?`, id).
			Scan(&title, &topic, &tags, &own, &body); err != nil {
			return err
		}
		f := tokensOf(title, topic, tags, own, body)
		// 별칭 토큰은 둘째 칸의 끝이어야 한다(indexFields).
		more := indexTokens(strings.Join(aliases, " "))
		f.toks[1] = append(f.toks[1], more...)
		f.aliases += len(more)
		r.replace(id, f)
		into[id] = append(into[id], aliases...)
	}
	return nil
}

// WithInheritedAliases is ms with the aliases each takes over from the memories it replaced after its own, for
// matching them against a text that is no find query (MatchToolInput). Without a query to narrow them it reads
// every replaced memory with aliases, so it is for a path that reads all memories already (Triggered), not for a
// find. The result is not for showing or writing: the memories do not keep those aliases.
func (s *Store) WithInheritedAliases(ms []Memory) ([]Memory, error) {
	rows, err := s.db.Query(`SELECT id, superseded_by, aliases, updated_at FROM memories
		WHERE state=? AND superseded_by<>'' AND aliases NOT IN ('','[]')`, StateSuperseded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var donors []donor
	for rows.Next() {
		var d donor
		if err := rows.Scan(&d.id, &d.by, &d.aliases, &d.at); err != nil {
			return nil, err
		}
		donors = append(donors, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	taken, err := inheritFrom(s.db, donors)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(ms)
	for i := range out {
		out[i] = taken.named(out[i])
	}
	return out, nil
}
