package memory

import (
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/place"
)

// 읽기 다리 색인(명세 · orbit-mem 2판 17절, 계획 T8·P-11): 호스트 기억 파일은 기억 행이 아니라 별도 표에 둔다.

func bridgeEntry(path, dir, title, text string, mtime int64) BridgeEntry {
	return BridgeEntry{Path: path, Dir: dir, Title: title, Text: title + "\n" + text, Hash: "h:" + text, MTime: mtime}
}

func TestBridge_동기화는_새로_생긴_것과_바뀐_것과_빠진_것을_센다(t *testing.T) {
	s, _ := newTestStore(t)
	a := bridgeEntry("/c/projects/-a/memory/a.md", "", "배포 메모", "스모크 시험을 먼저 돈다", 1000)
	b := bridgeEntry("/c/projects/-a/memory/b.md", "", "포트 메모", "포트는 8080을 쓴다", 2000)
	r, err := s.BridgeSync([]BridgeEntry{a, b}, nil)
	if err != nil || r.New != 2 || r.Changed != 0 || r.Removed != 0 || r.Indexed != 2 {
		t.Fatalf("first sync %+v %v", r, err)
	}
	if r, _ = s.BridgeSync([]BridgeEntry{a, b}, nil); r.New != 0 || r.Changed != 0 || r.Removed != 0 || r.Indexed != 2 {
		t.Fatalf("same again %+v", r)
	}
	b2 := bridgeEntry(b.Path, "", "포트 메모", "포트는 9090으로 바뀌었다", 3000)
	c := bridgeEntry("/c/projects/-a/memory/c.md", "", "새 메모", "새로 생긴 파일", 4000)
	r, err = s.BridgeSync([]BridgeEntry{b2, c}, nil)
	if err != nil || r.New != 1 || r.Changed != 1 || r.Removed != 1 || r.Indexed != 2 {
		t.Fatalf("second sync %+v %v", r, err)
	}
	if _, err := s.BridgeGet(BridgeID(a.Path)); err == nil {
		t.Fatal("a removed file is still there")
	}
}

func TestBridge_id는_경로_해시이고_h_로_시작한다(t *testing.T) {
	id := BridgeID("/c/projects/-a/memory/a.md")
	if !strings.HasPrefix(id, "h-") || len(id) != 2+16 || id != BridgeID("/c/projects/-a/memory/a.md") || id == BridgeID("/c/projects/-a/memory/b.md") {
		t.Fatalf("id %q", id)
	}
	if !IsBridgeID(id) || IsBridgeID("m-1234") || IsBridgeID("h-") {
		t.Fatal("IsBridgeID")
	}
}

func TestBridge_찾기는_낱말로_찾고_맞는_순서로_준다(t *testing.T) {
	s, _ := newTestStore(t)
	s.BridgeSync([]BridgeEntry{
		bridgeEntry("/c/projects/-a/memory/a.md", "", "배포 메모", "스모크 시험을 먼저 돈다", 1000),
		bridgeEntry("/c/projects/-a/memory/b.md", "", "포트 메모", "포트는 8080을 쓴다", 2000),
	}, nil)
	hits, err := s.BridgeFind(BridgeQuery{Query: "스모크 시험", All: true, Limit: 8})
	if err != nil || len(hits) != 1 || hits[0].Title != "배포 메모" || hits[0].ID != BridgeID("/c/projects/-a/memory/a.md") {
		t.Fatalf("%+v %v", hits, err)
	}
	if hits, _ = s.BridgeFind(BridgeQuery{Query: "존재하지않는낱말", All: true, Limit: 8}); len(hits) != 0 {
		t.Fatalf("no word, no hit: %+v", hits)
	}
	if hits, _ = s.BridgeFind(BridgeQuery{All: true, Limit: 8}); len(hits) != 2 || hits[0].Title != "포트 메모" {
		t.Fatalf("empty query is newest first: %+v", hits)
	}
}

func TestBridge_범위는_맞춘_폴더에서만_here에_보이고_못_맞추면_all에서만_보인다(t *testing.T) {
	s, _ := newTestStore(t)
	s.BridgeSync([]BridgeEntry{
		bridgeEntry("/c/projects/-w-app/memory/a.md", "/w/app", "앱 메모", "앱 작업 메모", 1000),
		bridgeEntry("/c/projects/-x-other/memory/b.md", "/x/other", "다른 메모", "다른 작업 메모", 2000),
		bridgeEntry("/c/projects/-no-match/memory/c.md", "", "범위 없는 메모", "작업 메모", 3000),
	}, nil)
	here := place.At("project:/w/app", "/w/app/src", nil)
	hits, _ := s.BridgeFind(BridgeQuery{Query: "작업 메모", Place: &here, Limit: 8})
	if len(hits) != 1 || hits[0].Title != "앱 메모" {
		t.Fatalf("here: %+v", hits)
	}
	if hits, _ = s.BridgeFind(BridgeQuery{Query: "작업 메모", GlobalOnly: true, Limit: 8}); len(hits) != 0 {
		t.Fatalf("global only sees nothing: %+v", hits)
	}
	if hits, _ = s.BridgeFind(BridgeQuery{Query: "작업 메모", All: true, Limit: 8}); len(hits) != 3 {
		t.Fatalf("all: %+v", hits)
	}
}

func TestBridge_걸린_파일은_색인하지_않고_거절_목록에_남는다(t *testing.T) {
	s, _ := newTestStore(t)
	bad := bridgeEntry("/c/projects/-a/memory/bad.md", "", "나쁜 메모", "비밀 낱말", 1000)
	bad.Rejected = RejectSecret
	r, err := s.BridgeSync([]BridgeEntry{bad, bridgeEntry("/c/projects/-a/memory/ok.md", "", "좋은 메모", "비밀 아닌 낱말", 2000)}, nil)
	if err != nil || r.Indexed != 1 || r.Rejected != 1 || r.New != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if hits, _ := s.BridgeFind(BridgeQuery{Query: "비밀 낱말", All: true, Limit: 8}); len(hits) != 1 || hits[0].Title != "좋은 메모" {
		t.Fatalf("a rejected file is found: %+v", hits)
	}
	if _, err := s.BridgeGet(BridgeID(bad.Path)); err == nil {
		t.Fatal("a rejected file can be read")
	}
	st, err := s.BridgeStatus()
	if err != nil || st.Indexed != 1 || len(st.Rejected) != 1 || st.Rejected[0].Path != bad.Path || st.Rejected[0].Rejected != RejectSecret {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestBridge_기억_수와_id_집합과_내보내기에_섞이지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	m, _ := s.Save(SaveInput{Kind: KindRule, Title: "답은 존댓말", Scope: ScopeGlobal, Source: Source{Kind: SourceQuote, Excerpt: "존댓말로"}})
	before, _ := s.List()
	s.BridgeSync([]BridgeEntry{bridgeEntry("/c/projects/-a/memory/a.md", "", "배포 메모", "스모크 시험", 1000)}, nil)
	after, _ := s.List()
	if len(before) != 1 || len(after) != 1 || after[0].ID != m.ID {
		t.Fatalf("memories changed: %d → %d", len(before), len(after))
	}
	if ex, err := s.Export(); err != nil || len(ex) != 1 || ex[0].ID != m.ID {
		t.Fatalf("export holds a bridge file: %v %+v", err, ex)
	}
	if n, _ := s.Find(FindInput{Query: "스모크 시험", AllProjects: true, Limit: 8}); len(n) != 0 {
		t.Fatalf("Find sees a bridge file: %+v", n)
	}
}

func TestBridge_알려진_폴더는_기억과_활동의_절대경로다(t *testing.T) {
	s, _ := newTestStore(t)
	s.Save(SaveInput{Kind: KindFact, Title: "앱 사실", Scope: place.ScopeUnknown, Project: "/w/app", Source: Source{Kind: SourceFile, Ref: "/w/app/x"}})
	dirs, err := s.KnownFolders()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range dirs {
		found = found || d == "/w/app"
		if !strings.HasPrefix(d, "/") {
			t.Fatalf("not a folder: %q", d)
		}
	}
	if !found {
		t.Fatalf("folders %v", dirs)
	}
}

func TestBridge_상한으로_빠진_것은_지워진_수에_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	a, b := bridgeEntry("/c/projects/-a/memory/a.md", "", "A", "x", 1), bridgeEntry("/c/projects/-a/memory/b.md", "", "B", "y", 2)
	s.BridgeSync([]BridgeEntry{a, b}, nil)
	r, _ := s.BridgeSync([]BridgeEntry{b}, []string{a.Path})
	if r.Removed != 0 || r.Indexed != 1 {
		t.Fatalf("%+v", r)
	}
	if st, _ := s.BridgeStatus(); st.Capped != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestBridge_시도_시각은_내가_잡은_값일_때만_되돌린다(t *testing.T) {
	s, _ := newTestStore(t)
	ok, prev, mine, err := s.BridgeClaimTry(time.Hour)
	if err != nil || !ok || prev != "" || mine == "" {
		t.Fatalf("%v %q %q %v", ok, prev, mine, err)
	}
	s.SetMeta(metaBridgeTriedAt, "123") // 그 사이 다른 쪽이 바꿨다
	s.BridgeUnclaimTry(prev, mine)
	if s.Meta(metaBridgeTriedAt) != "123" {
		t.Fatal("overwrote another value")
	}
	s.SetMeta(metaBridgeTriedAt, mine)
	s.BridgeUnclaimTry(prev, mine)
	if s.Meta(metaBridgeTriedAt) != "" {
		t.Fatal("did not put back")
	}
}

func TestBridge_낱말이_없는_찾는_말은_아무_파일도_주지_않고_빈_말은_최신_파일을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	if _, err := s.BridgeSync([]BridgeEntry{
		bridgeEntry("/c/projects/-a/memory/a.md", "", "배포 메모", "스모크 시험을 먼저 돈다", 1000),
		bridgeEntry("/c/projects/-a/memory/b.md", "", "포트 메모", "포트는 8080을 쓴다 ⚠️ ✔️", 2000),
	}, nil); err != nil {
		t.Fatal(err)
	}
	// ⚠️·✔️에는 보이지 않는 변형 선택자(결합 기호)가 붙어 있어, 그것만으로 토큰이 하나 생긴다.
	for query, want := range map[string]int{"??": 0, " -> ": 0, "⚠️": 0, "✔️": 0, "": 2, " \t\n": 2} {
		hits, err := s.BridgeFind(BridgeQuery{Query: query, All: true, Limit: 8})
		if err != nil || len(hits) != want {
			t.Errorf("%q: %d개, want %d (%v)", query, len(hits), want, err)
		}
	}
}

func TestBridge_이모지에서_나온_토큰은_낱말로_세지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	if _, err := s.BridgeSync([]BridgeEntry{
		bridgeEntry("/c/projects/-a/memory/a.md", "", "배포 메모", "스모크 시험을 먼저 돈다", 1000),
		bridgeEntry("/c/projects/-a/memory/b.md", "", "주의 메모", "⚠️ mongoose 주의", 2000),
	}, nil); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"⚠️ 배포", "✔️ 배포"} {
		hits, err := s.BridgeFind(BridgeQuery{Query: query, All: true, Limit: 8})
		if err != nil || len(hits) != 1 || hits[0].Title != "배포 메모" {
			t.Errorf("%q: %+v (%v)", query, hits, err)
		}
	}
}
