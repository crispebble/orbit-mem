package version

import (
	"strconv"
	"strings"
)

// LearnAgentMinPluginVersion is the first plugin version that carries the cleanup agent (orbit-mem:cleanup). A
// hook that tells a session to start that agent must come from a plugin of this version or later: an older
// plugin has no such agent, so the lock the instruction takes would only expire.
const LearnAgentMinPluginVersion = "0.21.0"

// PluginCarriesLearnAgent says whether a plugin of the given version (the hook's --plugin-version) carries the
// cleanup agent. An empty or malformed version is false.
func PluginCarriesLearnAgent(pluginVersion string) bool {
	return AtLeast(pluginVersion, LearnAgentMinPluginVersion)
}

// AtLeast compares two dotted numeric versions part by part as numbers ("0.9.0" is below "0.21.0"); a missing
// part is 0. A version with an empty, signed, non-numeric or space-padded part (a prefix like "v", a suffix like
// "-rc1") is malformed and gives false whatever it is compared with.
func AtLeast(have, min string) bool {
	h, ok := parts(have)
	if !ok {
		return false
	}
	m, ok := parts(min)
	if !ok {
		return false
	}
	for i := range max(len(h), len(m)) {
		var a, b int
		if i < len(h) {
			a = h[i]
		}
		if i < len(m) {
			b = m[i]
		}
		if a != b {
			return a > b
		}
	}
	return true
}

func parts(v string) ([]int, bool) {
	if v == "" {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(v, ".") {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return nil, false
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}
