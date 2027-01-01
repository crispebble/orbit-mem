package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const learnRun = "lr-0123456789ab"

// at은 지금 서버가 선 자리다. 컴퓨터가 정리의 재료를 읽기 전에 사본이 여기까지 왔다고 본다.
func (c *computer) at() memory.Position {
	c.w.t.Helper()
	c.w.server.Wait()
	return c.w.server.reached(c.w.identity(c.token))
}

// report는 이 컴퓨터의 정리가 since까지 본 것으로 지금 만든 보고다.
func (c *computer) report(since memory.Position, items ...memory.LearnItem) cloudapi.LearnIn {
	in := cloudapi.LearnIn{LearnSending: memory.LearnSending{Run: learnRun, Since: since, Changes: memory.LearnMaxChangedMemories, CoreDown: memory.LearnMaxCoreDown},
		Op: memory.NewID("l-"), MadeAt: c.clock()}
	for _, it := range items {
		one := memory.LearnSendItem{Item: it}
		if it.Makes() {
			one.Memory = memory.NewID("m-")
		}
		in.Items = append(in.Items, one)
	}
	return in
}

// learn은 지금 보내 took 뒤에 닿는 보고의 답이다.
func (c *computer) learn(in cloudapi.LearnIn, took time.Duration) (cloudapi.WriteOut, cloudapi.LearnOut) {
	testtier.Heavy(c.w.t, "localhost 서버")
	c.w.t.Helper()
	in.SentAt = c.clock()
	c.w.later(took)
	var out cloudapi.WriteOut
	if st, code := c.w.do("POST", cloudapi.PathLearn, c.token, in, &out); st != 200 {
		c.w.t.Fatal(st, code)
	}
	var res struct {
		Name   string
		Result cloudapi.LearnOut
	}
	if out.Result != nil {
		if err := json.Unmarshal(out.Result, &res); err != nil || res.Name != cloudapi.LearnName {
			c.w.t.Fatalf("%v: %s", err, out.Result)
		}
	}
	return out, res.Result
}

// learned는 적용된 보고의 항목마다의 까닭이다("": 적용됨).
func (c *computer) learned(in cloudapi.LearnIn) (reasons []string, used memory.LearnUsed) {
	c.w.t.Helper()
	out, res := c.learn(in, time.Second)
	if out.Outcome != memory.LateApplied || out.Error != nil || out.Retry || out.Through == (memory.Position{}) || out.Changes == nil || len(res.Items) != len(in.Items) {
		c.w.t.Fatalf("답 %+v, 오류 %+v, 항목 %d개", out, out.Error, len(res.Items))
	}
	for i, r := range res.Items {
		if r.Index != i || r.Applied != (r.Reason == "") {
			c.w.t.Errorf("결과 %+v", r)
		}
		reasons = append(reasons, r.Reason)
	}
	return reasons, res.Used
}

func wantReasons(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("까닭 %q, 바랐던 것 %q", got, want)
	}
}

func learnedFact(session, title, body string) memory.LearnItem {
	return memory.LearnItem{Kind: memory.LearnAdd, Host: "claude-code", Session: session, MemoryKind: memory.KindFact, AppliesTo: "user", Title: title, Body: body, Quote: "근거가 된 말"}
}

func learnedEdit(id, body string) memory.LearnItem {
	return memory.LearnItem{Kind: memory.LearnEdit, MemoryID: id, Body: body}
}

func TestLearn_한_보고는_원장_한_줄이고_다시_와도_한_번만_적용되고_한_번에_되돌려진다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	one, two := w.kept(c.token, "하나", "user", false), w.kept(c.token, "둘", "user", false)
	w.later(time.Minute)
	since := c.at()
	in := c.report(since, learnedEdit(one, "고친 하나"), learnedFact("세션", "새 사실", "새 본문"), memory.LearnItem{Kind: memory.LearnRemove, MemoryID: two})
	before := len(w.lines(c.user))
	reasons, used := c.learned(in)
	wantReasons(t, reasons, "", "", "")
	if used != (memory.LearnUsed{Changes: 3}) {
		t.Errorf("쓴 한도 %+v", used)
	}
	lines := w.lines(c.user)
	if len(lines) != before+1 || lines[0].ID != in.Op || lines[0].Channel != memory.ChannelLearnReport || lines[0].Connection != memory.DeviceConnection(c.dev.ID) {
		t.Fatalf("원장 줄 %d개 → %d개, 마지막 %+v", before, len(lines), lines[0])
	}
	if m := w.memory(c.user, in.Items[1].Memory); m.Title != "새 사실" || m.Sources[0].Excerpt != "근거가 된 말" {
		t.Errorf("새 기억 %+v", m)
	}
	rows := w.memoryRows(c.user)
	w.later(time.Hour)
	out, res := c.learn(in, time.Second)
	if out.Outcome != memory.LateAlready || out.Error != nil || !res.Already || res.ChangeID != in.Op || len(res.Items) != 0 {
		t.Errorf("다시 온 답 %+v %+v", out, res)
	}
	sameRows(t, "다시 온 보고", rows, w.memoryRows(c.user))

	w.person(c.token, "memory_revert", map[string]any{"change": in.Op})
	if a, b := w.memory(c.user, one), w.memory(c.user, two); a.Body == "고친 하나" || b.State != memory.StateCurrent {
		t.Errorf("되돌린 뒤 %q, %s", a.Body, b.State)
	}
	// 다른 컴퓨터의 정리가 같은 것을 다시 보고한다
	w.later(time.Hour)
	d := w.computer("하영")
	again := d.report(d.at(), learnedEdit(one, "고친 하나"), learnedFact("다른 세션", "새 사실", "새 본문"), learnedEdit(two, "다른 고침"))
	again.Run = "lr-ba9876543210"
	reasons, _ = d.learned(again)
	wantReasons(t, reasons, memory.LearnRejectSkipped, memory.LearnRejectSkipped, "")
}

func TestLearn_모두_거절된_보고도_다시_와서_적용되지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "하나", "user", true)
	in := c.report(c.at(), memory.LearnItem{Kind: memory.LearnPin, MemoryID: id})
	reasons, used := c.learned(in)
	wantReasons(t, reasons, memory.LearnRejectSkipped) // 이미 핵심이다
	if used != (memory.LearnUsed{}) {
		t.Errorf("쓴 한도 %+v", used)
	}
	w.person(c.token, "memory_update", map[string]any{"id": id, "action": "unpin"}) // 이제는 할 일이 있다
	in.Since = c.at()
	if out, res := c.learn(in, time.Second); out.Outcome != memory.LateAlready || !res.Already || w.memory(c.user, id).Pinned {
		t.Errorf("답 %+v, 핵심 %v", out, w.memory(c.user, id).Pinned)
	}
}

func TestLearn_재료_뒤에_다른_컴퓨터가_바꾼_기억은_그_항목만_버린다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c, other := w.computer("하영"), w.computer("하영")
	one, two := w.kept(c.token, "하나", "user", false), w.kept(c.token, "둘", "user", false)
	since := c.at()
	w.later(time.Minute)
	other.sync()
	other.sent(other.make("memory_update", edit(one, "남이 고친 하나")), memory.LateApplied)
	reasons, _ := c.learned(c.report(since, learnedEdit(one, "정리의 하나"), learnedEdit(two, "정리의 둘")))
	wantReasons(t, reasons, memory.LearnRejectStale, "")
	if got := w.memory(c.user, one).Body; got != "남이 고친 하나" {
		t.Errorf("덮었다: %q", got)
	}
	// 자리를 모르는 보고와 다른 서버의 자리로 온 보고는 있던 기억을 하나도 바꾸지 않는다
	for name, at := range map[string]memory.Position{"모르는 자리": {}, "다른 서버의 자리": {Epoch: "e-other", Seq: 1 << 40}} {
		reasons, _ := c.learned(c.report(at, learnedEdit(two, "또 정리의 둘"), learnedFact("세션", name, "본문"), learnedFact("세션", "하나", "같은 제목")))
		if reasons[0] != memory.LearnRejectStale || reasons[1] != "" {
			t.Errorf("%s: %q", name, reasons)
		}
	}
}

// 대화의 때는 그 컴퓨터의 시계로 온다. 시계가 어떻든 그 대화보다 나중에 쓴 서버의 글은 덮지 않고, 먼저 쓴 글은 고친다.
func TestLearn_근거의_때는_서버의_시계로_옮겨_견준다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, skew := range map[string]time.Duration{"맞는 시계": 0, "세 시간 빠름": 3 * time.Hour, "세 시간 느림": -3 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c := w.computer("하영")
			c.skew = skew
			before := w.kept(c.token, "먼저 쓴 글", "user", false)
			w.later(time.Hour)
			spoke := c.clock()
			w.later(time.Hour)
			after := w.kept(c.token, "나중에 쓴 글", "user", false)
			w.later(time.Hour)
			in := c.report(c.at(), learnedEdit(before, "고침"), learnedEdit(after, "고침"), learnedEdit(after, "모르는 대화의 고침"))
			for i := range in.Items[:2] {
				in.Items[i].Item.Host, in.Items[i].Item.Session, in.Items[i].EvidenceAt = "claude-code", "대화", spoke
			}
			w.later(5 * time.Hour) // 끊긴 동안 기다렸다
			reasons, _ := c.learned(in)
			wantReasons(t, reasons, "", memory.LearnRejectNewer, "")
			if got := w.memory(c.user, before).UpdatedAt; got < w.clock.t.Add(-5*time.Hour-time.Minute).UnixMilli() || got > w.clock.t.Add(-5*time.Hour+time.Minute).UnixMilli() {
				t.Errorf("고친 때가 만든 때가 아니다: %s", time.UnixMilli(got))
			}
		})
	}
}

func TestLearn_몫과_항목의_수는_서버도_자른다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	var pins, items []memory.LearnItem
	for i := range memory.LearnMaxCoreDown + 1 {
		pins = append(pins, memory.LearnItem{Kind: memory.LearnUnpin, MemoryID: w.kept(c.token, fmt.Sprintf("핵심 %d", i), "user", true)})
	}
	for i := range memory.LearnMaxItems + 2 {
		items = append(items, learnedFact("세션", fmt.Sprintf("사실 %d", i), fmt.Sprintf("본문 %d", i)))
	}
	in := c.report(c.at(), pins...)
	in.Changes, in.CoreDown = 1000, 1000
	reasons, used := c.learned(in)
	if reasons[memory.LearnMaxCoreDown] != memory.LearnRejectCoreLimit || used.CoreDown != memory.LearnMaxCoreDown {
		t.Errorf("핵심 %q, 쓴 것 %+v", reasons, used)
	}
	in = c.report(c.at(), items...)
	in.Changes = 1000
	reasons, used = c.learned(in)
	if reasons[49] != "" || reasons[50] != memory.LearnRejectOverLimit || reasons[51] != memory.LearnRejectOverLimit || used.Changes != memory.LearnMaxChangedMemories {
		t.Errorf("항목 %q, 쓴 것 %+v", reasons[48:], used)
	}
	// 대체는 한 항목이 기억 둘을 바꾼다
	var replaces []memory.LearnItem
	for i := range memory.LearnMaxChangedMemories/2 + 1 {
		it := learnedFact("세션", fmt.Sprintf("대신하는 사실 %d", i), fmt.Sprintf("새 본문 %d", i))
		it.Kind, it.MemoryID = memory.LearnSupersede, w.kept(c.token, fmt.Sprintf("대신될 사실 %d", i), "user", false)
		replaces = append(replaces, it)
	}
	in = c.report(c.at(), replaces...)
	in.Changes = 1000
	reasons, used = c.learned(in)
	if reasons[24] != "" || reasons[25] != memory.LearnRejectChangeLimit || used.Changes != memory.LearnMaxChangedMemories {
		t.Errorf("대체 %q, 쓴 것 %+v", reasons, used)
	}
	in = c.report(c.at(), learnedFact("세션", "몫이 없다", "본문"))
	in.Changes, in.CoreDown = -5, -5
	reasons, _ = c.learned(in)
	wantReasons(t, reasons, memory.LearnRejectChangeLimit)
}

func TestLearn_찬_계정에서는_더하기만_거절하고_치우기는_적용한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "치울 것", "user", false)
	since := c.at()
	w.limited(1)
	w.disk(leastFreeToRemove) // 저장은 1GB부터 막는다
	reasons, _ := c.learned(c.report(since, learnedFact("세션", "새 사실", "본문"), memory.LearnItem{Kind: memory.LearnRemove, MemoryID: id}))
	wantReasons(t, reasons, memory.LearnRejectNoRoom, "")
	if got := w.memory(c.user, id).State; got != memory.StateRemoved {
		t.Errorf("상태 %s", got)
	}
	// 디스크가 바닥나면 묶음이 통째로 기다리고, 자리가 나면 같은 op가 적용된다
	w.disk(leastFreeToRemove - 1)
	in := c.report(c.at(), learnedFact("세션", "기다린 사실", "본문"))
	if out, _ := c.learn(in, time.Second); !out.Retry || out.Outcome != "" || out.Why != ErrDiskLow.Error() {
		t.Errorf("답 %+v", out)
	}
	w.limited(0)
	w.disk(1 << 40)
	reasons, _ = c.learned(in)
	wantReasons(t, reasons, "")
}

func TestLearn_폴더의_기억은_보낸_기기의_것이_된다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "옮길 것", "user", false)
	add := learnedFact("세션", "폴더의 사실", "본문")
	add.AppliesTo = "repo:/work/app"
	in := c.report(c.at(), add, memory.LearnItem{Kind: memory.LearnEdit, MemoryID: id, AppliesTo: "repo:/work/app"})
	reasons, _ := c.learned(in)
	wantReasons(t, reasons, "", "")
	want := "project:@" + c.dev.ID + "/work/app"
	if a, b := w.memory(c.user, in.Items[0].Memory).Scope, w.memory(c.user, id).Scope; a != want || b != want {
		t.Errorf("범위 %q, %q, 바랐던 것 %q", a, b, want)
	}
}

func TestLearn_교정과_틀린_항목은_그_항목만_거절한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	fix := memory.LearnItem{Kind: memory.LearnCorrection, Host: "claude-code", Session: "세션", Quote: "그게 아니다"}
	long := learnedFact(strings.Repeat("s", longestName+1), "긴 세션", "본문")
	secret := learnedFact("세션", "비밀", "password=hunter2secret 이다")
	reasons, _ := c.learned(c.report(c.at(), fix, long, memory.LearnItem{Kind: "모르는 종류"}, secret, learnedFact("세션", "되는 것", "본문")))
	wantReasons(t, reasons, memory.LearnRejectInvalid, memory.LearnRejectInvalid, memory.LearnRejectInvalid, memory.LearnRejectScreened, "")
}

func TestLearn_연결과_요청이_틀리면_아무것도_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newPublicWeb(t)
	app := w.appOf("하영", AccessWrite)
	c, stranger := w.computer("하영"), w.computer("도윤")
	id := w.kept(c.token, "하나", "user", false)
	reader, _, rd := w.deviceOf("하영")
	w.lower(c.user, rd)
	good := c.report(c.at(), learnedEdit(id, "고침"), learnedFact("세션", "새 사실", "본문"))
	good.SentAt = c.clock()
	with := func(f func(in *cloudapi.LearnIn)) cloudapi.LearnIn {
		in := good
		in.Items = slices.Clone(good.Items)
		f(&in)
		return in
	}
	before := w.memoryRows(c.user)
	for name, x := range map[string]struct {
		token  string
		body   any
		status int
	}{
		"토큰이 없다":    {"", good, 401},
		"앱의 토큰":     {app.token, good, 401},
		"읽기 전용":     {reader, good, 403},
		"JSON이 아님":  {c.token, "{", 400},
		"1MB 넘는 본문": {c.token, with(func(in *cloudapi.LearnIn) { in.Items[0].Item.Body = strings.Repeat("가", cloudapi.MaxBody/3+1) }), 413},
		"op의 꼴":     {c.token, with(func(in *cloudapi.LearnIn) { in.Op = "l-12" }), 400},
		"쓴 때가 없다":   {c.token, with(func(in *cloudapi.LearnIn) { in.MadeAt = 0 }), 400},
		"보낸 때가 없다":  {c.token, with(func(in *cloudapi.LearnIn) { in.SentAt = 0 }), 400},
		"실행의 꼴":     {c.token, with(func(in *cloudapi.LearnIn) { in.Run = "실행" }), 400},
		"항목이 없다":    {c.token, with(func(in *cloudapi.LearnIn) { in.Items = nil }), 400},
		"기억 id":     {c.token, with(func(in *cloudapi.LearnIn) { in.Items[0].Item.MemoryID = "%" }), 400},
		"새 기억의 id":  {c.token, with(func(in *cloudapi.LearnIn) { in.Items[1].Memory = "m-../../x" }), 400},
		"겹친 새 기억":   {c.token, with(func(in *cloudapi.LearnIn) { in.Items[0].Memory = in.Items[1].Memory }), 400},
		"이을 기억 id": {c.token, with(func(in *cloudapi.LearnIn) {
			in.Items[0].Item = memory.LearnItem{Kind: memory.LearnLink, MemoryID: id, OtherID: "%"}
		}), 400},
		"합칠 기억 id": {c.token, with(func(in *cloudapi.LearnIn) {
			in.Items[0].Item = memory.LearnItem{Kind: memory.LearnMerge, MemoryID: id, Absorb: []string{"%"}}
		}), 400},
	} {
		if st, code := w.do("POST", cloudapi.PathLearn, x.token, x.body, nil); st != x.status || code == "" {
			t.Errorf("%s: %d %q, 바랐던 것 %d", name, st, code, x.status)
		}
	}
	sameRows(t, "틀린 요청", before, w.memoryRows(c.user))
	// 남의 기억은 없는 것이다
	reasons, _ := stranger.learned(stranger.report(stranger.at(), learnedEdit(id, "남의 고침")))
	wantReasons(t, reasons, memory.LearnRejectNotLive)
	sameRows(t, "남의 보고", before, w.memoryRows(c.user))
	reasons, _ = c.learned(good)
	wantReasons(t, reasons, "", "")
	if s := w.log.String(); strings.Contains(s, "새 사실") || strings.Contains(s, "고침") {
		t.Errorf("기록에 글이 있다:\n%s", s)
	}
}

// 한 컴퓨터의 쓰기는 보낸 차례대로다. 정리의 줄이 늦게 닿아도 그 앞에 보낸 저장보다 먼저로 적히지 않는다.
func TestLearn_같은_컴퓨터가_앞서_보낸_쓰기보다_나중이다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "하나", "user", false)
	w.later(time.Minute)
	c.sync()
	first := c.make("memory_update", edit(id, "사람의 고침"))
	w.later(time.Second)
	report := c.report(c.at(), learnedEdit(id, "정리의 고침"))
	c.send(first, time.Minute) // 가는 데 오래 걸렸다
	report.Since = c.at()
	reasons, _ := c.learned(report)
	wantReasons(t, reasons, "")
	lines := w.lines(c.user)
	if made := func(i int) float64 { n, _ := lines[i].Notes[memory.NoteMade].(float64); return n }; made(1) == 0 || made(0) <= made(1) {
		t.Errorf("쓴 때 %v, 앞의 것 %v", made(0), made(1))
	}
}

// 정리의 줄은 도구의 줄 뒤에 나간다: 보고한 뒤에 이 컴퓨터가 한 저장이 먼저 와 있어도, 보고는 보고한 때에 한 것이다. 그 사이에 다른
// 컴퓨터가 다른 기억에 쓴 글은 정리의 글보다 나중이다.
func TestLearn_보고_뒤에_한_저장이_먼저_와도_보고한_때의_글로_견준다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	for name, x := range map[string]struct {
		skew  time.Duration
		items func(a, b string) []memory.LearnItem
		want  []string
	}{
		"나만": {0, func(_, b string) []memory.LearnItem { return []memory.LearnItem{learnedEdit(b, "정리의 나")} }, []string{""}},
		"가와 나": {0, func(a, b string) []memory.LearnItem {
			return []memory.LearnItem{learnedEdit(b, "정리의 나"), learnedEdit(a, "정리의 가")}
		}, []string{"", memory.LearnRejectStale}},
		"세 시간 느린 시계": {-3 * time.Hour, func(a, b string) []memory.LearnItem {
			return []memory.LearnItem{learnedEdit(b, "정리의 나"), learnedEdit(a, "정리의 가")}
		}, []string{"", memory.LearnRejectStale}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWeb(t)
			c, d := w.computer("하영"), w.computer("하영")
			c.skew = x.skew
			a, b := w.kept(c.token, "가", "user", false), w.kept(c.token, "나", "user", false)
			w.later(time.Hour)
			c.sync()
			d.sync()
			report := c.report(c.at(), x.items(a, b)...)
			made := w.clock.t
			w.later(time.Minute)
			theirs := d.make("memory_update", edit(b, "다른 컴퓨터의 나"))
			w.later(time.Minute)
			mine := c.make("memory_update", edit(a, "이 컴퓨터의 가"))
			w.later(time.Hour)
			c.sent(mine, memory.LateApplied)
			w.later(time.Minute)
			reasons, _ := c.learned(report)
			wantReasons(t, reasons, x.want...)
			if got, _ := w.lines(c.user)[0].Notes[memory.NoteMade].(float64); int64(got) != made.Add(time.Second).UnixMilli() {
				t.Errorf("보고의 때 %d, 바랐던 것 %d", int64(got), made.Add(time.Second).UnixMilli())
			}
			if out := d.send(theirs, time.Second); out.Error != nil {
				t.Fatalf("%+v", out)
			}
			if got := w.memory(c.user, a).Body + ", " + w.memory(c.user, b).Body; got != "이 컴퓨터의 가, 다른 컴퓨터의 나" {
				t.Errorf("글 %q", got)
			}
		})
	}
}

func TestLearn_잇달은_보고는_전송이_늦어도_보고한_차례대로다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "하나", "user", false)
	w.later(time.Hour)
	since := c.at()
	first := c.report(since, learnedEdit(id, "첫 보고의 글"))
	w.later(time.Second)
	second := c.report(since, learnedEdit(id, "둘째 보고의 글"))
	c.learn(first, time.Minute) // 가는 데 오래 걸렸다
	reasons, _ := c.learned(second)
	wantReasons(t, reasons, "")
	if got := w.memory(c.user, id).Body; got != "둘째 보고의 글" {
		t.Errorf("글 %q", got)
	}
	lines := w.lines(c.user)
	if made := func(i int) float64 { n, _ := lines[i].Notes[memory.NoteMade].(float64); return n }; made(1) == 0 || made(0) <= made(1) {
		t.Errorf("쓴 때 %v, 앞의 것 %v", made(0), made(1))
	}
}

// 보고는 읽은 것보다 나중이다. 컴퓨터의 시계가 보고와 보내기 사이에 앞으로 가면 쓴 때가 그만큼 이르게 계산된다.
func TestLearn_시계가_보고와_보내기_사이에_바뀌어도_읽은_글보다_나중이다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c, d := w.computer("하영"), w.computer("하영")
	id := w.kept(d.token, "하나", "user", false) // 다른 컴퓨터가 쓴 글이다
	w.later(time.Hour)
	read := w.memory(c.user, id).UpdatedAt
	for _, skew := range []time.Duration{3 * time.Hour, -3 * time.Hour} {
		report := c.report(c.at(), learnedEdit(id, "정리의 글 "+skew.String()))
		report.Run = memory.NewID("lr-")
		c.skew += skew
		reasons, _ := c.learned(report)
		wantReasons(t, reasons, "")
		m := w.memory(c.user, id)
		if m.Body != "정리의 글 "+skew.String() || m.UpdatedAt <= read {
			t.Errorf("%s: 글 %q, 쓴 때 %d, 읽은 글 %d", skew, m.Body, m.UpdatedAt, read)
		}
		read = m.UpdatedAt
		w.later(time.Minute)
	}
}

// 컴퓨터가 거르지 않고 보내도 비밀 값은 기억의 출처에 남지 않는다.
func TestLearn_세션의_이름에_비밀_값이_있으면_그_항목만_거절한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	w := newWeb(t)
	c := w.computer("하영")
	id := w.kept(c.token, "하나", "user", false)
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	in := learnedEdit(id, "고친 글")
	in.Host, in.Session = "claude-code", secret
	remove := memory.LearnItem{Kind: memory.LearnRemove, MemoryID: id, Host: secret, Session: "세션"}
	good := learnedEdit(id, "바른 고침")
	good.Host, good.Session = "claude-code", "세션"
	reasons, _ := c.learned(c.report(c.at(), in, learnedFact(secret, "새 사실", "본문"), remove, good))
	wantReasons(t, reasons, memory.LearnRejectInvalid, memory.LearnRejectInvalid, memory.LearnRejectInvalid, "")
	for _, src := range w.memory(c.user, id).Sources {
		if strings.Contains(src.Ref, secret) {
			t.Errorf("출처에 남았다: %q", src.Ref)
		}
	}
	if s := w.log.String(); strings.Contains(s, secret) {
		t.Error("기록에 남았다")
	}
}
