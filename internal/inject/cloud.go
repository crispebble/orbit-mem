package inject

// 두 공간의 회상. 로컬 기억 DB와 클라우드 사본에서 따로 찾고, 찾은 것을 한 DB에서 찾은 것처럼 함께 순위 매긴다.
//
//   - 점수는 두 DB의 기억을 합쳐 낱말의 드문 정도를 재어 같은 눈금이다(memory.Store.Beside). 공간마다 따로 재고 번갈아 싣는
//     방법은 관련 없는 쪽의 1위가 함께 실려, 공개 평가 묶음에서 틀린 줄이 두 배가 됐다.
//   - 글자 수와 줄 수는 두 공간을 합쳐 한 공간일 때와 같다.
//   - 두 공간에 같은 자리의 주제가 있으면 로컬 것만 보인다.
//   - 세션 묶음과 표시는 넣을 때 그 기억이 있던 DB에 남고, 사본을 지우면 사본의 것은 함께 없어진다. 기억은 그 뒤에 다른
//     DB로 옮겨질 수 있다(cloud push): 정정·새 기억·핵심 줄과 저장된 묶음의 판정은 두 DB를 하나로 본다(both.go).

import (
	"maps"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Cloud is the replica of the memories the account keeps on its server, and the session's folder as they name it
// (place.Folder.On).
type Cloud struct {
	Store  *memory.Store
	Folder place.Folder
	// ReadOnly says that this computer's connection is known to only read the space: it cannot put the two texts of a split
	// memory of the space together.
	ReadOnly bool
}

// RecordCloud is RecordShown of the cloud space's memories, in their own store.
func RecordCloud(c Cloud, host, session string, in Injection) {
	if in.cloud != nil {
		in.record(c.Store, host, session, true)
	}
}

// addCloud adds what the cloud space alone brought.
func (in *Injection) addCloud(more Injection) {
	if in.cloud == nil {
		in.cloud = map[string]bool{}
	}
	in.MemoryIDs = append(in.MemoryIDs, more.MemoryIDs...)
	in.TitleIDs = append(in.TitleIDs, more.TitleIDs...)
	for kind, ids := range more.marks {
		in.mark(kind, ids...)
		for _, id := range ids {
			in.cloud[id] = true
		}
	}
}

// shadow leaves out the memories own has too, and those whose topic own has a current value of.
func (sp *requestSpace) shadow(own *requestSpace) {
	seats := map[string]bool{}
	for id, m := range own.by.Known {
		if why := own.out[id]; why == "" || why == "session_rule" {
			seats[m.TopicSeat()] = true
		}
	}
	maps.DeleteFunc(sp.byID, func(id string, m memory.Memory) bool {
		if _, both := own.by.Known[id]; both {
			return true
		}
		return m.Topic != "" && seats[m.TopicSeat()]
	})
}

// CloudBundle is the cloud space's share of a session start, after own, the bundle of this computer's memories: its
// core layers and what changed there, in the room own left. It is kept in the cloud space's store as the other is in
// its own, so a resumed session gets the same bytes from both. s is the store own is from.
func CloudBundle(s *memory.Store, c Cloud, cfg config.Config, f place.Folder, host, session string, own Injection) Injection {
	return cloudBundle(s, c, cfg, f, host, session, own, bundleForm{})
}

// cloudBundle is CloudBundle with what SessionBundles judged of the saved bundles (judged).
func cloudBundle(s *memory.Store, c Cloud, cfg config.Config, f place.Folder, host, session string, own Injection, judged bundleForm) Injection {
	form := bundleForm{limit: MaxSessionStartRunes - own.Chars - 1, cloud: true, told: strings.Contains(own.Text, strings.TrimSpace(findLine)),
		judged: judged.judged, lapsed: judged.lapsed, joint: judged.joint, startedAt: judged.startedAt,
		stale: judged.stale, failed: judged.failed, readOnly: c.ReadOnly}
	if form.limit <= 0 {
		if _, ids, ok := c.Store.SessionBundle(host, session); ok && form.lapsed && len(ids) > 0 { // 자리가 없으면 옛 묶음도 비운다
			done, _ := c.Store.SwapSessionBundleAt(host, session, ids, "", nil, ids, -1)
			if form.failed != nil {
				*form.failed = !done
			}
		}
		return Injection{MemoryIDs: []string{}}
	}
	form.skip = func() func(memory.Memory) bool {
		var seats map[string]bool
		return func(m memory.Memory) bool {
			if s.Exists(m.ID) || slices.Contains(own.MemoryIDs, m.ID) { // 옮기기 전에 저장한 묶음에 이미 실렸다
				return true
			}
			if m.Topic == "" {
				return false
			}
			if seats == nil { // 클라우드에 주제 있는 핵심이 있을 때만 로컬 주제를 읽는다
				seats = currentSeats(s, place.In(f, cfg.Products))
			}
			return seats[m.TopicSeat()]
		}
	}()
	return bundleIn(c.Store, cfg, c.Folder, host, session, nil, form)
}

// currentSeats are the topic seats that a current memory seen at pl holds.
func currentSeats(s *memory.Store, pl place.Place) map[string]bool {
	seats := map[string]bool{}
	active, err := s.List(memory.StateCurrent)
	if err != nil {
		return seats
	}
	vw, _ := s.Viewer()
	for _, m := range active {
		if vis := vw.Of(m); m.Topic != "" && inScope(m, pl) && vis.Current() && !vis.HeldForReview {
			seats[m.TopicSeat()] = true
		}
	}
	return seats
}

// Join is a session start of both spaces as one: own, then the cloud space's.
func Join(own, cloud Injection) Injection {
	if cloud.Text == "" {
		return own
	}
	out := own
	if out.Text != "" {
		out.Text += "\n"
		out.Chars++
	}
	out.Text += cloud.Text
	out.Chars += cloud.Chars
	out.MemoryIDs = append(append([]string{}, own.MemoryIDs...), cloud.MemoryIDs...)
	out.ChangesShown += cloud.ChangesShown
	return out
}

// SessionBundles is SessionBundleWith of both spaces joined, as the host runs it; c nil is no replica to read, and
// away says that this computer is connected all the same (the replica cannot be opened now). The saved bundles of
// a resumed session are judged together (both.bundleStands): when a memory of either lapsed, both are made anew, so
// the session gets what a new one would.
//
// The two stores cannot be written in one transaction. The replica's bundle is written first and this computer's only
// when that was kept: a memory that moved is dropped from this computer's bundle, and were that written alone, no
// bundle would hold it and nothing would say so. Cut off the other way round, both hold it, which the next resume
// sees (bundleStands).
func SessionBundles(s *memory.Store, c *Cloud, away bool, cfg config.Config, f place.Folder, host, session string, notes func() []string) Injection {
	form := bundleForm{limit: MaxSessionStartRunes}
	var stale []bool
	var write func()
	failed := false
	if session != "" {
		if text, ids, ok := s.SessionBundle(host, session); ok {
			stores, saved := []*memory.Store{s}, [][]string{ids}
			if c != nil {
				_, cloudIDs, _ := c.Store.SessionBundle(host, session)
				stores, saved = append(stores, c.Store), append(saved, cloudIDs)
			}
			lapsed, unknown, moves := readAsOne(stores...).bundleStands(saved, away)
			if unknown && runes(text) <= form.limit { // 옮긴 기억일 수 있다: 빼지 않는다. 한도를 넘는 묶음은 주지 않는다
				return savedBundle(text, ids)
			}
			form.judged, form.lapsed, stale = true, lapsed, moves
			if c != nil {
				form.joint, form.startedAt = true, s.SessionBundleAt(host, session)
			}
		}
	}
	own := form
	if own.joint {
		own.stale, own.later = stale[0], &write
	}
	// 함께 다시 만들 때, 묶음을 만들기 전의 원장 끝. 미리 본 파일이면 복사한 끝이다: 그 뒤의 서버 줄은 묶음에 없다.
	var heads []int64
	if form.joint {
		for _, st := range []*memory.Store{s, c.Store} {
			head, _ := st.LedgerHead()
			heads = append(heads, head)
		}
	}
	inj := bundleIn(s, cfg, f, host, session, notes, own)
	if c != nil {
		other := form
		if other.joint {
			other.stale, other.failed = stale[1], &failed
		}
		inj = Join(inj, cloudBundle(s, *c, cfg, f, host, session, inj, other))
	}
	if write != nil && !failed {
		write()
	}
	if form.joint && form.lapsed { // 원장 자리를 두는 공간의 바뀜 가운데 세션이 지금 받은 것은 다시 알리지 않는다
		for i, st := range []*memory.Store{s, c.Store} {
			if !stale[i] {
				markCarried(st, host, session, inj.MemoryIDs, []*memory.Store{s, c.Store}[1-i], heads[i])
			}
		}
	}
	return inj
}
