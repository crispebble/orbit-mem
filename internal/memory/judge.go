package memory

import "slices"

// 서로 모르는 채 같은 기억을 고친 두 쪽에서 무엇을 남길지 정한다. 서버와 컴퓨터가 같은 답을 내야 하므로
// DB도 지금 시각도 읽지 않고 받은 값만 본다.

// Content is the values of a memory that two writers can change. Judge and Carry treat them as bundles that change
// together: the text (Title, Body), the place (Kind, Scope, Project, Topic), the state (State, SupersededBy), the
// pin (Pinned), the review cadence (ReviewDays, Retention), the review date (ReviewDue) and the three sets (Tags,
// Aliases, Tools).
type Content struct {
	Kind, Scope, Project, Topic, State, SupersededBy, Title, Body, Retention string
	Tags, Aliases, Tools                                                     []string
	Pinned                                                                   bool
	ReviewDays                                                               int
	// ReviewDue is Memory.ReviewAt, the review date (Unix ms, 0 when there is none). Standing.ReviewAt is another
	// thing: when the review bundle took its value.
	ReviewDue int64
}

// Standing is the memory as the server holds it now, with the time (Unix ms) each bundle took the value it has.
// The sets have no time: both sides' changes to them are kept.
type Standing struct {
	Content
	TextAt, PlaceAt, StateAt, PinAt, ReviewAt int64
	// Version is the version of the memory now, which Verdict.LostTheirs names.
	Version int
	// Expired says the memory was put away by its days running out, not by a writer. Such a memory is not
	// brought back by an edit. It is read only when State is removed.
	Expired bool
}

// Verdict is what Judge decided about one write.
type Verdict struct {
	// Write is what the memory is to hold. Its slices are not shared with the arguments.
	Write Content
	// KeepMine says the writer changed the title or the body and Write does not say it: that text goes to the
	// history.
	KeepMine bool
	// LostTheirs is the version whose text the server's side changed and the current value does not say: Write
	// holds another text, or the writer replaced this memory with a new one. 0 when there is none.
	LostTheirs int
	// Drop says the write confirmed a text that is not the memory's text any more, and changed no text itself: the
	// confirmation is left out.
	Drop bool
	// Revives says the server's memory was superseded or removed and Write makes it current again.
	Revives bool
}

// Basis is a memory as a writer saw it, and At, when it was last changed (Unix ms, as the server gave it).
type Basis struct {
	Content
	At int64
}

// Judge decides what a memory holds after a write made on base reaches a server that holds now. mine is base with
// the write applied, madeAt (Unix ms, on the server's clock) is when it was written, and mayOverwrite is what the
// write rules say of its source: false makes a text that differs from the server's lose whatever its time.
//
// A bundle one side alone changed takes that side's value. A bundle both changed takes the later one, the server's
// at the same time; the sets take both sides' additions and removals. A memory replaced by a new one stays
// replaced. A memory the server removed comes back only by a later edit of the title or the body (not one removed
// by its days running out) or by the writer's own later change of its state.
//
// Judge sees one memory. A memory that is forgotten or missing, and two memories that meet (the same topic or
// title), are the caller's to settle. The arguments are not changed.
func Judge(base Content, now Standing, mine Content, madeAt int64, mayOverwrite bool) Verdict {
	mineText, theirsText := !SameText(mine, base), !SameText(now.Content, base)
	mineMoved, theirsMoved := stateBundle(mine) != stateBundle(base), stateBundle(now.Content) != stateBundle(base)

	state := stateBundle(now.Content)
	switch {
	case mineMoved && theirsMoved:
		if madeAt > now.StateAt {
			state = stateBundle(mine)
		}
	case mineMoved:
		// 내가 치운 뒤에(또는 같은 때에) 남이 글을 고쳤으면 치움이 밀린다. 대체는 때를 따지지 않는다.
		if !(mine.State == StateRemoved && theirsText && madeAt <= now.TextAt) {
			state = stateBundle(mine)
		}
	case theirsMoved:
		// 새 기억이 대체한 것(superseded)은 옛 글을 나중에 고쳐도 되살리지 않는다. 옛 글의 오타 고침이 새로 정한
		// 값을 밀어내면 안 된다.
		if now.State == StateRemoved && !now.Expired && mineText && mayOverwrite && madeAt > now.StateAt {
			state = stateValues{state: StateCurrent}
		}
	}

	out := mine
	out.State, out.SupersededBy = state.state, state.by

	// 남이 치우거나 대체했고 그대로 두면, 내 글은 그 기억에 쓰지 않고 이력으로 간다.
	putAway := theirsMoved && state == stateBundle(now.Content) && now.State != StateCurrent
	takeMine := false
	switch {
	case putAway || !mayOverwrite:
	case !mineText:
		// 뜻은 같고 띄어쓰기만 고친 것은, 남이 글에 손대지 않았을 때만 적용한다.
		takeMine = now.Title == base.Title && now.Body == base.Body
	case !theirsText:
		takeMine = true
	case !SameText(mine, now.Content):
		takeMine = madeAt > now.TextAt
	}
	if !takeMine {
		out.Title, out.Body = now.Title, now.Body
	}

	place := threeWay(placeBundle(base), placeBundle(now.Content), placeBundle(mine), madeAt > now.PlaceAt)
	out.Kind, out.Scope, out.Project, out.Topic = place.kind, place.scope, place.project, place.topic
	out.Pinned = threeWay(base.Pinned, now.Pinned, mine.Pinned, madeAt > now.PinAt)
	cadence := threeWay(cadenceBundle(base), cadenceBundle(now.Content), cadenceBundle(mine), madeAt > now.ReviewAt)
	out.ReviewDays, out.Retention = cadence.days, cadence.retention

	// 확인은 확인한 글이 남는 글일 때만 센다. 둘 다 확인했으면 재검토일은 뒤로 가지 않는다.
	drop := false
	out.ReviewDue = now.ReviewDue
	switch {
	case mine.ReviewDue == base.ReviewDue:
	case !SameText(out, mine):
		drop = !mineText
	case now.ReviewDue == base.ReviewDue:
		out.ReviewDue = mine.ReviewDue
	default:
		out.ReviewDue = max(now.ReviewDue, mine.ReviewDue)
	}

	out.Tags = onto(now.Tags, base.Tags, mine.Tags, maxTags, exactKey)
	out.Aliases = onto(now.Aliases, base.Aliases, mine.Aliases, MaxAliases, Normalize)
	out.Tools = onto(now.Tools, base.Tools, mine.Tools, maxTools, exactKey)

	v := Verdict{Write: out, KeepMine: mineText && !SameText(out, mine), Drop: drop, Revives: now.State != StateCurrent && out.State == StateCurrent}
	replaced := mine.State == StateSuperseded && base.State != StateSuperseded
	if theirsText && (replaced || !SameText(out, now.Content)) {
		v.LostTheirs = now.Version
	}
	return v
}

// ContentOf is the values of m that Judge compares. Its slices are copies.
func ContentOf(m Memory) Content {
	return Content{
		Kind: m.Kind, Scope: m.Scope, Project: m.Project, Topic: m.Topic, State: m.State, SupersededBy: m.SupersededBy,
		Title: m.Title, Body: m.Body, Retention: m.Retention,
		Tags: slices.Clone(m.Tags), Aliases: slices.Clone(m.Aliases), Tools: slices.Clone(m.Tools),
		Pinned: m.Pinned, ReviewDays: m.ReviewDays, ReviewDue: m.ReviewAt,
	}
}

// SameText says whether a and b have the same title and body by BodyKey: texts that differ only in spacing, line
// ends or Unicode composition are the same.
func SameText(a, b Content) bool {
	return BodyKey(a.Title) == BodyKey(b.Title) && BodyKey(a.Body) == BodyKey(b.Body)
}

// Carry puts on seen what changed from before to after, and nothing else: it moves the result of a write run on a
// newer copy of a memory (before to after) onto what the writer saw when writing (seen). A changed bundle takes
// after's value; a set takes the additions and removals. The arguments are not changed and the result shares no
// slice with them.
func Carry(seen, before, after Content) Content {
	out := seen
	if before.Title != after.Title || before.Body != after.Body {
		out.Title, out.Body = after.Title, after.Body
	}
	if placeBundle(before) != placeBundle(after) {
		out.Kind, out.Scope, out.Project, out.Topic = after.Kind, after.Scope, after.Project, after.Topic
	}
	if stateBundle(before) != stateBundle(after) {
		out.State, out.SupersededBy = after.State, after.SupersededBy
	}
	if before.Pinned != after.Pinned {
		out.Pinned = after.Pinned
	}
	if cadenceBundle(before) != cadenceBundle(after) {
		out.ReviewDays, out.Retention = after.ReviewDays, after.Retention
	}
	if before.ReviewDue != after.ReviewDue {
		out.ReviewDue = after.ReviewDue
	}
	out.Tags = onto(seen.Tags, before.Tags, after.Tags, maxTags, exactKey)
	out.Aliases = onto(seen.Aliases, before.Aliases, after.Aliases, MaxAliases, Normalize)
	out.Tools = onto(seen.Tools, before.Tools, after.Tools, maxTools, exactKey)
	return out
}

type stateValues struct{ state, by string }

func stateBundle(c Content) stateValues { return stateValues{c.State, c.SupersededBy} }

type placeValues struct{ kind, scope, project, topic string }

func placeBundle(c Content) placeValues { return placeValues{c.Kind, c.Scope, c.Project, c.Topic} }

type cadenceValues struct {
	days      int
	retention string
}

func cadenceBundle(c Content) cadenceValues { return cadenceValues{c.ReviewDays, c.Retention} }

// threeWay is the value of a bundle: the side that alone changed it from base, else mine when it is the later
// one and theirs when it is not.
func threeWay[T comparable](base, theirs, mine T, mineLater bool) T {
	if mine != base && (theirs == base || mineLater) {
		return mine
	}
	return theirs
}

func exactKey(s string) string { return s }

// onto is dst with what before lost taken out and what after gained added at the end, two entries being one when
// key makes them equal. Past limit the entries of dst stay and the added ones are left out.
func onto(dst, before, after []string, limit int, key func(string) string) []string {
	// 받는 쪽이 바탕 그대로면 바꾼 쪽의 순서와 표기까지 그대로 둔다.
	if slices.Equal(dst, before) {
		return slices.Clone(after)
	}
	keys := func(list []string) map[string]bool {
		set := make(map[string]bool, len(list))
		for _, v := range list {
			set[key(v)] = true
		}
		return set
	}
	had, has := keys(before), keys(after)
	var out []string
	for _, v := range dst {
		if k := key(v); has[k] || !had[k] {
			out = append(out, v)
		}
	}
	held := keys(out)
	for _, v := range after {
		if k := key(v); !had[k] && !held[k] && len(out) < limit {
			held[k] = true
			out = append(out, v)
		}
	}
	return out
}
