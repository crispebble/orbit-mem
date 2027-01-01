package memory

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/place"
)

// 서버에 이어진 컴퓨터의 정리 보고. 기억 하나는 이 DB나 서버 한 곳에만 있으므로, 항목은 저마다 그 기억이 있는 곳에서 적용된다. 이
// 파일은 서버를 모른다: 사본에 무엇이 있는지와 보내는 법은 LearnOptions의 함수가 안다. 서버도 같은 ApplyLearn으로 적용한다.
//
// 늘 참이어야 하는 것:
//   - 항목은 많아야 한 곳에 한 번 적용된다. 서버에 맡긴 것의 결과를 모르면 이 DB에 대신 적지 않고, 다시 보고하지 말라고 답한다.
//   - 두 곳을 합쳐 한도를 지킨다. 서버의 몫은 보내기 전에 잡고, 얼마나 썼는지 들은 때에만 나머지를 돌려받는다.
//   - 이 컴퓨터를 떠나는 것은 그 종류가 쓰는 칸뿐이고, 여기서 거르고 가린 뒤다(learnOutbound).

// Values of LearnItemResult.State.
const (
	LearnUnsent = "unsent" // 아직 보내지 못했다. 이 컴퓨터가 이어지면 보낸다
	LearnTaken  = "taken"  // 서버가 이미 받았거나 받았을 수 있는데, 항목마다의 결과는 듣지 못했다
)

// LearnSending is the part of a report that the server applies: what LearnApply says and the items. Its JSON is what is sent.
type LearnSending struct {
	Run   string          `json:"run"`
	Since Position        `json:"since"`
	Items []LearnSendItem `json:"items"`
	// Changes and CoreDown are what is left of the limits of the run, held for this bundle.
	Changes  int `json:"changes"`
	CoreDown int `json:"coreDown"`
}

// LearnSendItem is an item for the server. Memory is the id of the memory it makes, when it makes one. EvidenceAt is when the
// last words of the session it names were said, on this computer's clock: 0 when that is not known.
type LearnSendItem struct {
	Item       LearnItem `json:"item"`
	Memory     string    `json:"memory,omitempty"`
	EvidenceAt int64     `json:"evidenceAt,omitempty"`
}

// LearnSent is what became of a LearnSending: the server's Result, with what it Used of the limits; or State, when the result is
// not known; or ReadOnly, when the server does not let this connection write, and nothing was applied or kept.
type LearnSent struct {
	Result   LearnReportResult
	Used     LearnUsed
	State    string
	ReadOnly bool
}

var learnRunForm = regexp.MustCompile(`^lr-[0-9a-f]{12}$`)

// ValidLearnRun tells whether id has the form of the id of a cleanup run.
func ValidLearnRun(id string) bool { return learnRunForm.MatchString(id) }

// Names are the ids of the memories the item names, as far as its kind uses them.
func (it LearnItem) Names() []string {
	ids := []string{it.MemoryID}
	switch it.Kind {
	case LearnAdd, LearnCorrection:
		return nil
	case LearnMerge:
		ids = append(ids, it.Absorb...)
	case LearnLink:
		ids = append(ids, it.OtherID)
	}
	return slices.DeleteFunc(ids, func(id string) bool { return id == "" })
}

// Makes says whether the item makes a memory of its own.
func (it LearnItem) Makes() bool { return it.Kind == LearnAdd || it.Kind == LearnSupersede }

// learnWhere says whether the memories of the item are the server's, and with a reason that they are not in one place. An item
// with a memory that is nowhere is this DB's to refuse, as one that is not sound is.
func (s *Store) learnWhere(it LearnItem, o LearnOptions) (there bool, reason string) {
	if it.Kind == LearnAdd {
		scope, ok := place.ScopeOf(strings.TrimSpace(it.AppliesTo))
		return ok && o.Takes != nil && o.Takes(scope), ""
	}
	if o.InSpace == nil || !learnSound(it) {
		return false, ""
	}
	names, far, near := it.Names(), 0, 0
	for _, id := range names {
		if _, err := s.Get(id); err == nil {
			near++
		} else if o.InSpace(id) {
			far++
		}
	}
	if far > 0 && near > 0 {
		return false, LearnRejectOtherSpace
	}
	return far == len(names), ""
}

// learnOutbound is the item as it leaves this computer: only the fields its kind uses, with the secrets of the quote and the
// note hidden. The error is the one this DB gives for an item it would refuse without looking at a memory (learnApplyReason).
func learnOutbound(it LearnItem) (LearnItem, error) {
	if !learnSound(it) {
		return LearnItem{}, fmt.Errorf("%w: a field is missing", ErrInvalid)
	}
	out := LearnItem{Kind: it.Kind, MemoryID: it.MemoryID, Host: it.Host, Session: it.Session}
	if it.Kind == LearnLink { // 가리기 전에 본다: 연결의 쪽지는 비밀 값이 있으면 거절되는 글이다
		if err := ScreenEntry([]string{it.Note}, nil); err != nil {
			return LearnItem{}, err
		}
	}
	out.Note = ClipRunes(MaskSecrets(it.Note), 300)
	switch it.Kind {
	case LearnAdd, LearnSupersede:
		in, _ := learnSaveInput(it, LearnApply{}.who())
		out.MemoryKind, out.Title, out.Body, out.AppliesTo = it.MemoryKind, it.Title, it.Body, it.AppliesTo
		out.Topic, out.Tags, out.Aliases, out.Quote = it.Topic, it.Tags, it.Aliases, in.Source.Excerpt
		if it.Kind == LearnAdd {
			out.MemoryID = ""
		}
		_, err := learnPrepare(&in)
		return out, err
	case LearnEdit:
		out.MemoryKind, out.Title, out.Body, out.AppliesTo, out.Topic, out.Tags = it.MemoryKind, it.Title, it.Body, it.AppliesTo, it.Topic, it.Tags
	case LearnMerge:
		out.Absorb = it.Absorb
	case LearnTopic:
		out.Topic = it.Topic
	case LearnLink:
		out.OtherID = it.OtherID
	case LearnResolve:
		out.Split, out.Keep, out.Title, out.Body = it.Split, it.Keep, it.Title, it.Body
	}
	return out, cmp.Or(ScreenShape(strings.TrimSpace(out.Title), out.Body, false), ScreenEntry(append([]string{out.Title, out.Body, out.Topic}, out.Tags...), nil))
}

// learnSpaceBatch has the server apply the items idx of items, with what this DB's items left of the run's limits; results[i]
// gets each item's outcome. notice is LearnReportResult.Notice.
func (s *Store) learnSpaceBatch(r learnRun, items []LearnItem, idx []int, o LearnOptions, results []LearnItemResult) (notice string, err error) {
	if len(idx) == 0 {
		return "", nil
	}
	reject := func(i int, reason, detail string) {
		results[i].Reason, results[i].Detail = reason, cmp.Or(detail, learnReasonText(reason))
	}
	in := LearnSending{Run: r.id, Since: learnReadAt(r.counts).Space}
	mine := make([]LearnItem, len(idx))
	for k, i := range idx {
		mine[k] = items[i]
	}
	said := LearnApply{Evidence: s.lastWordAt(r, o)}.saidAt(mine)
	var sent []int       // 보내는 항목의 자리
	var bare []LearnItem // 그 항목
	size := len("[]")
	for k, i := range idx {
		it, err := learnOutbound(items[i])
		switch {
		case o.Send == nil:
			reject(i, LearnRejectReadOnly, "")
			continue
		case err != nil:
			reject(i, learnApplyReason(err), "")
			continue
		case in.Since.Epoch == "" && it.Kind != LearnAdd: // 재료 뒤에 남이 바꾼 것인지 서버가 가릴 수 없다
			reject(i, LearnRejectStale, "")
			continue
		}
		one := LearnSendItem{Item: it, EvidenceAt: said[k]}
		if it.Makes() {
			one.Memory = NewID("m-")
		}
		raw, err := json.Marshal(one)
		if err != nil {
			return "", err
		}
		if o.SendMax > 0 && size+len(raw)+1 > o.SendMax {
			reject(i, LearnRejectTooLarge, "")
			continue
		}
		size += len(raw) + 1
		in.Items, sent, bare = append(in.Items, one), append(sent, i), append(bare, it)
	}
	if len(sent) == 0 {
		return "", nil
	}
	share, err := s.learnReserve(r.id, learnMostChanges(bare...))
	if err != nil {
		return "", err
	}
	in.Changes, in.CoreDown = share.Changes, share.CoreDown
	out, err := o.Send(in)
	if err != nil || out.ReadOnly {
		if back := s.learnGiveBack(r.id, share); back != nil {
			return "", back
		}
		var here []int
		for _, i := range sent {
			switch {
			case err != nil:
				reject(i, LearnRejectFailed, ClipRunes(err.Error(), learnDetailRunes))
			case items[i].Kind == LearnAdd: // 저장 도구처럼 이 컴퓨터에 둔다
				here = append(here, i)
			default:
				reject(i, LearnRejectReadOnly, "")
			}
		}
		return "", s.learnApplyBatch(r, items, here, o, results)
	}
	if out.State == "" && (out.Result.Already || len(out.Result.Items) != len(sent)) {
		out.State = LearnTaken
	}
	if out.State != "" { // 얼마나 바꿨는지 모르니 잡은 몫은 쓴 것이다
		for _, i := range sent {
			results[i].State = out.State
		}
		if out.State == LearnUnsent {
			return i18n.T("learn.notice.unsent"), nil
		}
		return i18n.T("learn.notice.taken"), nil
	}
	for k, i := range sent {
		one := out.Result.Items[k]
		one.Index, one.Kind = i, items[i].Kind
		results[i] = one
	}
	// 서버가 준 것보다 많이 썼다고 해도 음수를 돌려주지 않는다
	return "", s.learnGiveBack(r.id, LearnUsed{Changes: max(0, share.Changes-out.Used.Changes), CoreDown: max(0, share.CoreDown-out.Used.CoreDown)})
}
