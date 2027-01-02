package server

import (
	"fmt"
	"html"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// shownGroup is a group of the changes page as it is drawn.
type shownGroup struct {
	Who, When string
	Rows      []string // 줄마다의 글(태그를 뺀 것)
	Changes   []string // 줄이 담은 첫 변경(겹치지 않게)
}

var (
	groupBlock = regexp.MustCompile(`(?s)<section class="group plate cg">(.*?)</section>`)
	groupName  = regexp.MustCompile(`(?s)<h2>(.*?)</h2><span class="nw">(.*?)</span>`)
	changeRowP = regexp.MustCompile(`(?s)<li class="row[^"]*" data-changes="([^"]*)">(.*?)</li>`)
	tagText    = regexp.MustCompile(`<svg.*?</svg>|<[^>]*>`)
)

func plainText(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagText.ReplaceAllString(s, " "))), " ")
}

func groupsShown(body string) (out []shownGroup) {
	for _, m := range groupBlock.FindAllStringSubmatch(body, -1) {
		var g shownGroup
		if h := groupName.FindStringSubmatch(m[1]); h != nil {
			g.Who, g.When = plainText(h[1]), plainText(h[2])
		}
		for _, row := range changeRowP.FindAllStringSubmatch(m[1], -1) {
			g.Rows = append(g.Rows, plainText(row[2]))
			for _, id := range strings.Fields(row[1]) {
				if !slices.Contains(g.Changes, id) {
					g.Changes = append(g.Changes, id)
				}
			}
		}
		out = append(out, g)
	}
	return out
}

func rowCount(gs []shownGroup) (n int) {
	for _, g := range gs {
		n += len(g.Rows)
	}
	return n
}

var (
	olderLink  = regexp.MustCompile(`id="older" href="([^"]*)"`)
	rowHref    = regexp.MustCompile(`<a class="open" id="ch-[^"]*" href="([^"]*)"`)
	menuRecent = regexp.MustCompile(`id="menu-recent"[^>]*>([0-9]+)<`)
	menuSplits = regexp.MustCompile(`id="menu-splits"[^>]*>([0-9]+)<`)
)

func hrefs(re *regexp.Regexp, body string) (out []string) {
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func menuNumber(re *regexp.Regexp, body string) int {
	m := re.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// get gets path as who. A test moves the clock past the life of a web session, so an ended one logs in again.
func (h *history) get(path string) *httptest.ResponseRecorder {
	h.w.t.Helper()
	got := h.w.browser().get(path, h.who.cookie)
	if got.Code == http.StatusSeeOther {
		h.who.cookie = h.w.browser().login(h.who.Name, goodPassword)
		got = h.w.browser().get(path, h.who.cookie)
	}
	return got
}

// page gets path as who and wants 200.
func (h *history) page(path string) string {
	h.w.t.Helper()
	got := h.get(path)
	if got.Code != http.StatusOK {
		h.w.t.Fatalf("%s: %d\n%s\n%s", path, got.Code, got.Body, h.w.log)
	}
	return got.Body.String()
}

// session is a writer of a conversation of the laptop.
func (h *history) session(name string) memory.Who {
	return memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: name, Host: "claude", Connection: memory.DeviceConnection(h.laptop.dev.ID)}
}

func (h *history) terminal(c *computer) memory.Who {
	return memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelCLI, Connection: memory.DeviceConnection(c.dev.ID)}
}

func (h *history) save(who memory.Who, kind, title, body, topic string) (m memory.Memory) {
	h.w.t.Helper()
	h.write(func(st *memory.Store) (err error) {
		m, err = st.Save(memory.SaveInput{Kind: kind, Title: title, Body: body, Topic: topic, Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: body}, Who: who})
		return err
	})
	if m.ID == "" {
		h.w.t.Fatalf("저장하지 못했다: %s", title)
	}
	return m
}

func (h *history) revise(who memory.Who, id, body string) {
	h.w.t.Helper()
	h.write(func(st *memory.Store) error {
		_, err := st.Update(memory.UpdateInput{ID: id, Body: &body, Who: who})
		return err
	})
}

// firstChanges are the ids of the lines of the ledger that revert none.
func (h *history) firstChanges() (out []string) {
	h.w.t.Helper()
	for _, e := range h.w.lines(h.who.User) {
		if e.RevertOf == "" {
			out = append(out, e.ID)
		}
	}
	return out
}

func TestChanges_한_세션의_저장과_고침과_대체는_묶음_하나_줄_셋이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindRule, "배포는 월요일에 한다", "월요일 오전에 배포한다.", "배포 요일")
	old := h.save(h.session("s-a"), memory.KindFact, "개발 포트", "개발 서버는 4310 포트를 쓴다.", "")
	h.w.later(48 * time.Hour)
	h.save(h.session("s-b"), memory.KindFact, "로그 위치", "로그는 var/log에 쌓인다.", "")
	h.revise(h.session("s-b"), old.ID, "개발 서버는 4311 포트를 쓴다.")
	h.save(h.session("s-b"), memory.KindRule, "배포는 화요일에 한다", "화요일 오전에 배포한다.", "배포 요일")

	body := h.page("/changes")
	gs := groupsShown(body)
	if len(gs) != 2 || len(gs[0].Rows) != 3 {
		t.Fatalf("묶음 %d개 %+v", len(gs), gs)
	}
	if want := "거실 노트북의 Claude Code"; gs[0].Who != want || !strings.HasPrefix(gs[0].When, "오늘 ") {
		t.Errorf("머리 %q %q, 바라는 것 %q", gs[0].Who, gs[0].When, want)
	}
	all := strings.Join(gs[0].Rows, "\n")
	for _, want := range []string{"저장 로그는 var/log에 쌓인다.", "고침", "4311", "대체 「배포는 월요일에 한다」 대신 씁니다"} {
		if !strings.Contains(all, want) {
			t.Errorf("줄에 %q가 없다:\n%s", want, all)
		}
	}
	if !strings.Contains(body, "<del>4310</del>") || !strings.Contains(body, "<ins>4311</ins>") {
		t.Errorf("바뀐 낱말이 없다:\n%s", body)
	}
	// 해제한 연결의 이름도 나온다.
	if err := h.w.accounts.Revoke(h.who.User.ID, h.laptop.dev.ID); err != nil {
		t.Fatal(err)
	}
	if gs := groupsShown(h.page("/changes")); len(gs) != 2 || gs[0].Who != "거실 노트북의 Claude Code" {
		t.Errorf("해제한 뒤의 머리: %+v", gs)
	}
}

func TestChanges_정리가_합치고_치우면_묶음_하나_줄_둘이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	var ids []string
	for i := range 4 {
		ids = append(ids, h.save(h.session("s-a"), memory.KindFact, fmt.Sprintf("알림 사실 %d", i), fmt.Sprintf("알림은 %d시에 보낸다.", i+1), "").ID)
	}
	h.w.later(48 * time.Hour)
	h.laptop.learned(h.laptop.report(h.laptop.at(),
		memory.LearnItem{Kind: memory.LearnMerge, MemoryID: ids[0], Absorb: []string{ids[1], ids[2]}},
		memory.LearnItem{Kind: memory.LearnRemove, MemoryID: ids[3], Note: "더는 보내지 않는다"}))
	gs := groupsShown(h.page("/changes"))
	if len(gs) != 2 || len(gs[0].Rows) != 2 || gs[0].Who != "거실 노트북의 기억 정리" {
		t.Fatalf("%+v %s", gs, h.w.log)
	}
	all := strings.Join(gs[0].Rows, "\n")
	for _, want := range []string{"합침 ", "여기에 합쳤습니다", "치움 더는 보내지 않는다"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q가 없다:\n%s", want, all)
		}
	}
}

func TestChanges_20묶음씩이고_새_변경이_와도_빠지거나_겹치지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	for i := range 41 { // 때가 같은 것이 섞인다
		if i%3 == 0 {
			h.w.later(time.Minute)
		}
		h.save(h.session(fmt.Sprintf("s-%d", i)), memory.KindFact, fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 사실이다.", i), "")
	}
	want := h.firstChanges()
	var got []string
	path := "/changes"
	for page := 0; path != ""; page++ {
		body := h.page(path)
		gs := groupsShown(body)
		for _, g := range gs {
			got = append(got, g.Changes...)
		}
		if page < 2 && len(gs) != 20 || page == 2 && len(gs) != 1 {
			t.Fatalf("%d쪽의 묶음 %d개", page, len(gs))
		}
		path = ""
		if next := hrefs(olderLink, body); len(next) > 0 {
			path = next[0]
		}
		h.save(h.session(fmt.Sprintf("s-new-%d", page)), memory.KindFact, fmt.Sprintf("새 사실 %d", page), "쪽을 넘기는 사이에 왔다.", "")
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("첫 변경 %d개가 나왔고 %d개여야 한다", len(got), len(want))
	}
	// 없어진 through와 모르는 after는 첫 쪽이다.
	for _, path := range []string{"/changes?through=l-000000000000&after=l-000000000000", "/changes?after=l-000000000000"} {
		if gs := groupsShown(h.page(path)); len(gs) != 20 || gs[0].Rows[0] != groupsShown(h.page("/changes"))[0].Rows[0] {
			t.Errorf("%s: 묶음 %d개", path, len(gs))
		}
	}
}

func TestChanges_연결만_더한_것과_확인한_것과_빈_기록도_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	a := h.save(h.session("s-a"), memory.KindFact, "하나", "첫 글.", "")
	b := h.save(h.session("s-a"), memory.KindFact, "둘", "둘째 글.", "")
	h.w.later(48 * time.Hour)
	h.write(func(st *memory.Store) error {
		_, _, err := st.Link(memory.LinkInput{From: a.ID, To: b.ID, Origin: "user", Who: h.session("s-b")})
		return err
	})
	h.write(func(st *memory.Store) error {
		_, err := st.Reviewed(a.ID, h.session("s-c"))
		return err
	})
	h.revise(h.terminal(h.desk), b.ID, "둘째 글을 옛 기록처럼 고쳤다.")
	h.write(func(st *memory.Store) error {
		_, err := st.DB().Exec(`UPDATE ledger SET actor='', channel='', session='', host='', connection='' WHERE rowid=(SELECT max(rowid) FROM ledger)`)
		return err
	})
	gs := groupsShown(h.page("/changes"))
	var all []string
	for _, g := range gs {
		all = append(all, g.Who+": "+strings.Join(g.Rows, " / "))
	}
	text := strings.Join(all, "\n")
	for _, want := range []string{"어디에서 바꿨는지 알 수 없음: ", "이었습니다", "맞다고 확인했습니다"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q가 없다:\n%s", want, text)
		}
	}
}

func TestChanges_터미널은_컴퓨터마다_묶인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.terminal(h.laptop), memory.KindFact, "하나", "첫 글.", "")
	h.save(h.terminal(h.desk), memory.KindFact, "둘", "둘째 글.", "")
	h.save(h.terminal(h.laptop), memory.KindFact, "셋", "셋째 글.", "")
	var who []string
	for _, g := range groupsShown(h.page("/changes")) {
		who = append(who, fmt.Sprintf("%s %d", g.Who, len(g.Rows)))
	}
	if want := []string{"내가 거실 노트북의 터미널에서 2", "내가 서재 컴퓨터의 터미널에서 1"}; !slices.Equal(who, want) {
		t.Errorf("%q, 바라는 것 %q", who, want)
	}
}

func TestChanges_옮겨_온_기억만_있으면_아직_바뀐_것이_없고_연결은_한_줄이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.w.imports(h.who, fact("옮겨 온 기억"))
	body := h.page("/changes")
	if !strings.Contains(body, "아직 바뀐 것이 없습니다") || !strings.Contains(body, `href="/memories"`) || len(groupsShown(body)) != 0 {
		t.Errorf("빈 화면:\n%s", body)
	}
	if menuNumber(menuRecent, body) != 0 {
		t.Errorf("메뉴의 수:\n%s", body)
	}
	// 기억 301개를 잇는 연결 300개를 함께 옮겨 오면 한 줄이다.
	var ms []memory.Memory
	for i := range 11 {
		ms = append(ms, fact(fmt.Sprintf("이을 기억 %d", i)))
	}
	var links []cloudapi.ImportLink
	for i := 1; i <= 10; i++ {
		links = append(links, cloudapi.ImportLink{From: ms[0].ID, To: ms[i].ID, Kind: "related", Origin: "user"})
	}
	h.importsLinked(ms, links)
	gs := groupsShown(h.page("/changes"))
	if rowCount(gs) != 1 || !strings.Contains(gs[0].Rows[0], "옮겨 온 연결 10개") {
		t.Errorf("%+v", gs)
	}
	if got := menuNumber(menuRecent, h.page("/changes")); got != 1 {
		t.Errorf("메뉴의 수 %d", got)
	}
	if row := gs[0].Rows[0]; !strings.HasSuffix(row, " 옮겨 옴") {
		t.Errorf("옮겨 온 줄의 종류: %q", row)
	}
	if gs := groupsShown(h.page("/changes?type=edited")); len(gs) != 0 {
		t.Errorf("고침으로 거른 화면: %+v", gs)
	}
}

func TestChanges_기억이_없으면_되는_연결_방법만_안내한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	w := newPublicWeb(t, WithoutApps())
	who := w.someone("하영")
	body := w.browser().get("/changes", who.cookie).Body.String()
	if !strings.Contains(body, "아직 기억이 없습니다") || !strings.Contains(body, "orbit-mem login ") || strings.Contains(body, "/mcp") {
		t.Errorf("안내:\n%s", body)
	}
}

func TestChanges_세션이_없는_쓰기는_서버의_시간대의_날로_묶는다(t *testing.T) {
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	testtier.Heavy(t, "SQLite")
	// 자정을 사이에 둔 두 쓰기는 서울에서는 두 날이고 UTC에서는 한 날이다.
	for zone, want := range map[*time.Location]int{seoul: 2, time.UTC: 1} {
		h := newHistory(t)
		for i, at := range []time.Time{time.Date(2027, 1, 1, 23, 50, 0, 0, seoul), time.Date(2027, 1, 2, 0, 10, 0, 0, seoul)} {
			h.w.clock.t = at.In(zone)
			h.save(h.terminal(h.laptop), memory.KindFact, fmt.Sprintf("글 %d", i), "본문.", "")
		}
		if gs := groupsShown(h.page("/changes")); len(gs) != want {
			t.Errorf("%s: 묶음 %+v, 바라는 수 %d", zone, gs, want)
		}
	}
}

func TestChanges_때는_서버의_시간대로_말하고_UTC면_그렇다고_적는다(t *testing.T) {
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	testtier.Heavy(t, "SQLite")
	for zone, want := range map[*time.Location]string{seoul: "오늘 00:10", time.UTC: "어제 15:10 UTC"} {
		h := newHistory(t)
		h.w.clock.t = time.Date(2027, 1, 2, 0, 10, 0, 0, seoul).In(zone)
		h.save(h.session("s-a"), memory.KindFact, "새벽", "새벽에 저장했다.", "")
		h.w.clock.t = time.Date(2027, 1, 2, 12, 0, 0, 0, seoul).In(zone)
		if gs := groupsShown(h.page("/changes")); len(gs) != 1 || gs[0].When != want {
			t.Errorf("%s: %+v, 바라는 때 %q", zone, gs, want)
		}
	}
}

func TestChanges_저장소를_열_수_없으면_까닭을_보이고_연결_관리는_수_없이_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindFact, "기록에없을글", "기록에없을본문.", "")
	h.w.server.Wait()
	file := h.w.spaceFile(h.who.User)
	for _, side := range []string{file + "-wal", file + "-shm"} {
		os.Remove(side)
	}
	if err := os.WriteFile(file, []byte(strings.Repeat("기록에없을글", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	p := h.w.browser()
	got := p.get("/changes", h.who.cookie)
	if got.Code != 500 || !strings.Contains(got.Body.String(), "기억을 읽지 못했습니다") || !strings.Contains(got.Body.String(), `href="/changes"`) {
		t.Errorf("바뀐 것: %d\n%s", got.Code, got.Body)
	}
	conns := p.get("/connections", h.who.cookie)
	if conns.Code != 200 || strings.Contains(conns.Body.String(), `id="menu-recent"`) {
		t.Errorf("연결: %d\n%s", conns.Code, conns.Body)
	}
	if log := h.w.log.String(); strings.Contains(log, "기록에없을") {
		t.Errorf("기록에 글이 있다:\n%s", log)
	}
}

func TestChanges_두_컴퓨터가_다르게_고친_글은_맨_위에_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	body := h.page("/changes")
	if top := strings.Index(body, "먼저 살펴볼 것"); top < 0 || top > strings.Index(body, `class="group plate cg"`) {
		t.Fatalf("맨 위에 없다:\n%s", body)
	}
	if n := menuNumber(menuSplits, body); n != 1 {
		t.Errorf("메뉴의 두 글 수 %d", n)
	}
	for _, path := range []string{"/changes", "/changes?split=" + id} {
		text := plainText(h.page(path))
		for _, want := range []string{"30일 동안", "7일 동안", "거실 노트북", "서재 컴퓨터", "지금 쓰는 글", "내가 한 말", "오늘 "} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: %q가 없다:\n%s", path, want, text)
			}
		}
	}
}

func TestChanges_되돌려진_줄은_누가_언제_되돌렸는지_적고_차례는_그대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "먼저", "첫 글.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), m.ID, "고친 글.")
	h.w.later(48 * time.Hour)
	h.save(h.session("s-b"), memory.KindFact, "나중", "둘째 글.", "")
	before := groupsShown(h.page("/changes"))
	h.write(func(st *memory.Store) error {
		lines, err := st.LedgerAbout(m.ID)
		if err != nil {
			return err
		}
		_, err = st.Revert(lines[0].ID, h.terminal(h.laptop))
		return err
	})
	after := groupsShown(h.page("/changes"))
	if len(after) != len(before) || rowCount(after) != rowCount(before) || after[0].Who != before[0].Who {
		t.Fatalf("%+v → %+v", before, after)
	}
	row := after[1].Rows[0]
	if !strings.Contains(row, "되돌림 오늘 ") || !strings.Contains(row, "거실 노트북에서 되돌렸습니다") {
		t.Errorf("되돌린 줄 %q", row)
	}
}

func TestChanges_거르기는_종류와_연결이다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.terminal(h.laptop), memory.KindFact, "하나", "첫 글.", "")
	h.save(h.terminal(h.desk), memory.KindFact, "둘", "둘째 글.", "")
	h.revise(h.terminal(h.laptop), m.ID, "첫 글을 고쳤다.")
	for path, want := range map[string]int{
		"/changes?type=saved": 2, "/changes?type=edited": 1, "/changes?type=merged": 0,
		"/changes?from=" + h.laptop.dev.ID: 2, "/changes?from=" + h.desk.dev.ID: 1,
		"/changes?from=" + h.desk.dev.ID + "&type=edited": 0, "/changes?type=nothing&from=nobody": 3,
	} {
		body := h.page(path)
		if got := rowCount(groupsShown(body)); got != want {
			t.Errorf("%s: 줄 %d, 바라는 것 %d", path, got, want)
		}
		if want == 0 && !strings.Contains(body, "고른 조건에 맞는 변경이 없습니다") {
			t.Errorf("%s: 빈 화면의 글이 없다", path)
		}
	}
	if body := h.page("/changes"); !strings.Contains(body, "from="+h.desk.dev.ID) || !strings.Contains(body, "서재 컴퓨터") {
		t.Errorf("거르기의 선택지가 없다:\n%s", body)
	}
}

func TestChanges_묶음은_8줄까지_보이고_나머지는_편다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	for i := range 11 {
		h.save(h.session("s-a"), memory.KindFact, fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 사실이다.", i), "")
	}
	body := h.page("/changes")
	gs := groupsShown(body)
	if len(gs) != 1 || len(gs[0].Rows) != 11 {
		t.Fatalf("%+v", gs)
	}
	shut := body[strings.Index(body, `<details class="rest"`):]
	if !strings.Contains(shut, "나머지 3줄 보기") || len(changeRowP.FindAllString(shut[:strings.Index(shut, "</details>")], -1)) != 3 {
		t.Errorf("나머지:\n%s", shut)
	}
	// 접힌 줄의 기억을 열면 펼친 채 나온다.
	last := hrefs(rowHref, body)
	if open := h.page(last[len(last)-1]); !strings.Contains(open, `<details class="rest" open>`) {
		t.Errorf("접혀 있다:\n%s", open)
	}
}

// listCount is the number beside the heading of the list of all memories.
var (
	listCount   = regexp.MustCompile(`id="list-count">([0-9]+)<`)
	menuCurrent = regexp.MustCompile(`id="menu-current"[^>]*>([0-9]+)<`)
)

// wantMenu checks the numbers of the menu on every kind of framed page: the rows of seven days, the memories in use and the
// memories with two texts.
func (h *history) wantMenu(after string, recent, current, splits int) {
	h.w.t.Helper()
	for _, path := range []string{"/changes", "/memories", "/connections", "/account"} {
		body := h.page(path)
		got := [3]int{menuNumber(menuRecent, body), menuNumber(menuCurrent, body), menuNumber(menuSplits, body)}
		if want := [3]int{recent, current, splits}; got != want {
			h.w.t.Errorf("%s: %s의 수 %v, 바라는 것 %v", after, path, got, want)
		}
	}
}

func TestChanges_메뉴의_수는_틀이_있는_모든_화면에서_화면의_줄_수다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	old := h.save(h.session("s-old"), memory.KindFact, "오래된 것", "여드레 전의 글.", "")
	h.w.later(8 * 24 * time.Hour)
	a := h.save(h.session("s-a"), memory.KindFact, "하나", "첫 글.", "")
	h.revise(h.session("s-a"), a.ID, "첫 글을 고쳤다.")
	h.revise(h.session("s-a"), old.ID, "여드레 전의 글을 고쳤다.")
	h.wantMenu("처음", 3, 2, 0)
	if got := rowCount(groupsShown(h.page("/changes"))); got != 4 {
		t.Errorf("화면의 줄 %d", got)
	}
	if got := menuNumber(listCount, h.page("/memories")); got != 2 {
		t.Errorf("목록의 수 %d", got)
	}
	// 다른 계정에는 제 수만 나온다.
	other := h.w.someone("하늘")
	if body := h.w.browser().get("/changes", other.cookie).Body.String(); menuRecent.MatchString(body) || menuCurrent.MatchString(body) {
		t.Errorf("다른 계정의 메뉴:\n%s", body)
	}
	// 기억해 둔 수는 새 쓰기, 두 글, 완전 삭제, 7일이 지나는 때에 다시 센다.
	two := h.save(h.session("s-a"), memory.KindFact, "둘", "둘째 글.", "")
	h.wantMenu("새 저장", 4, 3, 0)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	recent := rowCount(groupsShown(h.page("/changes"))) - 1 // 여드레 전의 저장
	h.wantMenu("두 글", recent, 4, 1)
	h.write(func(st *memory.Store) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{a.ID}, Reason: "시험", Who: h.terminal(h.laptop)})
		return err
	})
	shown := rowCount(groupsShown(h.page("/changes")))
	h.wantMenu("완전 삭제", shown-1, 3, 1)
	h.w.later(7*24*time.Hour + time.Second)
	h.wantMenu("7일 뒤", 0, 3, 1)
	// 치운 기억은 쓰는 기억이 아니다.
	h.on("memory_update", removal(two.ID))
	h.wantMenu("치운 뒤", 1, 2, 1)
	// 기억 DB를 읽지 못하면 수 없이 나온다.
	file, err := h.w.server.spaces.file(h.who.Space)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{file + "-wal", file + "-shm"} {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, []byte(strings.Repeat("깨진 DB", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/connections", "/account"} {
		if body := h.page(path); menuRecent.MatchString(body) || menuCurrent.MatchString(body) || menuSplits.MatchString(body) {
			t.Errorf("읽지 못하는데 %s에 수가 있다:\n%s", path, body)
		}
	}
}

func TestChanges_읽지_못하는_두_글_표시_하나는_화면을_막지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	var ids []string
	for i, title := range []string{"휴지통", "보관함"} {
		id := madeID(t, h.on("memory_save", rule(title, title+"은 둔다.", title)))
		h.late(edit(id, fmt.Sprintf("%s은 %d일 둔다.", title, i+7)), edit(id, fmt.Sprintf("%s은 %d일 둔다.", title, i+30)))
		ids = append(ids, id)
	}
	h.write(func(st *memory.Store) error {
		_, err := st.DB().Exec(`UPDATE audit_flags SET note='{' WHERE memory_id=?`, ids[0])
		return err
	})
	for _, path := range []string{"/changes", "/changes?split=" + ids[1], "/memories", "/memories/" + ids[0]} {
		body := h.page(path)
		if menuNumber(menuSplits, body) != 1 || menuNumber(menuCurrent, body) != 2 {
			t.Errorf("%s: 메뉴의 수 %d %d", path, menuNumber(menuSplits, body), menuNumber(menuCurrent, body))
		}
	}
	if text := plainText(h.page("/changes")); !strings.Contains(text, "먼저 살펴볼 것") {
		t.Errorf("읽은 표시가 없다:\n%s", text)
	}
	if log := h.w.log.String(); strings.Contains(log, "보관함은") || strings.Contains(log, "휴지통은") {
		t.Errorf("로그에 글이 있다:\n%s", log)
	}
}

var idAttr = regexp.MustCompile(`\sid="([^"]*)"`)

// nextWalk opens the first page and follows "다음" to the end: every thing of the list is passed once, and no page has an
// id twice.
func (h *history) nextWalk(after, path string) {
	t := h.w.t
	t.Helper()
	list := h.page(path)
	want := map[string]bool{}
	for _, href := range append(hrefs(splitHref, list), hrefs(rowHref, list)...) {
		want[href] = true
	}
	next := regexp.MustCompile(`<a[^>]*id="next"[^>]*href="([^"]*)"`)
	body, seen := list, map[string]bool{}
	for step := 0; ; step++ {
		ids := map[string]bool{}
		for _, m := range idAttr.FindAllStringSubmatch(body, -1) {
			if ids[m[1]] {
				t.Fatalf("%s 뒤: %s의 %d번째 화면에 id %q가 둘이다", after, path, step, m[1])
			}
			ids[m[1]] = true
		}
		got := hrefs(next, body)
		if len(got) == 0 {
			break
		}
		if seen[got[0]] || step > len(want) {
			t.Fatalf("%s 뒤: %s에서 「다음」이 끝나지 않는다: %s", after, path, got[0])
		}
		seen[got[0]] = true
		body = h.page(got[0])
	}
	if n := max(len(want)-1, 0); len(seen) != n {
		t.Fatalf("%s 뒤: %s에서 「다음」으로 %d곳, 바라는 것 %d곳", after, path, len(seen), n)
	}
}

var splitHref = regexp.MustCompile(`href="(/changes\?split=[^"]*)"`)

func TestChanges_연결을_달아_저장한_줄은_한_번만_고른다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	a := h.save(h.session("s-a"), memory.KindFact, "하나", "첫 글.", "")
	h.w.later(48 * time.Hour)
	h.write(func(st *memory.Store) error {
		_, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: "둘", Body: "둘째 글.", Scope: memory.ScopeGlobal,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "둘째 글."}, Links: []memory.LinkTo{{ID: a.ID}}, Who: h.session("s-b")})
		return err
	})
	if gs := groupsShown(h.page("/changes")); len(gs) != 2 || len(gs[0].Rows) != 2 {
		t.Fatalf("저장과 이은 줄이 아니다: %+v", gs)
	}
	h.nextWalk("연결을 단 저장", "/changes")
}

func TestChanges_거르기에_나온_연결을_고르면_묶음이_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindFact, "하나", "첫 글.", "")
	change := h.w.lines(h.who.User)[0].ID
	h.write(func(st *memory.Store) error {
		_, err := st.Revert(change, h.terminal(h.desk))
		return err
	})
	if body := h.page("/changes"); strings.Contains(body, "from="+h.desk.dev.ID) {
		t.Errorf("되돌리기만 한 연결이 선택지에 있다")
	}
}

func TestChanges_거르기를_켜도_한_쪽은_맞는_묶음_20개다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	var ids []string
	for i := range 25 {
		h.w.later(time.Minute)
		ids = append(ids, h.save(h.session(fmt.Sprintf("s-%d", i)), memory.KindFact, fmt.Sprintf("사실 %d", i), fmt.Sprintf("%d번 사실이다.", i), "").ID)
	}
	for i, id := range ids { // 고친 묶음 사이사이에 저장한 묶음이 낀다
		h.w.later(time.Minute)
		h.revise(h.session(fmt.Sprintf("e-%d", i)), id, fmt.Sprintf("%d번 사실을 고쳤다.", i))
		h.w.later(time.Minute)
		h.save(h.session(fmt.Sprintf("n-%d", i)), memory.KindFact, fmt.Sprintf("새 %d", i), fmt.Sprintf("새 %d번.", i), "")
	}
	first := h.page("/changes?type=edited")
	older := hrefs(olderLink, first)
	if n := len(groupsShown(first)); n != 20 || len(older) != 1 {
		t.Fatalf("첫 쪽의 묶음 %d개, 다음 %q", n, older)
	}
	if rest := h.page(older[0]); len(groupsShown(rest)) != 5 || len(hrefs(olderLink, rest)) != 0 {
		t.Errorf("다음 쪽의 묶음 %d개", len(groupsShown(rest)))
	}
}

func TestChanges_밀린_글의_수를_셀_수_없으면_수_없이_적는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	for i, want := range []string{"", "밀린 글이 1개 더 있습니다", "밀린 글이 더 있습니다", "밀린 글이 더 있습니다"} {
		h.late(edit(id, fmt.Sprintf("지운 것은 %d일 둔다.", i*2+1)), edit(id, fmt.Sprintf("지운 것은 %d일 둔다.", i*2+2)))
		text := plainText(h.page("/changes?split=" + id))
		if want == "" && strings.Contains(text, "더 있습니다") || !strings.Contains(text, want) {
			t.Errorf("밀린 글 %d개: %q가 아니다:\n%s", i+1, want, text)
		}
	}
}

func TestChanges_밀려서_쓰이지_않은_고침의_줄은_그렇게_적는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	text := plainText(h.page("/changes"))
	if !strings.Contains(text, "고쳤지만 쓰이지 않았습니다") || strings.Contains(text, "기억을 바꿨습니다") {
		t.Errorf("밀린 줄:\n%s", text)
	}
}

func TestChanges_서버로_온_쓰기의_머리에_앱_이름이_나온다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.laptop.sync()
	in := h.laptop.make("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통"))
	in.Person = false // AI가 쓴 것이다
	h.laptop.send(in, time.Second)
	gs := groupsShown(h.page("/changes"))
	if len(gs) != 1 || gs[0].Who != "거실 노트북의 Claude Code" {
		t.Errorf("머리: %+v", gs)
	}
}

func TestChanges_좁은_화면의_탭은_두_화면에_있다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindFact, "하나", "첫 글.", "")
	tabs := regexp.MustCompile(`(?s)<div class="seg tabs"[^>]*>(.*?)</div>`)
	for path, current := range map[string]string{"/changes": "바뀐 것", "/memories": "모든 기억"} {
		m := tabs.FindStringSubmatch(h.page(path))
		if m == nil {
			t.Errorf("%s: 탭이 없다", path)
			continue
		}
		links := regexp.MustCompile(`(?s)<a href="([^"]*)"( aria-current="page")?>(.*?)</a>`).FindAllStringSubmatch(m[1], -1)
		var got []string
		for _, l := range links {
			got = append(got, l[1]+" "+plainText(l[3]))
			if on := l[2] != ""; on != strings.HasPrefix(plainText(l[3]), current) {
				t.Errorf("%s: 지금 탭 %q %v", path, l[3], on)
			}
		}
		if want := []string{"/changes 바뀐 것 1", "/memories 모든 기억 1"}; !slices.Equal(got, want) {
			t.Errorf("%s: 탭 %q", path, got)
		}
	}
	for _, path := range []string{"/connections", "/account"} {
		if tabs.MatchString(h.page(path)) {
			t.Errorf("%s에 탭이 있다", path)
		}
	}
}

func TestChanges_변경_하나는_바뀐_곳과_기억을_보인다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	m := h.save(h.session("s-a"), memory.KindFact, "포트", "개발 서버는 4310 포트를 쓴다.", "")
	h.w.later(time.Hour)
	h.revise(h.session("s-a"), m.ID, "개발 서버는 4311 포트를 쓴다.")
	links := hrefs(rowHref, h.page("/changes"))
	if len(links) != 2 {
		t.Fatalf("줄의 링크 %q", links)
	}
	body := h.page(links[0])
	article := body[strings.Index(body, "<article"):]
	for _, want := range []string{"<del>4310</del>", "<ins>4311</ins>", "글을 고쳤습니다", "바뀐 곳", "지금 글", `<ol class="ver">`} {
		if !strings.Contains(article, want) {
			t.Errorf("%q가 없다:\n%s", want, article)
		}
	}
	if !strings.Contains(body, "show-memory") || !strings.Contains(body, `id="at">1 / 2<`) {
		t.Errorf("좁은 화면의 칸이나 자리:\n%s", body)
	}
	// 있는 기억이라도 그 줄이 다루지 않았으면 없는 것이다.
	other := h.save(h.session("s-b"), memory.KindFact, "다른 것", "다른 본문.", "")
	for _, path := range []string{"/changes/l-000000000000/" + m.ID, strings.Replace(links[0], m.ID, "m-000000000000", 1), "/changes/x/" + m.ID,
		strings.Replace(links[0], m.ID, other.ID, 1)} {
		if got := h.get(path); got.Code != 404 {
			t.Errorf("%s: %d", path, got.Code)
		}
	}
	// 되돌린 일을 적은 줄은 줄이 아니다.
	change := strings.Split(strings.TrimPrefix(links[0], "/changes/"), "/")[0]
	var reverted string
	h.write(func(st *memory.Store) error {
		r, err := st.Revert(change, h.terminal(h.laptop))
		reverted = r.ChangeID
		return err
	})
	if got := h.get("/changes/" + reverted + "/" + m.ID); reverted == "" || got.Code != 404 {
		t.Errorf("되돌린 줄 %q: %d", reverted, got.Code)
	}
	// 완전히 지운 기억의 줄은 글 없이, 열 곳 없이 남는다.
	h.write(func(st *memory.Store) error {
		_, err := st.Forget(memory.ForgetInput{IDs: []string{m.ID}, Reason: "시험", Who: h.terminal(h.laptop)})
		return err
	})
	body = h.page("/changes")
	if strings.Contains(strings.Join(hrefs(rowHref, body), " "), m.ID) || !strings.Contains(body, "완전히 지운 기억") || strings.Contains(body, "4311") || strings.Contains(body, "포트") {
		t.Errorf("지운 뒤:\n%s", body)
	}
	if got := h.get(links[0]); got.Code != 404 {
		t.Errorf("지운 기억: %d", got.Code)
	}
}

// importsLinked is imports with links between the memories.
func (h *history) importsLinked(ms []memory.Memory, links []cloudapi.ImportLink) {
	h.w.t.Helper()
	var out cloudapi.ImportOut
	if st, code := h.w.do("POST", cloudapi.PathImport, h.who.device, cloudapi.ImportIn{Memories: ms, Links: links}, &out); st != 200 {
		h.w.t.Fatal(st, code)
	}
}

var (
	rowLine  = regexp.MustCompile(`<li class="row[^"]*" data-changes="([^"]*)"`)
	fromHref = regexp.MustCompile(`href="(/changes\?from=[^"&]*)"`)
)

// sameNumbers checks the numbers of the menu against what the pages show: the rows of every page that hold a change of the
// last seven days and the count of the list of all memories, and that every connection offered has a group.
func (h *history) sameNumbers(after string) {
	t := h.w.t
	t.Helper()
	since := h.w.clock.t.Add(-7 * 24 * time.Hour).UnixMilli()
	at := map[string]int64{}
	for _, e := range h.w.lines(h.who.User) {
		at[e.ID] = e.At
	}
	recent := 0
	for path := "/changes"; path != ""; {
		body := h.page(path)
		for _, row := range rowLine.FindAllStringSubmatch(body, -1) {
			if slices.ContainsFunc(strings.Fields(row[1]), func(id string) bool { return at[id] >= since }) {
				recent++
			}
		}
		path = ""
		if next := hrefs(olderLink, body); len(next) > 0 {
			path = next[0]
		}
	}
	list := h.page("/memories")
	if got := menuNumber(menuRecent, list); got != recent {
		t.Fatalf("%s 뒤: 메뉴의 7일 수 %d, 화면의 줄 %d", after, got, recent)
	}
	if got, want := menuNumber(menuCurrent, list), menuNumber(listCount, list); got != want {
		t.Fatalf("%s 뒤: 메뉴의 기억 수 %d, 목록 %d", after, got, want)
	}
	for _, from := range hrefs(fromHref, h.page("/changes")) {
		if len(groupsShown(h.page(from))) == 0 {
			t.Fatalf("%s 뒤: %s에 묶음이 없다", after, from)
		}
	}
}

// walks opens every page of the changes and every change behind a row, checks that each first change stands in one group,
// and that no text of gone is on any of them.
func (h *history) walks(after string, gone []string) {
	t := h.w.t
	t.Helper()
	want := h.firstChanges()
	var got []string
	path := "/changes"
	for path != "" {
		body := h.page(path)
		pages := []string{body}
		for _, link := range hrefs(rowHref, body) {
			pages = append(pages, h.page(link))
		}
		for _, link := range hrefs(regexp.MustCompile(`href="(/changes\?split=[^"]*)"`), body) {
			pages = append(pages, h.page(link))
		}
		for _, page := range pages {
			for _, secret := range gone {
				if strings.Contains(page, secret) {
					t.Fatalf("%s 뒤: 지운 글 %q가 있다:\n%s", after, secret, page)
				}
			}
		}
		for _, g := range groupsShown(body) {
			if len(g.Rows) == 0 || g.Who == "" {
				t.Fatalf("%s 뒤: 빈 묶음 %+v", after, g)
			}
			got = append(got, g.Changes...)
		}
		h.nextWalk(after, path)
		path = ""
		if next := hrefs(olderLink, body); len(next) > 0 {
			path = next[0]
		}
	}
	h.sameNumbers(after)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s 뒤: 첫 변경이 한 번씩 나오지 않는다\n나온 것 %q\n있는 것 %q", after, got, want)
	}
}

func TestChanges_어떤_이력이든_모든_쪽과_변경이_열린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	for seed := range uint64(3) {
		t.Run(fmt.Sprintf("무작위 %d", seed), func(t *testing.T) {
			h := newHistory(t)
			r := rand.New(rand.NewPCG(seed, 11))
			web := memory.Who{Actor: memory.ActorUser, Channel: "web", Connection: memory.WebConnection(h.who.User.ID)}
			var ids, gone []string
			n := 0
			words := func() string {
				n++
				return fmt.Sprintf("%d번째로 적은 글은 %d일 동안 둔다.", n, r.IntN(90)+1)
			}
			writer := func() memory.Who {
				switch r.IntN(4) {
				case 0:
					return h.terminal(h.laptop)
				case 1:
					return h.terminal(h.desk)
				case 2:
					return h.session(fmt.Sprintf("s-%d/sub", r.IntN(4)))
				}
				return h.session(fmt.Sprintf("s-%d", r.IntN(30)))
			}
			for step := range 90 {
				if r.IntN(3) == 0 {
					h.w.later(time.Duration(r.IntN(20)) * time.Hour)
				}
				op := r.IntN(13)
				if len(ids) < 3 {
					op = 0
				}
				var m memory.Memory
				if op != 0 {
					h.w.store(h.who.User, func(st *memory.Store) error {
						all, err := st.List()
						if err != nil || len(all) == 0 {
							return err
						}
						m = all[r.IntN(len(all))]
						return nil
					})
					if m.ID == "" {
						continue
					}
				}
				current := m.State == memory.StateCurrent
				switch {
				case op == 0:
					text := words()
					ids = append(ids, h.save(writer(), memory.KindRule, "제목 "+text, text, fmt.Sprintf("주제 %d", r.IntN(6))).ID)
				case op == 1 && current:
					h.revise(writer(), m.ID, words())
				case op == 2 && current:
					h.late(edit(m.ID, words()), edit(m.ID, words()))
				case op == 3:
					h.write(func(st *memory.Store) error {
						lines, err := st.LedgerAbout(m.ID)
						if err != nil || len(lines) == 0 {
							return err
						}
						_, err = st.Revert(lines[r.IntN(len(lines))].ID, writer())
						return err
					})
				case op == 4 && current:
					var other memory.Memory
					h.w.store(h.who.User, func(st *memory.Store) error {
						all, err := st.List()
						other = all[r.IntN(len(all))]
						return err
					})
					if other.ID != m.ID && other.State == memory.StateCurrent {
						h.write(func(st *memory.Store) error { _, err := st.SupersedeAs(m.ID, other.ID, "새것", writer()); return err })
					}
				case op == 5 && current:
					action := "pin"
					if m.Pinned {
						action = "unpin"
					}
					h.write(func(st *memory.Store) error {
						_, err := st.Update(memory.UpdateInput{ID: m.ID, Action: action, Who: writer()})
						return err
					})
				case op == 6:
					to := ids[r.IntN(len(ids))]
					h.write(func(st *memory.Store) error {
						_, _, err := st.Link(memory.LinkInput{From: m.ID, To: to, Origin: "user", Who: writer()})
						return err
					})
				case op == 7 && current:
					h.on("memory_update", removal(m.ID))
				case op == 8:
					h.write(func(st *memory.Store) error {
						_, err := st.RestoreVersion(m.ID, r.IntN(m.Version)+1, writer())
						return err
					})
				case op == 9 && current:
					h.laptop.learn(h.laptop.report(h.laptop.at(),
						memory.LearnItem{Kind: memory.LearnMerge, MemoryID: m.ID, Absorb: []string{ids[r.IntN(len(ids))]}},
						memory.LearnItem{Kind: memory.LearnRemove, MemoryID: ids[r.IntN(len(ids))], Note: "정리"}), time.Second)
				case op == 10:
					h.write(func(st *memory.Store) error {
						splits, err := st.OpenSplits(nil)
						if err != nil {
							return err
						}
						for id, s := range splits {
							_, err := st.ChooseSplit(memory.SplitChoice{Mark: s[0].ID, Memory: id, Lost: r.IntN(2) == 0, Seen: h.version(st, id)}, web)
							return err
						}
						return nil
					})
				case op == 11 && r.IntN(3) == 0:
					h.write(func(st *memory.Store) error {
						history, err := st.History(m.ID)
						if err != nil {
							return err
						}
						result, err := st.Forget(memory.ForgetInput{IDs: []string{m.ID}, Reason: "시험", Who: h.terminal(h.laptop)})
						if err != nil || !slices.Contains(result.Forgotten, m.ID) {
							return err
						}
						for _, v := range history {
							gone = append(gone, v.Memory.Title, v.Memory.Body)
						}
						return nil
					})
				case op == 12:
					other := fact("옮겨 온 " + words())
					h.importsLinked([]memory.Memory{other}, []cloudapi.ImportLink{{From: other.ID, To: m.ID, Kind: "related", Origin: "user"}})
				default:
					continue
				}
				if step%15 == 14 {
					h.walks(fmt.Sprintf("%d번째(%d)", step, op), h.stillGone(gone))
				}
			}
			h.walks("끝", h.stillGone(gone))
		})
	}
}

func (h *history) version(st *memory.Store, id string) int {
	m, err := st.Get(id)
	if err != nil {
		h.w.t.Fatal(err)
	}
	return m.Version
}

// stillGone are the texts of gone that no memory that is left has.
func (h *history) stillGone(gone []string) (out []string) {
	var left strings.Builder
	h.w.store(h.who.User, func(st *memory.Store) error {
		all, err := st.List()
		for _, m := range all {
			left.WriteString(m.Title + "\n" + m.Body + "\n")
			history, err := st.History(m.ID)
			if err != nil {
				return err
			}
			for _, v := range history {
				left.WriteString(v.Memory.Title + "\n" + v.Memory.Body + "\n")
			}
		}
		return err
	})
	for _, s := range gone {
		if s != "" && !strings.Contains(left.String(), s) {
			out = append(out, s)
		}
	}
	return out
}

// 끊긴 컴퓨터의 쓰기는 쓴 때보다 늦게 원장에 적힌다. 한 화면에서 한 변경의 때는 하나(이력이 적는 쓴 때)이고, 묶음이 나뉘는 도착한
// 때가 다르면 그것은 「서버에는」이라고 덧붙여 말한다.
func TestChanges_늦게_온_변경의_때는_이력이_말하는_쓴_때이고_도착한_때를_덧붙인다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	stamp := regexp.MustCompile(`^(.*? UTC)에 `)
	arrivedAt := regexp.MustCompile(`서버에는 (.*? UTC)에 도착했습니다`)
	// late는 서재 컴퓨터가 끊긴 동안 한 쓰기를 세 시간 뒤에 보내고, 그 앞에 laptop이 다른 일을 한다.
	for name, prepare := range map[string]func(h *history, id string) (change string){
		"적용된 고침": func(h *history, id string) string {
			h.desk.sync()
			late := h.desk.make("memory_update", edit(id, "늦게 온 글이다."))
			h.w.later(3 * time.Hour)
			h.desk.send(late, time.Second)
			return h.w.lines(h.who.User)[0].ID
		},
		"밀린 고침": func(h *history, id string) string {
			h.desk.sync()
			late := h.desk.make("memory_update", edit(id, "늦게 온 글이다."))
			h.w.later(3 * time.Hour)
			h.on("memory_update", edit(id, "먼저 닿은 글이다."))
			h.desk.send(late, time.Second)
			return h.w.lines(h.who.User)[0].ID
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			id := h.seed("가")
			change := prepare(h, id)
			body := h.page("/changes/" + change + "/" + id)
			when := whenOf(body)
			wrote := stamp.FindStringSubmatch(when)
			came := arrivedAt.FindStringSubmatch(when)
			if wrote == nil || came == nil || wrote[1] == came[1] {
				t.Fatalf("제목 아래 %q", when)
			}
			article := plainText(body[strings.Index(body, `<ol class="ver">`):])
			if !strings.Contains(article, wrote[1]+"에 서재 컴퓨터") || strings.Contains(article, came[1]+"에 서재 컴퓨터") {
				t.Errorf("제목 아래 %q의 쓴 때가 이력에 없다:\n%s", when, article)
			}
		})
	}
	t.Run("바로 쓴 변경", func(t *testing.T) {
		h := newHistory(t)
		id := h.seed("가")
		h.w.later(time.Hour)
		h.revise(h.session("s-b"), id, "고친 글이다.")
		change := h.w.lines(h.who.User)[0].ID
		if when := whenOf(h.page("/changes/" + change + "/" + id)); strings.Contains(when, "도착") {
			t.Errorf("제목 아래 %q", when)
		}
	})
	// 늦게 온 되돌리기도 되돌린 때를 이력의 때로 말한다: 목록의 줄과 제목 아래가 같다.
	t.Run("늦게 온 되돌리기", func(t *testing.T) {
		h := newHistory(t)
		id := h.seed("가")
		h.on("memory_update", edit(id, "고친 글이다."))
		change := h.w.lines(h.who.User)[0].ID
		h.desk.sync()
		late := h.desk.make("memory_revert", map[string]any{"change": change})
		h.w.later(3 * time.Hour)
		h.desk.send(late, time.Second)
		body := h.page("/changes/" + change + "/" + id)
		when := whenOf(body)
		m := regexp.MustCompile(`· (.*? UTC)에 서재 컴퓨터[^·]*되돌렸습니다`).FindStringSubmatch(when)
		if m == nil {
			t.Fatalf("제목 아래 %q", when)
		}
		article := plainText(body[strings.Index(body, `<ol class="ver">`):])
		if !strings.Contains(article, m[1]+"에 서재 컴퓨터") {
			t.Errorf("되돌린 때 %q가 이력에 없다:\n%s", m[1], article)
		}
		list := plainText(body[:strings.Index(body, `<article`)])
		if !strings.Contains(list, m[1]+"에 서재 컴퓨터") {
			t.Errorf("목록의 줄에 되돌린 때 %q가 없다:\n%s", m[1], list)
		}
	})
}

// 메뉴의 수를 세느라 기억 DB를 만들지 않는다.
func TestChanges_기억을_저장한_적_없는_계정은_메뉴를_보아도_DB가_생기지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newPublicWeb(t)
	who := w.someone("하영")
	for _, path := range []string{"/connections", "/account"} {
		got := w.browser().get(path, who.cookie)
		if body := got.Body.String(); got.Code != http.StatusOK || menuCurrent.MatchString(body) {
			t.Fatalf("%s: %d\n%s", path, got.Code, body)
		}
	}
	if _, err := os.Stat(filepath.Dir(w.spaceFile(who.User))); !os.IsNotExist(err) {
		t.Errorf("메뉴를 보기만 했는데 폴더가 생겼다: %v", err)
	}
}

// 두 글의 표시를 DB의 오류로 못 읽고 센 수는 기억해 두지 않는다: 순번이 그대로라 다시 세지 않게 된다.
func TestChanges_읽기_오류로_센_메뉴의_수는_기억해_두지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	id := madeID(t, h.on("memory_save", rule("휴지통", "지운 것은 휴지통에 둔다.", "휴지통")))
	h.late(edit(id, "지운 것은 7일 동안 둔다."), edit(id, "지운 것은 30일 동안 둔다."))
	// 표의 칸 이름을 잠깐 바꿔 두 글의 표시만 못 읽게 한다.
	rename := func(from, to string) {
		h.must(func(st *memory.Store) error {
			_, err := st.DB().Exec(`ALTER TABLE audit_flags RENAME COLUMN ` + from + ` TO ` + to)
			return err
		})
	}
	rename("resolved_at", "resolved_at_away")
	if body := h.page("/connections"); menuSplits.MatchString(body) || menuNumber(menuCurrent, body) != 1 {
		t.Fatalf("바탕: 두 글만 못 읽어야 한다 %s", h.w.log)
	}
	rename("resolved_at_away", "resolved_at")
	if got := menuNumber(menuSplits, h.page("/connections")); got != 1 {
		t.Errorf("두 글의 수 %d", got)
	}
}

// 메뉴의 「연결」 곁 수는 연결 화면 제목의 수(끊지 않은 연결)와 같다.
func TestMenu_연결의_수는_연결_화면의_제목과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	menu := regexp.MustCompile(`id="menu-connections"[^>]*>([0-9]+)<`)
	title := regexp.MustCompile(`</h1><small>([0-9]+)</small>`)
	h := newHistory(t) // 연결 셋: 기기, 거실 노트북, 서재 컴퓨터
	// 끊은 연결은 세지 않는다.
	if err := h.w.accounts.Revoke(h.who.ID, h.desk.dev.ID); err != nil {
		t.Fatal(err)
	}
	if got := menuNumber(title, h.page("/connections")); got != 2 {
		t.Fatalf("바탕: 연결 화면의 수 %d", got)
	}
	for _, path := range []string{"/connections", "/account", "/changes", "/memories"} {
		if got := menuNumber(menu, h.page(path)); got != 2 {
			t.Errorf("%s의 메뉴: %d", path, got)
		}
	}
	// 연결이 없으면 수를 두지 않는다.
	w := newPublicWeb(t)
	userWith(t, w.accounts, "하늘", goodPassword)
	if body := w.browser().get("/account", w.browser().login("하늘", goodPassword)).Body.String(); menu.MatchString(body) || !strings.Contains(body, `href="/connections"`) {
		t.Errorf("연결이 없는 계정의 메뉴:\n%s", body)
	}
	// 세지 못하면 수 없이 나온다.
	if _, err := h.w.accounts.db.Exec(`ALTER TABLE devices RENAME COLUMN name TO name_away`); err != nil {
		t.Fatal(err)
	}
	if body := h.page("/account"); menu.MatchString(body) || !strings.Contains(body, `href="/connections"`) {
		t.Errorf("세지 못한 메뉴:\n%s", body)
	}
}

// 연결은 원장의 줄에 한 끝을 주어로 적힌다. 반대쪽 끝의 기억으로 연 화면도 「바꿨습니다」가 아니라 이은 일로 말한다.
func TestChanges_이은_변경은_어느_끝으로_열어도_이은_일로_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	said := func(change, id, want string) {
		t.Helper()
		if got := whenOf(h.page("/changes/" + change + "/" + id)); !strings.HasSuffix(got, " "+want) {
			t.Errorf("제목 아래 %q, 바라는 끝 %q", got, want)
		}
	}
	newest := func() string { return h.w.lines(h.who.User)[0].ID }
	ids := h.plain("가", "나")

	// 두 기억만 이은 줄은 두 끝이 같은 말을 한다.
	line := h.linkOnly(ids["가"], ids["나"])
	first := whenOf(h.page("/changes/" + line + "/" + ids["가"]))
	if second := whenOf(h.page("/changes/" + line + "/" + ids["나"])); second != first || !strings.HasSuffix(first, " 기억을 이었습니다") {
		t.Errorf("두 끝의 말 %q, %q", first, second)
	}

	// 새 기억이 이으며 저장되면 줄의 주어는 새 기억이다.
	h.w.later(time.Minute)
	from := h.saveLinked(h.session("s-c"), "다", ids["가"])
	said(newest(), ids["가"], "「이은 다」 기억과 이었습니다")

	// 뗀 것은 뗀 일로 말한다.
	h.w.later(time.Minute)
	h.must(func(st *memory.Store) error {
		_, err := st.Unlink(from.ID, ids["가"], memory.LinkOriginAI, "뗌", h.session("s-d"))
		return err
	})
	change := newest()
	for _, id := range []string{ids["가"], from.ID} {
		if got := whenOf(h.page("/changes/" + change + "/" + id)); !strings.HasSuffix(got, "연결을 뗐습니다") {
			t.Errorf("뗀 줄의 제목 아래 %q", got)
		}
	}
}
