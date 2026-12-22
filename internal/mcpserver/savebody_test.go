package mcpserver

import (
	"strings"
	"testing"
)

// 같은 제목 경로가 버리는 다른 칸도 응답이 알린다(성공으로 답하고 반영하지 않는 길을 남기지 않는다).
func TestMemorySave_같은_제목_다른_태그와_주제는_memory_update_안내가_나온다(t *testing.T) {
	cs, _ := connect(t)
	save := func(args map[string]any) MemoryOut {
		var out MemoryOut
		args["kind"], args["title"], args["source"] = "fact", "배포 창은 화요일", map[string]any{"kind": "session", "ref": "s"}
		if res := call(t, cs, "memory_save", args, &out); res.IsError {
			t.Fatalf("save: %s", text(res))
		}
		return out
	}
	save(map[string]any{"body": "화요일", "tags": []string{"배포"}, "topic": "배포 창"})
	out := save(map[string]any{"body": "화요일", "tags": []string{"다른"}, "topic": "다른 주제"})
	found := false
	for _, w := range out.Warnings {
		if strings.Contains(w, "tags") && strings.Contains(w, "topic") && strings.Contains(w, "memory_update") {
			found = true
		}
	}
	if !found {
		t.Errorf("바뀌지 않은 칸 안내가 없습니다: %v", out.Warnings)
	}
}

// S-1: 같은 제목에 다른 본문을 다시 저장하면 본문이 바뀌지 않았다는 안내가 나온다.
func TestMemorySave_같은_제목_다른_본문은_새_판이_된다(t *testing.T) {
	cs, _ := connect(t)
	save := func(body, ref string) MemoryOut {
		var out MemoryOut
		res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": "배포 창은 화요일", "body": body,
			"source": map[string]any{"kind": "session", "ref": ref}}, &out)
		if res.IsError {
			t.Fatalf("save: %s", text(res))
		}
		return out
	}
	// AC-3: 같은 제목의 다른 본문은 같은 기억의 새 판이 되고, 같은 본문은 판을 올리지 않는다. 출처는 어느 쪽이든 더해진다.
	first := save("화요일 오전", "s-1")
	second := save("화요일 오후로 바뀜", "s-2")
	if second.Memory.ID != first.Memory.ID || second.Memory.Body != "화요일 오후로 바뀜" || second.Memory.Version != first.Memory.Version+1 || len(second.Memory.Sources) != 2 {
		t.Fatalf("다른 본문이 새 판이 아닙니다: %+v", second.Memory)
	}
	same := save(" 화요일 오후로  바뀜\n", "s-3")
	if same.Memory.Version != second.Memory.Version || same.Memory.Body != second.Memory.Body || len(same.Memory.Sources) != 3 {
		t.Fatalf("같은 본문이 판을 올렸습니다: %+v", same.Memory)
	}
	for _, w := range append(second.Warnings, same.Warnings...) {
		if strings.Contains(w, "memory_update") && strings.Contains(w, "본문") {
			t.Errorf("본문 안내가 남았습니다: %v", w)
		}
	}
}
