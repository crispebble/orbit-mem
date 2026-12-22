package memory

import (
	"strings"
	"testing"
)

// T1 검토에서 넘어온 것(계획 T5): 「AI 추론」 표시 태그는 사람이 보는 출처 표시이지 낱말 신호가 아니다. 찾기 점수(haystack)와
// 맞은 낱말 비율(matchText)도 그 태그를 낱말로 읽지 않는다. 태그로 거르는 일은 그대로 된다.
func TestInferredTag_점수와_맞은_낱말_비율에_들지_않는다(t *testing.T) {
	m := Memory{Title: "배포 순서", Body: "백업 다음 이전", Topic: "배포 순서", Tags: []string{"배포", InferredTag}}
	if strings.Contains(matchText(m), Normalize(InferredTag)) {
		t.Fatalf("matchText가 표시 태그를 낱말로 읽는다: %q", matchText(m))
	}
	if _, all := haystack(m.Doc()); strings.Contains(all, Normalize(InferredTag)) {
		t.Fatalf("haystack이 표시 태그를 낱말로 읽는다: %q", all)
	}
	if cover, matched := Coverage(m, []string{"추론"}); cover != 0 || len(matched) != 0 {
		t.Fatalf("표시 태그의 낱말로 맞았다: %v %v", cover, matched)
	}
	if got := Relevance(m.Doc(), "추론"); got.Score != 0 {
		t.Fatalf("표시 태그의 낱말로 점수가 났다: %+v", got)
	}
	// 그 밖의 태그는 그대로 낱말이다.
	if cover, _ := Coverage(m, []string{"배포"}); cover != 1 {
		t.Fatalf("일반 태그가 맞지 않는다: %v", cover)
	}
}
