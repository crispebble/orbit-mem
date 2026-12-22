package hostpath_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/bench"
	"github.com/crispebble/orbit-mem/internal/bench/hostpath"
	"github.com/crispebble/orbit-mem/internal/bench/legacy"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 1-6 b6r 2차: 재생 사례는 나중에 뜬 DB 위에서 돈다. 사례에 시각(at)이 있으면 그 시각에 있던 기억만 보이고, 그 뒤에 만든
// 정답은 「그 시각엔 없던 정답」으로 따로 센다. 옛 판·새 판 모두 같다.
const timedJSON = `{"about":"t","now":"2026-11-03T09:00:00+09:00","cwd":"/bench/app","seed":"s",
"memories":[
 {"key":"pnpm","kind":"rule","scope":"project:/bench/app","quote":true,"title":"이 앱은 pnpm으로 설치한다","body":"npm install을 쓰지 않는다.","topic":"앱 패키지 설치","ageDays":40},
 {"key":"late","kind":"rule","scope":"project:/bench/app","quote":true,"title":"배포 창은 화요일 오전이다","body":"금요일 배포 금지.","topic":"배포 창","ageDays":2}
],
"cases":[
 {"id":"early","session":"s1","origin":"user","prompt":"배포 창 언제야 화요일 오전 맞지","expect":["late"],"at":"2026-10-25T09:00:00+09:00"},
 {"id":"early-pnpm","session":"s1","origin":"user","prompt":"pnpm으로 설치해 줘","expect":["pnpm"],"at":"2026-10-25T09:05:00+09:00"},
 {"id":"after","session":"s2","origin":"user","prompt":"배포 창 언제야 화요일 오전 맞지","expect":["late"],"at":"2026-11-03T08:00:00+09:00"}
]}`

func TestTimed_사례_시각에_없던_기억은_보이지_않고_없던_정답으로_센다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	t.Setenv("HOME", t.TempDir())
	set, err := bench.Parse([]byte(timedJSON))
	if err != nil {
		t.Fatal(err)
	}
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, hostpath.Factory, legacy.Env)
	if err != nil {
		t.Fatal(err)
	}
	late := p.IDOf("late")
	for _, run := range rep.Runs {
		shown := map[string][]string{}
		for _, c := range run.Cases {
			if c.Request != nil {
				shown[c.ID] = c.Request.IDs
			}
		}
		for _, s := range run.Sessions {
			shown[s.Session] = s.IDs
		}
		if slices.Contains(shown["early"], late) || slices.Contains(shown["s1"], late) {
			t.Fatalf("%s: a memory made after the case was shown: %v", run.Name, shown)
		}
		if run.All.Requests.NotYet != 1 || run.Cases[0].NotYet[0] != late || len(run.Cases[2].NotYet) != 0 {
			t.Fatalf("%s: not yet %d %v", run.Name, run.All.Requests.NotYet, run.Cases)
		}
		if run.Name == hostpath.Name && !slices.Contains(shown["after"], late) {
			t.Fatalf("%s: the memory is there at the later case: %v", run.Name, shown)
		}
	}
}

func TestTimed_사례_시각은_모두에_있거나_모두에_없다(t *testing.T) {
	mixed := strings.Replace(timedJSON, `,"at":"2026-10-25T09:05:00+09:00"`, ``, 1)
	if _, err := bench.Parse([]byte(mixed)); err == nil {
		t.Fatal("a case without at in a timed set must be refused")
	}
	bad := strings.Replace(timedJSON, `"2026-10-25T09:05:00+09:00"`, `"어제"`, 1)
	if _, err := bench.Parse([]byte(bad)); err == nil {
		t.Fatal("at must be RFC3339")
	}
}

func TestTimed_시계를_못_옮기는_경로는_거절한다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	t.Setenv("HOME", t.TempDir())
	set, err := bench.Parse([]byte(timedJSON))
	if err != nil {
		t.Fatal(err)
	}
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	still := func(db string, s *bench.Set) (bench.Env, error) {
		env, err := hostpath.Factory(db, s)
		env.SetNow = nil
		return env, err
	}
	if _, err := bench.Run(p, still); err == nil || !strings.Contains(err.Error(), "clock") {
		t.Fatalf("err %v", err)
	}
}

// 1-6 b6r 3차: 요청 훅이 「이 세션 중 바뀐 것」(B3) 줄을 넣으면 두 경로 모두 그 몫(News·NewsChars)을 따로 넘긴다. 세션
// 묶음을 만든 뒤 확정된 기억(late)이 소식 줄로 들고, 요청 회상(B1) 몫과 섞이지 않는다.
const newsJSON = `{"about":"t","now":"2026-11-03T09:00:00+09:00","cwd":"/bench/app","seed":"s",
"memories":[
 {"key":"pnpm","kind":"rule","scope":"project:/bench/app","quote":true,"title":"이 앱은 pnpm으로 설치한다","body":"npm install을 쓰지 않는다.","topic":"앱 패키지 설치","ageDays":40},
 {"key":"late","kind":"rule","scope":"project:/bench/app","quote":true,"title":"배포 창은 화요일 오전이다","body":"금요일 배포 금지.","topic":"배포 창","ageDays":2},
 {"key":"deploy","kind":"fact","scope":"project:/bench/app","title":"운영 배포는 main 병합으로 일어난다","body":"감시기가 origin/main을 보고 배포한다.","ageDays":30}
],
"cases":[
 {"id":"first","session":"s1","origin":"user","prompt":"pnpm으로 설치해 줘","at":"2026-10-25T09:00:00+09:00"},
 {"id":"later","session":"s1","origin":"user","prompt":"운영 배포는 main 병합으로 일어나지? 감시기 배포","expect":["deploy"],"at":"2026-11-03T08:00:00+09:00"}
]}`

func TestNews_두_경로_모두_세션_소식_몫을_따로_넘긴다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	t.Setenv("HOME", t.TempDir())
	set, err := bench.Parse([]byte(newsJSON))
	if err != nil {
		t.Fatal(err)
	}
	p, err := bench.Prepare(set, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rep, err := bench.Run(p, hostpath.Factory, legacy.Env)
	if err != nil {
		t.Fatal(err)
	}
	late, deploy := p.IDOf("late"), p.IDOf("deploy")
	for _, run := range rep.Runs {
		var got *bench.Seen
		for _, c := range run.Cases {
			if c.ID == "later" {
				got = c.Request
			}
		}
		if got == nil || !slices.Equal(got.News, []string{late}) || got.NewsChars <= 0 || got.NewsChars >= got.Chars {
			t.Fatalf("%s: later request %+v, want the news of late apart from its recall", run.Name, got)
		}
		if !slices.Contains(got.IDs, deploy) || slices.Contains(got.News, deploy) {
			t.Fatalf("%s: later request %+v, want deploy recalled (not news)", run.Name, got)
		}
		recalled := 0 // 요청 회상이 넣은 id: 소식 줄의 id는 빼고 센다
		for _, c := range run.Cases {
			if c.Request != nil {
				recalled += len(c.Request.IDs) - len(c.Request.News)
			}
		}
		q := run.All.Requests
		if q.News.Requests != 1 || q.News.IDs != 1 || q.Correct != 1 || q.Injected != recalled {
			t.Fatalf("%s: news %+v, injected %d (recalled %d) correct %d, want the news apart from what was put in", run.Name, q.News, q.Injected, recalled, q.Correct)
		}
	}
}

// 재생(명세 · 기억 정확성 7절): 이력이 있는 DB 사본과 시각이 있는 사례로 돌리면, 상시 핵심이 낡은 뒤의 재개 시작은 그
// 기억을 뺀 묶음을 다시 만들고(명세 F-1. 0.19.0은 얼린 묶음을 그대로 줘 이 호출만 Dead였다), 압축 뒤 시작도 새 묶음이라
// 세 시작 모두 Dead가 없다. 같은 사본과 사례로 다시 돌리면 같은 보고가 나온다.
func TestHostpath_재생은_같은_사본과_사례로_같은_경로_지표를_낸다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	t.Setenv("HOME", t.TempDir())
	src := filepath.Join(t.TempDir(), "memory.db")
	s, err := memory.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return clock }
	core, err := s.Save(memory.SaveInput{Kind: memory.KindRule, Title: "답은 존댓말로 한다", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceQuote, Excerpt: "답은 존댓말로 한다"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pin(core.ID, memory.Who{}); err != nil {
		t.Fatal(err)
	}
	clock = time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	if _, err := s.SetState(core.ID, memory.StateSuperseded, "낡음"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	set, err := bench.Parse([]byte(`{"now":"2026-11-01T00:00:00Z","cwd":"/bench/app","seed":"s","cases":[
	 {"id":"s1-001","session":"s1","kind":"start","source":"startup","at":"2026-10-22T09:00:00Z"},
	 {"id":"s1-002","session":"s1","prompt":"배포 창 알려 줘","at":"2026-10-22T09:01:00Z"},
	 {"id":"s1-003","session":"s1","kind":"start","source":"resume","at":"2026-10-26T09:00:00Z"},
	 {"id":"s1-004","session":"s1","tool":"Bash","input":"git status","at":"2026-10-26T09:01:00Z"},
	 {"id":"s1-005","session":"s1","kind":"start","source":"compact","at":"2026-10-27T09:00:00Z"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reports [][]byte
	for range 2 {
		p, err := bench.Prepare(set, src)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := bench.Run(p, hostpath.Factory)
		p.Close()
		if err != nil {
			t.Fatal(err)
		}
		st := rep.Runs[0].All.Paths.Start
		if st.Calls != 3 || st.Dead != 0 || st.DeadCalls != 0 {
			t.Fatalf("start path %+v, want 3 starts with nothing dead", st)
		}
		for _, c := range rep.Runs[0].Cases {
			if c.ID == "s1-001" && (c.Start == nil || !slices.Contains(c.Start.IDs, core.ID)) {
				t.Fatalf("first start %+v, want the core in it while it was current", c.Start)
			}
			if c.ID == "s1-003" && (c.Start == nil || slices.Contains(c.Start.IDs, core.ID) || len(c.Start.Dead) != 0) {
				t.Fatalf("resume %+v, want the stale core left out", c.Start)
			}
			if c.ID == "s1-005" && (c.Start == nil || slices.Contains(c.Start.IDs, core.ID)) {
				t.Fatalf("start after compact %+v, want the stale core left out", c.Start)
			}
		}
		b, err := rep.JSON()
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, b)
	}
	if string(reports[0]) != string(reports[1]) {
		t.Fatal("the same copy and cases gave two reports")
	}
	if after, _, err := memory.OpenReadOnly(src); err != nil {
		t.Fatal(err)
	} else {
		list, _ := after.List(memory.StateSuperseded)
		after.Close()
		if len(list) != 1 {
			t.Fatalf("source changed: %v", list)
		}
	}
}
