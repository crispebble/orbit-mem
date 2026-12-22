package memory

// 갇힌 기억 옮기기(S3-R5, 명세 2.10): 제품 지도가 생기거나 바뀌면 product:? 기억을 다시 판정해 제품으로 옮긴다.
// 하루 정리 통로(ChannelDaily)의 고침(범위만)으로 기억마다 원장 한 줄(ChangeMapMove)에 남고, 사람·대화 AI가 그 줄로 되돌린다.

import (
	"errors"
	"fmt"
	"os"

	"github.com/crispebble/orbit-mem/internal/place"
)

// Moved is one memory the product map moved.
type Moved struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Folder   string `json:"folder"`
	From     string `json:"from"`
	To       string `json:"to"`
	LedgerID string `json:"ledgerId"`
}

// MoveUnknown is MoveUnknownIn with this user's home.
func (s *Store) MoveUnknown(m place.Map) ([]Moved, error) {
	home, _ := os.UserHomeDir()
	return s.MoveUnknownIn(m, home)
}

// MoveUnknownIn moves the live product:? memories whose folder the map now gives one product, or, in a
// folder of several products, whose title and body name one of them (S3-R2b), to that product. A move the
// person undid is not done again. Nothing to move, or no map, is no error.
func (s *Store) MoveUnknownIn(m place.Map, home string) ([]Moved, error) {
	if len(m) == 0 {
		return nil, nil
	}
	live, err := s.List(StateCurrent)
	if err != nil {
		return nil, err
	}
	var out []Moved
	var errs []error
	for _, mem := range live {
		if mem.Scope != place.ScopeUnknown || mem.Project == "" {
			continue
		}
		pl := place.ResolveIn("project:"+mem.Project, m, home)
		to := pl.Product()
		if to == "" && pl.Multi() {
			// 낱말 일치는 추측이다: 사용자 말 기억은 지도가 한 제품으로 정한 폴더일 때만 옮긴다(검토 지적).
			if p, err := s.Protected(mem.ID); err != nil || p {
				continue
			}
			to = pl.Narrow(mem.Title + "\n" + mem.Body)
		}
		if to == "" {
			continue
		}
		scope := "product:" + to
		// 옮기면 같은 제품·주제의 현재값이 둘이 된다: 그대로 두고 사람·회고가 대체로 정리한다.
		if mem.Topic != "" && s.liveTopicIn(scope, mem.Topic, mem.ID) {
			continue
		}
		// 사람이 되돌린 옮기기는 다시 하지 않는다.
		if undone, err := s.mapMoveUndone(mem.ID); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", mem.ID, err))
			continue
		} else if undone {
			continue
		}
		project := "" // 제품 범위의 기억은 폴더를 들고 다니지 않는다(옛 지도 옮기기와 같다)
		_, rep, err := s.UpdateWith(UpdateInput{ID: mem.ID, Scope: &scope, Project: &project, Action: "edit", ExpectState: StateCurrent,
			Reason: fmt.Sprintf("제품 지도로 옮김: product:?(%s) → %s. 제품 지도(config products)가 이 폴더를 이 제품으로 정한다.", mem.Project, scope),
			Who:    Who{Actor: ActorAutomation, Channel: ChannelDaily}, changeKind: ChangeMapMove})
		switch {
		case errors.Is(err, ErrAutoSkip):
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", mem.ID, err))
			continue
		}
		out = append(out, Moved{ID: mem.ID, Title: mem.Title, Folder: mem.Project, From: place.ScopeUnknown, To: scope, LedgerID: rep.ChangeID})
	}
	return out, errors.Join(errs...)
}

// mapMoveUndone says whether a move of memory id by the product map was reverted before: a map move line
// (ChangeMapMove) or, before schema 8, the automatic edit proposal the move was kept as.
func (s *Store) mapMoveUndone(id string) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE proposal_kind=? AND reverted_by<>'' AND targets LIKE ?`,
		ChangeMapMove, `%"`+id+`"%`).Scan(&n); err != nil || n > 0 {
		return n > 0, err
	}
	err := s.db.QueryRow(`SELECT COUNT(*) FROM proposals p JOIN ledger l ON l.proposal_id=p.id WHERE p.status=? AND p.kind=?
		AND p.title LIKE '제품 지도로 옮김:%' AND p.memory_ids LIKE ? AND l.reverted_by<>''`, StatusAuto, ProposalEdit, `%"`+id+`"%`).Scan(&n)
	return n > 0, err
}

// liveTopicIn says whether another live memory holds the topic in the scope.
func (s *Store) liveTopicIn(scope, topic, except string) bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM memories WHERE scope=? AND topic=? AND id<>? AND state='current'`, scope, topic, except).Scan(&n)
	return n > 0
}
