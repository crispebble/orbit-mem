package memory

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// 정리의 항목이 서버로 가는 길을 기억 쪽에서만 본다. 서버는 DB가 하나 더 있는 것으로 흉내 내고(ApplyLearn은 서버가 부르는 그
// 함수다), 보내기가 어떻게 끝나는지는 answer가 정한다.

// learnSpace는 이 컴퓨터(s)에 이어진 서버(far)와, 그리로 보낸 묶음이다.
type learnSpace struct {
	t      *testing.T
	s, far *Store
	c      *clock
	takes  bool   // 새 기억이 서버로 가는가
	talk   string // 재료에 준 세션(run)
	sent   []LearnSending
	answer func(LearnSending) (LearnSent, error) // 없으면 서버가 적용한다
}

func newLearnSpace(t *testing.T) *learnSpace {
	t.Helper()
	s, c := newTestStore(t)
	far, _ := newTestStore(t)
	far.Now = c.now
	return &learnSpace{t: t, s: s, far: far, c: c, takes: true}
}

func (x *learnSpace) options() LearnOptions {
	return LearnOptions{
		SpaceAt: func() (Position, error) {
			at, err := x.far.Clock()
			return Position{Epoch: at.Epoch, Seq: at.Seq}, err
		},
		InSpace: x.far.Exists,
		Takes:   func(string) bool { return x.takes },
		Send: func(in LearnSending) (LearnSent, error) {
			x.sent = append(x.sent, in)
			if x.answer != nil {
				return x.answer(in)
			}
			return x.apply(in)
		},
	}
}

// apply는 서버가 하는 일이다.
func (x *learnSpace) apply(in LearnSending) (LearnSent, error) {
	x.far.Late = &Late{Op: NewID("l-")}
	defer func() { x.far.Late = nil }()
	o := LearnApply{Run: in.Run, Since: in.Since, Changes: in.Changes, CoreDown: in.CoreDown}
	var items []LearnItem
	said := map[string]int64{}
	for _, one := range in.Items {
		items, o.Memories = append(items, one.Item), append(o.Memories, one.Memory)
		said[one.Item.Session] = one.EvidenceAt
	}
	o.Evidence = func(_, session string) int64 { return said[session] }
	res, used, err := x.far.ApplyLearn(items, o)
	return LearnSent{Result: res, Used: used}, err
}

func (x *learnSpace) run() LearnTicket {
	x.t.Helper()
	tk, talks := materialRun(x.t, x.s, x.options())
	x.talk = talks[0]
	return tk
}

func (x *learnSpace) report(tk LearnTicket, items ...LearnItem) LearnReportResult {
	x.t.Helper()
	res, err := x.s.LearnReport(tk.Ticket, items, x.options())
	if err != nil {
		x.t.Fatal(err)
	}
	if len(res.Items) != len(items) {
		x.t.Fatalf("항목 %d개에 결과 %d개", len(items), len(res.Items))
	}
	for i, r := range res.Items {
		if r.Index != i || r.Kind != items[i].Kind {
			x.t.Errorf("결과의 차례가 다르다: %d번째가 %+v", i, r)
		}
	}
	return res
}

func TestLearnSpace_항목마다_기억이_있는_곳에_적용되고_곳마다_원장_한_줄이다(t *testing.T) {
	x := newLearnSpace(t)
	mine, theirs := aiMemories(t, x.s, "여기", 3), aiMemories(t, x.far, "서버", 4)
	tk := x.run()
	old := addItem(x.talk, "대신하는 기억", "새 글")
	old.Kind, old.MemoryID = LearnSupersede, theirs[1]
	got := x.report(tk,
		editItem(theirs[0], "서버에서 고친 글"),
		editItem(mine[0], "여기서 고친 글"),
		addItem(x.talk, "서버로 가는 새 기억", "본문"),
		LearnItem{Kind: LearnMerge, MemoryID: theirs[2], Absorb: []string{mine[1]}},
		LearnItem{Kind: LearnLink, MemoryID: mine[2], OtherID: theirs[2]},
		editItem("m-0123456789ab", "없는 기억"),
		old,
		LearnItem{Kind: LearnLink, MemoryID: theirs[2], OtherID: theirs[3]},
		LearnItem{Kind: LearnMerge, MemoryID: theirs[2]}, // 접을 기억이 없다
	).Items
	for i, want := range []string{"", "", "", LearnRejectOtherSpace, LearnRejectOtherSpace, LearnRejectNotLive, "", "", LearnRejectInvalid} {
		wantResult(t, got[i], want == "", want)
	}
	if got[3].Detail == "" {
		t.Error("서로 다른 곳이라는 까닭을 말하지 않았다")
	}
	bodyIs(theirs[0], "서버에서 고친 글")(t, x.far)
	bodyIs(mine[0], "여기서 고친 글")(t, x.s)
	if len(x.sent) != 1 || len(x.sent[0].Items) != 4 || x.sent[0].Run == "" {
		t.Fatalf("보낸 묶음 %+v", x.sent)
	}
	add := x.sent[0].Items[1]
	if !ValidMemoryID(add.Memory) || !x.far.Exists(add.Memory) || x.s.Exists(add.Memory) {
		t.Errorf("새 기억 %q가 서버에만 있지 않다", add.Memory)
	}
	for _, i := range []int{0, 3} {
		if id := x.sent[0].Items[i].Memory; id != "" {
			t.Errorf("기억을 만들지 않는 항목에 id %q", id)
		}
	}
	far, here := got[0].LedgerIDs, got[1].LedgerIDs
	if len(far) != 1 || len(here) != 1 || far[0] == here[0] || !slices.Equal(got[2].LedgerIDs, far) || !slices.Equal(got[7].LedgerIDs, far) {
		t.Errorf("원장 줄: 서버 %v, 여기 %v", far, here)
	}
	if runCount(t, x.s, LearnCountChanged) != 5 { // 고침 둘, 더함, 대체(둘)
		t.Errorf("바뀐 기억 %d", runCount(t, x.s, LearnCountChanged))
	}
}

func TestLearnSpace_새_기억은_고른_곳으로_간다(t *testing.T) {
	x := newLearnSpace(t)
	x.takes = false
	tk := x.run()
	wantResult(t, x.report(tk, addItem(x.talk, "여기 둘 기억", "본문")).Items[0], true, "")
	if len(x.sent) != 0 {
		t.Fatalf("이 컴퓨터에 둘 기억을 보냈다: %+v", x.sent)
	}
}

func TestLearnSpace_이_컴퓨터가_쓰고_남은_몫만_서버에_주고_쓰지_않은_것은_돌려받는다(t *testing.T) {
	x := newLearnSpace(t)
	mine, theirs := aiMemories(t, x.s, "여기", 3*(learnMaxAbsorb+1)), aiMemories(t, x.far, "서버", 3*(learnMaxAbsorb+1))
	pinned := pinnedUserRules(t, x.far, 2)
	tk := x.run()
	got := x.report(tk, slices.Concat(mergesOf(mine), mergesOf(theirs), []LearnItem{
		{Kind: LearnUnpin, MemoryID: pinned[0].ID}, editItem(pinned[1].ID, "고친 규칙")})...).Items
	if in := x.sent[0]; in.Changes != LearnMaxChangedMemories-3*learnMaxAbsorb || in.CoreDown != LearnMaxCoreDown {
		t.Errorf("서버에 준 몫 %d, 핵심 %d", in.Changes, in.CoreDown)
	}
	for i, want := range []string{"", "", "", "", "", LearnRejectChangeLimit, LearnRejectChangeLimit, LearnRejectChangeLimit} {
		wantResult(t, got[i], want == "", want)
	}
	if n := runCount(t, x.s, LearnCountChanged); n != LearnMaxChangedMemories {
		t.Errorf("쓴 몫 %d", n)
	}
	if n := runCount(t, x.s, LearnCountCoreDown); n != 0 {
		t.Errorf("돌려받지 못한 핵심의 몫 %d", n)
	}
	// 몫을 다 썼다: 뒤의 보고는 서버로 더 바꾸지 못한다.
	wantResult(t, x.report(tk, editItem(theirs[1], "하나 더")).Items[0], false, LearnRejectNotLive)
	wantResult(t, x.report(tk, editItem(theirs[0], "하나 더")).Items[0], false, LearnRejectChangeLimit)
}

func TestLearnSpace_답을_못_받으면_보낸_항목을_기다린다고_말하고_몫은_쓴_것으로_둔다(t *testing.T) {
	x := newLearnSpace(t)
	mine, theirs := aiMemories(t, x.s, "여기", 1)[0], aiMemories(t, x.far, "서버", 2)
	tk := x.run()
	for _, state := range []string{LearnUnsent, LearnTaken} {
		x.answer = func(LearnSending) (LearnSent, error) { return LearnSent{State: state}, nil }
		got := x.report(tk, editItem(theirs[0], "서버의 글 "+state), editItem(mine, "여기의 글 "+state), LearnItem{Kind: LearnRemove, MemoryID: "m-0123456789ab"})
		if r := got.Items[0]; r.State != state || r.Applied || r.Reason != "" {
			t.Errorf("%s: %+v", state, r)
		}
		wantResult(t, got.Items[1], true, "")
		wantResult(t, got.Items[2], false, LearnRejectNotLive)
		if got.Items[1].State != "" || got.Items[2].State != "" || got.Notice == "" {
			t.Errorf("%s: 안내 %q, 결과 %+v", state, got.Notice, got.Items)
		}
	}
	counts := runCounts(t, x.s)
	if counts[LearnCountPending] != 2 || counts[LearnCountRejected] != 2 || counts[LearnEdit] != 2 {
		t.Errorf("센 것 %v", counts)
	}
	if counts[LearnCountChanged] != 4 || counts[LearnCountCoreDown] != 2 { // 여기서 둘, 답 없는 둘. 답 없는 것이 핵심에서 내릴 수 있는 것도 둘까지다
		t.Errorf("쓴 몫 %v", counts)
	}
	if x.report(tk, editItem(mine, "또 고침")).Notice != "" {
		t.Error("보낸 것이 없는데 안내를 붙였다")
	}
}

func TestLearnSpace_보내지_못하고_남지도_않았으면_까닭과_함께_거절하고_몫을_돌려준다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 1)[0]
	tk := x.run()
	x.answer = func(LearnSending) (LearnSent, error) { return LearnSent{}, errors.New("목록이 가득 찼다") }
	r := x.report(tk, editItem(theirs, "글")).Items[0]
	wantResult(t, r, false, LearnRejectFailed)
	if !strings.Contains(r.Detail, "목록이 가득 찼다") {
		t.Errorf("까닭 %q", r.Detail)
	}
	if n := runCount(t, x.s, LearnCountChanged); n != 0 {
		t.Errorf("돌려받지 못한 몫 %d", n)
	}
}

func TestLearnSpace_읽기만_하는_연결이면_새_기억은_여기에_남고_나머지는_거절된다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 1)[0]
	tk := x.run()
	x.answer = func(LearnSending) (LearnSent, error) { return LearnSent{ReadOnly: true}, nil }
	got := x.report(tk, editItem(theirs, "글"), addItem(x.talk, "새 기억", "본문")).Items
	wantResult(t, got[0], false, LearnRejectReadOnly)
	wantResult(t, got[1], true, "")
	if got[0].Detail == "" {
		t.Error("까닭을 쉬운 말로 주지 않았다")
	}
	if n := runCount(t, x.s, LearnCountChanged); n != 1 {
		t.Errorf("쓴 몫 %d", n)
	}
	// 보낼 길이 처음부터 없다(설정을 읽지 못했다)
	o := x.options()
	o.Send, o.Takes = nil, nil
	sent := len(x.sent)
	wantResult(t, report(t, x.s, tk, o, editItem(theirs, "글"))[0], false, LearnRejectReadOnly)
	wantResult(t, report(t, x.s, tk, o, addItem(x.talk, "또 새 기억", "본문"))[0], true, "")
	if len(x.sent) != sent {
		t.Error("보낼 수 없는데 보냈다")
	}
}

func TestLearnSpace_재료_전의_자리를_보내고_모르면_있던_기억을_바꾸지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 2)
	before, err := x.far.Clock()
	must(t, err)
	tk := x.run()
	x.c.t = x.c.t.Add(time.Minute)
	must(t, bodyEdit(theirs[0], "그새 남이 고친 글")(x.far))
	got := x.report(tk, editItem(theirs[0], "정리의 글"), editItem(theirs[1], "정리의 글")).Items
	wantResult(t, got[0], false, LearnRejectStale)
	wantResult(t, got[1], true, "")
	if in := x.sent[0]; in.Since != (Position{Epoch: before.Epoch, Seq: before.Seq}) {
		t.Errorf("보낸 자리 %+v, 바랐던 것 %d", in.Since, before.Seq)
	}

	for name, at := range map[string]func() (Position, error){
		"읽지 못함":  func() (Position, error) { return Position{}, errors.New("읽지 못했다") },
		"사본이 없음": nil,
	} {
		y := newLearnSpace(t)
		theirs := aiMemories(t, y.far, "서버", 1)[0]
		o := y.options()
		o.SpaceAt = at
		tk, talks := materialRun(t, y.s, o)
		got := report(t, y.s, tk, y.options(), editItem(theirs, "글"), addItem(talks[0], "새 기억", "본문"))
		if got[0].Reason != LearnRejectStale || !got[1].Applied || len(y.sent[0].Items) != 1 {
			t.Errorf("%s: %+v, 보낸 것 %+v", name, got, y.sent)
		}
	}
}

func TestLearnSpace_대화의_마지막_말의_때를_항목에_싣는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 2)
	said := x.c.t.Add(-time.Hour).UnixMilli()
	tk, talks := materialRun(t, x.s, x.options())
	x.talk = talks[0]
	other := talks[1] // 기록을 읽지 못하는 세션
	o := x.options()
	o.SpokeAt = func(_, session string, _ int64) (int64, error) {
		if session == x.talk {
			return said, nil
		}
		return 0, errors.New("읽지 못했다")
	}
	got := report(t, x.s, tk, o, learnEditIn(x.talk, theirs[0], "옛말"), learnEditIn(other, theirs[1], "글"))
	wantResult(t, got[0], false, LearnRejectNewer) // 기억의 글이 그 대화보다 나중이다
	wantResult(t, got[1], true, "")
	if in := x.sent[0].Items; in[0].EvidenceAt != said || in[1].EvidenceAt != 0 {
		t.Errorf("실은 때 %d, %d", in[0].EvidenceAt, in[1].EvidenceAt)
	}
}

// 서버가 거르기 전에 이 컴퓨터가 먼저 거르고, 항목이 쓰지 않는 칸은 싣지 않는다.
func TestLearnSpace_보내는_것은_그_항목의_글과_300자_인용뿐이다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 3)
	tk := x.run()
	talk := "대화 기록의 다른 말"
	edit := editItem(theirs[0], "고친 글")
	edit.Quote, edit.Target, edit.Split, edit.OtherID, edit.Absorb = talk, talk, talk, talk, []string{talk}
	edit.Note = "까닭 token=sk-abcdefghijklmnop1234 " + strings.Repeat("가", 400)
	add := addItem(x.talk, "새 기억", "본문")
	add.Quote = LearnTurnUser + "password=hunter2secret " + strings.Repeat("나", 400)
	add.Target, add.Split, add.OtherID = talk, talk, talk
	secret := addItem(x.talk, "비밀", "token=sk-abcdefghijklmnop1234")
	log := editItem(theirs[1], "user: 하나\nassistant: 둘\nuser: 셋\nassistant: 넷")
	got := x.report(tk, edit, add, secret, log,
		LearnItem{Kind: LearnLink, MemoryID: theirs[1], OtherID: theirs[2], Note: "sk-abcdefghijklmnop1234"},
		LearnItem{Kind: LearnTopic, MemoryID: theirs[1], Topic: "token=sk-abcdefghijklmnop1234"},
		editItem(theirs[1], ""),
	).Items
	for i, want := range []string{"", "", LearnRejectScreened, LearnRejectScreened, LearnRejectScreened, LearnRejectScreened, LearnRejectInvalid} {
		wantResult(t, got[i], want == "", want)
	}
	raw, err := json.Marshal(x.sent)
	must(t, err)
	for _, no := range []string{"sk-abcdefghijklmnop1234", "hunter2secret", talk, LearnTurnUser + "pass", strings.Repeat("나", 300), strings.Repeat("가", 300)} {
		if strings.Contains(string(raw), no) {
			t.Errorf("보낸 것에 %q가 있다", ClipRunes(no, 30))
		}
	}
	if len(x.sent[0].Items) != 2 {
		t.Errorf("거른 항목을 보냈다: %d개", len(x.sent[0].Items))
	}
}

// learnFieldsSent는 항목의 칸마다, 거기에 적은 글이 그대로 서버로 나가는 종류다. 비어 있는 칸은 정해진 값만 나가거나 아예 나가지 않는다.
var learnFieldsSent = map[string][]string{
	"Kind": nil, "Host": nil, "Session": nil, "TargetKind": nil, "Target": nil, "MemoryID": nil, "MemoryKind": nil, "AppliesTo": nil,
	"Absorb": nil, "OtherID": nil, "Split": nil, "Keep": nil,
	"Title":   {LearnAdd, LearnSupersede, LearnEdit, LearnResolve},
	"Body":    {LearnAdd, LearnSupersede, LearnEdit, LearnResolve},
	"Tags":    {LearnAdd, LearnSupersede, LearnEdit},
	"Aliases": {LearnAdd, LearnSupersede},
	"Topic":   {LearnAdd, LearnSupersede, LearnEdit, LearnTopic},
	"Quote":   {LearnAdd, LearnSupersede},
	"Note":    {LearnSupersede, LearnEdit, LearnRemove, LearnMerge, LearnTopic, LearnLink, LearnResolve},
}

// 정리 에이전트는 믿을 수 없는 대화를 읽는다: 어느 칸에든 대화의 글이나 비밀 값을 적을 수 있다고 보고 모든 칸을 돌려 본다.
func TestLearnSpace_어느_칸에_적어도_그_종류가_쓰는_글만_나가고_비밀_값은_나가지_않는다(t *testing.T) {
	const marker, secret = "표식이 되는 말", "ghp_a1B2a1B2a1B2a1B2a1B2a1B2a1B2a1B2a1B2"
	var names []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[LearnItem]()) {
		names = append(names, f.Name)
	}
	if known := slices.Sorted(maps.Keys(learnFieldsSent)); !slices.Equal(known, slices.Sorted(slices.Values(names))) {
		t.Fatalf("항목의 칸 %v, 서버로 나가도 되는지 정한 칸 %v", names, known)
	}
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 3)
	tk := x.run()
	x.answer = func(LearnSending) (LearnSent, error) { return LearnSent{State: LearnTaken}, nil }
	for _, kind := range LearnKinds {
		base := LearnItem{Kind: kind, Host: learnHost, Session: x.talk, MemoryID: theirs[0]}
		switch kind {
		case LearnAdd, LearnSupersede:
			base.MemoryKind, base.AppliesTo, base.Title, base.Body = KindFact, "user", "제목", "본문"
		case LearnEdit, LearnResolve:
			base.Title, base.Body = "제목", "본문"
		case LearnMerge:
			base.Absorb = []string{theirs[1]}
		case LearnTopic:
			base.Topic = "주제"
		case LearnLink:
			base.OtherID = theirs[2]
		}
		if kind == LearnResolve {
			base.Split = "f-0123456789ab"
		}
		sends := func(it LearnItem) (sent bool, body string) {
			x.sent = nil
			_, err := x.s.DB().Exec(`UPDATE learn_runs SET items=0`) // 한 정리의 항목 수에 막히지 않게
			must(t, err)
			x.report(tk, it)
			raw, err := json.Marshal(x.sent)
			must(t, err)
			return len(x.sent) > 0, string(raw)
		}
		if sent, _ := sends(base); sent == (kind == LearnCorrection) {
			t.Errorf("%s: 바탕이 되는 항목을 보냈는가 %v", kind, sent)
		}
		for _, name := range names {
			for _, value := range []string{marker, "repo:" + marker, "product:" + marker, "m-" + marker, secret, "repo:github.com/" + secret, "product:" + secret, "m-" + secret, "f-" + secret} {
				it := base
				switch f := reflect.ValueOf(&it).Elem().FieldByName(name); f.Interface().(type) {
				case string:
					f.SetString(value)
				case []string:
					f.Set(reflect.ValueOf([]string{value}))
				case bool: // 글을 담지 못한다
					continue
				default:
					t.Fatalf("%s: 이 꼴의 칸에 글을 넣어 볼 줄 모른다", name)
				}
				_, body := sends(it)
				if strings.Contains(body, secret) {
					t.Errorf("%s의 %s: %q의 비밀 값이 나갔다", kind, name, value)
				}
				if got := strings.Contains(body, marker); strings.HasSuffix(value, marker) && got != slices.Contains(learnFieldsSent[name], kind) {
					t.Errorf("%s의 %s에 적은 글이 나갔는가 %v", kind, name, got)
				}
			}
		}
	}
}

func TestLearnSpace_재료에_주지_않은_세션은_이름도_때도_나가지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 2)
	_, err := x.s.LearnDone(x.run().Ticket)
	must(t, err)
	before := x.talk // 앞 정리가 읽은 세션이다
	x.c.t = x.c.t.Add(25 * time.Hour)
	tk := x.run()
	wantResult(t, x.report(tk, learnEditIn(before, theirs[0], "앞 정리의 세션으로 고침")).Items[0], true, "")
	if it := x.sent[0].Items[0].Item; it.Session != "" {
		t.Errorf("이 실행이 주지 않은 세션 %q", it.Session)
	}
	x.sent = nil
	o := x.options()
	o.SpokeAt = func(string, string, int64) (int64, error) { return x.c.t.UnixMilli(), nil }
	got := report(t, x.s, tk, o, learnEditIn("대화에서 옮긴 말", theirs[0], "글"), learnEditIn(x.talk, theirs[1], "글"), addItem("대화에서 옮긴 말", "새 기억", "본문"))
	wantResult(t, got[0], true, "")
	wantResult(t, got[1], true, "")
	wantResult(t, got[2], false, LearnRejectInvalid) // 새 기억은 읽은 세션에 근거해야 한다
	if got[2].Detail == "" {
		t.Error("까닭을 쉬운 말로 주지 않았다")
	}
	in := x.sent[0].Items
	if len(in) != 2 || in[0].Item.Host != "" || in[0].Item.Session != "" || in[0].EvidenceAt != 0 {
		t.Errorf("주지 않은 세션을 실었다: %+v", in)
	}
	if in[1].Item.Host != learnHost || in[1].Item.Session != x.talk || in[1].EvidenceAt == 0 {
		t.Errorf("준 세션을 싣지 않았다: %+v", in[1])
	}
	// 이 컴퓨터의 기억에 적용할 때는 전과 같다
	wantResult(t, report(t, x.s, tk, LearnOptions{}, addItem("다른 세션", "여기의 새 기억", "본문"))[0], true, "")
}

// 폴더의 기억을 서버에 두기로 고르지 않았으면, 있는 기억을 그 폴더로 옮기는 항목도 폴더의 경로를 싣지 않는다.
func TestLearnSpace_폴더의_경로는_폴더를_서버에_두기로_했을_때만_나간다(t *testing.T) {
	for _, takes := range []bool{false, true} {
		x := newLearnSpace(t)
		theirs := aiMemories(t, x.far, "서버", 3)
		x.takes = takes
		tk := x.run()
		got := x.report(tk, LearnItem{Kind: LearnEdit, MemoryID: theirs[0], AppliesTo: "repo:/home/someone/app"},
			LearnItem{Kind: LearnEdit, MemoryID: theirs[1], AppliesTo: "repo:github.com/me/app"}, LearnItem{Kind: LearnEdit, MemoryID: theirs[2], AppliesTo: "repo:이름만"}).Items
		want := ""
		if !takes {
			want = LearnRejectInvalid
		}
		wantResult(t, got[0], takes, want)
		wantResult(t, got[1], true, "")
		wantResult(t, got[2], false, LearnRejectInvalid)
		raw, err := json.Marshal(x.sent)
		must(t, err)
		if strings.Contains(string(raw), "/home/someone") != takes {
			t.Errorf("폴더를 서버에 두는가 %v: 보낸 것 %s", takes, raw)
		}
	}
}

// 에이전트가 appliesTo에 적은 글은 저장소의 원격이 만드는 꼴일 때만 나간다. appliesTo를 쓰지 않는 종류에서는 나가지도, 막지도 않는다.
func TestLearnSpace_저장소는_원격의_꼴일_때만_나가고_쓰지_않는_종류는_보지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	x.takes = false
	theirs := aiMemories(t, x.far, "서버", 9)
	tk := x.run()
	folder := "repo:/home/someone/app"
	var items []LearnItem
	for i, to := range []string{"repo:myserver:project", "repo:github.com/me/app", "repo:Users/someone/work/app", "repo:file:///home/someone/app", "repo:../someone/app", folder} {
		items = append(items, LearnItem{Kind: LearnEdit, MemoryID: theirs[i], AppliesTo: to})
	}
	items = append(items, LearnItem{Kind: LearnRemove, MemoryID: theirs[6], AppliesTo: folder}, LearnItem{Kind: LearnTopic, MemoryID: theirs[7], Topic: "주제", AppliesTo: "repo:이름만"})
	for i, r := range x.report(tk, items...).Items {
		if sent := i < 2 || i > 5; sent {
			wantResult(t, r, true, "")
		} else {
			wantResult(t, r, false, LearnRejectInvalid)
		}
	}
	raw, err := json.Marshal(x.sent)
	must(t, err)
	if strings.Contains(string(raw), "someone") {
		t.Errorf("보낸 것 %s", raw)
	}
}

// 저장이 받지 않을 글은 보내기 전에 거절한다.
func TestLearnSpace_저장의_한도를_넘는_고침은_보내지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 3)
	tk := x.run()
	rule := editItem(theirs[1], strings.Repeat("가", MaxClaimRunes+1))
	rule.MemoryKind = KindRule
	fits := editItem(theirs[2], strings.Repeat("가", MaxClaimRunes))
	fits.MemoryKind, fits.Topic = KindRule, "주제"
	got := x.report(tk, editItem(theirs[0], strings.Repeat("a", 32<<10+1)), rule, fits).Items
	wantResult(t, got[0], false, LearnRejectInvalid)
	wantResult(t, got[1], false, LearnRejectInvalid)
	wantResult(t, got[2], true, "")
	if len(x.sent) != 1 || len(x.sent[0].Items) != 1 {
		t.Errorf("보낸 묶음 %d개: 거절할 글을 보냈다", len(x.sent))
	}
}

func TestLearnSpace_꼴이_틀린_갈라짐_표시는_없는_표시처럼_거절하고_보내지_않는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 1)[0]
	tk := x.run()
	for _, split := range []string{"대화에서 옮긴 말", "f-0123", "f-0123456789abc", "m-0123456789ab", "f-0123456789ab\n말"} {
		got := x.report(tk, LearnItem{Kind: LearnResolve, MemoryID: theirs, Split: split, Keep: true})
		wantResult(t, got.Items[0], false, LearnRejectNotLive)
	}
	if len(x.sent) != 0 {
		t.Errorf("보냈다: %+v", x.sent)
	}
	wantResult(t, x.report(tk, LearnItem{Kind: LearnResolve, MemoryID: theirs, Split: "f-0123456789ab", Keep: true}).Items[0], false, LearnRejectNotLive)
	if len(x.sent) != 1 {
		t.Errorf("꼴이 맞는 표시를 서버에 묻지 않았다")
	}
}

func TestLearnSpace_답_없는_묶음은_바꿀_수_있는_기억만큼만_핵심의_몫을_쥔다(t *testing.T) {
	x := newLearnSpace(t)
	pinned := pinnedUserRules(t, x.s, LearnMaxCoreDown)
	tk := x.run()
	x.answer = func(LearnSending) (LearnSent, error) { return LearnSent{State: LearnUnsent}, nil }
	x.report(tk, addItem(x.talk, "새 기억", "본문"))
	if in := x.sent[0]; in.CoreDown != 1 || runCount(t, x.s, LearnCountCoreDown) != 1 {
		t.Errorf("준 핵심의 몫 %d, 쥔 것 %d", in.CoreDown, runCount(t, x.s, LearnCountCoreDown))
	}
	for i, m := range pinned { // 답 없는 것까지 합쳐 한도를 지킨다
		ok := i < LearnMaxCoreDown-1
		want := LearnRejectCoreLimit
		if ok {
			want = ""
		}
		wantResult(t, x.report(tk, LearnItem{Kind: LearnUnpin, MemoryID: m.ID}).Items[0], ok, want)
	}
}

func TestLearnSpace_한_번에_보낼_크기를_넘는_항목만_거절한다(t *testing.T) {
	x := newLearnSpace(t)
	tk := x.run()
	o := x.options()
	o.SendMax = 5000
	big := func(title string) LearnItem {
		it := addItem(x.talk, title, strings.Repeat("가나다 ", 200)) // 한 글자가 3바이트다
		it.MemoryKind = KindLesson
		return it
	}
	got := report(t, x.s, tk, o, big("하나"), big("둘"), big("셋"), addItem(x.talk, "작은 것", "본문"))
	for i, want := range []string{"", "", LearnRejectTooLarge, ""} {
		wantResult(t, got[i], want == "", want)
	}
	raw, err := json.Marshal(x.sent[0].Items)
	must(t, err)
	if len(raw) > o.SendMax {
		t.Errorf("보낸 크기 %d", len(raw))
	}
	if got[2].Detail == "" {
		t.Error("까닭을 쉬운 말로 주지 않았다")
	}
}

func TestLearnSpace_교정의_대상이_서버에만_있어도_받고_사건은_여기에_남는다(t *testing.T) {
	x := newLearnSpace(t)
	theirs := aiMemories(t, x.far, "서버", 1)[0]
	tk := x.run()
	o := x.options()
	o.Said = func(string, string, string) (bool, error) { return true, nil }
	fix := LearnItem{Kind: LearnCorrection, Host: learnHost, Session: "세션", Quote: "그게 아니다", TargetKind: TargetKindMemory, Target: theirs}
	gone := fix
	gone.Target = "m-0123456789ab"
	got := report(t, x.s, tk, o, fix, gone)
	wantResult(t, got[0], true, "")
	wantResult(t, got[1], false, LearnRejectNotLive)
	if len(x.sent) != 0 || eventCount(t, x.far, EventCorrection) != 0 || eventCount(t, x.s, EventCorrection) != 1 {
		t.Errorf("보낸 것 %d, 여기의 사건 %d", len(x.sent), eventCount(t, x.s, EventCorrection))
	}
}

func runCounts(t *testing.T, s *Store) map[string]int {
	t.Helper()
	var raw string
	must(t, s.DB().QueryRow(`SELECT counts FROM learn_runs ORDER BY rowid DESC LIMIT 1`).Scan(&raw))
	return learnCounts(raw)
}
