package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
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
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 기억 화면의 「마지막 변경 되돌리기」 시험이다. 어느 줄을 되돌려야 했는지를 원장에서 구하지 않는다: 제품의 판정을 다시 쓴 시험은 그
// 판정의 구멍을 함께 놓친다. 누르기 앞뒤의 저장소와, 누르기 전에 화면이 한 말만 견준다.

// heldMemory is what a person sees of a memory: no version number and no time but the number of its version, which only
// whole uses.
type heldMemory struct {
	seen             string // 글, 상태, 대신한 기억, 핵심, 연결, 출처, 두 글의 표시
	title, state, by string
	version          int
}

func (m heldMemory) whole() string { return fmt.Sprint(m.seen, " 버전 ", m.version) }

// held is every memory of who, by id.
func (h *history) held() map[string]heldMemory {
	h.w.t.Helper()
	out := map[string]heldMemory{}
	h.w.store(h.who.User, func(st *memory.Store) error {
		ms, err := st.List()
		if err != nil {
			return err
		}
		links, err := st.Links()
		if err != nil {
			return err
		}
		splits, err := st.OpenSplits(nil)
		if err != nil {
			return err
		}
		for _, m := range ms {
			whole, err := st.Get(m.ID)
			if err != nil {
				return err
			}
			var ends, sources []string
			for _, l := range links {
				if l.A == m.ID || l.B == m.ID {
					ends = append(ends, l.A+"-"+l.B)
				}
			}
			for _, s := range whole.Sources {
				sources = append(sources, s.Kind+" "+s.Ref+" "+s.Excerpt)
			}
			slices.Sort(ends)
			slices.Sort(sources)
			out[m.ID] = heldMemory{title: m.Title, state: m.State, by: m.SupersededBy, version: m.Version,
				seen: fmt.Sprintf("%q %q %s %q 핵심 %v %s %q 연결 %q 출처 %q 두 글 %v", m.Title, m.Body, m.State, m.SupersededBy, m.Pinned, m.Scope,
					m.Topic, ends, sources, len(splits[m.ID]) > 0)}
		}
		return nil
	})
	return out
}

// unlike are the memories that differ between was and now. A memory that was not there yet is one out of use now.
func unlike(was, now map[string]heldMemory, show func(heldMemory) string) (out []string) {
	for id, m := range now {
		if old, ok := was[id]; ok && show(old) != show(m) || !ok && m.state == memory.StateCurrent {
			out = append(out, id)
		}
	}
	for id := range was {
		if _, ok := now[id]; !ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// noteLoose notes the memories left replaced by one that is removed, and gives those that never were so before. 사람이 대신한
// 기억을 치우면 그렇게 되고, 그 치움을 다시 적용하거나 그 뒤의 되살림을 되돌려도 그때로 돌아간다: 그것은 새로 생긴 것이 아니다.
func (h *history) noteLoose() (fresh []string) {
	h.w.t.Helper()
	held := h.held()
	for id, m := range held {
		if pair := id + "가 치워진 " + m.by; m.state == memory.StateSuperseded && held[m.by].state == memory.StateRemoved && !h.loose[pair] {
			if h.loose == nil {
				h.loose = map[string]bool{}
			}
			h.loose[pair] = true
			fresh = append(fresh, pair)
		}
	}
	return fresh
}

func seenOf(m heldMemory) string { return m.seen }

var (
	othersSaid = regexp.MustCompile(`다른 기억 (\d+)개도 함께 바뀝니다`)
	saysLine   = regexp.MustCompile(`<p class="says" id="press-memory-says">(.*?)</p>`)
	whenLine   = regexp.MustCompile(`<p class="when">(.*?)</p>`)
)

// saidOf is the small text beside the button of a memory on body, "" for none.
func saidOf(body string) string {
	if m := saysLine.FindStringSubmatch(body); m != nil {
		return plainText(m[1])
	}
	return ""
}

// whenOf is the sentence under the title of the memory on body.
func whenOf(body string) string {
	if m := whenLine.FindStringSubmatch(body); m != nil {
		return plainText(m[1])
	}
	return ""
}

// pressPane presses the button above the memory id, which is on the screen at path, and checks that it did what the
// screen said before: as many other memories changed as it named, and a memory that went out of use was said to. ok is
// false when there is no button or the press was refused, and body is the screen it was pressed on.
func (h *history) pressPane(path, id string) (body string, ok bool) {
	t := h.w.t
	t.Helper()
	body = h.page(path)
	found := buttonsByID(body, "press-memory")
	if len(found) == 0 {
		if saidOf(body) != "" {
			t.Errorf("%s: 단추가 없는데 곁의 글 %q", path, saidOf(body))
		}
		return body, false
	}
	p := found[0]
	was := h.held()
	got := h.press(p)
	now := h.held()
	if got.Code == http.StatusConflict {
		if changed := unlike(was, now, heldMemory.whole); len(changed) > 0 {
			t.Errorf("%s: 거절했는데 %v가 바뀌었다", path, changed)
		}
		return body, false
	} else if got.Code != http.StatusSeeOther {
		t.Fatalf("%s %v: %d\n%s\n%s", p.action, p.form, got.Code, plainText(got.Body.String()), h.w.log)
	}
	named, others := 0, slices.DeleteFunc(unlike(was, now, heldMemory.whole), func(other string) bool { return other == id })
	if m := othersSaid.FindStringSubmatch(p.name); m != nil {
		named, _ = strconv.Atoi(m[1])
	}
	if named != len(others) {
		t.Errorf("%s의 %q: 다른 기억 %d개가 바뀌었다", path, p.name, len(others))
		for _, other := range others {
			t.Logf("%s\n  앞 %s\n  뒤 %s", other, was[other].whole(), now[other].whole())
		}
	}
	said := saidOf(body)
	gone, replaced := strings.Contains(said, "이 기억이 치워집니다"), strings.Contains(said, "이 기억이 대체됩니다")
	left := was[id].state == memory.StateCurrent && now[id].state != memory.StateCurrent
	if wantGone := left && now[id].state == memory.StateRemoved; gone != wantGone {
		t.Errorf("%s: 누르기 전의 글 %q, 누른 뒤의 상태 %s", path, said, now[id].state)
	}
	if wantReplaced := left && now[id].state == memory.StateSuperseded; replaced != wantReplaced {
		t.Errorf("%s: 누르기 전의 글 %q, 누른 뒤의 상태 %s", path, said, now[id].state)
	}
	for _, pair := range h.noteLoose() {
		t.Errorf("%s의 %q 뒤: %s에 대체된 채 남는다", path, p.name, pair)
	}
	return body, true
}

// undoCase is a thing done to memories and what the button above each of them should do after it.
type undoCase struct {
	name string
	// make makes the memories and gives their ids by name, and the thing done. ordered says whether 가 should have a
	// smaller id than 나, which is the order a link keeps its ends in.
	make func(h *history, ordered bool) (ids map[string]string, deed func())
	want map[string]string // 기억의 이름 → 바라는 결과
	did  string            // 가의 화면이 이 변경을 부르는 말: 단추 곁의 글이나 제목 아래의 문장에 있다
	both bool              // id의 두 차례를 모두 본다
}

const (
	wantAsBefore = "그 일 직전과 같아진다"
	wantEarlier  = "그 일은 남고 그 앞의 일(그 기억의 저장)이 되돌려진다"
	wantNoButton = "단추가 없다"
)

// seed saves a fact named name, in a session of its own.
func (h *history) seed(name string) string {
	h.w.later(time.Minute)
	return h.save(h.session("s-"+name), memory.KindFact, name, name+"의 글이다.", "").ID
}

// pair saves 가 and 나 in the session s-가, with the id of 가 the smaller one or not.
func (h *history) pair(ordered bool) map[string]string {
	h.w.t.Helper()
	var two []string
	for _, title := range []string{"하나", "둘"} {
		h.w.later(time.Minute)
		two = append(two, h.save(h.session("s-가"), memory.KindFact, title, title+"의 글이다.", "").ID)
	}
	if two[0] < two[1] != ordered {
		slices.Reverse(two)
	}
	return map[string]string{"가": two[0], "나": two[1]}
}

// must makes a write that the store has to take.
func (h *history) must(do func(st *memory.Store) error) {
	h.w.t.Helper()
	if err := h.w.server.spaces.maintain(h.who.Space, do); err != nil {
		h.w.t.Fatal(err)
	}
}

// again saves the memory id once more in its own words, in the session it was saved in. with adds what the save does
// beside it.
func (h *history) again(id, session string, with func(*memory.SaveInput)) {
	h.w.t.Helper()
	m := h.w.memory(h.who.User, id)
	in := memory.SaveInput{Kind: m.Kind, Title: m.Title, Body: m.Body, Topic: m.Topic, Scope: m.Scope,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: m.Body + " 다시 말했다."}, Who: h.session(session)}
	with(&in)
	h.must(func(st *memory.Store) error {
		got, err := st.Save(in)
		if err == nil && got.ID != id {
			err = fmt.Errorf("같은 글이 다른 기억 %s가 됐다", got.ID)
		}
		return err
	})
}

// mergeInto has the cleanup of the laptop merge the memory gone into kept.
func (h *history) mergeInto(kept, gone string) {
	h.w.t.Helper()
	in := h.laptop.report(h.laptop.at(), memory.LearnItem{Kind: memory.LearnMerge, MemoryID: kept, Absorb: []string{gone}, Note: "같은 말이다."})
	_, res := h.laptop.learn(in, time.Second)
	if len(res.Items) != 1 || !res.Items[0].Applied {
		h.w.t.Fatalf("합치지 못했다: %+v", res)
	}
}

// plain are memories saved one by one, without a care for the order of their ids.
func (h *history) plain(names ...string) map[string]string {
	ids := map[string]string{}
	for _, name := range names {
		ids[name] = h.seed(name)
	}
	return ids
}

func undoCases() []undoCase {
	all := func(want string, names ...string) map[string]string {
		out := map[string]string{}
		for _, name := range names {
			out[name] = want
		}
		return out
	}
	who := func(h *history) memory.Who { return h.terminal(h.laptop) }
	// one is a case of one memory 가 whose deed is a write of the store.
	one := func(name, did string, deed func(h *history, st *memory.Store, id string) error) undoCase {
		return undoCase{name: name, did: did, want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("가")
			return ids, func() { h.must(func(st *memory.Store) error { return deed(h, st, ids["가"]) }) }
		}}
	}
	// linking is a case of 가 and 나 whose deed links them.
	linking := func(name string, want map[string]string, did string, deed func(h *history, ids map[string]string)) undoCase {
		return undoCase{name: name, did: did, want: want, both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			return ids, func() { deed(h, ids) }
		}}
	}
	seated := func(h *history, name, body string) string {
		h.w.later(time.Minute)
		return h.save(h.session("s-"+name), memory.KindDecision, name, body, "배포").ID
	}
	return []undoCase{
		{name: "처음 저장", did: "저장", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{}
			return ids, func() { ids["가"] = h.seed("가") }
		}},
		{name: "같은 주제로 저장해 대체", did: "옛 기억 대신 저장", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"다": seated(h, "다", "배포는 금요일이다.")}
			return ids, func() { ids["가"] = seated(h, "가", "배포는 목요일이다.") }
		}},
		{name: "같은 글로 다시 저장하며 대체", did: "대체", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("다", "가")
			return ids, func() {
				h.again(ids["가"], "s-가", func(in *memory.SaveInput) { in.Supersedes = []string{ids["다"]} })
			}
		}},
		// 가는 출처만 얻었고 다를 쓴 줄이다. 지운 뒤에는 무엇을 한 줄인지 분명하지 않다: 건너뛰면 가의 처음 저장이 되돌려진다.
		{name: "같은 글로 다시 저장하며 대체한 뒤 다를 완전히 지움", want: all(wantNoButton, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("다", "가")
			return ids, func() {
				h.again(ids["가"], "s-가", func(in *memory.SaveInput) { in.Supersedes = []string{ids["다"]} })
				h.w.later(time.Minute)
				h.forget(ids["다"])
				delete(ids, "다")
			}
		}},
		{name: "같은 글로 다시 저장하며 대체하고 이은 뒤 다를 완전히 지움", want: all(wantNoButton, "가"), both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			ids["다"] = h.seed("다")
			return ids, func() {
				h.again(ids["가"], "s-가", func(in *memory.SaveInput) {
					in.Supersedes, in.Links = []string{ids["다"]}, []memory.LinkTo{{ID: ids["나"]}}
				})
				h.w.later(time.Minute)
				h.forget(ids["다"])
				delete(ids, "다")
			}
		}},
		// 가의 글이 다의 id를 말하면 다를 지울 때 가의 앞 모습도 줄에서 빠진다: 가를 고친 줄이 연결만 한 것처럼 보인다.
		{name: "다를 말하는 가를 고치며 나에 이은 뒤 다를 완전히 지움", want: all(wantNoButton, "가"), both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			gone := h.seed("다")
			h.revise(h.session("s-b"), ids["가"], gone+"을 함께 본다.")
			h.w.later(time.Minute)
			return ids, func() {
				args := edit(ids["가"], "혼자 본다.")
				args["version"], args["link"] = 2, []any{map[string]any{"id": ids["나"]}}
				h.on("memory_update", args)
				h.w.later(time.Minute)
				h.forget(gone)
			}
		}},
		{name: "다를 가로 대체", did: "대체", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("다", "가")
			return ids, func() {
				h.must(func(st *memory.Store) error {
					_, err := st.SupersedeAs(ids["다"], ids["가"], "새것", who(h))
					return err
				})
			}
		}},
		// 대체 줄은 살아 있지만 다가 그 뒤로 바뀌어 되돌릴 수 없다. 가를 쓴 줄도 아니라 가의 화면에서 더 할 일이 없다.
		{name: "가로 대체된 다를 되살림", want: map[string]string{"가": wantNoButton, "다": wantAsBefore}, make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("다", "가")
			h.must(func(st *memory.Store) error {
				_, err := st.SupersedeAs(ids["다"], ids["가"], "새것", who(h))
				return err
			})
			return ids, func() { h.follow(buttonAt(h, ids["다"], "되살리기: 버전 1")) }
		}},
		{name: "배우는 정리가 다를 가에 합침", want: all(wantNoButton, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("다", "가")
			return ids, func() { h.mergeInto(ids["가"], ids["다"]) }
		}},
		{name: "같은 글로 다시 저장", did: "출처", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("가")
			return ids, func() { h.again(ids["가"], "s-가", func(*memory.SaveInput) {}) }
		}},
		linking("같은 글로 다시 저장하며 이음", all(wantAsBefore, "가", "나"), "연결", func(h *history, ids map[string]string) {
			h.again(ids["가"], "s-가", func(in *memory.SaveInput) { in.Links = []memory.LinkTo{{ID: ids["나"]}} })
		}),
		linking("연결만 더한 고침", all(wantAsBefore, "가", "나"), "연결", func(h *history, ids map[string]string) {
			if h.linkOnly(ids["가"], ids["나"]) == "" {
				h.w.t.Fatal("잇지 못했다")
			}
		}),
		linking("두 기억을 이음", all(wantAsBefore, "가", "나"), "연결", func(h *history, ids map[string]string) {
			h.must(func(st *memory.Store) error {
				_, _, err := st.Link(memory.LinkInput{From: ids["가"], To: ids["나"], Origin: memory.LinkOriginAI, Who: h.session("s-l")})
				return err
			})
		}),
		linking("저장한 뒤에 이음", all(wantAsBefore, "가", "나"), "연결", func(h *history, ids map[string]string) {
			h.must(func(st *memory.Store) error {
				return st.LinkSaved(ids["가"], []memory.LinkTo{{ID: ids["나"]}}, h.session("s-l"))
			})
		}),
		{name: "연결을 뗌", did: "연결", want: all(wantAsBefore, "가", "나"), both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			h.linkOnly(ids["가"], ids["나"])
			return ids, func() {
				h.must(func(st *memory.Store) error {
					_, err := st.Unlink(ids["가"], ids["나"], memory.LinkOriginAI, "", h.session("s-l"))
					return err
				})
			}
		}},
		{name: "옮겨 온 연결", want: all(wantNoButton, "가", "나"), both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			a, b := h.seed("라"), h.seed("마")
			return ids, func() {
				h.importsLinked(nil, []cloudapi.ImportLink{{From: ids["가"], To: ids["나"], Origin: memory.LinkOriginAI}, {From: a, To: b, Origin: memory.LinkOriginAI}})
			}
		}},
		{name: "가를 나와 라에 한꺼번에 이음", did: "연결", want: all(wantAsBefore, "가", "나", "라"), both: true, make: func(h *history, ordered bool) (map[string]string, func()) {
			ids := h.pair(ordered)
			ids["라"] = h.seed("라")
			return ids, func() {
				h.on("memory_update", map[string]any{"id": ids["가"], "link": []any{map[string]any{"id": ids["나"]}, map[string]any{"id": ids["라"]}}})
			}
		}},
		linking("나를 고치며 가에 이음", map[string]string{"가": wantEarlier, "나": wantAsBefore}, "저장", func(h *history, ids map[string]string) {
			args := edit(ids["나"], "나의 고친 글이다.")
			args["link"] = []any{map[string]any{"id": ids["가"]}}
			h.on("memory_update", args)
		}),
		linking("나를 고치며 가에 이은 뒤 나를 완전히 지움", map[string]string{"가": wantEarlier}, "저장", func(h *history, ids map[string]string) {
			args := edit(ids["나"], "나의 고친 글이다.")
			args["link"] = []any{map[string]any{"id": ids["가"]}}
			h.on("memory_update", args)
			h.w.later(time.Minute)
			h.forget(ids["나"])
			delete(ids, "나")
		}),
		linking("라를 저장하며 가에 이은 뒤 라를 완전히 지움", map[string]string{"가": wantEarlier}, "저장", func(h *history, ids map[string]string) {
			m := h.saveLinked(h.session("s-라"), "라의 글이다.", ids["가"])
			h.w.later(time.Minute)
			h.forget(m.ID)
		}),
		{name: "가에 이으며 나를 저장", did: "저장", want: map[string]string{"가": wantEarlier, "나": wantAsBefore}, make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("가")
			return ids, func() { ids["나"] = h.saveLinked(h.session("s-나"), "나의 글이다.", ids["가"]).ID }
		}},
		one("고침", "고쳤습니다", func(h *history, st *memory.Store, id string) error {
			body := "가의 고친 글이다."
			_, err := st.Update(memory.UpdateInput{ID: id, Body: &body, Who: h.session("s-b")})
			return err
		}),
		one("치움", "치웠습니다", func(h *history, st *memory.Store, id string) error {
			state := memory.StateRemoved
			_, err := st.Update(memory.UpdateInput{ID: id, State: &state, Action: state, Reason: "낡았다", Who: who(h)})
			return err
		}),
		one("핵심에 올림", "핵심", func(h *history, st *memory.Store, id string) error {
			_, _, err := st.SetPin(id, true, who(h))
			return err
		}),
		one("확인함", "확인", func(h *history, st *memory.Store, id string) error { _, err := st.Reviewed(id, who(h)); return err }),
		{name: "핵심에서 내림", did: "핵심", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("가")
			h.must(func(st *memory.Store) error { _, _, err := st.SetPin(ids["가"], true, who(h)); return err })
			return ids, func() { h.must(func(st *memory.Store) error { _, err := st.Unpin(ids["가"], who(h)); return err }) }
		}},
		{name: "앞 버전으로 되살리며 같은 주제의 기억을 대체", did: "되살림, 대체", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"가": seated(h, "가", "배포는 월요일이다.")}
			h.on("memory_update", removal(ids["가"]))
			ids["다"] = seated(h, "다", "배포는 화요일이다.")
			return ids, func() { h.follow(buttonAt(h, ids["가"], "되살리기: 버전 1")) }
		}},
		{name: "두 글 가운데 지금 글을 고름", did: "두 글 고름", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"가": h.splitMemory()}
			return ids, func() { h.follow(buttonAt(h, "/changes?split="+ids["가"], "이 글 그대로 두기")) }
		}},
		{name: "두 글 가운데 다른 글을 고름", did: "웹에서 고쳤습니다", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"가": h.splitMemory()}
			return ids, func() { h.follow(buttonAt(h, "/changes?split="+ids["가"], "이 글로 바꾸기")) }
		}},
		{name: "끊긴 컴퓨터의 되돌리기가 늦게 옴", did: "되돌렸습니다", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := h.plain("가")
			h.on("memory_update", edit(ids["가"], "가의 고친 글이다."))
			line := h.w.lines(h.who.User)[0].ID
			h.desk.sync()
			late := h.desk.make("memory_revert", map[string]any{"change": line})
			h.w.later(time.Hour)
			for range 2 {
				h.revert(who(h), ids["가"])
				h.w.later(time.Hour)
			}
			return ids, func() { h.desk.send(late, time.Second) }
		}},
		{name: "제품 이름 바꾸기", did: "적용 대상을", want: all(wantAsBefore, "가", "나"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"가": h.scoped("가", "product:shop", ""), "나": h.scoped("나", "product:shop", "")}
			return ids, func() {
				h.must(func(st *memory.Store) error {
					_, err := st.RenameProduct("shop", "store", false, func() error { return nil })
					return err
				})
			}
		}},
		{name: "하루 정리가 제품을 정함", did: "적용 대상을", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"가": h.scoped("가", place.ScopeUnknown, "/home/ha/shop")}
			return ids, func() {
				h.must(func(st *memory.Store) error {
					moved, err := st.MoveUnknownIn(place.Map{"shop": {Match: []string{"/home/ha/shop"}}}, "/home/ha")
					if err == nil && len(moved) == 0 {
						err = fmt.Errorf("옮긴 것이 없다")
					}
					return err
				})
			}
		}},
		{name: "기한이 지나 치움", did: "치웠습니다", want: all(wantAsBefore, "가"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{}
			h.must(func(st *memory.Store) error {
				m, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: "가", Body: "이번 주만 쓴다.", Scope: memory.ScopeGlobal,
					Retention: memory.RetentionVolatile, TTLDays: 1, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "이번 주만 쓴다."}, Who: h.session("s-a")})
				ids["가"] = m.ID
				return err
			})
			h.w.later(72 * time.Hour)
			return ids, func() {
				h.must(func(st *memory.Store) error { _, err := st.ReviewDue(); return err })
			}
		}},
		{name: "들여온 기억이 같은 주제의 기억을 대체", did: "대체", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"다": seated(h, "다", "배포는 금요일이다.")}
			h.w.later(time.Hour)
			return ids, func() { ids["가"] = h.importSeat() }
		}},
		{name: "스키마 이전이 같은 주제의 기억을 대체", did: "대체", want: all(wantAsBefore, "가", "다"), make: func(h *history, _ bool) (map[string]string, func()) {
			ids := map[string]string{"다": seated(h, "다", "배포는 금요일이다.")}
			h.w.later(time.Hour)
			return ids, func() {
				ids["가"] = h.importSeat()
				// 이전은 들여오기와 같은 꼴의 줄을 하루 정리의 이름으로 남긴다(schema8.go의 settleSeats).
				db, err := sqlitedb.OpenWith(h.w.spaceFile(h.who.User), sqlitedb.Options{Busy: time.Second})
				if err != nil {
					h.w.t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.Exec(`UPDATE ledger SET proposal_kind=?, channel=?, actor=? WHERE proposal_kind=?`,
					memory.ChangeMigrateSeat, memory.ChannelDaily, memory.ActorAutomation, memory.ChangeImportSeat); err != nil {
					h.w.t.Fatal(err)
				}
			}
		}},
	}
}

// buttonAt is the button name of the screen at, a path or the id of a memory.
func buttonAt(h *history, at, name string) pressable {
	h.w.t.Helper()
	if !strings.HasPrefix(at, "/") {
		at = "/memories/" + at
	}
	return one(h.w.t, h.page(at), name)
}

func (h *history) scoped(name, scope, project string) (id string) {
	h.w.t.Helper()
	h.w.later(time.Minute)
	h.must(func(st *memory.Store) error {
		m, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: name, Body: name + "의 글이다.", Scope: scope, Project: project,
			Source: memory.Source{Kind: memory.SourceQuote, Excerpt: name}, Who: h.session("s-" + name)})
		id = m.ID
		return err
	})
	return id
}

// importSeat moves in a decision of the topic 배포 that was written just now.
func (h *history) importSeat() string {
	h.w.t.Helper()
	m := h.w.aged(memory.KindDecision, "가", 1000, 1000, quoted("배포는 목요일이다."), func(m *memory.Memory) { m.Topic = "배포" })
	h.w.imports(h.who, m)
	return m.ID
}

// kindsSince are the kinds of the lines of the ledger written after the newest was written lines ago.
func (h *history) kindsSince(had int) (out []string) {
	h.w.t.Helper()
	lines := h.w.lines(h.who.User) // 새것부터
	for _, e := range lines[:len(lines)-had] {
		out = append(out, e.ProposalKind)
	}
	return out
}

func TestUndo_마지막_변경은_그_일_직전으로_돌리거나_그_앞을_되돌리거나_단추가_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	met := map[string]bool{}
	for _, c := range undoCases() {
		orders := []bool{true}
		if c.both {
			orders = []bool{true, false}
		}
		for _, ordered := range orders {
			name := c.name
			if c.both {
				name += fmt.Sprintf("/가의 id가 작다 %v", ordered)
			}
			t.Run(name, func(t *testing.T) {
				h := newHistory(t)
				ids, deed := c.make(h, ordered)
				h.w.later(time.Minute)
				before, lines := h.held(), len(h.w.lines(h.who.User))
				deed()
				h.noteLoose()
				h.w.later(time.Minute)
				for _, kind := range h.kindsSince(lines) {
					met[kind] = true
				}
				for _, name := range slices.Sorted(maps.Keys(c.want)) {
					h.undoneAs(name, ids[name], before, c.want[name], c.did)
				}
			})
		}
	}
	for _, kind := range changeKinds(t) {
		if !met[kind] {
			t.Errorf("변경의 갈래 %q를 다루는 줄이 표에 없다", kind)
		}
	}
}

// undoneAs presses the button above the memory id twice: once to get want, and once more to have everything as it was
// after the deed. before is how things were before the deed.
func (h *history) undoneAs(name, id string, before map[string]heldMemory, want, did string) {
	t := h.w.t
	t.Helper()
	path := "/memories/" + id
	after := h.held()
	body, ok := h.pressPane(path, id)
	if want == wantNoButton {
		if ok || len(buttonsByID(body, "press-memory")) > 0 {
			t.Errorf("%s의 화면: 단추가 있다", name)
		}
		return
	}
	if !ok {
		t.Errorf("%s의 화면: 누르지 못했다: 단추 %v", name, buttonsByID(body, "press-memory"))
		return
	}
	if said := saidOf(body) + " / " + whenOf(body); name == "가" && !strings.Contains(said, did) {
		t.Errorf("%s의 화면: 무엇을 되돌리는지 말하지 않는다: %q, 바라는 말 %q", name, said, did)
	}
	now := h.held()
	wanted := before
	if want == wantEarlier {
		wanted = map[string]heldMemory{}
		for other, m := range after {
			if other != id {
				wanted[other] = m
			}
		}
	}
	for _, other := range unlike(wanted, now, seenOf) {
		t.Errorf("%s의 화면: %q를 바랐는데 %s가 다르다\n  바란 것 %s\n  된 것 %s", name, want, other, wanted[other].seen, now[other].seen)
	}
	h.w.later(time.Minute)
	if _, ok := h.pressPane(path, id); !ok {
		t.Errorf("%s의 화면: 한 번 더 누르지 못했다", name)
	}
	for _, other := range unlike(after, h.held(), seenOf) {
		t.Errorf("%s의 화면: 한 번 더 눌렀는데 %s가 다르다\n  누르기 전 %s\n  두 번 누른 뒤 %s", name, other, after[other].seen, h.held()[other].seen)
	}
	h.w.later(time.Minute)
}

// changeName is that of a constant of a kind, not of ChangedMemory.
var changeName = regexp.MustCompile(`^Change[A-Z]`)

// changeKinds are the values of the constants Change… of the package memory, the kinds the ledger has.
func changeKinds(t *testing.T) (out []string) {
	t.Helper()
	files, err := filepath.Glob("../memory/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				if v.Type != nil || len(v.Values) != 1 || !changeName.MatchString(v.Names[0].Name) { // ChangeLabel…은 제 형이 있다
					continue
				}
				if lit, ok := v.Values[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					kind, _ := strconv.Unquote(lit.Value)
					out = append(out, kind)
				}
			}
		}
	}
	if len(out) < 18 {
		t.Fatalf("찾은 갈래 %v: 이 시험이 보는 이름이 낡았다", out)
	}
	return out
}

// 어떤 이력에서도 기억 화면의 단추는 누르기 전에 말한 것만 바꾼다(pressPane이 견준다). 한 번 더 누르면 누르기 전으로 돌아온다.
func TestUndo_무작위_이력의_기억_화면은_누르기_전에_말한_것만_바꾼다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	pressed, together, leaving, without := 0, 0, 0, 0
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("무작위 %d", seed), func(t *testing.T) {
			h := newHistory(t)
			ids := h.scrambled(seed+100, 45)
			for _, id := range ids {
				start := h.held()
				for again := range 2 {
					body, ok := h.pressPane("/memories/"+id, id)
					if len(buttonsByID(body, "press-memory")) == 0 {
						without++
					}
					if !ok {
						break
					}
					pressed++
					if strings.Contains(body, "함께 바뀝니다") {
						together++
					}
					if strings.Contains(saidOf(body), "이 기억") {
						leaving++
					}
					if again == 1 {
						for _, other := range unlike(start, h.held(), seenOf) {
							t.Errorf("%s의 화면에서 두 번 눌렀는데 %s가 다르다\n  앞 %s\n  뒤 %s", id, other, start[other].seen, h.held()[other].seen)
						}
					}
					if t.Failed() {
						t.Fatalf("원장 %s", h.told(id))
					}
					h.w.later(time.Minute)
				}
			}
		})
	}
	t.Logf("누른 것 %d, 함께 바뀐다고 말한 것 %d, 이 기억이 쓰이지 않게 된다고 말한 것 %d, 단추가 없는 것 %d", pressed, together, leaving, without)
	if pressed < 40 || together < 15 || leaving < 8 || without < 5 {
		t.Errorf("시험이 길을 다 보지 못한다")
	}
}

// told is the ledger about the memory id, for a failure.
func (h *history) told(id string) string {
	var out strings.Builder
	for _, e := range h.w.lines(h.who.User) {
		fmt.Fprintf(&out, "\n%s %s %s %v 만듦 %v 잇기 %v 떼기 %v 뒤 %v 되돌린 것 %q", map[bool]string{true: "*", false: " "}[slices.Contains(e.Targets, id)],
			e.ID, e.ProposalKind, e.Targets, e.Before.Created, e.Before.Links, e.Before.LinksGone, e.Before.After, e.RevertOf)
	}
	return out.String()
}

// moveIn moves in a decision of the topic 배포 that was written long ago: no line of the ledger tells of it.
func (h *history) moveIn(title, body string) string {
	h.w.t.Helper()
	m := h.w.aged(memory.KindDecision, title, 100_000_000, 100_000_000, quoted(body), func(m *memory.Memory) { m.Topic = "배포" })
	h.w.imports(h.who, m)
	if got := h.w.memory(h.who.User, m.ID); got.State != memory.StateCurrent {
		h.w.t.Fatalf("옮겨 온 기억이 %s", got.State)
	}
	return m.ID
}

func TestUndo_누름이_그사이_온_기억을_대체하면_화면이_그렇게_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	const told = "「옮겨 온 날」 기억은 대체됐습니다"
	for _, c := range []struct {
		name  string
		ready func(h *history, id string) pressable // 누를 단추
	}{
		{"다시 적용", func(h *history, id string) pressable {
			h.follow(buttonAt(h, id, "마지막 변경 되돌리기"))
			h.moveIn("옮겨 온 날", "배포는 수요일이다.")
			return buttonAt(h, id, "함께 다시 적용")
		}},
		{"바뀐 것 화면의 다시 적용", func(h *history, id string) pressable {
			h.follow(buttonAt(h, id, "마지막 변경 되돌리기"))
			h.moveIn("옮겨 온 날", "배포는 수요일이다.")
			return buttonAt(h, "/changes", "다시 적용: 정한 날")
		}},
		{"치운 것을 되돌리기", func(h *history, id string) pressable {
			h.must(func(st *memory.Store) error {
				state := memory.StateRemoved
				_, err := st.Update(memory.UpdateInput{ID: id, State: &state, Reason: "낡았다", Action: state, Who: h.terminal(h.laptop)})
				return err
			})
			h.w.later(time.Minute)
			h.moveIn("옮겨 온 날", "배포는 수요일이다.")
			return buttonAt(h, id, "마지막 변경 함께 되돌리기")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHistory(t)
			id := h.save(h.session("s-a"), memory.KindDecision, "정한 날", "배포는 월요일이다.", "배포").ID
			h.w.later(time.Minute)
			body, _ := h.follow(c.ready(h, id))
			if got := h.w.memory(h.who.User, id); got.State != memory.StateCurrent {
				t.Fatalf("누른 기억이 %s", got.State)
			}
			if got := toastText(body); !strings.Contains(got, told) {
				t.Errorf("알림 %q에 %q가 없다", got, told)
			}
		})
	}
}

// 대체를 되돌렸다가 다시 적용하면 그 대체가 다시 일어난다: 시킨 일이라 따로 말하지 않는다.
func TestUndo_시킨_대체는_그사이_온_기억처럼_말하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	h.save(h.session("s-a"), memory.KindDecision, "옛 날", "배포는 금요일이다.", "배포")
	h.w.later(time.Minute)
	id := h.save(h.session("s-b"), memory.KindDecision, "새 날", "배포는 목요일이다.", "배포").ID
	h.follow(buttonAt(h, id, "마지막 변경 함께 되돌리기"))
	body, _ := h.follow(buttonAt(h, id, "함께 다시 적용"))
	if got := toastText(body); got == "" || strings.Contains(got, "대체됐습니다") {
		t.Errorf("알림 %q", got)
	}
}

func TestUndo_단추_곁의_글은_제목_아래의_문장을_되풀이하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	ids := h.pair(true)
	h.w.later(time.Minute)
	// 제목 아래가 저장을 말한다: 곁에는 치워진다는 것만 적는다.
	if got := saidOf(h.page("/memories/" + ids["나"])); got != "이 기억이 치워집니다" {
		t.Errorf("저장의 곁의 글 %q", got)
	}
	// 연결은 제목 아래의 문장에 없다: 때와 한 일을 적는다.
	h.linkOnly(ids["나"], ids["가"])
	for name, id := range ids {
		body := h.page("/memories/" + id)
		if got := saidOf(body); !regexp.MustCompile(`^오늘 \d\d:\d\d UTC 연결$`).MatchString(got) {
			t.Errorf("%s의 곁의 글 %q", name, got)
		}
		if !strings.Contains(body, `id="press-memory" class="button" aria-label="`) || !strings.Contains(body, `aria-describedby="press-memory-says"`) {
			t.Errorf("%s의 단추가 곁의 글을 가리키지 않는다", name)
		}
	}
	// 고친 것도 제목 아래에 있다.
	h.w.later(time.Minute)
	h.revise(h.session("s-c"), ids["가"], "고친 글이다.")
	if body := h.page("/memories/" + ids["가"]); saidOf(body) != "" || strings.Contains(body, "aria-describedby") {
		t.Errorf("고침의 곁의 글 %q", saidOf(body))
	}
}

// 저장소가 지금은 적지 않는 꼴의 줄도 분명하지 않으면 건너뛰지 않는다.
func TestUndo_연결의_끝으로만_든_것이_분명해야_건너뛴다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	h := newHistory(t)
	ids := h.plain("가", "나", "다")
	ga, na, da := ids["가"], ids["나"], ids["다"]
	line := func(change func(*memory.LedgerChange)) memory.LedgerChange {
		c := memory.LedgerChange{LedgerEntry: memory.LedgerEntry{ID: "l-0123456789ab", Targets: []string{ga, na}},
			Linked: []memory.Link{{ID: "l-00000000000a", A: ga, B: na}}}
		c.Before.Memories, c.Before.After = []memory.Memory{h.w.memory(h.who.User, na)}, map[string]int{ga: 1, na: 2}
		c.Before.Links = []string{"l-00000000000a"}
		change(&c)
		return c
	}
	for name, c := range map[string]struct {
		line memory.LedgerChange
		want bool
	}{
		"연결의 끝":       {line(func(*memory.LedgerChange) {}), true},
		"연결이 없음":      {line(func(c *memory.LedgerChange) { c.Before.Links, c.Linked = nil, nil }), false},
		"다른 둘의 연결":    {line(func(c *memory.LedgerChange) { c.Linked[0].A = da }), false},
		"덧말에 있음":      {line(func(c *memory.LedgerChange) { c.Notes = map[string]any{memory.NoteSaidAgain: ga} }), false},
		"앞 모습이 있음":    {line(func(c *memory.LedgerChange) { c.Before.Memories[0].ID = ga }), false},
		"뗀 출처의 주인":    {line(func(c *memory.LedgerChange) { c.Before.SourcesGone = []memory.GoneSource{{MemoryID: ga}} }), false},
		"대상이 아님":      {line(func(c *memory.LedgerChange) { c.Targets = []string{na} }), false},
		"지운 기억이 있는 줄": {line(func(c *memory.LedgerChange) { c.Before.Forgotten = []string{da} }), false},
	} {
		if got, err := linkedOnly(h.w.memory(h.who.User, ga), c.line, nil); got != c.want || err != nil {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// 끊긴 컴퓨터의 쓰기는 쓴 때보다 늦게 원장에 적힌다. 단추 곁의 때는 이력이 그 버전에 적은 때와 같아야 한다.
func TestUndo_단추_곁의_때는_이력이_말하는_때와_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	id := h.seed("가")
	h.laptop.sync()
	late := h.laptop.make("memory_update", edit(id, "늦게 온 글이다."))
	h.w.later(3 * time.Hour)
	h.laptop.send(late, time.Second)
	body, _ := h.follow(buttonAt(h, id, "마지막 변경 되돌리기")) // 제목 아래가 되돌림을 말하니 곁에 때가 나온다
	at := strings.TrimSuffix(saidOf(body), " 고침")
	if at == saidOf(body) || !strings.Contains(plainText(body), at+"에 거실 노트북의 Claude Code에서 고쳤습니다") {
		t.Errorf("곁의 글 %q의 때가 이력에 없다", saidOf(body))
	}
}

// 옮겨 온 것은 「바뀐 것」에서 한 줄로 합쳐 보이고, 그 가운데 한 변경의 화면의 단추도 합친 것 모두를 떼므로 그 수를 말해야 한다.
func TestUndo_옮겨_온_변경의_화면은_함께_떼이는_기억을_모두_센다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	ids := h.plain("가", "나", "라", "마")
	h.importsLinked(nil, []cloudapi.ImportLink{{From: ids["가"], To: ids["나"], Origin: memory.LinkOriginAI}, {From: ids["라"], To: ids["마"], Origin: memory.LinkOriginAI}})
	path := "/changes/" + h.w.lines(h.who.User)[0].ID + "/"
	for _, id := range ids {
		if h.get(path+id).Code == http.StatusNotFound {
			continue // 합친 다른 변경의 기억이다
		}
		found := buttonsByID(h.page(path+id), "press-memory")
		if len(found) == 0 {
			break
		}
		if !strings.Contains(found[0].name, "다른 기억 3개") {
			t.Errorf("단추 %q", found[0].name)
		}
		if _, ok := h.pressPane(path+id, id); !ok {
			t.Error("누르지 못했다")
		}
		return
	}
	t.Fatal("옮겨 온 변경의 단추가 없다")
}

// 가를 쓴 대체 줄은 다가 그 뒤로 바뀌었어도 가의 마지막 변경이다: 단추를 두고, 누르면 까닭을 말한다.
func TestUndo_대신해_저장한_뒤_옛_기억이_되살아나면_단추가_까닭을_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	old := h.seed("다")
	var id string
	h.must(func(st *memory.Store) error {
		m, err := st.Save(memory.SaveInput{Kind: memory.KindFact, Title: "가", Body: "가의 글이다.", Scope: memory.ScopeGlobal, Supersedes: []string{old},
			Who: h.session("s-가"), Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "가의 글이다."}})
		id = m.ID
		return err
	})
	h.w.later(time.Minute)
	h.follow(buttonAt(h, old, "되살리기: 버전 1"))
	h.w.later(time.Minute)
	h.refused(buttonAt(h, id, "마지막 변경 함께 되돌리기"), "이미 앞의 글입니다")
}

// 연결만 한 늦은 쓰기는 버전을 남기지 않지만, 단추 곁의 때도 변경 화면의 제목 아래처럼 쓴 때다.
func TestUndo_늦게_온_연결의_단추_곁의_때는_변경_화면의_때와_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	h := newHistory(t)
	ids := h.plain("가", "나")
	h.desk.sync()
	late := h.desk.make("memory_update", map[string]any{"id": ids["나"], "link": []any{map[string]any{"id": ids["가"]}}})
	h.w.later(3 * time.Hour)
	h.desk.send(late, time.Second)
	change := h.w.lines(h.who.User)[0].ID
	at, ok := strings.CutSuffix(saidOf(h.page("/memories/"+ids["나"])), " 연결")
	if when := whenOf(h.page("/changes/" + change + "/" + ids["나"])); !ok || !strings.HasPrefix(when, at+"에 ") {
		t.Errorf("곁의 때 %q, 제목 아래 %q", at, when)
	}
}

// 대체 줄은 다만 바꿨다. 다의 글이나 태그가 그 뒤로 바뀌었으면 그 줄의 되돌리기는 늘 거절된다: 가에는 단추를 두지 않는다.
// 바뀐 것을 되돌려 줄이 남긴 대로면 단추가 다시 되고, 누르면 된다.
func TestUndo_밀어낸_기억이_바뀌면_늘_거절될_단추를_두지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, args := range map[string]map[string]any{
		"글":  {"body": "대체된 뒤에 고친 글이다."},
		"태그": {"tags": []string{"새태그"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			old, id := h.seed("다"), h.seed("가")
			h.must(func(st *memory.Store) error {
				_, err := st.SupersedeAs(old, id, "새것", h.terminal(h.laptop))
				return err
			})
			h.w.later(time.Minute)
			args["id"] = old
			h.on("memory_update", args)
			change := h.w.lines(h.who.User)[0].ID
			if found := buttonsByID(h.page("/memories/"+id), "press-memory"); len(found) != 0 {
				h.refused(found[0], "") // 남아 있다면 눌러서 거절되는 것까지 말한다
				t.Fatalf("늘 거절될 단추: %q", found[0].name)
			}
			h.w.later(time.Minute)
			h.on("memory_revert", map[string]any{"change": change})
			h.follow(buttonAt(h, id, "마지막 변경 함께 되돌리기"))
			h.must(func(st *memory.Store) error {
				m, err := st.Get(old)
				if err == nil && m.State != memory.StateCurrent {
					t.Errorf("다: %s %q", m.State, m.SupersededBy)
				}
				return err
			})
		})
	}
}
