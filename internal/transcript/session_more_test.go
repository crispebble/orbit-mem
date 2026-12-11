package transcript

import (
	"path/filepath"
	"testing"
	"time"
)

// 폴더 훑기는 A를 가리키는 이음만 자식으로 받는다: 같은 폴더의 다른 세션을 이은 파일, 서브에이전트 줄(isSidechain)의 이음은
// A의 대화가 아니다.
func TestCurrent_폴더의_다른_이음은_자식이_아니다(t *testing.T) {
	cases := map[string][]byte{
		"다른 세션을 이음":   derivedFrom("Z", "clear"),
		"사이드체인 줄의 이음": line(map[string]any{"type": "derived-from", "isSidechain": true, "sessions": []any{map[string]any{"id": "A", "via": "clear"}}}),
	}
	for name, head := range cases {
		t.Run(name, func(t *testing.T) {
			s, dir := testStore(t), t.TempDir()
			s.Now = time.Now
			a := filepath.Join(dir, "A.jsonl")
			writeLines(t, a, said("처음 세션", 1))
			readAs(t, s, "A", a)
			writeLines(t, filepath.Join(dir, "B.jsonl"), head, said("다른 대화의 말", 2))
			if cur, trail, err := current(t, s, "A"); err != nil || cur != "A" || trail != a {
				t.Fatalf("got %q %q %v", cur, trail, err)
			}
		})
	}
}
