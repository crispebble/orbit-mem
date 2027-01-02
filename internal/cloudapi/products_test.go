package cloudapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// 컴퓨터와 서버의 버전이 다를 수 있다: 같은 짝의 해시가 달라지면 주고받을 때마다 다시 보낸다.
func TestProductsTag_같은_짝이면_차례와_상관없이_늘_같은_값이다(t *testing.T) {
	pairs := []ProductPair{{"github.com/acme/web", "shop"}, {"/home/ha/app", "app"}, {"github.com/acme/api", "shop"}}
	given := slices.Clone(pairs)
	want := ProductsTag(pairs)
	if want != "6b4e110fb2e9aa62" {
		t.Errorf("해시가 달라졌다: %s", want)
	}
	if !slices.Equal(pairs, given) {
		t.Errorf("받은 목록의 차례를 바꾸었다: %v", pairs)
	}
	slices.Reverse(pairs)
	if got := ProductsTag(pairs); got != want {
		t.Errorf("차례만 다른데 %s, %s", got, want)
	}
	if ProductsTag(nil) == "" || ProductsTag(nil) != ProductsTag([]ProductPair{}) {
		t.Errorf("빈 목록: %q %q", ProductsTag(nil), ProductsTag([]ProductPair{}))
	}
}

func TestProductsTag_다른_짝이면_다른_값이다(t *testing.T) {
	seen := map[string][]ProductPair{}
	for _, pairs := range [][]ProductPair{
		nil,
		{{"github.com/acme/web", "shop"}},
		{{"github.com/acme/web", "shop2"}},
		{{"github.com/acme/webs", "hop"}}, // 이어 붙이면 둘째와 같다
		{{"github.com/acme/web", "shop"}, {"github.com/acme/api", "shop"}},
		{{"github.com/acme/web", "a"}, {"github.com/acme/api", "b"}},
		{{"github.com/acme/web", "b"}, {"github.com/acme/api", "a"}},
	} {
		tag := ProductsTag(pairs)
		if was, ok := seen[tag]; ok {
			t.Errorf("%v와 %v의 해시가 같다", was, pairs)
		}
		seen[tag] = pairs
	}
}

func TestValidPair(t *testing.T) {
	for _, key := range []string{"github.com/acme/web", "git.example.com:8022/acme/web", "host:repo", "/home/ha/app", "//server/share/app", "C:/src/app", "/home/하영/내 일"} {
		if !ValidPair(ProductPair{key, "shop"}) {
			t.Errorf("%q를 받지 않는다", key)
		}
	}
	for name, p := range map[string]ProductPair{
		"빈 키":            {"", "shop"},
		"저장소도 폴더도 아닌 키":  {"그냥 글", "shop"},
		"대문자가 든 원격 키":    {"github.com/Acme/web", "shop"},
		"주소 전체":          {"https://github.com/acme/web", "shop"},
		"다른 컴퓨터의 폴더":     {"@d-0000000000c1/home/ha/app", "shop"}, // 남의 폴더에 짝을 붙이는 길
		"컴퓨터 표시로 시작하는 키": {"@github.com/acme/web", "shop"},
		"역슬래시 공유 폴더":     {`\\server\share\app`, "shop"}, // Windows만 폴더로 본다
		"깨진 글자":          {"/home/ha/\xff", "shop"},      // JSON을 지나면 다른 글이 된다
		"빈 제품":           {"github.com/acme/web", ""},
		"제품 이름이 아닌 글":    {"github.com/acme/web", "Shop"},
		"모르는 제품":         {"github.com/acme/web", "?"},
		"긴 제품 이름":        {"github.com/acme/web", strings.Repeat("a", 65)},
	} {
		if ValidPair(p) {
			t.Errorf("%s을(를) 받는다: %q", name, p)
		}
	}
}

func TestChangesOut_짝이_없다는_것과_알려_주지_않는_것이_다르다(t *testing.T) {
	none := ProductsTag(nil)
	for _, c := range []struct {
		out  ChangesOut
		want bool
	}{{ChangesOut{}, false}, {ChangesOut{Products: &none}, true}} {
		b, err := json.Marshal(c.out)
		if err != nil {
			t.Fatal(err)
		}
		var back ChangesOut
		if err := json.Unmarshal(b, &back); err != nil || (back.Products != nil) != c.want || c.want && *back.Products != none {
			t.Errorf("%s: %v %v", b, back.Products, err)
		}
	}
}
