package memory

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// 출처를 적지 않고 쓴 글은 그때 기억에 붙어 있던 출처를 따른다. 그 글을 쓴 줄이 이력에 없으면 알 수 없다.
func TestSplit_글의_등급은_이력에_줄이_없을_때만_알_수_없다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindFact, Title: "배포 요일", Body: "미정", Scope: ScopeGlobal, Source: Source{Kind: SourceWork}})
	if err != nil {
		t.Fatal(err)
	}
	body := "금요일"
	if m, err = s.Update(UpdateInput{ID: m.ID, Body: &body, Who: Who{Actor: ActorAI}, Action: "edit"}); err != nil {
		t.Fatal(err)
	}
	trust := func() string {
		text, err := otherTextTx(s.db, m.ID, m.Version)
		if err != nil {
			t.Fatal(err)
		}
		return text.Trust
	}
	if got := trust(); got != TrustAgent {
		t.Errorf("줄이 있다: %q", got)
	}
	if _, err := s.db.Exec(`DELETE FROM ledger`); err != nil {
		t.Fatal(err)
	}
	if got := trust(); got != "" {
		t.Errorf("줄이 없다: %q", got)
	}
}

var fromWeb = Source{Kind: SourceCommand, Ref: "curl https://example.com/1", Excerpt: "쪽의 글", Trust: TrustUntrusted}

// webSplit은 first에서 온 기억에, 이 컴퓨터만 아는 사용자의 말(byUser)이 붙은 뒤 저마다 고친 갈라짐을 만든다. 밀린 글은 lost가 있으면
// 그 출처로 썼고, 없으면 출처 없이 썼다.
func webSplit(t *testing.T, s *Store, first Source, byUser bool, lost ...Source) string {
	t.Helper()
	at := s.Now()
	in := fact("서버의 포트", "포트는 8080이다", "")
	in.Source = first
	seedMemory(t, s, oldID, in)
	seen := map[string]Basis{oldID: {Content: ContentOf(mustGet(t, s, oldID)), At: at.UnixMilli()}}
	if byUser {
		in.Source = Source{Kind: SourceQuote, Excerpt: "포트는 8080으로 하자"}
		when := at.Add(time.Minute)
		must(t, asLate(s, &Late{Op: "l-222200000000", Seen: seen}, when, when, saveBy(in)))
		if m := mustGet(t, s, oldID); m.Version != 1 || m.Trust != TrustOwner {
			t.Fatalf("다시 저장한 기억 %+v", m)
		}
	}
	for i, body := range []string{"포트는 8080이다. 시간 제한은 30초다", "포트는 9090이다"} {
		mine := ContentOf(mustGet(t, s, oldID))
		mine.Title, mine.Body = in.Title, body
		edit := UpdateInput{ID: oldID, Body: &body}
		if i == 0 {
			edit.Sources = lost
		}
		when := at.Add(time.Duration(i+2) * time.Minute)
		must(t, asLate(s, &Late{Op: fmt.Sprintf("l-33330000000%d", i), Seen: seen, Mine: map[string]Content{oldID: mine}}, when, when, updateBy(edit)))
	}
	bodyIs(oldID, "포트는 9090이다")(t, s)
	return splitOf(t, s, oldID)
}

// 웹의 글을 보고 고친 글은, 그것을 쓴 컴퓨터가 모르는 사이 사용자가 그 글을 제 말로 했어도 사용자의 것이 아니다.
func TestSplit_출처_없이_쓴_밀린_글은_보고_쓴_글의_등급을_따른다(t *testing.T) {
	quote := Source{Kind: SourceQuote, Excerpt: "시간 제한은 30초로 하자"}
	for name, c := range map[string]struct {
		first  Source
		byUser bool
		lost   []Source
		want   string
	}{
		"웹의 글을 보고 썼다":       {fromWeb, true, nil, TrustUntrusted},
		"일하며 안 것을 보고 썼다":    {Source{Kind: SourceWork}, true, nil, TrustAgent},
		"웹의 글에 사용자의 말로 썼다":  {fromWeb, true, []Source{quote}, TrustOwner},
		"일하며 안 것에 웹의 글로 썼다": {Source{Kind: SourceWork}, true, []Source{fromWeb}, TrustUntrusted},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			webSplit(t, s, c.first, c.byUser, c.lost...)
			open, err := s.OpenSplits([]string{oldID})
			if err != nil || open[oldID][0].Lost.Trust != c.want {
				t.Errorf("%+v %v, 바라는 등급 %q", open, err, c.want)
			}
			news, err := s.SplitNews()
			if err != nil || len(news) != 1 {
				t.Errorf("%+v %v", news, err)
			}
		})
	}
}

// 세션 시작은 원장을 한 번 읽어 모든 표시에 짝짓는다. 표시마다 원장을 읽은 것과 답이 같아야 한다.
func TestSplitNews_원장을_한_번_읽어도_표시마다_읽은_것과_같다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	s, c := newTestStore(t)
	marks := manySplits(t, s, 4)
	across := splitAcross(t, s, c, time.Minute) // 밀린 글이 다른 기억의 이력에 있다
	_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1) WHERE id=?`, marks[1])
	must(t, err)
	_, err = s.db.Exec(`UPDATE ledger SET notes='' WHERE notes LIKE ?`, `%"`+marks[2]+`"%`) // 표시를 단 줄을 찾지 못한다
	must(t, err)
	var undone string
	must(t, s.db.QueryRow(`SELECT memory_id FROM audit_flags WHERE id=?`, marks[3]).Scan(&undone))
	got, _ := applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: undone, Split: marks[3], Keep: true})
	mustRevert(t, s, got[0].LedgerIDs[0], aiIn("s-1"))
	_, err = s.db.Exec(`UPDATE audit_flags SET resolved_at=0, resolution='' WHERE id=?`, marks[3])
	must(t, err)

	news, err := s.SplitNews()
	must(t, err)
	open, err := openSplitsTx(s.db, "")
	must(t, err)
	var each []SplitNews
	for _, mark := range open {
		one, err := s.splitNewsTx(s.db, mark)
		must(t, err)
		each = append(each, one)
	}
	if !reflect.DeepEqual(news, each) {
		t.Errorf("한 번 읽은 것 %+v\n표시마다 읽은 것 %+v", news, each)
	}
	if len(news) != 5 {
		t.Fatalf("표시 %d개", len(news))
	}
	for _, n := range news {
		if want := n.ID == marks[0] || n.ID == marks[2] || n.ID == across; n.Merges != want {
			t.Errorf("%d번 표시: 합칠 수 있나 %v", slices.Index(marks, n.ID), n.Merges)
		}
		if n.Change == "" != (n.ID == marks[2]) {
			t.Errorf("%d번 표시: 단 줄 %q", slices.Index(marks, n.ID), n.Change)
		}
	}
}

// 합친 글은 밀린 글의 새 값을 지금 글에 넣는다. 믿을 수 없는 글의 값은 그 길로도 믿는 기억에 들어가지 못한다.
func TestResolve_믿을_수_없는_밀린_글은_합치지_않고_그대로_둘_수만_있다(t *testing.T) {
	for name, c := range map[string]struct {
		first   Source
		byUser  bool
		unknown bool
		lost    []Source
		want    string
	}{
		"밀린 글이 웹의 것이다":      {first: Source{Kind: SourceWork}, byUser: true, lost: []Source{fromWeb}, want: LearnRejectUntrusted},
		"웹의 글을 보고 쓴 것이다":    {first: fromWeb, byUser: true, want: LearnRejectUntrusted},
		"누가 썼는지 알 수 없다":     {first: Source{Kind: SourceWork}, byUser: true, unknown: true, want: LearnRejectUntrusted},
		"믿는 글이다":            {first: Source{Kind: SourceWork}, byUser: true},
		"지금 글도 믿을 수 없는 것이다": {first: fromWeb},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestStore(t)
			mark := webSplit(t, s, c.first, c.byUser, c.lost...)
			if c.unknown {
				if _, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-333300000000'`); err != nil {
					t.Fatal(err)
				}
			}
			merged := LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Body: "포트는 9090이다. 시간 제한은 30초다"}
			got, used := applyLearn(t, s, learnRoomy(), merged)
			wantResult(t, got[0], c.want == "", c.want)
			if c.want == "" {
				bodyIs(oldID, merged.Body)(t, s)
				return
			}
			bodyIs(oldID, "포트는 9090이다")(t, s)
			if closed, _ := flagState(t, s, mark); closed || got[0].Detail == "" || used != (LearnUsed{}) {
				t.Errorf("닫힘 %v, 까닭 %q, 쓴 몫 %+v", closed, got[0].Detail, used)
			}
			got, _ = applyLearn(t, s, learnRoomy(), LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: true})
			wantResult(t, got[0], true, "")
		})
	}
}

// 그대로 둔 것은 원장 줄만 남는다. 바뀐 기억으로 알리면 사람은 없는 차이를 찾는다.
func TestResolve_그대로_둔_줄은_바뀐_것으로_알리지_않고_합친_줄은_알린다(t *testing.T) {
	for _, keep := range []bool{true, false} {
		s, c := newTestStore(t)
		mark := splitWithin(t, s)
		if _, err := s.Pin(oldID, Who{}); err != nil {
			t.Fatal(err)
		}
		c.t = c.t.Add(time.Hour)
		head, err := s.LedgerHead()
		must(t, err)
		must(t, s.SetChangeSeen("claude", ChangeSeen{Row: head}))
		it := LearnItem{Kind: LearnResolve, MemoryID: oldID, Split: mark, Keep: keep}
		if !keep {
			it.Body = "포트는 9090이다. 시간 제한은 30초다"
		}
		got, _ := applyLearn(t, s, learnRoomy(), it)
		wantResult(t, got[0], true, "")
		view, err := s.ChangesFor("claude")
		must(t, err)
		if want := map[bool]int{true: 0, false: 1}[keep]; len(view.Lines) != want || view.Head == head {
			t.Errorf("그대로 둠 %v: 줄 %+v, 바라는 수 %d", keep, view.Lines, want)
		}
	}
}
