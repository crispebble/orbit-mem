package memory

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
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
	return Standing{Content: c, TextAt: at, PlaceAt: at, StateAt: at, CadenceAt: at, Version: 7}
}

func judged(change ...func(*Content)) Content {
	c := judgeBase()
	for _, f := range change {
		f(&c)
	}
	return c
}

// edit is c written at at by a source the write rules let overwrite.
func edit(c Content, at int64) Edit { return Edit{Content: c, At: at, MayOverwrite: true} }

func untrusted(c Content, at int64) Edit { return Edit{Content: c, At: at} }

func reason(r string) func(*Content) { return func(c *Content) { c.StaleReason = r } }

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
		{name: "만료일", mine: func(c *Content) { c.ExpiresAt = 100 }, theirs: func(c *Content) { c.ExpiresAt = 200 }},
		{name: "치운 까닭", mine: func(c *Content) { c.State, c.StaleReason = StateRemoved, "내 까닭" },
			theirs: func(c *Content) { c.State, c.StaleReason = StateRemoved, "남의 까닭" }},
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
					server := standing(now, at.theirs)
					if who == "아무도" || who == "나만" {
						server.TextAt = judgeEarly // 남이 손대지 않은 글의 때는 바탕의 때다.
					}
					got := Judge(judgeBase(), server, edit(mine, at.mine))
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
		textAt          int64 // 0이면 theirAt
		expired         bool
		restates        bool
		untrusted       bool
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
			theirAt: judgeLate, mineAt: judgeEarly, textAt: judgeEarly, want: []func(*Content){removed, tags("a", "b")}},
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

		{name: "남이 치운 기억을 나중에 다시 저장하면 글이 같아도 되살아난다", theirs: []func(*Content){removed, reason("낡음")},
			theirAt: judgeEarly, mineAt: judgeLate, restates: true, revives: true},
		{name: "다시 저장은 글을 고친 것이 아니어서 남이 고친 글이 남는다", theirs: []func(*Content){removed, text("남의 글")},
			theirAt: judgeEarly, mineAt: judgeLate, restates: true, want: []func(*Content){text("남의 글")}, revives: true},
		{name: "같은 때의 치움과 다시 저장은 치워진 채다", theirs: []func(*Content){removed},
			theirAt: judgeMid, mineAt: judgeMid, restates: true, want: []func(*Content){removed}},
		{name: "치우기 전에 다시 저장한 것은 되살리지 않는다", theirs: []func(*Content){removed},
			theirAt: judgeLate, mineAt: judgeEarly, restates: true, want: []func(*Content){removed}},
		{name: "날이 지나 치워진 기억은 다시 저장해도 되살리지 않는다", theirs: []func(*Content){removed},
			theirAt: judgeEarly, mineAt: judgeLate, restates: true, expired: true, want: []func(*Content){removed}},
		{name: "대체된 기억은 다시 저장해도 대체된 채다", theirs: []func(*Content){superseded},
			theirAt: judgeEarly, mineAt: judgeLate, restates: true, want: []func(*Content){superseded}},
		{name: "덮을 수 없는 출처의 다시 저장은 되살리지 않는다", theirs: []func(*Content){removed},
			theirAt: judgeEarly, mineAt: judgeLate, restates: true, untrusted: true, want: []func(*Content){removed}},
		{name: "핵심만 바꾼 쓰기는 되살리지 않는다", theirs: []func(*Content){removed}, mine: []func(*Content){func(c *Content) { c.Pinned = true }},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, func(c *Content) { c.Pinned = true }}},
		{name: "대체된 것으로 본 기억은 남이 치운 뒤에 고치거나 다시 저장해도 되살리지 않는다", base: []func(*Content){superseded},
			theirs: []func(*Content){removed}, mine: []func(*Content){text("내 글")}, theirAt: judgeEarly, mineAt: judgeLate, restates: true,
			want: []func(*Content){removed}, keep: true},
		{name: "둘 다 치우면 나중 쪽의 까닭", theirs: []func(*Content){removed, reason("남의 까닭")}, mine: []func(*Content){removed, reason("내 까닭")},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, reason("내 까닭")}},
		{name: "나만 치우면 내 까닭", mine: []func(*Content){removed, reason("내 까닭")},
			theirAt: judgeLate, mineAt: judgeEarly, textAt: judgeEarly, want: []func(*Content){removed, reason("내 까닭")}},
		{name: "치움이 밀리면 까닭도 남기지 않는다", theirs: []func(*Content){text("남의 글")}, mine: []func(*Content){removed, reason("내 까닭")},
			theirAt: judgeLate, mineAt: judgeEarly, want: []func(*Content){text("남의 글")}},
		{name: "남이 치운 기억의 태그를 고치면 남의 까닭", theirs: []func(*Content){removed, reason("남의 까닭")}, mine: []func(*Content){tags("a", "b")},
			theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, reason("남의 까닭"), tags("a", "b")}},
		{name: "까닭만 다른 것은 상태를 바꾼 것이 아니다", base: []func(*Content){removed, reason("처음")}, theirs: []func(*Content){reason("남의 까닭")},
			mine: []func(*Content){reason("내 까닭")}, theirAt: judgeEarly, mineAt: judgeLate, want: []func(*Content){removed, reason("남의 까닭")}},
		{name: "되살리면 까닭을 비운다", base: []func(*Content){removed, reason("처음")}, mine: []func(*Content){state(StateCurrent, "")},
			theirAt: judgeEarly, mineAt: judgeLate, revives: true},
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
			if c.textAt != 0 {
				now.TextAt = c.textAt
			}
			mine := apply(c.mine)
			if c.name == "치워진 것을 내가 되살리면 되살아난다" {
				state(StateCurrent, "")(&mine)
			}
			write := edit(mine, c.mineAt)
			write.Restates, write.MayOverwrite = c.restates, !c.untrusted
			got := Judge(base, now, write)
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
	got := Judge(judgeBase(), now, edit(judged(text("내 글"), func(c *Content) { c.Topic = "mine" }), judgeMid))
	sameJudged(t, got.Write, judged(text("내 글"), func(c *Content) { c.Pinned = true; c.Topic = "other" }))
}

func TestJudge_띄어쓰기만_다른_글은_같은_글이다(t *testing.T) {
	t.Run("둘 다 고치면 서버의 것을 두고 밀린 글이 없다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(text("포트  9090")), judgeEarly), edit(judged(text("포트\n9090 ")), judgeLate))
		sameJudged(t, got.Write, judged(text("포트  9090")))
		if got.KeepMine || got.LostTheirs != 0 {
			t.Errorf("KeepMine %v LostTheirs %d", got.KeepMine, got.LostTheirs)
		}
	})
	t.Run("남이 띄어쓰기만 고친 글은 내 고침을 밀지 않는다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(text("포트   8080")), judgeLate), edit(judged(text("포트 9090")), judgeEarly))
		sameJudged(t, got.Write, judged(text("포트 9090")))
		if got.KeepMine || got.LostTheirs != 0 {
			t.Errorf("KeepMine %v LostTheirs %d", got.KeepMine, got.LostTheirs)
		}
	})
	t.Run("나만 띄어쓰기를 고치면 적용한다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judgeBase(), judgeEarly), edit(judged(text("포트\n8080")), judgeLate))
		sameJudged(t, got.Write, judged(text("포트\n8080")))
	})
	t.Run("띄어쓰기만 고친 것은 치운 기억을 되살리지 않는다", func(t *testing.T) {
		got := Judge(judgeBase(), standing(judged(state(StateRemoved, "")), judgeEarly), edit(judged(text("포트\n8080")), judgeLate))
		if got.Write.State != StateRemoved || got.Revives || got.KeepMine {
			t.Errorf("State %s Revives %v KeepMine %v", got.Write.State, got.Revives, got.KeepMine)
		}
	})
}

func TestJudge_태그는_더한_것과_뺀_것을_모두_반영한다(t *testing.T) {
	base := judged(tags("a", "b", "c"))
	got := Judge(base, standing(judged(tags("a", "c", "theirs")), judgeLate), edit(judged(tags("b", "c", "mine")), judgeEarly))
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
	got := Judge(judged(fill(nil)), standing(judged(fill(theirs)), judgeEarly), edit(judged(fill(mine)), judgeLate))
	sameJudged(t, got.Write, judged(fill(want)))
}

func TestJudge_별칭은_대소문자만_다르면_같은_것이다(t *testing.T) {
	aliases := func(v ...string) func(*Content) { return func(c *Content) { c.Aliases = v } }
	got := Judge(judgeBase(), standing(judged(aliases("port", "Listen")), judgeEarly), edit(judged(aliases("port", "listen")), judgeLate))
	sameJudged(t, got.Write, judged(aliases("port", "Listen")))
}

func TestJudge_덮을_수_없는_출처의_쓰기는_서버의_값을_하나도_바꾸지_않는다(t *testing.T) {
	everything := []func(*Content){text("내 글"), tags("a", "b"), state(StateRemoved, ""), reason("내 까닭"), due(20000), func(c *Content) {
		c.Kind, c.Topic, c.Pinned, c.ReviewDays, c.ExpiresAt = KindRule, "mine", true, 7, 900
		c.Aliases, c.Tools = []string{"mine"}, nil
	}}
	cases := []struct {
		name     string
		now      Content
		mine     Content
		restates bool
		keep     bool
	}{
		{name: "남이 안 고쳤어도", now: judgeBase(), mine: judged(everything...), keep: true},
		{name: "남이 먼저 고쳤어도", now: judged(text("남의 글")), mine: judged(everything...), keep: true},
		{name: "남이 치운 기억은 고쳐도 되살리지 않는다", now: judged(state(StateRemoved, "")), mine: judged(text("내 글"), tags("a", "b")), keep: true},
		{name: "남이 치운 기억은 다시 저장해도 되살리지 않는다", now: judged(state(StateRemoved, "")), mine: judgeBase(), restates: true},
		{name: "글이 같으면 남길 글도 없다", now: judgeBase(), mine: judged(tags("a", "b"), due(20000))},
		{name: "띄어쓰기만 다르면 남길 글도 없다", now: judgeBase(), mine: judged(text("포트\n8080"))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			write := untrusted(c.mine, judgeLate)
			write.Restates = c.restates
			got := Judge(judgeBase(), standing(c.now, judgeEarly), write)
			sameJudged(t, got.Write, c.now)
			if got.KeepMine != c.keep || got.LostTheirs != 0 || got.Revives || got.Drop {
				t.Errorf("KeepMine %v LostTheirs %d Revives %v Drop %v, want %v 0 false false", got.KeepMine, got.LostTheirs, got.Revives, got.Drop, c.keep)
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
			got := Judge(judgeBase(), standing(c.now, judgeLate), edit(c.mine, judgeEarly))
			if got.Write.ReviewDue != c.want || got.Drop != c.drop {
				t.Errorf("ReviewDue %d Drop %v, want %d %v", got.Write.ReviewDue, got.Drop, c.want, c.drop)
			}
		})
	}
}

func TestJudge_결과의_모음은_입력과_배열을_나눠_쓰지_않는다(t *testing.T) {
	mine := judged(tags("a", "mine"))
	got := Judge(judgeBase(), standing(judgeBase(), judgeEarly), edit(mine, judgeLate))
	got.Write.Tags[0] = "changed"
	if mine.Tags[0] != "a" {
		t.Errorf("mine.Tags %v", mine.Tags)
	}
}

func TestJudge_ContentOf는_기억의_견줄_값을_옮긴다(t *testing.T) {
	m := Memory{
		ID: "m-1", Kind: KindRule, Scope: "product:x", Project: "/p", Topic: "t", State: StateSuperseded, SupersededBy: "m-2",
		Title: "제목", Body: "본문", Retention: RetentionDurable, Tags: []string{"a"}, Aliases: []string{"b"}, Tools: []string{"Bash"},
		Pinned: true, ReviewDays: 30, ReviewAt: 123, Version: 4, UpdatedAt: 99, ExpiresAt: 456, StaleReason: "낡음",
	}
	got := ContentOf(m)
	sameJudged(t, got, Content{
		Kind: KindRule, Scope: "product:x", Project: "/p", Topic: "t", State: StateSuperseded, SupersededBy: "m-2",
		Title: "제목", Body: "본문", Retention: RetentionDurable, Tags: []string{"a"}, Aliases: []string{"b"}, Tools: []string{"Bash"},
		Pinned: true, ReviewDays: 30, ReviewDue: 123, ExpiresAt: 456, StaleReason: "낡음",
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
		{"치운 까닭은 상태를 따라간다", func(c *Content) { c.State, c.SupersededBy, c.StaleReason = StateRemoved, "", "내 까닭" },
			func(c *Content) { c.State, c.StaleReason = StateRemoved, "내 까닭" }},
		{"까닭만 바뀐 것은 옮기지 않는다", reason("내 까닭"), func(*Content) {}},
		{"만료일", func(c *Content) { c.ExpiresAt = 900 }, func(c *Content) { c.ReviewDays, c.ExpiresAt = 30, 900 }},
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

// 견주는 값은 보낼 목록의 파일과 서버 요청에 JSON으로 실린다. 갔다 온 값으로 판정이 달라지면 안 된다.
func TestJudge_JSON으로_갔다_와도_판정이_같다(t *testing.T) {
	m := Memory{
		Kind: KindRule, Scope: "product:x", Project: "/p", Topic: "t", State: StateSuperseded, SupersededBy: "m-2", StaleReason: "낡음",
		Title: "제목", Body: "본문", Retention: RetentionDurable, Tags: []string{"a"}, Aliases: []string{"b"}, Tools: []string{"Bash"},
		Pinned: true, ReviewDays: 30, ReviewAt: 123, ExpiresAt: 456,
	}
	full := Basis{Content: ContentOf(m), At: 99}
	// 칸이 늘었는데 ContentOf나 위의 기억에서 빠지면 여기서 걸린다.
	for _, v := range []reflect.Value{reflect.ValueOf(full), reflect.ValueOf(full.Content)} {
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				t.Errorf("%s is not filled", v.Type().Field(i).Name)
			}
		}
	}
	memoryType := reflect.TypeFor[Memory]()
	for _, f := range reflect.VisibleFields(reflect.TypeFor[Content]()) {
		want := "reviewDue,omitempty"
		if f.Name != "ReviewDue" {
			mf, ok := memoryType.FieldByName(f.Name)
			if !ok {
				t.Errorf("Memory has no %s", f.Name)
				continue
			}
			name, _, _ := strings.Cut(mf.Tag.Get("json"), ",")
			want = name + ",omitempty"
		}
		if got := f.Tag.Get("json"); got != want {
			t.Errorf("%s json %q, want %q", f.Name, got, want)
		}
	}
	if f, _ := reflect.TypeFor[Basis]().FieldByName("At"); f.Tag.Get("json") != "at,omitempty" {
		t.Errorf("At json %q", f.Tag.Get("json"))
	}

	roundTrip := func(b Basis) Basis {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		var out Basis
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	values := map[string]Basis{
		"모든 칸": full,
		"빈 값":  {},
		"빈 배열": {Content: Content{Tags: []string{}, Aliases: []string{}, Tools: []string{}}},
	}
	for an, a := range values {
		back := roundTrip(a)
		if back.At != a.At {
			t.Errorf("%s: At %d, want %d", an, back.At, a.At)
		}
		sameJudged(t, back.Content, a.Content)
		for bn, b := range values {
			want := Judge(a.Content, standing(b.Content, judgeEarly), edit(a.Content, judgeLate))
			got := Judge(back.Content, standing(roundTrip(b).Content, judgeEarly), edit(back.Content, judgeLate))
			sameJudged(t, got.Write, want.Write)
			got.Write, want.Write = Content{}, Content{}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s/%s: %+v, want %+v", an, bn, got, want)
			}
			sameJudged(t, Carry(back.Content, back.Content, roundTrip(b).Content), Carry(a.Content, a.Content, b.Content))
		}
	}
}

// 묶음마다 그 묶음의 때 하나만 내 것보다 이르게, 나머지 넷은 늦게 두고 그 반대로도 둔다. 다른 묶음의 때를 읽으면
// 둘 가운데 하나가 어긋난다. 핵심은 참거짓이라 둘 다 바꿨으면 같은 값이어서 때가 없다.
func TestJudge_묶음마다_그_묶음이_바뀐_때와_견준다(t *testing.T) {
	removed := state(StateRemoved, "")
	cases := []struct {
		name                  string
		at                    func(*Standing) *int64
		theirs, mine          func(*Content)
		mineLater, theirLater func(*Content)
	}{
		{"글", func(s *Standing) *int64 { return &s.TextAt }, text("남의 글"), text("내 글"), text("내 글"), text("남의 글")},
		{"치움과 글 고침", func(s *Standing) *int64 { return &s.TextAt }, text("남의 글"), removed,
			func(c *Content) { c.Body, c.State = "남의 글", StateRemoved }, text("남의 글")},
		{"자리", func(s *Standing) *int64 { return &s.PlaceAt }, func(c *Content) { c.Topic = "theirs" }, func(c *Content) { c.Topic = "mine" },
			func(c *Content) { c.Topic = "mine" }, func(c *Content) { c.Topic = "theirs" }},
		{"둘 다 상태", func(s *Standing) *int64 { return &s.StateAt }, state(StateSuperseded, "m-2"), removed,
			removed, state(StateSuperseded, "m-2")},
		{"되살리기", func(s *Standing) *int64 { return &s.StateAt }, removed, text("내 글"),
			text("내 글"), func(c *Content) { c.State = StateRemoved }},
		{"주기", func(s *Standing) *int64 { return &s.CadenceAt }, func(c *Content) { c.ReviewDays = 180 }, func(c *Content) { c.ReviewDays = 30 },
			func(c *Content) { c.ReviewDays = 30 }, func(c *Content) { c.ReviewDays = 180 }},
	}
	for _, c := range cases {
		for _, side := range []struct {
			name        string
			one, others int64
			want        func(*Content)
		}{
			{"그 때만 이르면 내 것", judgeEarly, judgeLate, c.mineLater},
			{"그 때만 늦으면 남의 것", judgeLate, judgeEarly, c.theirLater},
		} {
			t.Run(c.name+"/"+side.name, func(t *testing.T) {
				now := standing(judged(c.theirs), side.others)
				*c.at(&now) = side.one
				got := Judge(judgeBase(), now, edit(judged(c.mine), judgeMid))
				sameJudged(t, got.Write, judged(side.want))
			})
		}
	}
}

func TestJudge_남이_글을_고치고_더_늦게_핵심에_올렸고_내가_그_사이에_글을_고치면_글은_내_것이고_핵심은_남의_것이다(t *testing.T) {
	pinned := func(c *Content) { c.Pinned = true }
	now := standing(judged(text("남의 글"), pinned), judgeEarly)
	got := Judge(judgeBase(), now, edit(judged(text("내 글")), judgeMid))
	sameJudged(t, got.Write, judged(text("내 글"), pinned))
}

// 부르는 쪽처럼 서버의 지금을 이어 가며 두 도착 차례를 돌린다. TextAt은 글이 바뀌었거나 다시 저장된 때다.
func TestJudge_나중에_다시_저장하거나_고친_글은_이른_치움이_뒤에_와도_치워지지_않는다(t *testing.T) {
	removal := edit(judged(state(StateRemoved, "")), judgeMid)
	resave := edit(judgeBase(), judgeLate)
	resave.Restates = true
	base := standing(judgeBase(), judgeEarly)

	t.Run("치움이 먼저 도착", func(t *testing.T) {
		after := base
		after.Content = Judge(judgeBase(), after, removal).Write
		after.StateAt = removal.At
		sameJudged(t, Judge(judgeBase(), after, resave).Write, judgeBase())
	})
	t.Run("다시 저장이 먼저 도착", func(t *testing.T) {
		after := base
		after.Content = Judge(judgeBase(), after, resave).Write
		after.TextAt = resave.At
		sameJudged(t, Judge(judgeBase(), after, removal).Write, judgeBase())
	})
	t.Run("남이 글을 고쳤다 되돌린 뒤", func(t *testing.T) {
		after := base
		after.TextAt = judgeLate
		sameJudged(t, Judge(judgeBase(), after, removal).Write, judgeBase())
	})
	t.Run("같은 때에 남이 글을 고쳤으면 치우지 않는다", func(t *testing.T) {
		after := standing(judged(text("남의 글")), judgeEarly)
		after.TextAt = removal.At
		sameJudged(t, Judge(judgeBase(), after, removal).Write, judged(text("남의 글")))
	})
	t.Run("같은 때이고 글이 바탕 그대로면 치운다", func(t *testing.T) {
		after := base
		after.TextAt = removal.At
		sameJudged(t, Judge(judgeBase(), after, removal).Write, removal.Content)
	})
}

// rebaseAll은 모든 묶음을 judgeBase와 다르게 바꾼다.
func rebaseAll(c *Content) {
	c.Title, c.Body, c.Kind, c.Scope, c.Project, c.Topic = "S 제목", "S 글", KindRule, "product:s", "/s", "s"
	c.State, c.SupersededBy, c.StaleReason = StateSuperseded, "m-s", "S 까닭"
	c.Pinned, c.ReviewDays, c.Retention, c.ExpiresAt, c.ReviewDue = true, 7, RetentionVolatile, 700, 7000
	c.Tags, c.Aliases, c.Tools = []string{"s"}, []string{"S"}, []string{"Edit"}
}

func TestRebase_바탕이_before와_같으면_after가_된다(t *testing.T) {
	s0, s1 := judgeBase(), judged(rebaseAll)
	for name, c := range map[string]struct{ seen, before, after Content }{
		"빼기":           {s1, s1, s0},
		"다시 넣기":        {s0, s0, s1},
		"까닭만 바뀐 것":     {judged(state(StateRemoved, ""), reason("처음")), judged(state(StateRemoved, ""), reason("처음")), judged(state(StateRemoved, ""), reason("나중"))},
		"별칭의 표기만 바뀐 것": {s0, s0, judged(func(c *Content) { c.Aliases = []string{"Port"} })},
	} {
		t.Run(name, func(t *testing.T) { sameJudged(t, Rebase(c.seen, c.before, c.after), c.after) })
	}
}

func TestRebase_한_번_뺐다가_다시_넣으면_돌아온다(t *testing.T) {
	s0, s1 := judgeBase(), judged(rebaseAll)
	sameJudged(t, Rebase(Rebase(s1, s1, s0), s0, s1), s1)
}

func TestRebase_칸마다_바탕이_before와_같을_때만_옮긴다(t *testing.T) {
	cells := map[string]struct{ changed, other func(*Content) }{ // before에서 바꾼 것과, 그 사이 들어온 다른 값
		"종류":    {func(c *Content) { c.Kind = KindRule }, func(c *Content) { c.Kind = KindDecision }},
		"범위":    {func(c *Content) { c.Scope = "product:a" }, func(c *Content) { c.Scope = "product:b" }},
		"폴더":    {func(c *Content) { c.Project = "/a" }, func(c *Content) { c.Project = "/b" }},
		"주제":    {func(c *Content) { c.Topic = "a" }, func(c *Content) { c.Topic = "b" }},
		"상태":    {func(c *Content) { c.State = StateRemoved }, func(c *Content) { c.State = StateSuperseded }},
		"대체한 것": {func(c *Content) { c.SupersededBy = "m-1" }, func(c *Content) { c.SupersededBy = "m-2" }},
		"치운 까닭": {reason("내 까닭"), reason("남의 까닭")},
		"제목":    {func(c *Content) { c.Title = "내 제목" }, func(c *Content) { c.Title = "남의 제목" }},
		"본문":    {text("내 글"), text("남의 글")},
		"보존":    {func(c *Content) { c.Retention = RetentionVolatile }, func(c *Content) { c.Retention = "x" }},
		"주기":    {func(c *Content) { c.ReviewDays = 7 }, func(c *Content) { c.ReviewDays = 8 }},
		"만료":    {func(c *Content) { c.ExpiresAt = 700 }, func(c *Content) { c.ExpiresAt = 900 }},
		"재검토일":  {due(700), due(900)},
	}
	for name, c := range cells {
		t.Run(name, func(t *testing.T) {
			changed, other := judged(c.changed), judged(c.other)
			sameJudged(t, Rebase(changed, changed, judgeBase()), judgeBase())
			sameJudged(t, Rebase(other, changed, judgeBase()), other)
			sameJudged(t, Rebase(other, judgeBase(), judgeBase()), other)
			// 다른 칸이 함께 바뀌었어도 이 칸만 따로 옮긴다.
			for otherName, o := range cells {
				if otherName != name {
					both := judged(c.changed, o.changed)
					sameJudged(t, Rebase(judged(c.changed, o.other), both, judgeBase()), judged(o.other))
				}
			}
		})
	}
	t.Run("핵심", func(t *testing.T) {
		pinned := judged(func(c *Content) { c.Pinned = true })
		sameJudged(t, Rebase(pinned, pinned, judgeBase()), judgeBase())
		sameJudged(t, Rebase(judgeBase(), pinned, judgeBase()), judgeBase())
		sameJudged(t, Rebase(pinned, judgeBase(), judgeBase()), pinned)
	})
}

func TestRebase_모음은_더한_것과_뺀_것을_바탕에_적용한다(t *testing.T) {
	sets := func(v ...string) func(*Content) {
		return func(c *Content) { c.Tags, c.Aliases, c.Tools = v, v, v }
	}
	got := Rebase(judged(sets("a", "mine", "other")), judged(sets("a", "mine")), judged(sets("b")))
	sameJudged(t, got, judged(sets("other", "b")))
}

func TestRebase_인자를_바꾸지_않고_배열을_나눠_쓰지_않는다(t *testing.T) {
	for name, seen := range map[string]Content{"바탕이 before": judged(tags("x")), "바탕이 다름": judged(tags("x", "y"))} {
		t.Run(name, func(t *testing.T) {
			before, after := judged(tags("x")), judged(tags("z"))
			held := slices.Clone(seen.Tags)
			got := Rebase(seen, before, after)
			for _, list := range [][]string{got.Tags, got.Aliases, got.Tools} {
				list[0] = "changed"
			}
			if !slices.Equal(seen.Tags, held) || before.Tags[0] != "x" || after.Tags[0] != "z" || seen.Aliases[0] != "port" || after.Tools[0] != "Bash" {
				t.Errorf("arguments changed: %v %v %v", seen, before, after)
			}
		})
	}
}
