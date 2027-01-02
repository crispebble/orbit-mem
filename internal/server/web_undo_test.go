package server

import (
	"fmt"
	"html"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// pressable is a button that changes memories, as a page draws it: what its form sends and where.
type pressable struct {
	id     string // 단추의 id
	action string
	form   url.Values
	name   string // 읽어 주는 이름: aria-label, 없으면 단추의 글
	off    bool
	apart  bool // 폼이 단추와 떨어져 있다(form 속성)
}

var (
	writeFormTag = regexp.MustCompile(`(?s)<form (?:class="act"|hidden id="([^"]*)") method="post" action="([^"]*)" data-swap="list memory notice nav">(.*?)</form>`)
	hiddenField  = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`)
	buttonTag    = regexp.MustCompile(`(?s)<button([^>]*)>(.*?)</button>`)
	formAttr     = regexp.MustCompile(` form="([^"]*)"`)
	ariaName     = regexp.MustCompile(`aria-label="([^"]*)"`)
	toastBlock   = regexp.MustCompile(`(?s)<div class="toast" role="status">(.*?)</div>`)
	alertBlock   = regexp.MustCompile(`(?s)<div class="mnote warn" role="alert">(.*?)</div></div>`)
)

// pressables are the buttons of body that change memories, in the order they stand.
func pressables(body string) (out []pressable) {
	take := func(action, fields string) pressable {
		p := pressable{action: html.UnescapeString(action), form: url.Values{}}
		for _, f := range hiddenField.FindAllStringSubmatch(fields, -1) {
			p.form.Add(f[1], html.UnescapeString(f[2]))
		}
		return p
	}
	type around struct {
		from, to int
		p        pressable
	}
	apart, inline := map[string]pressable{}, []around{}
	for _, m := range writeFormTag.FindAllStringSubmatchIndex(body, -1) {
		p := take(body[m[4]:m[5]], body[m[6]:m[7]])
		if m[2] >= 0 {
			p.apart = true
			apart[body[m[2]:m[3]]] = p
		} else {
			inline = append(inline, around{m[0], m[1], p})
		}
	}
	for _, m := range buttonTag.FindAllStringSubmatchIndex(body, -1) {
		attrs, text := body[m[2]:m[3]], body[m[4]:m[5]]
		var p pressable
		if f := formAttr.FindStringSubmatch(attrs); f != nil {
			var ok bool
			if p, ok = apart[f[1]]; !ok {
				continue
			}
		} else if i := slices.IndexFunc(inline, func(a around) bool { return a.from < m[0] && m[1] <= a.to }); i >= 0 {
			p = inline[i].p
		} else {
			continue
		}
		p.name, p.off = plainText(text), strings.Contains(attrs, " disabled")
		if l := ariaName.FindStringSubmatch(attrs); l != nil {
			p.name = html.UnescapeString(l[1])
		}
		if id := idAttr.FindStringSubmatch(attrs); id != nil {
			p.id = id[1]
		}
		out = append(out, p)
	}
	return out
}

// pressablesIn are the buttons of body that stand in part, a piece of it.
func pressablesIn(body, part string) []pressable {
	return slices.DeleteFunc(pressables(body), func(p pressable) bool { return !strings.Contains(part, ` id="`+p.id+`"`) })
}

var (
	anyForm   = regexp.MustCompile(`<form\b|</form>`)
	writeTag  = regexp.MustCompile(`<form\b[^>]*action="/(?:changes/[^"]*/(?:undo|redo)|memories/[^"]*/(?:restore|split))"[^>]*>`)
	scriptPut = []string{`<div class="frame" data-account="`, `data-part="list"`, `data-part="memory"`, `data-part="notice"`, `data-part="nav"`}
)

// promised checks what the script of the pages counts on in a screen with buttons: the parts it swaps and the account,
// forms that do not nest and are never sent again by themselves, buttons with one id each, and in the list column, which
// the search form covers, buttons whose form stands apart.
func promised(t *testing.T, at, body string) {
	t.Helper()
	for _, want := range scriptPut {
		if !strings.Contains(body, want) {
			t.Errorf("%s: %s가 없다", at, want)
		}
	}
	depth := 0
	for _, tag := range anyForm.FindAllString(body, -1) {
		if tag == "</form>" {
			depth--
		} else if depth++; depth > 1 {
			t.Errorf("%s: 폼이 겹친다", at)
		}
	}
	forms := writeTag.FindAllString(body, -1)
	if whole := writeFormTag.FindAllString(body, -1); len(whole) != len(forms) {
		t.Errorf("%s: 쓰는 폼 %d개 가운데 %d개만 약속한 꼴이다: %q", at, len(forms), len(whole), forms)
	}
	for _, f := range forms {
		if strings.Contains(f, "data-resend") {
			t.Errorf("%s: 다시 보내는 쓰기 폼: %s", at, f)
		}
	}
	memory := strings.Index(body, `data-part="memory"`)
	ids := map[string]bool{}
	for _, m := range idAttr.FindAllStringSubmatch(body, -1) {
		if ids[m[1]] {
			t.Errorf("%s: id %q가 둘이다", at, m[1])
		}
		ids[m[1]] = true
	}
	found := pressables(body)
	if len(found) != len(forms) {
		t.Errorf("%s: 쓰는 폼 %d개에 단추 %d개", at, len(forms), len(found))
	}
	for _, p := range found {
		if where := strings.Index(body, ` id="`+p.id+`"`); p.id == "" || where < memory && !p.apart {
			t.Errorf("%s: 단추 %q (id %q, 떨어진 폼 %v)", at, p.name, p.id, p.apart)
		}
	}
}

// buttonsByID are the buttons of body whose id starts with prefix.
func buttonsByID(body, prefix string) []pressable {
	return slices.DeleteFunc(pressables(body), func(p pressable) bool { return !strings.HasPrefix(p.id, prefix) })
}

// toastButtons are the buttons of the notice of body.
func toastButtons(body string) []pressable { return buttonsByID(body, "toast-") }

// named are the buttons of body whose name starts with name.
func buttonsNamed(body, name string) []pressable {
	return slices.DeleteFunc(pressables(body), func(p pressable) bool { return !strings.HasPrefix(p.name, name) })
}

func one(t *testing.T, body, name string) pressable {
	t.Helper()
	found := buttonsNamed(body, name)
	if len(found) == 0 {
		var names []string
		for _, p := range pressables(body) {
			names = append(names, p.name)
		}
		t.Fatalf("단추 %q가 없다: %q\n%s", name, names, plainText(body))
	}
	return found[0]
}

// withoutButtons is the words of a block without its forms and buttons.
func withoutButtons(s string) string {
	return buttonTag.ReplaceAllString(writeFormTag.ReplaceAllString(s, ""), "")
}

// toasted is the button name of the notice of body.
func toasted(t *testing.T, body, name string) pressable {
	t.Helper()
	found := toastButtons(body)
	i := slices.IndexFunc(found, func(p pressable) bool { return p.name == name })
	if i < 0 {
		t.Fatalf("알림에 단추 %q가 없다: %+v\n%s", name, found, plainText(body))
	}
	return found[i]
}

func toastText(body string) string {
	m := toastBlock.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return plainText(withoutButtons(m[1]))
}

func alertText(body string) string {
	m := alertBlock.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return plainText(withoutButtons(m[1]))
}

func (h *history) press(p pressable) *httptest.ResponseRecorder {
	h.w.t.Helper()
	return h.w.browser().post(p.action, h.who.cookie, p.form)
}

// follow presses p, wants the write done, and gives the screen the browser goes to and its address.
func (h *history) follow(p pressable) (body, at string) {
	h.w.t.Helper()
	got := h.press(p)
	if got.Code != http.StatusSeeOther {
		h.w.t.Fatalf("%s %v: %d\n%s\n%s", p.action, p.form, got.Code, plainText(got.Body.String()), h.w.log)
	}
	at = got.Header().Get("Location")
	body = h.page(at)
	promised(h.w.t, at, body)
	return body, at
}

// kept is everything the store of who holds.
func (h *history) kept() map[string]string {
	h.w.t.Helper()
	return h.w.memoryRows(h.who.User)
}

// refused presses p and wants it refused with 409, nothing changed and every text of wants on the screen. It gives the
// screen.
func (h *history) refused(p pressable, wants ...string) string {
	t := h.w.t
	t.Helper()
	was := h.kept()
	got := h.press(p)
	body := got.Body.String()
	if got.Code != http.StatusConflict {
		t.Fatalf("%s %v: %d %q\n%s", p.action, p.form, got.Code, got.Header().Get("Location"), plainText(body))
	}
	if !maps.Equal(h.kept(), was) {
		t.Errorf("거절했는데 바뀌었다: %s %v", p.action, p.form)
	}
	promised(t, p.action, body)
	said := alertText(body)
	for _, want := range append(wants, "아무것도 바꾸지 않았습니다") {
		if !strings.Contains(said, want) {
			t.Errorf("거절의 글에 %q가 없다: %q", want, said)
		}
	}
	return body
}

func (h *history) body(id string) string {
	h.w.t.Helper()
	return h.w.memory(h.who.User, id).Body
}

// revert reverts the newest line about the memory id as who.
func (h *history) revert(who memory.Who, id string) {
	h.w.t.Helper()
	h.write(func(st *memory.Store) error {
		lines, err := st.LedgerAbout(id)
		if err != nil {
			return err
		}
		_, err = st.Revert(lines[0].ID, who)
		return err
	})
}

func (h *history) forget(id string) {
	h.w.t.Helper()
	h.write(func(st *memory.Store) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{id}, Reason: "시험", Who: h.terminal(h.laptop)})
		return err
	})
}

func TestUndo_한_줄을_되돌리고_다시_적용하기를_세_번_되풀이해도_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "개발 포트", "개발 서버는 4310 포트를 쓴다.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-b"), m.ID, "개발 서버는 4311 포트를 쓴다.")
	body := h.page("/changes")
	before := groupsShown(body)
	for i := range 3 {
		undo := one(t, body, "되돌리기: 개발 포트")
		var at string
		body, at = h.follow(undo)
		if got := h.body(m.ID); got != "개발 서버는 4310 포트를 쓴다." {
			t.Fatalf("%d번째 되돌리기 뒤: %s", i, got)
		}
		if got := toastText(body); got != "되돌렸습니다" {
			t.Errorf("%d: 알림 %q (%s)", i, got, at)
		}
		if gs := groupsShown(body); len(gs) != len(before) || rowCount(gs) != rowCount(before) || !strings.Contains(gs[0].Rows[0], "되돌림") {
			t.Errorf("%d: 줄 %+v", i, gs)
		}
		again := buttonsNamed(body, "다시 적용: 개발 포트")
		toasted := toastButtons(body)
		if len(again) == 0 || len(toasted) != 1 || toasted[0].name != "다시 적용" {
			t.Fatalf("%d: 다시 적용하는 단추가 없다: %+v", i, toasted)
		}
		// 알림의 단추와 줄의 단추를 번갈아 누른다.
		p := again[0]
		if i%2 == 1 {
			p = toasted[0]
		}
		body, _ = h.follow(p)
		if got := h.body(m.ID); got != "개발 서버는 4311 포트를 쓴다." {
			t.Fatalf("%d번째 다시 적용 뒤: %s", i, got)
		}
		if got := toastText(body); got != "다시 적용했습니다" {
			t.Errorf("%d: 알림 %q", i, got)
		}
		if len(toastButtons(body)) != 0 {
			t.Errorf("다시 적용한 알림에 단추가 있다: %s", toastBlock.FindString(body))
		}
	}
	// 웹에서 한 일은 원장에 웹의 것으로 남는다.
	lines := h.w.lines(h.who.User)
	if last := lines[0]; last.Channel != memory.ChannelWeb || last.Actor != memory.ActorUser {
		t.Errorf("원장의 줄: %s %s", last.Channel, last.Actor)
	}
}

func TestUndo_모두_되돌리고_모두_다시_적용하면_셋이_함께_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	old := h.save(h.session("s-0"), memory.KindFact, "옛 글", "옛 내용.", "")
	h.w.later(time.Hour)
	a := h.save(h.session("s-a"), memory.KindFact, "첫째", "첫째 글.", "")
	b := h.save(h.session("s-a"), memory.KindFact, "둘째", "둘째 글.", "")
	h.revise(h.session("s-a"), old.ID, "새 내용.")
	body := h.page("/changes")
	order := groupsShown(body)[0].Changes
	state := func() []string {
		return []string{h.w.memory(h.who.User, a.ID).State, h.w.memory(h.who.User, b.ID).State, h.body(old.ID)}
	}
	applied, reverted := state(), []string{memory.StateRemoved, memory.StateRemoved, "옛 내용."}
	both := func(step string) {
		t.Helper()
		body, _ = h.follow(one(t, body, "모두 되돌리기 3"))
		if got := state(); !slices.Equal(got, reverted) {
			t.Fatalf("%s 모두 되돌리기 뒤: %q", step, got)
		}
		if got := toastText(body); got != "3개를 되돌렸습니다" {
			t.Errorf("%s: 알림 %q", step, got)
		}
		if got := groupsShown(body)[0].Changes; !slices.Equal(got, order) {
			t.Errorf("%s: 차례가 바뀌었다 %v %v", step, got, order)
		}
		body, _ = h.follow(one(t, body, "모두 다시 적용"))
		if got := state(); !slices.Equal(got, applied) {
			t.Fatalf("%s 모두 다시 적용 뒤: %q", step, got)
		}
		if got := toastText(body); got != "3개를 다시 적용했습니다" {
			t.Errorf("%s: 알림 %q", step, got)
		}
	}
	both("처음")
	// 하나만 되돌렸다가 다시 적용한 뒤에 해도 같다.
	body, _ = h.follow(one(t, body, "되돌리기: 둘째"))
	if !strings.HasPrefix(one(t, body, "모두 되돌리기").name, "모두 되돌리기 2: ") {
		t.Errorf("따로 되돌린 뒤의 단추: %q", one(t, body, "모두 되돌리기").name)
	}
	body, _ = h.follow(one(t, body, "다시 적용: 둘째"))
	both("하나 뒤")
	// 따로 되돌린 것도 모두 다시 적용에 든다.
	body, _ = h.follow(one(t, body, "되돌리기: 둘째"))
	body, _ = h.follow(one(t, body, "모두 되돌리기 2"))
	body, _ = h.follow(one(t, body, "모두 다시 적용"))
	if got := state(); !slices.Equal(got, applied) {
		t.Errorf("따로 되돌린 것까지 다시 적용하지 않았다: %q", got)
	}
}

func TestUndo_뒤에_다시_바뀌었으면_때와_곳을_말하고_되살리는_단추로_된다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-0"), memory.KindFact, "개발 포트", "4300 포트를 쓴다.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), m.ID, "4310 포트를 쓴다.")
	h.save(h.session("s-a"), memory.KindFact, "곁의 것", "곁의 글.", "")
	body := h.page("/changes")
	all := one(t, body, "모두 되돌리기 2")
	h.w.later(time.Hour)
	h.revise(h.session("s-b"), m.ID, "4320 포트를 쓴다.")
	// 묶음 하나가 막히면 아무것도 바뀌지 않고, 막은 기억의 제목과 때를 보인다.
	refusal := h.refused(all, "되돌리지 못했습니다", "「개발 포트」", "오늘 ", "거실 노트북의 Claude Code", "다시 바뀌었습니다")
	restore := one(t, refusal, "버전 1로 되살리기")
	if len(buttonsNamed(refusal, "버전 1로 되살리기")) == 0 || !strings.Contains(refusal, "뒤에 바뀐 것 보기") {
		t.Errorf("다음에 할 일이 없다:\n%s", plainText(refusal))
	}
	// 거절의 화면은 그 기억을 연다.
	if !strings.Contains(refusal, `class="cols mem changes show-memory"`) {
		t.Errorf("막은 기억이 열려 있지 않다")
	}
	done, _ := h.follow(restore)
	if got := h.body(m.ID); got != "4300 포트를 쓴다." {
		t.Errorf("되살린 글 %q", got)
	}
	if got := toastText(done); got != "버전 1의 글로 되살렸습니다" {
		t.Errorf("알림 %q", got)
	}
}

// 끊겨 있던 컴퓨터의 쓰기는 서버에 늦게 닿는다. 거절의 글은 다른 화면처럼 그 글을 쓴 때를 말한다.
func TestUndo_늦게_온_변경으로_거절하면_닿은_때가_아니라_쓴_때를_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	id := h.seed("가")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), id, "고친 글이다.")
	h.save(h.session("s-a"), memory.KindFact, "곁의 것", "곁의 글.", "")
	all := one(t, h.page("/changes"), "모두 되돌리기 2")
	h.desk.sync()
	late := h.desk.make("memory_update", edit(id, "늦게 온 글이다."))
	h.w.later(3 * time.Hour)
	h.desk.send(late, time.Second)
	when := whenOf(h.page("/changes/" + h.w.lines(h.who.User)[0].ID + "/" + id))
	wrote := regexp.MustCompile(`^(.*? UTC)에 `).FindStringSubmatch(when)
	came := regexp.MustCompile(`서버에는 (.*? UTC)에 도착했습니다`).FindStringSubmatch(when)
	if wrote == nil || came == nil || wrote[1] == came[1] {
		t.Fatalf("제목 아래 %q", when)
	}
	said := alertText(h.refused(all, "다시 바뀌었습니다"))
	if !strings.Contains(said, wrote[1]+"에 ") || strings.Contains(said, came[1]) {
		t.Errorf("쓴 때 %q가 아니라 닿은 때 %q를 말한다: %q", wrote[1], came[1], said)
	}
}

func TestUndo_되돌리지_않는_때마다_까닭과_다음에_할_일을_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	// 이 변경으로 생긴 기억이 그 뒤에 바뀌었다: 되돌아갈 버전이 없다.
	t.Run("생긴_기억이_바뀌었다", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-a"), memory.KindFact, "새 기억", "처음 글.", "")
		body := h.page("/changes")
		h.w.later(time.Hour)
		h.revise(h.session("s-b"), m.ID, "나중 글.")
		got := h.refused(one(t, body, "되돌리기: 새 기억"), "「새 기억」", "되돌아갈 버전이 없습니다")
		if len(buttonsNamed(got, "버전 ")) != 0 || !strings.Contains(got, ">기억 열기</a>") {
			t.Errorf("다음에 할 일: %s", alertBlock.FindString(got))
		}
	})
	// 글은 그대로인데 다른 세션이 근거를 더했다.
	t.Run("다른_세션이_확인했다", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-0"), memory.KindRule, "배포 요일", "월요일에 배포한다.", "배포")
		h.w.later(time.Hour)
		h.revise(h.session("s-a"), m.ID, "화요일에 배포한다.")
		body := h.page("/changes")
		h.w.later(time.Hour)
		h.save(h.session("s-b"), memory.KindRule, "배포 요일", "화요일에 배포한다.", "배포")
		got := h.refused(one(t, body, "되돌리기: 배포 요일"), "다른 세션도 이 내용을 확인했습니다")
		if strings.Contains(alertText(got), "다시 바뀌었") {
			t.Errorf("다시 바뀌었다고 말한다: %s", alertText(got))
		}
		h.follow(one(t, got, "버전 1로 되살리기"))
		if got := h.body(m.ID); got != "월요일에 배포한다." {
			t.Errorf("되살린 글 %q", got)
		}
	})
	// 이미 앞의 글로 돌아와 있다.
	t.Run("이미_앞의_글", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-0"), memory.KindFact, "포트", "4300.", "")
		h.w.later(time.Hour)
		h.revise(h.session("s-a"), m.ID, "4310.")
		body := h.page("/changes")
		h.w.later(time.Hour)
		h.revise(h.session("s-b"), m.ID, "4300.")
		h.refused(one(t, body, "되돌리기: 포트"), "이미 앞의 글입니다")
	})
	// 화면을 연 뒤에 그 줄이 달라졌다.
	t.Run("그사이_바뀌었다", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
		body := h.page("/changes")
		h.revert(h.terminal(h.laptop), m.ID)
		h.w.later(time.Second)
		h.revert(h.terminal(h.laptop), m.ID) // 다시 적용: 글은 같고 사슬의 끝이 다르다
		got := h.refused(one(t, body, "되돌리기: 포트"), "그사이 바뀌었습니다")
		// 지금 화면의 단추는 된다.
		h.follow(one(t, got, "되돌리기: 포트"))
	})
	// through가 없어졌다.
	t.Run("through가_없다", func(t *testing.T) {
		h := newHistory(t)
		h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
		p := one(t, h.page("/changes"), "되돌리기: 포트")
		p.form.Set("through", "l-000000000000")
		h.refused(p, "그사이 바뀌었습니다")
	})
	// 서버의 시간대가 바뀌어 하루의 경계가 달라졌다.
	t.Run("시간대가_바뀌었다", func(t *testing.T) {
		h := newHistory(t)
		h.w.clock.t = time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC) // KST 23:00
		h.who.cookie = h.w.browser().login(h.who.Name, goodPassword)
		h.save(h.terminal(h.laptop), memory.KindFact, "밤의 것", "밤 글.", "")
		h.w.later(2 * time.Hour) // KST 1월 3일 01:00, UTC는 같은 날
		h.save(h.terminal(h.laptop), memory.KindFact, "새벽의 것", "새벽 글.", "")
		p := one(t, h.page("/changes"), "모두 되돌리기 2")
		h.w.clock.t = h.w.clock.t.In(time.FixedZone("KST", 9*3600))
		h.refused(p, "그사이 바뀌었습니다")
	})
	// 그 사이 완전히 지웠다.
	t.Run("완전히_지웠다", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-a"), memory.KindFact, "지울 것", "지울 글.", "")
		body := h.page("/changes")
		h.forget(m.ID)
		h.refused(one(t, body, "되돌리기: 지울 것"), "완전히 지운 기억")
	})
	// 다른 세션이 다시 적용했다.
	t.Run("다른_세션이_다시_적용했다", func(t *testing.T) {
		h := newHistory(t)
		m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
		h.save(h.session("s-a"), memory.KindFact, "곁", "곁 글.", "")
		h.revert(h.terminal(h.laptop), m.ID)
		p := one(t, h.page("/changes"), "모두 되돌리기")
		h.revert(h.session("s-b"), m.ID)
		h.refused(p, "그사이 바뀌었습니다")
	})
}

func TestUndo_화면을_연_뒤에_더한_변경은_되돌리지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	a := h.save(h.session("s-a"), memory.KindFact, "첫째", "첫째 글.", "")
	b := h.save(h.session("s-a"), memory.KindFact, "둘째", "둘째 글.", "")
	all := one(t, h.page("/changes"), "모두 되돌리기 2")
	h.w.later(time.Minute)
	c := h.save(h.session("s-a"), memory.KindFact, "셋째", "셋째 글.", "")
	third := h.firstChanges()[0]
	body, at := h.follow(all)
	// 알림은 누른 것과 누를 때 보던 것만 말한다: 그 뒤에 저장한 것은 지나친 것이 아니다.
	if got := toastText(body); !strings.Contains(got, "2개를 되돌렸습니다") || strings.Contains(got, "지나친") {
		t.Errorf("알림 %q", got)
	}
	// 첫 쪽은 지금의 것을 모두 보인다: 셋째의 줄과 그 한 줄만 남은 묶음 단추.
	if strings.Contains(at, "through=") || !strings.Contains(body, `data-changes="`+third) {
		t.Errorf("셋째가 보이지 않는다: %s", at)
	}
	var names []string
	for _, p := range buttonsNamed(body, "모두 ") {
		names = append(names, p.name)
	}
	if len(names) != 1 || !strings.HasPrefix(names[0], "모두 되돌리기 1") {
		t.Errorf("묶음의 단추 %q", names)
	}
	// 알림의 「다시 적용」은 누른 둘만 다룬다.
	again := h.press(toastButtons(body)[0])
	if got := toastText(h.page(again.Header().Get("Location"))); again.Code != 303 || !strings.Contains(got, "2개를 다시 적용했습니다") || strings.Contains(got, "지나친") {
		t.Errorf("다시 적용: %d %q", again.Code, got)
	}
	h.follow(one(t, h.page("/changes"), "되돌리기: 첫째"))
	h.follow(one(t, h.page("/changes"), "되돌리기: 둘째"))
	for id, want := range map[string]string{a.ID: memory.StateRemoved, b.ID: memory.StateRemoved, c.ID: memory.StateCurrent} {
		if got := h.w.memory(h.who.User, id).State; got != want {
			t.Errorf("%s: %s, 바라는 것 %s", id, got, want)
		}
	}
}

func TestUndo_화면을_연_뒤에_그_줄이_달라졌으면_아무것도_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	a := h.save(h.session("s-a"), memory.KindFact, "첫째", "첫째 글.", "")
	h.save(h.session("s-a"), memory.KindFact, "둘째", "둘째 글.", "")
	body := h.page("/changes")
	all, single := one(t, body, "모두 되돌리기 2"), one(t, body, "되돌리기: 첫째")
	who := h.terminal(h.laptop)
	// 다른 곳에서 하나를 되돌렸다: 묶음의 단추는 남은 하나만 되돌리지 않는다.
	h.w.later(time.Minute)
	h.revert(who, a.ID)
	h.refused(all, "그사이 바뀌었습니다")
	// 다시 적용해 글이 같아져도 본 것과 다른 사슬이다.
	h.w.later(time.Minute)
	h.revert(who, a.ID)
	h.refused(single, "그사이 바뀌었습니다")
	h.refused(all, "그사이 바뀌었습니다")
}

func TestUndo_두_번_누르면_한_번만_적용되고_둘째는_이미_되돌렸다고_한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindFact, "첫째", "첫째 글.", "")
	h.save(h.session("s-a"), memory.KindFact, "둘째", "둘째 글.", "")
	h.save(h.session("s-b"), memory.KindFact, "셋째", "셋째 글.", "")
	body := h.page("/changes")
	for _, name := range []string{"되돌리기: 셋째", "모두 되돌리기 2"} {
		p := one(t, body, name)
		first, _ := h.follow(p)
		was, lines := h.kept(), len(h.w.lines(h.who.User))
		second, at := h.follow(p)
		if !maps.Equal(h.kept(), was) || len(h.w.lines(h.who.User)) != lines {
			t.Errorf("%s: 두 번 적용했다", name)
		}
		if got := toastText(second); got != "이미 되돌렸습니다" {
			t.Errorf("%s: 둘째의 알림 %q (%s), 첫째 %q", name, got, at, toastText(first))
		}
		if alertBlock.MatchString(second) {
			t.Errorf("%s: 오류로 보인다", name)
		}
	}
	// 터미널에서 이미 되돌린 것을 눌러도 같다.
	m := h.save(h.session("s-c"), memory.KindFact, "넷째", "넷째 글.", "")
	p := one(t, h.page("/changes"), "되돌리기: 넷째")
	h.revert(h.terminal(h.laptop), m.ID)
	if got := toastText(first(h.follow(p))); got != "이미 되돌렸습니다" {
		t.Errorf("터미널 뒤의 알림 %q", got)
	}
}

func first(a, _ string) string { return a }

// 이미 된 것을 또 누르면 묶음의 첫 변경이 목록에 없거나 지워졌어도, 지나친 것이 남았어도 「이미 되돌렸습니다」다.
func TestUndo_묶음을_두_번_누르면_늘_이미_되돌렸다고_한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	twice := func(h *history, t *testing.T, path, name string) {
		t.Helper()
		p := one(t, h.page(path), name)
		h.follow(p)
		was := h.kept()
		body, at := h.follow(p)
		if !maps.Equal(h.kept(), was) {
			t.Errorf("두 번 적용했다")
		}
		if got := toastText(body); got != "이미 되돌렸습니다" {
			t.Errorf("둘째의 알림 %q (%s)", got, at)
		}
	}
	// saved are two memories of an earlier day, for the group to edit.
	saved := func(h *history) (a, b memory.Memory) {
		a = h.save(h.session("s-0"), memory.KindFact, "가", "가의 처음.", "")
		b = h.save(h.session("s-0"), memory.KindFact, "나", "나의 처음.", "")
		h.w.later(48 * time.Hour)
		return a, b
	}
	t.Run("첫 변경이 거르기에 빠졌다", func(t *testing.T) {
		h := newHistory(t)
		a, b := saved(h)
		h.revise(h.session("s-a"), a.ID, "가의 고침.")
		h.revise(h.session("s-a"), b.ID, "나의 고침.")
		h.save(h.session("s-a"), memory.KindFact, "새 것", "새 글.", "") // 묶음의 단추는 가장 새 변경의 길로 간다
		twice(h, t, "/changes?type=edited", "모두 되돌리기 2")
	})
	t.Run("첫 변경의 기억을 완전히 지웠다", func(t *testing.T) {
		h := newHistory(t)
		h.save(h.session("s-a"), memory.KindFact, "다", "다 글.", "")
		h.save(h.session("s-a"), memory.KindFact, "라", "라 글.", "")
		gone := h.save(h.session("s-a"), memory.KindFact, "지울 것", "지울 글.", "")
		h.forget(gone.ID)
		twice(h, t, "/changes", "모두 되돌리기 2")
	})
	// 지나친 것은 살아 있어 둘째에는 남은 것이 있다: 누르기 전의 원장으로 다시 견준다.
	t.Run("지나친 것이 남았다", func(t *testing.T) {
		h := newHistory(t)
		a, b := saved(h)
		h.revise(h.session("s-a"), a.ID, "가의 고침.")
		h.revise(h.session("s-a"), b.ID, "나의 고침.")
		h.save(h.session("s-a"), memory.KindFact, "바", "바 글.", "")
		h.revise(h.session("s-b"), a.ID, "가의 처음.")
		twice(h, t, "/changes", "모두 되돌리기 3") // 첫 누름이 두 줄을 적는다: 둘 다 빼야 누르기 전이다
	})
	t.Run("따로 되돌린 줄이 있고 지나친 것이 남았다", func(t *testing.T) {
		h := newHistory(t)
		a, b := saved(h)
		h.revise(h.session("s-a"), a.ID, "가의 고침.")
		h.revise(h.session("s-a"), b.ID, "나의 고침.")
		h.save(h.session("s-a"), memory.KindFact, "마", "마 글.", "")
		h.revise(h.session("s-b"), a.ID, "가의 처음.")
		h.follow(one(t, h.page("/changes"), "되돌리기: 마"))
		twice(h, t, "/changes", "모두 되돌리기 2")
	})
	// 둘째가 원장을 읽은 뒤에 첫째가 쓴다.
	t.Run("동시에 두 번", func(t *testing.T) {
		h := newHistory(t)
		a, b := saved(h)
		h.revise(h.session("s-a"), a.ID, "가의 고침.")
		h.revise(h.session("s-a"), b.ID, "나의 고침.")
		h.revise(h.session("s-b"), a.ID, "가의 처음.")
		p := one(t, h.page("/changes"), "모두 되돌리기 2")
		pressed := 0
		pressRead = func() {
			if pressed++; pressed == 1 {
				if got := h.press(p); got.Code != http.StatusSeeOther {
					t.Fatalf("첫째: %d", got.Code)
				}
			}
		}
		body, _ := h.follow(p)
		pressRead = nil
		if pressed != 2 {
			t.Fatalf("누른 것 %d번", pressed)
		}
		if got := toastText(body); got != "이미 되돌렸습니다" {
			t.Errorf("둘째의 알림 %q", got)
		}
	})
}

// 알림의 「다시 적용」은 방금 한 일만 되돌린다. 묶음 머리의 것은 따로 되돌린 것까지다.
func TestUndo_알림의_다시_적용은_방금_되돌린_것만_돌려놓는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	var ids []string
	for _, name := range []string{"하나", "둘", "셋", "넷"} {
		ids = append(ids, h.save(h.session("s-a"), memory.KindFact, name, name+" 글.", "").ID)
	}
	states := func() (out []string) {
		for _, id := range ids {
			out = append(out, h.w.memory(h.who.User, id).State)
		}
		return out
	}
	h.revert(h.terminal(h.laptop), ids[0])
	h.follow(one(t, h.page("/changes"), "되돌리기: 둘"))
	was := states()
	body, _ := h.follow(one(t, h.page("/changes"), "모두 되돌리기 2"))
	if got := toastText(body); got != "2개를 되돌렸습니다" {
		t.Errorf("알림 %q", got)
	}
	again := toasted(t, body, "다시 적용")
	body, _ = h.follow(again)
	if got := states(); !slices.Equal(got, was) {
		t.Errorf("방금 한 것만 돌아와야 한다: %q, 누르기 전 %q", got, was)
	}
	if got := toastText(body); got != "2개를 다시 적용했습니다" {
		t.Errorf("다시 적용의 알림 %q", got)
	}
	body, _ = h.follow(again)
	if got := toastText(body); got != "이미 다시 적용했습니다" {
		t.Errorf("둘째의 알림 %q", got)
	}
}

func TestUndo_지나친_것은_스물이_넘어도_알림에_적고_단추에서_뺀다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	var ids []string
	for i := range 23 {
		ids = append(ids, h.save(h.session("s-0"), memory.KindFact, fmt.Sprintf("기억 %d", i), fmt.Sprintf("%d의 처음.", i), "").ID)
	}
	h.w.later(48 * time.Hour)
	for i, id := range ids {
		h.revise(h.session("s-a"), id, fmt.Sprintf("%d의 고침.", i))
	}
	for i, id := range ids[1:] {
		h.revise(h.session("s-b"), id, fmt.Sprintf("%d의 처음.", i+1))
	}
	all := one(t, h.page("/changes"), "모두 되돌리기 23")
	body, at := h.follow(all)
	if got := toastText(body); got != "1개를 되돌렸습니다. 이미 앞의 글이라 지나친 변경 22개" {
		t.Errorf("알림 %q (%s)", got, at)
	}
	// 지나친 22개만 살아 있는 묶음에는 다시 되돌릴 것이 없다.
	for _, p := range buttonsByID(body, all.id) {
		if strings.HasPrefix(p.name, "모두 되돌리기") {
			t.Errorf("지나친 것을 세는 단추 %q", p.name)
		}
	}
	back := toasted(t, body, "다시 적용")
	h.follow(back)
	if got := h.body(ids[0]); got != "0의 고침." {
		t.Errorf("다시 적용 뒤 %q", got)
	}
}

func TestUndo_알림은_방금_한_일에만_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	id := h.firstChanges()[0]
	// 남이 만든 링크: 아무 일도 없었다.
	for _, query := range []string{"done=undo&at=" + id, "done=redo&at=" + id, "done=undo&at=" + id + "&all=1&n=99",
		"done=restore&at=" + id + "&v=1", "done=keep&at=" + id, "done=take&at=" + id, "done=undo&at=l-000000000000", "done=맘대로&at=" + id,
		"done=undo&at=" + id + "&passed=" + id + "&n=0&text=%3Cb%3E거짓%3C%2Fb%3E"} {
		body := h.page("/changes?" + query)
		if got := toastText(body); got != "" || strings.Contains(body, "거짓") {
			t.Errorf("%s: 알림 %q", query, got)
		}
		if got := toastText(h.page("/memories/" + m.ID + "?" + query)); got != "" {
			t.Errorf("기억의 화면 %s: 알림 %q", query, got)
		}
	}
	// 남이 만든 링크는 단추를 줄이지도 못한다.
	h.save(h.session("s-a"), memory.KindFact, "곳", "서울.", "")
	names := func(path string) (out []string) {
		for _, p := range pressables(h.page(path)) {
			out = append(out, p.name)
		}
		return out
	}
	crafted := "/changes?done=undo&all=1&at=" + id + "&passed=" + id + "&wrote=" + id + "," + id
	for _, path := range []string{crafted, crafted + "&again=1"} {
		if got, want := names(path), names("/changes"); !slices.Equal(got, want) {
			t.Errorf("%s: 링크가 단추를 바꿨다: %q, 원래 %q", path, got, want)
		}
	}
	// 방금 한 것은 나오고, 한참 뒤에 다시 열면 나오지 않는다.
	body, at := h.follow(one(t, h.page("/changes"), "되돌리기: 포트"))
	if toastText(body) != "되돌렸습니다" {
		t.Fatalf("알림 %q (%s)", toastText(body), at)
	}
	// 웹의 줄에서 터미널의 줄까지를 한 누름이라고 한 링크는 거짓이다.
	u, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	web, _, _ := strings.Cut(u.Query().Get("wrote"), ",")
	other := h.save(h.session("s-a"), memory.KindFact, "터미널", "터미널 글.", "")
	h.revert(h.terminal(h.laptop), other.ID)
	var terminal string
	h.write(func(st *memory.Store) error {
		lines, err := st.LedgerAbout(other.ID) // 새것부터다
		terminal = lines[0].ID
		return err
	})
	query := u.Query()
	query.Set("all", "1")
	query.Set("wrote", web+","+terminal)
	if got := toastText(h.page("/changes?" + query.Encode())); got != "" {
		t.Errorf("터미널의 줄까지 실은 링크의 알림 %q", got)
	}
	h.w.later(time.Minute)
	if got := toastText(h.page(at)); got != "" {
		t.Errorf("1분 뒤의 알림 %q", got)
	}
}

// 두 번 누른 화면의 「이미」도 새로 고침에 계속 남지 않는다.
func TestUndo_이미_되돌렸다는_알림도_방금_누른_것에만_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	p := one(t, h.page("/changes"), "되돌리기: 포트")
	h.follow(p)
	body, at := h.follow(p)
	if got := toastText(body); got != "이미 되돌렸습니다" {
		t.Fatalf("알림 %q", got)
	}
	h.w.later(time.Minute)
	if got := toastText(h.page(at)); got != "" {
		t.Errorf("1분 뒤의 알림 %q (%s)", got, at)
	}
}

// 스크립트는 답의 화면이 어느 주소의 것인지 알아야 한다: 막은 기억을 연 거절은 누른 화면의 주소가 아니다. 안 그러면 좁은 화면의
// 목록에서 누른 사람에게 까닭이 가려진 칸에 놓인다.
func TestUndo_거절한_화면의_주소를_스크립트에_알려_준다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-0"), memory.KindFact, "개발 포트", "4300 포트를 쓴다.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), m.ID, "4310 포트를 쓴다.")
	blocked := one(t, h.page("/changes"), "되돌리기: 개발 포트")
	first := strings.Split(blocked.action, "/")[2]
	h.revise(h.session("s-b"), m.ID, "4320 포트를 쓴다.")
	got := h.press(blocked)
	if want := "/changes/" + first + "/" + m.ID; got.Code != http.StatusConflict || got.Header().Get("Content-Location") != want {
		t.Errorf("막은 기억: %d %q, 바라는 것 %q", got.Code, got.Header().Get("Content-Location"), want)
	}
	// 기억을 열지 않는 거절은 보던 화면 그대로다.
	stale := one(t, h.page("/changes"), "되돌리기: 개발 포트")
	stale.form.Set("seen", "x")
	if got := h.press(stale); got.Code != http.StatusConflict || got.Header().Get("Content-Location") != "/changes" {
		t.Errorf("보던 화면: %d %q", got.Code, got.Header().Get("Content-Location"))
	}
}

func TestUndo_누른_단추의_자리에는_같은_id의_단추가_온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "개발 포트", "개발 서버는 4310 포트를 쓴다.", "")
	h.save(h.session("s-a"), memory.KindFact, "시험 포트", "시험 서버는 4320 포트를 쓴다.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-b"), m.ID, "개발 서버는 4311 포트를 쓴다.")
	h.w.later(time.Hour) // 맨 위의 묶음: 모두 되돌릴 수 있다
	h.save(h.session("s-c"), memory.KindFact, "배포 날", "배포는 금요일에 한다.", "")
	h.save(h.session("s-c"), memory.KindFact, "배포 곳", "배포는 서울에 한다.", "")
	for at, names := range map[string][]string{
		"/changes":          {"되돌리기: 개발 포트", "모두 되돌리기"},
		"/memories/" + m.ID: {"마지막 변경 되돌리기"},
	} {
		for _, name := range names {
			body := h.page(at)
			promised(t, at, body)
			p := one(t, body, name)
			after, _ := h.follow(p)
			again := buttonsByID(after, p.id)
			if len(again) != 1 || !strings.Contains(again[0].name, "다시 적용") {
				t.Fatalf("%s의 %q(%s) 뒤: %+v", at, name, p.id, again)
			}
			h.follow(again[0])
		}
	}
}

func TestUndo_쓴_뒤에는_보던_화면으로_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	for i := range 12 {
		h.save(h.session("s-a"), memory.KindFact, "사실 "+string(rune('가'+i)), "글 "+string(rune('가'+i))+".", "")
	}
	body := h.page("/changes?type=saved")
	// 접힌 묶음의 줄을 누르면 접힌 것이 열린 채로 돌아온다.
	rest := body[strings.Index(body, `<details class="rest">`):]
	p := pressablesIn(body, rest)[0]
	got := h.press(p)
	at := got.Header().Get("Location")
	u, err := url.Parse(at)
	// 첫 쪽으로는 through 없이 돌아온다: 그 사이의 것도 보인다.
	if got.Code != 303 || err != nil || u.Path != "/changes" || u.Query().Get("type") != "saved" || u.Query().Get("through") != "" {
		t.Fatalf("%d %q", got.Code, at)
	}
	if !strings.Contains(h.page(at), `<details class="rest" open>`) {
		t.Errorf("접힌 것이 닫혔다: %s", at)
	}
	// 연 기억이 있는 화면에서는 그 화면으로 돌아온다.
	href := hrefs(rowHref, h.page("/changes"))[0]
	open := one(t, h.page(href), "이 변경 되돌리기")
	at = h.press(open).Header().Get("Location")
	if !strings.HasPrefix(at, strings.Split(href, "?")[0]) {
		t.Errorf("%q에서 누르고 %q로 갔다", href, at)
	}
	// 뒤쪽 쪽으로는 through를 둔 채 돌아온다: 빼면 쪽의 줄이 밀린다.
	for i := range groupsPerPage {
		h.save(h.session(fmt.Sprintf("s-%d", i)), memory.KindFact, fmt.Sprintf("뒤 %d", i), fmt.Sprintf("뒤 %d 글.", i), "")
	}
	first := h.page("/changes")
	older := regexp.MustCompile(`href="(/changes\?[^"]*after=[^"]*)"`).FindStringSubmatch(first)
	if older == nil {
		t.Fatal("다음 쪽이 없다")
	}
	page := html.UnescapeString(older[1])
	at = h.press(one(t, h.page(page), "되돌리기: ")).Header().Get("Location")
	if u, err = url.Parse(at); err != nil || u.Query().Get("after") == "" || u.Query().Get("through") == "" {
		t.Errorf("%q에서 누르고 %q로 갔다", page, at)
	}
	// 아는 꼴이 아닌 주소로는 보내지 않는다.
	open = one(t, h.page("/changes"), "되돌리기: ")
	open.form.Set("back", "https://example.com/changes")
	if at = h.press(open).Header().Get("Location"); !strings.HasPrefix(at, "/changes?") {
		t.Errorf("돌아갈 주소 %q", at)
	}
}

func TestUndo_묶음에_변경이_더해져도_편_것과_모두_되돌리기의_id는_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	for i := range 12 {
		h.save(h.session("s-a"), memory.KindFact, fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 글.", i), "")
	}
	body := h.page("/changes")
	all := one(t, body, "모두 되돌리기")
	rest := pressablesIn(body, body[strings.Index(body, `<details class="rest">`):])[0]
	h.save(h.session("s-a"), memory.KindFact, "더한 것", "더한 글.", "")
	after, at := h.follow(rest) // 첫 쪽으로는 through 없이 돌아온다
	if !strings.Contains(plainText(after), "더한 것") {
		t.Fatalf("%q에 더한 것이 없다", at)
	}
	if !strings.Contains(after, `<details class="rest" open>`) {
		t.Errorf("펴 둔 것이 닫혔다: %s", at)
	}
	if got := buttonsByID(after, all.id); len(got) != 1 {
		t.Errorf("단추 %s가 %d개", all.id, len(got))
	}
}

func TestUndo_다른_계정의_화면에서_보낸_쓰기는_모두_아무것도_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	h.save(h.session("s-a"), memory.KindFact, "곁", "곁 글.", "")
	h.revise(h.session("s-a"), m.ID, "4310.")
	split := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(split, "7일 둔다."), edit(split, "30일 둔다."))
	changes, memoryPage, splitPage := h.page("/changes"), h.page("/memories/"+m.ID), h.page("/changes?split="+split)
	other := h.w.someone("민수")
	h.w.imports(other, fact("남의 것"))
	theirs := h.w.memoryRows(other.User)
	forms := []pressable{
		one(t, changes, "되돌리기: "), one(t, changes, "모두 되돌리기"), one(t, memoryPage, "마지막 변경 되돌리기"),
		one(t, memoryPage, "되살리기: "), one(t, splitPage, "이 글 그대로 두기"), one(t, splitPage, "이 글로 바꾸기"),
	}
	// 다시 적용은 되돌린 것이 있어야 있다.
	forms = append(forms, one(t, first(h.follow(one(t, changes, "되돌리기: 곁"))), "다시 적용: 곁"))
	was := h.kept()
	for _, p := range forms {
		got := h.w.browser().post(p.action, other.cookie, p.form)
		if got.Code != http.StatusConflict || !strings.Contains(alertText(got.Body.String()), "다른 계정") {
			t.Errorf("%s: %d %q", p.action, got.Code, alertText(got.Body.String()))
		}
		if len(buttonsByID(got.Body.String(), "refused-")) != 0 {
			t.Errorf("%s: 거절에 단추가 있다", p.action)
		}
	}
	if !maps.Equal(h.kept(), was) || !maps.Equal(h.w.memoryRows(other.User), theirs) {
		t.Errorf("바뀌었다")
	}
}

func TestUndo_다른_사이트에서_온_요청은_아무것도_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	h.revise(h.session("s-a"), m.ID, "4310.")
	forms := pressables(h.page("/memories/" + m.ID))
	was := h.kept()
	for _, p := range append(forms, pressables(h.page("/changes"))...) {
		got := h.w.browser().do(ask{method: "POST", path: p.action, cookie: h.who.cookie, form: p.form,
			change: func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }})
		if got.Code != http.StatusForbidden {
			t.Errorf("%s: %d", p.action, got.Code)
		}
	}
	if len(forms) < 2 || !maps.Equal(h.kept(), was) {
		t.Errorf("단추 %d개", len(forms))
	}
}

func TestUndo_로그인이_끝났으면_다시_로그인해도_저절로_실행되지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	p := one(t, h.page("/changes?type=saved"), "되돌리기: 포트")
	ended := h.who.cookie
	h.w.browser().post("/logout", ended, nil)
	was := h.kept()
	got := h.w.browser().post(p.action, ended, p.form)
	at, err := url.Parse(got.Header().Get("Location"))
	if got.Code != 303 || err != nil || at.Path != "/login" || at.Query().Get("notice") != "ended" {
		t.Fatalf("%d %q", got.Code, got.Header().Get("Location"))
	}
	next := at.Query().Get("next")
	if !strings.HasPrefix(next, "/changes?") || !strings.Contains(next, "type=saved") {
		t.Fatalf("돌아올 곳 %q", next)
	}
	// 스크립트의 요청은 401이다.
	script := h.w.browser().do(ask{method: "POST", path: p.action, cookie: ended, form: p.form,
		change: func(r *http.Request) { r.Header.Set(scriptHeader, "1") }})
	if script.Code != http.StatusUnauthorized {
		t.Errorf("스크립트의 요청: %d", script.Code)
	}
	in := h.w.browser().post("/login", nil, url.Values{"user": {h.who.Name}, "password": {goodPassword}, "next": {next}})
	if in.Code != 303 || in.Header().Get("Location") != next {
		t.Fatalf("로그인: %d %q", in.Code, in.Header().Get("Location"))
	}
	h.who.cookie = sessionCookie(in)
	body := h.page(next)
	if !maps.Equal(h.kept(), was) || toastText(body) != "" || h.w.memory(h.who.User, m.ID).State != memory.StateCurrent {
		t.Errorf("저절로 실행됐다: %q", toastText(body))
	}
	// 문을 지난 뒤에 끝난 로그인도 쓰기가 다시 본다.
	again := one(t, h.page("/changes?type=saved"), "되돌리기: 포트")
	h.w.server.spaces.session = func(string) (User, error) { return User{}, ErrNoSession }
	if got := h.press(again); got.Code != 303 || !strings.HasPrefix(got.Header().Get("Location"), "/login?") || !maps.Equal(h.kept(), was) {
		t.Errorf("문 뒤에 끝난 로그인: %d %q", got.Code, got.Header().Get("Location"))
	}
	h.w.server.spaces.session = h.w.accounts.Session
	// 중지된 계정도 같다. 마지막 관리자는 중지할 수 없어 관리자를 하나 더 둔다.
	if err := h.w.accounts.SetAdmin(h.w.someone("민수").ID, true); err != nil {
		t.Fatal(err)
	}
	if err := h.w.accounts.SetDisabled(h.who.ID, true); err != nil {
		t.Fatal(err)
	}
	stopped := h.w.browser().post(p.action, h.who.cookie, p.form)
	if stopped.Code != 303 || !strings.HasPrefix(stopped.Header().Get("Location"), "/login") || !maps.Equal(h.kept(), was) {
		t.Errorf("중지된 계정: %d %q", stopped.Code, stopped.Header().Get("Location"))
	}
}

func TestUndo_용량이나_디스크가_모자라면_열_때부터_까닭이_보이고_단추가_꺼진다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for name, c := range map[string]struct {
		short func(w *web)
		want  string
	}{
		"용량":  {func(w *web) { w.limited(1) }, "저장 공간이 차서"},
		"디스크": {func(w *web) { w.disk(leastFree - 1) }, "디스크에 빈자리가 모자라"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
			h.revise(h.session("s-a"), m.ID, "4310.")
			split := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
			h.late(edit(split, "7일 둔다."), edit(split, "30일 둔다."))
			c.short(h.w)
			var forms []pressable
			for _, path := range []string{"/changes", "/memories/" + m.ID, "/changes?split=" + split, "/memories"} {
				body := h.page(path)
				if !strings.Contains(plainText(body), c.want) {
					t.Errorf("%s: 까닭이 없다:\n%s", path, plainText(body))
				}
				for _, p := range pressables(body) {
					if !p.off {
						t.Errorf("%s: 켜진 단추 %q", path, p.name)
					}
					forms = append(forms, p)
				}
			}
			if len(forms) < 5 {
				t.Fatalf("단추 %d개", len(forms))
			}
			was := h.kept()
			for _, p := range forms {
				got := h.press(p)
				if got.Code != http.StatusConflict || !strings.Contains(alertText(got.Body.String()), "아무것도 바꾸지 않았습니다") {
					t.Errorf("%s: %d %q", p.action, got.Code, alertText(got.Body.String()))
				}
			}
			if !maps.Equal(h.kept(), was) {
				t.Errorf("바뀌었다")
			}
		})
	}
}

func TestUndo_배우는_정리의_줄에는_단추가_없고_직접_보내도_거절된다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	a := h.save(h.session("s-a"), memory.KindFact, "알림 하나", "1시에 보낸다.", "")
	b := h.save(h.session("s-a"), memory.KindFact, "알림 둘", "2시에 보낸다.", "")
	h.w.later(48 * time.Hour)
	h.laptop.learned(h.laptop.report(h.laptop.at(), memory.LearnItem{Kind: memory.LearnMerge, MemoryID: a.ID, Absorb: []string{b.ID}}))
	body := h.page("/changes")
	learned := groupBlock.FindString(body)
	forms := pressablesIn(body, learned)
	if len(forms) != 1 || !strings.HasPrefix(forms[0].name, "모두 되돌리기 1: ") {
		t.Fatalf("정리의 단추: %+v", forms)
	}
	// 마지막 변경이 정리인 기억의 화면에도 「마지막 변경 되돌리기」가 없다.
	if found := buttonsNamed(h.page("/memories/"+b.ID), "마지막 변경"); len(found) != 0 {
		t.Errorf("마지막 변경의 단추: %+v", found)
	}
	direct := forms[0]
	direct.form = maps.Clone(direct.form)
	direct.form.Del("all")
	h.refused(direct, "모두 되돌리기")
	h.follow(forms[0])
	if got := h.w.memory(h.who.User, b.ID).State; got != memory.StateCurrent {
		t.Errorf("묶음째 되돌린 뒤: %s", got)
	}
}

func TestUndo_함께_움직이는_줄_하나를_누르면_모두_움직인다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	a := h.save(h.session("s-0"), memory.KindRule, "규칙 가", "처음 가.", "가").ID
	b := h.save(h.session("s-0"), memory.KindRule, "규칙 나", "처음 나.", "나").ID
	h.w.later(time.Hour)
	for _, args := range []map[string]any{edit(a, "고친 가."), edit(b, "고친 나.")} {
		if out := h.on("memory_update", args); out.Error != nil {
			t.Fatal(out.Error.Message)
		}
	}
	// 끊겨 있던 컴퓨터의 세션 되돌리기 하나가 두 변경을 함께 되돌린다. 도구 호출의 세션은 모두 s-1이다.
	h.desk.sync()
	in := h.desk.make("memory_revert", map[string]any{"session": "s-1"})
	h.w.later(time.Hour)
	if out := h.desk.send(in, time.Second); out.Error != nil {
		t.Fatal(out.Error.Message)
	}
	if h.body(a) != "처음 가." || h.body(b) != "처음 나." {
		t.Fatalf("되돌려지지 않았다: %q %q", h.body(a), h.body(b))
	}
	body := h.page("/changes")
	rows := buttonsNamed(body, "다시 적용: 규칙")
	if len(rows) != 2 || !strings.Contains(plainText(body), "함께 되돌리는 변경 2개") {
		t.Fatalf("단추 %+v\n%s", rows, plainText(body))
	}
	body, _ = h.follow(rows[0])
	if h.body(a) != "고친 가." || h.body(b) != "고친 나." {
		t.Errorf("함께 움직이지 않았다: %q %q", h.body(a), h.body(b))
	}
	h.follow(buttonsNamed(body, "되돌리기: 규칙")[1])
	if h.body(a) != "처음 가." || h.body(b) != "처음 나." {
		t.Errorf("함께 되돌려지지 않았다: %q %q", h.body(a), h.body(b))
	}
}

func TestUndo_기억_하나의_마지막_변경을_되돌린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), m.ID, "4310.")
	body, at := h.follow(one(t, h.page("/memories/"+m.ID), "마지막 변경 되돌리기"))
	if !strings.HasPrefix(at, "/memories/"+m.ID+"?") || h.body(m.ID) != "4300." || toastText(body) != "되돌렸습니다" {
		t.Fatalf("%s %q %q", at, h.body(m.ID), toastText(body))
	}
	body, _ = h.follow(toasted(t, body, "다시 적용"))
	if h.body(m.ID) != "4310." || toastText(body) != "다시 적용했습니다" {
		t.Errorf("%q %q", h.body(m.ID), toastText(body))
	}
}

func TestUndo_기억_화면의_마지막_변경은_그_기억이_바뀐_변경만_되돌린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	ga := h.save(h.session("s-a"), memory.KindFact, "가", "가 글.", "")
	na := h.saveLinked(h.session("s-b"), "나 글.", ga.ID)
	was := h.w.memory(h.who.User, ga.ID).Version
	lines := h.firstChanges()
	if got := h.paneChange(na.ID); got != lines[0] {
		t.Errorf("나의 단추는 %s, 바라는 것 나의 저장 %s", got, lines[0])
	}
	if got := h.paneChange(ga.ID); got != lines[1] {
		t.Errorf("가의 단추는 %s, 바라는 것 가의 저장 %s", got, lines[1])
	}
	p := one(t, h.page("/memories/"+ga.ID), "마지막 변경 되돌리기")
	h.follow(p)
	if m := h.w.memory(h.who.User, na.ID); m.State != memory.StateCurrent {
		t.Errorf("가의 화면에서 눌렀는데 나가 %s", m.State)
	}
	if m := h.w.memory(h.who.User, ga.ID); m.Version == was {
		t.Errorf("가가 그대로다: %d", m.Version)
	}
}

func TestUndo_다른_기억도_함께_바뀌는_마지막_변경은_단추가_그렇게_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	old := h.save(h.session("s-a"), memory.KindDecision, "옛 날", "배포는 금요일이다.", "배포")
	young := h.save(h.session("s-b"), memory.KindDecision, "새 날", "배포는 목요일이다.", "배포")
	for _, id := range []string{old.ID, young.ID} {
		p := one(t, h.page("/memories/"+id), "마지막 변경 함께 되돌리기")
		if !strings.Contains(p.name, "다른 기억 1개") {
			t.Errorf("단추의 이름 %q", p.name)
		}
	}
	body, _ := h.follow(one(t, h.page("/memories/"+young.ID), "마지막 변경 함께 되돌리기"))
	if m := h.w.memory(h.who.User, old.ID); m.State != memory.StateCurrent {
		t.Errorf("옛 기억이 %s", m.State)
	}
	one(t, body, "함께 다시 적용")
	// 혼자 바뀌는 변경에는 붙지 않는다.
	alone := h.save(h.session("s-c"), memory.KindFact, "홀로", "홀로 글.", "")
	if p := one(t, h.page("/memories/"+alone.ID), "마지막 변경"); p.name != "마지막 변경 되돌리기" {
		t.Errorf("혼자인 단추의 이름 %q", p.name)
	}
}

func TestUndo_묶음의_단추_이름에는_묶음의_머리글이_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	for i, session := range []string{"s-a", "s-b"} {
		for j := range 2 {
			h.save(h.session(session), memory.KindFact, fmt.Sprintf("%d-%d", i, j), fmt.Sprintf("%d번 묶음의 %d번 글.", i, j), "")
		}
		h.w.later(time.Hour)
	}
	found := buttonsByID(h.page("/changes"), "all-")
	if len(found) != 2 || found[0].name == found[1].name {
		t.Fatalf("묶음의 단추: %+v", found)
	}
	for _, p := range found {
		if !strings.HasPrefix(p.name, "모두 되돌리기 2: ") || !strings.Contains(p.name, "Claude Code") {
			t.Errorf("이름 %q", p.name)
		}
	}
}

func TestRestore_첫_버전을_되살리면_넷째_버전이_생기고_되돌리기로_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	h.revise(h.session("s-a"), m.ID, "4310.")
	h.revise(h.session("s-a"), m.ID, "4320.")
	page := h.page("/memories/" + m.ID)
	buttons := buttonsNamed(page, "되살리기: ")
	if len(buttons) != 2 || buttons[0].name != "되살리기: 버전 2" || buttons[1].name != "되살리기: 버전 1" {
		t.Fatalf("%+v", buttons)
	}
	body, _ := h.follow(buttons[1])
	if got := h.w.memory(h.who.User, m.ID); got.Version != 4 || got.Body != "4300." {
		t.Fatalf("%d %q", got.Version, got.Body)
	}
	if !strings.Contains(plainText(body), "버전 4") || toastText(body) != "버전 1의 글로 되살렸습니다" {
		t.Errorf("알림 %q", toastText(body))
	}
	h.follow(toasted(t, body, "되돌리기"))
	if got := h.body(m.ID); got != "4320." {
		t.Errorf("되돌린 뒤 %q", got)
	}
	// 웹에서 한 변경은 「바뀐 것」에 웹의 묶음으로 나온다.
	if gs := groupsShown(h.page("/changes")); gs[0].Who != "내가 웹에서" {
		t.Errorf("머리 %q", gs[0].Who)
	}
}

func TestRestore_치운_기억은_돌아오고_그_주제의_기억이_대체되면_그렇게_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	old := h.save(h.session("s-a"), memory.KindRule, "배포는 월요일", "월요일에 배포한다.", "배포 요일")
	h.write(func(st *memory.Store) error {
		state := memory.StateRemoved
		_, err := st.Update(memory.UpdateInput{ID: old.ID, State: &state, Reason: "낡았다", Action: state, Who: h.terminal(h.laptop)})
		return err
	})
	now := h.save(h.session("s-b"), memory.KindRule, "배포는 화요일", "화요일에 배포한다.", "배포 요일")
	body, _ := h.follow(one(t, h.page("/memories/"+old.ID), "되살리기: 버전 1"))
	if got := h.w.memory(h.who.User, old.ID).State; got != memory.StateCurrent {
		t.Fatalf("%s", got)
	}
	if got := h.w.memory(h.who.User, now.ID); got.State != memory.StateSuperseded || got.SupersededBy != old.ID {
		t.Errorf("자리의 기억: %s %s", got.State, got.SupersededBy)
	}
	if got := toastText(body); !strings.Contains(got, "「배포는 화요일」 기억은 대체됐습니다") {
		t.Errorf("알림 %q", got)
	}
}

func TestRestore_연_뒤에_바뀌었거나_지운_기억은_되살리지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "4300.", "")
	h.revise(h.session("s-a"), m.ID, "4310.")
	p := one(t, h.page("/memories/"+m.ID), "되살리기: 버전 1")
	h.revise(h.session("s-b"), m.ID, "4320.")
	body := h.refused(p, "되살리지 못했습니다", "그사이 바뀌었습니다")
	if !strings.Contains(body, "4320.") {
		t.Errorf("지금 글이 없다")
	}
	p = one(t, body, "되살리기: 버전 1")
	h.forget(m.ID)
	h.refused(p, "완전히 지운 기억입니다")
	// 아는 꼴이 아닌 값은 400이다.
	p.form.Set("version", "x")
	if got := h.press(p); got.Code != http.StatusBadRequest {
		t.Errorf("%d", got.Code)
	}
}

// 옛 버전이 핵심이었다고 올리지 않는다. 핵심의 자리가 없어질 때만 알림이 말한다.
func TestRestore_핵심은_되살리기_앞_그대로고_빠지면_알림이_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const left = "핵심에서는 내렸습니다"
	h := newHistory(t)
	pin := func(id string, on bool) {
		h.write(func(st *memory.Store) error {
			_, _, err := st.SetPin(id, on, h.terminal(h.laptop))
			return err
		})
	}
	restore := func(id string) string {
		body, _ := h.follow(one(t, h.page("/memories/"+id), "되살리기: 버전 1"))
		return toastText(body)
	}
	long := strings.Repeat("긴 글 ", 220)
	a := h.save(h.session("s-a"), memory.KindRule, "배포 요일", "월요일에 배포한다.", "배포 요일")
	h.revise(h.session("s-a"), a.ID, "화요일에 배포한다.")
	pin(a.ID, true)
	if got := restore(a.ID); got != "버전 1의 글로 되살렸습니다" || !h.w.memory(h.who.User, a.ID).Pinned {
		t.Errorf("지금 핵심인 기억: 알림 %q", got)
	}
	remove := func() {
		h.write(func(st *memory.Store) error {
			state := memory.StateRemoved
			_, err := st.Update(memory.UpdateInput{ID: a.ID, State: &state, Who: h.terminal(h.laptop)})
			return err
		})
	}
	// 치운 기억은 이미 핵심이 아니다: 이번에 빠진 것이 아니다.
	remove()
	if got := restore(a.ID); got != "버전 1의 글로 되살렸습니다" || h.w.memory(h.who.User, a.ID).Pinned {
		t.Errorf("치운 핵심: 알림 %q", got)
	}
	// 대체한 기억이 핵심이면 그 자리를 잇는다.
	remove()
	b := h.save(h.session("s-b"), memory.KindRule, "새 배포 요일", "수요일에 배포한다.", "배포 요일")
	pin(b.ID, true)
	if got := restore(a.ID); !strings.Contains(got, "「새 배포 요일」 기억은 대체됐습니다") || strings.Contains(got, left) || !h.w.memory(h.who.User, a.ID).Pinned {
		t.Errorf("핵심을 대체함: 알림 %q", got)
	}
	// 되살린 글이 길어 자리가 모자란다.
	c := h.save(h.session("s-c"), memory.KindRule, "긴 규칙", long, "긴 규칙")
	h.revise(h.session("s-c"), c.ID, "짧은 규칙.")
	pin(c.ID, true)
	for _, title := range []string{"채움 하나", "채움 둘", "채움 셋"} {
		pin(h.save(h.session("s-d"), memory.KindRule, title, long, title).ID, true)
	}
	if got := restore(c.ID); !strings.Contains(got, left) || h.w.memory(h.who.User, c.ID).Pinned {
		t.Errorf("자리가 모자람: 알림 %q", got)
	}
	// 대체한 핵심의 자리도 되살린 글이 길면 잇지 못한다.
	d := h.save(h.session("s-e"), memory.KindRule, "짧은 규칙", "짧게 쓴다.", "긴 규칙")
	pin(d.ID, true)
	if got := restore(c.ID); !strings.Contains(got, "「짧은 규칙」 기억은 대체됐습니다") || !strings.Contains(got, left) || h.w.memory(h.who.User, c.ID).Pinned {
		t.Errorf("대체한 핵심의 자리가 모자람: 알림 %q", got)
	}
}

// 바깥에서 온 글은 더 믿는 기억으로 되살리지 못한다. 단추 자리에 까닭이 있고, 거절의 화면에도 그 단추가 없다.
func TestRestore_바깥_글이면_단추_대신_까닭이_있고_직접_보내도_거절된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const why = "바깥에서 온 글이라 이 글로 바꿀 수 없습니다"
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", map[string]any{"kind": "fact", "title": "휴지통", "body": "바깥의 글.", "appliesTo": "user",
		"source": map[string]any{"kind": "file", "ref": "https://example.com/a", "trust": "untrusted"}}))
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), id, "바깥의 글을 보고 쓴 글.")
	// 기억도 바깥 글뿐이면 전처럼 되살린다.
	body := h.page("/memories/" + id)
	first := one(t, body, "되살리기: 버전 1")
	if strings.Contains(plainText(body), why) {
		t.Errorf("바깥 글뿐인 기억인데 막는다")
	}
	h.w.later(time.Hour)
	say := func(who memory.Who, text string) {
		h.write(func(st *memory.Store) error {
			_, err := st.Update(memory.UpdateInput{ID: id, Body: &text, Sources: []memory.Source{{Kind: memory.SourceQuote, Excerpt: text}}, TrustLimit: memory.TrustOwner, Who: who})
			return err
		})
	}
	say(h.session("s-b"), "내 글.")
	undo := one(t, h.page("/changes"), "되돌리기: 휴지통")
	h.w.later(time.Hour)
	say(h.session("s-c"), "내 다음 글.")
	body = h.page("/memories/" + id)
	if got := buttonsNamed(body, "되살리기: "); len(got) != 1 || got[0].name != "되살리기: 버전 3" || strings.Count(plainText(body), why) != 2 {
		t.Errorf("단추 %+v\n%s", got, plainText(body))
	}
	first.form.Set("seen", "4")
	h.refused(first, "되살리지 못했습니다", why)
	if got := h.body(id); got != "내 다음 글." {
		t.Errorf("지금 글 %q", got)
	}
	// 버전 3의 고침을 되돌리려다 막힌 화면: 되돌아갈 버전 2가 바깥 글이라 기억을 여는 길만 있다.
	got := h.refused(undo, "되돌리지 못했습니다", "다시 바뀌었습니다")
	if len(buttonsNamed(got, "버전 2로 되살리기")) != 0 || !strings.Contains(got, ">기억 열기</a>") {
		t.Errorf("다음에 할 일: %s", alertBlock.FindString(got))
	}
}

// 되돌리기와 다시 적용은 남는 글이 바깥 글이면 거절하고, 화면은 어느 기억 때문인지 말한다.
func TestUndo_남는_글이_바깥에서_온_글이면_제목을_말하고_거절한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	outside := func(h *history) string {
		id := madeID(t, h.on("memory_save", map[string]any{"kind": "fact", "title": "휴지통", "body": "바깥의 글.", "appliesTo": "user",
			"source": map[string]any{"kind": "file", "ref": "https://example.com/a", "trust": "untrusted"}}))
		h.w.later(time.Hour)
		return id
	}
	words := func(h *history, id, text string) {
		h.again(id, "s-b", func(in *memory.SaveInput) {
			in.Title, in.Body = "휴지통", text
			in.Source, in.TrustLimit = memory.Source{Kind: memory.SourceQuote, Excerpt: "그 글로 하자"}, memory.TrustOwner
		})
		if m := h.w.memory(h.who.User, id); m.Trust != memory.TrustOwner {
			t.Fatalf("말이 붙지 않았다: %+v", m)
		}
	}
	t.Run("되돌리기", func(t *testing.T) {
		h := newHistory(t)
		id := outside(h)
		h.revise(h.session("s-b"), id, "보고 고친 글.")
		h.w.later(time.Hour)
		words(h, id, "보고 고친 글.")
		other := h.save(h.session("s-b"), "fact", "딴 기억", "딴 글.", "")
		var edit string
		for _, e := range h.w.lines(h.who.User) {
			if e.ProposalKind == memory.ChangeUpdate {
				edit = e.ID
			}
		}
		undo := slices.DeleteFunc(buttonsNamed(h.page("/changes"), "되돌리기: 휴지통"), func(p pressable) bool { return p.action != "/changes/"+edit+"/undo" })
		if len(undo) != 1 {
			t.Fatalf("고침의 단추 %+v", undo)
		}
		h.refused(undo[0], "되돌리지 못했습니다", "「휴지통」: 되돌아갈 글이 바깥에서 온 글이라 바꿀 수 없습니다")
		if got := h.body(id); got != "보고 고친 글." || h.body(other.ID) != "딴 글." {
			t.Errorf("지금 글 %q", got)
		}
	})
	t.Run("다시 적용", func(t *testing.T) {
		h := newHistory(t)
		id := outside(h)
		words(h, id, "바깥의 글.")
		change := h.firstChanges()[0]
		h.follow(one(t, h.page("/changes"), "되돌리기: 휴지통"))
		redo := one(t, h.page("/changes/"+change+"/"+id), "다시 적용: 휴지통")
		h.w.later(time.Hour)
		h.revise(h.session("s-c"), id, "보고 고친 글.")
		h.refused(redo, "다시 적용하지 못했습니다", "「휴지통」: 다시 적용하면 남는 글이 바깥에서 온 글이라 바꿀 수 없습니다")
		if m := h.w.memory(h.who.User, id); m.Trust != memory.TrustUntrusted {
			t.Errorf("%+v", m)
		}
	})
}

// linkOnly links the memory from to to with a memory_update that changes nothing else, and gives the line it wrote,
// "" when it wrote none.
func (h *history) linkOnly(from, to string) (line string) {
	h.w.t.Helper()
	newest := func() (id string) {
		h.w.store(h.who.User, func(st *memory.Store) error {
			lines, err := st.LedgerAbout(from)
			if len(lines) > 0 {
				id = lines[0].ID
			}
			return err
		})
		return id
	}
	was := newest()
	h.on("memory_update", map[string]any{"id": from, "link": []any{map[string]any{"id": to}}})
	if now := newest(); now != was {
		return now
	}
	return ""
}

// linked says whether the memory id has a live link.
func (h *history) linked(id string) (ok bool) {
	h.w.t.Helper()
	h.w.store(h.who.User, func(st *memory.Store) error {
		links, err := st.Links()
		ok = slices.ContainsFunc(links, func(l memory.Link) bool { return l.A == id || l.B == id })
		return err
	})
	return ok
}

// paneChange is the change that the button above the memory id reverts.
func (h *history) paneChange(id string) string {
	h.w.t.Helper()
	found := buttonsByID(h.page("/memories/"+id), "press-memory")
	if len(found) != 1 {
		h.w.t.Fatalf("%s의 화면: 단추 %+v", id, found)
	}
	p := found[0]
	return strings.TrimSuffix(strings.TrimPrefix(p.action, "/changes/"), "/undo")
}

func TestUndo_연결만_바꾼_것은_두_끝_모두의_마지막_변경이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	// 원장의 연결 줄은 두 기억을 id의 차례로 적는다: 두 차례를 모두 본다.
	seen := map[bool]bool{}
	for i := 0; len(seen) < 2; i++ {
		ga := h.save(h.session("s-a"), memory.KindFact, fmt.Sprintf("가%d", i), fmt.Sprintf("가%d 글.", i), "")
		na := h.save(h.session("s-b"), memory.KindFact, fmt.Sprintf("나%d", i), fmt.Sprintf("나%d 글.", i), "")
		if seen[ga.ID < na.ID] {
			continue
		}
		seen[ga.ID < na.ID] = true
		line := h.linkOnly(ga.ID, na.ID)
		for name, id := range map[string]string{"가": ga.ID, "나": na.ID} {
			if got := h.paneChange(id); got != line {
				t.Errorf("가<나 %v: %s의 단추는 %s, 바라는 것 연결 줄 %s", ga.ID < na.ID, name, got, line)
			}
		}
		h.follow(one(t, h.page("/memories/"+ga.ID), "마지막 변경 함께 되돌리기"))
		if m := h.w.memory(h.who.User, ga.ID); m.State != memory.StateCurrent || h.linked(ga.ID) {
			t.Errorf("가<나 %v: 연결만 떼여야 한다: 가 %s, 연결 %v", ga.ID < na.ID, m.State, h.linked(ga.ID))
		}
	}
}

func TestUndo_그대로_두기_뒤의_마지막_변경은_표시를_다시_연다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	id := h.splitMemory()
	h.follow(one(t, h.page("/changes?split="+id), "이 글 그대로 두기"))
	was := h.w.memory(h.who.User, id)
	h.follow(one(t, h.page("/memories/"+id), "마지막 변경 되돌리기"))
	if got := h.w.memory(h.who.User, id); got.Version != was.Version || got.Body != was.Body {
		t.Errorf("앞의 고침이 되돌려졌다: 버전 %d %q", got.Version, got.Body)
	}
	if body := h.page("/changes?split=" + id); len(buttonsNamed(body, "이 글 그대로 두기")) == 0 {
		t.Errorf("표시가 다시 열리지 않았다")
	}
}

func (h *history) splitMemory() string {
	h.w.t.Helper()
	id := madeID(h.w.t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	return id
}

func TestChooseSplit_두_단추는_글을_고르고_되돌리면_표시가_돌아온다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for _, c := range []struct{ button, text, said string }{
		{"이 글로 바꾸기", "지운 것은 7일 동안 둔다.", "서재 컴퓨터의 글로 바꿨습니다"},
		{"이 글 그대로 두기", "지운 것은 30일 동안 둔다.", "거실 노트북의 글을 그대로 둡니다"},
	} {
		t.Run(c.button, func(t *testing.T) {
			h := newHistory(t)
			id := h.splitMemory()
			body, at := h.follow(one(t, h.page("/changes?split="+id), c.button))
			if got := h.body(id); got != c.text {
				t.Errorf("글 %q", got)
			}
			if n := menuNumber(menuSplits, body); n != 0 || strings.Contains(body, "먼저 살펴볼 것") {
				t.Errorf("표시가 남았다: %d (%s)", n, at)
			}
			if got := toastText(body); got != c.said {
				t.Errorf("알림 %q", got)
			}
			// 두 글이 끝난 주소의 화면은 목록이고 창 제목도 목록의 것이다.
			if !strings.Contains(body, "<title>바뀐 것 · ") {
				t.Errorf("창 제목이 목록의 것이 아니다 (%s)", at)
			}
			body, _ = h.follow(toasted(t, body, "되돌리기"))
			if got := h.body(id); got != "지운 것은 30일 동안 둔다." {
				t.Errorf("되돌린 뒤의 글 %q", got)
			}
			if menuNumber(menuSplits, body) != 1 {
				t.Errorf("표시가 돌아오지 않았다")
			}
		})
	}
}

func TestChooseSplit_바깥_글이면_단추가_없고_직접_보내도_거절된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	// 고침에 출처가 없으면 그 글의 등급은 쓴 쪽이 보던 기억의 것이다: 바깥 글을 보고 고쳤다.
	id := madeID(t, h.on("memory_save", map[string]any{"kind": "fact", "title": "휴지통", "body": "지운 것은 휴지통에 둔다.", "appliesTo": "user",
		"source": map[string]any{"kind": "file", "ref": "https://example.com/a", "trust": "untrusted"}}))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	body := h.page("/changes?split=" + id)
	if len(buttonsNamed(body, "이 글로 바꾸기")) != 0 || !strings.Contains(plainText(body), "바깥에서 온 글이라 이 글로 바꿀 수 없습니다") {
		t.Fatalf("%s", plainText(body))
	}
	p := one(t, body, "이 글 그대로 두기")
	p.form.Set("side", "take")
	h.refused(p, "바깥에서 온 글")
}

func TestChooseSplit_그사이_바뀌었거나_정리된_두_글은_고르지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	id := h.splitMemory()
	body := h.page("/changes?split=" + id)
	take, keep := one(t, body, "이 글로 바꾸기"), one(t, body, "이 글 그대로 두기")
	h.follow(keep)
	h.refused(take, "바꾸지 못했습니다", "그사이 정리됐습니다")
	h = newHistory(t)
	id = h.splitMemory()
	take = one(t, h.page("/changes?split="+id), "이 글로 바꾸기")
	h.revise(h.session("s-b"), id, "지운 것은 1일 동안 둔다.")
	h.refused(take, "바꾸지 못했습니다")
	h.forget(id)
	h.refused(take, "완전히 지운 기억입니다")
}

// saveLinked saves a memory of body that links to the memory to.
func (h *history) saveLinked(who memory.Who, body, to string) (m memory.Memory) {
	h.w.t.Helper()
	h.write(func(st *memory.Store) (err error) {
		m, err = st.Save(memory.SaveInput{Kind: memory.KindFact, Title: "이은 " + body, Body: body, Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: body}, Links: []memory.LinkTo{{ID: to}}, Who: who})
		return err
	})
	if m.ID == "" {
		h.w.t.Fatalf("저장하지 못했다: %s", body)
	}
	return m
}

// scrambled makes a history of steps random writes of computers, a terminal and late computers, and gives its memories.
func (h *history) scrambled(seed uint64, steps int) (ids []string) {
	t := h.w.t
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 11))
	who := h.terminal(h.laptop)
	n := 0
	words := func() string {
		n++
		return fmt.Sprintf("%d번째로 적은 글은 %d일 동안 둔다.", n, r.IntN(90)+1)
	}
	for range steps {
		var m memory.Memory
		op := r.IntN(16)
		if len(ids) < 3 {
			op = 0
		} else {
			m = h.w.memory(h.who.User, ids[r.IntN(len(ids))])
		}
		current := m.State == memory.StateCurrent
		switch {
		case op == 0:
			text := words()
			ids = append(ids, madeID(t, h.on("memory_save", rule("규칙 "+text, text, fmt.Sprintf("주제 %d", r.IntN(6))))))
		case op == 1 && current:
			h.on("memory_update", edit(m.ID, words()))
		case op == 2 && current:
			h.late(edit(m.ID, words()), edit(m.ID, words()))
		case op == 3:
			h.write(func(st *memory.Store) error {
				lines, err := st.LedgerAbout(m.ID)
				if err != nil || len(lines) == 0 {
					return err
				}
				_, err = st.Revert(lines[r.IntN(len(lines))].ID, who)
				return err
			})
		case op == 4 && current:
			if other := h.w.memory(h.who.User, ids[r.IntN(len(ids))]); other.ID != m.ID && other.State == memory.StateCurrent {
				h.write(func(st *memory.Store) error { _, err := st.SupersedeAs(m.ID, other.ID, "새것", who); return err })
			}
		case op == 5 && current:
			h.on("memory_update", removal(m.ID))
		case op == 6 && current:
			h.write(func(st *memory.Store) error {
				_, err := st.RestoreVersion(m.ID, r.IntN(m.Version)+1, who)
				return err
			})
		case op == 7:
			h.w.later(time.Duration(r.IntN(30)) * time.Hour)
		case op == 8 && current && r.IntN(3) == 0:
			h.forget(m.ID)
			ids = slices.DeleteFunc(ids, func(id string) bool { return id == m.ID })
		case op == 9 && current:
			ids = append(ids, h.saveLinked(h.session("s-link"), words(), m.ID).ID)
		case op == 10 && current: // 같은 글로 다시 저장하며 대체하거나 잇는다
			in := memory.SaveInput{Kind: m.Kind, Title: m.Title, Body: m.Body, Topic: m.Topic, Scope: m.Scope, Who: h.session("s-again"),
				Source: memory.Source{Kind: memory.SourceQuote, Excerpt: words()}}
			if other := ids[r.IntN(len(ids))]; other != m.ID && r.IntN(2) == 0 {
				in.Supersedes = []string{other}
			} else if other != m.ID {
				in.Links = []memory.LinkTo{{ID: other}}
			}
			h.write(func(st *memory.Store) error { _, err := st.Save(in); return err })
		case op == 11 && current: // 배우는 정리가 합친다
			if other := ids[r.IntN(len(ids))]; other != m.ID {
				h.laptop.learn(h.laptop.report(h.laptop.at(), memory.LearnItem{Kind: memory.LearnMerge, MemoryID: m.ID, Absorb: []string{other}, Note: "같은 말이다."}), time.Second)
			}
		case op == 12: // 옮겨 온 연결
			if a, b := ids[r.IntN(len(ids))], ids[r.IntN(len(ids))]; a != m.ID && b != a {
				h.importsLinked(nil, []cloudapi.ImportLink{{From: m.ID, To: a, Origin: memory.LinkOriginAI}, {From: a, To: b, Origin: memory.LinkOriginAI}})
			}
		case op == 13 && current: // 여러 곳에 한꺼번에 잇는다
			var to []any
			for _, other := range ids {
				if other != m.ID && r.IntN(3) == 0 {
					to = append(to, map[string]any{"id": other})
				}
			}
			if len(to) > 0 && len(to) <= 5 {
				h.on("memory_update", map[string]any{"id": m.ID, "link": to})
			}
		case op == 14: // 웹에서 되살린다
			if found := buttonsNamed(h.page("/memories/"+m.ID), "되살리기: "); len(found) > 0 {
				h.press(found[r.IntN(len(found))])
			}
		case op == 15: // 웹에서 두 글 가운데 하나를 고른다
			if found := hrefs(splitHref, h.page("/changes")); len(found) > 0 {
				body := h.page(found[r.IntN(len(found))])
				if sides := buttonsNamed(body, "이 글"); len(sides) > 0 {
					h.press(sides[r.IntN(len(sides))])
				}
			}
		}
		h.w.later(time.Minute)
		h.noteLoose()
	}
	return ids
}

func (h *history) standings() map[string]memory.ChangeStanding {
	h.w.t.Helper()
	var heads []memory.LedgerHead
	h.w.store(h.who.User, func(st *memory.Store) (err error) { heads, err = st.LedgerHeads(); return err })
	return memory.Standings(heads)
}

func TestUndo_어떤_이력의_어느_단추를_눌러도_되거나_아무것도_바꾸지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	shownRow := regexp.MustCompile(`<li class="row([^"]*)" data-changes="([^"]*)">`)
	pressAction := regexp.MustCompile(`^/changes/(l-[0-9a-f]+)/(undo|redo)$`)
	done, refusals := 0, 0
	for seed := range uint64(3) {
		t.Run(fmt.Sprintf("무작위 %d", seed), func(t *testing.T) {
			h := newHistory(t)
			ids := h.scrambled(seed, 50)
			paths := []string{"/changes", "/changes?type=edited", "/memories"}
			for _, id := range ids {
				paths = append(paths, "/memories/"+id)
				body := h.page("/changes")
				if strings.Contains(body, `href="/changes?split=`+id) {
					paths = append(paths, "/changes?split="+id)
				}
			}
			press := func(at string, p pressable) (followed string) {
				was := h.kept()
				got := h.press(p)
				switch got.Code {
				case http.StatusConflict:
					refusals++
					promised(t, p.action, got.Body.String())
					if !maps.Equal(h.kept(), was) {
						t.Fatalf("%s의 %s %v: 거절했는데 바뀌었다", at, p.action, p.form)
					}
					if !strings.Contains(alertText(got.Body.String()), "아무것도 바꾸지 않았습니다") {
						t.Fatalf("%s의 %s %v: 까닭이 없다\n%s", at, p.action, p.form, plainText(got.Body.String()))
					}
					return ""
				case http.StatusSeeOther:
				default:
					t.Fatalf("%s의 %s %v: %d\n%s\n%s", at, p.action, p.form, got.Code, plainText(got.Body.String()), h.w.log)
				}
				done++
				location := got.Header().Get("Location")
				followed = h.page(location)
				promised(t, location, followed)
				m := pressAction.FindStringSubmatch(p.action)
				if m == nil {
					if maps.Equal(h.kept(), was) {
						t.Fatalf("%s의 %s %v: 됐다는데 그대로다", at, p.action, p.form)
					}
					return followed
				}
				change, live := m[1], m[2] == "redo"
				standings := h.standings()
				// 묶음은 지나치는 것이 있다: 무엇이든 적었거나 이미 된 것이라고 말한다. 줄 하나는 그 상태가 된다.
				if p.form.Get("all") != "1" {
					if standings[change].Live != live {
						t.Fatalf("%s의 %s %v: %s의 상태가 그대로다", at, p.action, p.form, change)
					}
				} else if maps.Equal(h.kept(), was) && !strings.Contains(toastText(followed), "이미") {
					t.Fatalf("%s의 %s %v: 아무것도 적지 않았는데 알림이 %q", at, p.action, p.form, toastText(followed))
				}
				for _, row := range shownRow.FindAllStringSubmatch(followed, -1) {
					first := strings.Fields(row[2])[0]
					if off := slices.Contains(strings.Fields(row[1]), "off"); off == standings[first].Live {
						t.Fatalf("%s의 %s 뒤: 줄 %s가 상태와 다르게 보인다", at, p.action, first)
					}
				}
				return followed
			}
			for i, at := range paths {
				// 한 화면의 단추를 차례로 누른다: 둘째부터는 낡은 화면의 것이다.
				for j, p := range pressables(h.page(at)) {
					followed := press(at, p)
					// 알림의 단추도 번갈아 누른다.
					if followed != "" && (i+j)%2 == 0 {
						for _, q := range toastButtons(followed) {
							press("알림", q)
						}
					}
				}
				// 새로 연 화면의 첫 단추
				if ps := pressables(h.page(at)); len(ps) > 0 {
					press(at, ps[len(ps)-1])
				}
			}
		})
	}
	if done < 30 || refusals < 10 {
		t.Errorf("된 것 %d, 거절한 것 %d: 시험이 두 길을 보지 못한다", done, refusals)
	}
}
