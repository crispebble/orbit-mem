package memory

import (
	"strings"
	"testing"
)

// 합친 글은 지금 글의 값을 모두 지니고, 새 값은 밀린 글이 새로 쓴 것만 지닌다. says는 오류가 말해야 하는 값이다.
func TestMergeKeeps_빠진_값과_새_값을_가린다(t *testing.T) {
	const page, uuid = "https://mem.example.com/w/1", "0b8f3c1e-5a57-4c1d-9b1e-2f6a7c8d9e0f"
	for name, c := range map[string]struct {
		base, now, lost, merged string
		says                    []string
	}{
		// 통과
		"밀린 글의 새 값을 더한다":        {"포트는 8080이다", "포트는 9090이다", "포트는 8080이다. 시간 제한은 30초다", "포트는 9090이다. 시간 제한은 30초다", nil},
		"공통 글이 없으면 밀린 글이 모두 후보": {"", "포트는 9090이다", "서버는 3대다", "포트는 9090이고 서버는 3대다", nil},
		"쉼표만 다르다":               {"", "한도는 10,000건이다", "한 번에 2000건이다", "한도는 10000건이고 한 번에 2,000건이다", nil},
		"단위가 붙은 수의 쉼표만 다르다":     {"", "제한은 10,000ms다", "", "제한은 10000ms다", nil},
		"날짜의 표기만 다르다":           {"", "마감은 12월 31일이다", "시작은 2026-12-01이다", "마감은 12-31이고 시작은 2026년 12월 1일이다", nil},
		"해가 한쪽에만 있다":            {"", "마감은 2026-12-31이다", "", "마감은 12월 31일이다", nil},
		"앞의 0만 다르다":             {"", "마감은 2026-1-5다", "", "마감은 1월 5일, 곧 01-05다", nil},
		"주소 끝의 빗금만 다르다":         {"", "주소는 " + page + "/다", "", "주소는 " + page + "이다", nil},
		"주소 뒤의 조사와 마침표":         {"", "주소: " + page + ".", "", "(" + page + ")를 본다", nil},
		"역따옴표 안의 글":             {"", "`make test`로 돌린다", "먼저 `make build`를 돌린다", "`make build` 뒤에 `make test`로 돌린다", nil},
		"역따옴표가 수를 감싸도 같은 값이다":   {"", "포트는 `9090`이다", "", "포트는 9090이다", nil},
		"경로 뒤의 조사와 마침표":         {"", "~/work/a.md를 본다", "docs/b.md에도 있다", "~/work/a.md, docs/b.md.", nil},
		"보통 낱말은 값이 아니다":         {"", "The server is up", "", "서버가 떠 있다. Fine", nil},
		"밀린 글에서 더할 것이 없다":       {"", "포트는 9090이다", "포트는 9090이다", "포트는 9090이다", nil},

		// 거절
		"지금 글의 수가 빠졌다":           {"", "포트는 9090, 시간 제한은 30초다", "", "포트는 9090이다", []string{"30"}},
		"지금 글이 뺀 옛 값을 되살린다":      {"서버 포트는 8080이다", "포트는 9090이다", "서버의 포트는 8080이다", "포트는 9090이다. 옛 포트는 8080이다", []string{"8080"}},
		"어디에도 없던 수가 생겼다":         {"", "포트는 9090이다", "서버는 3대다", "포트는 9090이고 서버는 4대다", []string{"4"}},
		"지금 글의 주소가 빠졌다":          {"", "주소는 " + page + "/a다", "", "주소는 " + page + "/b다", []string{page + "/a", page + "/b"}},
		"역따옴표 안의 글이 바뀌었다":        {"", "`make test`로 돌린다", "", "`make tests`로 돌린다", []string{"make test", "make tests"}},
		"경로가 바뀌었다":               {"", "internal/memory/late.go에 있다", "", "internal/memory/late_write.go에 있다", []string{"internal/memory/late.go"}},
		"id가 바뀌었다":               {"", "m-0a1b2c3d4e5f를 따른다", "", "m-0a1b2c3d4e50을 따른다", []string{"m-0a1b2c3d4e5f"}},
		"글자만 있는 id":              {"", "m-abcdefabcdef를 따른다", "", "그 기억을 따른다", []string{"m-abcdefabcdef"}},
		"UUID가 빠졌다":              {"", "계정은 " + uuid + "다", "", "계정은 그대로다", []string{uuid}},
		"역따옴표 안에서 값 옆의 글이 바뀌었다":  {"", "`since 12-31`로 부른다", "", "`until 12-31`로 부른다", []string{"since 12-31", "until 12-31"}},
		"코드 낱말이 바뀌었다":            {"", "LearnReport와 max_items와 v2를 쓴다", "", "LearnApply와 maxItems와 v3을 쓴다", []string{"LearnReport", "max_items", "v2", "LearnApply", "maxItems", "v3"}},
		"다른 날이다":                 {"", "마감은 12월 31일이다", "", "마감은 12월 30일이다", []string{"12-31", "12-30"}},
		"해가 다르다":                 {"", "마감은 2026-12-31이다", "", "마감은 2027-12-31이다", []string{"2026-12-31", "2027-12-31"}},
		"버전 번호가 바뀌었다":            {"", "0.30.0에 들어간다", "", "0.30.1에 들어간다", []string{"0.30.0", "0.30.1"}},
		"부호가 바뀌었다":               {"", "모르면 -1이다", "", "모르면 1이다", []string{"-1"}},
		"쉼표가 달라도 공통 글의 값은 못 넣는다": {"한도는 10,000이다", "한도가 없다", "한도는 10000이다", "한도는 10000이다", []string{"10000"}},
		"해가 없어도 공통 글의 날은 못 넣는다":  {"마감은 12-31이다", "마감이 없다", "마감은 2026-12-31이다", "마감은 2026-12-31이다", []string{"2026-12-31"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := MergeKeeps(c.base, c.now, c.lost, c.merged)
			if (err != nil) != (len(c.says) > 0) {
				t.Fatalf("오류 %v, 바랐던 값 %q", err, c.says)
			}
			for _, v := range c.says {
				if !strings.Contains(err.Error(), v) {
					t.Errorf("오류 %q에 %q가 없다", err, v)
				}
			}
		})
	}
}

// 에이전트가 고쳐 다시 보내려면 빠진 것과 넣을 수 없는 것이 따로 보여야 한다.
func TestMergeKeeps_오류는_빠진_값과_넣을_수_없는_값을_나누어_말한다(t *testing.T) {
	err := MergeKeeps("", "포트는 9090이다", "", "포트는 7070이다")
	missing, added, ok := strings.Cut(err.Error(), "7070")
	if !ok || !strings.Contains(missing, "9090") || strings.Contains(added, "9090") {
		t.Fatalf("%v", err)
	}
}
