package memory

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// secretText는 다른 글에 우연히 나올 수 없는 낱말 n개와 드문 한글 한 낱말이다. 낱말마다 첫 글자가 달라 색인에 조각나지 않고 적힌다.
func secretText(r *rand.Rand, n int) string {
	words := []string{"쀍쓩뙗"}
	for range n {
		w := make([]byte, 12)
		for i := range w {
			w[i] = "ghjkqvwxz"[r.Intn(9)]
		}
		words = append(words, string(w))
	}
	return strings.Join(words, " ")
}

// traces는 DB 파일과 -wal, -shm에 바이트로 남은 글의 조각(6바이트 창)이다.
func traces(t *testing.T, path string, texts ...string) (found []string) {
	t.Helper()
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		raw, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		for _, text := range texts {
			for _, word := range strings.Fields(text) {
				for i := 0; i+6 <= len(word); i += 3 {
					if bytes.Contains(raw, []byte(word[i:i+6])) {
						found = append(found, fmt.Sprintf("%s: %q", file[len(path):], word[i:i+6]))
						break
					}
				}
			}
		}
	}
	return found
}

func mustTrace(t *testing.T, path string, texts ...string) {
	t.Helper()
	if len(traces(t, path, texts...)) == 0 {
		t.Fatal("지우기 전의 파일에 글이 없어 시험하지 못한다")
	}
}

func mustNoTrace(t *testing.T, when, path string, texts ...string) {
	t.Helper()
	if found := traces(t, path, texts...); len(found) > 0 {
		t.Errorf("%s: 지운 글의 조각 %d개가 남았다: %q", when, len(found), found[:min(5, len(found))])
	}
}

// secrets는 버전마다 글이 다른 기억 하나를 다른 기억들 사이에 두고, 그 모든 글을 준다.
func secrets(t *testing.T, s *Store, c *clock, r *rand.Rand) (id string, texts []string) {
	t.Helper()
	filler := func(n int) {
		for range n {
			c.t = c.t.Add(1e9)
			quoteSave(t, s, fmt.Sprintf("보통 기억 %d", r.Int63()), fmt.Sprintf("보통%d", r.Int63()))
		}
	}
	filler(30)
	texts = []string{secretText(r, 3), secretText(r, 30)}
	m, err := s.Save(SaveInput{Kind: KindFact, Title: texts[0], Body: texts[1], Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: texts[0]}})
	if err != nil {
		t.Fatal(err)
	}
	for _, words := range []int{600, 4, 250, 20} { // 넘침 쪽을 쓰는 글과 짧은 글을 번갈아
		c.t = c.t.Add(1e9)
		text := secretText(r, words)
		editBody(t, s, m.ID, text, Who{})
		texts = append(texts, text)
		filler(5)
	}
	return m.ID, texts
}

func TestForget_지운_글의_조각이_파일과_WAL에_남지_않는다(t *testing.T) {
	for seed := range int64(3) {
		s, c := newTestStore(t)
		id, texts := secrets(t, s, c, rand.New(rand.NewSource(seed)))
		mustTrace(t, s.Path(), texts...)
		forgetHuman(t, s, id)
		mustNoTrace(t, fmt.Sprintf("씨 %d", seed), s.Path(), texts...)
		if got := recalled(t, s, "보통 기억"); len(got) == 0 {
			t.Error("남은 기억을 찾지 못한다")
		}
		if v := countOf(t, s, `SELECT v FROM memory_fts_config WHERE k='version'`); v != 4 {
			t.Errorf("색인의 꼴 %d: 옛 실행 파일이 읽지 못한다", v)
		}
	}
}

// 완전히 지운 기억의 글은 그것을 받은 사본의 파일에서도 없어지고, 사본은 그 뒤에도 이어 받는다.
func TestForget_받은_사본에도_조각이_없고_이어_받는다(t *testing.T) {
	from, c := newTestStore(t)
	to, _ := newTestStore(t)
	r := rand.New(rand.NewSource(7))
	id, texts := secrets(t, from, c, r)
	pull(t, from, to, 7)
	again := secretText(r, 40) // 사본이 받은 뒤에 고친 글
	editBody(t, from, id, again, Who{})
	texts = append(texts, again)
	pull(t, from, to, 7)
	mustTrace(t, to.Path(), texts...)
	before, err := to.ReplicaPosition()
	if err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, from, id)
	pull(t, from, to, 500)
	mustNoTrace(t, "원본", from.Path(), texts...)
	mustNoTrace(t, "사본", to.Path(), texts...)
	mustSame(t, "지운 뒤", from, to)
	quoteSave(t, from, "지운 뒤의 저장", "뒤")
	if c := nextPage(t, from, to, 500); c.Epoch != before.Epoch || c.After <= before.Seq {
		t.Errorf("이어 받지 않고 처음부터 받는다: %+v", c)
	}
	pull(t, from, to, 500)
	mustSame(t, "이어 받은 뒤", from, to)
}

// 지운 기억을 담은 원장 줄은 지움보다 뒤의 쪽에 올 수 있다: 그 줄의 옛 글까지 바뀐 다음에 비워야 한다.
func TestForget_여러_쪽으로_나눠_받아도_조각이_없다(t *testing.T) {
	from, _ := newTestStore(t)
	to, _ := newTestStore(t)
	r := rand.New(rand.NewSource(3))
	title, body := secretText(r, 3), secretText(r, 60)
	old, err := from.Save(SaveInput{Kind: KindFact, Title: title, Body: body, Topic: "자리", Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: title}})
	if err != nil {
		t.Fatal(err)
	}
	quoteSave(t, from, "자리를 이은 기억", "자리")
	pull(t, from, to, 500)
	mustTrace(t, to.Path(), title, body)
	forgetHuman(t, from, old.ID)
	if _, err := from.DB().Exec(`UPDATE ledger SET judged_at=1`); err != nil { // 원장 줄이 그 뒤에 또 바뀌면 지움보다 뒤에 온다
		t.Fatal(err)
	}
	if pages := pull(t, from, to, 1); pages < 3 {
		t.Fatalf("%d쪽으로는 시험하지 못한다", pages)
	}
	mustNoTrace(t, "사본", to.Path(), title, body)
	mustSame(t, "나눠 받은 뒤", from, to)
}

// 원장의 줄 번호는 어디까지 말했고 받았는지의 기준이다. 사이에 빈 번호가 있어도 파일을 다시 쓴 뒤 그대로여야 한다.
func TestForget_줄_번호가_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	id, _ := secrets(t, s, c, rand.New(rand.NewSource(1)))
	if _, err := s.DB().Exec(`DELETE FROM ledger WHERE rowid%3=0`); err != nil {
		t.Fatal(err)
	}
	numbers := func() (out []string) {
		rows, err := s.DB().Query(`SELECT 'ledger '||rowid||' '||id FROM ledger UNION ALL SELECT 'sources '||rowid||' '||id FROM sources WHERE memory_id<>?
			UNION ALL SELECT 'memories '||rowid||' '||id FROM memories WHERE id<>? ORDER BY 1`, id, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var one string
			if err := rows.Scan(&one); err != nil {
				t.Fatal(err)
			}
			out = append(out, one)
		}
		return out
	}
	before := numbers()
	size := countOf(t, s, `PRAGMA page_count`)
	forgetHuman(t, s, id)
	if after := numbers(); !slices.Equal(before, after) {
		t.Errorf("줄 번호가 바뀌었다: %d줄 → %d줄", len(before), len(after))
	}
	if now := countOf(t, s, `PRAGMA page_count`); now >= size {
		t.Fatalf("파일을 다시 쓰지 않아 시험하지 못했다: %d쪽 → %d쪽", size, now)
	}
}

// 읽는 중인 다른 연결은 지우기를 막지 않는다. 그것이 끝난 뒤 다음 기회에 비운다.
func TestForget_읽는_중이면_지우기는_되고_끝난_뒤에_비운다(t *testing.T) {
	s, c := newTestStore(t)
	id, texts := secrets(t, s, c, rand.New(rand.NewSource(2)))
	reader, err := sqlitedb.OpenWith(s.Path(), sqlitedb.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	forgetHuman(t, s, id)
	mustTrace(t, s.Path(), texts...) // 읽는 쪽의 모습이 아직 파일에 있어야 한다
	var still int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE id=?`, id).Scan(&still); err != nil || still != 1 {
		t.Errorf("읽던 쪽의 모습이 바뀌었다: %d %v", still, err)
	}
	tx.Rollback()
	if err := s.EraseLeft(); err != nil {
		t.Fatal(err)
	}
	mustNoTrace(t, "다 읽은 뒤", s.Path(), texts...)
	if s.Meta(metaErase) != "" {
		t.Error("다 비웠는데 표시가 남았다")
	}
}

// onRewrite는 파일을 다시 쓰는 자리에 do를 둔다.
func onRewrite(t *testing.T, do func(path string, wait time.Duration) error) {
	t.Helper()
	old := rewriteFile
	rewriteFile = do
	t.Cleanup(func() { rewriteFile = old })
}

func TestForget_파일을_다시_쓰지_못해도_지우기는_되고_다음에_이어_비운다(t *testing.T) {
	s, c := newTestStore(t)
	id, texts := secrets(t, s, c, rand.New(rand.NewSource(4)))
	old := rewriteFile
	onRewrite(t, func(string, time.Duration) error { return errors.New("디스크가 찼다") })
	forgetHuman(t, s, id)
	if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("지우지 않았다: %v", err)
	}
	mustTrace(t, s.Path(), texts...)
	if err := s.EraseLeft(); err == nil {
		t.Error("못 비운 것을 말하지 않는다")
	}
	rewriteFile = old
	if err := s.EraseLeft(); err != nil {
		t.Fatal(err)
	}
	mustNoTrace(t, "다음 기회", s.Path(), texts...)
}

// 파일을 다시 쓴 뒤 표시를 걷기 전에 다른 프로세스가 또 지우고 비우지 못하면, 그 표시는 남아야 한다.
func TestForget_비우는_사이에_또_지운_것도_비운다(t *testing.T) {
	s, c := newTestStore(t)
	r := rand.New(rand.NewSource(5))
	first, one := secrets(t, s, c, r)
	second, two := secrets(t, s, c, r)
	other, err := Open(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	old, nested := rewriteFile, false
	onRewrite(t, func(path string, wait time.Duration) error {
		if nested { // 또 지운 프로세스는 비우기 전에 꺼졌다
			return errors.New("꺼졌다")
		}
		if err := old(path, wait); err != nil {
			return err
		}
		nested = true
		forgetHuman(t, other, second)
		return nil
	})
	forgetHuman(t, s, first)
	rewriteFile = old
	mustTrace(t, s.Path(), two...)
	if err := s.EraseLeft(); err != nil {
		t.Fatal(err)
	}
	mustNoTrace(t, "이어 비운 뒤", s.Path(), slices.Concat(one, two)...)
}

// 여러 연결이 저장하는 동안 지워도 답한 저장은 모두 남고, 원본을 이어 받은 사본이 원본과 같다.
func TestForget_저장과_겹쳐도_아무것도_잃지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	to, _ := newTestStore(t)
	r := rand.New(rand.NewSource(6))
	var ids, texts []string
	for range 6 {
		id, words := secrets(t, s, c, r)
		ids, texts = append(ids, id), append(texts, words...)
	}
	pull(t, s, to, 500)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var saved []string
	for w := range 3 {
		wg.Go(func() {
			st, err := Open(s.Path())
			if err != nil {
				t.Error(err)
				return
			}
			defer st.Close()
			for i := range 25 {
				m, err := st.Save(SaveInput{Kind: KindFact, Title: fmt.Sprintf("겹친 저장 %d의 %d번", w, i), Body: "본문", Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: "저장"}})
				if err != nil {
					t.Error(err)
					continue
				}
				mu.Lock()
				saved = append(saved, m.ID)
				mu.Unlock()
			}
		})
	}
	for _, id := range ids {
		forgetHuman(t, s, id)
	}
	wg.Wait()
	mustExist(t, s, saved...)
	pull(t, s, to, 3)
	mustSame(t, "겹친 뒤", s, to)
	for _, st := range []*Store{s, to} {
		if err := st.EraseLeft(); err != nil {
			t.Fatal(err)
		}
		mustNoTrace(t, "다 지운 뒤", st.Path(), texts...)
	}
}

// 자리가 모자란 계정도 지운 글을 비운 뒤의 표시를 걷는다: 남으면 돌볼 때마다 파일을 다시 쓴다.
func TestForget_자리가_없어도_비운_뒤에_표시가_남지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	id, texts := secrets(t, s, c, rand.New(rand.NewSource(11)))
	s.Room = func(int64) error { return errors.New("자리가 없다") }
	forgetHuman(t, s, id)
	mustNoTrace(t, "지운 뒤", s.Path(), texts...)
	if mark := s.Meta(metaErase); mark != "" {
		t.Errorf("표시가 남았다: %q", mark)
	}
}

// 다시 쓰다 죽은 프로세스의 사본은 비울 표시가 없어도 다음에 비울 때가 오면 없어진다.
func TestEraseLeft_표시가_없어도_남은_임시_사본을_치운다(t *testing.T) {
	s, _ := newTestStore(t)
	left := filepath.Join(filepath.Dir(s.Path()), ".rewrite-1.tmp")
	must(t, os.WriteFile(left, []byte("지운 글"), 0o600))
	must(t, s.EraseLeft())
	if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("임시 사본이 남았다: %v", err)
	}
}

// 진행 중인 세션의 묶음은 완전히 지운 기억의 글을 든 채 남는다. 그 묶음이 바뀌거나 없어지면 그 글도 파일에서 비운다. 바꾸는 훅은 표시만
// 남기고 파일을 다시 쓰지 않는다.
func TestForget_묶음에_남은_글은_묶음이_바뀌거나_없어진_뒤에_비운다(t *testing.T) {
	const host, session = "claude-code", "s-1"
	for name, change := range map[string]func(s *Store, c *clock, id, other string) error{
		"뺀 묶음으로 바꿈": func(s *Store, _ *clock, id, other string) error {
			_, err := s.ReplaceSessionBundleAt(host, session, "새 묶음", []string{other}, []string{id}, -1)
			return err
		},
		"다른 묶음으로 바꿈": func(s *Store, _ *clock, id, other string) error {
			_, err := s.SwapSessionBundleAt(host, session, []string{id, other}, "새 묶음", []string{other}, nil, -1)
			return err
		},
		"세션을 처음부터": func(s *Store, _ *clock, _, _ string) error { return s.ResetSession(host, session) },
		"오래되어 지움": func(s *Store, c *clock, _, _ string) error {
			c.t = c.t.AddDate(0, 0, SessionStateDays+1)
			return s.PruneSessionState(SessionStateDays)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			r := rand.New(rand.NewSource(12))
			id, _ := secrets(t, s, c, r)
			other := quoteSave(t, s, "남는 기억", "남는 본문").ID
			bundled := secretText(r, 300)
			must(t, s.SaveSessionBundle(host, session, bundled, []string{id, other}))
			forgetHuman(t, s, id)
			if text, _, _ := s.SessionBundle(host, session); text != bundled || s.Meta(metaErase) != "" {
				t.Fatalf("묶음이 그대로가 아니거나 표시가 남았다: %q", s.Meta(metaErase))
			}
			rewrote := false
			old := rewriteFile
			onRewrite(t, func(string, time.Duration) error { rewrote = true; return nil })
			must(t, change(s, c, id, other))
			rewriteFile = old
			mustTrace(t, s.Path(), bundled)
			if rewrote {
				t.Error("묶음을 바꾸는 훅이 파일을 다시 쓴다")
			}
			must(t, s.EraseLeft())
			mustNoTrace(t, "비운 뒤", s.Path(), bundled)
		})
	}
}

// 지운 기억이 없는 묶음은 바뀌어도 파일을 다시 쓸 까닭이 없다. 이 저장소에 줄이 없는 다리 기억과 읽지 못하는 목록도 그렇다.
func TestForget_지운_기억이_없는_묶음은_비울_것을_남기지_않는다(t *testing.T) {
	s, c := newTestStore(t)
	id := quoteSave(t, s, "남는 기억", "남는 본문").ID
	for i, ids := range []string{`["` + id + `","h-0123456789abcdef"]`, `[]`, `[`} {
		for name, change := range map[string]func(session string) error{
			"처음부터": func(session string) error { return s.ResetSession("claude-code", session) },
			"오래됨": func(string) error {
				c.t = c.t.AddDate(0, 0, SessionStateDays+1)
				return s.PruneSessionState(SessionStateDays)
			},
		} {
			session := fmt.Sprintf("s-%d-%s", i, name)
			must(t, s.SaveSessionBundle("claude-code", session, "묶음", nil))
			_, err := s.db.Exec(`UPDATE session_bundles SET memory_ids=? WHERE session=?`, ids, session)
			must(t, err)
			must(t, change(session))
			if _, _, ok := s.SessionBundle("claude-code", session); ok || s.Meta(metaErase) != "" {
				t.Errorf("%s %s: 묶음이 남음 %v, 표시 %q", ids, name, ok, s.Meta(metaErase))
			}
		}
	}
}

// 묶음의 글에는 memory_ids에 없는 기억의 글도 든다: 「바뀐 것」 줄의 제목, 위임 글. 지울 때 있던 줄이 바뀌거나 없어지면 그 글도 비운다.
func TestForget_기억_목록에_없는_글도_그_줄이_바뀌거나_없어진_뒤에_비운다(t *testing.T) {
	const host, session, kind = "claude-code", "s-1", "worker"
	bundle := func(t *testing.T, s *Store, text string) { must(t, s.SaveSessionBundle(host, session, text, nil)) }
	waiting := func(t *testing.T, s *Store, text string) { must(t, s.SaveDelegation(host, session, kind, text)) }
	taken := func(t *testing.T, s *Store, text string) {
		waiting(t, s, text)
		if got, ok, err := s.TakeDelegation(host, session, kind, "agent-1"); got != text || !ok || err != nil {
			t.Fatalf("위임을 가져가지 못한다: %v %v", ok, err)
		}
	}
	drop := func(s *Store, _ *clock) error { return s.DropDelegations(host, session) }
	reset := func(s *Store, _ *clock) error { return s.ResetSession(host, session) }
	prune := func(s *Store, c *clock) error {
		c.t = c.t.AddDate(0, 0, SessionStateDays+1)
		return s.PruneSessionState(SessionStateDays)
	}
	for name, x := range map[string]struct {
		hold   func(t *testing.T, s *Store, text string)
		change func(s *Store, c *clock) error
	}{
		"묶음, 처음부터":   {bundle, reset},
		"묶음, 오래됨":    {bundle, prune},
		"위임, 세션 끝":   {waiting, drop},
		"위임, 처음부터":   {waiting, reset},
		"위임, 오래됨":    {waiting, prune},
		"가져간 위임, 끝남": {taken, drop},
		"위임, 시작되지 않아 지움": {waiting, func(s *Store, c *clock) error {
			c.t = c.t.Add(DelegationTTL + time.Second)
			_, _, err := s.TakeDelegation(host, session, kind, "agent-2")
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			r := rand.New(rand.NewSource(21))
			id, _ := secrets(t, s, c, r)
			text := secretText(r, 300)
			x.hold(t, s, text)
			forgetHuman(t, s, id)
			mustTrace(t, s.Path(), text)
			must(t, x.change(s, c))
			must(t, s.EraseLeft())
			mustNoTrace(t, "비운 뒤", s.Path(), text)
		})
	}
}

// 지운 때를 놓치지 않는다: 지우기 전에 만들고 지운 뒤에 적은 묶음, 시계가 뒤로 간 뒤의 지우기, 이 표시를 모르는 버전의 지우기.
func TestForget_지운_때를_모르거나_어긋나도_묶음의_글을_비운다(t *testing.T) {
	const host, session = "claude-code", "s-1"
	for name, run := range map[string]func(t *testing.T, s *Store, c *clock, id string, save func()){
		"지운 뒤에 적음": func(t *testing.T, s *Store, c *clock, id string, save func()) {
			forgetHuman(t, s, id)
			c.t = c.t.Add(10 * time.Second)
			save()
		},
		"시계가 뒤로 감": func(t *testing.T, s *Store, c *clock, id string, save func()) {
			save()
			c.t = c.t.Add(-time.Hour)
			forgetHuman(t, s, id)
		},
		"옛 버전이 지움": func(t *testing.T, s *Store, _ *clock, id string, save func()) {
			save()
			forgetHuman(t, s, id)
			_, err := s.db.Exec(`DELETE FROM meta WHERE key=?`, metaEraseBundles)
			must(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			r := rand.New(rand.NewSource(22))
			id, _ := secrets(t, s, c, r)
			text := secretText(r, 300)
			run(t, s, c, id, func() { must(t, s.SaveSessionBundle(host, session, text, nil)) })
			must(t, s.EraseLeft())
			must(t, s.ResetSession(host, session))
			must(t, s.EraseLeft())
			mustNoTrace(t, "비운 뒤", s.Path(), text)
		})
	}
}

// 지운 뒤에 시작한 세션에는 지운 글이 없다: 그 묶음과 위임은 바뀌어도 파일을 다시 쓰게 하지 않는다.
func TestForget_지운_뒤에_시작한_세션은_비울_것을_남기지_않는다(t *testing.T) {
	const host, session = "claude-code", "s-1"
	s, c := newTestStore(t)
	id := quoteSave(t, s, "지울 기억", "지울 것").ID
	other := quoteSave(t, s, "남는 기억", "남는 것").ID
	forgetHuman(t, s, id)
	c.t = c.t.Add(bundleGrace + time.Second)
	must(t, s.SaveSessionBundle(host, session, "묶음", []string{other}))
	must(t, s.SaveDelegation(host, session, "worker", "맡긴 일"))
	_, err := s.SwapSessionBundleAt(host, session, []string{other}, "새 묶음", nil, []string{other}, -1)
	must(t, err)
	must(t, s.ResetSession(host, session))
	if mark := s.Meta(metaErase); mark != "" {
		t.Errorf("표시 %q", mark)
	}
}

// 사본이 지움을 받으면 그때 있던 묶음도 같다. 이 컴퓨터가 보낸 기억은 사본이 줄로 받기 전에 지워져도, 그 글이 묶음과 이미 지운 묶음의
// 자리에 있을 수 있다.
func TestForget_사본이_지움을_받은_뒤_묶음의_글도_비운다(t *testing.T) {
	const host = "claude-code"
	for name, held := range map[string]bool{"받은 기억": true, "받은 적 없는 기억": false} {
		t.Run(name, func(t *testing.T) {
			from, c := newTestStore(t)
			to, _ := newTestStore(t)
			r := rand.New(rand.NewSource(23))
			quoteSave(t, from, "남는 기억", "남는 것")
			pull(t, from, to, 500)
			id, _ := secrets(t, from, c, r)
			if held {
				pull(t, from, to, 500)
			}
			open, ended := secretText(r, 300), strings.Repeat("bdfmnprstlyc ", 40)
			must(t, to.SaveSessionBundle(host, "s-1", open, nil))
			must(t, to.SaveSessionBundle(host, "s-2", ended, nil))
			must(t, to.ResetSession(host, "s-2"))
			mustTrace(t, to.Path(), ended)
			forgetHuman(t, from, id)
			pull(t, from, to, 500)
			mustNoTrace(t, "받은 뒤", to.Path(), ended)
			mustTrace(t, to.Path(), open)
			must(t, to.ResetSession(host, "s-1"))
			must(t, to.EraseLeft())
			mustNoTrace(t, "비운 뒤", to.Path(), open)
		})
	}
}

// 되살린 서버에서는 지운 기억이 돌아왔다가 다시 지워진다. 그 줄이 표의 어디에 들어가든 빠뜨리지 않는다.
func TestEraseBeside_지운_줄_번호를_다시_써도_빠뜨리지_않는다(t *testing.T) {
	own, _ := newTestStore(t)
	replica, _ := newTestStore(t)
	const words = "쀍쓩뙗 옮긴 글"
	for _, id := range []string{oldID, "m-000000000002"} {
		seedMemory(t, own, id, fact(id, words, ""))
		if _, err := own.Update(UpdateInput{ID: id, Body: new("고친 글")}); err != nil { // 옛 글이 원장에 남는다
			t.Fatal(err)
		}
		if _, err := own.MoveOut([]string{id}, 1<<62); err != nil {
			t.Fatal(err)
		}
	}
	left := func(id string) (n int) {
		if err := own.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE instr(targets, ?)>0 AND instr(before, ?)>0`, id, words).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, id := range []string{oldID, "m-000000000002"} {
		if left(id) == 0 {
			t.Fatal("준비: 원장에 옛 글이 없다")
		}
		if _, err := replica.db.Exec(`DELETE FROM forgotten`); err != nil { // 되살린 것: 다음 줄이 같은 번호를 받는다
			t.Fatal(err)
		}
		if _, err := replica.db.Exec(`INSERT INTO forgotten(id, at, actor) VALUES(?,1,'automation')`, id); err != nil {
			t.Fatal(err)
		}
		if err := own.EraseBeside(replica); err != nil {
			t.Fatal(err)
		}
		if n := left(id); n != 0 {
			t.Errorf("%s: 글이 든 원장 줄 %d개", id, n)
		}
	}
}
