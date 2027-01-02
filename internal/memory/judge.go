package memory

import "slices"

// 서로 모르는 채 같은 기억을 고친 두 쪽에서 무엇을 남길지 정한다. 서버와 컴퓨터가 같은 답을 내야 하므로
// DB도 지금 시각도 읽지 않고 받은 값만 본다.

// Content is the values of a memory that two writers can change. Judge and Carry treat them as bundles that change
// together: the text (Title, Body), the place (Kind, Scope, Project, Topic), the state (State, SupersededBy, with
// StaleReason following it), the pin (Pinned), the review cadence (ReviewDays, Retention, ExpiresAt), the review
// date (ReviewDue) and the three sets (Tags, Aliases, Tools).
//
// The JSON names are those of Memory. The list of writes waiting to be sent and the server requests carry this form.
type Content struct {
	Kind         string   `json:"kind,omitempty"`
	Scope        string   `json:"scope,omitempty"`
	Project      string   `json:"project,omitempty"`
	Topic        string   `json:"topic,omitempty"`
	State        string   `json:"state,omitempty"`
	SupersededBy string   `json:"supersededBy,omitempty"`
	Title        string   `json:"title,omitempty"`
	Body         string   `json:"body,omitempty"`
	Retention    string   `json:"retention,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
	Tools        []string `json:"tools,omitempty"`
	Pinned       bool     `json:"pinned,omitempty"`
	ReviewDays   int      `json:"reviewDays,omitempty"`
	// ReviewDue is Memory.ReviewAt, the review date (Unix ms, 0 when there is none). Standing.ReviewAt is another
	// thing: when the review bundle took its value.
	ReviewDue   int64  `json:"reviewDue,omitempty"`
	ExpiresAt   int64  `json:"expiresAt,omitempty"`
	StaleReason string `json:"staleReason,omitempty"`
}

// Standing is the memory as the server holds it now, with the times (Unix ms) the caller works out from its history.
// The pin and the sets have no time: two sides that both changed a pin changed it to the same value, and both sides'
// changes to a set are kept.
type Standing struct {
	Content
	// TextAt is when the title and body took the value they have, or when the memory was last saved again with the
	// same text, whichever is later.
	TextAt int64
	// ChosenAt is when a writer last set the title and body to what they are, by making, editing or restoring the memory: TextAt
	// without the saves that only said the same text again and without what the undo of another change brought back.
	ChosenAt int64
	// SaidAt is ChosenAt, or when the memory was last saved again with the text, whichever is later.
	SaidAt int64
	// Undone says that an undo brought the text back and nobody has said it since. An undo of a text says nothing of the state.
	Undone bool
	// PlaceAt and StateAt are when the place and the state took the value they have.
	PlaceAt, StateAt int64
	// CadenceAt is when the review period, the retention or the expiry last changed. It is not when the review date
	// was moved.
	CadenceAt int64
	// Version is the version of the memory now, which Verdict.LostTheirs names.
	Version int
	// Expired says the memory was put away by its days running out, not by a writer. Such a memory is not
	// brought back by an edit. It is read only when State is removed.
	Expired bool
}

// Verdict is what Judge decided about one write.
type Verdict struct {
	// Write is what the memory is to hold. Its slices are not shared with the arguments. Its review date is that of the side whose
	// confirmation counts, as that side worked it out: who writes it down counts it again on one clock and with the period that
	// stays (Late.confirmed).
	Write Content
	// KeepMine says the writer changed the title or the body and Write does not say it: that text goes to the
	// history.
	KeepMine bool
	// LostTheirs is the version whose text the server's side changed and the current value does not say: Write
	// holds another text, or the writer replaced this memory with a new one. 0 when there is none.
	LostTheirs int
	// Drop says the write confirmed a text that is not the memory's text any more, and changed no text itself. Only
	// the confirmation is left out: the rest of the write is in Write.
	Drop bool
	// Revives says the server's memory was superseded or removed and Write makes it current again.
	Revives bool
}

// Basis is a memory as a writer saw it, At, when it was last changed (Unix ms, as the server gave it), and Trust, the trust it
// had there: empty is not known, from a writer that does not say it.
type Basis struct {
	Content
	At    int64  `json:"at,omitempty"`
	Trust string `json:"trust,omitempty"`
}

// Edit is one side's write: Content is the memory the writer saw with the write applied.
type Edit struct {
	Content
	// At is when it was written (Unix ms, on the server's clock).
	At int64
	// Restates says the write saved the memory again or restored an earlier version of it. It can bring back a
	// removed memory even when the text is the one the writer saw, and it is not an edit of the text: a text the
	// server's side changed stays.
	Restates bool
	// MayOverwrite is what the write rules say of the write's source. False changes none of the server's values,
	// whatever the time of the write.
	MayOverwrite bool
}

// Judge decides what a memory holds after mine, a write made on base, reaches a server that holds now.
//
// A write that may not overwrite leaves every value as the server holds it; Verdict.KeepMine says whether it had a
// text of its own to keep.
//
// A bundle one side alone changed takes that side's value. A bundle both changed takes the later one, the server's
// at the same time; the sets take both sides' additions and removals. A text the server's side chose after mine was
// made counts as changed though it is that of base (Standing.ChosenAt). A removal gives way to a text the server's
// side changed at the same time or later, and to a later save of the same text, but not to one an undo brought back. A memory replaced by a new one stays
// replaced. A memory the server removed comes back by a later edit of the title or the body, a later save or
// restore (Edit.Restates) or the writer's own later change of its state; one removed by its days running out comes
// back only by the last of these.
//
// Judge sees one memory. A memory that is forgotten or missing, and two memories that meet (the same topic or
// title), are the caller's to settle. The arguments are not changed.
func Judge(base Content, now Standing, edit Edit) Verdict {
	mine := edit.Content
	// 바탕과 같은 글이어도 내가 쓴 뒤에 남이 그것을 고른 것이면 남이 바꾼 글이다.
	mineText, theirsText := !SameText(mine, base), !SameText(now.Content, base) || now.ChosenAt > edit.At
	// 믿을 수 없는 출처의 고침은 저장소가 통째로 거절한다(updateTx). 여기서도 어느 값도 바꾸지 않는다.
	if !edit.MayOverwrite {
		return Verdict{Write: cloneSets(now.Content), KeepMine: mineText && !SameText(now.Content, mine)}
	}
	mineMoved, theirsMoved := stateBundle(mine) != stateBundle(base), stateBundle(now.Content) != stateBundle(base)

	// stateFrom은 상태를 정한 쪽이다. 치운 까닭은 그쪽의 것을 따라간다.
	stateFrom, revived := now.Content, false
	switch {
	case mineMoved && theirsMoved:
		if edit.At > now.StateAt {
			stateFrom = mine
		}
	case mineMoved:
		// 내가 치운 뒤에 남이 글을 고쳤거나 같은 글로 다시 저장했으면 치움이 밀린다. 대체는 때를 따지지 않는다.
		// 같은 때는 남이 글을 고친 것만 치움을 이긴다. 글이 바탕 그대로면 쓴 때가 바탕의 고친 때와 같을 뿐
		// 아무도 쓰지 않은 것이다.
		// 되돌리기가 도로 세운 글은 누가 고친 것이 아니다.
		overruled := !now.Undone && (edit.At < now.TextAt || theirsText && edit.At == now.TextAt)
		if !(mine.State == StateRemoved && base.State == StateCurrent && overruled) {
			stateFrom = mine
		}
	case theirsMoved:
		// 새 기억이 대체한 것(superseded)은 옛 글을 나중에 고쳐도 되살리지 않는다. 옛 글의 오타 고침이 새로 정한
		// 값을 밀어내면 안 된다. 현재값으로 보고 쓴 것만 되살린다.
		revived = now.State == StateRemoved && !now.Expired && mine.State == StateCurrent && (mineText || edit.Restates) &&
			edit.At > now.StateAt
	}
	state := stateBundle(stateFrom)
	if revived {
		state = stateValues{state: StateCurrent}
	}

	out := mine
	out.State, out.SupersededBy, out.StaleReason = state.state, state.by, stateFrom.StaleReason
	if out.State == StateCurrent {
		out.StaleReason = ""
	}

	// 남이 치우거나 대체했고 그대로 두면, 내 글은 그 기억에 쓰지 않고 이력으로 간다.
	putAway := theirsMoved && state == stateBundle(now.Content) && now.State != StateCurrent
	takeMine := false
	switch {
	case putAway:
	case !mineText:
		// 뜻은 같고 띄어쓰기만 고친 것은, 남이 글에 손대지 않았을 때만 적용한다.
		takeMine = now.Title == base.Title && now.Body == base.Body
	case !theirsText:
		takeMine = true
	case !SameText(mine, now.Content):
		takeMine = edit.At > now.TextAt
	}
	if !takeMine {
		out.Title, out.Body = now.Title, now.Body
	}

	place := threeWay(placeBundle(base), placeBundle(now.Content), placeBundle(mine), edit.At > now.PlaceAt)
	out.Kind, out.Scope, out.Project, out.Topic = place.kind, place.scope, place.project, place.topic
	// 참거짓은 둘 다 바꿨으면 같은 값이라 때를 견줄 것이 없다.
	out.Pinned = now.Pinned
	if mine.Pinned != base.Pinned {
		out.Pinned = mine.Pinned
	}
	cadence := threeWay(cadenceBundle(base), cadenceBundle(now.Content), cadenceBundle(mine), edit.At > now.CadenceAt)
	out.ReviewDays, out.Retention, out.ExpiresAt = cadence.days, cadence.retention, cadence.expiresAt

	// 확인은 확인한 글이 남는 글일 때만 센다. 둘 다 그 글을 확인했으면 재검토일은 뒤로 가지 않는다.
	drop := false
	out.ReviewDue = now.ReviewDue
	switch {
	case mine.ReviewDue == base.ReviewDue:
	case !SameText(out, mine):
		drop = !mineText
	case now.ReviewDue == base.ReviewDue, !SameText(out, now.Content):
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
		Pinned: m.Pinned, ReviewDays: m.ReviewDays, ReviewDue: m.ReviewAt, ExpiresAt: m.ExpiresAt, StaleReason: m.StaleReason,
	}
}

// SameText says whether a and b have the same title and body by BodyKey: texts that differ only in spacing, line
// ends or Unicode composition are the same.
func SameText(a, b Content) bool {
	return BodyKey(a.Title) == BodyKey(b.Title) && BodyKey(a.Body) == BodyKey(b.Body)
}

// Carry puts on seen the bundles that changed from before to after: it moves the result of a write run on a newer
// copy of a memory (before to after) onto what the writer saw when writing (seen). A changed bundle moves whole, so
// the other values of that bundle come from after too, even those the write did not change; a set takes only the
// additions and removals. The arguments are not changed and the result shares no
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
		out.State, out.SupersededBy, out.StaleReason = after.State, after.SupersededBy, after.StaleReason
	}
	if before.Pinned != after.Pinned {
		out.Pinned = after.Pinned
	}
	if cadenceBundle(before) != cadenceBundle(after) {
		out.ReviewDays, out.Retention, out.ExpiresAt = after.ReviewDays, after.Retention, after.ExpiresAt
	}
	if before.ReviewDue != after.ReviewDue {
		out.ReviewDue = after.ReviewDue
	}
	out.Tags = onto(seen.Tags, before.Tags, after.Tags, maxTags, exactKey)
	out.Aliases = onto(seen.Aliases, before.Aliases, after.Aliases, MaxAliases, Normalize)
	out.Tools = onto(seen.Tools, before.Tools, after.Tools, maxTools, exactKey)
	return out
}

// takeBack is value with what a change did to the memory, from was to left, taken out. A bundle that value still has as the
// change left it goes back to what it was; one that has another value by now stays. A set loses what the change added and gets
// back what it took out. The review date is not one of them: it moves with a confirmation, not with the content. The arguments
// are not changed and the result shares no slice with them.
func takeBack(value, left, was Content) Content {
	if (left.Title != was.Title || left.Body != was.Body) && SameText(value, left) {
		value.Title, value.Body = was.Title, was.Body
	}
	if stateBundle(left) != stateBundle(was) && stateBundle(value) == stateBundle(left) {
		value.State, value.SupersededBy, value.StaleReason = was.State, was.SupersededBy, was.StaleReason
	}
	if placeBundle(left) != placeBundle(was) && placeBundle(value) == placeBundle(left) {
		value.Kind, value.Scope, value.Project, value.Topic = was.Kind, was.Scope, was.Project, was.Topic
	}
	if cadenceBundle(left) != cadenceBundle(was) && cadenceBundle(value) == cadenceBundle(left) {
		value.ReviewDays, value.Retention, value.ExpiresAt = was.ReviewDays, was.Retention, was.ExpiresAt
	}
	if left.Pinned != was.Pinned {
		value.Pinned = was.Pinned
	}
	value.Tags = onto(value.Tags, left.Tags, was.Tags, maxTags, exactKey)
	value.Aliases = onto(value.Aliases, left.Aliases, was.Aliases, MaxAliases, Normalize)
	value.Tools = onto(value.Tools, left.Tools, was.Tools, maxTools, exactKey)
	return value
}

func cloneSets(c Content) Content {
	c.Tags, c.Aliases, c.Tools = slices.Clone(c.Tags), slices.Clone(c.Aliases), slices.Clone(c.Tools)
	return c
}

type stateValues struct{ state, by string }

func stateBundle(c Content) stateValues { return stateValues{c.State, c.SupersededBy} }

func stateWithReason(c Content) reasonedState { return reasonedState{stateBundle(c), c.StaleReason} }

type reasonedState struct {
	stateValues
	reason string
}

type placeValues struct{ kind, scope, project, topic string }

func placeBundle(c Content) placeValues { return placeValues{c.Kind, c.Scope, c.Project, c.Topic} }

type cadenceValues struct {
	days      int
	retention string
	expiresAt int64
}

func cadenceBundle(c Content) cadenceValues {
	return cadenceValues{c.ReviewDays, c.Retention, c.ExpiresAt}
}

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
