package inject

// 두 공간의 회상. 로컬 기억 DB와 클라우드 사본에서 따로 찾고, 찾은 것을 한 DB에서 찾은 것처럼 함께 순위 매긴다.
//
//   - 점수는 두 DB의 기억을 합쳐 낱말의 드문 정도를 재어 같은 눈금이다(memory.Store.Beside). 공간마다 따로 재고 번갈아 싣는
//     방법은 관련 없는 쪽의 1위가 함께 실려, 공개 평가 묶음에서 틀린 줄이 두 배가 됐다.
//   - 글자 수와 줄 수는 두 공간을 합쳐 한 공간일 때와 같다.
//   - 두 공간에 같은 자리의 주제가 있으면 로컬 것만 보인다.
//   - 세션 묶음과 표시는 넣을 때 그 기억이 있던 DB에 남고, 사본을 지우면 사본의 것은 함께 없어진다. 기억은 그 뒤에 다른
//     DB로 옮겨질 수 있다(cloud push): 정정·무효 줄은 두 DB의 표시를 함께 보고, 자기 DB에 없는 기억은 다른 DB에서 찾으며,
//     지운 기록이 있을 때만 지웠다고 한다(sessionNews, heldBy).

import (
	"maps"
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
	form := bundleForm{limit: MaxSessionStartRunes - own.Chars - 1, cloud: true, told: strings.Contains(own.Text, strings.TrimSpace(findLine))}
	if form.limit <= 0 {
		return Injection{MemoryIDs: []string{}}
	}
	form.skip = func() func(memory.Memory) bool {
		var seats map[string]bool
		return func(m memory.Memory) bool {
			if s.Exists(m.ID) {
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
