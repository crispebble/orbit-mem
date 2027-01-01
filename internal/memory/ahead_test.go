package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// aheadWorld는 서버, 그것을 받은 사본, 사본을 복사해 기다리는 쓰기를 돌린 미리 본 파일이다.
type aheadWorld struct {
	t       *testing.T
	server  *Store
	c       *clock
	replica string
	ahead   string
	made    int // 만든 미리 본 파일의 수
	ops     int
}

func newAheadWorld(t *testing.T) *aheadWorld {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	server, c := newTestStore(t)
	return &aheadWorld{t: t, server: server, c: c, replica: filepath.Join(t.TempDir(), "memory.db")}
}

// open은 path를 쓰기로 연다. 시험이 끝날 때 닫는다.
func (w *aheadWorld) open(path string) *Store {
	testtier.Heavy(w.t, "SQLite")
	w.t.Helper()
	s, err := Open(path)
	if err != nil {
		w.t.Fatal(err)
	}
	s.Now = w.c.now
	w.t.Cleanup(func() { s.Close() })
	return s
}

// receive는 서버에서 바뀐 것을 사본에 받는다.
func (w *aheadWorld) receive() {
	w.t.Helper()
	r := w.open(w.replica)
	pull(w.t, w.server, r, 500)
	r.Close()
}

// pend는 사본을 새 미리 본 파일로 복사하고 writes를 기다리는 쓰기로 차례로 돌린다. 앞의 파일은 지운다.
func (w *aheadWorld) pend(writes ...func(*Store) error) {
	w.t.Helper()
	if w.ahead != "" {
		for _, p := range []string{w.ahead, w.ahead + "-wal", w.ahead + "-shm"} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				w.t.Fatal(err)
			}
		}
	}
	w.made++
	w.ahead = filepath.Join(filepath.Dir(w.replica), fmt.Sprintf("ahead-%d.db", w.made))
	r := w.open(w.replica)
	if _, err := r.DB().Exec(`VACUUM INTO ?`, w.ahead); err != nil {
		w.t.Fatal(err)
	}
	r.Close()
	a := w.open(w.ahead)
	if err := a.MarkAhead(); err != nil {
		w.t.Fatal(err)
	}
	for _, run := range writes {
		w.c.t = w.c.t.Add(1e9)
		w.ops++
		if err := asLate(a, &Late{Op: fmt.Sprintf("l-%012x", w.ops), First: true}, w.c.t, w.c.t, run); err != nil {
			w.t.Fatal(err)
		}
	}
	a.Close()
}

func (w *aheadWorld) view() *Store {
	testtier.Heavy(w.t, "SQLite")
	w.t.Helper()
	s, info, err := OpenAhead(w.replica, w.ahead)
	if err != nil || info.State != SchemaOK {
		w.t.Fatalf("미리 본 파일 열기: %+v %v", info, err)
	}
	s.Now = w.c.now
	w.t.Cleanup(func() { s.Close() })
	return s
}

var (
	mineWho  = Who{Actor: ActorAI, Session: "mine", Host: "claude"}
	theirWho = Who{Actor: ActorAI, Session: "theirs", Host: "codex"}
)

// coreRule은 상시 핵심 규칙 하나를 who의 저장으로 만드는 쓰기다.
func coreRule(title string, who Who) func(*Store) error {
	return saveBy(SaveInput{Kind: KindRule, Title: title, Body: "본문 " + title, Scope: ScopeGlobal, Pin: true,
		Source: Source{Kind: SourceQuote, Excerpt: title}, Who: who})
}

func retitle(id, title string, who Who) func(*Store) error {
	return func(s *Store) error {
		_, _, err := s.UpdateWith(UpdateInput{ID: id, Title: &title, Who: who})
		return err
	}
}

func remove(id string, who Who) func(*Store) error {
	return func(s *Store) error {
		state := StateRemoved
		_, _, err := s.UpdateWith(UpdateInput{ID: id, State: &state, Action: "remove", Who: who})
		return err
	}
}

func changeTitles(t *testing.T, s *Store, host, session string) []string {
	t.Helper()
	lines, err := s.CoreChangesSince(host, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range lines {
		out = append(out, string(l.Label)+" "+l.Title)
	}
	return out
}

func TestOpenAhead_기억은_미리_본_파일에서_읽는다(t *testing.T) {
	w := newAheadWorld(t)
	old := quoteSave(t, w.server, "서버에 있던 기억", "")
	w.receive()
	w.pend(retitle(old.ID, "아직 보내지 않은 제목", mineWho))
	s := w.view()
	if m, err := s.Get(old.ID); err != nil || m.Title != "아직 보내지 않은 제목" {
		t.Fatalf("읽은 것: %q %v", m.Title, err)
	}
	if s.Path() != w.ahead {
		t.Errorf("Path: %q", s.Path())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSession("claude", "s", MarkShown, old.ID); err == nil {
		t.Error("닫은 뒤에도 세션 상태의 연결이 열려 있다")
	}
}

func TestOpenAhead_하나라도_열지_못하면_오류고_나쁜_쪽의_상태를_준다(t *testing.T) {
	w := newAheadWorld(t)
	w.receive()
	w.pend()
	missing := filepath.Join(filepath.Dir(w.replica), "none.db")
	for name, p := range map[string][2]string{"사본 없음": {missing, w.ahead}, "미리 본 파일 없음": {w.replica, missing}} {
		s, info, err := OpenAhead(p[0], p[1])
		if s != nil || !errors.Is(err, fs.ErrNotExist) || info.State != SchemaMissing {
			t.Errorf("%s: %v %+v %v", name, s, info, err)
		}
	}
}

// setState는 path의 DB를 state로 보이게 만든다.
func setState(t *testing.T, path string, state SchemaState) {
	testtier.Heavy(t, "SQLite")
	t.Helper()
	if state == SchemaEmpty {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	v := map[SchemaState]int{SchemaOK: SchemaVersion, SchemaOlder: SchemaVersion - 1, SchemaNewer: SchemaVersion + 1}[state]
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE meta SET value=? WHERE key=?`, fmt.Sprint(v), metaSchemaVersion); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAhead_두_파일의_스키마_상태_가운데_나쁜_쪽을_준다(t *testing.T) {
	for _, c := range []struct{ replica, ahead, want SchemaState }{
		{SchemaNewer, SchemaOK, SchemaNewer}, {SchemaOK, SchemaNewer, SchemaNewer},
		{SchemaOlder, SchemaOK, SchemaOlder}, {SchemaOK, SchemaOlder, SchemaOlder},
		{SchemaEmpty, SchemaOK, SchemaEmpty}, {SchemaOK, SchemaEmpty, SchemaEmpty},
		{SchemaNewer, SchemaOlder, SchemaNewer}, {SchemaOlder, SchemaNewer, SchemaNewer},
		{SchemaOlder, SchemaEmpty, SchemaOlder}, {SchemaEmpty, SchemaOlder, SchemaOlder},
		{SchemaNewer, SchemaEmpty, SchemaNewer}, {SchemaEmpty, SchemaNewer, SchemaNewer},
	} {
		t.Run(string(c.replica)+"+"+string(c.ahead), func(t *testing.T) {
			w := newAheadWorld(t)
			w.receive()
			w.pend()
			setState(t, w.replica, c.replica)
			setState(t, w.ahead, c.ahead)
			s, info, err := OpenAhead(w.replica, w.ahead)
			if err != nil || info.State != c.want {
				t.Fatalf("%+v %v, 바라는 상태 %s", info, err, c.want)
			}
			s.Close()
		})
	}
}

// SQLite는 마지막 연결이 닫힐 때 -wal 파일을 지운다. 남아 있으면 사본의 연결이 닫히지 않은 것이다.
func TestOpenAhead_미리_본_파일을_열지_못하면_사본의_연결을_남기지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	w.receive()
	held := func() bool {
		_, err := os.Stat(w.replica + "-wal")
		return err == nil
	}
	s, _, err := OpenRead(w.replica)
	if err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Fatal("연 동안에 -wal이 없어 이 방법으로는 볼 수 없다")
	}
	s.Close()
	if held() {
		t.Fatal("닫은 뒤에 -wal이 남아 이 방법으로는 볼 수 없다")
	}
	if _, _, err := OpenAhead(w.replica, filepath.Join(filepath.Dir(w.replica), "none.db")); err == nil {
		t.Fatal("없는 파일을 열었다")
	}
	if held() {
		t.Error("사본의 연결이 남았다")
	}
}

// 세션이 무엇을 받았는지는 사본에 적어, 미리 본 파일을 버리고 새로 만들어도 남는다.
func TestOpenAhead_세션_상태는_사본에_적어_파일을_새로_만들어도_남는다(t *testing.T) {
	w := newAheadWorld(t)
	m := quoteSave(t, w.server, "서버에 있던 기억", "")
	w.receive()
	w.pend(coreRule("기다리는 규칙", mineWho))
	before := func() map[string][]string {
		r := w.open(w.replica)
		defer r.Close()
		return dumpOf(t, r, lateTables...)
	}
	had := before()

	s := w.view()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SaveSessionBundleAt("claude", "s", "묶음", []string{m.ID}, 1))
	done, err := s.SwapSessionBundleAt("claude", "s", []string{m.ID}, "새 묶음", []string{m.ID, "m-2"}, []string{"m-gone"}, 1)
	must(err)
	if !done {
		t.Fatal("묶음을 바꾸지 못했다")
	}
	done, err = s.ReplaceSessionBundleAt("claude", "s", "다시 만든 묶음", []string{m.ID}, []string{"m-2"}, 1)
	must(err)
	if !done {
		t.Fatal("묶음을 다시 만들지 못했다")
	}
	must(s.MarkSession("claude", "s", MarkShown, m.ID))
	must(s.SaveDelegation("claude", "s", "worker", "맡긴 일"))
	must(s.SaveDelegation("claude", "s", "other", "가져가지 않은 일"))
	if text, ok, err := s.TakeDelegation("claude", "s", "worker", "w1"); err != nil || !ok || text != "맡긴 일" {
		t.Fatalf("위임: %q %v %v", text, ok, err)
	}
	must(s.SetChangeSeen("claude", ChangeSeen{Row: 1, Session: "s"}))
	must(s.SetStateMeta("told", "값"))
	if got := s.Meta("told"); got != "" {
		t.Errorf("Meta는 미리 본 파일을 읽는다: %q", got)
	}
	s.Close()
	sameDump(t, had, before()) // 사본의 기억 표에는 아무것도 적지 않는다

	w.pend(coreRule("기다리는 규칙", mineWho))
	for name, s := range map[string]*Store{"새 미리 본 파일": w.view(), "사본": w.open(w.replica)} {
		if text, ids, ok := s.SessionBundle("claude", "s"); !ok || text != "다시 만든 묶음" || !slices.Equal(ids, []string{m.ID}) {
			t.Errorf("%s 묶음: %q %v %v", name, text, ids, ok)
		}
		if s.SessionBundleAt("claude", "s") == 0 {
			t.Errorf("%s: 묶음의 때가 없다", name)
		}
		if !s.SessionMarks("claude", "s", MarkShown)[m.ID] || !s.SessionMarks("claude", "s", MarkBundle)["m-2"] {
			t.Errorf("%s: 표시가 없다", name)
		}
		if row, ok := s.SessionLedgerRow("claude", "s"); !ok || row != 1 {
			t.Errorf("%s 원장 자리: %d %v", name, row, ok)
		}
		if text, ok, err := s.TakeDelegation("claude", "s", "worker", "w1"); err != nil || !ok || text != "맡긴 일" {
			t.Errorf("%s 가져간 위임: %q %v %v", name, text, ok, err)
		}
		if c, ok := s.ChangeSeenOf("claude"); !ok || c.Row != 1 || c.Session != "s" {
			t.Errorf("%s 보는 이의 자리: %+v %v", name, c, ok)
		}
		if got := s.StateMeta("told"); got != "값" {
			t.Errorf("%s StateMeta: %q", name, got)
		}
	}

	s = w.view()
	must(s.MarkSessionLedgerRow("claude", "s2", 3))
	if row, ok := s.SessionLedgerRow("claude", "s2"); !ok || row != 3 {
		t.Errorf("원장 자리: %d %v", row, ok)
	}
	must(s.DropDelegations("claude", "s"))
	if _, ok, _ := s.TakeDelegation("claude", "s", "other", "w2"); ok {
		t.Error("지운 위임이 남았다")
	}
	must(s.ResetSession("claude", "s"))
	if _, _, ok := w.open(w.replica).SessionBundle("claude", "s"); ok {
		t.Error("reset이 사본의 묶음을 지우지 않았다")
	}
	if len(w.open(w.replica).SessionMarks("claude", "s", MarkShown)) != 0 {
		t.Error("reset이 사본의 표시를 지우지 않았다")
	}
	must(s.SaveSessionBundle("claude", "s3", "묶음", nil))
	w.c.t = w.c.t.AddDate(0, 0, 40)
	must(s.PruneSessionState(30))
	if _, _, ok := w.open(w.replica).SessionBundle("claude", "s3"); ok {
		t.Error("오래된 묶음이 사본에 남았다")
	}
}

// 복사에는 그때의 세션 상태도 따라온다. 그 뒤에 사본에 적힌 것이 보이면 읽는 곳이 사본이다.
func TestOpenAhead_복사한_뒤에_사본에_적힌_세션_상태를_읽는다(t *testing.T) {
	w := newAheadWorld(t)
	w.receive()
	w.pend()
	s := w.view()
	r := w.open(w.replica)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.SaveSessionBundleAt("claude", "s", "묶음", []string{"m-1"}, 2))
	must(r.MarkSession("claude", "s", MarkShown, "m-1"))
	must(r.SaveDelegation("claude", "s", "worker", "맡긴 일"))
	if _, ok, err := r.TakeDelegation("claude", "s", "worker", "w1"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	must(r.SetChangeSeen("claude", ChangeSeen{Row: 2}))
	must(r.SetStateMeta("told", "값"))
	if text, ids, ok := s.SessionBundle("claude", "s"); !ok || text != "묶음" || len(ids) != 1 {
		t.Errorf("묶음: %q %v %v", text, ids, ok)
	}
	if s.SessionBundleAt("claude", "s") != w.c.t.UnixMilli() {
		t.Errorf("묶음의 때: %d", s.SessionBundleAt("claude", "s"))
	}
	if !s.SessionMarks("claude", "s", MarkShown)["m-1"] {
		t.Error("표시가 없다")
	}
	if text, ok, err := s.TakeDelegation("claude", "s", "worker", "w1"); err != nil || !ok || text != "맡긴 일" {
		t.Errorf("가져간 위임: %q %v %v", text, ok, err)
	}
	if c, ok := s.ChangeSeenOf("claude"); !ok || c.Row != 2 {
		t.Errorf("보는 이의 자리: %+v %v", c, ok)
	}
	if got := s.StateMeta("told"); got != "값" {
		t.Errorf("StateMeta: %q", got)
	}
	// 시작되지 않은 채 한도를 넘긴 위임은 사본에서 지운다.
	must(r.SaveDelegation("claude", "s", "late", "늦은 일"))
	w.c.t = w.c.t.Add(DelegationTTL + 1e9)
	if _, ok, err := s.TakeDelegation("claude", "s", "late", "w2"); err != nil || ok {
		t.Fatal("한도를 넘긴 위임을 가져갔다", err)
	}
	var waiting int
	must(r.db.QueryRow(`SELECT COUNT(*) FROM session_bundles WHERE text='늦은 일'`).Scan(&waiting))
	if waiting != 0 {
		t.Error("한도를 넘긴 대기 줄이 사본에 남았다")
	}
}

// 기다리는 줄 둘 사이의 때로 물어도 자리는 복사한 끝을 넘지 않는다.
func TestChanges_때로_찾는_원장_자리도_복사한_끝을_넘지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	quoteSave(t, w.server, "서버에 있던 기억", "")
	w.receive()
	w.pend(coreRule("첫째로 기다리는 규칙", mineWho), coreRule("둘째로 기다리는 규칙", mineWho))
	server, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	if row, err := w.view().LedgerRowBefore(w.c.t.UnixMilli() - 1); err != nil || row != server {
		t.Fatalf("자리: %d, 서버 %d %v", row, server, err)
	}
}

// 쓰기의 종류마다, 기억 표의 줄이 바뀐 기억은 모두 아직 보내지 않은 것이다.
func TestUnsent_어느_종류의_쓰기든_바꾼_기억은_참이다(t *testing.T) {
	// 기억 id로 견주는 표와 칸
	tables := []struct{ name, id string }{{"memories", "id"}, {"memory_versions", "memory_id"}, {"sources", "memory_id"}}
	for _, k := range lateKinds {
		t.Run(k.name, func(t *testing.T) {
			w := newAheadWorld(t)
			kase := k.setup(t, w.server)
			w.receive()
			w.pend()
			changedOf := func(a *Store) map[string]string {
				out := map[string]string{}
				for _, table := range tables {
					r, err := a.db.Query(`SELECT ` + table.id + `, COUNT(*) FROM ` + table.name + ` GROUP BY 1`)
					if err != nil {
						t.Fatal(err)
					}
					for r.Next() {
						var id string
						var n int
						if err := r.Scan(&id, &n); err != nil {
							t.Fatal(err)
						}
						out[id] += fmt.Sprintf("%s=%d;", table.name, n)
					}
					r.Close()
				}
				ms, err := a.List()
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range ms {
					out[m.ID] += fmt.Sprintf("%d %s %v %s %s", m.Version, m.State, m.Pinned, m.Title, m.Body)
				}
				return out
			}
			a := w.open(w.ahead)
			before := changedOf(a)
			w.c.t = w.c.t.Add(1e9)
			if err := asLate(a, &Late{Op: lateOp, First: true}, w.c.t, w.c.t, kase.run); err != nil {
				t.Fatal(err)
			}
			after := changedOf(a)
			s := w.view()
			for id, now := range after {
				if now != before[id] && !s.Unsent(id) {
					t.Errorf("%s: 바뀌었는데 거짓이다\n앞 %s\n뒤 %s", id, before[id], now)
				}
			}
		})
	}
}

// 사본의 다음 줄과 미리 본 파일의 다음 줄은 줄 번호가 같은 다른 줄이다.
func TestChanges_미리_본_줄은_듣지_않고_서버의_다음_줄은_한_번_듣는다(t *testing.T) {
	w := newAheadWorld(t)
	core := quoteSave(t, w.server, "서버의 핵심", "")
	if _, _, err := w.server.SetPin(core.ID, true, Who{}); err != nil {
		t.Fatal(err)
	}
	w.receive()
	pending := coreRule("다른 세션이 끊긴 동안 만든 규칙", theirWho)
	w.pend(pending)

	s := w.view()
	cap, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	head, err := s.LedgerHead()
	if err != nil || head != cap {
		t.Fatalf("원장 끝: %d, 서버 %d %v", head, cap, err)
	}
	if row, err := s.LedgerRowBefore(w.c.t.UnixMilli() - 1); err != nil || row != cap {
		t.Fatalf("미리 본 줄 앞의 자리: %d, 서버 %d %v", row, cap, err)
	}
	if err := s.SaveSessionBundleAt("claude", "s", "묶음", nil, head); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: head}); err != nil {
		t.Fatal(err)
	}
	if view, err := s.ChangesFor("claude"); err != nil || len(view.Lines) != 0 || view.Head != cap {
		t.Fatalf("미리 본 줄을 들었다: %+v %v", view, err)
	}
	if got := changeTitles(t, s, "claude", "s"); len(got) != 0 {
		t.Fatalf("미리 본 줄을 들었다: %v", got)
	}
	s.Close()

	w.c.t = w.c.t.Add(1e9)
	if err := retitle(core.ID, "서버에서 고친 핵심", theirWho)(w.server); err != nil {
		t.Fatal(err)
	}
	w.receive()
	w.pend(pending)
	s = w.view()
	want := []string{"edit 서버에서 고친 핵심"}
	if got := changeTitles(t, s, "claude", "s"); !slices.Equal(got, want) {
		t.Fatalf("서버의 다음 줄: %v", got)
	}
	view, err := s.ChangesFor("claude")
	if err != nil || len(view.Lines) != 1 || view.Lines[0].Title != "서버에서 고친 핵심" {
		t.Fatalf("바뀐 것: %+v %v", view, err)
	}
	if err := s.SetChangeSeen("claude", ChangeSeen{Row: view.Head}); err != nil {
		t.Fatal(err)
	}
	if view, err = s.ChangesFor("claude"); err != nil || len(view.Lines) != 0 {
		t.Fatalf("두 번 들었다: %+v %v", view, err)
	}
}

// 원장 자리가 없는 세션은 때로 고르지만, 그래도 서버에 적힌 것만 듣는다.
func TestChanges_원장_자리가_없는_세션도_미리_본_줄은_듣지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	w.receive()
	s0 := w.open(w.replica)
	if err := s0.SaveSessionBundle("claude", "s", "묶음", nil); err != nil {
		t.Fatal(err)
	}
	s0.Close()
	w.pend(coreRule("다른 세션이 끊긴 동안 만든 규칙", theirWho))
	if got := changeTitles(t, w.view(), "claude", "s"); len(got) != 0 {
		t.Fatalf("미리 본 줄을 들었다: %v", got)
	}
}

// 「바뀐 것」의 제목과 무슨 일인지는 서버에 적힌 대로다. 아직 보내지 않은 고침과 치움은 섞지 않는다.
func TestChanges_서버의_변경을_말할_때_미리_본_고침을_섞지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	core := quoteSave(t, w.server, "서버의 핵심", "")
	if _, _, err := w.server.SetPin(core.ID, true, Who{}); err != nil {
		t.Fatal(err)
	}
	head, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	w.c.t = w.c.t.Add(1e9)
	if err := retitle(core.ID, "서버에서 고친 핵심", theirWho)(w.server); err != nil {
		t.Fatal(err)
	}
	w.receive()
	w.pend(retitle(core.ID, "아직 보내지 않은 제목", mineWho), remove(core.ID, mineWho))
	s := w.view()
	if err := s.SaveSessionBundleAt("claude", "s", "묶음", nil, head); err != nil {
		t.Fatal(err)
	}
	want := []string{"edit 서버에서 고친 핵심"}
	if got := changeTitles(t, s, "claude", "s"); !slices.Equal(got, want) {
		t.Fatalf("바뀐 것: %v", got)
	}
}

// sameChanges는 미리 본 저장소가 알리는 「바뀐 것」이 사본이 알리는 것과 같은지 본다.
func sameChanges(t *testing.T, w *aheadWorld, viewer string) ChangesView {
	t.Helper()
	replica := w.open(w.replica)
	defer replica.Close()
	want, err := replica.ChangesFor(viewer)
	if err != nil {
		t.Fatal(err)
	}
	got, err := w.view().ChangesFor(viewer)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("미리 본 저장소 %+v\n사본 %+v", got, want)
	}
	return got
}

// aiFact는 AI가 추론해 저장한 사실이고, sameQuoted는 같은 글을 사용자의 말과 함께 다시 저장하는 것이다.
func aiFact(who Who) SaveInput {
	return SaveInput{Kind: KindFact, Title: "빌드는 컨테이너에서 한다", Body: "본문", Scope: ScopeGlobal,
		Source: Source{Kind: SourceSession, Ref: "s"}, Who: who}
}

func sameQuoted(who Who) SaveInput {
	in := aiFact(who)
	in.Source = Source{Kind: SourceQuote, Excerpt: "빌드는 컨테이너에서 해"}
	return in
}

func (w *aheadWorld) serverDoes(writes ...func(*Store) error) {
	w.t.Helper()
	for _, write := range writes {
		w.c.t = w.c.t.Add(1e9)
		if err := write(w.server); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *aheadWorld) seen(viewer string) {
	w.t.Helper()
	head, err := w.server.LedgerHead()
	if err != nil {
		w.t.Fatal(err)
	}
	w.receive()
	r := w.open(w.replica)
	defer r.Close()
	if err := r.SetChangeSeen(viewer, ChangeSeen{Row: head}); err != nil {
		w.t.Fatal(err)
	}
}

// 안 보낸 되돌리기가 사용자 말 출처를 떼어도, 서버의 기억은 사용자 말을 가진 채라 그 고침을 알린다.
func TestChanges_안_보낸_쓰기가_사용자_말을_떼어도_서버의_줄을_알린다(t *testing.T) {
	w := newAheadWorld(t)
	var m Memory
	w.serverDoes(func(s *Store) error {
		var err error
		m, _, err = s.SaveWith(aiFact(theirWho))
		return err
	}, saveBy(sameQuoted(theirWho)))
	quote := lastLedger(t, w.server)
	w.seen("claude")
	w.serverDoes(retitle(m.ID, "빌드는 늘 컨테이너에서 한다", theirWho))
	w.receive()
	w.pend(func(s *Store) error { _, err := s.Revert(quote, mineWho); return err })
	got := sameChanges(t, w, "claude")
	if len(got.Lines) != 1 || got.Lines[0].Title != "빌드는 늘 컨테이너에서 한다" {
		t.Fatalf("바뀐 것: %+v", got)
	}
}

// 반대로 안 보낸 저장이 사용자 말을 더해도, 서버에 사용자 말이 없는 기억의 고침은 알리지 않는다.
func TestChanges_안_보낸_쓰기가_사용자_말을_더해도_알리지_않을_줄은_알리지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	var m Memory
	w.serverDoes(func(s *Store) error {
		var err error
		m, _, err = s.SaveWith(aiFact(theirWho))
		return err
	})
	w.seen("claude")
	w.serverDoes(retitle(m.ID, "빌드는 늘 컨테이너에서 한다", theirWho))
	w.receive()
	again := sameQuoted(mineWho)
	again.Title = "빌드는 늘 컨테이너에서 한다"
	w.pend(saveBy(again))
	if got, err := w.view().Get(m.ID); err != nil || !hasUserWords(got) {
		t.Fatalf("안 보낸 저장이 사용자 말을 더하지 않았다: %+v %v", got, err)
	}
	if got := sameChanges(t, w, "claude"); len(got.Lines) != 0 {
		t.Fatalf("알리지 않을 줄: %+v", got)
	}
}

// 세션의 묶음은 낡은 미리 본 파일의 기억으로 만들었으므로, 사본에 온 뒤의 줄은 아직 못 본 것이다.
func TestChanges_미리_본_파일이_사본보다_낡으면_그_뒤의_서버_줄을_한_번_말한다(t *testing.T) {
	w := newAheadWorld(t)
	core := quoteSave(t, w.server, "서버의 핵심", "")
	if _, _, err := w.server.SetPin(core.ID, true, Who{}); err != nil {
		t.Fatal(err)
	}
	w.receive()
	w.pend(coreRule("기다리는 규칙", mineWho))
	copied, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	w.serverDoes(retitle(core.ID, "서버에서 고친 핵심", theirWho))
	w.receive()
	s := w.view()
	head, err := s.LedgerHead()
	if err != nil || head != copied {
		t.Fatalf("원장 끝: %d, 복사한 때 %d %v", head, copied, err)
	}
	if row, err := s.LedgerRowBefore(w.c.t.UnixMilli() - 1); err != nil || row != copied {
		t.Fatalf("때로 찾은 자리: %d, 복사한 때 %d %v", row, copied, err)
	}
	if err := s.SaveSessionBundleAt("claude", "s", "묶음", []string{core.ID}, head); err != nil {
		t.Fatal(err)
	}
	lines, err := s.CoreChangesSince("claude", "s", nil)
	if err != nil || len(lines) != 1 || lines[0].Title != "서버에서 고친 핵심" {
		t.Fatalf("요청 훅: %+v %v", lines, err)
	}
	if again, err := s.CoreChangesSince("claude", "s", map[string]bool{lines[0].ChangeID: true}); err != nil || len(again) != 0 {
		t.Fatalf("두 번 말한다: %+v %v", again, err)
	}
}

func TestChanges_다른_컴퓨터가_치운_기억은_안_보낸_고침이_있어도_서버의_제목으로_말한다(t *testing.T) {
	w := newAheadWorld(t)
	core := quoteSave(t, w.server, "서버의 핵심", "")
	if _, _, err := w.server.SetPin(core.ID, true, Who{}); err != nil {
		t.Fatal(err)
	}
	head, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	w.serverDoes(remove(core.ID, theirWho))
	w.receive()
	w.pend(retitle(core.ID, "아직 보내지 않은 제목", mineWho))
	s := w.view()
	if err := s.SaveSessionBundleAt("claude", "s", "묶음", nil, head); err != nil {
		t.Fatal(err)
	}
	if got := changeTitles(t, s, "claude", "s"); !slices.Equal(got, []string{"remove 서버의 핵심"}) {
		t.Fatalf("바뀐 것: %v", got)
	}
}

// 이 컴퓨터에서 공간으로 옮긴 기억은 곁의 저장소에서 읽는다. 곁이 미리 본 저장소여도 서버의 모습으로 말한다.
func TestChanges_곁의_저장소가_미리_본_것이면_그_사본에서_읽는다(t *testing.T) {
	w := newAheadWorld(t)
	core := quoteSave(t, w.server, "서버의 핵심", "")
	if _, _, err := w.server.SetPin(core.ID, true, Who{}); err != nil {
		t.Fatal(err)
	}
	from := w.c.t.UnixMilli() + 1
	w.serverDoes(retitle(core.ID, "옮기기 전에 고친 핵심", theirWho))
	w.receive()
	localPath := filepath.Join(t.TempDir(), "local.db")
	if _, err := w.server.DB().Exec(`VACUUM INTO ?`, localPath); err != nil {
		t.Fatal(err)
	}
	local := w.open(localPath)
	if _, err := local.DB().Exec(`DELETE FROM memories WHERE id=?`, core.ID); err != nil {
		t.Fatal(err)
	}
	w.pend(retitle(core.ID, "아직 보내지 않은 제목", mineWho))
	beside := []*Store{w.view()}
	lines, err := local.CoreChangesAcross("claude", "s", from, nil, beside...)
	if err != nil || len(lines) != 1 || lines[0].Title != "옮기기 전에 고친 핵심" {
		t.Fatalf("바뀐 것: %+v %v", lines, err)
	}
	if m, err := beside[0].Get(core.ID); err != nil || m.Title != "아직 보내지 않은 제목" {
		t.Errorf("부른 쪽의 곁 저장소가 바뀌었다: %q %v", m.Title, err)
	}
}

// 끊긴 동안 이 세션이 저장한 것은 보내기 전에도, 보낸 뒤에도 남의 것이 아니다.
func TestSession_끊긴_동안의_저장은_남의_것으로_들리지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	w.receive()
	s0 := w.open(w.replica)
	if err := s0.SaveSessionBundleAt("claude", "mine", "묶음", nil, 0); err != nil {
		t.Fatal(err)
	}
	s0.Close()
	w.c.t = w.c.t.Add(1e9)
	save := coreRule("이 세션이 끊긴 동안 만든 규칙", mineWho)
	w.pend(save)
	check := func(when string, s *Store) {
		t.Helper()
		if got := changeTitles(t, s, "claude", "mine"); len(got) != 0 {
			t.Errorf("%s: 제 저장을 남의 것으로 들었다: %v", when, got)
		}
		if touched, err := s.TouchedBySession("claude", "mine"); err != nil || len(touched) != 1 {
			t.Errorf("%s: 이 세션이 건드린 것: %v %v", when, touched, err)
		}
	}
	check("보내기 전", w.view())
	if err := save(w.server); err != nil {
		t.Fatal(err)
	}
	w.receive()
	w.pend()
	check("보낸 뒤", w.view())
}

func TestUnsent_복사한_뒤의_줄이_다룬_기억과_변경만_참이다(t *testing.T) {
	w := newAheadWorld(t)
	save := func(title string) Memory { return quoteSave(t, w.server, title, "") }
	edited, left, right, removed, changed, kept := save("고칠 것"), save("왼쪽"), save("오른쪽"), save("치울 것"), save("되돌릴 것"), save("그대로")
	if err := retitle(changed.ID, "서버에서 고친 것", Who{})(w.server); err != nil {
		t.Fatal(err)
	}
	change := lastLedger(t, w.server)
	w.receive()
	var made Memory
	w.pend(
		func(s *Store) error {
			var err error
			made, _, err = s.SaveWith(lateSave("끊긴 동안 만든 것", "본문", ""))
			return err
		},
		retitle(edited.ID, "끊긴 동안 고친 것", mineWho),
		func(s *Store) error { _, err := s.Relink(left.ID, []LinkTo{{ID: right.ID}}, nil, mineWho); return err },
		remove(removed.ID, mineWho),
		func(s *Store) error { _, err := s.Revert(change, mineWho); return err },
	)
	s := w.view()
	es, err := s.Ledger(LedgerFilter{Limit: 5})
	if err != nil || len(es) != 5 {
		t.Fatalf("기다리는 줄: %d %v", len(es), err)
	}
	for _, id := range []string{made.ID, edited.ID, left.ID, right.ID, removed.ID, changed.ID, change} {
		if !s.Unsent(id) {
			t.Errorf("%s: 아직 보내지 않은 것이 거짓이다", id)
		}
	}
	for _, e := range es {
		if !s.Unsent(e.ID) {
			t.Errorf("줄 %s(%s)가 거짓이다", e.ID, e.ProposalKind)
		}
	}
	for _, id := range []string{kept.ID, "m-000000000000", ""} {
		if s.Unsent(id) {
			t.Errorf("%q: 서버에서 온 것이 참이다", id)
		}
	}
	plain := w.open(w.replica)
	for _, id := range []string{kept.ID, changed.ID, change} {
		if plain.Unsent(id) || w.server.Unsent(id) {
			t.Errorf("%s: 보통의 파일에서 참이다", id)
		}
	}
}

// 복사한 때의 자리는 한 번만 적는다. 기다리는 쓰기를 돌린 뒤에 다시 불러도 그 줄들은 서버의 것이 되지 않는다.
func TestOpenAhead_복사한_자리는_다시_적어도_옮기지_않는다(t *testing.T) {
	w := newAheadWorld(t)
	quoteSave(t, w.server, "서버에 있던 기억", "")
	w.receive()
	w.pend(coreRule("기다리는 규칙", mineWho))
	a := w.open(w.ahead)
	if err := a.MarkAhead(); err != nil {
		t.Fatal(err)
	}
	server, err := w.server.LedgerHead()
	if err != nil {
		t.Fatal(err)
	}
	if head, err := a.LedgerHead(); err != nil || head != server {
		t.Errorf("원장 끝: %d, 서버 %d %v", head, server, err)
	}
}

// 아직 보내지 않은 핵심은 사본에 줄이 없지만 지워진 것이 아니다.
func TestOpenAhead_보내지_않은_핵심이_든_묶음은_비울_것을_남기지_않는다(t *testing.T) {
	const host, session = "claude", "s"
	w := newAheadWorld(t)
	must(t, coreRule("서버의 핵심", theirWho)(w.server))
	w.receive()
	w.pend(coreRule("새 핵심", mineWho))
	v := w.view()
	core, err := v.Core(ScopeGlobal)
	must(t, err)
	if len(core) != 2 {
		t.Fatalf("핵심 %d건", len(core))
	}
	ids := []string{core[0].ID, core[1].ID}
	must(t, v.SaveSessionBundle(host, session, "묶음", ids))
	if done, err := v.SwapSessionBundleAt(host, session, ids, "새 묶음", ids, nil, -1); !done || err != nil {
		t.Fatal(done, err)
	}
	must(t, v.ResetSession(host, session))
	if mark := v.StateMeta(metaErase); mark != "" {
		t.Errorf("표시 %q", mark)
	}
}
