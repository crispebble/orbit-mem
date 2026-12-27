package mcpserver

// 확인 전까지 자동으로 넣지 않는 기억도 memory_find·memory_get에는 그대로 「재검토 후보」로 나온다.

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMemoryFindGet_자동으로_넣지_않는_기억도_그대로_찾는다(t *testing.T) {
	cs, s := connect(t)
	var saved MemoryOut
	res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "점검 창은 금요일 오후다", "reviewAfterDays": 8,
		"source": map[string]any{"kind": "quote", "excerpt": "점검 창은 금요일 오후다"}}, &saved)
	if res.IsError {
		t.Fatal(text(res))
	}
	advance(s, 9*24*time.Hour)
	var found FindOut
	call(t, cs, "memory_find", map[string]any{"scope": "all"}, &found)
	if len(found.Items) != 1 || found.Items[0].ID != saved.Memory.ID || found.Items[0].Note != "재검토 후보" {
		t.Fatalf("find: %+v", found)
	}
	var got GetOut
	call(t, cs, "memory_get", map[string]any{"ids": []string{saved.Memory.ID}}, &got)
	if len(got.Items) != 1 || got.Items[0].Review != "재검토 후보" || got.Items[0].Notice != "" {
		t.Fatalf("get: %+v", got)
	}
}

// memory_save·memory_update를 부르는 AI는 90일보다 짧은 주기의 결과를 도구 설명에서 읽는다.
func TestToolsList_재검토_주기_설명은_짧은_주기의_결과를_말한다(t *testing.T) {
	cs, _ := connect(t)
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range res.Tools {
		if tool.Name != "memory_save" && tool.Name != "memory_update" {
			continue
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("schema %T", tool.InputSchema)
		}
		field, _ := schema["properties"].(map[string]any)["reviewAfterDays"].(map[string]any)
		d, _ := field["description"].(string)
		if !strings.Contains(d, "90일 미만") || !strings.Contains(d, "넣지 않") {
			t.Fatalf("%s의 reviewAfterDays 설명: %q", tool.Name, d)
		}
		seen++
	}
	if seen != 2 {
		t.Fatalf("memory_save·memory_update의 설명 %d개", seen)
	}
}

// shortWarning says whether warns tell that the memory stays out after days days until confirmed.
func shortWarning(warns []string, days int) bool {
	return slices.ContainsFunc(warns, func(w string) bool {
		return strings.Contains(w, fmt.Sprintf("%d일 뒤", days)) && strings.Contains(w, "확인")
	})
}

func TestMemorySave_90일보다_짧은_주기는_언제부터_넣지_않는지_알린다(t *testing.T) {
	cs, _ := connect(t)
	for _, c := range []struct {
		title string
		args  map[string]any
		days  int
		want  bool
	}{
		{"점검 창은 금요일이다", map[string]any{"reviewAfterDays": 89}, 89, true},
		{"점검 창은 월요일이다", map[string]any{"reviewAfterDays": 90}, 90, false},
		{"점검 창은 화요일이다", map[string]any{}, 90, false},
		{"이번 주만 점검한다", map[string]any{"reviewAfterDays": 2, "retention": "volatile"}, 2, false},
	} {
		args := map[string]any{"kind": "fact", "title": c.title, "source": map[string]any{"kind": "quote", "excerpt": c.title}}
		maps.Copy(args, c.args)
		var out SaveOut
		if res := call(t, cs, "memory_save", args, &out); res.IsError {
			t.Fatal(text(res))
		}
		if got := shortWarning(out.Warnings, c.days); got != c.want {
			t.Errorf("%s: 경고 %v", c.title, out.Warnings)
		}
	}
}

func TestMemoryUpdate_재검토_주기를_바꾼다(t *testing.T) {
	cs, s := connect(t)
	var saved SaveOut
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "배포 창은 화요일이다", "source": map[string]any{"kind": "session", "ref": "test:s-1"}}, &saved)
	id := saved.Memory.ID
	const day = int64(24 * time.Hour / time.Millisecond)
	update := func(args map[string]any) (MemoryOut, string) {
		t.Helper()
		args["id"] = id
		var out MemoryOut
		res := call(t, cs, "memory_update", args, &out)
		if res.IsError {
			return out, text(res)
		}
		return out, ""
	}
	want := func(when string, days int, at int64) {
		t.Helper()
		m, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if m.ReviewDays != days || m.ReviewAt != at {
			t.Errorf("%s: 주기 %d 재검토일 %d, want %d %d", when, m.ReviewDays, m.ReviewAt, days, at)
		}
	}
	now := func(days int) int64 { return s.Now().UnixMilli() + int64(days)*day }
	first, _ := s.Get(id)

	advance(s, 24*time.Hour)
	edited, failed := update(map[string]any{"reviewAfterDays": 30})
	if failed != "" {
		t.Fatal(failed)
	}
	want("edit", 30, now(30))

	// 되돌리면 앞 주기와 날이 돌아온다.
	if res := call(t, cs, "memory_revert", map[string]any{"change": edited.ChangeID}, nil); res.IsError {
		t.Fatal(text(res))
	}
	want("되돌리기", first.ReviewDays, first.ReviewAt)

	out, failed := update(map[string]any{"action": "reviewed", "reviewAfterDays": 1000})
	if failed != "" {
		t.Fatal(failed)
	}
	want("사용자 말이 아닌 긴 주기", 365, now(365))
	if !slices.ContainsFunc(out.Warnings, func(w string) bool { return strings.Contains(w, "1000") && strings.Contains(w, "365") }) {
		t.Errorf("줄였다는 경고가 없습니다: %v", out.Warnings)
	}
	if _, failed = update(map[string]any{"action": "reviewed", "reviewAfterDays": 30}); failed != "" {
		t.Fatal(failed)
	}
	want("reviewed", 30, now(30))

	// 확인 전까지 넣지 않는 동안: 주기만 바꿔서는 돌아오지 않고, 90일 이상은 확인과 함께만 된다.
	at := now(30)
	advance(s, 31*24*time.Hour)
	if _, failed = update(map[string]any{"reviewAfterDays": 45}); failed != "" {
		t.Fatal(failed)
	}
	want("빠진 기억의 짧은 주기", 45, at)
	if _, failed = update(map[string]any{"reviewAfterDays": 90}); !strings.Contains(failed, "reviewed") {
		t.Errorf("확인 없이 90일 이상으로 바꿨습니다: %q", failed)
	}
	want("거절", 45, at)

	for _, bad := range []map[string]any{
		{"reviewAfterDays": -1},
		{"action": "reviewed", "reviewAfterDays": -1},
		{"action": "pin", "reviewAfterDays": 30},
		{"action": "remove", "reviewAfterDays": 30},
	} {
		if _, failed = update(bad); failed == "" {
			t.Errorf("%v: 거절해야 합니다", bad)
		}
	}
	want("거절 뒤", 45, at)
}

// 주기만 바꿔서는 빠진 기억이 돌아오지 않는다는 것과, 짧은 주기의 결과를 응답이 말한다.
func TestMemoryUpdate_빠진_채인_결과와_짧은_주기를_알린다(t *testing.T) {
	cs, s := connect(t)
	var saved SaveOut
	call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "배포 창은 화요일이다", "reviewAfterDays": 30,
		"source": map[string]any{"kind": "quote", "excerpt": "배포 창은 화요일이다"}}, &saved)
	update := func(args map[string]any) []string {
		t.Helper()
		args["id"] = saved.Memory.ID
		var out MemoryOut
		if res := call(t, cs, "memory_update", args, &out); res.IsError {
			t.Fatal(text(res))
		}
		return out.Warnings
	}
	stays := func(warns []string) bool {
		return slices.ContainsFunc(warns, func(w string) bool {
			return strings.Contains(w, "action=reviewed") && strings.Contains(w, "아직")
		})
	}
	// 넣고 있는 기억: 짧은 주기를 정하면 저장과 같은 경고.
	for _, args := range []map[string]any{{"reviewAfterDays": 45}, {"action": "reviewed", "reviewAfterDays": 20}} {
		days := args["reviewAfterDays"].(int)
		if warns := update(args); !shortWarning(warns, days) || stays(warns) {
			t.Errorf("%d일: %v", days, warns)
		}
	}
	if warns := update(map[string]any{"action": "reviewed", "reviewAfterDays": 90}); len(warns) != 0 {
		t.Errorf("90일: %v", warns)
	}
	update(map[string]any{"action": "reviewed", "reviewAfterDays": 30})
	advance(s, 31*24*time.Hour)
	if warns := update(map[string]any{"reviewAfterDays": 45}); !stays(warns) {
		t.Errorf("빠진 채인데 말이 없습니다: %v", warns)
	}
	if warns := update(map[string]any{"action": "reviewed"}); stays(warns) {
		t.Errorf("확인했는데: %v", warns)
	}
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "memory_update" {
			continue
		}
		field, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any)["reviewAfterDays"].(map[string]any)
		if d, _ := field["description"].(string); !strings.Contains(d, "reviewed로 확인") {
			t.Errorf("설명: %q", d)
		}
	}
}
