package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// writeWait is how long one try of a write waits for its answer (tests shorten it).
var writeWait = 10 * time.Second

// write posts a write and says, when it fails for want of an answer, whether the server can have done it.
func (c Client) write(path string, in, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	var reached atomic.Bool // 이어진 다음에 끊기면 서버가 받았을 수 있다
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { reached.Store(true) }})
	err := c.do(ctx, http.MethodPost, path, in, out)
	if !errors.Is(err, ErrUnreachable) {
		return err
	}
	if reached.Load() {
		return i18n.Errorf("cloud.err.unreachable_why", ErrUnsure, err)
	}
	return i18n.Errorf("cloud.err.unreachable_why", ErrNotSent, err)
}

// Call runs one memory tool in the account's space.
func (c Client) Call(in cloudapi.CallIn) (out cloudapi.CallOut, err error) {
	return out, c.write(cloudapi.PathCall, in, &out)
}

// Forget deletes memories of the account's space for good.
func (c Client) Forget(in cloudapi.ForgetIn) (out cloudapi.ForgetOut, err error) {
	return out, c.write(cloudapi.PathForget, in, &out)
}

// Space is the account's space for the tools and the recall, false on a device that is not connected. products is the
// device's product map: a session's folder is left to the space by the product it belongs to.
func (d Dir) Space(products func() place.Map) (mcpserver.Cloud, bool) {
	a, ok, err := d.Account()
	if err == nil && !ok {
		return mcpserver.Cloud{}, false
	}
	out := mcpserver.Cloud{DB: d.DB(), Device: a.Device, Name: a.URL, Broken: err}
	choice, err := d.Choice()
	if out.Broken == nil {
		out.Broken = err
	}
	if out.Broken != nil {
		return out, true
	}
	takes := func(c *mcpserver.Cloud, chosen Choice) {
		c.Takes = chosen.Takes
		// 배우기 정리는 마지막으로 안 권한을 따르고 묻지 않는다: 훅이 부르는 길이라 네트워크를 기다리지 않는다. 권한이 올랐으면
		// 다음 저장이나 받기가 알려 주고, 그때부터 고른 폴더를 건너뛴다.
		c.LearnSkips = func(scope string) bool {
			return chosen.Takes(scope) || chosen.Takes("product:"+place.In(place.Folder{Scope: scope, Machine: place.ThisMachine()}, products()).Product())
		}
	}
	if out.ReadOnly = d.readOnly(a); out.ReadOnly { // 고른 것은 파일에 두고, 읽기 전용인 동안에는 아무것도 서버에 두지 않는다
		takes(&out, Choice{})
		out.Confirm = func() (mcpserver.Cloud, bool) {
			if d.confirm(a) {
				return out, false
			}
			now := out
			now.ReadOnly, now.Confirm = false, nil
			takes(&now, choice)
			return now, true
		}
	} else {
		takes(&out, choice)
	}
	out.Sent = func(key string) error { return d.sent(a.Device, key) }
	out.Send = func(in mcpserver.Sending) (json.RawMessage, error) { return d.send(a, in) }
	out.Sync = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), writeWait)
		defer cancel()
		_, err := d.Sync(ctx, writeWait)
		return err
	}
	return out, true
}

// send runs a write tool in the space and takes over what it changed.
func (d Dir) send(a Account, in mcpserver.Sending) (json.RawMessage, error) {
	req, err := request(in)
	if err != nil {
		return nil, err
	}
	at := d.position()
	call := cloudapi.CallIn{Request: req, Person: in.Person, At: at}
	known := false     // 앞선 부름에서 서버에 적혔거나 적혔을 수 있는 키
	if in.Repeatable { // 보내기 전에 적는다: 답을 기다리다 죽어도 모르는 키로 남는다
		if err := d.setSent(a.Device, in.Key, func(was *sentKey) *sentKey {
			if known = was != nil; known {
				return was
			}
			return &sentKey{}
		}); err != nil {
			return nil, err
		}
	}
	out, err := d.Client(a).Call(call)
	lost := errors.Is(err, ErrUnsure) // 첫 시도의 답을 받지 못했다
	refused := errors.Is(err, mcpserver.ErrReadOnly)
	if in.Key != "" && lost { // 같은 키는 한 번만 적용된다
		out, err = d.Client(a).Call(call)
		switch {
		case errors.Is(err, ErrNotSent): // 처음 것이 닿았을 수 있다
			err = i18n.Errorf("cloud.err.unreachable_why", ErrUnsure, err)
		case errors.Is(err, mcpserver.ErrReadOnly): // 그 뒤에 읽기 전용이 됐다. 이 거절을 싸지 않는다: 싸면 이 기기에 또 적는다
			refused, err = true, ErrUnsure
		}
	}
	if refused && (lost || known) { // 서버는 답한다: 적혔는지 볼 수 있게 사본을 맞춘다. 받는 중인 프로세스는 기다리지 않는다
		ctx, cancel := context.WithTimeout(context.Background(), writeWait)
		defer cancel()
		_, _ = d.Sync(ctx, 0)
	}
	if in.Repeatable {
		saved := err == nil && out.Error == nil
		// 적혔을 수 있는 실패: 답이 없거나, 서버 안의 오류이거나, 알아볼 수 없는 답이다
		unknown := lost || errors.Is(err, ErrUnsure) || errors.Is(err, ErrServer) || errors.Is(err, ErrNotServer) || out.Error != nil && out.Error.MayHaveApplied
		_ = d.setSent(a.Device, in.Key, func(was *sentKey) *sentKey { // 적지 못하면 모르는 키로 남는다
			switch {
			case saved:
				return &sentKey{Saved: true}
			case unknown || known:
				return was
			}
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	d.take(out.Changes)
	if e := out.Error; e != nil {
		if e.MayHaveApplied {
			return nil, ErrUnsure
		}
		return nil, e
	}
	var res struct {
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(out.Result, &res) != nil || len(res.Result) == 0 {
		return nil, ErrNotServer
	}
	return res.Result, nil
}

// request is in as a call of host contract 3.
func request(in mcpserver.Sending) (json.RawMessage, error) {
	args, err := json.Marshal(in.Args)
	if err != nil {
		return nil, err
	}
	req := host.Request{Contract: host.Contract, Name: in.Name, Args: args, Host: in.Host, Session: in.Session, IdempotencyKey: in.Key}
	if in.Trust != "" {
		req.Trust, _ = json.Marshal(in.Trust)
	}
	if in.Folder != nil {
		req.Where, _ = json.Marshal(host.WhereOf(*in.Folder))
	}
	if e := in.Evidence; e != nil {
		req.Evidence, _ = json.Marshal(host.Evidence{Rechecked: e.Rechecked, Hash: e.Hash})
	}
	return json.Marshal(req)
}

// Forget deletes memories of the space for good.
func (d Dir) Forget(ids []string, reason, quote string) (cloudapi.ForgetOut, error) {
	a, ok, err := d.Account()
	if err != nil || !ok {
		return cloudapi.ForgetOut{}, err
	}
	out, err := d.Client(a).Forget(cloudapi.ForgetIn{IDs: ids, Reason: memory.MaskSecrets(reason), Quote: memory.MaskSecrets(quote), At: d.position()})
	if err == nil {
		d.take(out.Changes)
	}
	return out, err
}

// position is where the replica is; the zero Position, from which the server starts over, when there is none.
func (d Dir) position() memory.Position {
	s, info, err := memory.OpenRead(d.DB())
	if err != nil {
		return memory.Position{}
	}
	defer s.Close()
	if info.State != memory.SchemaOK {
		return memory.Position{}
	}
	at, _ := s.ReplicaPosition()
	return at
}

// take puts the changes a write came back with into the replica. What does not fit, or is only the first of many, is
// left to a sync. The write stands whatever happens here: a later sync brings it.
func (d Dir) take(c *memory.Changes) {
	if c != nil {
		if s, err := memory.Open(d.DB()); err == nil {
			err = s.ApplyChanges(*c)
			s.Close()
			if err == nil && !c.More {
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), writeWait)
	defer cancel()
	_, _ = d.Sync(ctx, 0)
}
