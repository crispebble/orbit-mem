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
	for _, c := range []struct{ phrase, want string }{
		{"배포", "deploy 릴리스"},
		{"서버를 배포", "host server deploy 릴리스"},
		{"릴리스", "deploy release 배포"},     // 두 묶음에 든 말
		{"배포 릴리스", "deploy release"},     // 표현에 이미 있는 말은 빼고
		{"배포를 릴리스로", "deploy release"},   // 조사를 떼면 이미 있는 말도 뺀다
		{"배포 deploy 배포 릴리스 release", ""}, // 모두 이미 있으면 넓힐 말이 없다
		{"없는말 설명", ""},
		{"", ""},
	} {
		if got := dict.query(c.phrase); got != c.want {
			t.Errorf("%q: got %q, want %q", c.phrase, got, c.want)
		}
	}
}

// 쓴 그대로의 단어가 먼저다: 조사처럼 끝나는 명사(페이지, 인증서)는 떼면 다른 말이 된다.
func TestSynonymQuery_사전의_모든_단어가_그_단어로_물으면_묶음의_다른_말로_넓혀진다(t *testing.T) {
	for line := range strings.Lines(synonymText) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		group := strings.Split(strings.TrimSpace(line), ",")
		for _, w := range group {
			got := strings.Fields(synonymQuery(w))
			for _, other := range group {
				if other != w && !slices.Contains(got, other) {
					t.Errorf("%q: 같은 묶음의 %q이 없다: %q", w, other, got)
				}
			}
			if len(got) == 0 {
				t.Errorf("%q: 넓혀지지 않는다", w)
			}
		}
	}
}

func TestSynonymQuery_쓴_그대로의_단어가_없을_때만_뗀_꼴로_찾는다(t *testing.T) {
	for _, c := range []struct {
		phrase    string
		has, lack string
	}{
		{"이미지를", "image", ""},
		{"이미지", "image", ""},
		{"인증서", "certificate", "login"},
		{"인증서를", "certificate", "login"},
		{"인증을", "login", "certificate"},
	} {
		got := strings.Fields(synonymQuery(c.phrase))
		if !slices.Contains(got, c.has) || c.lack != "" && slices.Contains(got, c.lack) {
			t.Errorf("%q: got %q, want %q and not %q", c.phrase, got, c.has, c.lack)
		}
	}
	if got := synonymQuery("이미"); got != "" {
		t.Errorf("부사 「이미」가 넓혀졌다: %q", got)
	}
}

func TestSynonymQuery_60개를_넘지_않고_늘_같은_결과다(t *testing.T) {
	var all []string
	for _, line := range strings.Split(synonymText, "\n") {
		if !strings.HasPrefix(line, "#") {
			all = append(all, strings.Split(line, ",")[0])
		}
	}
	phrase := strings.Join(all, " ")
	first := synonymQuery(phrase)
	if n := len(strings.Fields(first)); n != maxSynonyms || maxSynonyms != 60 {
		t.Fatalf("넓힌 단어 %d개", n)
	}
	for range 20 {
		if got := parseSynonyms(synonymText).query(phrase); got != first {
			t.Fatalf("같은 입력의 결과가 다르다:\n%s\n%s", got, first)
		}
	}
}
