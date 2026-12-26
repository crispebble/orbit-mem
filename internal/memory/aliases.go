package memory

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of a memory's aliases (Memory.Aliases). They are the tags' limit: a few short words of another way to
// say the same thing, not a second body.
const (
	MaxAliases    = 10
	MaxAliasRunes = 50
)

// NormalizeAliases is the aliases as a memory keeps them: each one with its white space folded to single
// spaces, empty ones dropped, and the ones that equal an earlier one once case and width are ignored
// (Normalize) dropped, in the order given. kept stops at MaxAliases and trimmed says whether anything past the
// limits (a count above MaxAliases, a length above MaxAliasRunes, a control character) was left out, so a caller that must not
// lose a word silently can refuse (cleanAliases, or a tool's own check with a message) and one that reads a file
// written elsewhere can take what fits.
func NormalizeAliases(aliases []string) (kept []string, trimmed bool) {
	kept = []string{}
	seen := map[string]bool{}
	for _, a := range aliases {
		a = strings.Join(strings.Fields(a), " ")
		if a == "" {
			continue
		}
		if utf8.RuneCountInString(a) > MaxAliasRunes || strings.ContainsFunc(a, unicode.IsControl) {
			// 제어 문자(공백류는 위에서 접혔다)는 색인과 응답에 그대로 실리므로 길이 초과처럼 버리고 알린다.
			trimmed = true
			continue
		}
		k := Normalize(a)
		if seen[k] {
			continue
		}
		if len(kept) == MaxAliases {
			trimmed = true
			continue
		}
		seen[k] = true
		kept = append(kept, a)
	}
	return kept, trimmed
}

// cleanAliases is NormalizeAliases for a save or an update: a list over the limits, or an alias that looks like
// a secret, is ErrInvalid and nothing is written. An alias is indexed and shown back as written, so a
// secret in one would spread like one in the body. The tools say which of the two it was before they call
// (mcpserver checkAliases); this is the domain's own refusal.
func cleanAliases(aliases []string) ([]string, error) {
	kept, trimmed := NormalizeAliases(aliases)
	if trimmed {
		return nil, ErrInvalid
	}
	for _, a := range kept {
		if MaskSecrets(a) != a {
			return nil, ErrInvalid
		}
	}
	return kept, nil
}

// passing is texts, the aliases or tags of memories, without the ones the entry check refuses now (ScreenEntry): a
// memory from before the check can hold one, and a write that takes its words over would be refused whole for it.
func passing(texts []string) []string {
	return slices.DeleteFunc(slices.Clone(texts), func(t string) bool { return ScreenEntry([]string{t}, nil) != nil })
}

// mergedAliases are the aliases the memory that merges the memories ids gets, one memory after another, as one list
// NormalizeAliases keeps (no repeat once case and width are ignored, at most MaxAliases, the first ones first), of the
// ones the entry check takes (passing).
// trust is the merged memory's: one that is believed takes no alias of a memory with a source not to be believed,
// as when it takes over the aliases of a memory it replaced (takeOver). into is the one of ids the others are merged
// into, which keeps its own whatever its sources; "" when the merged memory is a new one.
func mergedAliases(q querier, ids []string, trust, into string) ([]string, error) {
	sources := map[string]believed{}
	if err := readBelieved(q, ids, sources); err != nil {
		return nil, err
	}
	var all []string
	for _, id := range ids {
		if !Untrusted(trust) && sources[id].any && id != into {
			continue
		}
		m, err := getTx(q, id)
		if err != nil {
			return nil, err
		}
		all = append(all, m.Aliases...)
	}
	kept, _ := NormalizeAliases(passing(all))
	return kept, nil
}

// aliasesJSON is the aliases column: a JSON array, "[]" for none.
func aliasesJSON(aliases []string) string {
	if len(aliases) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(aliases)
	return string(b)
}

// parseAliases reads the aliases column; anything but a JSON array of texts reads as none.
func parseAliases(col string) []string {
	var out []string
	if json.Unmarshal([]byte(col), &out) != nil || len(out) == 0 {
		return nil
	}
	return out
}
