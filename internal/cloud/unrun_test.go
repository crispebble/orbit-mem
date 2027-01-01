package cloud

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 미리 본 파일을 만들지 못하는 동안의 쓰기를 본다. 지킬 것: 저장했다고 답한 쓰기는 쓴 차례와 쓴 값 그대로 서버에 남는다.

// shortAhead has a write give up on the file seen ahead soon.
func shortAhead(t *testing.T) {
	t.Helper()
	was := aheadWait
	aheadWait = 100 * time.Millisecond
	t.Cleanup(func() { aheadWait = was })
}

// holdAhead has another process hold the lock of the file seen ahead until undo.
func (s *sending) holdAhead() (undo func()) {
	s.t.Helper()
	unlock, err := s.d.holdAhead(time.Second)
	must(s.t, err)
	return unlock
}

// refuses is write of what the tools must not take now, for want, with no line left of it.
func (s *sending) refuses(in mcpserver.Sending, want error) {
	s.t.Helper()
	n := len(s.list())
	if out, err := s.write(in); !errors.Is(err, want) {
		s.t.Errorf("거절하지 않았다: %+v %v", out, err)
	}
	if got := len(s.list()); got != n {
		s.t.Errorf("오류로 답한 것이 목록에 남았다: %d줄에서 %d줄", n, got)
	}
}

func pinning(id, action string) mcpserver.Sending {
	return updating(mcpserver.UpdateIn{ID: id, Action: action})
}

// 못 돌린 앞의 변경은 이 컴퓨터가 읽는 것에 없다. 그 위에 고침을 받으면 앞의 변경 전의 글이 바탕이 되어, 되돌려 고친 것이 「바꾸지
// 않은 것」으로 읽히고 사라진다.
func TestOffline_아직_읽지_못하는_제_변경_위에는_고치지_못하고_앞의_것이_남는다(t *testing.T) {
	for name, block := range map[string]func(s *sending) func(){
		"잠금":  (*sending).holdAhead,
		"디스크": (*sending).noSpace,
	} {
		t.Run(name, func(t *testing.T) {
			shortAhead(t)
			s := newSending(t)
			save := func(in mcpserver.Sending) string {
				out, err := s.write(in)
				must(t, err)
				return out.Memory.ID
			}
			text, pin, other := save(ruling("하나", "처음 글")), save(ruling("둘", "핵심 글")), save(saving("다른 기억", ""))
			s.off()
			s.waits(saving("끊긴 것을 알게 한 사실", ""))
			must(t, os.Remove(s.aheadFile()))
			undo := block(s)
			s.waits(rewriting(text, "바꾼 글"))
			s.refuses(rewriting(text, "처음 글"), errUnread)
			s.waits(pinning(pin, "pin"))
			s.refuses(pinning(pin, "unpin"), errUnread)
			s.waits(rewriting(other, "다른 기억을 고친 글"))  // 다른 기억은 받는다
			s.refuses(saving("다른 기억", ""), errUnread) // 제목이 같아 그 기억을 고치는 저장이다
			made := s.waits(saving("새 기억", "")).Memory.ID
			s.refuses(rewriting(made, "새 기억을 고친 글"), errUnread)
			s.waits(saving("또 새 기억", ""))
			undo()
			s.on()
			s.done()
			for id, want := range map[string]string{text: "바꾼 글", pin: "핵심 글", other: "다른 기억을 고친 글", made: "새 기억"} {
				if m, splits := s.there(id); m.Body != want || m.Pinned != (id == pin) || splits != 0 {
					t.Errorf("%q, 핵심 %v, 갈라짐 %d", m.Body, m.Pinned, splits)
				}
			}
		})
	}
}

// 결과를 채운 뒤 파일을 가리키기 전에 꺼졌으면 줄은 결과를 갖고도 읽는 화면에는 없다.
func TestOffline_채워졌어도_읽는_화면에_없는_변경_위에는_고치지_못한다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	s.off()
	s.waits(saving("끊긴 것을 알게 한 사실", ""))
	s.queue(rewriting(was.Memory.ID, "바꾼 글"))
	aheadWait = time.Second
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopMaking {
			panic("꺼짐")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_ = x.refresh(t.Context())
	}()
	aheadWait = 100 * time.Millisecond
	if lines := s.list(); !lines[1].whole() || s.here(was.Memory.ID).Body != "처음 글" {
		t.Fatalf("채운 뒤 꺼지지 않았다: %+v", lines)
	}
	undo := s.holdAhead()
	s.refuses(rewriting(was.Memory.ID, "처음 글"), errUnread)
	undo()
	s.on()
	s.done()
	if m := s.serverMemory(was.Memory.ID); m.Body != "바꾼 글" {
		t.Errorf("%+v", m)
	}
}

// 바꾼 것이 없는 쓰기도 읽는 것에 op가 남아, 그 위의 고침을 막지 않는다.
func TestOffline_바꾼_것이_없는_제_쓰기_위에는_고친다(t *testing.T) {
	s := newSending(t)
	title, none := "규칙 제목의 처음 글", []mcpserver.UnlinkIn{{ID: "m-000000000000", Reason: "상관없다"}}
	idle := map[string]mcpserver.UpdateIn{"글": {}, "제목": {Title: &title}, "내림": {Action: "unpin"}, "올림": {Action: "pin"}, "연결 뗌": {Unlink: none}}
	ids := map[string]string{}
	for name := range idle {
		was, err := s.write(ruling(name, name+"의 처음 글"))
		must(t, err)
		ids[name] = was.Memory.ID
	}
	_, err := s.write(pinning(ids["올림"], "pin"))
	must(t, err)
	s.off()
	for name, in := range idle {
		if in.ID = ids[name]; name == "글" {
			s.waits(rewriting(in.ID, "글의 처음 글"))
		} else {
			s.waits(updating(in))
		}
	}
	shortAhead(t)
	undo := s.holdAhead()
	for name, id := range ids {
		if _, err := s.write(rewriting(id, "바꾼 글")); !errors.Is(err, ErrQueued) && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	undo()
	aheadWait = time.Second
	s.on()
	s.done()
	for name, id := range ids {
		if m, splits := s.there(id); m.Body != "바꾼 글" || splits != 0 {
			t.Errorf("%s: %q, 갈라짐 %d", name, m.Body, splits)
		}
	}
}

// 서버가 받아 사본에 담긴 제 변경은 목록에서 빠지지만, 새로 만들지 못한 옛 화면에는 아직 없다.
func TestOffline_목록에서_빠졌어도_옛_화면에_없는_제_변경_위에는_고치지_못한다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	s.off()
	first := s.waits(saving("늦게 갈 사실", ""))
	undo := s.holdAhead()
	s.waits(rewriting(was.Memory.ID, "바꾼 글"))
	s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
		if in.Memory != first.Memory.ID {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	})
	s.later()
	s.drain()
	if lines := s.list(); len(lines) != 1 || lines[0].Memory != first.Memory.ID || s.here(was.Memory.ID).Body != "처음 글" {
		t.Fatalf("옛 화면이 아니다: %+v", lines)
	}
	s.off()
	s.refuses(rewriting(was.Memory.ID, "처음 글"), errUnread)
	s.waits(saving("다른 사실", ""))
	undo()
	aheadWait = time.Second
	s.later()
	s.on()
	s.done()
	if m := s.serverMemory(was.Memory.ID); m.Body != "바꾼 글" {
		t.Errorf("%+v", m)
	}
}

// 줄이 되기 전에 꺼진 쓰기가 화면에 있으면, 그 글은 이 컴퓨터가 쓴 것도 서버의 것도 아니다.
func TestOffline_줄이_되지_못한_쓰기가_있는_화면을_바탕으로_삼지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	s.off()
	s.waits(saving("끊긴 것을 알게 한 사실", ""))
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopRan {
			panic("꺼짐")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = x.write(s.a, rewriting(was.Memory.ID, "줄이 되지 못한 글"))
	}()
	if got := s.here(was.Memory.ID).Body; got != "줄이 되지 못한 글" {
		t.Fatalf("화면에 없다: %q", got)
	}
	undo := s.holdAhead()
	s.waits(rewriting(was.Memory.ID, "줄이 되지 못한 글")) // 같은 글이라 바탕이 그 화면이면 바꾼 것이 없는 고침이다
	undo()
	lines := s.list()
	if got := lines[len(lines)-1].Seen[was.Memory.ID].Body; got != "처음 글" {
		t.Errorf("바탕 %q", got)
	}
	s.on()
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "줄이 되지 못한 글" || splits != 0 {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 쓰기를 돌리다 꺼진 파일이 남고, 그 뒤 사본이 움직였는데 파일을 새로 만들지 못한다. 그 사이에도 바탕을 아는 쓰기는 받는다.
func TestOffline_꺼진_파일_뒤에_사본이_움직여도_상관없는_쓰기는_받는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	half, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	theirs, err := s.write(ruling("둘", "둘의 처음 글"))
	must(t, err)
	must(t, o.sync())
	s.off()
	mine := s.waits(saving("기다리는 사실", ""))
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopRan {
			panic("꺼짐")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = x.write(s.a, rewriting(half.Memory.ID, "줄이 못 된 글"))
	}()
	s.ask(nil)
	_, err = o.write(rewriting(theirs.Memory.ID, "남의 글"))
	must(t, err)
	was := s.d.position()
	undo := s.holdAhead()
	_ = s.sync()
	if s.d.position() == was {
		t.Fatal("사본이 움직이지 않았다")
	}
	s.off()
	s.waits(saving("상관없는 새 저장", ""))
	s.waits(rewriting(theirs.Memory.ID, "이 컴퓨터의 글")) // 읽는 화면에는 남의 글이 없다
	s.refuses(rewriting(half.Memory.ID, "줄이 못 된 글 위의 글"), errNoAhead)
	undo()
	s.on()
	s.done()
	s.once("규칙 둘의 처음 글", "규칙 처음 글", "기다리는 사실", "상관없는 새 저장")
	if m := s.serverMemory(half.Memory.ID); m.Body != "처음 글" {
		t.Errorf("줄이 못 된 글이 적혔다: %q", m.Body)
	}
	if _, splits := s.there(theirs.Memory.ID); splits != 1 { // 본 적 없는 남의 글을 말없이 덮지 않는다
		t.Errorf("갈라짐 %d", splits)
	}
	if m := s.serverMemory(mine.Memory.ID); m.State != memory.StateCurrent {
		t.Errorf("%+v", m)
	}
}

// 바로 보내려다 끊긴 줄은 무엇을 남겼는지 아직 채우지 못했다. 그래도 그 뒤의 쓰기보다 먼저 나가야 한다.
func TestOffline_바로_보내려던_내림을_채우지_못해도_뒤의_올림보다_먼저_나간다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	var ids []string
	for _, name := range []string{"하나", "둘", "셋", "넷"} {
		in := ruling(name, name)
		args := in.Args.(mcpserver.SaveIn)
		args.Body += " " + strings.Repeat("가", 900)
		in.Args, in.Save.Body = args, args.Body
		out, err := s.write(in)
		must(t, err)
		ids = append(ids, out.Memory.ID)
	}
	for _, id := range ids[:3] {
		_, err := s.write(pinning(id, "pin"))
		must(t, err)
	}
	x := s.sender()
	x.pause = func(at stop) {
		if at == stopSending {
			panic("꺼짐")
		}
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = x.write(s.a, pinning(ids[0], "unpin"))
	}()
	if lines := s.list(StateWaiting); len(lines) != 1 || lines[0].whole() {
		t.Fatalf("채우지 못한 줄이 남지 않았다: %+v", lines)
	}
	undo := s.holdAhead()
	_, err := s.write(pinning(ids[3], "pin"))
	undo()
	must(t, err)
	if a, d := s.serverMemory(ids[0]), s.serverMemory(ids[3]); a.Pinned || !d.Pinned {
		t.Errorf("내린 것 %v, 올린 것 %v", a.Pinned, d.Pinned)
	}
}

// 못 돌린 채 받은 새 저장들은 채우기 전에 사본이 움직여도 서로를 남의 것으로 보지 않는다. 앞의 고침으로 제목이 같아진 것도 그렇다. 앞의 것이 이미 서버에 적혀 사본으로 돌아왔어도
// 같다.
func TestOffline_못_돌린_두_저장은_사본이_움직인_뒤에_채워도_갈라지지_않는다(t *testing.T) {
	again := func(title, body string) mcpserver.Sending {
		in := saving(title, "")
		args := in.Args.(mcpserver.SaveIn)
		args.Body, in.Save.Body, in.ArgsHash = body, body, body
		in.Args = args
		return in
	}
	title := "새 기억"
	for name, x := range map[string]struct {
		first, second mcpserver.Sending
		sent          bool
	}{
		"제 고침으로 제목이 같아진 남의 기억": {updating(mcpserver.UpdateIn{Title: &title}), again("새 기억", "뒤의 글"), false},
		"같은 제목, 둘 다 보내기 전":     {again("새 기억", "앞의 글"), again("새 기억", "뒤의 글"), false},
		"같은 주제, 앞의 것을 보낸 뒤":    {ruling("배포", "앞의 글"), ruling("배포", "뒤의 글"), true},
	} {
		t.Run(name, func(t *testing.T) {
			shortAhead(t)
			s := newSending(t)
			if edit, ok := x.first.Args.(mcpserver.UpdateIn); ok {
				was, err := s.beside("데스크톱").write(again("남의 기억", "앞의 글"))
				must(t, err)
				edit.ID = was.Memory.ID
				x.first.Args = edit
				must(t, s.sync())
			}
			s.off()
			s.waits(saving("끊긴 것을 알게 한 사실", ""))
			undo := s.holdAhead()
			first, second := s.waits(x.first), s.waits(x.second)
			s.save("그새 저장된 사실")
			if x.sent {
				var one string
				s.ask(func(w http.ResponseWriter, _ *http.Request, in cloudapi.WriteIn, serve func(http.ResponseWriter)) bool {
					if one == "" && in.Memory == first.Memory.ID {
						one = in.Op
					}
					if in.Op == one {
						serve(w)
					} else {
						w.WriteHeader(http.StatusBadGateway)
					}
					return true
				})
				s.later()
				s.drain()
				s.drain()
				if one == "" || len(s.list()) != 2 {
					t.Fatalf("앞의 것만 가지 않았다: %+v", s.list())
				}
			}
			must(t, s.sync())
			aheadWait = time.Second
			undo()
			s.later()
			s.on()
			s.done()
			if lost := s.lost(); len(lost) != 0 {
				t.Errorf("제 글끼리 갈라졌다: %q", lost)
			}
			if now, _ := currentTexts(t, at(s.server())); !now["뒤의 글"] || now["앞의 글"] || !s.inHistory(first.Memory.ID, "앞의 글") {
				t.Errorf("%v %s %s", now, first.Memory.ID, second.Memory.ID)
			}
		})
	}
}

// 못 만드는 동안에는 읽는 화면이 사본보다 옛것일 수 있다. 바탕의 자리는 그 화면의 것이다: 그 뒤에 받은 남의 글은 본 적이 없다.
func TestOffline_옛_화면을_보고_쓴_것은_그_뒤에_받은_남의_글을_덮지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	must(t, o.sync())
	s.alone()
	undo := s.holdAhead()
	_, err = o.write(rewriting(was.Memory.ID, "남이 고친 글"))
	must(t, err)
	theirs, err := o.write(ruling("둘", "남의 새 규칙"))
	must(t, err)
	must(t, s.sync())
	if got := s.here(was.Memory.ID).Body; got != "처음 글" {
		t.Fatalf("옛 화면이 아니다: %q", got)
	}
	s.waits(rewriting(was.Memory.ID, "내가 고친 글"))
	s.waits(ruling("둘", "내 새 규칙"))
	aheadWait = time.Second
	undo()
	s.on()
	s.done()
	if lost := s.lost(); !slices.Contains(lost, "남이 고친 글") || !slices.Contains(lost, "남의 새 규칙") {
		t.Errorf("표시 없이 덮었다: %q, %+v", lost, s.serverMemory(theirs.Memory.ID))
	}
}

// alone takes the server away from this computer only, with one line waiting.
func (s *sending) alone() {
	s.t.Helper()
	s.ask(func(w http.ResponseWriter, r *http.Request, _ cloudapi.WriteIn, _ func(http.ResponseWriter)) bool {
		if r.Header.Get("Authorization") != "Bearer "+s.a.Token {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	})
	s.waits(saving("끊긴 것을 알게 한 사실", ""))
}

// 바로 보내려다 끊긴 줄은 결과가 없다. 같은 기억을 다른 프로세스가 고치면 그 줄부터 채워 그 위에 돌리고, 채우지 못하면 거절한다.
func TestOffline_보내다_끊긴_고침_위의_고침도_쓴_차례와_값대로_남는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	s.queue(rewriting(was.Memory.ID, "바꾼 글"))
	s.off()
	undo := s.holdAhead()
	s.refuses(rewriting(was.Memory.ID, "처음 글"), errUnread)
	undo()
	aheadWait = time.Second
	s.waits(rewriting(was.Memory.ID, "처음 글"))
	s.on()
	s.done()
	if m, splits := s.there(was.Memory.ID); m.Body != "처음 글" || splits != 0 || !s.inHistory(was.Memory.ID, "바꾼 글") {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 서버는 핵심의 한도를 층마다 센다. 자리를 내준 줄이 자리를 얻은 줄보다 먼저 가야 한다.
func TestOffline_핵심이_가득_찬_채_내리고_올려도_쓴_차례로_나간다(t *testing.T) {
	c := computers(t, 0)[0]
	var ids []string
	for _, name := range []string{"규칙 A", "규칙 B", "규칙 C", "규칙 D"} {
		out, err := c.tools.Save(mcpserver.SaveIn{Kind: memory.KindRule, Title: name, Body: name + " " + strings.Repeat("가", 900), AppliesTo: "user",
			Source: mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: name}})
		must(t, err)
		ids = append(ids, out.Memory.ID)
	}
	pin := func(id, action string) {
		t.Helper()
		_, err := c.tools.Update(mcpserver.UpdateIn{ID: id, Action: action})
		must(t, err)
	}
	for _, id := range ids[:3] {
		pin(id, "pin")
	}
	c.unplug()
	pin(ids[0], "unpin") // 해 본 줄이라 다음에는 나중에 고른다
	pin(ids[3], "pin")
	line := c.list()[0]
	did, err := c.tools.Revert(mcpserver.RevertIn{Change: line.Op}) // 자리가 없어 다시 올리지 못한다. 그것도 핵심의 자리에 달린 결과다
	if lines := c.list(); err != nil || len(did.PinDropped) != 1 || !slices.Contains(lines[len(lines)-1].Touches, placeKey(c.salt(), "core", memory.ScopeGlobal)) {
		t.Errorf("%+v %v, %q", did.PinDropped, err, lines[len(lines)-1].Touches)
	}
	c.plug()
	c.done()
	if a, d := c.serverMemory(ids[0]), c.serverMemory(ids[3]); a.Pinned || !d.Pinned {
		t.Errorf("내린 것 %v, 올린 것 %v", a.Pinned, d.Pinned)
	}
}

// 핵심을 건드리는 줄은 같은 층끼리 겹치고, 핵심과 상관없는 줄은 겹치지 않는다.
func TestOffline_핵심을_바꾸는_줄만_같은_층에서_서로_겹친다(t *testing.T) {
	shop := func(topic, body string) mcpserver.Sending { return narrow(ruling(topic, body)) }
	s := newSending(t)
	save := func(in mcpserver.Sending, pin bool) string {
		out, err := s.write(in)
		must(t, err)
		if pin {
			_, err = s.write(pinning(out.Memory.ID, "pin"))
			must(t, err)
		}
		return out.Memory.ID
	}
	text, gone, _, down := save(ruling("글", "핵심 글"), true), save(ruling("치움", "치울 핵심"), true), save(ruling("대체", "대체될 핵심"), true), save(ruling("내림", "내릴 핵심"), true)
	up, moved, plain, linked := save(ruling("올림", "올릴 글"), false), save(ruling("층", "층을 옮길 핵심"), true), save(ruling("보통", "보통 글"), false), save(ruling("연결", "이을 핵심"), true)
	there := save(shop("제품", "제품의 핵심"), true)
	s.off()
	user, product := placeKey(s.salt(), "core", memory.ScopeGlobal), placeKey(s.salt(), "core", "product:shop")
	for _, x := range []struct {
		name string
		in   mcpserver.Sending
		want []string
	}{
		{"글", rewriting(text, "크기가 다른 핵심의 글"), []string{user}},
		{"올림", pinning(up, "pin"), []string{user}},
		{"내림", pinning(down, "unpin"), []string{user}},
		{"치움", updating(mcpserver.UpdateIn{ID: gone, Action: "remove"}), []string{user}},
		{"대체", ruling("대체", "대체한 글"), []string{user}},
		{"층", updating(mcpserver.UpdateIn{ID: moved, AppliesTo: "product:shop"}), []string{user, product}},
		{"제품", rewriting(there, "제품의 다른 핵심"), []string{product}},
		{"핵심이던 것을 되살림", updating(mcpserver.UpdateIn{ID: gone, Action: "restore", Version: 2}), []string{user}},
		{"보통 고침", rewriting(plain, "바꾼 보통 글"), nil},
		{"보통 저장", saving("보통 사실", ""), nil},
		{"핵심에 잇기", updating(mcpserver.UpdateIn{ID: plain, Link: []mcpserver.LinkIn{{ID: linked, Note: "함께 본다"}}}), nil},
	} {
		s.waits(x.in)
		lines := s.list()
		touches := lines[len(lines)-1].Touches
		for _, layer := range []string{user, product} {
			if slices.Contains(touches, layer) != slices.Contains(x.want, layer) {
				t.Errorf("%s: 층이 틀렸다", x.name)
			}
		}
	}
}

// 주제 없이 온 규칙에는 제목으로 주제를 짓고, 그 주제가 있으면 번호를 붙인다. 앞의 저장이 그 주제를 만들었으면 그 뒤에 가야 한다.
func TestOffline_제목으로_지은_주제도_쓴_차례대로_정해진다(t *testing.T) {
	for name, block := range map[string]func(s *sending) func(){
		"돌린 줄":   func(*sending) func() { return func() {} },
		"못 돌린 줄": (*sending).holdAhead,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.off()
			s.waits(saving("끊긴 것을 알게 한 사실", ""))
			shortAhead(t)
			if name == "돌린 줄" {
				aheadWait = time.Second
			}
			undo := block(s)
			bare := ruling("", "배포")
			args := bare.Args.(mcpserver.SaveIn)
			args.Title, bare.Save.Title = "배포", "배포"
			bare.Args = args
			first, second := s.waits(ruling("배포", "앞의 규칙")), s.waits(bare)
			lines := s.list()
			if a, b := lines[1], lines[2]; !(turnOf{touches: a.Touches}).overlaps(turnOf{touches: b.Touches}) {
				t.Errorf("겹치지 않는다: %q, %q", a.Touches, b.Touches)
			}
			undo()
			aheadWait = time.Second
			s.on()
			s.done()
			if a, b := s.serverMemory(first.Memory.ID), s.serverMemory(second.Memory.ID); a.State != memory.StateCurrent || b.State != memory.StateCurrent || b.Topic != "배포-2" {
				t.Errorf("%s %s, %s %s", a.State, a.Topic, b.State, b.Topic)
			}
		})
	}
}

// 목록이 차면 다음 저장은 오류이고 앞의 것은 그대로다. 한도와 같은 키를 먼저 보면 거절한 저장은 파일에 돌지 않는다. 그사이 찼으면
// 돌린 파일을 읽히지 않게 한다.
func TestOffline_목록이_차서_거절한_저장은_찾기에_나오지_않는다(t *testing.T) {
	fill := func(s *sending) {
		testtier.Heavy(s.t, "SQLite")
		w, err := s.d.OpenWaiting()
		must(s.t, err)
		defer w.Close()
		fillWaiting(s.t, w, s.a.Device, MaxWaiting-len(s.list()))
	}
	for name, before := range map[string]bool{"미리 찼을 때": true, "돌리는 사이에 찼을 때": false} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			s.off()
			s.waits(saving("앞의 사실", ""))
			line, x, ran := s.list()[0], s.sender(), false
			if before {
				fill(s)
			}
			was := aheadWait
			defer func() { aheadWait = was }()
			x.pause = func(at stop) {
				if at != stopRan {
					return
				}
				if ran = true; !before {
					fill(s)
				}
				aheadWait = 0 // 새로 만들 시간이 없다
			}
			if _, err := x.write(s.a, saving("넘치는 사실", "")); !errors.Is(err, ErrWaitingFull) {
				t.Errorf("%v", err)
			}
			if ran == before {
				t.Errorf("돌렸다: %v", ran)
			}
			if got := s.list(StateWaiting); len(got) != MaxWaiting || got[0].Op != line.Op {
				t.Errorf("%d줄", len(got))
			}
			if texts, _ := currentTexts(t, s.d.OpenView); texts["넘치는 사실"] || texts["앞의 사실"] != before {
				t.Errorf("%v", texts)
			}
			aheadWait = was
			must(t, s.sync())
			if texts, _ := currentTexts(t, s.d.OpenView); texts["넘치는 사실"] || !texts["앞의 사실"] {
				t.Errorf("다시 만든 뒤: %v", texts)
			}
		})
	}
}

// 줄은 남았는데 답을 만들지 못했으면 남았다고 말한다.
func TestOffline_답을_만들지_못해도_줄이_남았다고_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite, localhost 서버")
	shortAhead(t)
	s := newSending(t)
	s.off()
	x := s.sender()
	replica := s.d.DB()
	x.pause = func(at stop) {
		if at == stopAdded {
			for _, tail := range []string{"", "-wal", "-shm"} {
				_ = os.Rename(replica+tail, filepath.Join(t.TempDir(), "memory.db"+tail))
			}
		}
	}
	if _, err := x.write(s.a, saving("사실", "")); !errors.Is(err, ErrQueued) {
		t.Errorf("%v", err)
	}
	if got := s.list(StateWaiting); len(got) != 1 {
		t.Errorf("%+v", got)
	}
}

// 채우지 못한 까닭이 이 컴퓨터에 있으면 서버가 거절한 것이 아니다. 며칠이 지나도 줄은 남고, 풀리면 간다.
func TestOffline_이_컴퓨터가_채우지_못한_줄은_하루가_지나도_거절하지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	must(t, o.sync())
	s.queue(rewriting(was.Memory.ID, "내가 고친 글"))
	_, err = o.write(rewriting(was.Memory.ID, "남이 고친 글"))
	must(t, err)
	undo := s.noSpace()
	for range 3 {
		s.drain()
		if lines := s.list(); len(lines) != 1 || lines[0].State != StateWaiting || lines[0].FailingSince != 0 || lines[0].Unsure {
			t.Fatalf("%+v", lines)
		}
		s.now = s.now.Add(25 * time.Hour)
	}
	undo()
	aheadWait = time.Second
	s.done()
	if m, splits := s.there(was.Memory.ID); splits != 1 || m.Body != "내가 고친 글" && m.Body != "남이 고친 글" {
		t.Errorf("%q, 갈라짐 %d", m.Body, splits)
	}
}

// 잠금이 바쁜 것은 서버에서 바뀐 것과 다르다. 받은 쓰기는 목록에 남고, 풀리면 표시와 함께 적힌다.
func TestOffline_잠금이_바쁘면_서버에서_바뀌었다고_답하지_않는다(t *testing.T) {
	shortAhead(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	was, err := s.write(ruling("하나", "처음 글"))
	must(t, err)
	must(t, o.sync())
	_, err = o.write(rewriting(was.Memory.ID, "남이 고친 글"))
	must(t, err)
	undo := s.holdAhead()
	s.waits(rewriting(was.Memory.ID, "내가 고친 글"))
	undo()
	aheadWait = time.Second
	s.done()
	if _, splits := s.there(was.Memory.ID); splits != 1 || !s.inHistory(was.Memory.ID, "남이 고친 글") || !s.inHistory(was.Memory.ID, "내가 고친 글") {
		t.Errorf("갈라짐 %d", splits)
	}
}
