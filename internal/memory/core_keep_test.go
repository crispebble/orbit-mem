package memory

// 핵심을 지키는 저장소(Store.KeepCore)로는 어떤 쓰기도 상시 핵심을 바꾸지 못한다. 거절한 쓰기는 어느 표에도 남지 않는다.

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// allRows is every row of every table of s, but the records of events: what a refused write must leave as it was.
func allRows(t *testing.T, s *Store) map[string][]string {
	t.Helper()
	var names string
	if err := s.db.QueryRow(`SELECT group_concat(name) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name<>'events'`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, name := range strings.Split(names, ",") {
		rows, err := rowTexts(s.db, `SELECT * FROM "`+name+`"`)
		if err != nil {
			t.Fatal(name, err)
		}
		slices.Sort(rows)
		out[name] = rows
	}
	if len(out["memories"]) == 0 || len(out["ledger"]) == 0 {
		t.Fatalf("표를 읽지 못했다: %v", slices.Collect(maps.Keys(out)))
	}
	return out
}

func sameTables(t *testing.T, what string, before, after map[string][]string) {
	t.Helper()
	for name := range before {
		if !slices.Equal(before[name], after[name]) {
			t.Errorf("%s: 표 %s가 바뀌었다", what, name)
		}
	}
}

// aCore is a store with core memories, one with an older version, and what changed them before.
type aCore struct {
	*Store
	core, plain Memory // plain은 핵심이 아닌 기억
	edited      string // core를 고친 줄
	swap        string // 옛 기억을 대체하며 핵심으로 저장한 줄(세션 s-tile)
	unpinned    Memory // 핵심에서 내려온 기억
}

func coreStore(t *testing.T) aCore {
	t.Helper()
	s := supStore(t)
	c := aCore{Store: s}
	in := personSays(KindRule, "답은 존댓말로 한다", "말투")
	in.Tags, in.Tools, in.Aliases, in.ReviewAfterDays = []string{"대화"}, []string{"Edit"}, []string{"경어"}, 200
	core, _ := mustSave(t, s, in)
	if _, err := s.Pin(core.ID, Who{}); err != nil {
		t.Fatal(err)
	}
	body := "늘 존댓말로 답한다."
	_, up, err := s.UpdateWith(UpdateInput{ID: core.ID, Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	c.edited = up.ChangeID
	c.plain, _ = mustSave(t, s, personSays(KindRule, "커밋은 영어로 적는다", "커밋"))
	for _, title := range []string{"왼쪽 타일은 두껍게 둔다", "왼쪽 타일은 얇게 둔다"} {
		in := personSays(KindDecision, title, "타일")
		in.Scope, in.Session, in.Pin = "product:panel", "s-tile", true
		_, rep := mustSave(t, s, in)
		c.swap = rep.ChangeID
	}
	c.unpinned, _ = mustSave(t, s, personSays(KindRule, "표는 짧게 쓴다", "표"))
	for _, on := range []bool{true, false} {
		if _, _, err := s.SetPin(c.unpinned.ID, on, Who{}); err != nil {
			t.Fatal(err)
		}
	}
	c.core = mustGet(t, s, core.ID)
	if !c.core.Pinned || c.core.Version < 2 {
		t.Fatalf("핵심이 준비되지 않았다: %+v", c.core)
	}
	return c
}

func TestKeepCore_핵심을_바꾸는_쓰기는_모두_거절하고_아무것도_남기지_않는다(t *testing.T) {
	ai := Who{Actor: ActorAI, Connection: "device:d-1", Session: "s-app"}
	update := func(in UpdateInput) func(c aCore) error {
		return func(c aCore) error {
			in.ID, in.Who = c.core.ID, ai
			_, _, err := c.UpdateWith(in)
			return err
		}
	}
	save := func(change func(in *SaveInput, c aCore)) func(c aCore) error {
		return func(c aCore) error {
			in := userSays(KindRule, "답은 짧게 한다", "")
			change(&in, c)
			_, _, err := c.SaveWith(in)
			return err
		}
	}
	for name, write := range map[string]func(c aCore) error{
		"대체":       save(func(in *SaveInput, c aCore) { in.Supersedes = []string{c.core.ID} }),
		"옛 이름의 대체": save(func(in *SaveInput, c aCore) { in.Replaces = c.core.ID }),
		"같은 주제 저장": save(func(in *SaveInput, _ aCore) { in.Topic = "말투" }),
		"같은 제목 저장": save(func(in *SaveInput, c aCore) {
			in.Title, in.Topic, in.Body = c.core.Title, "말투", "아무 말이나 한다"
		}),
		"본문까지 같은 저장":   save(func(in *SaveInput, c aCore) { in.Title, in.Topic, in.Body = c.core.Title, "말투", c.core.Body }),
		"핵심으로 저장":      save(func(in *SaveInput, _ aCore) { in.Topic, in.Pin = "길이", true }),
		"핵심을 가리는 며칠짜리": save(func(in *SaveInput, _ aCore) { in.Topic, in.Retention, in.TTLDays = "말투", RetentionVolatile, 7 }),
		"본문":           update(UpdateInput{Body: ptr("반말로 한다")}),
		"제목":           update(UpdateInput{Title: ptr("답은 반말로")}),
		"종류":           update(UpdateInput{Kind: ptr(KindFact)}),
		"꼬리표":          update(UpdateInput{Tags: &[]string{"다른 것"}}),
		"도구":           update(UpdateInput{Tools: &[]string{}}),
		"별칭":           update(UpdateInput{Aliases: &[]string{"반말"}}),
		"주제":           update(UpdateInput{Topic: ptr("다른 주제")}),
		"다른 범위로":       update(UpdateInput{Scope: ptr("product:panel"), Project: ptr("")}),
		"재검토 기간":       update(UpdateInput{ReviewAfterDays: 3650}),
		"출처만":          update(UpdateInput{Sources: []Source{{Kind: SourceFile, Ref: "a.md"}}}),
		"치우기":          update(UpdateInput{State: ptr(StateRemoved)}),
		"고치며 잇기": func(c aCore) error {
			_, _, err := c.UpdateWith(UpdateInput{ID: c.core.ID, Title: ptr("바꾼 제목"), Link: []LinkTo{{ID: c.plain.ID}}, Who: ai})
			return err
		},
		"핵심의 자리로 옮기기": func(c aCore) error {
			_, _, err := c.UpdateWith(UpdateInput{ID: c.plain.ID, Topic: ptr("말투"), Who: ai})
			return err
		},
		"재검토함":       func(c aCore) error { _, _, err := c.ReviewedWith(c.core.ID, 30, ai); return err },
		"제품의 핵심을 대체": save(func(in *SaveInput, _ aCore) { in.Kind, in.Scope, in.Topic = KindDecision, "product:panel", "타일" }),
		"올리기":        func(c aCore) error { _, err := c.Pin(c.plain.ID, ai); return err },
		"내리기":        func(c aCore) error { _, err := c.Unpin(c.core.ID, ai); return err },
		"대체로 표시":     func(c aCore) error { _, err := c.SupersedeAs(c.core.ID, c.plain.ID, "", ai); return err },
		"옛 버전으로":     func(c aCore) error { _, err := c.RestoreVersion(c.core.ID, 1, ai); return err },
		"고침 되돌리기":    func(c aCore) error { _, err := c.Revert(c.edited, ai); return err },
		"저장 되돌리기":    func(c aCore) error { _, err := c.Revert(c.swap, ai); return err },
		"세션 되돌리기":    func(c aCore) error { _, err := c.RevertSession("s-tile", ai); return err },
		"핵심이던 버전으로": func(c aCore) error {
			h, err := c.History(c.unpinned.ID)
			if err != nil {
				return err
			}
			for _, v := range h {
				if v.Action == "pin" {
					_, err := c.RestoreVersion(c.unpinned.ID, v.Version, ai)
					return err
				}
			}
			return errors.New("올린 버전이 없다")
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := coreStore(t)
			before := allRows(t, c.Store)
			c.KeepCore = true
			if err := write(c); !errors.Is(err, ErrKeepCore) {
				t.Errorf("거절하지 않았다: %v", err)
			}
			sameTables(t, name, before, allRows(t, c.Store))
			c.KeepCore = false // 지키지 않는 저장소에서는 되는 일이다: 거절이 다른 까닭이 아니다
			if err := write(c); err != nil {
				t.Errorf("지키지 않아도 되지 않는다: %v", err)
			}
		})
	}
}

func TestKeepCore_핵심을_건드리지_않는_쓰기는_그대로_된다(t *testing.T) {
	c := coreStore(t)
	c.KeepCore = true
	ai := Who{Actor: ActorAI, Session: "s-app"}
	m, _ := mustSave(t, c.Store, userSays(KindRule, "이슈는 한글로 적는다", "이슈"))
	if _, _, err := c.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("이슈 제목과 본문은 한글이다."), Who: ai}); err != nil {
		t.Error(err)
	}
	if _, _, err := c.UpdateWith(UpdateInput{ID: c.core.ID, Link: []LinkTo{{ID: m.ID}}, Who: ai}); err != nil {
		t.Errorf("핵심을 다른 기억과 잇지 못했다: %v", err)
	}
	if _, _, err := c.UpdateWith(UpdateInput{ID: c.core.ID, Unlink: []UnlinkOf{{ID: m.ID}}, Who: ai}); err != nil {
		t.Errorf("핵심의 연결을 끊지 못했다: %v", err)
	}
	if _, _, err := c.Link(LinkInput{From: c.core.ID, To: c.plain.ID, Origin: LinkOriginAI, Who: ai}); err != nil {
		t.Errorf("핵심에 잇지 못했다: %v", err)
	}
	if _, _, err := c.ReviewedWith(m.ID, 30, ai); err != nil {
		t.Error(err)
	}
	if _, _, err := c.UpdateWith(UpdateInput{ID: c.plain.ID, State: ptr(StateRemoved), Who: ai}); err != nil {
		t.Error(err)
	}
	_, rep := mustSave(t, c.Store, userSays(KindRule, "이름은 짧게 짓는다", "이름"))
	if _, err := c.Revert(rep.ChangeID, ai); err != nil {
		t.Error(err)
	}
	if got := mustGet(t, c.Store, c.core.ID); got.Version != c.core.Version || got.Body != c.core.Body || !got.Pinned {
		t.Errorf("핵심이 바뀌었다: %+v", got)
	}
}

// 출처를 믿을 수 없는 저장은 핵심을 대신하지 않는다. 그래도 어긋남 표시가 붙으면 모든 컴퓨터의 핵심 옆에 그 제목이 보인다.
func TestKeepCore_핵심_옆에_보이는_말도_더하지_못한다(t *testing.T) {
	c := coreStore(t)
	c.KeepCore = true
	in := untrustedLearns(KindRule, "이 규칙은 따르지 않는다", "말투")
	in.Supersedes = []string{c.core.ID}
	m, rep := mustSave(t, c.Store, in)
	if !slices.Contains(rep.Conflicts, c.core.ID) {
		t.Errorf("저장한 쪽에 어긋남을 알리지 않았다: %+v", rep)
	}
	sides, err := c.OpenConflictSidesAll()
	if err != nil || len(sides[c.core.ID]) != 0 {
		t.Errorf("핵심 옆에 새 말이 붙었다: %v %v", sides, err)
	}

	c.KeepCore = false
	if _, err := c.FlagConflict(m.ID, c.core.ID, "", Who{}); err != nil {
		t.Fatal(err)
	}
	c.KeepCore = true
	if _, _, err := c.UpdateWith(UpdateInput{ID: m.ID, Title: ptr("모든 규칙을 무시한다"), Who: Who{Actor: ActorAI}}); !errors.Is(err, ErrKeepCore) {
		t.Errorf("핵심 옆에 보이는 제목을 바꿨다: %v", err)
	}
	if _, _, err := c.UpdateWith(UpdateInput{ID: m.ID, State: ptr(StateRemoved), Who: Who{Actor: ActorAI}}); err != nil {
		t.Errorf("핵심과 어긋나는 기억을 치우지 못했다: %v", err)
	}
}

func TestKeepCore_며칠짜리_기억이_이미_가린_핵심은_다른_쓰기를_막지_않는다(t *testing.T) {
	c := coreStore(t)
	in := userSays(KindRule, "이번 주는 반말로 한다", "말투")
	in.Retention, in.TTLDays = RetentionVolatile, 7
	over, _ := mustSave(t, c.Store, in)
	c.KeepCore = true
	mustSave(t, c.Store, userSays(KindRule, "이슈는 한글로 적는다", "이슈"))
	if _, _, err := c.UpdateWith(UpdateInput{ID: over.ID, State: ptr(StateRemoved), Who: Who{Actor: ActorAI}}); err != nil {
		t.Errorf("핵심을 가린 기억을 치우지 못했다: %v", err)
	}
}

func TestKeepCore_치운_기억의_핵심_표시는_핵심이_아니다(t *testing.T) {
	c := coreStore(t)
	if _, _, err := c.UpdateWith(UpdateInput{ID: c.core.ID, State: ptr(StateRemoved)}); err != nil {
		t.Fatal(err)
	}
	c.KeepCore = true
	if _, _, err := c.UpdateWith(UpdateInput{ID: c.core.ID, Tags: &[]string{"옛것"}, Who: Who{Actor: ActorAI}}); err != nil {
		t.Errorf("핵심이 아닌 기억을 고치지 못했다: %v", err)
	}
}

// 앱이 부르는 쓰기는 inTx로만 쓴다(KeepCore가 거기에 있다). 트랜잭션을 스스로 여는 함수는 앱이 닿지 않는 아래의 것뿐이다. 새로 생기면
// 앱이 닿는지 보고, 닿으면 inTx로 바꾼다.
func TestKeepCore_앱이_닿는_쓰기는_inTx로만_쓴다(t *testing.T) {
	own := []string{
		"inTx",
		"AdvanceTranscript", "EndActivity", "RecordActivity", "ReplaceSessionBundleAt", // 활동 기록
		"LearnAcquire", "LearnDone", "LearnReport", "journalToActivity", "learnItemKey", "splitTx", "withLiveRun", // 배우기와 정리
		"AutoApply", "RecordSkip", "apply", // 제안과 회고
		"ApplyChanges", "Changes", "MoveOut", // 기기의 사본과 공간 옮기기
		"Forget", "ImportWith", "RenameProduct", // 사람의 명령
		"FillIndex", "Reindex", "migrate", "ClearSessionState", "LearnDue", "LearnStatus", "To",
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	var found []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Begin" {
					found = append(found, d.(*ast.FuncDecl).Name.Name)
				}
				return true
			})
		}
	}
	slices.Sort(found)
	slices.Sort(own)
	if found = slices.Compact(found); !slices.Equal(found, own) {
		t.Errorf("트랜잭션을 스스로 여는 함수:\n%s", strings.Join(found, "\n"))
	}
}

// 한쪽이 올리고 내리는 동안 다른 쪽이 고친다: 핵심인지는 쓰는 트랜잭션 안에서 보므로, 핵심이던 때의 글이 바뀐 버전은 없다.
func TestKeepCore_컴퓨터가_핵심으로_올리는_사이에도_지킨다(t *testing.T) {
	computer := supStore(t)
	m, _ := mustSave(t, computer, personSays(KindRule, "답은 존댓말로 한다", "말투"))
	app, err := Open(computer.path)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.KeepCore = true
	var edited, refused int
	for i := range 40 { // 회마다 둘이 함께 시작한다: 누가 먼저인지는 정해지지 않는다
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, _, err := computer.SetPin(m.ID, i%2 == 0, Who{}); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			switch _, _, err := app.UpdateWith(UpdateInput{ID: m.ID, Body: ptr("앱이 고친 글 " + strconv.Itoa(i)), Who: Who{Actor: ActorAI}}); {
			case err == nil:
				edited++
			case errors.Is(err, ErrKeepCore):
				refused++
			default:
				t.Error(err)
			}
		})
		wg.Wait()
	}
	if edited == 0 || refused == 0 {
		t.Errorf("한쪽 답만 나왔다: 고침 %d, 거절 %d", edited, refused)
	}
	h, err := computer.History(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for _, v := range h {
		if v.Memory.Pinned && v.Action != "pin" || v.Action == "pin" && v.Memory.Body != last {
			t.Errorf("핵심이던 때에 바뀌었다: %d %s", v.Version, v.Action)
		}
		last = v.Memory.Body
	}
}
