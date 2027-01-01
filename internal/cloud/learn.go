package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 배우는 정리의 보고도 저장처럼 보낼 목록을 지난다. 다른 것은 셋이다: 갈 수 있는 도구의 줄이 없을 때 나가고
// (pickLearn), 이 컴퓨터에서 미리 돌려 보지 않으며(ahead.go), 한 줄에 항목이 여럿이라 더 오래 기다린다. 줄 하나가 서버의 변경 하나다.

// How long a report of the cleanup waits for the server (tests shorten them): a line sent, and the call of the tool with what
// must go before it. The call ends before the minute in which a host may give a tool up: a report the host gave up comes again
// under another Op.
var (
	learnWait     = time.Minute
	learnCallWait = 50 * time.Second
)

// learnMax is how many bytes the items of one report may have: what a body holds beside them is small.
const learnMax = cloudapi.MaxBody - 4<<10

// sendWait is how long a send of q waits for the answer.
func sendWait(q Queued) time.Duration {
	if q.Kind == KindLearn {
		return learnWait
	}
	return lineWait
}

// learn has the server apply the items of a cleanup report: they are put in the list as one line and sent from there.
//
// 줄이 남아 있는 한 실패라고 답하지 않는다: 그 줄은 나중에 적용되고, 실패로 들은 정리는 같은 것을 다른 op로 다시 보고한다.
func (s sender) learn(a Account, in memory.LearnSending) (out memory.LearnSent, err error) {
	w, err := s.open()
	if err != nil {
		return out, err
	}
	defer w.Close()
	if err := s.takesWrites(a.Device); err != nil {
		return out, err
	}
	q, err := s.learnLine(a, in)
	if err != nil {
		return out, err
	}
	added, err := s.add(w, q)
	if err != nil {
		return out, err
	}
	if q = added.Line; w.away() {
		return memory.LearnSent{State: memory.LearnUnsent}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), learnCallWait)
	defer cancel()
	raw, err := s.finish(ctx, w, a, q, false)
	if errors.Is(err, ErrQueued) {
		if s.pause(stopGaveUp); s.readOnly(a) {
			if gone, _ := takeBack(w, q, mcpserver.ErrReadOnly); gone {
				return memory.LearnSent{ReadOnly: true}, nil
			}
		}
		// 기다림이 끝나는 사이에 다른 프로세스가 답을 들었을 수 있다. 거절됐으면 read가 줄을 거둔다.
		over, answer, heard := s.read(w, a.Device, q.Seq)
		if !over {
			return memory.LearnSent{State: memory.LearnUnsent}, nil
		}
		raw, err = answer, heard
	}
	if err == nil {
		var got cloudapi.LearnOut
		if json.Unmarshal(raw, &got) != nil {
			return memory.LearnSent{State: memory.LearnTaken}, nil
		}
		return memory.LearnSent{Result: got.LearnReportResult, Used: got.Used}, nil
	}
	now, there, lost := w.Get(q.Seq)
	switch {
	case errors.Is(err, ErrUnsure), errors.Is(err, ErrNotWaiting), errors.Is(err, ErrListGone), lost != nil, there && (now.State == StateSent || now.State == StateDone):
		return memory.LearnSent{State: memory.LearnTaken}, nil
	case there: // 기다리거나, 거절됐는데 거두지 못했다: 사람이 다시 보내게 하면 나간다
		return memory.LearnSent{State: memory.LearnUnsent}, nil
	case errors.Is(err, mcpserver.ErrReadOnly):
		return memory.LearnSent{ReadOnly: true}, nil
	}
	return out, err
}

// learnLine is the report in as a line of the list. Its Touches name every memory of the items, so that what deletes one for
// good holds the line back (sender.holding).
func (s sender) learnLine(a Account, in memory.LearnSending) (Queued, error) {
	q := Queued{Op: memory.NewID("l-"), Device: a.Device, Kind: KindLearn, MadeAt: s.now().UnixMilli(), At: s.position()}
	for _, one := range in.Items {
		q.Touches = append(append(q.Touches, one.Item.Names()...), one.Memory)
	}
	q.Touches = slices.DeleteFunc(append(q.Touches, q.Op), func(id string) bool { return id == "" })
	slices.Sort(q.Touches)
	q.Touches = slices.Compact(q.Touches)
	var err error
	q.Request, err = json.Marshal(in)
	return q, err
}

// itemsOf are the items of a line of the cleanup.
func itemsOf(q Queued) ([]memory.LearnSendItem, error) {
	var in memory.LearnSending
	err := json.Unmarshal(q.Request, &in)
	return in.Items, err
}

// bodyOf is the path and the body that send q, from a replica at at, at the time sent of this computer.
func bodyOf(q Queued, at memory.Position, sent int64) (path string, body any, err error) {
	if q.Kind == KindLearn {
		in := cloudapi.LearnIn{At: at, Op: q.Op, MadeAt: q.MadeAt, SentAt: sent}
		err := json.Unmarshal(q.Request, &in.LearnSending)
		return cloudapi.PathLearn, in, err
	}
	return cloudapi.PathWrite, cloudapi.WriteIn{Request: q.Request, Person: q.Person, At: at, Op: q.Op, Memory: q.Memory,
		MadeAt: q.MadeAt, SentAt: sent, Seen: q.Seen, Mine: q.Mine, Splits: q.Splits, Undoes: q.Undoes}, nil
}
