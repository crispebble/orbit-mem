package memory

import (
	"slices"
	"strings"
	"testing"
)

// 용어 사전(synonyms-ko-en.txt)과 넓히기의 시험.

func TestSynonyms_모든_줄이_두_단어_이상이고_Normalize해도_그대로다(t *testing.T) {
	groups := 0
	for i, line := range strings.Split(strings.TrimSuffix(synonymText, "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		groups++
		words := strings.Split(line, ",")
		if len(words) < 2 {
			t.Errorf("%d번째 줄이 한 단어다: %q", i+1, line)
		}
		for _, w := range words {
			if w == "" || w != Normalize(w) || !slices.Equal(splitWordMarks(w), []string{w}) || strings.ContainsAny(w, " \t") {
				t.Errorf("%d번째 줄의 %q은 찾을 수 있는 한 단어가 아니다", i+1, w)
			}
		}
	}
	if groups != 235 {
		t.Errorf("묶음 %d개, want 235", groups)
	}
}

func TestSynonymQuery_같은_묶음의_다른_말을_단어마다_사전_순으로_잇는다(t *testing.T) {
	dict := parseSynonyms("# 설명, 줄\n\n배포,릴리스,deploy\n서버,server,host\n릴리스,release\n")
	for _, c := range []struct {
		words []string
		want  string
	}{
		{[]string{"배포"}, "deploy 릴리스"},
		{[]string{"서버", "배포"}, "host server deploy 릴리스"},
		{[]string{"릴리스"}, "deploy release 배포"},                 // 두 묶음에 든 말
		{[]string{"배포", "릴리스"}, "deploy release"},              // 표현에 이미 있는 말은 빼고
		{[]string{"배포", "deploy", "배포", "릴리스", "release"}, ""}, // 모두 이미 있으면 넓힐 말이 없다
		{[]string{"없는말", "설명"}, ""},
		{nil, ""},
	} {
		if got := dict.query(c.words); got != c.want {
			t.Errorf("%q: got %q, want %q", c.words, got, c.want)
		}
	}
}

func TestSynonymQuery_60개를_넘지_않고_늘_같은_결과다(t *testing.T) {
	var all []string
	for _, line := range strings.Split(synonymText, "\n") {
		if !strings.HasPrefix(line, "#") {
			all = append(all, strings.Split(line, ",")[0])
		}
	}
	first := synonymQuery(all)
	if n := len(strings.Fields(first)); n != maxSynonyms || maxSynonyms != 60 {
		t.Fatalf("넓힌 단어 %d개", n)
	}
	for range 20 {
		if got := parseSynonyms(synonymText).query(all); got != first {
			t.Fatalf("같은 입력의 결과가 다르다:\n%s\n%s", got, first)
		}
	}
}
