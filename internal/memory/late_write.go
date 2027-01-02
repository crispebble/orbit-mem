package memory

import (
	"cmp"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// 갈라진 쓰기: 늦은 쓰기(late.go)가 바탕으로 삼은 기억을 그새 남이 바꿨을 때 적는 한 곳이다. 요청을 다시 돌리지 않고, 쓴 쪽이 본
// 것(Late.Seen)과 남긴 것(Late.Mine)을 지금과 견줘(Judge) 남길 값을 정한다. 늘 참이어야 하는 것은 셋이다.
//
//   - 현재값이 되지 못한 글은 버전 이력에 있고, 열린 표시(split_flag.go)나 알림(Late.Notes)이 그것을 가리킨다.
//   - 쓴 쪽이 본 적 없는 글을 표시나 알림 없이 덮지 않는다.
//   - 두 쓰기 가운데 어느 것이 먼저 와도 현재값이 같다. 그래서 자리와 글은 기억의 고친 때 하나가 아니라 묶음마다의
//     때(bundleTimesTx)로 견준다. 같은 때면 먼저 와 있던 것을 둔다.
//
// 모두 그 쓰기의 트랜잭션 하나에서 적고, 기억을 바꾼 것은 원장 한 줄에 든다. 표시는 쓰기가 여닫지 않는다. 무슨 글을 말했고 무엇을 밀었는지를
// 모아 넘기면(splitFacts) 원장 줄을 적을 때 한 곳에서 정한다(split_settle.go).

// The actions of the versions only a diverged write makes.
const (
	actionSplitLost = "split_lost" // 밀린 글이거나, 지금 글이 아닌 글의 근거로 온 출처와 그 글. 이 버전으로 현재값이 된 적이 없다
	actionSameText  = "same_text"  // 글이 같은 기억이 먼저 있어 그것에 대체됨: 이 id를 고치는 뒤의 쓰기는 남은 기억에 적용한다
	actionRestated  = "restated"   // 지금 글과 같은 글로 고침: 글이 그때 다시 말해졌다
	actionUndo      = "revert"     // 되돌리기가 적은 것: 글이 바뀌었어도 누가 그 글을 고른 것은 아니다
	actionRestore   = "restore"    // 앞 버전으로 되살림(갈라지지 않은 것도 이 이름이다): 그 글을 그때 고른 것이다
)

// NoteSplits is the notes key of a ledger line that left marks of split texts: their ids. The texts are only in the history.
const NoteSplits = "splits"

// sameTextReason is the stale reason of a new memory that says what one already there says.
const sameTextReason = "같은 글의 기억이 먼저 있음: "

// The kinds of a LateNote.
const (
	noteForgotten   = "forgotten"    // 완전히 지운 기억이라 그 부분을 뺐다
	noteCoreFull    = "core_full"    // 핵심에 올리지 않았다: 가득 찼거나, 그새 핵심에 오를 수 없는 기억이 됐다
	noteKeptRemoved = "kept_removed" // 치워진 채로 두어 글이 이력에만 있다
	noteKeptSaid    = "kept_said"    // 되돌리기가 거두려던 기억을 남겼다: 남이 그 글에 근거를 붙였다
)

// lateWrite is what a call asked for, for writeJudgedTx.
type lateWrite struct {
	main           string // 고칠 기억. 저장이면 빈 값이다
	save           *SaveInput
	links          []LinkTo
	unlinks        []UnlinkOf
	change         Change
	who            Who
	action, reason string   // main에 적을 버전의 것
	srcs           []Source // 함께 온 출처. 등급은 정해졌고, 함께 준 사용자의 말도 든다
	looked         bool     // 확인만 하는 쓰기
	restores       bool     // 앞 버전으로 되살리기
	// only는 결과 mine에서 이 요청이 바꿀 수 있는 칸만 seen에 얹은 것이다. 나머지는 앞선 쓰기의 것이라 이 쓰기로 검사하지도 적지도 않는다.
	only func(seen, mine Content) Content
	// mayOver는 이 쓰기의 출처로 지금의 기억을 덮어도 되는지, confirms는 before를 after로 고친 것이 확인인지다. nil이면 그렇다.
	mayOver  func(now Memory) bool
	confirms func(before, after Memory) bool
}

// judgedWrite is what writeJudgedTx did.
type judgedWrite struct {
	change     string // 원장 줄
	memory     string // 쓰기가 닿은 기억. 적을 것이 남지 않았으면 빈 값이다
	aside      bool   // 이 쓰기가 말한 글이 지금 글이 아니다: 함께 온 말로 어긋남을 풀지 않는다
	changed    bool   // 이 쓰기가 본문을 바꿨다
	superseded []string
	removed    bool // 이 쓰기가 기억을 치웠다
	unpinned   string
	rep        SaveReport // 지목한 대체에서 남긴 것과 지어 붙인 주제
}

// keptText is a text of the write that is not the current value: version of holder, beside the memory where, or the one that
// stands in holder's place.
type keptText struct {
	holder, where string
	text          Content
	note          splitNote
}

// lostBase is what the writer knew of a memory's text: the common text, and whether the text here is another than it saw.
type lostBase struct {
	note   splitNote
	unseen bool
}

// judging is one run of writeJudgedTx.
type judging struct {
	s       *Store
	tx      *sql.Tx
	l       *Late
	w       lateWrite
	cs      *changeSet
	now     int64
	about   string // 지금 적는 기억. 쓴 쪽에서 이것에 대체된 기억은 알고 대체한 것이다(replaced)
	out     judgedWrite
	kept    []keptText
	knowing []string      // 이 쓰기가 알고 대체한 기억
	weighed []string      // 물러나 있었으나 현재값으로 보고 견준 기억
	said    []saidText    // 이 쓰기가 말한 글
	undone  []LedgerEntry // 되돌리기가 되돌리는 줄. 새것부터다
	nothing bool
}

// writeJudgedTx writes the late write of tx whose memories are not as its writer saw them: it reads each, has Judge decide what
// it is to hold, writes that with one ledger line, and marks every text that lost. It takes what the call left on its writer's
// side (Late.Mine) for the result and never runs the call again.
func (s *Store) writeJudgedTx(tx *sql.Tx, w lateWrite) (judgedWrite, error) {
	j := &judging{s: s, tx: tx, l: s.late(tx), w: w, now: s.nowMs()}
	if err := j.checkMine(); err != nil {
		return judgedWrite{}, err
	}
	j.cs = beginChange(tx)
	defer j.cs.close(tx)
	if err := j.writeTx(); err != nil {
		return judgedWrite{}, err
	}
	if err := j.finishTx(j.w.change); err != nil {
		return judgedWrite{}, err
	}
	return j.out, j.reportTx()
}

// finishTx finds the texts that lost in the change collected so far and writes its ledger line, with the marks of them.
func (j *judging) finishTx(c Change) error {
	run := j.l.run
	if j.cs.empty() && !(j.nothing && j.out.memory == "") { // 기억이 완전히 지워졌으면 버린 쓰기다
		if err := j.s.passesTx(j.tx, j.w.who.Connection, j.undone != nil); err != nil {
			return err
		}
	}
	if err := j.factsTx(); err != nil {
		return err
	}
	run.dropped = j.nothing && j.cs.empty()
	var err error
	if j.out.change, err = j.s.finishChangeTx(j.tx, j.cs, c, j.w.who); err != nil {
		return err
	}
	for _, d := range j.cs.dropped {
		if d.Reason == PinReasonCoreFull {
			run.note(noteCoreFull, d.Heir)
		}
		if j.out.unpinned == "" {
			j.out.unpinned = d.Memory
		}
	}
	return nil
}

func (j *judging) writeTx() error {
	w := &j.w
	if err := j.resaidTx(); err != nil {
		return err
	}
	if w.save == nil {
		if err := j.editTx(w.main); err != nil || j.out.memory == "" {
			return err
		}
		if err := j.replaceTx(j.out.memory); err != nil {
			return err
		}
		links, err := j.linksTx(w.links)
		if err != nil {
			return err
		}
		var unlinks []UnlinkOf
		for _, u := range w.unlinks {
			if u.ID, err = j.reachTx(u.ID); err != nil {
				return err
			} else if u.ID != "" {
				unlinks = append(unlinks, u)
			}
		}
		return relinkTx(j.tx, j.out.memory, links, unlinks, j.now)
	}
	in := *w.save
	var err error
	if in.Replaces, err = j.reachTx(in.Replaces); err != nil {
		return err
	}
	in.Supersedes = nil
	for _, id := range w.save.Supersedes {
		if id, err = j.reachTx(id); err != nil {
			return err
		} else if id != "" {
			in.Supersedes = append(in.Supersedes, id)
		}
	}
	if in.Links, err = j.linksTx(in.Links); err != nil {
		return err
	}
	for _, id := range in.ConflictsWith { // 어긋남 표시는 딸린 일이 단다. 여기서는 지워진 것만 알린다
		if _, err := j.reachTx(id); err != nil {
			return err
		}
	}
	if w.main != "" {
		if err := j.editTx(w.main); err != nil || j.out.memory == "" {
			return err
		}
		if err := j.supersedeTx(j.out.memory, in); err != nil {
			return err
		}
	} else if err := j.saveNewTx(in); err != nil {
		return err
	}
	if err := j.replaceTx(j.out.memory); err != nil {
		return err
	}
	return relinkTx(j.tx, j.out.memory, in.Links, nil, j.now)
}

// checkMine finds the memory the write is about and refuses a result that has a memory the write cannot have touched: neither
// named by the call, nor made by it, nor replaced by the one it wrote.
func (j *judging) checkMine() error {
	l, w := j.l, &j.w
	about, named := w.main, []string{}
	if in := w.save; in != nil {
		if _, isNew := l.Mine[l.Memory]; !isNew {
			w.main = j.mergedInto()
		}
		if about = w.main; about == "" {
			about = l.Memory
		}
		named = append(slices.Concat(in.Supersedes, in.ConflictsWith), in.Replaces)
		for _, x := range in.Links {
			named = append(named, x.ID)
		}
	}
	for _, x := range w.links {
		named = append(named, x.ID)
	}
	for _, x := range w.unlinks {
		named = append(named, x.ID)
	}
	j.about = about
	if _, ok := l.Mine[about]; !ok || about == "" {
		return fmt.Errorf("%w: the result of the write is missing", ErrInvalid)
	}
	for id, c := range l.Mine {
		seen, ok := l.Seen[id]
		replaced := ok && c.State == StateSuperseded && c.SupersededBy == about
		if id != about && !slices.Contains(named, id) && !replaced && !(ok && sameWritten(seen.Content, c)) {
			return fmt.Errorf("%w: %s is no memory of this write", ErrInvalid, id)
		}
	}
	return nil
}

// mergedInto is the memory a save went into on its writer's side by its title (sameTitleTx), "" when there is none. That memory may have
// lost its topic seat there as soon as the save gave it one: the writer's clock is behind, and the one in the seat looked newer.
func (j *judging) mergedInto() string {
	in, found, lost := j.w.save, "", ""
	key := TitleKey(in.Title)
	for _, id := range slices.Sorted(maps.Keys(j.l.Mine)) {
		c, seen := j.l.Mine[id], j.l.Seen[id]
		if seen.State != StateCurrent || c.Kind != in.Kind || c.Scope != in.Scope || c.Project != in.Project || TitleKey(c.Title) != key ||
			(c.Retention == RetentionVolatile) != (in.Retention == RetentionVolatile) {
			continue
		}
		said := BodyKey(c.Body) == BodyKey(in.Body)
		if c.State != StateCurrent {
			if c.lostSeat() && said {
				lost = id
			}
			continue
		}
		// 같은 제목이 둘이면 저장이 바꾼 쪽이고, 바꾼 것이 없으면 저장한 글이 있는 쪽이다.
		if !sameWritten(seen.Content, c) {
			return id
		}
		if found == "" || said {
			found = id
		}
	}
	if lost != "" && (found == "" || BodyKey(j.l.Mine[found].Body) != BodyKey(in.Body)) {
		return lost
	}
	return found
}

// quoteSources are the user's words w carries, as a source.
func (w Who) quoteSources() []Source {
	if w.quote() == "" {
		return nil
	}
	return []Source{{Kind: SourceQuote, Ref: w.Ref, Excerpt: w.quote()}}
}

// lateSave is the save in, checked, for writeJudgedTx.
func (in SaveInput) lateSave() (lateWrite, error) {
	change, who := in.ledgerChange()
	permit, err := checkWrite(in.Who, OpEdit, in.saveTrust())
	return lateWrite{save: &in, change: change, who: who, action: "update", reason: "다시 저장", srcs: append([]Source{in.Source}, in.Extra...),
		only: func(seen, mine Content) Content {
			seen.Body, seen.ReviewDue, seen.Pinned = mine.Body, mine.ReviewDue, seen.Pinned || in.Pin
			return seen
		},
		mayOver: func(now Memory) bool { return in.mayGoInto(now, permit) }}, err
}

// lateUpdate is the update in for writeJudgedTx.
func (s *Store) lateUpdate(in UpdateInput, kind string) (lateWrite, error) {
	srcs, permit, err := in.permitted()
	if err != nil {
		return lateWrite{}, err
	}
	action := in.Action
	if action == "" {
		action = "update"
	}
	all := append(slices.Clone(srcs), in.Who.quoteSources()...)
	return lateWrite{main: in.ID, links: in.Link, unlinks: in.Unlink, change: Change{Kind: kind, Basis: in.Reason}, who: in.Who, action: action, reason: in.Reason,
		srcs: all, only: in.only,
		mayOver: func(now Memory) bool { return len(srcs) == 0 || permit.mayWriteOver(now.Trust) },
		confirms: func(before, after Memory) bool {
			return (len(all) > 0 || !sameContent(before, after)) && confirmsReview(in, srcs, before.HeldForReview(s.Now()), before, after)
		}}, nil
}

// only is seen with the fields the update gives as they are in mine.
func (in UpdateInput) only(seen, mine Content) Content {
	if in.Title != nil || in.Body != nil {
		seen.Title, seen.Body = mine.Title, mine.Body
	}
	if in.Kind != nil {
		seen.Kind = mine.Kind
	}
	if in.Scope != nil || in.Project != nil {
		seen.Scope, seen.Project = mine.Scope, mine.Project
	}
	if in.Topic != nil {
		seen.Topic = mine.Topic
	}
	if in.Tags != nil {
		seen.Tags = mine.Tags
	}
	if in.Aliases != nil {
		seen.Aliases = mine.Aliases
	}
	if in.Tools != nil {
		seen.Tools = mine.Tools
	}
	if in.ReviewAfterDays != 0 {
		seen.ReviewDays = mine.ReviewDays
	}
	if in.State != nil {
		seen.State, seen.SupersededBy = *in.State, ""
	}
	seen.ReviewDue = mine.ReviewDue
	return seen
}

// reachTx is the memory a call that names id reaches now (stands), "" when it is gone. A forgotten one is told.
func (j *judging) reachTx(id string) (string, error) {
	if id == "" {
		return "", nil
	}
	m, err := getTx(j.tx, id)
	if missing(err) {
		forgotten, err := forgottenTx(j.tx, id, "")
		if forgotten {
			j.l.run.note(noteForgotten, id)
		}
		return "", err
	} else if err != nil {
		return "", err
	}
	m, err = standsTx(j.tx, m)
	return m.ID, err
}

func (j *judging) linksTx(links []LinkTo) ([]LinkTo, error) {
	var out []LinkTo
	for _, x := range links {
		var err error
		if x.ID, err = j.reachTx(x.ID); err != nil {
			return nil, err
		} else if x.ID != "" {
			out = append(out, x)
		}
	}
	return out, nil
}

// standsTx is m, or the memory left of it when m was put aside for saying what that one says (actionSameText).
func standsTx(tx *sql.Tx, m Memory) (Memory, error) {
	for seen := map[string]bool{}; m.State == StateSuperseded && m.SupersededBy != "" && !seen[m.ID]; {
		seen[m.ID] = true
		var aside bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM memory_versions WHERE memory_id=? AND version=? AND action=?)`,
			m.ID, m.Version, actionSameText).Scan(&aside); err != nil || !aside {
			return m, err
		}
		next, err := getTx(tx, m.SupersededBy)
		if err != nil {
			return m, err
		}
		m = next
	}
	return m, nil
}

// editTx writes the result of the write on memory id, one its writer saw.
func (j *judging) editTx(id string) error {
	tx, l, w := j.tx, j.l, j.w
	if err := l.edits(id); err != nil {
		return err
	}
	seen := l.Seen[id]
	mine := l.Mine[id]
	if w.only != nil {
		mine = w.only(seen.Content, mine)
	}
	told := mine // 쓴 쪽이 말한 글: 함께 온 출처가 근거가 되는 글이다
	edited, restates := !SameText(mine, seen.Content), w.save != nil || w.restores
	now, err := getTx(tx, id)
	if missing(err) {
		return j.absentTx(id, mine, edited || restates || seen.State != StateCurrent && mine.State == StateCurrent)
	} else if err != nil {
		return err
	}
	if now, err = standsTx(tx, now); err != nil {
		return err
	}
	if err := l.touch(now.ID); err != nil {
		return err
	}
	l.answers(now.ID)
	j.out.memory = now.ID
	before := now
	now.holdReview()

	// 공통 글을 찾고, 밀린 제 글을 이어 고친 것이면 그 표시의 공통 글을 물려받는다.
	holders := uniq([]string{now.ID, id})
	base, common, err := commonTextTx(tx, holders, seen)
	if err != nil {
		return err
	}
	unseen := !SameText(seen.Content, ContentOf(now))
	if unseen && base.Base != baseUnknown && SameText(common, ContentOf(now)) {
		// 쓴 쪽이 이어 쓴 글은 여기 온 적이 없고(앞 쓰기가 거절됐다) 남은 글은 그 앞의 것이다: 남이 바꾼 것은 없다.
		unseen = false
		seen.Title, seen.Body = now.Title, now.Body
		if edited = edited || restates; !edited { // 다시 저장한 글은 여기에 없던 글이라 고친 것이 된다
			mine.Title, mine.Body = now.Title, now.Body
		}
	}
	if edited {
		from, err := j.s.goesOnTx(tx, holders, l.Seen[id], w.who.Connection)
		if err != nil {
			return err
		} else if from != nil {
			base = *from
			// 글이 지금 글과 같아 바뀌는 것이 없어도 원장 줄은 남는다: 되돌리면 이어 쓴 글이 다시 밀린 글이다.
			if err := noteBeforeTx(tx, now.ID); err != nil {
				return err
			}
		}
	}
	l.run.knew(now.ID, lostBase{note: base, unseen: unseen})

	// 시계에서 나온 값은 바꾼 것만 이 시계로 옮긴다. 주기가 없는 것과 기본 주기는 같다.
	if reviewPeriod(mine.ReviewDays) == reviewPeriod(seen.ReviewDays) {
		mine.ReviewDays = seen.ReviewDays
	}
	if mine.ExpiresAt == seen.ExpiresAt {
		mine.ExpiresAt, seen.ExpiresAt = now.ExpiresAt, now.ExpiresAt
	} else if had, err := hadExpiryTx(tx, now.ID, mine.ExpiresAt); err != nil {
		return err
	} else if !had {
		mine.ExpiresAt = l.serverTime(mine.ExpiresAt, j.now)
	}
	times, err := bundleTimesTx(tx, now)
	if err != nil {
		return err
	}
	if w.save != nil && times.Undone && !SameText(mine, ContentOf(now)) {
		// 남의 되돌리기가 거둔 글을 이 쓰기가 다시 말했다: 먼저 왔으면 그 글의 근거가 되어 되돌리기가 남겼다(saidSinceTx).
		if takes, err := j.resaysUndoneTx(now, mine); err != nil {
			return err
		} else if takes {
			edited, seen.Title, seen.Body, times.TextAt = true, now.Title, now.Body, 0
		}
	}
	trusted := slices.ContainsFunc(w.srcs, func(src Source) bool { return !Untrusted(src.Trust) })
	putsBack := false // 고치지 않은 글이 믿을 수 없는 글을 물리고 도로 섰다
	if (edited || w.save != nil) && trusted && Untrusted(now.Trust) && mine.State == StateCurrent && !SameText(mine, ContentOf(now)) {
		// 믿을 수 없는 글은 나중에 썼어도 믿는 글을 이기지 못한다: 때를 견주지 않고 이 쓰기의 글이 선다.
		putsBack = !edited
		edited, seen.Title, seen.Body = true, now.Title, now.Body
		times.TextAt, times.ChosenAt, times.SaidAt = 0, 0, 0
		if was, err := awayBeforeTx(tx, now); err != nil {
			return err
		} else if was != nil { // 그 글이 되살린 기억이다: 되살리기 전의 치움과 때를 견준다
			times.State, times.StaleReason, times.StateAt = was.Memory.State, was.Memory.StaleReason, was.At
		}
	}
	if edited && times.SaidAt > j.now { // 이 쓰기보다 나중에 남이 그 글을 다시 말했다: 쓴 쪽이 본 글이어도 밀리면 남의 글이다
		l.run.knew(now.ID, lostBase{note: base, unseen: true})
	}
	back := now.State == StateSuperseded && l.Mine[id].State == StateCurrent && j.replaced(now.SupersededBy) && j.now > times.StateAt
	// back이면 두 쪽이 서로를 대체했다(주제를 맞바꿔 옮긴 것): 나중 것이 남는다. replaceTx가 상대를 이것으로 대체한다.
	if w.save != nil {
		seats, err := l.noteSeatedTx(tx, now, w.srcs, id)
		if err != nil {
			return err
		}
		if seats && !back && now.State == StateSuperseded && !putsBack { // 곁의 표시는 물린 글의 것이라 이 글의 자리를 말하지 않는다
			if back, err = j.contestsTx(now); err != nil {
				return err
			}
		}
	}
	if back {
		times.State, times.SupersededBy, times.StaleReason = StateCurrent, "", ""
		j.weighed = append(j.weighed, id)
	}
	mayOver := (w.mayOver == nil || w.mayOver(now)) && !(edited && len(w.srcs) == 0 && l.sawUnbelieved(id, now, mine))
	if mayOver && now.State == StateRemoved && len(w.srcs) > 0 && !trusted {
		// 치워진 기억 곁에서 믿는 글이 기다린다: 믿을 수 없는 글로 되살리면 그 글을 이긴 것이 된다.
		waits, err := j.believedTx(now.ID)
		if err != nil {
			return err
		}
		mayOver = !waits
	}
	if w.restores && !SameText(mine, ContentOf(now)) {
		// 되살리기는 그 글을 고른 것이다. 쓴 쪽이 보던 글과 같은 글이어도 그새 바뀐 글을 고친 것으로 본다. 더 나중 글에 지면 밀린 글이지만,
		// 그 글이 바로 되살린 글에서 이어 쓴 것이면 갈라진 것이 없다.
		from := false
		if j.now <= times.TextAt {
			if from, err = j.s.wroteFromTx(tx, now, mine); err != nil {
				return err
			}
		}
		if !from {
			edited, seen.Title, seen.Body = true, now.Title, now.Body
		}
	}
	if mine.State == StateRemoved && seen.State == StateCurrent && now.State == StateSuperseded {
		// 이 치움보다 나중에 온 글이 대체한 기억 옆에 밀려 있다: 치움은 그 글에 졌다.
		if later, err := j.saidLaterTx(now); err != nil {
			return err
		} else if later {
			mine.State, mine.StaleReason = seen.State, seen.StaleReason
		}
	}
	v := Judge(seen.Content, times, Edit{Content: mine, At: j.now, Restates: restates, MayOverwrite: mayOver})
	if !mayOver && !restates && !v.KeepMine {
		return fmt.Errorf("%w: %s", ErrUntrusted, id) // 적용할 것도 남길 글도 없다: 지금 청한 고침처럼 통째로 거절한다
	}
	next := v.Write.onto(now)
	next.ReviewAt = now.ReviewAt // 날은 아래에서 서버의 값으로 다시 구한다
	if next.StaleReason = staleReason(next, now, w.reason); next.SupersededBy != now.SupersededBy {
		// 쓴 쪽에서 이것을 대체한 기억을 그새 완전히 지웠으면, 지울 때처럼 대체된 채 가리키는 것만 비운다(clearSuccessorTx).
		by := next.SupersededBy
		if next.SupersededBy, err = j.reachTx(by); err != nil {
			return err
		} else if next.SupersededBy != by && next.SupersededBy == "" {
			next.StaleReason = forgetSuccessorGone
		}
	}
	// 다시 저장한 글은 지금의 글과 상태보다 나중에 한 것인데도 남지 않았을 때만 진 것이다. 먼저 한 것이면 남이 그 뒤에 바꾼 것이다.
	lost, where := v.KeepMine && !(putsBack && j.now <= times.StateAt) || restates && j.now > max(times.TextAt, times.StateAt) && !(next.State == StateCurrent && SameText(v.Write, mine)), ""
	for _, src := range w.srcs {
		if !lost && SameText(ContentOf(next), told) {
			next.Trust = higherTrust(next.Trust, src.Trust)
		}
	}
	if v.Revives {
		// 그 주제에 새 기억이 있으면 되살리지 않고 그것에 대체된 것으로 둔다: 옛 글이 새로 정한 값을 밀어내면 안 된다.
		if where, err = j.newerHolderTx(next, times); err != nil {
			return err
		}
		if j.replaced(where) {
			where = "" // 알고 물린 기억이다: seatTx가 대체한다
		}
		if where == "" && seen.State == StateCurrent && !w.restores {
			// 치움은 이 글에 졌지만, 그 앞의 대체는 옛 글을 나중에 고쳐도 지지 않는다.
			if where, err = replacedByTx(tx, now, nil); err != nil {
				return err
			}
		}
		if where != "" {
			if next, err = j.behindHolderTx(next.leftAway(now), where); err != nil {
				return err
			}
			lost = true
		}
	}
	holder := next // 이 쓰기의 글을 지닐 기억
	if lost && where == "" && next.State != StateCurrent {
		if heir, says, err := heirSaysTx(tx, next, mine); err != nil {
			return err
		} else if says {
			lost, holder = false, heir
		}
	}
	taken, err := j.seatTx(&next)
	if err != nil {
		return err
	}
	pins := mine.Pinned && !seen.Pinned
	if pins && !restates {
		if err := checkPinTx(tx, next); err != nil {
			return err
		}
	}
	j.fitPinTx(&next, pins)
	holds := SameText(ContentOf(next), mine)
	confirmed := !v.Drop && holds && next.State == StateCurrent &&
		(w.confirms == nil || w.confirms(l.Seen[id].Content.onto(now), mine.onto(now)))
	if confirmed {
		if w.looked && next.ReviewDays <= 0 {
			next.ReviewDays = DefaultReviewDays
		}
		next.confirm(l.confirmed(before, next, j.now))
	} else if last := l.confirmed(now, now, 0); last > 0 && !holds && next.State == StateCurrent && reviewPeriod(next.ReviewDays) != reviewPeriod(now.ReviewDays) {
		// 이 쓰기가 본 글은 밀렸고 주기만 남는다: 남는 글을 마지막으로 확인한 때에 그 주기를 더한다.
		next.confirm(last)
	}
	if err := checkLeft(next, now, common); err != nil {
		return err
	}

	next.Version = now.Version + 1
	// 출처는 그 글의 근거다. 쓴 쪽이 말한 글을 지닌 기억에만 붙고 그 등급을 올린다. 아니면 말한 글과 함께 이력에 둔다: 보지 못한 글의
	// 근거로 삼으면 웹 글이 사용자의 등급을 얻는다.
	points := slices.ContainsFunc(w.srcs, Source.points)
	keeps := lost || points && !SameText(ContentOf(holder), told)
	if keeps {
		if err := j.keepLostTx(now, told, common); err != nil {
			return err
		}
		if lost {
			k := keptText{holder: now.ID, where: where, text: told, note: base}
			k.note.Lost = next.Version
			j.kept = append(j.kept, k)
		}
		next.Version++
		j.out.aside = true
	} else {
		for _, src := range w.srcs {
			if err := addSourceTx(tx, holder.ID, src, j.now); err != nil {
				return err
			}
		}
	}
	if w.save != nil && SameText(ContentOf(holder), told) && holder.State == StateCurrent {
		noteSaidTx(tx, holder.ID, w.save.Source)
	}
	if w.save != nil && !lost {
		if err := recordSightingTx(tx, holder.ID, w.save.Session, w.save.day(j.s), j.now); err != nil {
			return err
		}
	}
	if holder.ID != next.ID {
		if err := j.reseatTx(holder.ID); err != nil {
			return err
		}
	}
	attached := points && holder.ID == next.ID
	changed := changedMemory(now, next)
	restated := edited && SameText(mine, ContentOf(now)) && j.now > times.TextAt
	switch {
	case keeps || changed || restated || w.save == nil && (confirmed || attached):
		action, reason := w.action, w.reason
		if restated && !changed && !lost && !w.restores {
			action = actionRestated
		} else if taken {
			action, reason = "supersede", next.StaleReason
		} else if putsBack && !lost {
			action = actionUndo // 그 글을 새로 고른 것이 아니다: 앞뒤의 고침과는 다시 저장한 것으로 견준다
		} else if w.looked && !holds { // 본 적 없는 글은 확인한 것이 아니다: 주기만 바꿨다(sayersTx)
			action = "update"
		}
		if next.UpdatedAt = max(now.UpdatedAt, j.now); lost {
			next.UpdatedAt = now.UpdatedAt
		}
		if err := writeTx(tx, next, action, reason, j.now); err != nil {
			return err
		}
	case confirmed:
		if next.hasShortPeriod() && next.ReviewAt != before.ReviewAt {
			noteReviewMoveTx(tx, next.ID, before.ReviewAt, next.ReviewAt)
		}
		if _, err := tx.Exec(`UPDATE memories SET review_at=? WHERE id=?`, next.ReviewAt, next.ID); err != nil {
			return err
		}
		if err := syncIndexTx(tx, next.ID); err != nil {
			return err
		}
	default:
		j.nothing = v.Drop && !restates
	}
	j.out.changed = BodyKey(next.Body) != BodyKey(now.Body)
	j.out.removed = now.State != StateRemoved && next.State == StateRemoved
	if says := (saidText{holder: holder.ID, text: told, note: base, away: l.Mine[id].State != StateCurrent}); lost {
		says.holder, says.asked = now.ID, true
		j.said = append(j.said, says)
	} else if (edited || w.restores) && SameText(ContentOf(holder), told) {
		j.said = append(j.said, says)
		// 이미 같은 글이 서 있어 바뀐 것이 없어도 줄은 남는다: 먼저 있던 것을 거두면 이 쓰기의 글이 밀린 글이다.
		if err := noteBeforeTx(tx, holder.ID); err != nil {
			return err
		}
	}
	// 덮지 못한 쓰기는 아무것도 풀지 못했다.
	if mayOver && (edited || confirmed && (w.looked || w.save != nil)) {
		how := splitReviewed
		if edited {
			how = splitEdited
		}
		if err := j.s.closeSeenSplitsTx(tx, next.ID, how); err != nil {
			return err
		}
	}
	if mine.Pinned != seen.Pinned && next.State == StateSuperseded {
		return j.pinHeirTx(next, mine.Pinned, now.Pinned)
	}
	return nil
}

// newerHolderTx is the memory in the topic seat next would come back to, "" when there is none or it came there before next was given
// that place (times): then it is no newer value, and the two are weighed as any two are (seatTx).
func (j *judging) newerHolderTx(next Memory, times Standing) (string, error) {
	id, err := seatHolderTx(j.tx, seatOf(next, next.Trust), next.ID)
	if err != nil || id == "" {
		return "", err
	}
	holder, err := getTx(j.tx, id)
	if err != nil {
		return "", err
	}
	if came, err := seatedAtTx(j.tx, holder); err != nil || came < times.PlaceAt {
		return "", err
	}
	return id, nil
}

// replacedByTx is the memory that stands in the place of m, a removed one, for a line in effect that replaced m: before it was removed, or
// made before that and come after (NoteBehind). It is "" when there is none. undone are lines being undone, which are not in effect.
func replacedByTx(tx *sql.Tx, m Memory, undone []LedgerEntry) (string, error) {
	lines, err := linesOfTx(tx, m.ID)
	if err != nil {
		return "", err
	}
	for _, l := range lines {
		if l.undoes() || !slices.ContainsFunc(l.Before.Memories, func(b Memory) bool { return b.ID == m.ID }) ||
			slices.ContainsFunc(undone, func(u LedgerEntry) bool { return u.ID == l.ID }) {
			continue
		}
		if undone, err := undoneBeforeTx(tx, l.ID, ""); err != nil {
			return "", err
		} else if undone {
			continue
		}
		left, ok, err := versionSnapshotTx(tx, m.ID, l.version)
		if err != nil || !ok || left.State == StateCurrent {
			return "", err
		}
		by := cmp.Or(left.SupersededBy, l.behind(m.ID))
		if by == "" {
			continue
		}
		heir, err := getTx(tx, by)
		if err == nil {
			heir, err = heirTx(tx, heir)
		}
		if missing(err) || err == nil && heir.State != StateCurrent {
			return "", nil
		}
		return by, err
	}
	return "", nil
}

// saidLaterTx says whether a text said after the write was made waits in a mark of memory m. One that came with sources not
// believed does not count for a memory that they may not overwrite.
func (j *judging) saidLaterTx(m Memory) (bool, error) {
	w := j.s.newSplitWork(j.tx, changeLine{conn: j.w.who.Connection})
	if err := w.loadTx([]string{m.ID}); err != nil {
		return false, err
	}
	for _, o := range w.rows {
		if p, ok, err := w.placeTx(o); err != nil {
			return false, err
		} else if !ok || o.holder() != m.ID || p.how != "" && !p.covered {
			continue
		}
		if said, err := w.saidAtTx(o); err != nil {
			return false, err
		} else if said <= j.now {
			continue
		}
		text, sourced, err := writtenTextTx(j.tx, m.ID, o.Lost)
		if err != nil || !sourced || !Untrusted(text.Trust) || Untrusted(m.Trust) {
			return err == nil, err
		}
	}
	return false, nil
}

// awayBeforeTx is the version in which m, a current memory, was removed until an edit to the text it has now made it current again. nil when none did: a
// restore or an undo took the removal back.
func awayBeforeTx(tx *sql.Tx, m Memory) (*Version, error) {
	vs, err := historyTx(tx, m.ID)
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	vs = slices.DeleteFunc(vs, func(v Version) bool { return v.Action == actionSplitLost })
	i := textSince(vs, len(vs)-1) - 1
	if m.State != StateCurrent || i < 0 || vs[i].Memory.State != StateRemoved ||
		vs[i+1].Action == actionRestore || vs[i+1].Action == actionUndo {
		return nil, nil
	}
	for i > 0 && vs[i-1].Memory.State == StateRemoved {
		i--
	}
	return &vs[i], nil
}

// believedTx says whether a text with a source that is believed waits in a mark of memory id, put aside by nothing but the state of the memory.
func (j *judging) believedTx(id string) (bool, error) {
	w := j.s.newSplitWork(j.tx, changeLine{conn: j.w.who.Connection})
	if err := w.loadTx([]string{id}); err != nil {
		return false, err
	}
	for _, o := range w.rows {
		if o.holder() != id {
			continue
		}
		if alive, err := w.aliveTx(o.By); err != nil {
			return false, err
		} else if ends, err := w.endsTx(o); err != nil {
			return false, err
		} else if !alive || o.finished() || len(ends) > 0 {
			continue
		}
		if text, err := lostTextTx(j.tx, *o); err != nil {
			return false, err
		} else if text.Trust != "" && !Untrusted(text.Trust) {
			return true, nil
		}
	}
	return false, nil
}

// behindHolderTx is m, which a write would have made current again but for memory holder in its topic seat: out of date for that one,
// as it is when the write came first and the seat was taken from it then.
func (j *judging) behindHolderTx(m Memory, holder string) (Memory, error) {
	h, err := getTx(j.tx, holder)
	if err != nil {
		return m, err
	}
	m.State, m.SupersededBy, m.StaleReason = StateSuperseded, holder, seatReason+h.Title
	return m, nil
}

// staleReason is why next is out of date, when a write made for reason why leaves it of now.
func staleReason(next, now Memory, why string) string {
	switch {
	case stateBundle(ContentOf(next)) == stateBundle(ContentOf(now)):
		return now.StaleReason
	case next.State == StateSuperseded:
		return why
	}
	return ""
}

// leftAway is m staying put away as now is, with the text and the grade it has there.
func (m Memory) leftAway(now Memory) Memory {
	m.State, m.SupersededBy, m.StaleReason, m.Title, m.Body, m.Trust = now.State, now.SupersededBy, now.StaleReason, now.Title, now.Body, now.Trust
	return m
}

// heirSaysTx says whether the memory that stands in the place of m, heir, has text already: nothing is lost then.
func heirSaysTx(tx *sql.Tx, m Memory, text Content) (heir Memory, says bool, err error) {
	if heir, err = heirTx(tx, m); missing(err) {
		return heir, false, nil
	}
	return heir, err == nil && heir.State == StateCurrent && SameText(ContentOf(heir), text), err
}

// fitPinTx takes the core place off next when it can have none or there is no room for it, and tells so when it could have had
// one, or when the write asked for it.
func (j *judging) fitPinTx(next *Memory, asked bool) {
	if !next.Pinned || next.State != StateCurrent || stillPinned(j.tx, *next) {
		return
	}
	if asked || pinnable(*next) == nil {
		j.l.run.note(noteCoreFull, next.ID)
	}
	next.Pinned = false
}

// changedMemory says whether next is another memory than now to write. The grade counts: a memory that became trusted gets the
// seat of its topic only by being written (writeSeatTx). The review date does not.
func changedMemory(now, next Memory) bool {
	return !sameContent(now, next) || next.Pinned != now.Pinned || next.Retention != now.Retention || next.ExpiresAt != now.ExpiresAt || next.Trust != now.Trust
}

// checkPinTx refuses a write that asks for a core place alone when what stands in the place of m now can have none, as a pin
// made now is refused. One that finds the core full is no such write: the memory gets its place once there is room.
func checkPinTx(tx *sql.Tx, m Memory) error {
	heir, err := heirTx(tx, m)
	if missing(err) {
		heir = m
	} else if err != nil {
		return err
	}
	return pinnable(heir)
}

// reseatTx has memory id take, or leave, its topic seat when the grade it has now says another than the one it holds.
func (j *judging) reseatTx(id string) error {
	if moves, err := outOfStepTx(j.tx, id); err != nil || !moves {
		return err
	}
	return j.settleNewTx(id)
}

// hadExpiryTx says whether memory id ended at at in a version it had here: such a date is on the server's clock already.
func hadExpiryTx(tx *sql.Tx, id string, at int64) (bool, error) {
	vs, err := historyTx(tx, id)
	return slices.ContainsFunc(vs, func(v Version) bool { return v.Memory.ExpiresAt == at }), err
}

// seatTx makes room for next in its topic seat, when it takes one another memory holds: the one that came to the topic later
// stays, and one the write replaced knowingly always goes. taken says that the other stays, and next is superseded by it.
func (j *judging) seatTx(next *Memory) (taken bool, err error) {
	id, err := seatHolderTx(j.tx, seatOf(*next, next.Trust), next.ID)
	if err != nil || id == "" {
		return false, err
	}
	holder, err := getTx(j.tx, id)
	if err != nil {
		return false, err
	}
	came, err := seatedAtTx(j.tx, holder)
	if err != nil {
		return false, err
	}
	knew := j.replaced(id)
	if knew {
		j.knowing = append(j.knowing, id)
	}
	if knew || j.now > came {
		return false, displaceTx(j.tx, holder, *next, j.now)
	}
	next.State, next.SupersededBy, next.StaleReason = StateSuperseded, id, seatReason+holder.Title
	return true, nil
}

// resaysUndoneTx says whether text, which the save says again, is the one an undo took from m, and the save would have kept it there
// had it come first: it is not one of the session whose line was undone, made before the undo (resavesTx).
func (j *judging) resaysUndoneTx(m Memory, text Content) (bool, error) {
	lines, err := linesOfTx(j.tx, m.ID)
	if err != nil {
		return false, err
	}
	for _, e := range lines {
		i := slices.IndexFunc(e.Before.Memories, func(b Memory) bool { return b.ID == m.ID })
		if i < 0 || SameText(ContentOf(e.Before.Memories[i]), ContentOf(m)) {
			continue
		}
		if e.RevertOf == "" || !SameText(ContentOf(e.Before.Memories[i]), text) { // 지금 글을 세운 줄이다
			return false, nil
		}
		undone, err := ledgerLineTx(j.tx, e.RevertOf)
		if err != nil {
			return false, err
		}
		return j.now > e.madeAt() || SessionKey(undone.Session) != SessionKey(j.w.save.Session), nil
	}
	return false, nil
}

// resaidTx keeps, of each memory the write replaced, that its writer did not see its text when someone said that text again after the
// write was made, though it had the text: it is marked then (markLostTx).
func (j *judging) resaidTx() error {
	for id := range j.l.Mine {
		if !j.replaced(id) {
			continue
		}
		m, err := getTx(j.tx, id)
		if missing(err) || err == nil && m.State != StateCurrent {
			continue
		} else if err != nil {
			return err
		}
		if times, err := bundleTimesTx(j.tx, m); err != nil {
			return err
		} else if times.SaidAt <= j.now {
			continue
		}
		known, err := j.l.knownTx(m)
		if err != nil {
			return err
		}
		known.unseen = true
		j.l.run.knew(id, known)
	}
	return nil
}

// contestsTx says whether memory m, out of date, is to be weighed against the one that took its topic seat as a current one
// (seatTx), now that a save gives it that seat once more (Late.noteSeatedTx): the other took it unaware of m, and nothing settled
// that since (a mark tells of the text of m).
//
// 대체된 기억은 다시 저장해도 대체된 채다. 쓴 쪽이 자리 없는 웹 글로 보고 자리를 준 저장만 다르다: 새로 저장한 것과 같아, 먼저 왔으면
// 그 때로 자리를 겨뤘을 것이다.
func (j *judging) contestsTx(m Memory) (bool, error) {
	w := j.s.newSplitWork(j.tx, changeLine{})
	marks, err := w.aboutTx([]string{m.ID}, ContentOf(m))
	if err != nil {
		return false, err
	}
	for _, mark := range marks {
		if p, ok, err := w.placeTx(mark); err != nil {
			return false, err
		} else if ok && (p.how == "" || p.covered && p.how == StateSuperseded) {
			return true, nil
		}
	}
	return false, nil
}

// replaced says whether the write put memory id out of date for the one it wrote, on its writer's side: also when it was the one it
// wrote that lost the topic seat to id there (lostHere).
func (j *judging) replaced(id string) bool {
	mine := j.l.Mine[id]
	return j.about != "" && (j.l.Seen[id].State == StateCurrent && mine.State == StateSuperseded && mine.SupersededBy == j.about || id != "" && id == j.lostHere())
}

// lostHere is the memory that kept the topic seat against the one the write gave it on its writer's side, "" when none did. There the
// write was the last one all the same: only a clock that is behind had the other look newer.
func (j *judging) lostHere() string {
	if seen, mine := j.l.Seen[j.about], j.l.Mine[j.about]; seen.State != StateSuperseded && mine.lostSeat() {
		return mine.SupersededBy
	}
	return ""
}

// lostSeat says whether c is out of date for another having its topic seat (settleSeatTx).
func (c Content) lostSeat() bool {
	return c.State == StateSuperseded && strings.HasPrefix(c.StaleReason, seatReason)
}

// replaceTx puts the memories the write replaced, by their topic or by the user's words on a conflict, out of date for memory
// id: those too that were moved to another topic here, and when id itself was replaced or put away here. A replaced memory
// stays replaced whichever of the two writes came first. One that was no current value any more kept its pin; the writer's
// side handed that to id, so id gets it.
func (j *judging) replaceTx(id string) error {
	for _, old := range slices.Sorted(maps.Keys(j.l.Mine)) {
		if !j.replaced(old) || slices.Contains(j.out.rep.Conflicts, old) { // 쓰기 규칙이 남긴 것은 그대로 둔다
			continue
		}
		m, err := getTx(j.tx, id)
		if err != nil {
			return err
		}
		heir, err := heirTx(j.tx, m)
		if err != nil && !missing(err) {
			return err
		} else if heir.ID == old || m.Trust == TrustUntrusted {
			continue // 여기서는 거꾸로 이 기억이 그것에 대체됐거나, 믿을 수 없는 글이라 아무것도 대체하지 못한다
		}
		b, err := getTx(j.tx, old)
		if missing(err) {
			continue
		} else if err != nil {
			return err
		}
		times, err := bundleTimesTx(j.tx, b)
		if err != nil {
			return err
		}
		_, touched := j.cs.before[old]
		if b.SupersededBy != id && j.now > times.StateAt { // 나중에 쓴 것이 상태를 정한다
			if b.State == StateCurrent {
				j.knowing = append(j.knowing, old)
			}
			if err := displaceTx(j.tx, b, m, j.now); err != nil {
				return err
			}
		} else if b.State == StateRemoved { // 치움에 진 대체도 줄에 남는다: 치움이 나중 글에 지면 이 기억이 선다(replacedByTx)
			if err := noteBeforeTx(j.tx, old); err != nil {
				return err
			}
			j.cs.behind[old] = id
		}
		if b.State != StateCurrent && b.Pinned && !touched && j.l.Seen[old].Pinned {
			if err := j.pinTx(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// keepLostTx keeps text, which did not become the text of now, as the next version of it, with the sources that came with it.
func (j *judging) keepLostTx(now Memory, text, common Content) error {
	lost := now
	lost.Title, lost.Body, lost.UpdatedAt = text.Title, text.Body, j.now
	lost.Version++
	if err := checkLeft(lost, now, common); err != nil {
		return err
	}
	lost.Days, lost.Links, lost.Sources = nil, nil, nil
	for _, src := range j.w.srcs {
		if src.points() {
			src.Excerpt, _ = storedExcerpt(src.Excerpt)
			lost.Sources = append(lost.Sources, src)
		}
	}
	return insertVersionTx(j.tx, lost, actionSplitLost, "", j.now)
}

// absentTx is editTx for a memory that is not here: a forgotten one stays gone, and one this database never had (it was put
// back from an old copy) is made from the whole result when the write is about its text.
func (j *judging) absentTx(id string, mine Content, makes bool) error {
	forgotten, err := forgottenTx(j.tx, id, "")
	if err != nil {
		return err
	}
	if forgotten || !makes {
		if forgotten {
			j.l.run.note(noteForgotten, id)
		}
		j.nothing = true
		return nil
	}
	m := mine.onto(Memory{ID: id, CreatedAt: j.now, UpdatedAt: j.now, Version: 1, Trust: TrustAgent})
	m.StaleReason, m.Pinned = "", false
	if m.SupersededBy, err = j.reachTx(m.SupersededBy); err != nil {
		return err
	}
	if m.ExpiresAt != j.l.Seen[id].ExpiresAt {
		m.ExpiresAt = j.l.serverTime(m.ExpiresAt, j.now)
	}
	m.ReviewAt = 0
	if m.Retention != RetentionVolatile || m.ReviewDays > 0 {
		m.confirm(j.now)
	}
	if err := checkLeft(m, Memory{}, Content{}); err != nil {
		return err
	}
	if err := insertMemoryTx(j.tx, m, j.w.srcs, j.now); err != nil {
		return err
	}
	j.out.memory = id
	j.l.answers(id)
	if err := j.settleNewTx(id); err != nil || !mine.Pinned {
		return err
	}
	return j.pinTx(id)
}

// settleNewTx gives the memory id just made its topic seat, or puts it out of date when the holder came to the topic later.
func (j *judging) settleNewTx(id string) error {
	m, err := getTx(j.tx, id)
	if err != nil {
		return err
	}
	taken, err := j.seatTx(&m)
	if err != nil {
		return err
	}
	if !taken {
		_, err = settleSeatTx(j.tx, id, j.now)
		return err
	}
	m.Version++
	j.out.aside = true
	return writeTx(j.tx, m, "supersede", m.StaleReason, j.now)
}

// saveNewTx makes the memory of the save in, with the text it had on its writer's side. It goes into no memory of its title: its
// writer saw none. One that says the same stays instead, and the new one is put aside for it (actionSameText).
func (j *judging) saveNewTx(in SaveInput) error {
	tx, l := j.tx, j.l
	in.Title, in.Body = l.Mine[l.Memory].Title, l.Mine[l.Memory].Body
	if err := checkLeft(in.newMemory(j.now, j.now), Memory{}, Content{}); err != nil {
		return err
	}
	titled, err := titledTx(tx, in, TitleKey(in.Title))
	if err != nil {
		return err
	}
	m, made, err := j.s.createTx(tx, in, j.now)
	if err != nil {
		return err
	}
	j.out.memory, j.out.rep.TopicMade = m.ID, made
	same := slices.IndexFunc(titled, func(r Memory) bool {
		return SameText(ContentOf(r), ContentOf(m)) && (made != "" || in.Topic == "" || in.Topic == r.Topic) && r.ID != in.Replaces && !slices.Contains(in.Supersedes, r.ID)
	})
	if same >= 0 {
		left := titled[same]
		m.State, m.SupersededBy, m.StaleReason = StateSuperseded, left.ID, sameTextReason+left.Title
		m.Version++
		if err := writeTx(tx, m, actionSameText, m.StaleReason, j.now); err != nil {
			return err
		}
		j.knowing = append(j.knowing, m.ID)
		j.out.memory = left.ID
		l.answers(left.ID)
		if err := l.touch(left.ID); err != nil {
			return err
		}
		for _, src := range in.Extra {
			if err := addSourceTx(tx, left.ID, src, j.now); err != nil {
				return err
			}
		}
		if _, _, err := j.s.sightTx(tx, left.ID, in.Source, in.Session, in.day(j.s), "", j.now, false); err != nil {
			return err
		}
		if err := j.reseatTx(left.ID); err != nil {
			return err
		}
		if err := j.supersedeTx(left.ID, in); err != nil || !in.Pin {
			return err
		}
		return j.pinTx(left.ID)
	}
	if err := j.supersedeTx(m.ID, in); err != nil {
		return err
	}
	if err := j.settleNewTx(m.ID); err != nil || !in.Pin {
		return err
	}
	return j.pinTx(m.ID)
}

// supersedeTx replaces the memories the save in names by memory id, as any save does. One that is not current replaces none.
func (j *judging) supersedeTx(id string, in SaveInput) error {
	m, err := getTx(j.tx, id)
	if err != nil || m.State != StateCurrent {
		return err
	}
	// 쓴 쪽에서 이미 물러나 있어 아무 일도 하지 않은 대체다. 그새 누가 되살렸으면 그쪽이 상태를 정했다.
	in.Supersedes = slices.DeleteFunc(slices.Clone(in.Supersedes), func(old string) bool {
		seen, ok := j.l.Seen[old]
		return ok && seen.State != StateCurrent && !j.replaced(old)
	})
	made := j.out.rep.TopicMade
	j.out.rep, err = j.s.supersedeTx(j.tx, m, in, j.now)
	j.out.rep.TopicMade = made
	j.knowing = append(j.knowing, j.out.rep.Superseded...)
	return err
}

// pinTx pins the memory that stands in the place of id, or tells that it did not.
func (j *judging) pinTx(id string) error {
	m, err := getTx(j.tx, id)
	if err == nil {
		m, err = heirTx(j.tx, m)
	}
	if missing(err) || err == nil && m.State != StateCurrent {
		return nil
	} else if err != nil {
		return err
	}
	_, reason, err := j.s.pinIfFits(j.tx, m.ID, j.w.who)
	if reason != "" {
		j.l.run.note(noteCoreFull, m.ID)
	}
	return err
}

// pinHeirTx does what the write did to the pin of m, superseded here before the write came, to the memory in its place: that one
// would have it had the write come first, as a replacement passes the core place on. was is the pin m had when it was
// superseded, which its heir took over.
func (j *judging) pinHeirTx(m Memory, on, was bool) error {
	if on {
		return j.pinTx(m.ID)
	}
	heir, err := heirTx(j.tx, m)
	if missing(err) || err == nil && (heir.State != StateCurrent || !heir.Pinned || !was) {
		return nil
	} else if err != nil {
		return err
	}
	return pinTx(j.tx, &heir, false, j.w.who, j.now)
}

// factsTx gives the change what it tells of split texts beside its ledger line: every text it put out of the current values that its writer
// did not see, and what it said itself.
func (j *judging) factsTx() error {
	f := &j.cs.facts
	f.judged = true
	f.said = append(f.said, j.said...)
	j.said = nil
	for _, k := range j.kept { // 되돌리기가 세우려던 글이다: 그 글을 말한 줄의 것이다
		f.lost = append(f.lost, lostText{holder: k.holder, text: k.text, note: k.note})
	}
	was := make([]Memory, 0, len(j.cs.order))
	for _, id := range j.cs.order {
		was = append(was, j.cs.before[id])
	}
	lost, err := j.s.lostTextsTx(j.tx, was, j.undone)
	if err != nil {
		return err
	}
	f.lost = append(f.lost, lost...)
	// 이 쓰기의 기억이 자리에서 밀린 것이다. 쓴 쪽은 현재값으로 알고 있다.
	for _, id := range slices.Concat(j.cs.order, j.cs.created) {
		b, had := j.cs.before[id]
		m, err := getTx(j.tx, id)
		if err != nil {
			return err
		}
		// 물러나 있던 것을 쓴 쪽이 되살렸는데 자리를 얻지 못한 것도 그렇다.
		revived := j.l.Seen[id].State != StateCurrent && j.l.Mine[id].State == StateCurrent &&
			!slices.ContainsFunc(f.said, func(t saidText) bool { return t.asked && t.holder == id })
		// 견준 끝에 도로 물러난 기억은 새 글이 진 것이다. 글이 그대로면 처음 밀릴 때 이미 표시했다.
		revived = revived || slices.Contains(j.weighed, id) && !SameText(ContentOf(b), ContentOf(m))
		asked := m.State == StateSuperseded && (!had || b.State == StateCurrent || revived) && !slices.Contains(j.knowing, id)
		switch {
		case !asked && had, slices.ContainsFunc(lost, func(t lostText) bool { return t.holder == id && SameText(t.text, ContentOf(m)) }):
		case j.undone == nil && (!had || j.l.Mine[id].State == StateCurrent || slices.Contains(j.weighed, id)):
			f.said = append(f.said, saidText{holder: id, text: ContentOf(m), asked: asked})
		case asked:
			known, err := j.l.knownTx(b)
			if err != nil {
				return err
			}
			known.note.Lost = m.Version
			f.lost = append(f.lost, lostText{holder: id, text: ContentOf(m), note: known.note, orphan: j.undone == nil})
		}
	}
	return nil
}

// markLinesTx marks the texts the ledger lines of the late write from the from-th on put out of the current values, that its
// writer did not see.
func (s *Store) markLinesTx(tx *sql.Tx, from int) error {
	run := s.late(tx).run
	if err := run.collect(); err != nil {
		return err
	}
	var undone []LedgerEntry
	for _, c := range run.lines[from:] {
		if c.RevertOf == "" {
			continue
		}
		e, err := ledgerLineTx(tx, c.RevertOf)
		if err != nil {
			return err
		}
		undone = append(undone, e)
	}
	// 되돌리는 줄이 여럿이면 뒤의 줄이 바꾸기 전의 글은 앞의 줄이 막 세운 것이다: 되돌리는 길에 지나간 글이지 밀린 남의 글이 아니다.
	passed := map[string]bool{}
	for _, c := range run.lines[from:] {
		was := slices.DeleteFunc(slices.Clone(c.Before.Memories), func(m Memory) bool { return passed[m.ID] })
		lost, err := s.lostTextsTx(tx, was, undone)
		if err != nil {
			return err
		}
		if c.RevertOf != "" {
			for _, m := range c.Before.Memories {
				passed[m.ID] = true
			}
		}
		if len(lost) == 0 {
			continue
		}
		w := s.newSplitWork(tx, changeLine{id: c.id, conn: c.Connection})
		for _, t := range lost {
			if err := w.loseTx(t); err != nil {
				return err
			}
		}
		if err := w.writeTx(); err != nil {
			return err
		}
	}
	return nil
}

// lostTextsTx are the texts of was, the memories as they were before the late write of tx, that are no current value any more
// and that its writer did not see. One that a line of undone said is taken back, not lost: only who else said it has it lose.
func (s *Store) lostTextsTx(tx *sql.Tx, was []Memory, undone []LedgerEntry) (out []lostText, err error) {
	l := s.late(tx)
	for _, b := range was {
		if b.State != StateCurrent {
			continue // 서 있던 글이 아니다
		}
		m, err := getTx(tx, b.ID)
		if missing(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		text := ContentOf(b)
		if SameText(text, ContentOf(m)) && stateBundle(text) == stateBundle(ContentOf(m)) {
			continue
		}
		known, ok := l.run.bases[b.ID]
		if !ok {
			if known, err = l.knownTx(b); err != nil {
				return nil, err
			}
		}
		if mine, ok := l.Mine[b.ID]; !known.unseen || ok && SameText(mine, text) && mine.State != StateSuperseded {
			continue
		}
		said := false
		for _, e := range undone {
			if said, err = saidTx(tx, e, b.ID, b.Version); err != nil {
				return nil, err
			} else if said {
				break
			}
		}
		known.note.Lost = b.Version
		out = append(out, lostText{holder: b.ID, text: text, note: known.note, orphan: !said})
	}
	return out, nil
}

// knownTx is what the writer of l knew of the text of m, a memory as it was before the write.
func (l *Late) knownTx(m Memory) (lostBase, error) {
	seen, ok := l.Seen[m.ID]
	if !ok {
		return lostBase{unseen: true}, nil // 쓴 쪽이 모르는 기억이다: 두 글에 공통 글이 없다
	}
	note, common, err := commonTextTx(l.run.tx, []string{m.ID}, seen)
	text := ContentOf(m)
	return lostBase{note: note, unseen: !SameText(seen.Content, text) && !(note.Base != baseUnknown && SameText(common, text))}, err
}

// reportTx fills what the caller tells of the write.
func (j *judging) reportTx() error {
	for _, id := range j.cs.order {
		if b := j.cs.before[id]; id == j.out.memory || b.State != StateCurrent {
			continue
		}
		m, err := getTx(j.tx, id)
		if err != nil {
			return err
		}
		if m.State == StateSuperseded {
			j.out.superseded = append(j.out.superseded, id)
		}
	}
	return nil
}

// note adds a note of the write, once.
func (r *lateRun) note(kind, memory string) {
	if n := (LateNote{Kind: kind, Memory: memory}); !slices.Contains(r.notes, n) {
		r.notes = append(r.notes, n)
	}
}

// knew keeps what the writer knew of the text memory id had here before the write.
func (r *lateRun) knew(id string, b lostBase) {
	if r.bases == nil {
		r.bases = map[string]lostBase{}
	}
	r.bases[id] = b
}

// serverTime is at, a time counted from when the write was made on the clock of its computer (Late.Made), counted from now, the
// same moment on the server's clock.
func (l *Late) serverTime(at, now int64) int64 {
	if at == 0 || l.Made == 0 {
		return at
	}
	return now + at - l.Made
}

// onto is m holding the values of c. Slices are never nil: an empty one is written as an empty list.
func (c Content) onto(m Memory) Memory {
	m.Kind, m.Scope, m.Project, m.Topic = c.Kind, c.Scope, c.Project, c.Topic
	m.State, m.SupersededBy, m.StaleReason = c.State, c.SupersededBy, c.StaleReason
	m.Title, m.Body = c.Title, c.Body
	m.Pinned, m.ReviewDays, m.Retention, m.ExpiresAt, m.ReviewAt = c.Pinned, c.ReviewDays, c.Retention, c.ExpiresAt, c.ReviewDue
	m.Tags, m.Aliases, m.Tools = nonNil(c.Tags), nonNil(c.Aliases), c.Tools
	return m
}

// checkLeft checks what of next the memory was did not have, by the checks of a save and an edit: only what is to stay here is
// checked, so an earlier text of the writer that goes nowhere refuses nothing. common is a text that is here already.
func checkLeft(next, was Memory, common Content) error {
	if !validKind(next.Kind) || !validScope(next.Scope) || !contains(States, next.State) {
		return ErrInvalid
	}
	var texts []string
	if next.Title != was.Title {
		if next.Title != strings.TrimSpace(next.Title) || !titleFits(next.Title) {
			return ErrInvalid
		}
		texts = append(texts, next.Title)
	}
	newBody := next.Body != was.Body && next.Body != common.Body
	if newBody {
		if err := checkBodySize(next.Body); err != nil {
			return err
		}
		texts = append(texts, next.Body)
	}
	if newBody || next.Kind != was.Kind {
		if err := CheckClaim(next.Kind, next.Body); err != nil {
			return err
		}
	}
	if next.Topic != was.Topic {
		if len([]rune(next.Topic)) > 200 || TopicKey(next.Topic) != next.Topic {
			return ErrInvalid
		}
		texts = append(texts, next.Topic)
	}
	if !slices.Equal(next.Tags, was.Tags) {
		if !slices.Equal(cleanTags(next.Tags), next.Tags) {
			return ErrInvalid
		}
		texts = append(texts, next.Tags...)
	}
	if !slices.Equal(next.Aliases, was.Aliases) {
		if _, err := cleanAliases(next.Aliases); err != nil {
			return err
		}
		texts = append(texts, next.Aliases...)
	}
	if !slices.Equal(next.Tools, was.Tools) {
		if _, err := cleanTools(next.Tools); err != nil {
			return err
		}
	}
	if next.ReviewDays != was.ReviewDays && next.ReviewDays != 0 {
		if err := checkReviewDays(next.ReviewDays); err != nil {
			return err
		}
	}
	return ScreenEntry(texts, nil)
}

// bundleTimesTx is m as it is now with when each bundle of its values took the value it has, read back from its versions. A
// version of a text that lost is no value the memory had. The times are those the writes were made at, not when they came.
func bundleTimesTx(tx querier, m Memory) (Standing, error) {
	st := Standing{Content: ContentOf(m), Version: m.Version}
	vs, err := historyTx(tx, m.ID)
	if err != nil {
		return st, err
	}
	since := func(same func(Content) bool) (at int64, version int) {
		at, version = m.UpdatedAt, m.Version
		for _, v := range slices.Backward(vs) {
			if v.Action == actionSplitLost {
				continue
			}
			if !same(ContentOf(v.Memory)) {
				break
			}
			at, version = v.At, v.Version
		}
		return at, version
	}
	away := 0
	textAt, first := since(func(c Content) bool { return SameText(c, st.Content) })
	st.PlaceAt, _ = since(func(c Content) bool { return placeBundle(c) == placeBundle(st.Content) })
	st.StateAt, away = since(func(c Content) bool { return stateBundle(c) == stateBundle(st.Content) })
	st.CadenceAt, _ = since(func(c Content) bool { return cadenceBundle(c) == cadenceBundle(st.Content) })
	for _, v := range vs {
		switch {
		case v.Version > first && (v.Action == actionRestated || v.Action == actionRestore):
			st.ChosenAt = max(st.ChosenAt, v.At)
		case v.Version == first && v.Action != actionUndo:
			st.ChosenAt = v.At
		}
	}
	st.SaidAt = st.ChosenAt
	lines, err := linesOfTx(tx, m.ID)
	if err != nil {
		return st, err
	}
	put := false
	for _, e := range lines {
		if !put && m.State == StateRemoved {
			// 치운 줄: 그 앞에서는 현재값이었다.
			put = slices.ContainsFunc(e.Before.Memories, func(b Memory) bool { return b.ID == m.ID && b.State == StateCurrent })
			st.Expired = put && e.ProposalKind == ChangeExpire
		}
		// 치워진 것을 또 치운 것도 버전을 남기지 않는다(passesTx). 그 사이에 쓴 것이 늦게 오면 나중 치움이 이긴다.
		if m.State == StateRemoved && e.ProposalKind == ChangeRemove && e.version >= away && e.madeAt() > st.StateAt &&
			slices.ContainsFunc(e.Before.Memories, func(b Memory) bool { return b.ID == m.ID }) {
			undone, err := undoneBeforeTx(tx, e.ID, "")
			if err != nil {
				return st, err
			} else if !undone {
				st.StateAt = e.madeAt()
			}
		}
		// 같은 글로 다시 저장한 것은 버전을 남기지 않아, 저장 줄이 붙인 출처나 적어 둔 것(NoteSaidAgain)으로 안다.
		if e.version < first || e.ProposalKind != ChangeSave && e.ProposalKind != ChangeSupersede {
			continue
		}
		owners, err := sourceOwners(tx, e.Before.SourceIDs)
		if err != nil {
			return st, err
		}
		again := slices.Contains(owners, m.ID)
		if !again && slices.Contains(e.noteIDs(NoteSaidAgain), m.ID) {
			undone, err := undoneBeforeTx(tx, e.ID, "")
			if err != nil {
				return st, err
			}
			again = !undone
		}
		if again {
			st.SaidAt = max(st.SaidAt, e.madeAt())
		}
	}
	st.TextAt, st.Undone = max(textAt, st.SaidAt), st.SaidAt < textAt
	return st, nil
}

// behind is the memory e replaced memory id with, a removed one that stayed so (NoteBehind), "" when it did not.
func (e LedgerEntry) behind(id string) string {
	by, _ := e.Notes[NoteBehind].(map[string]any)
	heir, _ := by[id].(string)
	return heir
}

// madeAt is when the change of e was made: for a late write that is before the line was written (NoteMade).
func (e LedgerEntry) madeAt() int64 {
	if v, ok := e.Notes[NoteMade].(float64); ok {
		return int64(v)
	}
	return e.At
}
