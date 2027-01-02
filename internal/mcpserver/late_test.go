package mcpserver

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

const lateOp, lateID = "l-0a1b2c3d4e5f", "m-0a1b2c3d4e5f"

func lateTools(t *testing.T) (Tools, *memory.Store) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	s, err := memory.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return NewTools(s, Options{Actor: memory.ActorAI, TrustLimit: memory.TrustAgent, Project: "project:github.com/me/app"}), s
}

func lateSaveIn(title string, links ...string) SaveIn {
	in := SaveIn{Kind: memory.KindFact, Title: title, Body: "본문", AppliesTo: "user", Source: SourceIn{Kind: memory.SourceSession, Ref: "s"}}
	for _, id := range links {
		in.Links = append(in.Links, LinkIn{ID: id})
	}
	return in
}

func mustSaveIn(t *testing.T, tools Tools, in SaveIn) SaveOut {
	t.Helper()
	out, err := tools.Save(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func seenOf(t *testing.T, s *memory.Store) map[string]memory.Basis {
	t.Helper()
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]memory.Basis{}
	for _, m := range ms {
		seen[m.ID] = memory.Basis{Content: memory.ContentOf(m), At: m.UpdatedAt}
	}
	return seen
}

// withLate는 l을 단 저장소로 run을 부른다.
func withLate(s *memory.Store, l *memory.Late, run func()) {
	s.Late = l
	defer func() { s.Late = nil }()
	run()
}

func tableRows(t *testing.T, s *memory.Store, table string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 답을 잃은 저장이 다시 왔다. 그사이 남이 연결을 뗐거나 이은 기억을 지웠어도, 다시 걸거나 거절하지 않고 처음의 답을 준다.
func TestLate_다시_온_저장은_연결을_다시_걸지_않고_처음의_변경을_답한다(t *testing.T) {
	for _, key := range []string{"", "k1"} {
		for name, meanwhile := range map[string]func(*memory.Store, string) error{
			"뗀 연결": func(s *memory.Store, id string) error {
				_, err := s.Unlink(lateID, id, memory.LinkOriginAI, "", memory.Who{Actor: memory.ActorAI})
				return err
			},
			"지운 기억": func(s *memory.Store, id string) error {
				_, err := s.Forget(memory.ForgetInput{IDs: []string{id}, Reason: "시험"})
				return err
			},
		} {
			t.Run(name+"/"+key, func(t *testing.T) {
				tools, s := lateTools(t)
				other := mustSaveIn(t, tools, lateSaveIn("이을 기억"))
				in := lateSaveIn("이은 기억", other.Memory.ID)
				in.IdempotencyKey = key
				withLate(s, &memory.Late{Op: lateOp, Memory: lateID, Seen: seenOf(t, s)}, func() {
					if out := mustSaveIn(t, tools, in); out.Memory.ID != lateID || out.ChangeID != lateOp || len(out.Memory.Links) != 1 {
						t.Fatalf("%+v", out)
					}
				})
				if err := meanwhile(s, other.Memory.ID); err != nil {
					t.Fatal(err)
				}
				lines := tableRows(t, s, "ledger")
				l := &memory.Late{Op: lateOp, Memory: lateID}
				withLate(s, l, func() {
					if out := mustSaveIn(t, tools, in); out.Memory.ID != lateID || out.ChangeID != lateOp || len(out.Memory.Links) != 0 || !out.Saved {
						t.Fatalf("다시 %+v", out)
					}
				})
				if l.Outcome != memory.LateAlready || tableRows(t, s, "ledger") != lines {
					t.Fatalf("%q 원장 %d, 앞 %d", l.Outcome, tableRows(t, s, "ledger"), lines)
				}
			})
		}
	}
}

// 서버가 이미 받은 키를 새 op로 다시 보낸 저장이다: 기억은 다시 만들지 않고 이 호출의 연결만 op와 함께 적는다.
func TestLate_이미_적용된_키의_저장은_연결을_op와_함께_적는다(t *testing.T) {
	tools, s := lateTools(t)
	in := lateSaveIn("기억")
	in.IdempotencyKey = "k1"
	first := mustSaveIn(t, tools, in)
	other := mustSaveIn(t, tools, lateSaveIn("이을 기억"))
	l := &memory.Late{Op: lateOp, Memory: lateID, Seen: seenOf(t, s)}
	withLate(s, l, func() {
		if out := mustSaveIn(t, tools, in); out.Memory.ID != first.Memory.ID || out.ChangeID != first.ChangeID {
			t.Fatalf("%+v", out)
		}
	})
	if l.Outcome != memory.LateApplied || tableRows(t, s, "memories") != 2 {
		t.Fatalf("%q 기억 %d", l.Outcome, tableRows(t, s, "memories"))
	}
	in.Links = []LinkIn{{ID: other.Memory.ID}} // 인자가 다르면 같은 키의 다른 저장이다
	l = &memory.Late{Op: "l-000000000002", Memory: lateID, Seen: seenOf(t, s)}
	withLate(s, l, func() {
		if _, err := tools.Save(in); err == nil || !errors.Is(l.Err, memory.ErrIdempotencyConflict) {
			t.Fatalf("%v %v", err, l.Err)
		}
	})
}

func TestLate_다시_온_고침은_지워진_기억이어도_성공이다(t *testing.T) {
	tools, s := lateTools(t)
	a, b := mustSaveIn(t, tools, lateSaveIn("한쪽")), mustSaveIn(t, tools, lateSaveIn("다른 쪽"))
	body := "새 본문"
	for op, in := range map[string]UpdateIn{
		"l-000000000001": {ID: a.Memory.ID, Body: &body},
		"l-000000000002": {ID: a.Memory.ID, Link: []LinkIn{{ID: b.Memory.ID}}},
		"l-000000000003": {ID: a.Memory.ID, Action: actionReviewed},
		"l-000000000004": {ID: a.Memory.ID, Action: actionPin},
	} {
		for _, want := range []string{memory.LateApplied, memory.LateAlready} {
			l := &memory.Late{Op: op, Seen: seenOf(t, s)}
			withLate(s, l, func() {
				if out, err := tools.Update(in); err != nil || out.ChangeID != op || out.Memory.ID != a.Memory.ID || l.Outcome != want {
					t.Fatalf("%s: %+v %q %v", op, out, l.Outcome, err)
				}
			})
		}
	}
	if _, err := s.Forget(memory.ForgetInput{IDs: []string{a.Memory.ID}, Reason: "시험"}); err != nil {
		t.Fatal(err)
	}
	l := &memory.Late{Op: "l-000000000001"}
	withLate(s, l, func() {
		if out, err := tools.Update(UpdateIn{ID: a.Memory.ID, Body: &body}); err != nil || out.Memory.ID != "" || l.Outcome != memory.LateAlready {
			t.Fatalf("%+v %q %v", out, l.Outcome, err)
		}
	})
}

// 검사는 지금의 기억을 읽거나 서버와 함께 엄해질 수 있다. 이미 적용된 쓰기를 거절하면 컴퓨터는 적힌 것을 잃은 것으로 안다.
func TestLate_다시_온_쓰기는_지금이라면_거절될_것이어도_처음의_답을_준다(t *testing.T) {
	tools, s := lateTools(t)
	withLate(s, &memory.Late{Op: lateOp, Memory: lateID}, func() { mustSaveIn(t, tools, lateSaveIn("기억")) })
	long, op := strings.Repeat("가", 1500), "l-000000000002"
	withLate(s, &memory.Late{Op: op, Seen: seenOf(t, s)}, func() {
		if _, err := tools.Update(UpdateIn{ID: lateID, Body: &long}); err != nil {
			t.Fatal(err)
		}
	})
	kind, short := memory.KindRule, "짧은 규칙"
	if _, err := tools.Update(UpdateIn{ID: lateID, Kind: &kind, Body: &short}); err != nil {
		t.Fatal(err)
	}
	if _, err := tools.Update(UpdateIn{ID: lateID, Body: &long}); err == nil {
		t.Fatal("규칙의 글이 이 길이면 거절된다는 전제가 깨졌다")
	}
	withLate(s, &memory.Late{Op: op}, func() {
		if out, err := tools.Update(UpdateIn{ID: lateID, Body: &long}); err != nil || out.ChangeID != op || out.Memory.Body != short {
			t.Fatalf("%+v %v", out, err)
		}
	})
	refused := lateSaveIn("기억")
	refused.Kind, refused.Body = memory.KindRule, long
	withLate(s, &memory.Late{Op: lateOp}, func() {
		if out, err := tools.Save(refused); err != nil || out.ChangeID != lateOp {
			t.Fatalf("%+v %v", out, err)
		}
	})
}

// 도구는 오류를 글로 편다. 「나중에 될 거절」과 「끝내 안 될 거절」은 펴기 전의 오류로 가린다.
func TestLate_도구의_오류를_글로_펴기_전에_남긴다(t *testing.T) {
	tools, s := lateTools(t)
	m := mustSaveIn(t, tools, lateSaveIn("기억")).Memory
	seen := seenOf(t, s)
	theirs, mine := "남의 글", "내 글"
	if _, err := tools.Update(UpdateIn{ID: m.ID, Body: &theirs}); err != nil {
		t.Fatal(err)
	}
	l := &memory.Late{Op: lateOp, Seen: seen}
	raw, _ := json.Marshal(UpdateIn{ID: m.ID, Body: &mine})
	withLate(s, l, func() {
		_, err := tools.Call("memory_update", raw, "host-x", "s-1")
		if err == nil || err.Error() != memory.ErrUnseen.Error() || !errors.Is(l.Err, memory.ErrUnseen) || l.Outcome != memory.LateUnseen {
			t.Fatalf("%v %v %q", err, l.Err, l.Outcome)
		}
	})
	if n := tableRows(t, s, "save_requests"); n != 0 {
		t.Fatalf("op가 남았다: %d", n)
	}
	l = &memory.Late{Op: lateOp}
	withLate(s, l, func() {
		if _, err := tools.Call("memory_save", []byte(`{`), "host-x", "s-1"); err == nil || l.Err == nil {
			t.Fatalf("%v %v", err, l.Err)
		}
	})
	l = &memory.Late{Op: lateOp, Memory: lateID, Err: errors.New("앞의 오류")}
	withLate(s, l, func() {
		if mustSaveIn(t, tools, lateSaveIn("된 저장")); l.Err != nil {
			t.Fatal(l.Err)
		}
	})
}

// 이을 기억이 지워졌으면 컴퓨터는 있던 것을 보고 이은 것이다: 틀린 요청이 아니라 본 것이 달라진 것이다.
func TestLate_이을_기억이_사라졌으면_unseen이다(t *testing.T) {
	tools, s := lateTools(t)
	a, b := mustSaveIn(t, tools, lateSaveIn("한쪽")).Memory, mustSaveIn(t, tools, lateSaveIn("다른 쪽")).Memory
	seen := seenOf(t, s)
	if _, err := s.Forget(memory.ForgetInput{IDs: []string{b.ID}, Reason: "시험"}); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"저장": func() error { _, err := tools.Save(lateSaveIn("새 기억", b.ID)); return err },
		"고침": func() error { _, err := tools.Update(UpdateIn{ID: a.ID, Link: []LinkIn{{ID: b.ID}}}); return err },
	} {
		l := &memory.Late{Op: lateOp, Memory: lateID, Seen: seen}
		withLate(s, l, func() {
			if err := run(); err == nil || l.Outcome != memory.LateUnseen {
				t.Fatalf("%s: %q %v", name, l.Outcome, err)
			}
		})
	}
}

func TestLate_상대_날짜는_쓴_때로_바꾼다(t *testing.T) {
	tools, s := lateTools(t)
	made := time.Now().AddDate(0, 0, -5)
	s.Now = func() time.Time { return made }
	in := lateSaveIn("기한")
	in.Body = "3일 뒤에 끝난다"
	withLate(s, &memory.Late{Op: lateOp, Memory: lateID, Recorded: time.Now}, func() {
		out := mustSaveIn(t, tools, in)
		if want := memory.Day(made.AddDate(0, 0, 3)) + "에 끝난다"; out.Memory.Body != want {
			t.Fatalf("%q, 바랐던 것 %q", out.Memory.Body, want)
		}
	})
}

// 키가 이미 적용된 저장이 거는 연결은 하나라도 안 되면 하나도 걸지 않는다. 걸면 연결마다 원장 줄이 하나다.
func TestSave_같은_키로_다시_온_연결은_모두_걸리거나_하나도_걸리지_않는다(t *testing.T) {
	tools, s := lateTools(t)
	in := lateSaveIn("기억")
	in.IdempotencyKey = "k1"
	m := mustSaveIn(t, tools, in).Memory
	a, b := mustSaveIn(t, tools, lateSaveIn("하나")).Memory, mustSaveIn(t, tools, lateSaveIn("둘")).Memory
	who := memory.Who{Actor: memory.ActorAI}
	lines := tableRows(t, s, "ledger")
	if err := s.LinkSaved(m.ID, []memory.LinkTo{{ID: a.ID}, {ID: "m-none"}}, who); !errors.Is(err, memory.ErrNotFound) {
		t.Fatal(err)
	}
	if links, _ := s.LinksOf(m.ID); len(links) != 0 || tableRows(t, s, "ledger") != lines {
		t.Fatalf("반만 걸렸다: %v", links)
	}
	if err := s.LinkSaved(m.ID, []memory.LinkTo{{ID: a.ID}, {ID: m.ID}, {ID: b.ID}, {ID: a.ID}}, who); err != nil {
		t.Fatal(err)
	}
	if links, _ := s.LinksOf(m.ID); len(links) != 2 || tableRows(t, s, "ledger") != lines+2 {
		t.Fatalf("연결 %v, 원장 %d", links, tableRows(t, s, "ledger")-lines)
	}
}

func TestNamed_쓰기가_이름을_댄_기억을_준다(t *testing.T) {
	tools, _ := lateTools(t)
	in := lateSaveIn("옛 값")
	in.Topic = "포트"
	old := mustSaveIn(t, tools, in)
	in = lateSaveIn("새 값")
	in.Topic = "포트"
	now := mustSaveIn(t, tools, in)
	for name, c := range map[string]struct {
		tool, args string
		want       []string
	}{
		"새 저장":    {"memory_save", `{"title":"x"}`, nil},
		"저장":      {"memory_save", `{"supersedes":["m-2","m-1"],"links":[{"id":"m-3"},{"id":"m-1"}]}`, []string{"m-1", "m-2", "m-3"}},
		"고침":      {"memory_update", `{"id":"m-9","link":[{"id":"m-1"}],"unlink":[{"id":"m-2"}]}`, []string{"m-1", "m-2", "m-9"}},
		"변경 되돌리기": {"memory_revert", `{"change":"` + now.ChangeID + `"}`, []string{old.Memory.ID, now.Memory.ID}},
	} {
		got, err := tools.Named(c.tool, json.RawMessage(c.args))
		slices.Sort(c.want)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v, 바랐던 것 %v", name, got, err, c.want)
		}
	}
	if _, err := tools.Named("memory_find", nil); !errors.Is(err, ErrUnknownTool) {
		t.Error(err)
	}
	if _, err := tools.Named("memory_save", json.RawMessage(`{`)); err == nil {
		t.Error("읽지 못한 입력에 오류가 없다")
	}
}

// 빈 id를 떼는 고침은 이미 받은 것이다: 쓴 사람은 성공으로 들었으니, 뗄 것이 없을 뿐 나머지는 적는다.
func TestLate_빈_id를_떼는_늦은_고침의_글을_버리지_않는다(t *testing.T) {
	tools, s := lateTools(t)
	m := mustSaveIn(t, tools, lateSaveIn("기억")).Memory
	body := "고친 글"
	withLate(s, &memory.Late{Op: lateOp, Seen: seenOf(t, s)}, func() {
		if _, err := tools.Update(UpdateIn{ID: m.ID, Body: &body, Unlink: []UnlinkIn{{}}}); err != nil {
			t.Fatal(err)
		}
	})
	if got, err := s.Get(m.ID); err != nil || got.Body != body {
		t.Errorf("%q %v", got.Body, err)
	}
}
