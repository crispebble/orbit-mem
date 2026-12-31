package cloud

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 갈라진 기억과 아직 보내지 않은 기억이 세션에 어떻게 보이는지를 본다.

// desk is one computer's own memories beside the replica of sending, as its hooks and tools read them.
type desk struct {
	*sending
	local string
	cfg   config.Config
}

func deskOf(s *sending) *desk {
	testtier.Heavy(s.t, "SQLite")
	cfg := config.Default()
	path := filepath.Join(s.t.TempDir(), "memory.db")
	st, err := memory.Open(path)
	must(s.t, err)
	must(s.t, st.Close())
	return &desk{sending: s, local: path, cfg: cfg}
}

// hook runs f with the computer's own memories and what it reads of the space.
func (c *desk) hook(f func(local *memory.Store, cloud *inject.Cloud)) {
	c.t.Helper()
	testtier.Heavy(c.t, "SQLite")
	local, err := memory.Open(c.local)
	must(c.t, err)
	defer local.Close()
	view, _, err := c.d.OpenView()
	must(c.t, err)
	defer view.Close()
	f(local, &inject.Cloud{Store: view})
}

// start is a session start of session on host.
func (c *desk) start(host, session string) (text string) {
	c.t.Helper()
	c.hook(func(local *memory.Store, cloud *inject.Cloud) {
		in := inject.SessionBundles(local, cloud, false, c.cfg, place.Folder{}, host, session, nil)
		inject.RecordShown(local, host, session, in)
		inject.RecordCloud(*cloud, host, session, in)
		text = in.Text
	})
	return text
}

// ask is a request of session.
func (c *desk) ask(session, prompt string) (text string) {
	c.t.Helper()
	c.hook(func(local *memory.Store, cloud *inject.Cloud) {
		in := inject.PromptInjectionFor(local, c.cfg, place.Folder{}, prompt, "claude", session, inject.Options{Cloud: cloud})
		inject.RecordShown(local, "claude", session, in)
		inject.RecordCloud(*cloud, "claude", session, in)
		text = in.Text
	})
	return text
}

// tools are memory_find and memory_get of the computer.
func (c *desk) tools(f func(t mcpserver.Tools)) {
	c.t.Helper()
	testtier.Heavy(c.t, "SQLite")
	local, err := memory.Open(c.local)
	must(c.t, err)
	defer local.Close()
	f(mcpserver.NewTools(local, mcpserver.Options{Cloud: func() (mcpserver.Cloud, bool) {
		return mcpserver.Cloud{DB: c.d.DB(), Open: c.d.OpenView, Device: c.a.Device}, true
	}}))
}

func (c *desk) read(id string) (v mcpserver.MemoryView) {
	c.t.Helper()
	c.tools(func(t mcpserver.Tools) {
		out, err := t.Get(mcpserver.GetIn{IDs: []string{id}})
		must(c.t, err)
		v = out.Items[0]
	})
	return v
}

func (c *desk) find(query string) (items []mcpserver.FindItem) {
	c.t.Helper()
	c.tools(func(t mcpserver.Tools) {
		out, err := t.Find(mcpserver.FindIn{Query: query})
		must(c.t, err)
		items = out.Items
	})
	return items
}

func korean(t *testing.T) {
	t.Helper()
	was := i18n.Current()
	i18n.Set(i18n.KO)
	t.Cleanup(func() { i18n.Set(was) })
}

// split has two computers change the text of one fact, a first having read only the old one.
func split(t *testing.T) (a, b *desk, id string) {
	t.Helper()
	s := newSending(t)
	was, err := s.write(saving("배포 시간", ""))
	must(t, err)
	o := s.beside("데스크톱")
	_, err = o.write(rewriting(was.Memory.ID, "남의 배포 시간"))
	must(t, err)
	s.now = s.now.Add(2e9)
	_, err = s.write(inSession("writer", rewriting(was.Memory.ID, "내 배포 시간")))
	must(t, err)
	must(t, s.sync())
	must(t, o.sync())
	if got := s.lost(); len(got) != 1 {
		t.Fatalf("갈라지지 않았다: %q", got)
	}
	return deskOf(s), deskOf(o), was.Memory.ID
}

const splitWords = "「배포 시간」 기억을 두 컴퓨터가 다르게 고쳤습니다"

func TestShown_갈라짐_한_줄은_다음_세션_시작에_컴퓨터마다_한_번만_나온다(t *testing.T) {
	korean(t)
	a, b, _ := split(t)
	first := a.start("claude", "next")
	if strings.Count(first, splitWords) != 1 || !strings.Contains(first, "곧 합칩니다") || !strings.Contains(first, "나중 글(") {
		t.Fatalf("갈라진 글을 쓴 컴퓨터의 다음 세션:\n%s", first)
	}
	if !strings.Contains(first, "— l-") {
		t.Errorf("되돌릴 변경 id가 없다:\n%s", first)
	}
	if again := a.start("claude", "next"); again != first {
		t.Errorf("이어 연 세션은 같은 글이다:\n%s", again)
	}
	if got := a.start("claude", "second"); strings.Contains(got, splitWords) {
		t.Errorf("같은 컴퓨터의 두 번째 세션:\n%s", got)
	}
	if got := b.start("claude", "other"); strings.Count(got, splitWords) != 1 {
		t.Errorf("다른 컴퓨터:\n%s", got)
	}
	if got := b.start("claude", "other2"); strings.Contains(got, splitWords) {
		t.Errorf("다른 컴퓨터의 두 번째 세션:\n%s", got)
	}
}

func TestShown_정리가_돌지_않는_컴퓨터는_곧_합친다고_하지_않는다(t *testing.T) {
	korean(t)
	for name, set := range map[string]func(c *desk) string{
		"자동 정리를 끔":            func(c *desk) string { c.cfg.AutoLearn = false; return "claude" },
		"Claude Code가 아닌 호스트": func(*desk) string { return "codex" },
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _ := split(t)
			got := a.start(set(a), "next")
			if !strings.Contains(got, splitWords) || strings.Contains(got, "곧 합칩니다") || !strings.Contains(got, "두 글을 함께 보여 줍니다") {
				t.Errorf("%s", got)
			}
		})
	}
}

func TestShown_닫힌_표시는_알린_목록에서_빠진다(t *testing.T) {
	korean(t)
	a, _, id := split(t)
	a.start("claude", "next")
	told := func() (v string) {
		a.hook(func(_ *memory.Store, cloud *inject.Cloud) { v = cloud.Store.StateMeta("split.told") })
		return v
	}
	if !strings.Contains(told(), "f-") {
		t.Fatalf("알린 표시가 없다: %q", told())
	}
	_, err := a.write(rewriting(id, "둘을 합친 글"))
	must(t, err)
	must(t, a.sync())
	if len(a.lost()) != 0 {
		t.Fatalf("표시가 닫히지 않았다: %q", a.lost())
	}
	if got := a.start("claude", "after"); strings.Contains(got, splitWords) {
		t.Errorf("닫힌 갈라짐을 말했다:\n%s", got)
	}
	if strings.Contains(told(), "f-") {
		t.Errorf("닫힌 id가 남았다: %q", told())
	}
}

func TestShown_갈라진_기억은_읽기에_두_글이_찾기에_표시가_나온다(t *testing.T) {
	korean(t)
	a, b, id := split(t)
	for name, c := range map[string]*desk{"쓴 컴퓨터": a, "다른 컴퓨터": b} {
		v := c.read(id)
		if v.Body != "내 배포 시간" || v.Split == nil || len(v.Split.Others) != 1 {
			t.Fatalf("%s: %+v", name, v)
		}
		other := v.Split.Others[0]
		if other.Body != "남의 배포 시간" || other.At == 0 || v.Split.Current.At == 0 || other.At > v.Split.Current.At {
			t.Errorf("%s: 지금 %+v, 밀린 %+v", name, v.Split.Current, other)
		}
		if other.From == "" || v.Split.Current.From == "" || other.From == v.Split.Current.From {
			t.Errorf("%s: 연결 지금 %q, 밀린 %q", name, v.Split.Current.From, other.From)
		}
		found := c.find("배포 시간")
		if len(found) != 1 || found[0].Split != "갈라짐: 다른 글이 있음" {
			t.Errorf("%s: %+v", name, found)
		}
		if got := c.ask("s-"+name, "배포 시간은 언제인가요"); !strings.Contains(got, "갈라짐: 다른 글이 있음") || strings.Contains(got, "남의 배포 시간") {
			t.Errorf("%s의 회상:\n%s", name, got)
		}
	}
	if v := a.read(id); !strings.HasPrefix(v.Split.Current.From, "이 컴퓨터") || !strings.HasPrefix(v.Split.Others[0].From, "다른 컴퓨터") {
		t.Errorf("지금 %q, 밀린 %q", v.Split.Current.From, v.Split.Others[0].From)
	}
}

func TestShown_공통_글이_없는_갈라짐도_읽기에_두_글이_나온다(t *testing.T) {
	korean(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	_, err := o.write(ruling("time", "10시"))
	must(t, err)
	s.now = s.now.Add(2e9)
	mine, err := s.write(ruling("time", "11시"))
	must(t, err)
	must(t, s.sync())
	a := deskOf(s)
	v := a.read(mine.Memory.ID)
	if v.Split == nil || len(v.Split.Others) != 1 || v.Split.Others[0].Body != "10시" || !v.Split.Others[0].UserWords {
		t.Fatalf("%+v", v.Split)
	}
}

func TestShown_긴_밀린_글은_예산_안에서_잘리고_full이면_온전하다(t *testing.T) {
	korean(t)
	s := newSending(t)
	was, err := s.write(saving("긴 기억", ""))
	must(t, err)
	o := s.beside("데스크톱")
	long := strings.Repeat("남의 긴 글 ", 500)
	_, err = o.write(rewriting(was.Memory.ID, long))
	must(t, err)
	s.now = s.now.Add(2e9)
	_, err = s.write(rewriting(was.Memory.ID, strings.Repeat("내 긴 글 ", 500)))
	must(t, err)
	must(t, s.sync())
	a := deskOf(s)
	a.tools(func(tools mcpserver.Tools) {
		out, err := tools.Get(mcpserver.GetIn{IDs: []string{was.Memory.ID}})
		must(t, err)
		measured := out.Items[0]
		measured.Space = "" // 공간 이름은 예산을 잰 뒤에 붙는다
		b, _ := json.Marshal(mcpserver.GetOut{Items: []mcpserver.MemoryView{measured}})
		if n := len([]rune(string(b))); n > 2500 {
			t.Errorf("%d자", n)
		}
		if v := out.Items[0]; v.Split == nil || !strings.HasPrefix(v.Split.Others[0].Body, "남의 긴 글") {
			t.Errorf("%+v", v.Split)
		}
		full, err := tools.Get(mcpserver.GetIn{IDs: []string{was.Memory.ID}, Full: true})
		must(t, err)
		if got := full.Items[0].Split.Others[0].Body; got != strings.TrimSpace(long) && got != long {
			t.Errorf("full 밀린 글 %d자", len([]rune(got)))
		}
	})
}

// sureRule is a save of a rule of the user's words put into the core.
func sureRule(topic, body string) mcpserver.Sending {
	in := ruling(topic, body)
	args := in.Args.(mcpserver.SaveIn)
	args.Pin = true
	in.Args = args
	return in
}

func TestShown_기다리는_기억은_회상의_줄에_아직_보내지_않음이_붙는다(t *testing.T) {
	korean(t)
	s := newSending(t)
	s.off()
	rule := sureRule("deploy", "배포는 금요일에 하지 않는다")
	args := rule.Args.(mcpserver.SaveIn)
	args.Tools = []string{"Bash"}
	rule.Args = args
	s.waits(inSession("writer", rule))
	s.waits(inSession("writer", saving("점심 메뉴 목록", "")))
	a := deskOf(s)
	start := a.start("claude", "reader")
	if !strings.Contains(start, "아직 보내지 않음") {
		t.Errorf("세션 시작:\n%s", start)
	}
	a.start("claude", "empty")
	if got := a.ask("asking", "점심 메뉴 목록을 알려 줘"); !strings.Contains(got, "아직 보내지 않음") {
		t.Errorf("요청 회상:\n%s", got)
	}
	a.hook(func(local *memory.Store, cloud *inject.Cloud) {
		got := inject.ToolInjectionWith(local, a.cfg, place.Folder{}, "claude", "tooled", "Bash", "", cloud).Text
		if !strings.Contains(got, "아직 보내지 않음") {
			t.Errorf("도구 직전:\n%s", got)
		}
		if got := inject.SubagentStartWith(local, a.cfg, place.Folder{}, "", cloud).Text; !strings.Contains(got, "아직 보내지 않음") {
			t.Errorf("위임 시작:\n%s", got)
		}
	})
	found := a.find("점심 메뉴")
	if len(found) == 0 || !found[0].Unsent {
		t.Errorf("찾기: %+v", found)
	}

	s.on()
	s.done()
	if got := a.start("claude", "sent"); strings.Contains(got, "아직 보내지 않음") || strings.Contains(got, "갈라짐") {
		t.Errorf("보낸 뒤:\n%s", got)
	}
}

func TestShown_끊긴_동안_이_세션이_저장한_것은_보낸_뒤에도_이_세션에_말하지_않는다(t *testing.T) {
	korean(t)
	s := newSending(t)
	a := deskOf(s)
	a.start("claude", "writer")
	s.off()
	s.waits(inSession("writer", sureRule("deploy", "배포는 금요일에 하지 않는다")))
	if got := a.ask("writer", "알겠습니다"); got != "" {
		t.Errorf("끊긴 동안:\n%s", got)
	}
	s.on()
	s.done()
	if got := a.ask("writer", "알겠습니다"); got != "" {
		t.Errorf("보낸 뒤:\n%s", got)
	}
}

func TestShown_끊긴_동안_남이_바꾼_핵심은_이어진_뒤_한_번_말한다(t *testing.T) {
	korean(t)
	s := newSending(t)
	was, err := s.write(sureRule("deploy", "배포는 금요일에 하지 않는다"))
	must(t, err)
	a := deskOf(s)
	a.start("claude", "reader")
	o := s.beside("데스크톱")
	_, err = o.write(rewriting(was.Memory.ID, "배포는 월요일에 하지 않는다"))
	must(t, err)
	s.off()
	s.waits(inSession("elsewhere", saving("다른 기억", "")))
	if got := a.ask("reader", "알겠습니다"); got != "" {
		t.Errorf("끊긴 동안 받지 않은 것:\n%s", got)
	}
	s.on()
	s.done()
	if got := a.ask("reader", "알겠습니다"); strings.Count(got, "상시 핵심 바뀜") != 1 {
		t.Errorf("이어진 뒤:\n%s", got)
	}
	if got := a.ask("reader", "알겠습니다"); got != "" {
		t.Errorf("두 번째:\n%s", got)
	}
}

func TestShown_새_기억으로_들은_것은_보낸_뒤_핵심_바뀜으로_다시_말하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	korean(t)
	for name, c := range map[string]struct {
		// before is what session reader is given while the server is away.
		before func(a *desk) string
		// change is done once the writes are sent.
		change func(a *desk, id string)
		told   int
	}{
		"새 기억 줄로 들음": {before: func(a *desk) string {
			a.start("claude", "reader")
			return ""
		}},
		"끊긴 동안 연 세션의 묶음에 실림": {before: func(a *desk) string { return a.start("claude", "reader") }},
		"보낸 뒤 서버에서 글이 달라짐": {before: func(a *desk) string {
			a.start("claude", "reader")
			return ""
		}, change: func(a *desk, id string) {
			// 사람의 명령이 고친 것은 제 줄이 없다: 달라진 글은 저장의 줄만이 말한다.
			testtier.Heavy(a.t, "SQLite")
			st, err := memory.Open(a.server())
			must(a.t, err)
			defer st.Close()
			body := "배포는 월요일에 하지 않는다"
			_, err = st.Update(memory.UpdateInput{ID: id, Body: &body, Who: memory.Who{Actor: memory.ActorUser}, Action: "edit"})
			must(a.t, err)
			must(a.t, a.sync())
		}, told: 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSending(t)
			a := deskOf(s)
			var saved mcpserver.SaveOut
			start := func() {
				s.off()
				// 시험의 시계는 멈춰 있다. 저장은 앞선 세션 시작보다 뒤다.
				time.Sleep(5 * time.Millisecond)
				s.now = time.Now()
				saved = s.waits(inSession("writer", sureRule("deploy", "배포는 금요일에 하지 않는다")))
			}
			var given string
			if name == "끊긴 동안 연 세션의 묶음에 실림" {
				start()
				given = c.before(a)
			} else {
				c.before(a)
				start()
				given = a.ask("reader", "알겠습니다")
			}
			if !strings.Contains(given, "배포는 금요일에") {
				t.Fatalf("끊긴 동안 듣지 못했다:\n%s", given)
			}
			s.on()
			s.done()
			if c.change != nil {
				c.change(a, saved.Memory.ID)
			}
			got := a.ask("reader", "알겠습니다")
			if n := strings.Count(got, "상시 핵심 바뀜"); n != c.told {
				t.Errorf("%d번:\n%s", n, got)
			}
		})
	}
}
