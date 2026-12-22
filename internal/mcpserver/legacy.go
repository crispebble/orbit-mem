package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 호스트 계약 v1 받기(명세 · orbit-mem 2판 14절): v1을 말하는 호스트는 한 판 동안 옛 인자를 그대로 보낼 수 있다. 확인 필드는
// 무시하고 경고 한 줄, 옛 resolve·conflictsWith도 무시하고 경고(supersede:<id>는 supersedes로 옮긴다), 옛 action stale은 remove로,
// 후보로 되돌리던 옛 restore(판 번호 없음)는 아무것도 하지 않고 경고한다. states의 옛 값은 memory_find가 늘 대응표로 읽는다
// (memory.LegacyStateFilter). 이 파일은 v2 도구의 모양을 건드리지 않고 입력만 고쳐 준다.

// legacyConfirmFields are the confirmation fields of before: ignored in a v1 call, with a warning.
var legacyConfirmFields = []string{"confirmQuote", "userQuote", "directive"}

// legacyGoneFields are the other inputs v2 no longer has.
var legacyGoneFields = []string{"resolve", "conflictsWith", "supersededBy"}

// CallV1 is Call for a host that speaks contract 1. See legacyInput for what it does with the old inputs; the
// warnings it gives come back in the warnings of a memory_save or memory_update result.
func (t Tools) CallV1(name string, input []byte, host, session string) (any, error) {
	in, warns, err := legacyInput(name, input)
	if err != nil {
		return nil, err
	}
	// 0.22의 resolve 고르기를 지킨다: skip은 아무것도 쓰지 않고, update:<id>는 그 기억의 edit로 옮긴다.
	if name == "memory_save" {
		if choice, id := legacyResolve(input); choice == "skip" || choice == "update" {
			return t.legacyResolved(choice, id, in, warns, host, session)
		}
	}
	if name == "memory_update" && legacyResolveRaw(input) == "skip" {
		var u UpdateIn
		if err := json.Unmarshal(in, &u); err != nil {
			return nil, err
		}
		m, err := t.h.s.Get(u.ID)
		return MemoryOut{Memory: m, Warnings: append(warns, "resolve skip: 아무것도 바꾸지 않았습니다")}, err
	}
	out, err := t.Call(name, in, host, session)
	if err != nil || len(warns) == 0 {
		return out, err
	}
	switch o := out.(type) {
	case SaveOut:
		o.Warnings = append(slices.Clone(o.Warnings), warns...)
		return o, nil
	case MemoryOut:
		o.Warnings = append(slices.Clone(o.Warnings), warns...)
		return o, nil
	}
	return out, nil
}

// legacyInput turns the input of a v1 call to name into one v2 takes, with the warnings to give. An input that is
// not a JSON object is left as it is (the tool says so). A memory_update that cannot mean anything now (an old
// supersede) is an error that names what to use.
func legacyInput(name string, input []byte) ([]byte, []string, error) {
	if name != "memory_save" && name != "memory_update" {
		return input, nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(input, &m); err != nil || m == nil {
		return input, nil, nil
	}
	var warns []string
	var confirm []string
	for _, k := range legacyConfirmFields {
		if _, ok := m[k]; ok {
			confirm = append(confirm, k)
			delete(m, k)
		}
	}
	if len(confirm) > 0 {
		warns = append(warns, fmt.Sprintf("확인 필드(%s)는 2판에서 쓰이지 않아 무시했습니다: 사용자 확인 없이 바로 저장·고칩니다", strings.Join(confirm, "·")))
	}
	var gone []string
	for _, k := range legacyGoneFields {
		if raw, ok := m[k]; ok {
			if k == "resolve" && name == "memory_save" {
				var r string
				if json.Unmarshal(raw, &r) == nil {
					choice, id, _ := strings.Cut(strings.TrimSpace(r), ":")
					id = strings.TrimSpace(id)
					switch {
					case choice == "supersede" && id != "": // 옮긴다: 무시했다는 경고 대신 옮겼다는 경고 하나
						var cur []string
						_ = json.Unmarshal(m["supersedes"], &cur)
						m["supersedes"], _ = json.Marshal(append(cur, id))
						warns = append(warns, "resolve supersede:"+id+"는 supersedes로 옮겼습니다")
						delete(m, k)
						continue
					case choice == "skip" || choice == "update": // CallV1이 그 뜻대로 처리하고 경고를 단다
						delete(m, k)
						continue
					}
				}
			}
			if k == "supersededBy" {
				return nil, nil, fmt.Errorf("%w: supersede는 없어졌습니다. memory_save의 supersedes로 새 기억이 옛 기억을 대체하게 하세요", memory.ErrInvalid)
			}
			gone = append(gone, k)
			delete(m, k)
		}
	}
	if len(gone) > 0 {
		warns = append(warns, fmt.Sprintf("%s는 2판에서 없어져 무시했습니다", strings.Join(gone, "·")))
	}
	if name == "memory_update" {
		var action string
		_ = json.Unmarshal(m["action"], &action)
		switch {
		case action == "stale":
			m["action"], _ = json.Marshal(actionRemove)
			warns = append(warns, "action stale은 2판에서 remove입니다(치움). remove로 받았습니다")
		case action == "confirm":
			m["action"], _ = json.Marshal(actionEdit)
			warns = append(warns, "action confirm은 2판에서 없어졌습니다(저장하면 바로 현재 값). 아무것도 바꾸지 않았습니다")
		case action == "supersede":
			return nil, nil, fmt.Errorf("%w: supersede는 없어졌습니다. memory_save의 supersedes로 새 기억이 옛 기억을 대체하게 하세요", memory.ErrInvalid)
		case action == "restore" && m["version"] == nil:
			m["action"], _ = json.Marshal(actionEdit)
			warns = append(warns, "restore는 2판에서 되살릴 판 번호(version)가 있어야 합니다. 후보로 되돌리던 옛 restore는 아무것도 하지 않았습니다")
		}
	}
	out, err := json.Marshal(m)
	return out, warns, err
}

// legacyResolveRaw is the resolve string of a v1 input ("" when none).
func legacyResolveRaw(input []byte) string {
	var m struct {
		Resolve string `json:"resolve"`
	}
	_ = json.Unmarshal(input, &m)
	return strings.TrimSpace(m.Resolve)
}

// legacyResolve splits a v1 memory_save resolve into its choice (add, update, supersede, skip) and the memory it names.
func legacyResolve(input []byte) (choice, id string) {
	choice, id, _ = strings.Cut(legacyResolveRaw(input), ":")
	return strings.TrimSpace(choice), strings.TrimSpace(id)
}

// legacyResolved answers the two v1 choices that 2판 has no input for. skip writes nothing and says so (skipped), the
// memory it names (or none) as it is. update:<id> edits that memory with the save's title, body, tags, tools and
// aliases (what the save leaves empty stays), through memory_update, so it is one change with a changeId.
func (t Tools) legacyResolved(choice, id string, in []byte, warns []string, host, session string) (any, error) {
	if choice == "skip" {
		out := SaveOut{Skipped: true, MemoryOut: MemoryOut{Warnings: append(warns, "resolve skip: 아무것도 저장하지 않았습니다")}}
		if id != "" {
			if m, err := t.h.s.Get(id); err == nil {
				out.Memory = m
			}
		}
		return out, nil
	}
	if id == "" {
		return nil, fmt.Errorf("%w: resolve update에는 고칠 기억 id가 필요합니다(update:<id>)", memory.ErrInvalid)
	}
	var save map[string]json.RawMessage
	if err := json.Unmarshal(in, &save); err != nil {
		return nil, err
	}
	upd := map[string]any{"id": id, "reason": "memory_save resolve update(계약 1)"}
	for _, k := range []string{"title", "body", "tags", "tools", "aliases", "link"} {
		if v, ok := save[k]; ok {
			upd[k] = v
		}
	}
	if v, ok := save["links"]; ok {
		upd["link"] = v
	}
	b, _ := json.Marshal(upd)
	out, err := t.Call("memory_update", b, host, session)
	if err != nil {
		return nil, err
	}
	mo := out.(MemoryOut)
	mo.Warnings = append(slices.Clone(mo.Warnings), append(warns, "resolve update:"+id+"는 그 기억의 memory_update edit로 옮겼습니다")...)
	return SaveOut{Saved: true, MemoryOut: mo}, nil
}
