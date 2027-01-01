package host_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const cloudDevice = "d-test"

// withCloud connects the environment to a replica and returns it.
func (e *env) withCloud() *memory.Store {
	e.t.Helper()
	testtier.Heavy(e.t, "SQLite")
	db := filepath.Join(e.t.TempDir(), "cloud.db")
	e.svc = host.New(host.Setup{DB: e.db, LoadConfig: func() (config.Config, error) { return e.cfg, nil }, Upkeep: e.upkeep, LocalFiles: true,
		Cloud: func() (host.Cloud, bool) { return host.Cloud{DB: db, Device: cloudDevice}, true }})
	e.t.Cleanup(e.svc.Wait)
	s, err := memory.Open(db)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { s.Close() })
	return s
}

func rule(title, topic string) memory.SaveInput {
	return memory.SaveInput{Kind: memory.KindRule, Title: title, Body: title, Topic: topic, Scope: memory.ScopeGlobal}
}

func TestCloud_요청은_두_공간의_기억을_함께_회상하고_표시는_제_DB에_남긴다(t *testing.T) {
	e := newEnv(t)
	local, cloud := e.store(), e.withCloud()
	a := save(t, local, rule("배포 점검은 두 사람이 한다", "배포 점검"))
	b := save(t, cloud, rule("배포 점검은 금요일을 피한다", "배포 요일"))
	ad := e.adapter("s-1")
	ad.recall(host.OpContext, nil)
	got := ad.recall(host.OpRecall, map[string]any{"prompt": "배포 점검 언제 하지?"})
	e.svc.Wait()
	if !slices.Contains(got.MemoryIDs, a.ID) || !slices.Contains(got.MemoryIDs, b.ID) {
		t.Fatalf("%v\n%s", got.MemoryIDs, got.Text)
	}
	if m := local.SessionMarks("host-x", "s-1", memory.MarkShown); !m[a.ID] || m[b.ID] {
		t.Errorf("로컬 표시 %v", m)
	}
	if m := cloud.SessionMarks("host-x", "s-1", memory.MarkShown); m[a.ID] || !m[b.ID] {
		t.Errorf("클라우드 표시 %v", m)
	}
	if again := ad.recall(host.OpRecall, map[string]any{"prompt": "배포 점검 언제 하지?"}); again.Text != "" {
		t.Errorf("같은 요청에 다시 넣는다: %s", again.Text)
	}
	// 다른 기기가 고치면 이 세션에 정정 한 줄이 간다. 로컬 기억을 「지움」으로 알리지 않는다
	c := save(t, cloud, rule("배포 점검은 월요일에만 한다", "배포 요일"))
	news := ad.recall(host.OpRecall, map[string]any{"prompt": "ㅇㅇ"})
	if !strings.Contains(news.Text, b.ID) || !strings.Contains(news.Text, c.ID) || strings.Contains(news.Text, a.ID) || strings.Contains(news.Text, "무효") {
		t.Errorf("바뀐 것: %s", news.Text)
	}
	if _, err := ad.do(host.OpReset, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(cloud.SessionMarks("host-x", "s-1", memory.MarkShown)); n != 0 {
		t.Errorf("압축 뒤 클라우드 표시 %d개가 남았다", n)
	}
}

func TestCloud_같은_주제는_로컬_것만_보인다(t *testing.T) {
	e := newEnv(t)
	local, cloud := e.store(), e.withCloud()
	mine := rule("배포 점검은 두 사람이 한다", "배포 점검")
	mine.Tools = []string{"Bash"}
	theirs := rule("배포 점검은 혼자 해도 된다", "배포 점검")
	theirs.Tools = []string{"Bash"}
	a, b := pin(t, local, mine), pin(t, cloud, theirs)
	ad := e.adapter("s-1")
	for name, got := range map[string]host.Recall{
		"시작": ad.recall(host.OpContext, nil),
		"요청": ad.recall(host.OpRecall, map[string]any{"prompt": "배포 점검 혼자 해도 돼?"}),
		"도구": ad.recall(host.OpToolContext, map[string]any{"tool": "Bash"}),
	} {
		if slices.Contains(got.MemoryIDs, b.ID) {
			t.Errorf("%s: 로컬에 같은 주제가 있는데 클라우드 것을 넣었다\n%s", name, got.Text)
		}
		if name != "요청" && !slices.Contains(got.MemoryIDs, a.ID) { // 핵심은 이미 세션에 있어 요청에 다시 넣지 않는다
			t.Errorf("%s: 로컬 것이 없다\n%s", name, got.Text)
		}
	}
}

func TestCloud_세션_시작과_서브에이전트와_도구가_두_공간을_읽는다(t *testing.T) {
	e := newEnv(t)
	local, cloud := e.store(), e.withCloud()
	a, b := pin(t, local, rule("답은 존댓말로 쓴다", "말투")), pin(t, cloud, rule("커밋은 영어로 쓴다", "커밋"))
	tool := rule("셸에서 rm -rf를 쓰지 않는다", "셸")
	tool.Tools = []string{"Bash"}
	c := save(t, cloud, tool)
	ad := e.adapter("s-1")
	start := ad.recall(host.OpContext, nil)
	if !strings.Contains(start.Text, a.Title) || !strings.Contains(start.Text, b.Title) || strings.Count(start.Text, "먼저 찾는 곳") != 1 {
		t.Errorf("시작:\n%s", start.Text)
	}
	if start.Budget.Chars != len([]rune(start.Text)) {
		t.Errorf("글자 수 %d, 실제 %d", start.Budget.Chars, len([]rune(start.Text)))
	}
	if again := ad.recall(host.OpContext, map[string]any{"source": "resume"}); again.Text != start.Text {
		t.Errorf("재개한 묶음이 다르다:\n%s", again.Text)
	}
	if got := ad.recall(host.OpToolContext, map[string]any{"tool": "Bash"}); !slices.Contains(got.MemoryIDs, c.ID) {
		t.Errorf("도구: %s", got.Text)
	}
	sub := ad.recall(host.OpContext, map[string]any{"audience": "subagent", "agent": "x", "agentKind": "general"})
	if !slices.Contains(sub.MemoryIDs, a.ID) || !slices.Contains(sub.MemoryIDs, b.ID) {
		t.Errorf("서브에이전트: %s", sub.Text)
	}
}

// 원격이 없는 폴더의 클라우드 기억은 그 기기에서만 보인다.
func TestCloud_폴더_기억은_기기마다_다르다(t *testing.T) {
	e := newEnv(t)
	e.store()
	cloud := e.withCloud()
	f := e.where()
	put := func(title, device string) memory.Memory {
		in := rule(title, title)
		in.Scope = f.On(device).Scope
		return save(t, cloud, in)
	}
	mine, theirs := put("배포 점검 폴더 규칙 하나", cloudDevice), put("배포 점검 폴더 규칙 둘", "d-other")
	got := e.adapter("s-1").recall(host.OpRecall, map[string]any{"prompt": "배포 점검 폴더 규칙 알려줘"})
	if !slices.Contains(got.MemoryIDs, mine.ID) || slices.Contains(got.MemoryIDs, theirs.ID) {
		t.Errorf("%v (이 기기 %s, 다른 기기 %s)", got.MemoryIDs, mine.ID, theirs.ID)
	}
}

func TestCloud_사본을_읽지_못하면_로컬만_회상한다(t *testing.T) {
	e := newEnv(t)
	a := save(t, e.store(), rule("배포 점검은 두 사람이 한다", "배포 점검"))
	broken := filepath.Join(t.TempDir(), "cloud.db")
	if err := os.WriteFile(broken, []byte("not a database, not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{filepath.Join(t.TempDir(), "none.db"), broken} {
		svc := host.New(host.Setup{DB: e.db, LocalFiles: true, Cloud: func() (host.Cloud, bool) { return host.Cloud{DB: db}, true }})
		e.svc = svc
		got := e.adapter(filepath.Base(db)).recall(host.OpRecall, map[string]any{"prompt": "배포 점검 언제 하지?"})
		svc.Wait()
		if !slices.Contains(got.MemoryIDs, a.ID) {
			t.Errorf("%s: %+v", filepath.Base(db), got)
		}
	}
}

// 옮긴 핵심은 사본을 읽지 못하는 때에 이어 열어도 빠지지 않는다.
func TestCloud_사본을_읽지_못하면_옮긴_핵심이_든_묶음을_그대로_준다(t *testing.T) {
	e := newEnv(t)
	local, replica := e.store(), e.withCloud()
	moved := rule("배포 점검은 두 사람이 한다", "배포 점검")
	a := save(t, local, moved)
	if _, err := local.Pin(a.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	ad := e.adapter("s-1")
	start := ad.recall(host.OpContext, nil)
	if !slices.Contains(start.MemoryIDs, a.ID) {
		t.Fatalf("시작:\n%s", start.Text)
	}
	list, err := local.Export(memory.StateCurrent)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if _, err := replica.ImportWith(m, "올리기", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := local.MoveOut([]string{a.ID}, 1<<62); err != nil {
		t.Fatal(err)
	}
	e.svc.Wait()
	e.svc = host.New(host.Setup{DB: e.db, LocalFiles: true, Cloud: func() (host.Cloud, bool) {
		return host.Cloud{DB: filepath.Join(t.TempDir(), "none.db")}, true
	}})
	t.Cleanup(e.svc.Wait)
	if again := e.adapter("s-1").recall(host.OpContext, map[string]any{"source": "resume"}); again.Text != start.Text {
		t.Fatalf("이어 열기:\n%q\n원래:\n%q", again.Text, start.Text)
	}
}

// 이어 열 때 묶음을 다시 만들어도 그 전에 이 세션이 저장한 기억은 새 기억이 아니다.
func TestCloud_묶음을_다시_만든_뒤에도_자기_저장은_새_기억이_아니다(t *testing.T) {
	for _, mode := range []string{"연결 없음", "올리지 않음", "올림"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			local := e.store()
			lapsing := local
			var replica *memory.Store
			if mode != "연결 없음" {
				replica = e.withCloud()
				lapsing = replica
			}
			core := save(t, lapsing, rule("커밋은 영어로 쓴다", "커밋"))
			if _, err := lapsing.Pin(core.ID, memory.Who{}); err != nil {
				t.Fatal(err)
			}
			ad := e.adapter("s-1")
			ad.recall(host.OpContext, nil)
			time.Sleep(5 * time.Millisecond)
			in := rule("회의록은 그날 올린다", "회의록")
			in.Session, in.Who = "s-1", memory.Who{Actor: memory.ActorAI, Channel: memory.ChannelConversation, Session: "s-1", UserQuote: in.Title}
			in.Source = memory.Source{Kind: memory.SourceQuote, Excerpt: in.Title}
			mine := save(t, local, in)
			if mode == "올림" {
				list, err := local.Export(memory.StateCurrent)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range list {
					if _, err := replica.ImportWith(m, "올리기", false); err != nil {
						t.Fatal(err)
					}
				}
				if _, _, err := local.MoveOut([]string{mine.ID}, 1<<62); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := lapsing.SetState(core.ID, memory.StateRemoved, "치움"); err != nil {
				t.Fatal(err)
			}
			ad.recall(host.OpContext, map[string]any{"source": "resume"})
			got := ad.recall(host.OpRecall, map[string]any{"prompt": "ㅇㅇ"})
			e.svc.Wait()
			if strings.Contains(got.Text, mine.ID) {
				t.Fatalf("%s", got.Text)
			}
		})
	}
}
