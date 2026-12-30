package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// replicatedOf is every replicated row of s, one line a row.
func replicatedOf(t *testing.T, s *Store) string {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var b strings.Builder
	for _, src := range changeSources {
		rows, err := tx.Query(`SELECT id FROM (SELECT ` + src.columns[0] + ` AS id FROM ` + src.table + `) GROUP BY id ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		var list []Changed
		for rows.Next() {
			c := Changed{Kind: src.kind}
			if err := rows.Scan(&c.ID); err != nil {
				t.Fatal(err)
			}
			list = append(list, c)
		}
		rows.Close()
		items, _, err := changedRowsOf(tx, list)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			j, _ := json.Marshal(it.Rows[src.table])
			fmt.Fprintf(&b, "%s %s %s\n", src.table, it.ID, j)
		}
	}
	return b.String()
}

// pull brings to up to date with from over JSON, limit items a page, and says how many pages it took.
func pull(t *testing.T, from, to *Store, limit int) int {
	t.Helper()
	for pages := 1; ; pages++ {
		c := nextPage(t, from, to, limit)
		if err := to.ApplyChanges(c); err != nil {
			t.Fatal(err)
		}
		if !c.More {
			return pages
		}
	}
}

func nextPage(t *testing.T, from, to *Store, limit int) Changes {
	t.Helper()
	at, err := to.ReplicaPosition()
	if err != nil {
		t.Fatal(err)
	}
	c, err := from.Changes(at, limit)
	if err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var out Changes
	if err := json.Unmarshal(j, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func mustSame(t *testing.T, when string, from, to *Store) {
	t.Helper()
	a, b := strings.Split(replicatedOf(t, from), "\n"), strings.Split(replicatedOf(t, to), "\n")
	for i := range max(len(a), len(b)) {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			t.Fatalf("%s: 사본이 원본과 다르다\n원본 %s\n사본 %s", when, x, y)
		}
	}
	if n, err := to.StaleIndexCount(); err != nil || n != 0 {
		t.Fatalf("%s: 색인하지 않은 기억 %d %v", when, n, err)
	}
}

func recalled(t *testing.T, s *Store, words string) []string {
	t.Helper()
	hits, err := s.RecallHits(words)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range hits {
		out = append(out, h.Memory.ID)
	}
	return out
}

// 무엇을 어떤 차례로 바꾸고 몇 개씩 받아도, 다 받으면 원본과 같다.
func TestReplica_섞어서_바꾼_뒤_받으면_원본과_같다(t *testing.T) {
	for seed := range int64(4) {
		from, c := newTestStore(t)
		to, _ := newTestStore(t)
		r := rand.New(rand.NewSource(seed))
		who := Who{Actor: ActorUser, Connection: DeviceConnection("d-1")}
		var ids []string
		alive := func() string { return ids[r.Intn(len(ids))] }
		for i := range 120 {
			c.t = c.t.Add(1e9)
			switch op := r.Intn(10); {
			case op < 4 || len(ids) < 3:
				in := SaveInput{Kind: KindRule, Title: fmt.Sprintf("규칙 %d번은 %x", i, i*7919), Body: "본문", Topic: fmt.Sprintf("주제%d", r.Intn(6)),
					Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: "그렇게 해"}, Who: who}
				if len(ids) > 0 {
					in.Links, in.ConflictsWith = []LinkTo{{ID: alive(), Note: "함께 본다"}}, []string{alive()}
				}
				m, err := from.Save(in)
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, m.ID)
			case op < 6:
				if m, err := from.Get(alive()); err == nil && m.State == StateCurrent {
					editBody(t, from, m.ID, fmt.Sprintf("고침 %d", i), who)
				}
			case op == 6:
				_, _ = from.Pin(alive(), who) // 한도를 넘거나 지금 값이 아니면 거절된다
			case op == 7:
				_ = from.AddSource(alive(), Source{Kind: SourceQuote, Excerpt: fmt.Sprintf("다시 말함 %d", i)})
			case op == 8:
				_, _ = from.Revert(lastLedger(t, from), who)
			default:
				k := r.Intn(len(ids))
				forgetHuman(t, from, ids[k])
				ids = append(ids[:k], ids[k+1:]...)
			}
			if r.Intn(8) == 0 { // 중간까지만 받은 채 더 바뀐다
				if err := to.ApplyChanges(nextPage(t, from, to, 1+r.Intn(4))); err != nil {
					t.Fatal(err)
				}
			}
			if r.Intn(25) == 0 {
				pull(t, from, to, 1+r.Intn(5))
				mustSame(t, fmt.Sprintf("씨 %d, %d번째", seed, i), from, to)
			}
		}
		pull(t, from, to, 500)
		mustSame(t, fmt.Sprintf("씨 %d 끝", seed), from, to)
		for _, table := range []string{"memories", "memory_versions", "sources", "memory_links", "audit_flags", "ledger"} {
			var n int
			if err := to.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n == 0 {
				t.Errorf("씨 %d: %s가 비어 시험하지 못했다(%v)", seed, table, err)
			}
		}
		if pages := pull(t, from, to, 500); pages != 1 {
			t.Errorf("바뀐 것이 없는데 %d쪽", pages)
		}
	}
}

// 새 값과 옛 값이 다른 쪽에 나뉘어 와도 주제 자리의 유일 색인에 걸리지 않고, 사본에서 새 값이 회상된다.
func TestReplica_대체와_삭제가_사본의_회상에_보인다(t *testing.T) {
	from, _ := newTestStore(t)
	to, _ := newTestStore(t)
	old := quoteSave(t, from, "배포는 금요일에 하지 않는다", "배포")
	pull(t, from, to, 1)
	if got := recalled(t, to, "금요일 배포 해도 되나"); len(got) != 1 || got[0] != old.ID {
		t.Fatalf("받은 기억이 회상되지 않는다: %v", got)
	}
	if err := to.MarkSession("claude", "s-1", MarkShown, old.ID); err != nil {
		t.Fatal(err)
	}
	now := quoteSave(t, from, "배포는 목요일에 하지 않는다", "배포")
	pull(t, from, to, 1)
	if m, err := to.Get(old.ID); err != nil || m.SupersededBy != now.ID {
		t.Errorf("옛 값: %+v %v", m, err)
	}
	forgetHuman(t, from, old.ID)
	pull(t, from, to, 1)
	if _, err := to.Get(old.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("지운 기억이 남았다: %v", err)
	}
	if gone, err := to.IsForgotten(old.ID, ""); err != nil || !gone {
		t.Errorf("지움을 모른다: %v %v", gone, err)
	}
	var marks int
	if err := to.db.QueryRow(`SELECT COUNT(*) FROM session_marks WHERE memory_id=?`, old.ID).Scan(&marks); err != nil || marks != 1 {
		t.Errorf("사본의 세션 표시 %d %v", marks, err)
	}
	mustSame(t, "끝", from, to)
}

// 원본을 사본으로 되살리면 epoch가 바뀐다. 다 받을 때까지 옛 기억이 남아 있고, 다 받으면 되살린 원본과 같다.
func TestReplica_epoch가_바뀌면_처음부터_다시_받는다(t *testing.T) {
	from, _ := newTestStore(t)
	to, _ := newTestStore(t)
	kept := quoteSave(t, from, "포트는 8080", "포트")
	for i := range 4 {
		quoteSave(t, from, fmt.Sprintf("값 %d", i), fmt.Sprintf("값%d", i))
	}
	lost := quoteSave(t, from, "되살린 원본에는 없는 것", "없음")
	pull(t, from, to, 500)
	forgetHuman(t, from, kept.ID) // 사본은 이 삭제도 받는다
	pull(t, from, to, 500)

	// 되살린 원본: 두 기억을 지우기 전, 마지막 것을 저장하기 전의 DB와 같게 만든다.
	again, _ := newTestStore(t)
	if _, err := again.Import(kept, "", false); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		quoteSave(t, again, fmt.Sprintf("다른 값 %d", i), fmt.Sprintf("값%d", i))
	}
	c := nextPage(t, again, to, 2)
	if c.After != 0 || !c.More {
		t.Fatalf("처음부터가 아니다: %+v", c)
	}
	if err := to.ApplyChanges(c); err != nil {
		t.Fatal(err)
	}
	if _, err := to.Get(lost.ID); err != nil {
		t.Errorf("다 받기 전에 옛 기억이 없어졌다: %v", err)
	}
	pull(t, again, to, 2)
	mustSame(t, "다시 받은 뒤", again, to)
	if gone, _ := to.IsForgotten(kept.ID, ""); gone {
		t.Error("되살아난 기억이 지운 것으로 남았다")
	}
	quoteSave(t, again, "그 뒤의 저장", "뒤")
	pull(t, again, to, 2)
	mustSame(t, "이어 받은 뒤", again, to)
}

func TestReplica_이어지지_않거나_틀린_것은_하나도_넣지_않는다(t *testing.T) {
	from, _ := newTestStore(t)
	to, _ := newTestStore(t)
	quoteSave(t, from, "하나", "하나")
	first := nextPage(t, from, to, 500)
	if err := to.ApplyChanges(first); err != nil {
		t.Fatal(err)
	}
	if err := to.ApplyChanges(first); !errors.Is(err, ErrReplicaGap) {
		t.Errorf("같은 쪽을 두 번: %v", err)
	}
	quoteSave(t, from, "둘", "둘")
	before := replicatedOf(t, to)
	for name, c := range map[string]struct {
		spoil func(c *Changes)
		want  error
	}{
		"다른 스키마":   {func(c *Changes) { c.Schema++ }, ErrReplicaSchema},
		"건너뜀":      {func(c *Changes) { c.After++ }, ErrReplicaGap},
		"모르는 표":    {func(c *Changes) { c.Items[0].Rows["meta"] = []Row{{"key": "a"}} }, ErrReplicaSchema},
		"모르는 칸":    {func(c *Changes) { c.Items[0].Rows["memories"][0]["x) --"] = "a" }, ErrReplicaSchema},
		"빠진 칸":     {func(c *Changes) { delete(c.Items[0].Rows["memories"][0], "title") }, ErrReplicaSchema},
		"남의 줄":     {func(c *Changes) { c.Items[0].Rows["memories"][0]["id"] = "m-other" }, ErrInvalid},
		"모르는 종류":   {func(c *Changes) { c.Items[0].Kind = "meta" }, ErrInvalid},
		"epoch 없음": {func(c *Changes) { c.Epoch = "" }, ErrInvalid},
	} {
		page := nextPage(t, from, to, 500)
		if page.Items[0].Kind != ChangedMemory {
			t.Fatalf("첫 항목이 기억이 아니다: %+v", page.Items[0].Changed)
		}
		c.spoil(&page)
		if err := to.ApplyChanges(page); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if replicatedOf(t, to) != before {
			t.Fatalf("%s: 거절했는데 바뀌었다", name)
		}
	}
	// 로컬 기억 DB는 사본이 아니다.
	local, _ := newTestStore(t)
	quoteSave(t, local, "로컬 기억", "로컬")
	if err := local.ApplyChanges(nextPage(t, from, local, 500)); !errors.Is(err, ErrNotReplica) {
		t.Errorf("로컬 DB에 덮어썼다: %v", err)
	}
}

// 한 쪽은 크기로도 끊긴다: 긴 기억이 많아도 답 하나가 끝없이 커지지 않는다.
func TestReplica_큰_쪽은_나뉜다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	from, err := Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	for i := range 250 {
		if _, err := from.Save(SaveInput{Kind: KindFact, Title: fmt.Sprintf("긴 글 %d", i), Body: strings.Repeat("가나다라 ", 1900), Scope: ScopeGlobal,
			Source: Source{Kind: SourceQuote, Excerpt: "긴 글"}}); err != nil {
			t.Fatal(err)
		}
	}
	to, _ := newTestStore(t)
	if pages := pull(t, from, to, 1000); pages < 2 {
		t.Errorf("%d쪽", pages)
	}
	mustSame(t, "큰 것", from, to)
}
