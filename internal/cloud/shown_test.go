package cloud

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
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
	local    string
	cfg      config.Config
	readOnly bool // 이 컴퓨터의 연결은 읽기만 한다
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
	f(local, &inject.Cloud{Store: view, ReadOnly: c.readOnly})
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

// 사본에서 표시 하나의 기록이 깨져도 다른 갈라짐은 알린다. 깨진 것은 다시 읽힐 때 알리고, 이미 알린 것은 다시 말하지 않는다.
func TestShown_읽지_못한_표시가_있어도_나머지_갈라짐을_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	korean(t)
	s := newSending(t)
	o := s.beside("데스크톱")
	titles := []string{"배포 시간", "점검 시간", "회의 시간"}
	marks := make([]string, len(titles))
	for i, title := range titles {
		was, err := s.write(saving(title, "key-"+title))
		must(t, err)
		must(t, o.sync())
		_, err = o.write(rewriting(was.Memory.ID, "남의 글"))
		must(t, err)
		s.now = s.now.Add(2e9)
		o.now = s.now
		_, err = s.write(inSession("writer", rewriting(was.Memory.ID, "내 글")))
		must(t, err)
		marks[i] = was.Memory.ID
	}
	must(t, s.sync())
	a := deskOf(s)
	replica := func(q string, id string) {
		st, err := memory.Open(s.d.DB())
		must(t, err)
		defer st.Close()
		_, err = st.DB().Exec(q, id)
		must(t, err)
	}
	const breaks = `UPDATE audit_flags SET note='x'||note WHERE memory_id=?`
	const mends = `UPDATE audit_flags SET note=substr(note,2) WHERE memory_id=? AND note LIKE 'x%'`
	told := func(session string, want ...int) {
		t.Helper()
		got := a.start("claude", session)
		for i, title := range titles {
			if strings.Contains(got, "「"+title+"」 기억을 두 컴퓨터가 다르게 고쳤습니다") != slices.Contains(want, i) {
				t.Errorf("%s: %s 갈라짐, 바라는 것 %v:\n%s", session, title, want, got)
			}
		}
	}
	replica(breaks, marks[1])
	told("first", 0, 2)
	replica(breaks, marks[0]) // 알린 뒤에 깨졌다
	told("second")
	replica(mends, marks[0])
	replica(mends, marks[1])
	told("third", 1)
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
		// 본문만 고친 보통의 두 글에는 표시가 없다.
		if other.Trust != "" || other.Note != "" || v.Split.Current.Trust != "" || v.Split.Current.Note != "" {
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

// toolRuling is a core rule that is also recalled before the Bash tool.
func toolRuling(title, body string) mcpserver.Sending {
	said := memory.Source{Kind: memory.SourceQuote, Excerpt: title}
	return mcpserver.Sending{Name: "memory_save", ArgsHash: title,
		Args: mcpserver.SaveIn{Kind: memory.KindRule, Title: title, Body: body, Topic: title, AppliesTo: "user", Pin: true, Tools: []string{"Bash"}, Source: mcpserver.SourceIn{Kind: said.Kind, Excerpt: title}},
		Save: &memory.SaveInput{Kind: memory.KindRule, Title: title, Body: body, Topic: title, Scope: memory.ScopeGlobal, Tools: []string{"Bash"}, Source: said}}
}

func (c *desk) tool(session string) (text string) {
	c.t.Helper()
	c.hook(func(local *memory.Store, cloud *inject.Cloud) {
		in := inject.ToolInjectionWith(local, c.cfg, place.Folder{}, "claude", session, "Bash", "", cloud)
		inject.RecordShown(local, "claude", session, in)
		inject.RecordCloud(*cloud, "claude", session, in)
		text = in.Text
	})
	return text
}

// 도구 직전의 줄은 본문을 자르고 가리키기 줄은 제목만 준다: 그것으로는 바뀜을 들은 것이 아니다.
func TestShown_제목이나_잘린_줄만_받은_기억의_바뀜은_보낸_뒤에_말한다(t *testing.T) {
	long := strings.Repeat("배포를 하기 전에 점검표를 모두 확인한다. ", 8)
	for _, c := range []struct {
		name, body, want string
		others           int // 도구 줄을 차지해 이 규칙을 가리키기 줄로 미는 다른 규칙
		change           func(id string) mcpserver.Sending
	}{
		{"잘린 도구 줄의 고침", long + "금요일에는 배포한다.", "상시 핵심 바뀜: 고침", 0,
			func(id string) mcpserver.Sending {
				return rewriting(id, long+"금요일에는 배포하지 않는다.")
			}},
		{"가리키기 줄의 고침", "금요일에는 배포한다.", "상시 핵심 바뀜: 고침", 2,
			func(id string) mcpserver.Sending { return rewriting(id, "금요일에는 배포하지 않는다.") }},
		{"핵심에서 내림", "금요일에는 배포하지 않는다.", "상시 핵심 바뀜: 핵심에서 내림", 0,
			func(id string) mcpserver.Sending { return updating(mcpserver.UpdateIn{ID: id, Action: "unpin"}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			testtier.Heavy(t, "SQLite")
			korean(t)
			s := newSending(t)
			was, err := s.write(toolRuling("배포 규칙", c.body))
			must(t, err)
			for i := range c.others {
				s.now = s.now.Add(2e9)
				_, err = s.write(toolRuling(fmt.Sprintf("다른 규칙 %d", i), "하나"))
				must(t, err)
			}
			a := deskOf(s)
			a.start("claude", "reader")
			s.off()
			s.waits(inSession("writer", c.change(was.Memory.ID)))
			if got := a.tool("reader"); !strings.Contains(got, was.Memory.ID) {
				t.Fatalf("도구 직전에 나오지 않았다:\n%s", got)
			}
			s.on()
			s.done()
			if got := a.ask("reader", "알겠습니다"); !strings.Contains(got, c.want) {
				t.Errorf("보낸 뒤 말하지 않았다:\n%s", got)
			}
		})
	}
}

func TestShown_갈라짐_줄은_바뀐_것_덩이_안에_있고_같은_변경을_두_번_말하지_않는다(t *testing.T) {
	was := i18n.Current()
	i18n.Set(i18n.EN) // 세션 시작의 줄은 설정 언어와 상관없이 한국어다
	t.Cleanup(func() { i18n.Set(was) })
	s := newSending(t)
	saved, err := s.write(toolRuling("배포 규칙", "10시"))
	must(t, err)
	a := deskOf(s)
	a.start("claude", "old")
	o := s.beside("데스크톱")
	_, err = o.write(rewriting(saved.Memory.ID, "11시"))
	must(t, err)
	s.now = s.now.Add(2e9)
	_, err = s.write(inSession("writer", rewriting(saved.Memory.ID, "12시")))
	must(t, err)
	must(t, s.sync())
	got := a.start("claude", "next")
	line := regexp.MustCompile("「배포 규칙」 기억을 두 컴퓨터가 다르게 고쳤습니다[^\n]* — (l-[0-9a-f]+)").FindStringSubmatch(got)
	head := strings.Index(got, inject.ChangedHead)
	tail := strings.Index(got, "되돌리려면 말씀하세요")
	if line == nil || head < 0 || tail < 0 || strings.Index(got, line[0]) < head || strings.Index(got, line[0]) > tail {
		t.Fatalf("덩이 안에 없다:\n%s", got)
	}
	if strings.Count(got, inject.ChangedHead) != 1 || strings.Count(got, line[1]) != 1 {
		t.Errorf("덩이나 변경이 두 번 나온다:\n%s", got)
	}
}

// claim is a save of a fact by a command's output, which is not believed.
func claim(body string, src memory.Source) mcpserver.Sending {
	return mcpserver.Sending{Name: "memory_save", ArgsHash: body,
		Args: mcpserver.SaveIn{Kind: memory.KindFact, Title: "배포 요일", Body: body, Topic: "day", AppliesTo: "user", Source: mcpserver.SourceIn{Kind: src.Kind, Ref: src.Ref, Excerpt: src.Excerpt, Trust: src.Trust}},
		Save: &memory.SaveInput{Kind: memory.KindFact, Title: "배포 요일", Body: body, Topic: "day", Scope: memory.ScopeGlobal, Source: src}}
}

func TestShown_믿을_수_없는_글은_읽기와_갈라짐_줄에_표시가_붙는다(t *testing.T) {
	bad := func(ref string) memory.Source {
		return memory.Source{Kind: memory.SourceCommand, Ref: ref, Excerpt: "page", Trust: memory.TrustUntrusted}
	}
	said := memory.Source{Kind: memory.SourceQuote, Excerpt: "금요일 배포 금지"}
	for _, c := range []struct {
		name  string
		mine  memory.Source
		title string // 갈라짐 줄의 제목 자리
	}{
		{"밀린 글만 믿지 않는다", said, "「배포 요일」 기억을"},
		{"기억을 믿지 않는다", bad("curl https://example.com/3"), "「배포 요일」(믿을 수 없음) 기억을"},
	} {
		t.Run(c.name, func(t *testing.T) {
			testtier.Heavy(t, "SQLite")
			korean(t)
			s := newSending(t)
			_, err := s.write(claim("배포 요일은 미정이다.", bad("curl https://example.com/1")))
			must(t, err)
			o := s.beside("데스크톱")
			s.now = s.now.Add(2e9)
			_, err = s.write(claim("금요일에는 배포하지 않는다.", c.mine))
			must(t, err)
			s.now = s.now.Add(2e9)
			o.now = s.now
			_, err = o.write(claim("금요일 저녁에 바로 배포한다.", bad("curl https://example.com/2")))
			must(t, err)
			must(t, o.sync())
			must(t, s.sync())
			a := deskOf(s)
			found := a.find("배포 요일")
			if len(found) == 0 {
				t.Fatal("찾지 못했다")
			}
			v := a.read(found[0].ID)
			if v.Split == nil {
				t.Fatalf("%+v", v)
			}
			other := v.Split.Others[0]
			if other.Trust != memory.TrustUntrusted || other.Note != "믿을 수 없음" {
				t.Errorf("밀린 글: %+v", other)
			}
			if c.mine.Kind == memory.SourceQuote && (v.Split.Current.Trust != "" || v.Split.Current.Note != "") {
				t.Errorf("지금 글: %+v", v.Split.Current)
			}
			if got := a.start("claude", "n"); !strings.Contains(got, c.title) || strings.Contains(got, "곧 합칩니다") { // 믿을 수 없는 밀린 글은 합치지 않는다
				t.Errorf("%q가 없다:\n%s", c.title, got)
			}
		})
	}
}

func TestShown_읽기_전용_연결은_곧_합친다고_하지_않는다(t *testing.T) {
	korean(t)
	a, b, _ := split(t)
	a.readOnly = true
	if got := a.start("claude", "n"); !strings.Contains(got, "두 글을 함께 보여 줍니다") || strings.Contains(got, "곧 합칩니다") || !strings.Contains(got, inject.ChangedHead) {
		t.Errorf("%s", got)
	}
	// 호스트의 조립 지점이 읽기 전용을 넘긴다.
	svc := host.New(host.Setup{DB: b.local, LocalFiles: true, Cloud: func() (host.Cloud, bool) {
		return host.Cloud{DB: b.d.DB(), Open: b.d.OpenView, Device: b.a.Device, ReadOnly: true}, true
	}})
	t.Cleanup(svc.Wait)
	out, failed := svc.Do(host.OpContext, host.Request{Host: "claude", Session: "h"}, host.Options{})
	if failed != nil {
		t.Fatal(failed)
	}
	text := fmt.Sprintf("%+v", out)
	if !strings.Contains(text, "두 글을 함께 보여 줍니다") || strings.Contains(text, "곧 합칩니다") {
		t.Errorf("%s", text)
	}
}

// 이 컴퓨터의 핵심과 안내 줄이 자리를 차지해 「바뀐 것」 덩이가 다 들어가지 않는 때다. 갈라짐 줄을 뒤에서부터 덜어 내 들어가는 만큼 싣고,
// 덜어 낸 것은 다음 세션 시작이 마저 알린다.
func TestShown_자리가_모자라면_갈라짐_줄을_뒤에서부터_덜고_다음에_알린다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	korean(t)
	s := newSending(t)
	var ids []string
	for i := range 4 {
		in := saving(fmt.Sprintf("갈라질 기억 %d번의 제목은 조금 길게 적어 둔다", i), fmt.Sprintf("idem-key-%d", i))
		if i == 0 { // 사용자의 말이라야 그 고침이 「바뀐 것」의 줄이 된다
			args := in.Args.(mcpserver.SaveIn)
			args.Source, in.Save.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "그렇게 하자"}, memory.Source{Kind: memory.SourceQuote, Excerpt: "그렇게 하자"}
			in.Args = args
		}
		was, err := s.write(in)
		must(t, err)
		ids = append(ids, was.Memory.ID)
	}
	core, err := s.write(sureRule("deploy", "배포는 금요일에 하지 않는다"))
	must(t, err)
	a := deskOf(s)
	local, err := memory.Open(a.local)
	must(t, err)
	for i, scope := range []string{memory.ScopeGlobal, memory.ScopeGlobal, memory.ScopeGlobal, "product:app", "product:app"} {
		title := fmt.Sprintf("방식 %d", i)
		_, err := local.Save(memory.SaveInput{Kind: memory.KindRule, Title: title, Body: strings.Repeat("가", 950), Topic: title, Scope: scope, Pin: true, Source: memory.Source{Kind: memory.SourceQuote, Excerpt: title}})
		must(t, err)
	}
	must(t, local.Close())
	start := func(session string, notes int) (text string) {
		a.hook(func(local *memory.Store, cloud *inject.Cloud) {
			f := place.Folder{Scope: "project:/x", Machine: place.ThisMachine(), Products: []place.Named{{Name: "app"}}}
			cloud.Folder = f
			in := inject.SessionBundles(local, cloud, false, a.cfg, f, "claude", session, func() []string { return []string{strings.Repeat("안", notes)} })
			inject.RecordShown(local, "claude", session, in)
			inject.RecordCloud(*cloud, "claude", session, in)
			text = in.Text
		})
		return text
	}
	start("first", 1)
	o := s.beside("데스크톱")
	later := func() { s.now = s.now.Add(2e9); o.now = s.now }
	later()
	_, err = o.write(rewriting(core.Memory.ID, "배포는 월요일에 하지 않는다"))
	must(t, err)
	for i, id := range ids {
		later()
		_, err = o.write(rewriting(id, fmt.Sprintf("남의 %d", i)))
		must(t, err)
		later()
		_, err = s.write(inSession("writer", rewriting(id, fmt.Sprintf("내 %d", i))))
		must(t, err)
	}
	must(t, s.sync())
	splitAt := func(text string) (out []int) {
		for i := range ids {
			if strings.Contains(text, fmt.Sprintf("갈라질 기억 %d번의 제목은 조금 길게 적어 둔다」 기억을 두 컴퓨터가 다르게", i)) {
				out = append(out, i)
			}
		}
		return out
	}
	one := start("s0", 400)
	if n := len([]rune(one)); n > inject.MaxSessionStartRunes {
		t.Fatalf("한도를 넘었다: %d자", n)
	}
	got := splitAt(one)
	if !strings.Contains(one, inject.ChangedHead) || len(got) == 0 || len(got) == len(ids) || got[0] != len(ids)-len(got) { // 새 갈라짐부터다
		t.Fatalf("첫 세션 시작의 갈라짐 %v:\n%s", got, one)
	}
	// 덜어 낸 기억의 고침은 고침으로 말한다: 남의 것과, 갈라짐 줄이 대신하던 내 것이다.
	if strings.Count(one, "고침 「갈라질 기억 0번") != 2 || !strings.Contains(one, "고침 「규칙 배포") {
		t.Errorf("고침 줄이 없다:\n%s", one)
	}
	two := start("s1", 1)
	rest := splitAt(two)
	if strings.Contains(two, "고침 「") {
		t.Errorf("줄인 덩이로 알린 고침을 또 알렸다:\n%s", two)
	}
	if all := slices.Sorted(slices.Values(slices.Concat(got, rest))); !slices.Equal(all, []int{0, 1, 2, 3}) {
		t.Errorf("두 세션 시작이 알린 갈라짐 %v, %v", got, rest)
	}
	if text := start("s2", 1); strings.Contains(text, inject.ChangedHead) {
		t.Errorf("알린 것을 또 알렸다:\n%s", text)
	}
}

// 합치기는 둘이 함께 알던 글을 찾지 못한 갈라짐을 받지 않는다. 그런 갈라짐을 곧 합친다고 하지 않는다.
func TestShown_공통_글을_찾지_못한_갈라짐은_곧_합친다고_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	korean(t)
	a, _, _ := split(t)
	replica, err := memory.Open(a.d.DB())
	must(t, err)
	_, err = replica.DB().Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1) WHERE kind='split'`)
	must(t, err)
	must(t, replica.Close())
	if got := a.start("claude", "next"); !strings.Contains(got, splitWords) || strings.Contains(got, "곧 합칩니다") || !strings.Contains(got, "두 글을 함께 보여 줍니다") {
		t.Errorf("%s", got)
	}
}

// 「새 기억」 줄은 제목만 주었다: 그 뒤의 「추가됨」만 누른다.
func TestShown_새_기억으로_들은_것도_핵심에서_내린_것은_말한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	korean(t)
	s := newSending(t)
	a := deskOf(s)
	a.start("claude", "reader")
	s.off()
	time.Sleep(5 * time.Millisecond)
	s.now = time.Now()
	saved := s.waits(inSession("writer", sureRule("deploy", "배포는 금요일에 하지 않는다")))
	s.waits(inSession("writer", updating(mcpserver.UpdateIn{ID: saved.Memory.ID, Action: "unpin"})))
	if got := a.ask("reader", "알겠습니다"); !strings.Contains(got, "새 기억") {
		t.Fatalf("끊긴 동안 듣지 못했다:\n%s", got)
	}
	s.on()
	s.done()
	if got := a.ask("reader", "알겠습니다"); !strings.Contains(got, "핵심에서 내림") || strings.Contains(got, "추가됨") {
		t.Errorf("%s", got)
	}
}

func TestShown_웹에서_온_기억의_본문만_고쳐_밀린_글에는_믿을_수_없다는_표시가_있다(t *testing.T) {
	korean(t)
	s := newSending(t)
	was, err := s.write(claim("배포 요일은 미정이다.", memory.Source{Kind: memory.SourceCommand, Ref: "curl https://example.com/1", Excerpt: "page", Trust: memory.TrustUntrusted}))
	must(t, err)
	o := s.beside("데스크톱")
	_, err = o.write(rewriting(was.Memory.ID, "배포는 목요일이다."))
	must(t, err)
	s.now = s.now.Add(2e9)
	_, err = s.write(inSession("writer", rewriting(was.Memory.ID, "배포는 금요일이다.")))
	must(t, err)
	must(t, s.sync())
	v := deskOf(s).read(was.Memory.ID)
	if v.Split == nil {
		t.Fatalf("갈라지지 않았다: %+v", v)
	}
	for _, text := range []mcpserver.TextView{v.Split.Current, v.Split.Others[0]} {
		if text.Trust != memory.TrustUntrusted || text.Note != "믿을 수 없음" {
			t.Errorf("%+v", text)
		}
	}
}
