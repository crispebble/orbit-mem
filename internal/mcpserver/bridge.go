package mcpserver

import (
	"slices"
	"strings"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/hostbridge"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// bridge.go joins the read bridge (internal/hostbridge, 명세 · orbit-mem 2판 17절) to memory_find and memory_get: a
// Claude auto memory file shows up in a find as an index line marked with its source (host_memory) and its id
// (h-…), and memory_get reads its body. The bridge is read-only and never part of an injection.

// bridgeKind is the kind of a bridge line: a host memory file is none of the five kinds of orbit-mem's own memories.
const bridgeKind = "host_memory"

// bridgeUnscoped is the applies-to a bridge file shows when its folder was not matched to a known one: only
// scope=all finds it.
const bridgeUnscoped = "(범위 없음)"

// bridgeSlots is how many of a find's limit a bridge file may take when orbit-mem's own memories fill it: a quarter,
// at least one. Room the own memories leave over goes to the bridge too.
func bridgeSlots(limit int) int { return max(1, limit/4) }

// withBridge adds the bridge files that match the find to items (the lines of orbit-mem's own memories, at most
// limit). The bridge joins only a plain look at the current values: a filter by kind, tag or state other than
// current leaves it out, as a host memory file has none of them. Own memories come first; when together they
// pass limit, the bridge keeps its slots (bridgeSlots) and the own lines give way.
func (h handlers) withBridge(items []FindItem, in FindIn, states []string, here place.Place, detail string, limit int) []FindItem {
	if len(in.Kinds) > 0 || len(in.Tags) > 0 || (len(states) > 0 && !slices.Contains(states, memory.StateCurrent)) {
		return items
	}
	// 파일이 없어졌거나 30일이 지난 줄은 훑기를 기다리지 않고 뺀다(명세 17절). 살아 있는 줄을 limit개 채울 때까지 다음
	// 후보를 이어서 본다(색인 상한이 있어 끝이 있다). 죽은 줄을 봤으면 다음 세션 시작이 바로 다시 훑게 한다.
	now, sawDead := h.s.Now(), false
	q := memory.BridgeQuery{Limit: limit, Keep: func(f memory.BridgeFile) bool {
		ok := hostbridge.Alive(f.Path, now)
		sawDead = sawDead || !ok
		return ok
	}}
	switch in.Scope {
	case "", "here":
		q.Place = &here
	case "global":
		q.GlobalOnly = true
	case "all":
		q.All = true
	}
	files, err := h.bridgeFiles(q, bridgePhrases(in)) // 다리 색인을 못 읽어도 찾기는 기억 결과만으로 이어진다
	if sawDead {
		_ = h.s.BridgeClearTried()
	}
	if err != nil || len(files) == 0 {
		return items
	}
	room := limit - len(items)
	if room < len(files) { // 한도를 넘으면 다리 몫은 지키고 기억 줄이 물러난다
		take := min(len(files), max(room, bridgeSlots(limit)))
		files = files[:take]
		items = items[:max(0, limit-take)]
	}
	for _, f := range files {
		it := findItem(bridgeMemory(f, ""), detail, "")
		it.Source = memory.SourceHostMemory
		items = append(items, it)
	}
	return items
}

// bridgePhrases are the words a find looks for in the bridge, one BridgeFind each: query, then queries. With no
// other phrases it is query alone, as written (an empty one lists the newest files). With some, a phrase without a
// letter or digit is left out: BridgeFind would take it as an empty query and give every file.
func bridgePhrases(in FindIn) []string {
	others := cleanPhrases(in.Queries)
	if len(others) == 0 {
		return []string{in.Query}
	}
	var out []string
	for _, p := range append([]string{in.Query}, others...) {
		if strings.IndexFunc(p, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) >= 0 {
			out = append(out, p)
		}
	}
	return out
}

// bridgeFiles merges the files found by each phrase, those of an earlier phrase first, each file once, at most
// q.Limit.
func (h handlers) bridgeFiles(q memory.BridgeQuery, phrases []string) ([]memory.BridgeFile, error) {
	var out []memory.BridgeFile
	seen := map[string]bool{}
	for _, p := range phrases {
		q.Query = p
		files, err := h.s.BridgeFind(q)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if len(out) < q.Limit && !seen[f.ID] {
				seen[f.ID] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// bridgeMemory shapes a bridge file as the memory the views draw: body is its text for memory_get, or "" for a find
// line, which shows the index summary.
func bridgeMemory(f memory.BridgeFile, body string) memory.Memory {
	applies := f.Dir
	if applies == "" {
		applies = bridgeUnscoped
	}
	if body == "" {
		body = f.Summary
	}
	return memory.Memory{ID: f.ID, Kind: bridgeKind, State: memory.StateCurrent, Title: f.Title, Body: body, AppliesTo: applies,
		Version: 1, UpdatedAt: f.MTime, Trust: memory.TrustAgent, Sources: []memory.Source{{Kind: memory.SourceHostMemory, Ref: f.Path}}}
}

// bridgeGet is memory_get of a bridge id: the body of the file as the host wrote it last (hostbridge.Read checks it
// again), with the file as its one source (kind host_memory).
func (h handlers) bridgeGet(id string, full bool) (MemoryView, error) {
	f, err := hostbridge.Read(h.s, id, hostbridge.Options{Now: h.s.Now()})
	if err != nil {
		return MemoryView{}, err
	}
	m := bridgeMemory(memory.BridgeFile{ID: f.ID, Path: f.Path, Dir: f.Dir, Title: f.Title, MTime: f.MTime.UnixMilli()}, f.Body)
	return memoryViewReview(m, "", "", "", func(string) (string, string) { return "", "" }, full), nil
}
