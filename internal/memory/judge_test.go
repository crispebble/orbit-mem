package memory

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

const (
	judgeEarly int64 = 1000
	judgeMid   int64 = 2000
	judgeLate  int64 = 3000
)

func judgeBase() Content {
	return Content{
		Kind: KindFact, Scope: ScopeGlobal, Topic: "port", State: StateCurrent, Title: "포트", Body: "포트 8080",
		Tags: []string{"a"}, Aliases: []string{"port"}, Tools: []string{"Bash"}, ReviewDays: 90, ReviewDue: 10000,
	}
}

// standing is c as the server holds it, every bundle having taken its value at at.
func standing(c Content, at int64) Standing {
	return Standing{Content: c, TextAt: at, PlaceAt: at, StateAt: at, PinAt: at, ReviewAt: at, Version: 7}
}

func judged(change ...func(*Content)) Content {
	c := judgeBase()
	for _, f := range change {
		f(&c)
	}
	return c
}

func text(body string) func(*Content) { return func(c *Content) { c.Body = body } }
func state(st, by string) func(*Content) {
	return func(c *Content) { c.State, c.SupersededBy = st, by }
}
func tags(t ...string) func(*Content) { return func(c *Content) { c.Tags = t } }
func due(at int64) func(*Content)     { return func(c *Content) { c.ReviewDue = at } }

func sameJudged(t *testing.T, got, want Content) {
	t.Helper()
	norm := func(c Content) Content {
		for _, p := range []*[]string{&c.Tags, &c.Aliases, &c.Tools} {
			if len(*p) == 0 {
				*p = nil
			}
		}
		return c
	}
	if !reflect.DeepEqual(norm(got), norm(want)) {
		t.Errorf("Write\n got %+v\nwant %+v", got, want)
	}
}

func TestJudge_묶음마다_바꾼_쪽을_따르고_둘_다면_나중_것을_따른다(t *testing.T) {
	bundles := []struct {
		name               string
		mine, theirs, both func(*Content) // both: 둘 다 바꿨고 내가 나중일 때의 값. 없으면 mine
	}{
		{name: "글", mine: text("내 글"), theirs: text("남의 글")},
		{name: "제목", mine: func(c *Content) { c.Title = "내 제목" }, theirs: text("남의 글")},
		{name: "종류", mine: func(c *Content) { c.Kind = KindRule }, theirs: func(c *Content) { c.Kind = KindLesson }},
		{name: "자리", mine: func(c *Content) { c.Scope, c.Project = "product:mine", "/mine" }, theirs: func(c *Content) { c.Topic = "other" }},
		{name: "상태", mine: state(StateRemoved, ""), theirs: state(StateSuperseded, "m-2")},
		{name: "핵심", mine: func(c *Content) { c.Pinned = true }, theirs: func(c *Content) { c.Pinned = true }},
		{name: "재검토 주기", mine: func(c *Content) { c.ReviewDays = 30 }, theirs: func(c *Content) { c.ReviewDays = 180 }},
		{name: "보존 등급", mine: func(c *Content) { c.Retention = RetentionDurable }, theirs: func(c *Content) { c.Retention = RetentionVolatile }},
		{name: "태그", mine: tags("a", "mine"), theirs: tags("a", "theirs"), both: tags("a", "theirs", "mine")},
		{name: "별칭", mine: func(c *Content) { c.Aliases = []string{"port", "mine"} }, theirs: func(c *Content) { c.Aliases = []string{"port", "theirs"} },
			both: func(c *Content) { c.Aliases = []string{"port", "theirs", "mine"} }},
		{name: "도구", mine: func(c *Content) { c.Tools = []string{"Bash", "Edit"} }, theirs: func(c *Content) { c.Tools = []string{"Bash", "Read"} },
			both: func(c *Content) { c.Tools = []string{"Bash", "Read", "Edit"} }},
	}
	times := []struct {
		name          string
		mine, theirs  int64
		mineIsTheLast bool
	}{
		{"내가 나중", judgeLate, judgeEarly, true},
		{"남이 나중", judgeEarly, judgeLate, false},
		{"같은 때", judgeMid, judgeMid, false},
	}
	for _, b := range bundles {
		for _, who := range []string{"아무도", "나만", "남만", "둘 다"} {
			for _, at := range times {
				t.Run(fmt.Sprintf("%s/%s/%s", b.name, who, at.name), func(t *testing.T) {
					mine, now := judgeBase(), judgeBase()
					if who == "나만" || who == "둘 다" {
						b.mine(&mine)
					}
					if who == "남만" || who == "둘 다" {
						b.theirs(&now)
					}
					var want Content
					switch {
					case who == "나만":
						want = mine
					case who != "둘 다":
						want = now
					case b.both != nil:
						want = judged(b.both)
					case at.mineIsTheLast:
						want = mine
					default:
						want = now
					}
					// 제목만 바꾼 내 것과 본문만 바꾼 남의 것은 한 묶음이라 섞이지 않는다.
					got := Judge(judgeBase(), standing(now, at.theirs), mine, at.mine, true)
					sameJudged(t, got.Write, want)
					isText := !SameText(mine, judgeBase())
					theirText := !SameText(now, judgeBase())
					if keep := isText && !SameText(want, mine); got.KeepMine != keep {
						t.Errorf("KeepMine %v, want %v", got.KeepMine, keep)
					}
					lost := 0
					if theirText && !SameText(want, now) {
						lost = 7
					}
					if got.LostTheirs != lost {
						t.Errorf("LostTheirs %d, want %d", got.LostTheirs, lost)
					}
					if got.Drop || got.Revives {
						t.Errorf("Drop %v Revives %v", got.Drop, got.Revives)
					}
				})
			}
		}
	}
}

// 상태 규칙의 줄마다 하나.
func TestJudge_치우거나_대체한_쪽과_고친_쪽이_부딪치면_상태_규칙을_따른다(t *testing.T) {
	removed := state(StateRemoved, "")
	superseded := state(StateSuperseded, "m-2")
	cases := []struct {
		name            string
		base            []func(*Content)
		theirs, mine    []func(*Content)
		theirAt, mineAt int64
		expired         bool
		want            []func(*Content)
		keep, revives   bool
		lost            int
	}{
		{name: "남이 치운 뒤에 내가 글을 고치면 되살아난다", theirs: []func(*Content){removed}, mine: []func(*Content){text("내 글")},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){text("내 글")}, revives: true},
		{name: "내가 글을 고친 뒤에 남이 치우면 치워진 채고 내 글은 남긴다", theirs: []func(*Content){removed}, mine: []func(*Content){text("내 글")},
			theirAt: judgeLate, mineAt: judgeEarly, want: []func(*Content){removed}, keep: true},
		{name: "같은 때의 치움과 고침은 서버의 치움을 둔다", theirs: []func(*Content){removed}, mine: []func(*Content){text("내 글")},
			theirAt: judgeMid, mineAt: judgeMid, want: []func(*Content){removed}, keep: true},
		{name: "남이 글을 고친 뒤에 내가 치우면 치운다", theirs: []func(*Content){text("남의 글")}, mine: []func(*Content){removed},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, text("남의 글")}},
		{name: "내가 치운 뒤에 남이 글을 고치면 현재값이다", theirs: []func(*Content){text("남의 글")}, mine: []func(*Content){removed},
			theirAt: judgeLate, mineAt: judgeEarly, want: []func(*Content){text("남의 글")}},
		{name: "남이 치운 기억의 태그만 나중에 고치면 치워진 채다", theirs: []func(*Content){removed}, mine: []func(*Content){tags("a", "b")},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, tags("a", "b")}},
		{name: "내가 치우고 남이 태그만 나중에 고치면 치운다", theirs: []func(*Content){tags("a", "b")}, mine: []func(*Content){removed},
			theirAt: judgeLate, mineAt: judgeEarly, want: []func(*Content){removed, tags("a", "b")}},
		{name: "남이 대체한 옛 기억을 내가 나중에 고쳐도 대체된 채다", theirs: []func(*Content){superseded}, mine: []func(*Content){text("내 글")},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){superseded}, keep: true},
		{name: "내가 대체한 옛 기억을 남이 나중에 고쳐도 대체하고 남의 글을 표시한다", theirs: []func(*Content){text("남의 글")}, mine: []func(*Content){superseded},
			theirAt: judgeLate, mineAt: judgeEarly, want: []func(*Content){superseded, text("남의 글")}, lost: 7},
		{name: "내가 대체한 옛 기억을 남이 먼저 고쳤어도 남의 글을 표시한다", theirs: []func(*Content){text("남의 글")}, mine: []func(*Content){superseded},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){superseded, text("남의 글")}, lost: 7},
		{name: "날이 지나 치워진 기억은 고쳐도 되살리지 않는다", theirs: []func(*Content){removed}, mine: []func(*Content){text("내 글")},
			theirAt: judgeEarly, mineAt: judgeLate, expired: true, want: []func(*Content){removed}, keep: true},
		{name: "치워진 것을 보고 고치면 되살리지 않는다", base: []func(*Content){removed}, theirs: []func(*Content){removed},
			mine: []func(*Content){removed, text("내 글")}, theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, text("내 글")}},
		{name: "치워진 것을 내가 되살리면 되살아난다", base: []func(*Content){removed}, theirs: []func(*Content){removed},
			theirAt: judgeEarly, mineAt: judgeLate, want: nil, revives: true},
		{name: "남이 고치고 치운 것을 내가 그보다 나중에 고치면 되살리고 나중 글을 따른다", theirs: []func(*Content){removed, text("남의 글")},
			mine: []func(*Content){text("내 글")}, theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){text("내 글")}, revives: true, lost: 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := judged(c.base...)
			apply := func(fs []func(*Content)) Content {
				out := judged(c.base...)
				for _, f := range fs {
					f(&out)
				}
				return out
			}
			now := standing(apply(c.theirs), c.theirAt)
			now.Expired = c.expired
			mine := apply(c.mine)
			if c.name == "치워진 것을 내가 되살리면 되살아난다" {
				state(StateCurrent, "")(&mine)
			}
			got := Judge(base, now, mine, c.mineAt, true)
			sameJudged(t, got.Write, judged(c.want...))
			if got.KeepMine != c.keep || got.LostTheirs != c.lost || got.Revives != c.revives {
				t.Errorf("KeepMine %v LostTheirs %d Revives %v, want %v %d %v", got.KeepMine, got.LostTheirs, got.Revives, c.keep, c.lost, c.revives)
			}
		})
	}
}

func TestJudge_값마다_그_값이_바뀐_때와_견준다(t *testing.T) {
	now := standing(judged(text("남의 글"), func(c *Content) { c.Pinned = true; c.Topic = "other" }), judgeEarly)
	now.PlaceAt = judgeLate
	got := Judge(judgeBase(), now, judged(text("내 글"), func(c *Content) { c.Topic = "mine" }), judgeMid, true)
	sameJudged(t, got.Write, judged(text("내 글"), func(c *Content) { c.Pinned = true; c.Topic = "other" }))
}

func TestJudge_띄어쓰기만_다른_글은_같은_글이다(t *testing.T) {
	t.Run("둘 다 고치면 서버의 것을 두고 밀린 글이 없다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(text("포트  9090")), judgeEarly), judged(text("포트\n9090 ")), judgeLate, true)
		sameJudged(t, got.Write, judged(text("포트  9090")))
		if got.KeepMine || got.LostTheirs != 0 {
			t.Errorf("KeepMine %v LostTheirs %d", got.KeepMine, got.LostTheirs)
		}
	})
	t.Run("남이 띄어쓰기만 고친 글은 내 고침을 밀지 않는다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(text("포트   8080")), judgeLate), judged(text("포트 9090")), judgeEarly, true)
		sameJudged(t, got.Write, judged(text("포트 9090")))
		if got.KeepMine || got.LostTheirs != 0 {
			t.Errorf("KeepMine %v LostTheirs %d", got.KeepMine, got.LostTheirs)
		}
	})
	t.Run("나만 띄어쓰기를 고치면 적용한다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judgeBase(), judgeEarly), judged(text("포트\n8080")), judgeLate, true)
		sameJudged(t, got.Write, judged(text("포트\n8080")))
	})
	t.Run("띄어쓰기만 고친 것은 치운 기억을 되살리지 않는다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(state(StateRemoved, "")), judgeEarly), judged(text("포트\n8080")), judgeLate, true)
		if got.Write.State != StateRemoved || got.Revives || got.KeepMine {
			t.Errorf("State %s Revives %v KeepMine %v", got.Write.State, got.Revives, got.KeepMine)
		}
	})
}

func TestJudge_태그는_더한_것과_뺀_것을_모두_반영한다(t *testing.T) {
	base := judged(tags("a", "b", "c"))
	got := Judge(base, standing(judged(tags("a", "c", "theirs")), judgeLate), judged(tags("b", "c", "mine")), judgeEarly, true)
	sameJudged(t, got.Write, judged(tags("c", "theirs", "mine")))
}

func TestJudge_모음이_한도를_넘으면_서버의_것을_먼저_둔다(t *testing.T) {
	many := func(prefix string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%s%d", prefix, i))
		}
		return out
	}
	theirs, mine := many("t", 7), many("m", 7)
	want := append(slices.Clone(theirs), mine[:3]...)
	fill := func(v []string) func(*Content) {
		return func(c *Content) { c.Tags, c.Aliases, c.Tools = v, v, v }
	}
	got := Judge(judged(fill(nil)), standing(judged(fill(theirs)), judgeEarly), judged(fill(mine)), judgeLate, true)
	sameJudged(t, got.Write, judged(fill(want)))
}

func TestJudge_별칭은_대소문자만_다르면_같은_것이다(t *testing.T) {
	aliases := func(v ...string) func(*Content) { return func(c *Content) { c.Aliases = v } }
	got := Judge(judgeBase(), standing(judged(aliases("port", "Listen")), judgeEarly), judged(aliases("port", "listen")), judgeLate, true)
	sameJudged(t, got.Write, judged(aliases("port", "Listen")))
}

func TestJudge_덮을_수_없는_출처의_글은_나중이어도_밀린다(t *testing.T) {
	cases := []struct {
		name  string
		now   Content
		lost  int
		state string
	}{
		{"남이 안 고쳤어도", judgeBase(), 0, StateCurrent},
		{"남이 먼저 고쳤어도", judged(text("남의 글")), 0, StateCurrent},
		{"남이 치운 기억은 되살리지 않는다", judged(state(StateRemoved, "")), 0, StateRemoved},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Judge(judgeBase(), standing(c.now, judgeEarly), judged(text("내 글"), tags("a", "b")), judgeLate, false)
			want := c.now
			want.Tags = []string{"a", "b"}
			sameJudged(t, got.Write, want)
			if !got.KeepMine || got.LostTheirs != c.lost || got.Revives {
				t.Errorf("KeepMine %v LostTheirs %d Revives %v", got.KeepMine, got.LostTheirs, got.Revives)
			}
		})
	}
}

func TestJudge_확인은_확인한_글이_지금_글일_때만_센다(t *testing.T) {
	cases := []struct {
		name      string
		now, mine Content
		want      int64
		drop      bool
	}{
		{"나만 확인", judgeBase(), judged(due(20000)), 20000, false},
		{"남이 태그만 고쳤으면 센다", judged(tags("a", "b")), judged(due(20000)), 20000, false},
		{"남이 글을 고쳤으면 버린다", judged(text("남의 글")), judged(due(20000)), 10000, true},
		{"남이 더 늦게 확인했으면 늦은 쪽", judged(due(30000)), judged(due(20000)), 30000, false},
		{"내가 더 늦게 확인했으면 늦은 쪽", judged(due(20000)), judged(due(30000)), 30000, false},
		{"나만 주기를 줄이면 앞당겨진다", judgeBase(), judged(due(5000)), 5000, false},
		{"남만 확인", judged(due(20000)), judgeBase(), 20000, false},
		{"밀린 글을 고치며 한 확인은 세지 않는다", judged(text("남의 글")), judged(text("내 글"), due(20000)), 10000, false},
		{"이긴 글을 고치며 한 확인은 센다", judgeBase(), judged(text("내 글"), due(20000)), 20000, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 남의 글이 나중이다.
			got := Judge(judgeBase(), standing(c.now, judgeLate), c.mine, judgeEarly, true)
			if got.Write.ReviewDue != c.want || got.Drop != c.drop {
				t.Errorf("ReviewDue %d Drop %v, want %d %v", got.Write.ReviewDue, got.Drop, c.want, c.drop)
			}
		})
	}
}

func TestJudge_결과의_모음은_입력과_배열을_나눠_쓰지_않는다(t *testing.T) {
	mine := judged(tags("a", "mine"))
	got := Judge(judgeBase(), standing(judgeBase(), judgeEarly), mine, judgeLate, true)
	got.Write.Tags[0] = "changed"
	if mine.Tags[0] != "a" {
		t.Errorf("mine.Tags %v", mine.Tags)
	}
}

func TestJudge_ContentOf는_기억의_견줄_값을_옮긴다(t *testing.T) {
	m := Memory{
		ID: "m-1", Kind: KindRule, Scope: "product:x", Project: "/p", Topic: "t", State: StateSuperseded, SupersededBy: "m-2",
		Title: "제목", Body: "본문", Retention: RetentionDurable, Tags: []string{"a"}, Aliases: []string{"b"}, Tools: []string{"Bash"},
		Pinned: true, ReviewDays: 30, ReviewAt: 123, Version: 4, UpdatedAt: 99,
	}
	got := ContentOf(m)
	sameJudged(t, got, Content{
		Kind: KindRule, Scope: "product:x", Project: "/p", Topic: "t", State: StateSuperseded, SupersededBy: "m-2",
		Title: "제목", Body: "본문", Retention: RetentionDurable, Tags: []string{"a"}, Aliases: []string{"b"}, Tools: []string{"Bash"},
		Pinned: true, ReviewDays: 30, ReviewDue: 123,
	})
	got.Tags[0], got.Aliases[0], got.Tools[0] = "x", "x", "x"
	if m.Tags[0] != "a" || m.Aliases[0] != "b" || m.Tools[0] != "Bash" {
		t.Errorf("ContentOf shares a slice with the memory: %+v", m)
	}
}

func TestCarry_바뀐_묶음만_바탕_위에_옮긴다(t *testing.T) {
	// seen: 쓴 때의 바탕. before: 그 뒤 남의 것을 받은 사본. after: 그 사본에서 돌린 결과.
	others := func(c *Content) {
		c.Title, c.Topic, c.Pinned, c.ReviewDays, c.ReviewDue = "남의 제목", "other", true, 30, 500
		c.State, c.SupersededBy = StateSuperseded, "m-2"
		c.Tags = []string{"a", "theirs"}
	}
	t.Run("아무것도 안 바뀌면 바탕이다", func(t *testing.T) {
		sameJudged(t, Carry(judgeBase(), judged(others), judged(others)), judgeBase())
	})
	changes := []struct {
		name        string
		after, want func(*Content)
	}{
		{"글", text("내 글"), func(c *Content) { c.Title, c.Body = "남의 제목", "내 글" }},
		{"자리", func(c *Content) { c.Kind = KindRule }, func(c *Content) { c.Kind, c.Topic = KindRule, "other" }},
		{"상태", state(StateRemoved, ""), state(StateRemoved, "")},
		{"핵심", func(c *Content) { c.Pinned = false }, func(c *Content) { c.Pinned = false }},
		{"재검토 주기", func(c *Content) { c.ReviewDays = 7 }, func(c *Content) { c.ReviewDays = 7 }},
		{"재검토일", due(900), due(900)},
		{"태그", tags("theirs", "mine"), tags("mine")},
		{"별칭", func(c *Content) { c.Aliases = []string{"port", "mine"} }, func(c *Content) { c.Aliases = []string{"port", "mine"} }},
		{"도구", func(c *Content) { c.Tools = nil }, func(c *Content) { c.Tools = nil }},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			sameJudged(t, Carry(judgeBase(), judged(others), judged(others, c.after)), judged(c.want))
		})
	}
}
