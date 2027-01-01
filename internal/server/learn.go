package server

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// learn applies the items of a learning cleanup of a device as one change, and answers as write does.
//
// 정리의 규칙은 모두 Store.ApplyLearn에 있다. 여기서는 기기가 보낸 것을 서버의 말로 옮기기만 한다: 때는 서버의 시계로, 폴더는 그
// 기기의 것으로, 한도는 한 번의 정리가 쓸 수 있는 만큼으로. 기기가 스스로 줄여 보냈다는 말은 믿지 않는다.
func (s *Server) learn(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.LearnIn
	if !read(w, r, &in) {
		return
	}
	if !soundLearn(in) {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
		return
	}
	late := &memory.Late{Op: in.Op, Made: in.MadeAt}
	var out cloudapi.LearnOut
	var herr *host.Error
	err := s.spaces.write(id, func(st *memory.Store) error {
		conn := memory.DeviceConnection(id.Device)
		at, err := learnMadeAt(st, conn, in)
		if err != nil {
			return err
		}
		now := st.Now
		late.Recorded = now
		st.Now, st.Late = func() time.Time { return time.UnixMilli(at) }, late
		st.RemovalRoom = s.spaces.removalRoom
		if out, err = applyLearn(st, in, conn, id.Device, now().UnixMilli()); err != nil {
			late.Err, herr = err, &host.Error{Code: host.CodeTool, Message: err.Error(), Name: cloudapi.LearnName}
		}
		return nil
	})
	if notTaken(err) {
		s.fail(w, err)
		return
	}
	s.answerLate(w, r, id, in.At, s.written(id, cloudapi.LearnName, late, host.CallOut{Name: cloudapi.LearnName, Result: out}, herr, err))
}

// learnMadeAt is when the report in was made (memory.Store.LateAt), for all the memories its items name or make.
func learnMadeAt(st *memory.Store, connection string, in cloudapi.LearnIn) (int64, error) {
	about := &memory.Late{Made: in.MadeAt, Seen: map[string]memory.Basis{}}
	for _, one := range in.Items {
		for _, name := range append(one.Item.Names(), one.Memory) {
			about.Seen[name] = memory.Basis{}
		}
	}
	return st.LateAt(connection, in.SentAt, about)
}

// applyLearn is Store.ApplyLearn for the report in of device. now is the server's clock, as st.Now is when the report was made.
func applyLearn(st *memory.Store, in cloudapi.LearnIn, connection, device string, now int64) (cloudapi.LearnOut, error) {
	o := memory.LearnApply{Run: in.Run, Connection: connection, Since: in.Since,
		Changes: min(max(in.Changes, 0), memory.LearnMaxChangedMemories), CoreDown: min(max(in.CoreDown, 0), memory.LearnMaxCoreDown)}
	if o.Since.Epoch == "" { // ApplyLearn은 자리가 없으면 견주지 않는다. 여기서는 모르는 자리다: 있던 기억은 모두 그 뒤에 바뀌었을 수 있다
		o.Since.Epoch = "?"
	}
	sent := in.Items[:min(len(in.Items), memory.LearnMaxItems)]
	said := map[[2]string]int64{}
	items := make([]memory.LearnItem, len(sent))
	for i, one := range sent {
		items[i] = learnItemOf(one.Item, device)
		o.Memories = append(o.Memories, one.Memory)
		if one.EvidenceAt > 0 {
			key := [2]string{one.Item.Host, one.Item.Session}
			at := memory.MadeAt(now, in.SentAt, one.EvidenceAt, nil)
			if had, ok := said[key]; ok { // 한 세션의 때는 하나다. 다르게 왔으면 이른 쪽이 안전하다
				at = min(at, had)
			}
			said[key] = at
		}
	}
	o.Evidence = func(host, session string) int64 { return said[[2]string{host, session}] }
	res, used, err := st.ApplyLearn(items, o)
	for i := len(sent); i < len(in.Items) && err == nil && !res.Already; i++ {
		res.Items = append(res.Items, memory.LearnItemResult{Index: i, Kind: in.Items[i].Item.Kind, Reason: memory.LearnRejectOverLimit})
	}
	return cloudapi.LearnOut{LearnReportResult: res, Used: used}, err
}

// learnItemOf is an item of device as the space names things: a folder is one of the device. One whose host or session is too
// long to keep, or holds a secret, is left with nothing but its kind, and is refused alone.
func learnItemOf(it memory.LearnItem, device string) memory.LearnItem {
	from := it.Host + ":" + it.Session // 출처에 이 꼴로 남는다
	if len(it.Host) > longestName || len(it.Session) > longestName || memory.MaskSecrets(from) != from {
		return memory.LearnItem{Kind: it.Kind}
	}
	if scope, ok := place.ScopeOf(strings.TrimSpace(it.AppliesTo)); ok {
		scope, _ = place.ToDevice(scope, "", device)
		it.AppliesTo = place.AppliesTo(scope)
	}
	return it
}

// soundLearn says whether in has what every report has, in the right form (soundWrite).
func soundLearn(in cloudapi.LearnIn) bool {
	if !memory.ValidOp(in.Op) || in.MadeAt <= 0 || in.SentAt <= 0 || !memory.ValidLearnRun(in.Run) || len(in.Items) == 0 {
		return false
	}
	made := map[string]bool{}
	for _, one := range in.Items {
		if one.Memory != "" && (!newMemoryForm.MatchString(one.Memory) || made[one.Memory]) || one.EvidenceAt < 0 {
			return false
		}
		made[one.Memory] = true
		if slices.ContainsFunc(one.Item.Names(), func(id string) bool { return !memory.ValidMemoryID(id) }) {
			return false
		}
	}
	return true
}
