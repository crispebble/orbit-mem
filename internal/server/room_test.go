package server

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/backup"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const plenty = 1 << 40

// limited gives every account a limit of n bytes: the least the settings take is more than a test can fill.
func (w *web) limited(n int64) {
	w.server.spaces.limit = func(string) (int64, error) { return n, nil }
}

// disk has the disk of the server have n bytes left.
func (w *web) disk(n int64) {
	w.server.spaces.free = func(string) (int64, error) { return n, nil }
}

func (w *web) used(u User) (n int64) {
	w.t.Helper()
	w.server.Wait()
	w.store(u, func(st *memory.Store) (err error) { n, err = st.Used(); return err })
	return n
}

func fact(title string) memory.Memory {
	return memory.Memory{ID: memory.NewID("m-"), Kind: memory.KindFact, Scope: memory.ScopeGlobal, State: memory.StateCurrent,
		Title: title, Body: title + ".", Version: 1, CreatedAt: 1, UpdatedAt: 1}
}

// refusal is what a tool call of the device token was refused with, "" when it was not.
func (w *web) refusal(token, name string, args map[string]any) string {
	w.t.Helper()
	w.clock.t = w.clock.t.Add(time.Second) // 분당 횟수에 걸리지 않게 한다
	var out cloudapi.CallOut
	if st, code := w.do("POST", cloudapi.PathCall, token, callBody(w.t, name, args), &out); st != 200 {
		w.t.Fatalf("%s: %d %s", name, st, code)
	}
	if out.Error == nil {
		return ""
	}
	return out.Error.Message
}

func lastLedger(t *testing.T, ch *memory.Changes) string {
	t.Helper()
	for _, it := range slices.Backward(ch.Items) {
		if it.Kind == memory.ChangedLedger {
			return it.ID
		}
	}
	t.Fatal("원장 줄이 없다")
	return ""
}

// 늘 지켜야 할 것: 자리가 없는 계정의 저장과 고침은 어느 길로 와도 남지 않고, 찾기와 읽기는 된다. 도구 표를 돌므로 새 도구를
// 더하면 여기에 인자를 적어야 통과한다. 같은 요청을 자리가 있을 때 보내 요청 자체는 되는 것임을 보인다.
func TestRoom_자리가_없으면_모든_쓰는_길이_막히고_읽는_길은_된다(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(w *web)
		want error
	}{
		"용량":        {func(w *web) { w.limited(1) }, ErrFull},
		"디스크":       {func(w *web) { w.disk(leastFree - 1) }, ErrDiskLow},
		"관리자도 디스크는": {func(w *web) { w.limited(0); w.disk(leastFree - 1) }, ErrDiskLow},
		"재지 못함": {func(w *web) {
			w.server.spaces.free = func(string) (int64, error) { return 0, errors.New("statfs") }
		}, ErrNoMeasure},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPublicWeb(t)
			a := w.appOf("하영", AccessWrite)
			token, u, _ := w.deviceOf("하영")
			id, ch := w.save(token, "배포 규칙", "배포")
			other, _ := w.save(token, "이을 기억", "이을 것")
			args := toolArgs(id, lastLedger(t, ch))
			appArgs := map[string]map[string]any{
				"memory_find": {"query": "배포"}, "memory_get": {"ids": []string{id}}, "memory_save": note("앱의 새 사실", "user"),
				"memory_update": {"id": other, "body": "바뀐 글"}, "memory_revert": {"change": ""},
			}
			_, appArgs["memory_revert"]["change"] = a.saved(note("앱이 남긴 것", "user"))
			imports := map[string]cloudapi.ImportIn{
				"기억": {Memories: []memory.Memory{fact("올린 사실")}},
				"연결": {Links: []cloudapi.ImportLink{{From: id, To: other, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser}}},
			}
			limit, free := w.server.spaces.limit, w.server.spaces.free
			c.set(w)
			rows, used := w.memoryRows(u), w.used(u)
			tools := slices.Sorted(maps.Keys(toolNeeds))
			for _, tool := range tools {
				if args[tool] == nil || appArgs[tool] == nil {
					t.Errorf("도구 %s의 인자가 이 시험에 없다", tool)
					continue
				}
				got := w.refusal(token, tool, args[tool])
				text, failed := a.call(tool, appArgs[tool])
				if toolNeeds[tool] == AccessRead {
					if got != "" || failed {
						t.Errorf("%s: %q, 앱 %q", tool, got, text)
					}
				} else if got != c.want.Error() || !failed || text != c.want.Error() {
					t.Errorf("%s: %q, 앱 %v %q", tool, got, failed, text)
				}
			}
			for what, in := range imports {
				if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 422 || code != cloudapi.CodeFull {
					t.Errorf("올리기 %s: %d %s", what, st, code)
				}
			}
			sameRows(t, "기억", rows, w.memoryRows(u))
			if now := w.used(u); now != used {
				t.Errorf("크기 %d → %d", used, now)
			}
			w.server.spaces.limit, w.server.spaces.free = limit, free
			for _, tool := range []string{"memory_update", "memory_save", "memory_revert"} {
				if tool == "memory_revert" { // 앞의 고침이 배포 규칙을 바꿨다: 앱의 것만 되돌린다
					if text, failed := a.call(tool, appArgs[tool]); failed {
						t.Errorf("자리가 난 뒤의 %s: %s", tool, text)
					}
				} else if got := w.refusal(token, tool, args[tool]); got != "" {
					t.Errorf("자리가 난 뒤의 %s: %s", tool, got)
				}
			}
			for what, in := range imports {
				if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 200 {
					t.Errorf("자리가 난 뒤의 올리기 %s: %d %s", what, st, code)
				}
			}
		})
	}
}

func TestRoom_완전히_지우거나_용량을_늘리면_다시_저장된다(t *testing.T) {
	w := newWeb(t)
	addUser(t, w.accounts, "관리자")
	token, u, _ := w.deviceOf("하영")
	var ids []string
	for _, title := range []string{"하나", "둘", "셋", "넷", "다섯"} {
		m := fact(title)
		m.Body = strings.Repeat(title+" ", 3000)
		if st, code := w.do("POST", cloudapi.PathImport, token, cloudapi.ImportIn{Memories: []memory.Memory{m}}, nil); st != 200 {
			t.Fatal(st, code)
		}
		ids = append(ids, m.ID)
	}
	save := func(title string) string { return w.refusal(token, "memory_save", note(title, "user")) }
	used := w.used(u)
	w.limited(used - 1)
	if got := save("막힐 것"); got != ErrFull.Error() {
		t.Fatalf("찬 계정: %q", got)
	}
	w.limited(plenty)
	if got := save("늘린 뒤"); got != "" {
		t.Errorf("늘린 뒤: %q", got)
	}
	w.limited(used - 1)
	var out cloudapi.ForgetOut
	if st, code := w.do("POST", cloudapi.PathForget, token, cloudapi.ForgetIn{IDs: ids}, &out); st != 200 || len(out.Forgotten) != len(ids) {
		t.Fatal(st, code, out.Forgotten)
	}
	if got := save("지운 뒤"); got != "" {
		t.Errorf("지운 뒤: %q", got)
	}
	// 관리자는 한도가 없다: 실제 설정으로 본다
	w.server.spaces.limit = w.accounts.LimitOf
	if err := w.accounts.SetAdmin(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if n, err := w.accounts.LimitOf(u.ID); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if got := save("관리자의 것"); got != "" {
		t.Errorf("관리자: %q", got)
	}
}

func TestRoom_치우기는_다른_것을_싣지_않았을_때만_자리를_보지_않는다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	id, _ := w.save(token, "치울 규칙", "치울 것")
	other, _ := w.save(token, "이을 기억", "이을 것")
	w.limited(1)
	remove := func(pairs ...any) map[string]any {
		out := map[string]any{"id": id, "action": "remove"}
		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i].(string)] = pairs[i+1]
		}
		return out
	}
	rows := w.memoryRows(u)
	for what, args := range map[string]map[string]any{
		"긴 까닭":      remove("reason", strings.Repeat("가", longestReason+1)),
		"제목":        remove("title", "새 제목"),
		"본문":        remove("body", "새 글"),
		"본문 null":   remove("body", nil),
		"태그":        remove("tags", []string{"a"}),
		"별칭":        remove("aliases", []string{"a"}),
		"도구":        remove("tools", []string{"Bash"}),
		"종류":        remove("kind", "fact"),
		"대상":        remove("appliesTo", "user"),
		"옛 대상":      remove("scope", "global"),
		"옛 폴더":      remove("project", "/home/ha"),
		"버전":        remove("version", 1),
		"이음":        remove("link", []any{map[string]any{"id": other, "note": "쪽지"}}),
		"뗌":         remove("unlink", []any{map[string]any{"id": other}}),
		"대문자 까닭":    remove("reason", strings.Repeat("가", longestReason+1), "Reason", "짧음"),
		"겹친 긴 까닭":   remove("Reason", strings.Repeat("가", longestReason+1), "reason", "짧음"),
		"모르는 칸":     remove("unknown", strings.Repeat("가", 1000)),
		"지정한 고침":    {"id": id, "action": "edit", "title": "새 제목"},
		"핵심에 올리기":   {"id": id, "action": "pin"},
		"버전으로 되살리기": {"id": id, "action": "restore", "version": 1},
		"재검토함":      {"id": id, "action": "reviewed"},
	} {
		if got := w.refusal(token, "memory_update", args); got != ErrFull.Error() {
			t.Errorf("%s: %q", what, got)
		}
	}
	sameRows(t, "기억", rows, w.memoryRows(u))
	w.disk(leastFreeToRemove - 1)
	if got := w.refusal(token, "memory_update", remove()); got != ErrDiskLow.Error() {
		t.Errorf("디스크가 거의 찼을 때: %q", got)
	}
	w.disk(leastFreeToRemove) // 저장은 1GB부터 막지만 치우기는 된다
	if got := w.refusal(token, "memory_update", remove("reason", strings.Repeat("가", longestReason), "expectedVersion", 1)); got != "" {
		t.Errorf("치우기: %q", got)
	}
	if m := w.memory(u, id); m.State != memory.StateRemoved {
		t.Errorf("상태 %s", m.State)
	}
}

// 늘 지켜야 할 것: 자리가 없는 계정과 읽기만 하는 연결이 무엇을 되풀이해 보내도 기억 DB가 끝없이 늘지 않는다.
func TestRoom_찬_계정과_읽기_연결은_무엇을_보내도_DB를_늘리지_못한다(t *testing.T) {
	w := newPublicWeb(t)
	a := w.appOf("하영", AccessRead)
	token, u, _ := w.deviceOf("하영")
	reader, _, rd := w.deviceOf("하영")
	w.lower(u, rd)
	id, _ := w.save(token, "배포 규칙", "배포")
	long := strings.Repeat("가", 290_000)
	send := func(token string, change func(req map[string]any)) (int, string) {
		w.clock.t = w.clock.t.Add(time.Second)
		var in struct{ Request map[string]any }
		b, _ := json.Marshal(callBody(t, "memory_find", map[string]any{"query": "배포"}))
		if err := json.Unmarshal(b, &in); err != nil {
			t.Fatal(err)
		}
		change(in.Request)
		return w.do("POST", cloudapi.PathCall, token, map[string]any{"request": in.Request}, nil)
	}
	field := func(name string, value any) func(map[string]any) { return func(r map[string]any) { r[name] = value } }
	args := func(name string, value map[string]any) func(map[string]any) {
		return func(r map[string]any) { r["name"], r["args"] = name, value }
	}
	before := w.used(u)
	for _, name := range []string{"host", "session", "agent"} {
		if st, code := send(reader, field(name, long)); st != 400 || code != cloudapi.CodeBadRequest {
			t.Errorf("긴 %s: %d %s", name, st, code)
		}
		if st, _ := send(reader, field(name, strings.Repeat("a", longestName+1))); st != 400 {
			t.Errorf("257바이트 %s: %d", name, st)
		}
	}
	if now := w.used(u); now != before {
		t.Errorf("거절한 요청이 DB를 늘렸다: %d → %d", before, now)
	}
	for _, name := range []string{"host", "session", "agent"} {
		if st, code := send(reader, field(name, strings.Repeat("a", longestName))); st != 200 {
			t.Errorf("256바이트 %s: %d %s", name, st, code)
		}
	}
	reads := []func(map[string]any){
		args("memory_find", map[string]any{"query": long}),
		args("memory_find", map[string]any{"query": "배포", "queries": []string{long}}),
		args("memory_find", map[string]any{"query": "배포", "scope": long}),
		args("memory_find", map[string]any{"query": "배포", "tags": []string{long[:270_000]}, "kinds": []string{long[:270_000]}, "states": []string{long[:270_000]}}),
		args("memory_find", map[string]any{"query": "배포", "detail": long}),
		args("memory_get", map[string]any{"ids": []string{long}}),
		field("parent", long), field("profile", long), field("requestId", long), field("task", long), field("agentType", long),
		field("prompt", long), field("idempotencyKey", long),
		field("where", map[string]any{"key": "github.com/a/" + long, "kind": "remote"}),
	}
	// 자리가 있으면 읽은 사건이 남는다. 그 하나하나가 보낸 글만큼 커지지는 않는다.
	const rounds, eventBytes = 3, 16 << 10
	before = w.used(u)
	for range rounds {
		for _, change := range reads {
			send(reader, change)
		}
		a.call("memory_find", map[string]any{"query": long[:300_000]})
	}
	if grown := w.used(u) - before; grown > rounds*int64(len(reads)+1)*eventBytes {
		t.Errorf("읽기 연결이 %d바이트를 늘렸다", grown)
	}
	w.limited(1)
	before = w.used(u)
	writes := append(slices.Clone(reads),
		args("memory_save", note("새 사실", "user", "body", strings.Repeat("a ", 15_000))),
		args("memory_save", note("새 사실", "user", "idempotencyKey", long)),
		args("memory_update", map[string]any{"id": id, "action": "remove", "reason": long}),
		args("memory_update", map[string]any{"id": "m-없음", "action": "remove"}),
		args("memory_update", map[string]any{"id": id, "action": "remove", "expectedVersion": 99}),
		args("memory_revert", map[string]any{"change": long}),
		args("memory_revert", map[string]any{"session": long}))
	for range rounds {
		for _, change := range writes {
			send(token, change)
			send(reader, change)
		}
		a.call("memory_find", map[string]any{"query": long})
		w.do("POST", cloudapi.PathForget, token, cloudapi.ForgetIn{IDs: []string{"m-없음"}, Reason: "까닭"}, nil)
	}
	if now := w.used(u); now != before {
		t.Errorf("찬 계정이 DB를 늘렸다: %d → %d", before, now)
	}
	// 치우기는 기억마다 한 번이다
	if got := w.refusal(token, "memory_update", map[string]any{"id": id, "action": "remove"}); got != "" {
		t.Fatal(got)
	}
	before = w.used(u)
	rows := w.memoryRows(u)
	for range 10 {
		if got := w.refusal(token, "memory_update", map[string]any{"id": id, "action": "remove"}); got != ErrFull.Error() {
			t.Errorf("이미 치운 기억: %q", got)
		}
	}
	sameRows(t, "이미 치운 기억", rows, w.memoryRows(u))
	if now := w.used(u); now != before {
		t.Errorf("이미 치운 기억을 또 치워 늘렸다: %d → %d", before, now)
	}
}

// 막힌 뒤에 200으로 답하면 컴퓨터가 제 기억을 뺀다.
func TestImport_도중에_자리가_없어지면_422이고_다시_보내면_마저_들어간다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	w.save(token, "있던 기억", "있던 것")
	pinned, plain := fact("핵심이던 것"), fact("그냥 기억")
	pinned.Pinned = true
	in := cloudapi.ImportIn{Memories: []memory.Memory{pinned, plain}, Links: []cloudapi.ImportLink{{From: pinned.ID, To: plain.ID, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser}}}
	// 차례는 기억, 그 기억의 고정, 다음 기억, 연결이다. 앞에서부터 하나씩 더 들어간 뒤에 막는다.
	for stop, want := range []struct{ memories, pins, links int }{{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {2, 1, 0}} {
		w.runsOutAfter(min(stop, 1)) // 앞 바퀴에서 들어간 것은 다시 쓰지 않으므로 묻지 않는다
		if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 422 || code != cloudapi.CodeFull {
			t.Fatalf("%d번째에서 막힘: %d %s", stop, st, code)
		}
		w.disk(plenty)
		var memories, pins, links int
		w.store(u, func(st *memory.Store) error {
			for _, m := range []memory.Memory{pinned, plain} {
				if got, err := st.Get(m.ID); err == nil {
					memories++
					links += len(got.Links)
					if got.Pinned {
						pins++
					}
				}
			}
			return nil
		})
		if memories != want.memories || pins != want.pins || links != 2*want.links {
			t.Errorf("%d번째에서 막힌 뒤: 기억 %d, 핵심 %d, 연결 %d", stop, memories, pins, links)
		}
	}
	var out cloudapi.ImportOut
	if st, code := w.do("POST", cloudapi.PathImport, token, in, &out); st != 200 || out.Linked != 1 || len(out.Unpinned) != 0 {
		t.Errorf("다시 보내기: %d %s %+v", st, code, out)
	}
	// 사람이 내린 핵심은 다시 보내도 올리지 않는다
	w.person(token, "memory_update", map[string]any{"id": pinned.ID, "action": "unpin"})
	if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 200 || w.memory(u, pinned.ID).Pinned {
		t.Errorf("내린 핵심: %d %s %v", st, code, w.memory(u, pinned.ID).Pinned)
	}
}

func TestImport_마지막_고정만_막혀도_422다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	w.save(token, "있던 기억", "있던 것")
	m := fact("핵심이던 것")
	m.Pinned = true
	in := cloudapi.ImportIn{Memories: []memory.Memory{m}}
	w.runsOutAfter(1)
	if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 422 || code != cloudapi.CodeFull {
		t.Errorf("고정이 막힘: %d %s", st, code)
	}
	w.disk(plenty)
	if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 200 || !w.memory(u, m.ID).Pinned {
		t.Errorf("다시 보내기: %d %s, 핵심 %v", st, code, w.memory(u, m.ID).Pinned)
	}
}

// 늘 지켜야 할 것: 올리기는 서버에 이미 있던 다른 내용의 기억을 바꾸지 않는다. 같은 기억을 양쪽에서 한 번씩 바꾸면 버전이 같다.
func TestImport_버전만_같고_서버에서_달라진_기억은_고정하지_않는다(t *testing.T) {
	for name, c := range map[string]struct {
		edit map[string]any         // 서버에서 고친 것. 없으면 올린 그대로다
		push func(m *memory.Memory) // 컴퓨터에서 달라진 것
	}{
		"서버에서 본문을 고침":         {edit: map[string]any{"body": "서버에서 고친 글"}},
		"서버에서 제목을 고침":         {edit: map[string]any{"title": "서버에서 고친 제목"}},
		"제목과 본문은 같고 태그를 고침":   {edit: map[string]any{"tags": []string{"새태그"}}},
		"서버에서 치움":             {edit: map[string]any{"action": "remove"}},
		"다른 컴퓨터가 올린 다른 본문":    {push: func(m *memory.Memory) { m.Body = "이 컴퓨터의 글" }},
		"다른 컴퓨터가 올린 다른 제목":    {push: func(m *memory.Memory) { m.Title = "이 컴퓨터의 제목" }},
		"다른 컴퓨터가 올린 치우지 않은 것": {push: func(m *memory.Memory) { m.State = memory.StateRemoved }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			token, u, _ := w.deviceOf("하영")
			m := fact("양쪽에 있는 기억")
			if c.edit == nil {
				m.Version = 2
			}
			if st, code := w.do("POST", cloudapi.PathImport, token, cloudapi.ImportIn{Memories: []memory.Memory{m}}, nil); st != 200 {
				t.Fatal(st, code)
			}
			if c.edit != nil {
				c.edit["id"] = m.ID
				w.person(token, "memory_update", c.edit)
			}
			before := w.memory(u, m.ID)
			if before.Version != 2 {
				t.Fatalf("버전 %d", before.Version)
			}
			rows := w.memoryRows(u)
			m.Version, m.Pinned = 2, true
			if c.push != nil {
				c.push(&m)
			}
			var out cloudapi.ImportOut
			if st, code := w.do("POST", cloudapi.PathImport, token, cloudapi.ImportIn{Memories: []memory.Memory{m}}, &out); st != 200 || out.Status[m.ID] != memory.ImportExists {
				t.Fatal(st, code, out.Status)
			}
			sameRows(t, "서버의 기억", rows, w.memoryRows(u))
		})
	}
}

// 답을 받지 못해 다시 보낸 것은 이미 다 들어가 있다. 그것까지 막으면 컴퓨터는 옮기기를 끝내지 못한다.
func TestImport_이미_다_있는_것은_찬_계정에서도_200이다(t *testing.T) {
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	from, to := fact("하나"), fact("둘")
	from.Pinned = true
	in := cloudapi.ImportIn{Memories: []memory.Memory{from, to}, Links: []cloudapi.ImportLink{{From: from.ID, To: to.ID, Kind: memory.LinkRelated, Origin: memory.LinkOriginUser}}}
	for _, limit := range []int64{plenty, 1} {
		w.limited(limit)
		if st, code := w.do("POST", cloudapi.PathImport, token, in, nil); st != 200 {
			t.Errorf("한도 %d: %d %s", limit, st, code)
		}
	}
	if !w.memory(u, from.ID).Pinned {
		t.Error("핵심이 아니다")
	}
}

// runsOutAfter has the disk run out after n writes.
func (w *web) runsOutAfter(n int) {
	w.server.spaces.free = func(string) (int64, error) {
		if n--; n < 0 {
			return 0, nil
		}
		return plenty, nil
	}
}

func TestRoomRoute_쓴_크기와_한도와_남은_것을_준다(t *testing.T) {
	w := newWeb(t)
	addUser(t, w.accounts, "관리자")
	token, u, d := w.deviceOf("하영")
	w.lower(u, d) // 읽기 연결도 볼 수 있다
	room := func() (out cloudapi.RoomOut) {
		t.Helper()
		if st, code := w.do("GET", cloudapi.PathRoom, token, nil, &out); st != 200 {
			t.Fatal(st, code)
		}
		return out
	}
	first := room()
	if first.Used <= 0 || first.Used != w.used(u) || first.Limit != defaultMaxBytes || first.Left != defaultMaxBytes-first.Used {
		t.Errorf("처음 %+v", first)
	}
	w.limited(first.Used - 1)
	if got := room(); got.Left != 0 || got.Limit != first.Used-1 {
		t.Errorf("넘친 계정 %+v", got)
	}
	w.server.spaces.limit = w.accounts.LimitOf
	if err := w.accounts.SetAdmin(u.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := room(); got.Limit != 0 || got.Left != 0 || got.Used != first.Used {
		t.Errorf("관리자 %+v", got)
	}
}

func TestSpaces_확인한_뒤_지워진_계정은_토큰이_틀린_것과_같다(t *testing.T) {
	w := newWeb(t)
	token, _, _ := w.deviceOf("하영")
	w.save(token, "하나", "주제")
	w.server.spaces.limit = func(string) (int64, error) { return 0, ErrNoUser }
	for name, err := range map[string]error{
		"쓰기": w.server.spaces.write(w.identity(token), func(*memory.Store) error { t.Error("열렸다"); return nil }),
		"크기": func() error { _, err := w.server.spaces.room(w.identity(token)); return err }(),
	} {
		if !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if st, _ := w.do("POST", cloudapi.PathCall, token, callBody(t, "memory_find", map[string]any{"query": "하나"}), nil); st != 401 {
		t.Errorf("찾기: %d", st)
	}
}

func TestUpkeep_사본을_뺀_빈자리가_1GB보다_클_때만_하루_사본을_만든다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	token, u, _ := w.deviceOf("민지")
	w.save(token, "하나", "주제")
	used := w.used(u)
	accounts := func() int { return backup.Count(w.server.accountCopies(), backup.PrefixAccounts) }
	w.disk(leastFree + used) // 만들고 나면 꼭 1GB가 남는다
	w.server.upkeep(t.Context(), 2)
	if got := w.copies(u); len(got) != 0 {
		t.Errorf("자리가 모자란데 만든 사본 %v", got)
	}
	if !strings.Contains(w.log.String(), "upkeep "+u.Space) || !strings.Contains(w.log.String(), "daily copy") || strings.Contains(w.log.String(), ErrDiskLow.Error()) {
		t.Errorf("건너뛴 것을 적지 않았다: %s", w.log)
	}
	if n := accounts(); n != 1 { // 계정 DB는 작아서 들어간다
		t.Errorf("계정 사본 %d", n)
	}
	if tidied := w.metaOf(u, memory.MetaTidyDay); tidied == "" {
		t.Error("사본을 건너뛰며 정리도 건너뛰었다")
	}
	w.disk(leastFree + used + 1)
	w.server.upkeep(t.Context(), 2)
	if got := w.copies(u); len(got) != 1 {
		t.Errorf("자리가 있을 때의 사본 %v", got)
	}
	// 오늘 것이 있으면 자리를 보지 않고, 적지도 않는다
	w.log.Reset()
	w.disk(0)
	w.server.upkeep(t.Context(), 2)
	if strings.Contains(w.log.String(), "daily copy") {
		t.Errorf("오늘 사본이 있는데 적었다: %s", w.log)
	}
	// 사람이 시킨 백업은 한다
	if done, err := w.server.Backup(); err != nil || slices.ContainsFunc(done, func(c Copied) bool { return c.Error != "" }) {
		t.Errorf("시킨 백업 %+v %v", done, err)
	}
}

// 옛 사본을 지우는 것은 자리를 비우는 길이다: 새 사본을 만들지 못할 때야말로 돌아야 한다.
func TestUpkeep_사본을_건너뛸_때도_정한_날수를_넘는_사본은_지운다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	token, u, _ := w.deviceOf("민지")
	w.save(token, "하나", "주제")
	spaceDir, accountDir := w.server.spaces.copies(u.Space), w.server.accountCopies()
	for i := range 5 {
		at := w.clock.t.AddDate(0, 0, -10-i)
		day := at.Format("20060102")
		for _, file := range []string{filepath.Join(spaceDir, "memory-"+day+".sqlite.gz"), filepath.Join(accountDir, "server-"+day+".sqlite")} {
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("사본"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(file, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	count := func() (int, int) {
		return backup.Count(spaceDir, backup.PrefixMemory), backup.Count(accountDir, backup.PrefixAccounts)
	}
	w.disk(leastFree)
	w.server.upkeep(t.Context(), 0) // 0은 사본을 만들지도 지우지도 않는다
	if space, accounts := count(); space != 5 || accounts != 5 {
		t.Fatalf("보관을 끈 뒤 %d, %d", space, accounts)
	}
	w.server.upkeep(t.Context(), 3)
	if space, accounts := count(); space != 3 || accounts != 3 {
		t.Errorf("남은 사본 %d, %d", space, accounts)
	}
}

func TestUpkeep_디스크가_모자라면_계정의_사본도_건너뛴다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	addUser(t, w.accounts, "민지") // 계정이 없으면 계정 사본을 만들려 하지 않는다
	w.disk(leastFree)
	w.server.upkeep(t.Context(), 2)
	if n := backup.Count(w.server.accountCopies(), backup.PrefixAccounts); n != 0 || !strings.Contains(w.log.String(), "upkeep accounts") {
		t.Errorf("계정 사본 %d, 기록 %s", n, w.log)
	}
}

func (w *web) metaOf(u User, key string) (v string) {
	w.t.Helper()
	w.store(u, func(st *memory.Store) error { v = st.Meta(key); return nil })
	return v
}

func TestDiskShort_1GB보다_적게_남으면_켤_때_크게_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.server.lang = i18n.KO
	w.disk(leastFree)
	if err := w.server.DiskShort(); err != nil {
		t.Errorf("꼭 1GB: %v", err)
	}
	w.server.WarnDisk()
	if w.log.Len() != 0 {
		t.Errorf("자리가 있는데 알렸다: %s", w.log)
	}
	w.disk(leastFree - 1)
	if err := w.server.DiskShort(); !errors.Is(err, ErrDiskLow) {
		t.Errorf("1GB보다 적을 때: %v", err)
	}
	w.server.WarnDisk()
	if !strings.Contains(w.log.String(), "경고") || !strings.Contains(w.log.String(), filepath.Clean(w.server.spaces.dir)) {
		t.Errorf("기록 %s", w.log)
	}
	w.log.Reset()
	w.server.spaces.free = func(string) (int64, error) { return 0, errors.New("읽지 못함") }
	w.server.lang = i18n.EN
	w.server.WarnDisk()
	if !errors.Is(w.server.DiskShort(), ErrNoMeasure) || !strings.Contains(w.log.String(), "읽지 못함") {
		t.Errorf("재지 못한 까닭이 기록에 없다: %s", w.log)
	}
	// 하루 사본을 건너뛴 까닭도 같은 언어로 쓰고, 저장 이야기를 하지 않는다
	for lang, want := range map[i18n.Lang]string{i18n.KO: "하루 사본", i18n.EN: "daily copy"} {
		w.server.lang = lang
		for _, free := range []func(string) (int64, error){func(string) (int64, error) { return leastFree, nil }, w.server.spaces.free} {
			was := w.server.spaces.free
			w.server.spaces.free = free
			if err := w.server.copyFits(1); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "저장하지 못") || strings.Contains(err.Error(), "could not be saved") {
				t.Errorf("%s: %v", lang, err)
			}
			w.server.spaces.free = was
		}
	}
	// 재는 법이 없는 운영체제에서는 막지 않는다
	w.server.spaces.free = func(string) (int64, error) { return 0, errors.ErrUnsupported }
	if err := w.server.DiskShort(); err != nil {
		t.Errorf("재는 법이 없는 곳: %v", err)
	}
}

// pile adds n records of tool calls to u's DB, as a server that kept them all left them.
func (w *web) pile(u User, n int) {
	w.t.Helper()
	if err := w.server.spaces.maintain(u.Space, func(st *memory.Store) error {
		_, err := st.DB().Exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM i WHERE n<?)
			INSERT INTO events(at,day,kind,host,session,data) SELECT n,'2026-10-01','tool.memory_find','h','s',? FROM i`, n, `{"query":"`+strings.Repeat("a", 1000)+`"}`)
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *web) records(u User) (n int) {
	w.t.Helper()
	w.server.Wait()
	db := openDB(w.t, w.spaceFile(u))
	defer db.Close()
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind LIKE 'tool.%' OR kind='host.fail'`).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// 늘 지켜야 할 것: 읽기 연결이 얼마나 오래 부르든 그 계정의 DB는 정해진 크기 위로 늘지 않고, 기억의 자리를 먹지 않는다.
func TestRoom_읽기_연결이_오래_불러도_기록은_최근_것만_남고_저장을_막지_않는다(t *testing.T) {
	const kept = 2000
	w := newWeb(t)
	token, u, _ := w.deviceOf("하영")
	reader, _, rd := w.deviceOf("하영")
	w.lower(u, rd)
	id, _ := w.save(token, "배포 규칙", "배포")
	w.pile(u, kept)
	find := func(n int) {
		t.Helper()
		for i := range n {
			tool, args := "memory_find", map[string]any{"query": strings.Repeat("a", 1000)}
			if i%2 == 1 {
				tool, args = "memory_get", map[string]any{"ids": []string{id}}
			}
			if got := w.refusal(reader, tool, args); got != "" {
				t.Fatal(got)
			}
		}
	}
	find(50)
	used := w.used(u)
	find(300)
	if n, now := w.records(u), w.used(u); n > kept || n < kept-10 || now > used+64<<10 {
		t.Errorf("기록 %d, 크기 %d → %d", n, used, now)
	}
	// 기록까지 셈하면 찬 계정: 저장은 기록이 비켜 되고, 읽기 연결은 그 뒤에도 막지 못한다
	w.limited(w.used(u) - 1<<20)
	for _, title := range []string{"첫째", "둘째"} {
		if got := w.refusal(token, "memory_save", note(title, "user")); got != "" {
			t.Errorf("%s: %s", title, got)
		}
		find(20)
	}
}

func TestUpkeep_앞의_서버에서_쌓인_기록을_다_지운다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	w.clock.t = time.Now()
	token, u, _ := w.deviceOf("민지")
	w.save(token, "하나", "주제")
	w.server.upkeep(t.Context(), 0) // 오늘의 정리는 끝났다
	w.pile(u, 12_000)
	used := w.used(u)
	w.server.upkeep(t.Context(), 0)
	if n := w.records(u); n > 2000 || n < 1990 || w.used(u) > used/2 {
		t.Errorf("남은 기록 %d, 크기 %d → %d", n, used, w.used(u))
	}
}
