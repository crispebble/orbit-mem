package memory

// 두 글 고르기(ChooseSplit): 웹에서 사람이 밀린 글과 지금 글 가운데 하나를 고른다. 어느 쪽을 골라도 원장 줄이 남아 되돌리면 글과
// 표시가 함께 돌아오고, 거절은 어느 표의 줄도 바꾸지 않는다.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	nowBody  = "포트는 9090이다"              // splitWithin의 지금 글
	lostBody = "포트는 8080이다. 시간 제한은 30초다" // splitWithin의 밀린 글
)

// chosen은 표시 mark에서 lost 쪽을 고른 줄이다. 화면이 보던 버전은 지금 버전이다.
func chosen(t *testing.T, s *Store, id, mark string, lost bool) string {
	t.Helper()
	change, err := s.ChooseSplit(SplitChoice{Mark: mark, Memory: id, Lost: lost, Seen: mustGet(t, s, id).Version}, webWho)
	if err != nil || change == "" {
		t.Fatalf("고르기(밀린 글 %v): %q %v", lost, change, err)
	}
	return change
}

// giveSource는 표시 mark의 밀린 글을, src를 대고 썼지만 현재값이 된 적 없는 글로 만든다.
func giveSource(t *testing.T, s *Store, mark string, src Source) {
	t.Helper()
	list, err := json.Marshal([]Source{src})
	must(t, err)
	_, err = s.db.Exec(`UPDATE memory_versions SET action=?, snapshot=json_set(snapshot,'$.sources',json(?)) WHERE (memory_id,version)=
		(SELECT CASE other_id WHEN '' THEN memory_id ELSE other_id END, json_extract(note,'$.lost') FROM audit_flags WHERE id=?)`, actionSplitLost, string(list), mark)
	must(t, err)
}

// choiceRefused는 고르기가 want로 거절되고 아무것도 바뀌지 않는지 본다.
func choiceRefused(t *testing.T, s *Store, in SplitChoice, who Who, want error) {
	t.Helper()
	before := allRows(t, s)
	if change, err := s.ChooseSplit(in, who); !errors.Is(err, want) || change != "" {
		t.Errorf("%+v: %q %v, 바라는 거절 %v", in, change, err, want)
	}
	sameTables(t, fmt.Sprintf("%+v", in), before, allRows(t, s))
}

func markIs(t *testing.T, s *Store, mark, how string) {
	t.Helper()
	if closed, got := flagState(t, s, mark); closed != (how != "") || got != how {
		t.Errorf("표시 %s: 닫힘 %v %q, 바라는 것 %q", mark, closed, got, how)
	}
}

func quotesOf(m Memory) (out []string) {
	for _, src := range m.Sources {
		if src.Kind == SourceQuote {
			out = append(out, src.Excerpt)
		}
	}
	return out
}

func TestChooseSplit_되돌리면_글과_표시가_돌아오고_세_번_되풀이해도_같다(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		for _, lost := range []bool{true, false} {
			t.Run(fmt.Sprintf("밀린 글 %v/핵심 %v", lost, pinned), func(t *testing.T) {
				s, c := newTestStore(t)
				mark := splitWithin(t, s)
				if pinned {
					if _, err := s.Pin(oldID, Who{}); err != nil {
						t.Fatal(err)
					}
				}
				c.t = c.t.Add(time.Hour)
				was := mustGet(t, s, oldID)
				body, how := was.Body, splitKept
				if lost {
					body, how = lostBody, splitMerged
				}
				last := chosen(t, s, oldID, mark, lost)
				picked := func() {
					t.Helper()
					bodyIs(oldID, body)(t, s)
					markIs(t, s, mark, how)
					if m := mustGet(t, s, oldID); m.Pinned != pinned || m.Trust != was.Trust {
						t.Errorf("핵심 %v, 등급 %q", m.Pinned, m.Trust)
					}
					soundStore(t, s)
				}
				picked()
				if m := mustGet(t, s, oldID); !lost && m.Version != was.Version {
					t.Errorf("그대로 둔 기억의 버전이 %d에서 %d가 됐다", was.Version, m.Version)
				}
				e := mustLine(t, s, last)
				if e.ProposalKind != ChangeChoose || e.Channel != ChannelWeb || e.Connection != webWho.Connection || !slices.Equal(e.Targets, []string{oldID}) ||
					len(e.Before.Memories) != 1 || e.Before.Memories[0].ID != oldID || e.Before.Memories[0].Body != was.Body {
					t.Errorf("원장 줄 %+v, 앞 %+v", e, e.Before)
				}
				for range 3 {
					c.t = c.t.Add(time.Minute)
					last = mustRevert(t, s, last, webWho).ChangeID
					bodyIs(oldID, was.Body)(t, s)
					markIs(t, s, mark, "")
					if got := splitOf(t, s, oldID); got != mark {
						t.Errorf("열린 표시 %s, 처음 것 %s", got, mark)
					}
					if m := mustGet(t, s, oldID); m.Pinned != pinned {
						t.Errorf("되돌린 기억의 핵심 %v", m.Pinned)
					}
					c.t = c.t.Add(time.Minute)
					last = mustRevert(t, s, last, webWho).ChangeID
					picked()
				}
			})
		}
	}
}

// 바깥 글은 지금 글도 바깥 글이어도 골라지지 않는다. 누가 썼는지 모르는 밀린 글("")도 바깥 글로 본다.
func TestChooseSplit_밀린_글의_등급과_지금_글의_등급의_모든_짝(t *testing.T) {
	source := func(trust, said string) Source {
		if trust == TrustOwner {
			return Source{Kind: SourceQuote, Excerpt: said}
		}
		return Source{Kind: SourceWork, Ref: said, Trust: trust}
	}
	for _, lost := range append([]string{""}, Trusts...) {
		for _, now := range Trusts {
			t.Run(fmt.Sprintf("밀린 글 %q/지금 글 %s", lost, now), func(t *testing.T) {
				s, c := newTestStore(t)
				mark := splitWithin(t, s)
				theirs, ours := source(lost, "밀린 글의 근거"), source(now, "지금 글의 근거")
				if lost == "" {
					_, err := s.db.Exec(`DELETE FROM ledger WHERE id='l-222200000000'`)
					must(t, err)
				} else {
					giveSource(t, s, mark, theirs)
				}
				_, err := s.db.Exec(`UPDATE sources SET kind=?, ref=?, excerpt=?, trust=? WHERE memory_id=?`, ours.Kind, ours.Ref, ours.Excerpt, storedTrust(ours), oldID)
				must(t, err)
				was := mustGet(t, s, oldID)
				open, err := s.OpenSplits([]string{oldID})
				if err != nil || open[oldID][0].Lost.Trust != lost || was.Trust != now || len(was.Sources) != 1 {
					t.Fatalf("시험 전제: %+v %v, 지금 %+v", open, err, was)
				}
				c.t = c.t.Add(time.Hour)
				if !slices.Contains([]string{TrustOwner, TrustAgent}, lost) {
					choiceRefused(t, s, SplitChoice{Mark: mark, Memory: oldID, Lost: true, Seen: was.Version}, webWho, ErrUntrusted)
				} else {
					change := chosen(t, s, oldID, mark, true)
					m := mustGet(t, s, oldID)
					if m.Body != lostBody || m.Trust != higherTrust(now, lost) || len(m.Sources) != 2 || m.Sources[0].ID != was.Sources[0].ID {
						t.Errorf("고른 뒤 %+v", m)
					} else if got := m.Sources[1]; got.Kind != theirs.Kind || got.Ref != theirs.Ref || got.Excerpt != theirs.Excerpt || SourceTrust(got) != lost {
						t.Errorf("딸려 온 출처 %+v, 바라는 것 %+v", got, theirs)
					}
					mustRevert(t, s, change, webWho)
					if m := mustGet(t, s, oldID); m.Body != was.Body || m.Trust != now || !slices.Equal(m.Sources, was.Sources) {
						t.Errorf("되돌린 뒤 %+v", m)
					}
					markIs(t, s, mark, "")
				}
				// 그대로 두기는 어느 등급에서나 된다.
				chosen(t, s, oldID, mark, false)
				markIs(t, s, mark, splitKept)
				if m := mustGet(t, s, oldID); m.Body != was.Body || m.Trust != now {
					t.Errorf("그대로 둔 뒤 %+v", m)
				}
			})
		}
	}
}

// twoTexts는 컴퓨터 둘이 저마다 oldID를 고쳐, 먼저 쓴 쪽이 밀린 갈라짐이다. 글마다 출처를 댈 수 있다.
func twoTexts(t *testing.T, s *Store, c *clock, lost, now []Source) string {
	t.Helper()
	seedMemory(t, s, oldID, fact("서버의 포트", "포트는 8080이다", ""))
	w := goOffline(t, s, c, 2)
	w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf(lostBody), Sources: lost}))
	w.pcs[1].writes(h11, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf(nowBody), Sources: now}))
	c.t = c.t.Add(24 * time.Hour)
	// 밀린 글이 먼저 오면 현재값이던 버전에, 나중에 오면 현재값이 된 적 없는 버전에 남는다.
	for _, i := range map[bool][]int{true: {0, 1}, false: {1, 0}}[len(now) == 0] {
		w.mustSend(w.pcs[i].waiting[0])
	}
	bodyIs(oldID, nowBody)(t, s)
	return splitOf(t, s, oldID)
}

func TestChooseSplit_내가_한_말을_고르면_내가_한_말로_남는다(t *testing.T) {
	words := Source{Kind: SourceQuote, Excerpt: "시간 제한은 30초로 하자"}
	other := Source{Kind: SourceWork, Ref: "포트를 바꾼 작업"}
	for name, k := range map[string]struct {
		split  func(t *testing.T, s *Store, c *clock) string
		id     string
		action string // 밀린 글이 든 버전의 것
	}{
		"현재값이던 글": {func(t *testing.T, s *Store, c *clock) string { return twoTexts(t, s, c, []Source{words}, nil) }, oldID, "update"},
		"현재값이 된 적 없는 글": {func(t *testing.T, s *Store, c *clock) string {
			return twoTexts(t, s, c, []Source{words}, []Source{other})
		}, oldID, actionSplitLost},
		"다른 기억에 있는 글": {func(t *testing.T, s *Store, c *clock) string {
			seedMemory(t, s, oldID, fact("서버의 포트", "포트는 8080이다", "포트"))
			w := goOffline(t, s, c, 2)
			w.pcs[0].writes(h10, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf(lostBody), Sources: []Source{words}}))
			w.pcs[1].writes(h11, bID, nil, saveBy(fact("새 기억", nowBody, "포트")))
			c.t = c.t.Add(24 * time.Hour)
			w.mustSend(w.pcs[1].waiting[0])
			w.mustSend(w.pcs[0].waiting[0])
			return splitOf(t, s, bID)
		}, bID, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newTestStore(t)
			mark := k.split(t, s, c)
			was := mustGet(t, s, k.id)
			var action string
			must(t, s.db.QueryRow(`SELECT v.action FROM memory_versions v JOIN audit_flags f ON f.id=? AND v.version=json_extract(f.note,'$.lost')
				AND v.memory_id=CASE f.other_id WHEN '' THEN f.memory_id ELSE f.other_id END`, mark).Scan(&action))
			if k.action != "" && action != k.action {
				t.Fatalf("시험 전제: 밀린 글의 버전 %q", action)
			}
			last := chosen(t, s, k.id, mark, true)
			for range 3 {
				m := mustGet(t, s, k.id)
				if m.Body != lostBody || m.Trust != TrustOwner || !slices.Contains(quotesOf(m), words.Excerpt) {
					t.Fatalf("고른 뒤 %+v", m)
				}
				if text, err := otherTextTx(s.db, k.id, m.Version); err != nil || !text.UserWords || text.Trust != TrustOwner {
					t.Errorf("고른 글의 출처 %+v %v", text, err)
				}
				for _, src := range was.Sources {
					if !slices.Contains(m.Sources, src) {
						t.Errorf("앞의 출처 %+v가 없다: %+v", src, m.Sources)
					}
				}
				soundStore(t, s)
				back := mustRevert(t, s, last, webWho).ChangeID
				if m := mustGet(t, s, k.id); m.Body != was.Body || m.Trust != was.Trust || !slices.Equal(m.Sources, was.Sources) {
					t.Errorf("되돌린 뒤 %+v, 앞 %+v", m, was)
				}
				markIs(t, s, mark, "")
				last = mustRevert(t, s, back, webWho).ChangeID
			}
		})
	}
}

func TestChooseSplit_AI의_글을_골라도_앞의_내가_한_말은_남는다(t *testing.T) {
	s, c := newTestStore(t)
	mark := twoTexts(t, s, c, nil, []Source{byWords})
	if _, err := s.Pin(oldID, Who{}); err != nil {
		t.Fatal(err)
	}
	was := mustGet(t, s, oldID)
	chosen(t, s, oldID, mark, true)
	if m := mustGet(t, s, oldID); m.Body != lostBody || m.Trust != TrustOwner || !m.Pinned || !slices.Equal(m.Sources, was.Sources) {
		t.Errorf("고른 뒤 %+v, 앞 %+v", m, was)
	}
}

// 일하며 안 것으로 적힌 글은 골라도 사용자의 말이 되지 않는다.
func TestChooseSplit_근거가_있는_AI의_글은_AI의_글로_남는다(t *testing.T) {
	s, c := newTestStore(t)
	work := Source{Kind: SourceWork, Ref: "시간 제한을 넣은 작업"}
	mark := twoTexts(t, s, c, []Source{work}, nil)
	chosen(t, s, oldID, mark, true)
	m := mustGet(t, s, oldID)
	if got := m.Sources[len(m.Sources)-1]; m.Body != lostBody || m.Trust != TrustAgent || got.Ref != work.Ref || SourceTrust(got) != TrustAgent {
		t.Errorf("고른 뒤 %+v", m)
	}
}

// 고른 글에 딸려 온 사용자의 말이 그 전에 출처 없이 쓴 바깥 글까지 믿는 글로 만들면, 그 글을 이어서 고를 수 있게 된다.
func TestChooseSplit_내가_한_말을_골라도_남은_바깥_글은_바깥_글이다(t *testing.T) {
	for _, across := range []bool{false, true} {
		t.Run(fmt.Sprintf("다른 기억에 한 말 %v", across), func(t *testing.T) { outsideStays(t, across) })
	}
}

// outsideStays는 내가 한 말이 그 기억의 밀린 글 전용 버전에(across면 그 기억이 대신한 다른 기억에) 바깥 글보다 이른 때로 적혀 있는 것이다.
func outsideStays(t *testing.T, across bool) {
	s, c := newTestStore(t)
	web := fact("서버의 포트", "포트는 8080이다", "")
	web.Source = fromWeb
	seedMemory(t, s, oldID, web)
	said := byWords
	said.At = s.Now().UnixMilli()
	w := goOffline(t, s, c, 3)
	for i, body := range []string{"내가 한 말", "바깥 글", nowBody} {
		w.pcs[i].writes(h10+time.Duration(i)*time.Minute, "", []string{oldID}, bodyEdit(oldID, body))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, pc := range w.pcs {
		w.mustSend(pc.waiting[0])
	}
	open, err := s.OpenSplits([]string{oldID})
	must(t, err)
	marks := map[string]string{}
	for _, one := range open[oldID] {
		marks[one.Lost.Body] = one.ID
	}
	if across {
		old := fact("옛 기억", "다른 기억에 한 내 말", "")
		old.Source = said
		seedMemory(t, s, bID, old)
		_, err := s.db.Exec(`UPDATE memories SET state=?, superseded_by=? WHERE id=?`, StateSuperseded, oldID, bID)
		must(t, err)
		_, err = s.db.Exec(`UPDATE audit_flags SET other_id=?, note=json_set(note,'$.lost',1) WHERE id=?`, bID, marks["내가 한 말"])
		must(t, err)
	} else {
		giveSource(t, s, marks["내가 한 말"], said)
	}
	_, err = s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1) WHERE id=?`, marks["바깥 글"]) // 공통 글을 모르면 그 등급도 모른다
	must(t, err)
	chosen(t, s, oldID, marks["내가 한 말"], true)
	if m := mustGet(t, s, oldID); m.Trust != TrustOwner {
		t.Fatalf("고른 뒤 %+v", m)
	}
	choiceRefused(t, s, SplitChoice{Mark: marks["바깥 글"], Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrUntrusted)
}

func TestChooseSplit_밀린_글이_둘이면_하나씩_닫히고_하나씩_돌아온다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("서버의 포트", "바탕", ""))
	w := goOffline(t, s, c, 3)
	for i, body := range []string{"A의 글", "B의 글", "C의 글"} {
		w.pcs[i].writes(h10+time.Duration(i)*time.Minute, "", []string{oldID}, bodyEdit(oldID, body))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, pc := range w.pcs {
		w.mustSend(pc.waiting[0])
	}
	bodyIs(oldID, "C의 글")(t, s)
	open, err := s.OpenSplits([]string{oldID})
	must(t, err)
	marks := map[string]string{}
	for _, one := range open[oldID] {
		marks[one.Lost.Body] = one.ID
	}
	a, b := marks["A의 글"], marks["B의 글"]
	if len(marks) != 2 || a == "" || b == "" {
		t.Fatalf("시험 전제: 표시 %v", marks)
	}
	first := chosen(t, s, oldID, a, true)
	bodyIs(oldID, "A의 글")(t, s)
	markIs(t, s, a, splitMerged)
	markIs(t, s, b, "")
	second := chosen(t, s, oldID, b, false)
	markIs(t, s, a, splitMerged)
	markIs(t, s, b, splitKept)
	if n, err := s.SplitCount(); err != nil || n != 0 {
		t.Errorf("열린 표시 %d %v", n, err)
	}
	mustRevert(t, s, second, webWho)
	markIs(t, s, a, splitMerged)
	markIs(t, s, b, "")
	mustRevert(t, s, first, webWho)
	bodyIs(oldID, "C의 글")(t, s)
	markIs(t, s, a, "")
	markIs(t, s, b, "")
	soundStore(t, s)
}

func TestChooseSplit_어긋난_요청은_아무것도_바꾸지_않는다(t *testing.T) {
	for _, lost := range []bool{true, false} {
		t.Run(fmt.Sprintf("밀린 글 %v", lost), func(t *testing.T) {
			s, c := newTestStore(t)
			marks := manySplits(t, s, 3)
			ids := make([]string, len(marks))
			for i, mark := range marks {
				must(t, s.db.QueryRow(`SELECT memory_id FROM audit_flags WHERE id=?`, mark).Scan(&ids[i]))
			}
			c.t = c.t.Add(time.Hour)
			seen := mustGet(t, s, ids[0]).Version
			in := SplitChoice{Mark: marks[0], Memory: ids[0], Lost: lost, Seen: seen}
			with := func(change func(*SplitChoice)) SplitChoice { out := in; change(&out); return out }

			choiceRefused(t, s, with(func(in *SplitChoice) { in.Mark = marks[1] }), webWho, ErrInvalid) // 다른 기억의 표시
			choiceRefused(t, s, with(func(in *SplitChoice) { in.Mark = "f-none" }), webWho, ErrInvalid)
			choiceRefused(t, s, with(func(in *SplitChoice) { in.Memory = "m-none" }), webWho, ErrNotFound)
			choiceRefused(t, s, with(func(in *SplitChoice) { in.Seen = 0 }), webWho, ErrVersionConflict) // 본 버전을 빠뜨린 폼
			choiceRefused(t, s, with(func(in *SplitChoice) { in.Seen-- }), webWho, ErrVersionConflict)
			for _, who := range []Who{{}, ai, {Actor: ActorAutomation}, {Actor: ActorAutomation, Channel: ChannelLearnReport}} {
				choiceRefused(t, s, in, who, ErrNotAllowed)
			}

			chosen(t, s, ids[0], marks[0], lost)
			choiceRefused(t, s, in, webWho, ErrSplitSettled) // 두 번 누른 단추
			choiceRefused(t, s, with(func(in *SplitChoice) { in.Seen = mustGet(t, s, ids[0]).Version }), webWho, ErrSplitSettled)

			doing(t, s, tagEdit(ids[1], "태그"))
			choiceRefused(t, s, SplitChoice{Mark: marks[1], Memory: ids[1], Lost: lost, Seen: seen}, webWho, ErrVersionConflict)

			forgetNow(t, s, ids[2])
			choiceRefused(t, s, SplitChoice{Mark: marks[2], Memory: ids[2], Lost: lost, Seen: seen}, webWho, ErrForgotten)
		})
	}
}

// 쓰다가 실패하면 글도 표시도 원장도 남지 않는다.
func TestChooseSplit_끝내지_못하면_모두_없던_일이다(t *testing.T) {
	s, _ := newTestStore(t)
	mark := splitWithin(t, s)
	stopped := errors.New("커밋 직전에 멈춤")
	for _, lost := range []bool{true, false} {
		in := SplitChoice{Mark: mark, Memory: oldID, Lost: lost, Seen: mustGet(t, s, oldID).Version}
		s.commitStep = func(tx *sql.Tx) error { return stopped }
		choiceRefused(t, s, in, webWho, stopped)
		s.commitStep, s.Room = nil, func(int64) error { return errNoRoom }
		choiceRefused(t, s, in, webWho, errNoRoom)
		s.Room = nil
	}
}

// 두 탭이 서로 다른 쪽을 함께 눌러도 하나만 된다.
func TestChooseSplit_함께_온_고르기는_하나만_된다(t *testing.T) {
	s, _ := newTestStore(t)
	for i, mark := range manySplits(t, s, 8) {
		var id string
		must(t, s.db.QueryRow(`SELECT memory_id FROM audit_flags WHERE id=?`, mark).Scan(&id))
		seen := mustGet(t, s, id).Version
		var errs [6]error
		var wg sync.WaitGroup
		start := make(chan struct{})
		for k := range errs {
			wg.Go(func() {
				<-start
				_, errs[k] = s.ChooseSplit(SplitChoice{Mark: mark, Memory: id, Lost: k%2 == 0, Seen: seen}, webWho)
			})
		}
		close(start)
		wg.Wait()
		done := 0
		for _, err := range errs {
			if err == nil {
				done++
			} else if !errors.Is(err, ErrSplitSettled) {
				t.Errorf("%d번 기억: %v", i, err)
			}
		}
		var lines int
		must(t, s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE proposal_kind=? AND targets LIKE ?`, ChangeChoose, "%"+id+"%").Scan(&lines))
		if done != 1 || lines != 1 {
			t.Errorf("%d번 기억: 된 것 %d, 원장 줄 %d", i, done, lines)
		}
	}
	soundStore(t, s)
}

// 웹은 다른 기억을 대체하지 못한다. 고른 글의 출처로 믿는 기억이 되면 주제의 자리를 얻는데, 그 자리의 기억을 말없이 물리면 안 된다.
func TestChooseSplit_다른_기억을_대체하게_되면_거절한다(t *testing.T) {
	s, c := newTestStore(t)
	web := fact("웹에서 본 포트", "포트는 8080이다", "포트")
	web.Source = fromWeb
	seedMemory(t, s, oldID, web)
	mark := splitWithinOf(t, s, oldID)
	seedMemory(t, s, bID, fact("정한 포트", "포트는 7070이다", "포트"))
	giveSource(t, s, mark, byWords)
	stateIs(oldID, StateCurrent, "")(t, s)
	stateIs(bID, StateCurrent, "")(t, s)
	c.t = c.t.Add(time.Hour)
	choiceRefused(t, s, SplitChoice{Mark: mark, Memory: oldID, Lost: true, Seen: mustGet(t, s, oldID).Version}, webWho, ErrNotAllowed)
	chosen(t, s, oldID, mark, false)
}

// splitWithinOf는 이미 있는 기억 id를 두 쪽이 출처 없이 고친 갈라짐이다.
func splitWithinOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	at, seen := s.Now(), seenNow(t, s)
	for i, body := range []string{lostBody, nowBody} {
		mine := ContentOf(mustGet(t, s, id))
		mine.Body = body
		when := at.Add(time.Duration(i+1) * time.Minute)
		must(t, asLate(s, &Late{Op: fmt.Sprintf("l-4444%08d", i), Seen: seen, Mine: map[string]Content{id: mine}}, when, when, bodyEdit(id, body)))
	}
	return splitOf(t, s, id)
}

// 주제가 있는 기억도 제목과 본문만 바뀐다. 내가 한 말이 딸려 와도 어긋남 쌍의 다른 기억은 그대로다: 그 말은 지금 한 것이 아니다.
func TestChooseSplit_고른_기억_하나만_바뀐다(t *testing.T) {
	s, c := newTestStore(t)
	neu, old := openPair(t, s)
	c.t = c.t.Add(time.Hour)
	mark := splitWithinOf(t, s, neu.ID)
	giveSource(t, s, mark, byWords)
	was, pair := mustGet(t, s, neu.ID), mustGet(t, s, old.ID)
	change := chosen(t, s, neu.ID, mark, true)
	m := mustGet(t, s, neu.ID)
	if m.Trust != TrustOwner || m.Body != lostBody || m.Topic != was.Topic || m.Kind != was.Kind || m.Scope != was.Scope || !slices.Equal(m.Tags, was.Tags) {
		t.Errorf("고른 기억 %+v, 앞 %+v", m, was)
	}
	if got := mustGet(t, s, old.ID); got.State != StateCurrent || got.Version != pair.Version || !got.Pinned {
		t.Errorf("쌍의 다른 기억 %+v", got)
	}
	if at, _, ok := flagOf(t, s, neu.ID, old.ID); !ok || at != 0 {
		t.Errorf("어긋남 표시 %d %v", at, ok)
	}
	if e := mustLine(t, s, change); !slices.Equal(e.Targets, []string{neu.ID}) {
		t.Errorf("원장의 대상 %v", e.Targets)
	}
}

// 말한 줄을 적지 않던 때의 열린 표시도 고른 뒤 되돌리면 다시 열린다.
func TestChooseSplit_말한_줄을_모르는_옛_표시도_되돌리면_열린다(t *testing.T) {
	for _, lost := range []bool{true, false} {
		s, _ := newTestStore(t)
		mark := splitWithin(t, s)
		_, err := s.db.Exec(`UPDATE audit_flags SET note=json_remove(note,'$.by','$.said','$.ends') WHERE id=?`, mark)
		must(t, err)
		change := chosen(t, s, oldID, mark, lost)
		if closed, _ := flagState(t, s, mark); !closed {
			t.Errorf("밀린 글 %v: 닫히지 않았다", lost)
		}
		mustRevert(t, s, change, webWho)
		bodyIs(oldID, nowBody)(t, s)
		markIs(t, s, mark, "")
	}
}

func TestChooseSplit_고른_것과_되돌린_것이_다른_컴퓨터의_사본에도_같다(t *testing.T) {
	for _, lost := range []bool{true, false} {
		s, c := newTestStore(t)
		to, _ := newTestStore(t)
		mark := twoTexts(t, s, c, []Source{byWords}, []Source{{Kind: SourceWork, Ref: "작업"}})
		pull(t, s, to, 50)
		markIs(t, to, mark, "")
		change := chosen(t, s, oldID, mark, lost)
		pull(t, s, to, 50)
		mustSame(t, "고른 뒤", s, to)
		want := mustGet(t, s, oldID)
		if m := mustGet(t, to, oldID); m.Body != want.Body || m.Trust != want.Trust || lost != (m.Body == lostBody) {
			t.Errorf("사본 %+v, 서버 %+v", m, want)
		}
		if n, err := to.SplitCount(); err != nil || n != 0 {
			t.Errorf("사본의 열린 표시 %d %v", n, err)
		}
		if e := mustLine(t, to, change); e.Channel != ChannelWeb || e.ProposalKind != ChangeChoose {
			t.Errorf("사본의 원장 줄 %+v", e)
		}
		mustRevert(t, s, change, webWho)
		pull(t, s, to, 50)
		mustSame(t, "되돌린 뒤", s, to)
		bodyIs(oldID, nowBody)(t, to)
		markIs(t, to, mark, "")
	}
}

// 밀린 글이 이력에 없으면 표시를 닫을 수 없다. 닫지 못한 채 원장 줄만 남기지 않는다.
func TestChooseSplit_밀린_글이_이력에_없으면_거절한다(t *testing.T) {
	s, _ := newTestStore(t)
	mark := splitWithin(t, s)
	_, err := s.db.Exec(`DELETE FROM memory_versions WHERE memory_id=? AND version=(SELECT json_extract(note,'$.lost') FROM audit_flags WHERE id=?)`, oldID, mark)
	must(t, err)
	in := SplitChoice{Mark: mark, Memory: oldID, Seen: mustGet(t, s, oldID).Version}
	choiceRefused(t, s, in, webWho, ErrInvalid)
	in.Lost = true
	choiceRefused(t, s, in, webWho, ErrUntrusted)
}

// 핵심의 한도를 넘는 글을 고르면 다른 고침처럼 핵심에서 빠지고, 되돌리면 핵심으로 돌아온다.
func TestChooseSplit_한도를_넘는_글을_고르면_핵심에서_빠지고_되돌리면_돌아온다(t *testing.T) {
	s, _ := newTestStore(t)
	long := strings.Repeat("가", CoreLimit(ScopeGlobal)+1)
	mark := splitFrom(t, s, fact("서버의 포트", "포트는 8080이다", ""), long, nowBody)
	if _, err := s.Pin(oldID, Who{}); err != nil {
		t.Fatal(err)
	}
	change := chosen(t, s, oldID, mark, true)
	if m := mustGet(t, s, oldID); m.Body != long || m.Pinned {
		t.Errorf("고른 뒤 핵심 %v, 글 %d자", m.Pinned, len([]rune(m.Body)))
	}
	soundStore(t, s)
	mustRevert(t, s, change, webWho)
	if m := mustGet(t, s, oldID); m.Body != nowBody || !m.Pinned {
		t.Errorf("되돌린 뒤 핵심 %v, 글 %q", m.Pinned, m.Body)
	}
	markIs(t, s, mark, "")
}

// 어느 말이 나중인지는 말한 때로 정한다(precedes). 오래전에 한 말을 오늘 골라도 그사이 다른 기억에 한 말보다 새 말이 되지 않는다.
func TestChooseSplit_내가_한_말을_나중에_골라도_말한_때는_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	mark := twoTexts(t, s, c, []Source{byWords}, nil)
	said, err := s.quoteAt(oldID)
	must(t, err)
	c.t = c.t.Add(9 * 24 * time.Hour)
	again := fact("다른 기억", "시간 제한은 60초다", "")
	again.Source = Source{Kind: SourceQuote, Excerpt: "60초로 하자"}
	seedMemory(t, s, bID, again)
	c.t = c.t.Add(20 * 24 * time.Hour)
	sameTime := func(when string) {
		t.Helper()
		if at, err := s.quoteAt(oldID); err != nil || at != said {
			t.Errorf("%s: 말한 때 %d %v, 처음 %d", when, at, err, said)
		}
		if why, err := s.precedes(mustGet(t, s, oldID), mustGet(t, s, bID)); err != nil || why == "" {
			t.Errorf("%s: 먼저 한 말이 나중 말을 이긴다: %v", when, err)
		}
	}
	sameTime("고르기 전")
	change := chosen(t, s, oldID, mark, true)
	sameTime("고른 뒤")
	change = mustRevert(t, s, change, webWho).ChangeID
	sameTime("되돌린 뒤")
	mustRevert(t, s, change, webWho)
	sameTime("다시 적용한 뒤")
}

// 이미 그 기억에 붙어 있던 말을 그 때로 한 번 더 붙이는 것은, 그 앞뒤에 출처 없이 쓴 글의 등급을 바꾸지 않는다.
func TestChooseSplit_말한_때를_지켜도_다른_글의_등급은_그대로다(t *testing.T) {
	s, c := newTestStore(t)
	web := fact("서버의 포트", "포트는 8080이다", "")
	web.Source = fromWeb
	seedMemory(t, s, oldID, web)
	w := goOffline(t, s, c, 4)
	for i, k := range []struct {
		body string
		srcs []Source
	}{{"말하기 전의 바깥 글", nil}, {"내가 한 말", []Source{byWords}}, {"말한 뒤의 글", nil}, {nowBody, []Source{{Kind: SourceWork, Ref: "작업"}}}} {
		w.pcs[i].writes(h10+time.Duration(i)*time.Minute, "", []string{oldID}, updateBy(UpdateInput{ID: oldID, Body: textOf(k.body), Sources: k.srcs}))
	}
	c.t = c.t.Add(24 * time.Hour)
	for _, pc := range w.pcs {
		w.mustSend(pc.waiting[0])
	}
	bodyIs(oldID, nowBody)(t, s)
	_, err := s.db.Exec(`UPDATE audit_flags SET note=json_set(note,'$.base',-1)`) // 공통 글의 등급이 가리지 않게 한다
	must(t, err)
	trusts := func() (map[string]string, string) {
		t.Helper()
		open, err := s.OpenSplits([]string{oldID})
		must(t, err)
		out, mark := map[string]string{}, ""
		for _, one := range open[oldID] {
			if one.Lost.Body == "내가 한 말" {
				mark = one.ID
			} else {
				out[one.Lost.Body] = one.Lost.Trust
			}
		}
		return out, mark
	}
	was, mark := trusts()
	if len(was) != 2 || mark == "" || was["말하기 전의 바깥 글"] != TrustUntrusted {
		t.Fatalf("시험 전제: %v %q", was, mark)
	}
	c.t = c.t.Add(time.Hour)
	change := chosen(t, s, oldID, mark, true)
	if got, _ := trusts(); !maps.Equal(got, was) {
		t.Errorf("고른 뒤 %v, 앞 %v", got, was)
	}
	mustRevert(t, s, change, webWho)
	if got, _ := trusts(); !maps.Equal(got, was) {
		t.Errorf("되돌린 뒤 %v, 앞 %v", got, was)
	}
}
