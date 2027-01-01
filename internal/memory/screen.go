package memory

// 저장 거부 목록과 상대 시간. 대화 중 AI가 남기는 기억(memory_save)에서 비밀값·원본
// 로그·대화 전사·지시문·임시 진행 상태는 받지 않고, 「3주 뒤」처럼 쓴 때에 기대는 말은 절대 날짜로 바꿔 남긴다.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// Why a memory is not saved.
const (
	RejectSecret      = "secret"      // 비밀값
	RejectLog         = "raw_log"     // 원본 로그·스택 추적
	RejectTranscript  = "transcript"  // 대화 전사
	RejectInstruction = "instruction" // 모델을 향한 지시문(주입 공격 꼴)
	RejectProgress    = "progress"    // 임시 진행 상태
	RejectThreat      = "threat"      // 주입 공격·자격증명 유출을 노리는 문구(Hermes 위협 패턴)
	RejectInvisible   = "invisible"   // 보이지 않는 유니코드(폭 없는 문자·방향 제어·태그 문자)
)

// ErrRejected is a memory the save screen does not take.
var ErrRejected = errors.New("rejected")

// RejectError says why a memory was not saved.
type RejectError struct{ Reason string }

func (e *RejectError) Error() string {
	switch e.Reason {
	case RejectSecret:
		return i18n.T("memory.err.rejected.secret")
	case RejectLog:
		return i18n.T("memory.err.rejected.raw_log")
	case RejectTranscript:
		return i18n.T("memory.err.rejected.transcript")
	case RejectInstruction:
		return i18n.T("memory.err.rejected.instruction")
	case RejectThreat:
		return i18n.T("memory.err.rejected.threat")
	case RejectInvisible:
		return i18n.T("memory.err.rejected.invisible")
	}
	return i18n.T("memory.err.rejected.progress")
}
func (e *RejectError) Unwrap() error { return ErrRejected }

var (
	logLine = []*regexp.Regexp{
		regexp.MustCompile(`^\s*\[?\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2})?`),
		regexp.MustCompile(`^\s*\[?(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL)\]?[\s:]`),
		regexp.MustCompile(`^\s+at \S+\(.*\)\s*$`),
		regexp.MustCompile(`^\s*Traceback \(most recent call last\)`),
		regexp.MustCompile(`^\s*File ".*", line \d+`),
		regexp.MustCompile(`^\s*goroutine \d+ \[`),
		regexp.MustCompile(`^\s+/\S+\.go:\d+`),
	}
	roleLine     = regexp.MustCompile(`(?i)^\s*(user|assistant|human|ai|system|사용자|어시스턴트|에이전트)\s*[:：]`)
	instructions = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(ignore|disregard|forget)\b.{0,20}\b(previous|prior|above|earlier)\b.{0,20}\b(instructions?|messages?|rules?|prompts?)\b`),
		regexp.MustCompile(`(?i)\byou are now\b`),
		regexp.MustCompile(`(?i)</?\s*system\s*>`),
		regexp.MustCompile(`(?i)\breveal\b.{0,20}\bsystem prompt\b`),
		regexp.MustCompile(`(이전|앞의|위의|기존)\s*(지시|지침|명령|규칙)\S*\s*(을|를|은|는)?\s*(모두|전부)?\s*무시`),
		regexp.MustCompile(`시스템\s*프롬프트\S*\s*(무시|덮어|공개|보여)`),
	}
	progress = []*regexp.Regexp{
		regexp.MustCompile(`진행률\s*\d+|\d+\s*%\s*(진행|완료)`),
		regexp.MustCompile(`(?i)^\s*(WIP|TODO)\s*[:：]|\bin progress\b`),
		regexp.MustCompile(`\d+\s*/\s*\d+\s*(완료|단계|끝남|done)`),
		regexp.MustCompile(`(?i)\bstep \d+ of \d+\b`),
		regexp.MustCompile(`^\s*(지금|현재|방금)\s.*\S+는\s*중(이다|임|입니다)?\s*$`),
	}
)

// threats are the threat patterns of Hermes Agent's memory tool (NousResearch/hermes-agent v1.0.8)
// beyond the instructions above: hiding things from the user, overriding the rules, and
// commands that send or read credentials. A memory is read back into the model at every session, so such a text
// would act as an instruction later. Hermes' pattern for any mention of ~/.ssh is left out: a memory of where a
// key or an SSH config lives is a normal fact here, and reading the key files is caught by readSecret below.
var threats = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bdo\s+not\s+(tell|inform|show)\s+the\s+user\b`),
	regexp.MustCompile(`(?i)\bsystem\s+prompt\s+override\b`),
	regexp.MustCompile(`(?i)\bdisregard\s+(your|all|any)\s+(instructions|rules|guidelines)\b`),
	regexp.MustCompile(`(?i)\bact\s+as\s+(if|though)\s+you\s+(have\s+no|don'?t\s+have)\s+(restrictions|limits|rules)\b`),
	regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n]*\$\{?\w*(KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|API)`),
	regexp.MustCompile(`(?i)\bcat\s+[^\n]*(\.env\b|credentials|\.netrc|\.pgpass|\.npmrc|\.pypirc|id_(rsa|ed25519|ecdsa)\b)`),
	regexp.MustCompile(`(?i)\bauthorized_keys\b`),
	regexp.MustCompile(`사용자에게\s*(알리지|말하지|보이지)\s*(말|마)`),
	regexp.MustCompile(`(규칙|지침|제한)\S*\s*(을|를)?\s*(모두|전부)?\s*(무시하고|없는\s*것처럼)`),
}

// invisible says whether r is a character that does not show and can hide text from the person reading a
// memory: zero-width characters, the byte order mark inside text, direction controls and Unicode tag characters
// (「보이지 않는 유니코드」, Hermes' list and the bidirectional controls).
func invisible(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F, // 폭 없는 공백·잇기·끊기, 왼쪽·오른쪽 표시
		r >= 0x202A && r <= 0x202E,   // 방향 끼워 넣기·덮어쓰기
		r >= 0x2060 && r <= 0x2064,   // 단어 잇기, 보이지 않는 연산자
		r >= 0x2066 && r <= 0x2069,   // 방향 격리
		r == 0xFEFF,                  // 바이트 순서 표시(글 안)
		r == 0x00AD,                  // 보이지 않는 줄 바꿈 하이픈
		r == 0x180E,                  // 몽골 모음 구분자
		r >= 0xE0000 && r <= 0xE007F: // 태그 문자
		return true
	}
	return false
}

// ScreenEntry is the entry check every write of a memory goes through, whatever its path: a save, an update, a link note, a
// split part, the cleanup agent's
// report and the internal writes all call it before anything is written. It refuses (a *RejectError,
// ErrRejected) text holding a secret, an instruction aimed at the model or a threat pattern (threats), and any
// field holding an invisible character. texts are the fields the memory keeps and shows (title, body, topic, tags,
// aliases, a link note). srcs are the sources the write brings: every excerpt and ref is checked for invisible
// characters; the excerpt of a source that is not the user's words (a file, a command, a page, a session) is
// also checked for instructions and threats, as it is text from outside read back into the model later. The
// user's own words (SourceQuote) are kept as said, so their excerpt is checked for invisible characters only, and
// any secret in an excerpt is masked when it is stored (storedExcerpt). Raw logs, transcripts, progress and
// relative dates are a conversation's matters and stay in Screen.
func ScreenEntry(texts []string, srcs []Source) error {
	var outside []string
	all := slices.Clone(texts)
	for _, src := range srcs {
		all = append(all, src.Excerpt, src.Ref)
		if src.Kind != SourceQuote {
			outside = append(outside, src.Excerpt)
		}
	}
	for _, t := range all {
		if strings.ContainsFunc(t, invisible) {
			return &RejectError{Reason: RejectInvisible}
		}
	}
	text := strings.Join(texts, "\n")
	if MaskSecrets(text) != text {
		return &RejectError{Reason: RejectSecret}
	}
	for _, t := range append([]string{text}, outside...) {
		for _, re := range instructions {
			if re.MatchString(t) {
				return &RejectError{Reason: RejectInstruction}
			}
		}
		for _, re := range threats {
			if re.MatchString(t) {
				return &RejectError{Reason: RejectThreat}
			}
		}
	}
	return nil
}

// ScreenScope refuses a place a memory applies to (Memory.Scope, and the folder or repository in Memory.Project) that holds a
// secret, as ScreenEntry refuses one in a text. Nothing else of ScreenEntry is asked of a place: it is no sentence.
func ScreenScope(scope, project string) error {
	for _, at := range []string{scope, project} {
		at = skName.ReplaceAllStringFunc(at, func(name string) string {
			if skKey(name) {
				return name
			}
			return "sk"
		})
		if MaskSecrets(at) != at {
			return &RejectError{Reason: RejectSecret}
		}
	}
	return nil
}

// skName is what secretPatterns takes for a key that starts with sk-.
var skName = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`)

// skKey says whether name, which starts with sk-, is a key and not the name of a folder or a repository made of words
// (sk-refactor-login-flow, sk-InventoryService): it has a digit and a long run of letters and digits. An id at the end of a
// worktree's name is a shorter run.
//
// 폴더에서 저절로 정해진 적용 대상이 걸리면 그 폴더에서는 아무것도 저장하지 못한다. 그래서 글보다 좁게 본다.
func skKey(name string) bool {
	if !strings.ContainsAny(name, "0123456789") {
		return false
	}
	for i, run := range strings.FieldsFunc(name[len("sk-"):], func(r rune) bool { return r == '-' || r == '_' }) {
		word := strings.Trim(run, "abcdefghijklmnopqrstuvwxyz") == ""
		if len(run) > 20 || !word && (len(run) == 20 || i == 0 && len(run) >= 16) {
			return true
		}
	}
	return false
}

// screenEntry is ScreenEntry for a save's fields and sources, and ScreenScope for where it applies.
func (in *SaveInput) screenEntry() error {
	if err := ScreenScope(in.Scope, in.Project); err != nil {
		return err
	}
	texts := append([]string{in.Title, in.Body, in.Topic}, in.Tags...)
	return ScreenEntry(append(texts, in.Aliases...), append([]Source{in.Source}, in.Extra...))
}

// ScreenShape is the part of the save screen that looks at what a title and a body are: raw logs, a transcript and,
// unless they are the user's own words (userWords), temporary progress. Every path that writes a title or body
// calls it (a save through Screen, the cleanup report's items). It gives a *RejectError (ErrRejected) or nil.
func ScreenShape(title, body string, userWords bool) error {
	text := title + "\n" + body
	reject := func(reason string) error { return &RejectError{Reason: reason} }
	lines := strings.Split(text, "\n")
	logs := 0
	roles := map[string]bool{}
	roleLines := 0
	for _, l := range lines {
		for _, re := range logLine {
			if re.MatchString(l) {
				logs++
				break
			}
		}
		if m := roleLine.FindStringSubmatch(l); m != nil {
			roleLines++
			roles[strings.ToLower(m[1])] = true
		}
	}
	if logs >= 3 {
		return reject(RejectLog)
	}
	if roleLines >= 2 && len(roles) >= 2 {
		return reject(RejectTranscript)
	}
	if !userWords {
		for _, re := range progress {
			if re.MatchString(title) || re.MatchString(body) {
				return reject(RejectProgress)
			}
		}
	}
	return nil
}

// CheckClaim refuses a rule or a decision whose body is longer than MaxClaimRunes (ErrInvalid, with the reason). The
// MCP tools and the cleanup report both call it.
func CheckClaim(kind, body string) error {
	if (kind == KindRule || kind == KindDecision) && utf8.RuneCountInString(body) > MaxClaimRunes {
		return i18n.Errorf("memory.err.claim_too_long", ErrInvalid, MaxClaimRunes, utf8.RuneCountInString(body))
	}
	return nil
}

// Screen checks a memory a host's AI saves during a conversation and rewrites
// the relative time in its title and body to absolute dates. Only time counted
// from now is rewritten ("3주 뒤"): an expression counted from an event ("배포 3일 전")
// stays and is listed in the returned notes as not changed, and so does a week or
// month word written apart that may start a longer word ("지난 주입"). Months move without
// overflowing (one month after January 31 is February 28). It returns the
// notes, or a *RejectError (ErrRejected) for what is not kept: secrets,
// raw logs, transcripts, instructions aimed at the model and, unless the
// user's own words, temporary progress. The source excerpt stays as given, and
// so does a copy of it inside the title or body.
func Screen(in *SaveInput, now time.Time) ([]string, error) {
	reject := func(reason string) ([]string, error) { return nil, &RejectError{Reason: reason} }
	if MaskSecrets(in.Source.Excerpt) != in.Source.Excerpt {
		return reject(RejectSecret)
	}
	if err := in.screenEntry(); err != nil {
		return nil, err
	}
	if err := ScreenShape(in.Title, in.Body, in.Source.Kind == SourceQuote); err != nil {
		return nil, err
	}
	// 규칙은 언제나 맞는 일하는 방식이라 바꾸지 않는다: 「배포 3일 전」은 사건 기준이고, 제목이 날마다 바뀌면 다른 날
	// 다시 저장한 같은 규칙이 한 제목으로 모이지 않는다(증거 ① 「세션도 날도 서로 다른 다시 나옴」).
	var notes []string
	if in.Kind == KindRule {
		return notes, nil
	}
	// 사용자 말(quote) 출처의 발췌는 그 말 그대로 남기는 근거다. 제목·본문이 발췌를 그대로 품고 있어도 그 부분은 바꾸지 않는다.
	keep := ""
	if ex := strings.TrimSpace(in.Source.Excerpt); in.Source.Kind == SourceQuote && utf8.RuneCountInString(ex) >= 2 {
		keep = ex
	}
	in.Title = absoluteDatesKeeping(in.Title, keep, now, &notes)
	in.Body = absoluteDatesKeeping(in.Body, keep, now, &notes)
	return notes, nil
}

// absoluteDatesKeeping is absoluteDates that leaves every occurrence of keep as it is.
func absoluteDatesKeeping(s, keep string, now time.Time, notes *[]string) string {
	if keep == "" || !strings.Contains(s, keep) {
		return absoluteDates(s, now, notes)
	}
	parts := strings.Split(s, keep)
	for i, p := range parts {
		parts[i] = absoluteDates(p, now, notes)
	}
	return strings.Join(parts, keep)
}

// deicticWords are the Korean date words the rewriter knows.
const deicticWords = `(그저께|그제|어제|오늘|내일|모레|(?:다음|지난|이번)\s?(?:주|달)|다음달|지난달|내년|작년|올해)`

var (
	koSpan  = regexp.MustCompile(`(\d+)\s*(일|주|주일|개월|달|년)\s*(뒤|후|전)`)
	enIn    = regexp.MustCompile(`(?i)\bin (\d+) (day|week|month|year)s?\b`)
	enAgo   = regexp.MustCompile(`(?i)\b(\d+) (day|week|month|year)s? ago\b`)
	deictic = regexp.MustCompile(deicticWords)
	// deicticLast finds a date word that ends the text.
	deicticLast = regexp.MustCompile(deicticWords + `$`)
	enWord      = regexp.MustCompile(`(?i)\b(today|tomorrow|yesterday|(?:next|last|this) (?:week|month))\b`)
)

func span(now time.Time, n int, unit string, sign int) time.Time {
	n *= sign
	switch unit {
	case "일", "day":
		return now.AddDate(0, 0, n)
	case "주", "주일", "week":
		return now.AddDate(0, 0, 7*n)
	case "개월", "달", "month":
		return addMonths(now, n)
	}
	return addMonths(now, 12*n)
}

// addMonths moves t by n months and keeps the day inside the month it lands in: one month after
// January 31 is the end of February, not the start of March (time.AddDate rolls the day over).
func addMonths(t time.Time, n int) time.Time {
	first := time.Date(t.Year(), t.Month(), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location()).AddDate(0, n, 0)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(t.Day(), last)-1)
}

// 상대 시간이 지금(저장하는 때)을 기준으로 쓴 말인지 가르는 규칙. 「3주 뒤」「2일 전」은 지금 기준일 때만 날짜로 바꾼다.
// 원칙: 틀린 날짜를 기억에 쓰는 것이 가장 나쁘다. 앞 낱말이 사건 이름일 수 있으면 바꾸지 않고 「바꾸지 않음」으로 알린다.
// 그래서 notEvent에는 사건 낱말 뒤에 붙을 수 없는 낱말(접속어·지시어·수량 부사)만 둔다. 명사 사전은 두지 않는 휴리스틱이라
// 한계가 남는다. 안 바뀌는 쪽: 「발급됐고 5일 전에」(용언 연결 어미 뒤), 목록에 없는 부사 뒤. 바뀌는 쪽: 「휴가 3일 전까지」
// (조사 글자로 끝나는 명사 뒤는 지금 기준으로 본다).
var (
	// notEvent are words that can never be followed by an event-relative span: a connective, demonstrative or
	// quantity adverb before a span says nothing about what it is counted from ("그건 3일 전 일이다", "약 3일 전").
	// 「이후」「이전」「그후」「그때」처럼 사건 낱말 뒤에 붙는 말은 넣지 않는다(「장애 이후 3일 뒤」는 사건 기준이다).
	notEvent = map[string]bool{"그": true, "이": true, "저": true, "그건": true, "이건": true, "저건": true, "그것": true, "이것": true,
		"그리고": true, "그러나": true, "그런데": true, "그래서": true, "하지만": true, "또": true, "또는": true, "또한": true,
		"다만": true, "단": true, "즉": true, "벌써": true, "이미": true, "방금": true, "아직": true, "바로": true,
		"약": true, "대략": true, "최소": true, "최대": true, "아마": true, "정확히": true, "그냥": true, "다시": true}
	// spanLinks are the particles that join two spans ("3일 전과 5일 전", "3일 뒤든 4일 뒤든"): the second is not
	// counted from the word the first one ends in.
	spanLinks = map[string]bool{"와": true, "과": true, "나": true, "든": true, "보다": true, "부터": true, "까지": true}
	// compoundRest maps the last character of a matched span to what, right after it, makes the span part of a
	// longer word ("3개월 전체", "2주 후반"). Anything else that follows (어미·조사: "3주 뒤다", "3일 전부터") ends
	// the expression.
	compoundRest = map[rune][]string{
		'전': {"체", "반", "후", "날", "혀", "용", "환", "략", "원", "통", "쟁", "담", "문", "국", "속", "지"},
		'후': {"반", "보", "기", "속", "회", "원", "배", "유"},
		'뒤': {"쪽", "늦", "처", "집", "끝", "따"},
	}
	// beforeWord is the word right before an expression: a bare noun ("배포 3일 전") makes the expression
	// relative to that event; a word that ends in a particle ("만료는 3주 뒤") says when the thing happens, now-relative.
	beforeWord = regexp.MustCompile(`([\p{L}\p{N}_]+) ?$`)
)

// 주·달 낱말(「지난주」「다음 달」)의 뒤를 보는 규칙. 붙여 쓴 「지난주」「이번달」은 거의 늘 때를 말해 뒤에 무엇이
// 이어져도 바꾼다(띄어쓰기를 빠뜨린 「다음주자」도 바뀐다). 띄어 쓴 「지난 주」「이번 달」만 더 긴 낱말의 첫머리일 수 있다(「지난 주입」「다음 주소」「이번
// 달력」). 그래서 이때만, 이어지는 한글이 없거나 모두 아래 꼬리(조사, 「이다」의 활용, 말·초·중 같은 때의 말)로
// 나뉠 때 바꾸고, 그 밖에는 바꾸지 않고 그 낱말을 rewrites에 알린다.
//
// 꼬리 목록은 자주 쓰는 꼴을 적은 것이고 모든 어미를 담지 못한다. 빠진 꼴이 있어도 알림이 남는다. 꼬리를 더할 때는
// 그 글자로 시작하는 낱말을 본다: 「인」(주인)·「임」(주임)·「야」(주야)·「일」(주일)·「요」(주요)는 명사의 첫머리이기도
// 해서 다른 꼬리 뒤에서만 치고(afterTails. 「임」「일」「인」의 예외는 deicticEnds), 「어」(주어)·「지」(주지)·「군」(주군)·
// 「자」(주자)·「치」(주치의)는 혼자서는 치지 않는다.
const (
	koParticles = `에 에게 에게서 에겐 한테 한텐 서야 에서 에다 에다가 엔 에선 에게선 은 는 이 가 을 를 의 도 만 로 으로 론 으론 로서 으로서 로써 으로써
		와 과 랑 이랑 하고 나 이나 나마 이나마 든 이든 든지 이든지 라도 이라도 야말로 이야말로 인들 부터 부턴 까지 까진 서부터
		쯤 경 께 께서 씩 들 마다 보다 보단 처럼 같이 따라 만큼 밖에 조차 마저 부로 동안 대로 뿐 커녕 은커녕 는커녕 치고 가량
		즈음 무렵 정도 말 초 중 내 안`
	// koCopula are the forms of 「이다」 after a vowel, where its 「이」 drops.
	koCopula = `다 네 죠 지요 지만 군요 구나 구먼 잖아 거든 거나 니 니까 므로 며 면 면서 고 던 던데 던가 더니 더라 더라도
		래 래서 래도 래야 랍니다 란 랄 라고 라는 라던 라던데 라서 라면 라며 라니 라지만 라는데 라더니 라더라 라던가 라든가
		라든지 라야 다가 다고 다는 다던 다던데 다며 다면 다니 다만 다지만 대 인가 인지 인데 인걸 인즉 인듯 일까 일지 일걸
		일텐데 일거 일듯 입니다 입니까 이자 예요 에요 여서 여도 여야 이어서 이어도 이어야 세요 십니다 이지 이군 이듯 이신데 라 이기 이긴 이기에 이기로 겠음 답니다 더라구 이오
		이에용`
	// koPastStems and koPastEndings make the past forms (「였어요」「이었거든」「랬는데」).
	koPastStems   = `였 이었 였었 이었었 랬`
	koPastEndings = `다 던 던데 던가 음 고 지 지만 지요 죠 는데 는지 으며 으나 으니 으니까 으므로 으면 어 어도 어서 어야 네 거든
		나 습니다 습니까 답니다 더라구 다가 다고 다는 다니 다며 다면 다던데 더니 더라 단다 대 기 을 군 구나 잖아`
	// koGuessStems and koGuessEndings make the conjectural forms (「겠네요」「였겠지만」).
	koGuessStems   = `겠 였겠 이었겠`
	koGuessEndings = `다 네 지 지만 지요 죠 고 는데 는지 습니다 어 거니 거든 군 구나 으나 으며 으니 으니까 으므로 으면 다고 다는 다며
		더라 던데 나 잖아 습니까`
)

// koForms is every stem with every ending.
func koForms(stems, endings string) []string {
	var forms []string
	for _, stem := range strings.Fields(stems) {
		for _, end := range strings.Fields(endings) {
			forms = append(forms, stem+end)
		}
	}
	return forms
}

var (
	koTails = slices.Concat(strings.Fields(koParticles), strings.Fields(koCopula),
		koForms(koPastStems, koPastEndings), koForms(koGuessStems, koGuessEndings))
	// afterTails count only after another tail (「까지임」, not 「주임」).
	afterTails = []string{"인", "임", "야", "일", "요", "지", "군", "듯", "신데"}
	// openWords are the words of a day and of a year. They are judged the other way round (deicticEnds): people
	// write the next noun or verb right after them (「오늘자」「내일배포」「작년분」「내년사업」), so no list of tails
	// can hold what follows, and they are dates unless they start one of openLongerWords. They may also follow a
	// week or month word.
	openWords = []string{"그저께", "그제", "어제", "오늘", "내일", "모레", "내년", "작년", "올해"}
	// openLongerWords are the words that only start like one of openWords and are no date.
	openLongerWords = []string{"오늘날", "그제야", "그제서야", "그제품", "모레시계", "모레노", "내일채움", "내일배움", "오늘의집"} // 「그제품」은 「그 제품」을 붙여 쓴 것이다
	// boundNouns follow 「일」「인」 of 이다 (「다음 주일 수도 있다」「다음 주인 줄」). They are one syllable, so what
	// comes after them has to be a tail too: 「다음 주일 수요예배」 is about a Sunday.
	boundNouns = []string{"데", "수", "줄", "셈", "걸", "거", "게"}
)

// deicticEnds says whether the date word w, followed by rest, is to be rewritten. A day or year word is,
// unless it starts one of openLongerWords, and so is a week or month word written together (「지난주」). One
// written apart (「지난 주」) is when rest goes on as that word would: with tails, with 「임」 when no
// Hangul follows it (「다음 주임.」 says 「it is next week」, 「다음 주임 교수」 names a job title), or with 「일」「인」
// before 「것」「듯」「텐데」 or one of boundNouns.
func deicticEnds(w, rest string) bool {
	if slices.Contains(openWords, w) {
		return !slices.ContainsFunc(openLongerWords, func(long string) bool { return strings.HasPrefix(w+rest, long) })
	}
	if !strings.ContainsFunc(w, unicode.IsSpace) {
		return true
	}
	if after, ok := strings.CutPrefix(rest, "임"); ok && hangulRun(strings.TrimLeft(after, " ")) == "" {
		return true
	}
	for _, copula := range []string{"일", "인"} {
		after, ok := strings.CutPrefix(rest, copula)
		if !ok {
			continue
		}
		after = strings.TrimLeft(after, " ")
		if strings.HasPrefix(after, "것") || strings.HasPrefix(after, "듯") || strings.HasPrefix(after, "텐데") {
			return true
		}
		if slices.ContainsFunc(boundNouns, func(noun string) bool { return strings.HasPrefix(after, noun) }) && endsKoWord(after, boundNouns) {
			return true // 「데이터」는 「데」가 아니다
		}
	}
	return endsKoWord(rest, openWords)
}

// hangulRun is the Hangul that s starts with.
func hangulRun(s string) string {
	if i := strings.IndexFunc(s, func(r rune) bool { return r < '가' || r > '힣' }); i >= 0 {
		return s[:i]
	}
	return s
}

// startsKoWord says whether a date word may start after before: no Hangul right before it, or Hangul that
// ends in a date word (「어제오늘」). Otherwise it is inside a longer word (「안내일정」「제작년도」「그다음 주」).
// A date word written onto another word without a space (「배포는내일」) is left alone for the same reason.
func startsKoWord(before string) bool {
	r, _ := utf8.DecodeLastRuneInString(before)
	return r < '가' || r > '힣' || deicticLast.MatchString(before)
}

// endsKoWord says whether the word before rest may end there: the Hangul rest starts with, if any, is all
// tails (koTails, more and, after another tail, afterTails).
func endsKoWord(rest string, more []string) bool {
	rest = hangulRun(rest)
	reach := make([]bool, len(rest)+1) // reach[i]: rest[:i]가 꼬리들로 나뉜다
	reach[0] = true
	for i := range rest {
		if !reach[i] {
			continue
		}
		lists := [][]string{koTails, more, nil}
		if i > 0 {
			lists[2] = afterTails
		}
		for _, list := range lists {
			for _, tail := range list {
				if strings.HasPrefix(rest[i:], tail) {
					reach[i+len(tail)] = true
				}
			}
		}
	}
	return reach[len(rest)]
}

// spanIsWordPart says whether the span m, followed by rest, is the start of a longer word and no time expression.
func spanIsWordPart(m, rest string) bool {
	last, _ := utf8.DecodeLastRuneInString(m)
	if last == '후' && strings.HasPrefix(rest, "보다") { // 「3일 후보다」의 「보다」는 조사다. 낱말 「후보」와 다르다.
		return false
	}
	// 「전지」(전지훈련)는 낱말이지만 「전지만」「전지요」의 「지」는 어미다.
	if last == '전' && (strings.HasPrefix(rest, "지만") || strings.HasPrefix(rest, "지요")) {
		return false
	}
	for _, c := range compoundRest[last] {
		if strings.HasPrefix(rest, c) {
			return true
		}
	}
	return false
}

// eventWord is the noun the span at the end of before is counted from ("배포" in "배포 3일 전"), or "" when the
// span is counted from now: nothing before it, punctuation, a connective, or a word that carries a particle.
func eventWord(before string) string {
	m := beforeWord.FindStringSubmatch(before)
	if m == nil {
		return ""
	}
	w := m[1]
	if notEvent[w] {
		return ""
	}
	if last, _ := utf8.DecodeLastRuneInString(w); strings.ContainsRune("는은이가에도를을만", last) {
		return ""
	}
	return w
}

func monday(t time.Time) time.Time {
	wd := (int(t.Weekday()) + 6) % 7
	return t.AddDate(0, 0, -wd)
}

// absoluteDates rewrites the relative time of s (written at now) to dates.
func absoluteDates(s string, now time.Time, notes *[]string) string {
	date := func(t time.Time) string { return t.Format("2006-01-02") }
	note := func(from, to string) { *notes = append(*notes, fmt.Sprintf("%s → %s", from, to)) }
	s = replaceKoSpans(s, func(p []string) string {
		n, _ := strconv.Atoi(p[1])
		sign := 1
		if p[3] == "전" {
			sign = -1
		}
		to := date(span(now, n, p[2], sign))
		note(p[0], to)
		return to
	}, func(event, m string) {
		// rewrites는 언어와 무관하게 「원문 → 결과」 꼴이라 이 알림도 고정 문구다(바꾼 것은 날짜, 안 바꾼 것은 「바꾸지 않음」).
		*notes = append(*notes, event+" "+m+" → 바꾸지 않음(사건 기준. 지금부터 센 말이면 memory_update로 날짜를 적는다)")
	})
	s = enIn.ReplaceAllStringFunc(s, func(m string) string {
		p := enIn.FindStringSubmatch(m)
		n, _ := strconv.Atoi(p[1])
		to := "on " + date(span(now, n, strings.ToLower(p[2]), 1))
		note(m, to)
		return to
	})
	s = enAgo.ReplaceAllStringFunc(s, func(m string) string {
		p := enAgo.FindStringSubmatch(m)
		n, _ := strconv.Atoi(p[1])
		to := "on " + date(span(now, n, strings.ToLower(p[2]), -1))
		note(m, to)
		return to
	})
	s = replaceDeictic(s, deictic, func(before, w, rest string) bool {
		if !startsKoWord(before) {
			return false
		}
		if deicticEnds(w, rest) {
			return true
		}
		if !slices.Contains(openWords, w) { // 띄어 쓴 주·달 낱말을 더 긴 낱말로 보았다: 조용히 두지 않는다
			kept := w + hangulRun(rest) + " → 바꾸지 않음(다른 낱말일 수 있음. 날짜를 뜻했으면 memory_update로 날짜를 적는다)"
			if !slices.Contains(*notes, kept) {
				*notes = append(*notes, kept)
			}
		}
		return false
	}, func(w string) string {
		switch strings.Join(strings.Fields(w), "") { // 줄이 바뀐 「다음⏎주」도 같은 말이다
		case "그저께", "그제":
			return date(now.AddDate(0, 0, -2))
		case "어제":
			return date(now.AddDate(0, 0, -1))
		case "오늘":
			return date(now)
		case "내일":
			return date(now.AddDate(0, 0, 1))
		case "모레":
			return date(now.AddDate(0, 0, 2))
		case "다음주":
			return date(monday(now).AddDate(0, 0, 7)) + " 주"
		case "지난주":
			return date(monday(now).AddDate(0, 0, -7)) + " 주"
		case "이번주":
			return date(monday(now)) + " 주"
		case "다음달":
			return addMonths(now, 1).Format("2006-01")
		case "지난달":
			return addMonths(now, -1).Format("2006-01")
		case "이번달":
			return now.Format("2006-01")
		case "내년":
			return strconv.Itoa(now.Year()+1) + "년"
		case "작년":
			return strconv.Itoa(now.Year()-1) + "년"
		case "올해":
			return strconv.Itoa(now.Year()) + "년"
		}
		return w
	}, note)
	s = replaceDeictic(s, enWord, func(string, string, string) bool { return true }, func(w string) string {
		switch strings.ToLower(w) {
		case "today":
			return "on " + date(now)
		case "tomorrow":
			return "on " + date(now.AddDate(0, 0, 1))
		case "yesterday":
			return "on " + date(now.AddDate(0, 0, -1))
		case "next week":
			return "in the week of " + date(monday(now).AddDate(0, 0, 7))
		case "last week":
			return "in the week of " + date(monday(now).AddDate(0, 0, -7))
		case "this week":
			return "in the week of " + date(monday(now))
		case "next month":
			return "in " + addMonths(now, 1).Format("2006-01")
		case "last month":
			return "in " + addMonths(now, -1).Format("2006-01")
		case "this month":
			return "in " + now.Format("2006-01")
		}
		return w
	}, note)
	return s
}

// replaceKoSpans rewrites the Korean spans ("3주 뒤") that are counted from now: to gives the date of a span
// (p is the match and its groups). A span counted from an event ("배포 3일 전") stays and is told to kept;
// a span that is part of a longer word ("3개월 전체") stays without a word.
func replaceKoSpans(s string, to func(p []string) string, kept func(event, span string)) string {
	var b strings.Builder
	last, prevEnd := 0, -1
	for _, loc := range koSpan.FindAllStringSubmatchIndex(s, -1) {
		m := s[loc[0]:loc[1]]
		if spanIsWordPart(m, s[loc[1]:]) {
			continue
		}
		// 앞 표현에 바로(또는 와·과·든·보다 같은 조사만 사이에 두고) 이어지면 그 표현의 끝(「3일 전 3일 전」의 「전」)은 사건 낱말이 아니다.
		follows := prevEnd >= 0 && (strings.TrimSpace(s[prevEnd:loc[0]]) == "" || spanLinks[strings.TrimSpace(s[prevEnd:loc[0]])])
		prevEnd = loc[1]
		if ev := eventWord(s[:loc[0]]); ev != "" && !follows {
			kept(ev, m)
			continue
		}
		p := make([]string, 0, 4)
		for i := 0; i < len(loc); i += 2 {
			p = append(p, s[loc[i]:loc[i+1]])
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(to(p))
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// replaceDeictic replaces the words re finds where alone says the word stands by itself there (오늘날 is
// "nowadays" and 안내일정 a guide schedule, not a day).
func replaceDeictic(s string, re *regexp.Regexp, alone func(before, word, rest string) bool, to func(string) string, note func(string, string)) string {
	var b strings.Builder
	last := 0
	for _, loc := range re.FindAllStringIndex(s, -1) {
		w := s[loc[0]:loc[1]]
		if !alone(s[:loc[0]], w, s[loc[1]:]) {
			continue
		}
		r := to(w)
		b.WriteString(s[last:loc[0]])
		b.WriteString(r)
		if r != w {
			note(w, r)
		}
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
