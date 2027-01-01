package mcpserver

import (
	"slices"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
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

// 저장이 말하지 않은 주제로 다른 기억을 대체했으면, 그 주제와 대체한 기억, 바로잡는 길을 답이 말한다.
func TestMemorySave_말하지_않은_주제로_대체하면_경고가_말한다(t *testing.T) {
	for lang, want := range map[i18n.Lang][]string{
		i18n.KO: {"전부터 주제 「포트」", "「옛 포트」"},
		i18n.EN: {`already had the topic "포트"`, `"옛 포트"`},
	} {
		for _, topic := range []string{"", "서버", "포트"} {
			was := i18n.Current()
			i18n.Set(lang)
			cs, _ := connect(t)
			save := func(title, topic string, source map[string]any) SaveOut {
				var out SaveOut
				if res := call(t, cs, "memory_save", map[string]any{"kind": "fact", "title": title, "body": title + "의 값", "topic": topic, "source": source}, &out); res.IsError {
					t.Fatalf("save: %s", text(res))
				}
				return out
			}
			save("웹의 포트", "포트", map[string]any{"kind": "file", "ref": "https://example.com", "trust": "untrusted"})
			old := save("옛 포트", "포트", map[string]any{"kind": "work", "ref": "작업"})
			out := save("웹의 포트", topic, map[string]any{"kind": "work", "ref": "작업"})
			i18n.Set(was)
			if len(out.Superseded) != 1 || out.Superseded[0] != old.Memory.ID {
				t.Fatalf("대체한 것 %v", out.Superseded)
			}
			said := slices.ContainsFunc(out.Warnings, func(w string) bool {
				return !slices.ContainsFunc(append(want, old.Memory.ID, "memory_update", "memory_revert"), func(part string) bool { return !strings.Contains(w, part) })
			})
			if said != (topic != "포트") {
				t.Errorf("%v 주제=%q: 경고 %q", lang, topic, out.Warnings)
			}
		}
	}
}
