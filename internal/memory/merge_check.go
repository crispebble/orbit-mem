package memory

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 합친 글의 기계 확인. 합치기는 밀린 글이 새로 쓴 것을 지금 글에 더하는 일이라, 지금 글의 값이 빠지거나 밀린 글의 새 값이 아닌
// 것이 들어오면 잘못 합친 것이다. 밀린 글이 더 나중에 쓴 것이면 그 글이 새로 쓴 값이
// 지금 글의 값을 이긴다(MergeFollows). 뜻은 보지 못한다: 「쓴다」가 「쓰지 않는다」로 바뀌거나 두 값의 자리가 뒤바뀐 것, 같은 수를 다른
// 뜻으로 쓴 것은 지나간다. 그것은 이력과 되돌리기에 기댄다.

// MergeKeeps checks a text that merges a losing text into the current one by the values in them, and gives nil or an error
// that names the values at fault. Every value of now must be in merged, and a value merged has beside those must be one that
// lost brought: in lost and not in base, the last text both had ("" when there was none). So what now took out of base does
// not come back, though lost still has it.
//
// The values are numbers, dates, web addresses, file paths, ids (a letter, a hyphen and hex digits, or a UUID) and code words
// (what stands in backticks, each line of a fenced block, and English words with a digit, an underscore, a dot or a capital inside). Thousands commas, the
// notation of a date, a year only one side gives, a slash at the end of an address and the numbers of a list make no difference.
// The meaning of the texts is not looked at.
func MergeKeeps(base, now, lost, merged string) error {
	was, have, other, got := valuesIn(base), valuesIn(now), valuesIn(lost), valuesIn(merged)
	return mergeFault(have.without(got.has), nil, mergeAdded(was, have, other, got))
}

// MergeFollows is MergeKeeps for a losing text, later, that was written later than the current one, now. What later brought is what
// holds: each value in later and not in base must be in merged. What it only kept of base is no word against now, so a value now
// took out of base does not come back, as in MergeKeeps.
//
// A value of now may be gone, as later may speak against it, but for two kinds: one all three texts have, and, when each side only
// put new values in the place of others and later still has those now replaced, the new ones of now. Without a base ("") every value
// of later must be there.
func MergeFollows(base, now, later, merged string) error {
	was, have, other, got := valuesIn(base), valuesIn(now), valuesIn(later), valuesIn(merged)
	brought := other.without(was.has)
	took, put := was.without(have.has), have.without(was.has)
	// 저마다 다른 값을 바꾸기만 했으면(더한 것이 없으면) 지금 글의 새 값은 나중 글과 부딪치지 않는다. 더한 것이 있으면 가릴 수 없다.
	apart := len(put) <= len(took) && len(took.without(other.has)) == 0 && len(brought) <= len(was.without(other.has))
	kept := have.without(func(v textValue) bool {
		return got.has(v) || brought.has(v) || !(was.has(v) && other.has(v) || apart && put.has(v))
	})
	return mergeFault(kept, brought.without(got.has), mergeAdded(was, have, other, got))
}

// mergeAdded are the values of got, a merged text, that are neither in now nor brought by lost: in it and not in base.
func mergeAdded(base, now, lost, got textValues) textValues {
	return got.without(func(v textValue) bool { return now.has(v) || lost.has(v) && !base.has(v) })
}

// mergeFault is the error that names the values at fault, nil when there are none: those of the current text that are missing, those
// that a later losing text brought and are missing, and those that cannot be in.
func mergeFault(missing, later, added textValues) error {
	var says []string
	if len(missing) > 0 {
		says = append(says, i18n.T("learn.merge.missing", missing.String()))
	}
	if len(later) > 0 {
		says = append(says, i18n.T("learn.merge.missing_later", later.String()))
	}
	if len(added) > 0 {
		says = append(says, i18n.T("learn.merge.added", added.String()))
	}
	if len(says) == 0 {
		return nil
	}
	return errors.New(strings.Join(says, " "))
}

// textValue is one value of a text: a day (month is not 0; year is 0 when the text gives none), or any other as text.
type textValue struct {
	text             string
	year, month, day int
}

func (v textValue) same(w textValue) bool {
	if v.month == 0 || w.month == 0 {
		return v == w
	}
	return v.month == w.month && v.day == w.day && (v.year == w.year || v.year == 0 || w.year == 0)
}

func (v textValue) String() string {
	switch {
	case v.month == 0:
		return v.text
	case v.year == 0:
		return fmt.Sprintf("%02d-%02d", v.month, v.day)
	}
	return fmt.Sprintf("%d-%02d-%02d", v.year, v.month, v.day)
}

type textValues []textValue

func (vs textValues) has(v textValue) bool { return slices.ContainsFunc(vs, v.same) }

// without are the values of vs that known does not say it knows, each once.
func (vs textValues) without(known func(textValue) bool) (out textValues) {
	for _, v := range vs {
		if !known(v) && !out.has(v) {
			out = append(out, v)
		}
	}
	return out
}

func (vs textValues) String() string {
	names := make([]string, len(vs))
	for i, v := range vs {
		names[i] = v.String()
	}
	return strings.Join(names, ", ")
}

// 값의 꼴은 ASCII로만 본다: 뒤에 붙은 조사가 주소에 딸려 들어가지 않는다. 경로만 한글을 받고, 끝에 붙은 한글은 뗀다(pathIn).
var (
	valueThousands = regexp.MustCompile(`\d{1,3}(?:,\d{3})+`)
	valueBackticks = regexp.MustCompile("`([^`\n]+)`")
	valueURL       = regexp.MustCompile("https?://[!-~]+")
	valueID        = regexp.MustCompile(`\b(?:[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|[a-z]-[0-9a-f]{6,})\b`)
	valuePath      = regexp.MustCompile(`(?:[~\w.@%+-]+|[\p{Hangul}\w.@%+-]+)?(?:/[\p{Hangul}~\w.@%+-]+)+`)
	valueKoreanDay = regexp.MustCompile(`(?:(\d{4})년\s*)?(\d{1,2})월\s*(\d{1,2})일`)
	valueDay       = regexp.MustCompile(`(?:(\d{4})-)?(\d{1,2})-(\d{1,2})`)
	valueWord      = regexp.MustCompile(`\w[\w.]*`)
	listNumber     = regexp.MustCompile(`(?m)^[ \t]*\d{1,2}[.)][ \t]+`)
)

// valuesIn are the values of text.
func valuesIn(text string) textValues {
	prose, code := withoutBlocks(withoutThousands(text))
	out, _ := plainValues(strings.ReplaceAll(listNumber.ReplaceAllString(prose, "")+"\n"+strings.Join(code, "\n"), "`", " "))
	for _, m := range valueBackticks.FindAllStringSubmatch(prose, -1) {
		code = append(code, m[1])
	}
	for _, c := range code {
		// 안의 글 전체가 다른 값 하나면(수, 경로) 역따옴표가 없는 것과 같은 값이다. 그 값은 위에서 찾았다.
		inside := strings.Join(strings.Fields(c), " ")
		if in, rest := plainValues(inside); inside != "" && (len(in) != 1 || strings.Trim(rest, " /.-") != "") {
			out = append(out, textValue{text: inside})
		}
	}
	return out
}

// withoutBlocks takes the fenced blocks out of text and gives the lines inside them. The line that opens one goes with it: it may
// name a language, which is no value. One that is not closed goes on to the end.
func withoutBlocks(text string) (prose string, code []string) {
	var left []string
	fence := "" // 지금 블록을 연 역따옴표들
	for line := range strings.SplitSeq(text, "\n") {
		bare := strings.TrimSpace(line)
		rest := strings.TrimLeft(bare, "`")
		ticks := bare[:len(bare)-len(rest)]
		switch {
		case fence == "" && len(ticks) >= 3 && !strings.Contains(rest, "`"):
			fence = ticks
		case fence == "":
			left = append(left, line)
		case len(ticks) >= len(fence) && rest == "":
			fence = ""
		default:
			code = append(code, line)
		}
	}
	return strings.Join(left, "\n"), code
}

// plainValues are the values of text without a look at its backticks, and rest what is left of it beside them. What one form
// takes is not looked at again: the numbers of an address are no numbers of the text.
func plainValues(text string) (out textValues, rest string) {
	// take는 re가 찾은 것마다 of의 값을 더하고 그 자리를 비운다. 값이 아니라고 하면(ok가 거짓) 그대로 둔다.
	take := func(re *regexp.Regexp, of func(at []int, found string) (textValue, bool)) {
		var left strings.Builder
		end := 0
		for _, at := range re.FindAllStringSubmatchIndex(text, -1) {
			v, ok := of(at, text[at[0]:at[1]])
			if !ok {
				continue
			}
			out = append(out, v)
			left.WriteString(text[end:at[0]] + " ")
			end = at[1]
		}
		text = left.String() + text[end:]
	}
	as := func(s string) (textValue, bool) { return textValue{text: s}, s != "" }
	day := func(at []int, _ string) (textValue, bool) {
		if hasByte(text, at[0]-1, isDayByte) || hasByte(text, at[1], isDayByte) { // 전화번호나 더 긴 번호의 한 토막이다
			return textValue{}, false
		}
		num := func(k int) int {
			if at[k] < 0 {
				return 0
			}
			n, _ := strconv.Atoi(text[at[k]:at[k+1]])
			return n
		}
		v := textValue{year: num(2), month: num(4), day: num(6)}
		return v, v.month >= 1 && v.month <= 12 && v.day >= 1 && v.day <= 31
	}
	take(valueURL, func(_ []int, s string) (textValue, bool) {
		if i := strings.IndexAny(s, "<>\"'()[]{}|\\^"); i >= 0 {
			s = s[:i]
		}
		return as(strings.TrimRight(s, ".,;:!?/"))
	})
	take(valueID, func(_ []int, s string) (textValue, bool) { return as(s) })
	take(valuePath, func(_ []int, s string) (textValue, bool) {
		s = pathIn(s)
		return textValue{text: s}, s != ""
	})
	take(valueKoreanDay, day)
	take(valueDay, day)
	take(valueWord, func(at []int, s string) (textValue, bool) {
		s = strings.TrimRight(s, ".")
		if !strings.ContainsFunc(s, isASCIILetter) && strings.ContainsFunc(s, isASCIIDigit) {
			if hasByte(text, at[0]-1, func(b byte) bool { return b == '-' }) && (at[0] == 1 || hasByte(text, at[0]-2, opensNumber)) {
				s = "-" + s
			}
			return as(s)
		}
		return textValue{text: s}, isCodeWord(s)
	})
	return out, text
}

// pathIn is the path in s, "" when it is none: 「24/7」 is two numbers and 「읽기/쓰기」 two words.
//
// 끝의 한글은 조사일 수 있어 뗀다. 한글뿐인 끝 토막은 이름과 조사를 가를 수 없어 통째로 빠지고, 그 앞까지만 값이다.
func pathIn(s string) string {
	s = strings.TrimRightFunc(strings.TrimRight(s, "."), func(r rune) bool { return unicode.Is(unicode.Hangul, r) })
	s = strings.TrimRight(s, "./")
	if !strings.Contains(s, "/") || !strings.HasPrefix(s, "~/") && !strings.ContainsFunc(s, isASCIILetter) {
		return ""
	}
	return s
}

// withoutThousands is text with the commas inside its numbers gone.
func withoutThousands(text string) string {
	var out strings.Builder
	end := 0
	for _, at := range valueThousands.FindAllStringIndex(text, -1) {
		if hasByte(text, at[0]-1, func(b byte) bool { return isASCIIDigit(rune(b)) || b == ',' }) || hasByte(text, at[1], func(b byte) bool { return isASCIIDigit(rune(b)) }) {
			continue
		}
		out.WriteString(text[end:at[0]] + strings.ReplaceAll(text[at[0]:at[1]], ",", ""))
		end = at[1]
	}
	return out.String() + text[end:]
}

// isCodeWord says whether the ASCII word s is one of code: it has a letter, and a digit, an underscore, a dot or a capital
// after its first letter beside small ones. A capital at the start alone is how a sentence begins.
func isCodeWord(s string) bool {
	if !strings.ContainsFunc(s, isASCIILetter) {
		return false
	}
	return strings.ContainsFunc(s, isASCIIDigit) || strings.ContainsAny(s, "_.") ||
		strings.ContainsAny(s[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz")
}

func hasByte(s string, i int, is func(byte) bool) bool { return i >= 0 && i < len(s) && is(s[i]) }

func isDayByte(b byte) bool { return isASCIIDigit(rune(b)) || b == '-' }

// opensNumber says whether a hyphen after b is the sign of the number behind it, not one between two parts.
func opensNumber(b byte) bool { return strings.IndexByte(" \t\n([{=:\"'", b) >= 0 }

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func isASCIILetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }
