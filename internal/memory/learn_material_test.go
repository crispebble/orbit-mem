package memory

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

// injectedEvent records that ids were put into session (a host request key: "<session>" or "<session>/<agent>").
func injectedEvent(t *testing.T, s *Store, kind, session string, data map[string]any) {
	t.Helper()
	if err := s.RecordEvent(Event{Kind: kind, Host: learnHost, Session: session}, data); err != nil {
		t.Fatal(err)
	}
}

func sessionOf(m LearnMaterial, id string) (LearnSession, bool) {
	for _, ss := range m.Sessions {
		if ss.Session == id {
			return ss, true
		}
	}
	return LearnSession{}, false
}

func TestLearnMaterial_세션마다_넣은_기억과_저장한_기억을_주고_정리_에이전트_자신의_주입은_뺀다(t *testing.T) {
	s, _ := newTestStore(t)
	a, _ := mustSave(t, s, aiLearns(KindLesson, "롤백은 이전 태그로 한다", ""))
	b, _ := mustSave(t, s, aiLearns(KindLesson, "시험은 임시 폴더에서 돈다", ""))
	own, _ := mustSave(t, s, aiLearns(KindLesson, "정리 에이전트만 받은 기억", ""))
	other, _ := mustSave(t, s, aiLearns(KindLesson, "다른 세션에 넣은 기억", ""))
	ids := recentSessions(t, s, "m", 5)
	sid := ids[4]
	injectedEvent(t, s, EventInjectSessionStart, sid, map[string]any{"memoryIds": []string{a.ID}})
	injectedEvent(t, s, EventInjectSubagent, sid+"/agent-1", map[string]any{"memoryIds": []string{b.ID}, "agentType": "worker"})
	injectedEvent(t, s, EventInjectSubagent, sid+"/agent-2", map[string]any{"memoryIds": []string{own.ID}, "agentType": "cleanup-kind"})
	injectedEvent(t, s, EventInjectTool, sid+"/agent-2", map[string]any{"memoryIds": []string{own.ID}, "agentType": "cleanup-kind"})
	injectedEvent(t, s, EventInjectPrompt, ids[0], map[string]any{"memoryIds": []string{other.ID}})
	injectedEvent(t, s, EventInjectPrompt, sid+"x", map[string]any{"memoryIds": []string{other.ID}}) // 이름만 비슷한 다른 세션
	saved, _ := mustSave(t, s, SaveInput{Kind: KindLesson, Title: "배포 전에 드라이런을 돌린다", Source: Source{Kind: SourceSession, Ref: "s"},
		Who: Who{Actor: ActorAI}, Session: sid + "/agent-1"})
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.LearnMaterial(tk.Ticket, LearnOptions{SkipAgent: "cleanup-kind"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Sessions) != 5 || m.RunID != tk.RunID {
		t.Fatalf("sessions %d run %s", len(m.Sessions), m.RunID)
	}
	ss, ok := sessionOf(m, sid)
	if !ok {
		t.Fatal("session missing")
	}
	slices.Sort(ss.Injected)
	want := []string{a.ID, b.ID}
	slices.Sort(want)
	if !slices.Equal(ss.Injected, want) || ss.Host != learnHost {
		t.Fatalf("injected %v want %v (host %q)", ss.Injected, want, ss.Host)
	}
	if !slices.Equal(ss.Saved, []string{saved.ID}) {
		t.Fatalf("saved %v", ss.Saved)
	}
	if first, _ := sessionOf(m, ids[0]); !slices.Equal(first.Injected, []string{other.ID}) || len(first.Saved) != 0 {
		t.Fatalf("first session %+v", first)
	}
	// 재료를 받으면 표는 재료 단계로 넘어가고 끝낼 기한이 2시간으로 늘어난다.
	var state string
	var exp int64
	s.DB().QueryRow(`SELECT state, expires_at FROM learn_runs WHERE id=?`, tk.RunID).Scan(&state, &exp)
	if state != LearnStateMaterial || exp != tk.CreatedAt+LearnRunTTL.Milliseconds() {
		t.Fatalf("run %s %d", state, exp)
	}
}

func TestLearnMaterial_중복_후보와_주제_없는_기억을_준다(t *testing.T) {
	s, _ := newTestStore(t)
	ids := recentSessions(t, s, "d", 5)
	old, _ := mustSave(t, s, aiLearns(KindLesson, "배포 전에는 드라이런을 먼저 돌린다", ""))
	dup, _ := mustSave(t, s, SaveInput{Kind: KindLesson, Title: "배포 전에 드라이런을 먼저 돌린다", Source: Source{Kind: SourceSession, Ref: "s"},
		Who: Who{Actor: ActorAI}, Session: ids[2]})
	if dup.ID == old.ID {
		t.Fatal("the fixture saved one memory")
	}
	topical, _ := mustSave(t, s, aiLearns(KindDecision, "릴리스는 화요일", "release-day"))
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.LearnMaterial(tk.Ticket, LearnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Duplicates) != 1 {
		t.Fatalf("duplicates %+v", m.Duplicates)
	}
	pair := []string{m.Duplicates[0].A.ID, m.Duplicates[0].B.ID}
	if !slices.Contains(pair, old.ID) || !slices.Contains(pair, dup.ID) || m.Duplicates[0].Score < DefaultSimilarMin {
		t.Fatalf("pair %+v", m.Duplicates[0])
	}
	var topicless []string
	for _, b := range m.Topicless {
		topicless = append(topicless, b.ID)
	}
	if !slices.Contains(topicless, old.ID) || !slices.Contains(topicless, dup.ID) || slices.Contains(topicless, topical.ID) {
		t.Fatalf("topicless %v", topicless)
	}
}

func TestLearnMaterial_요지_함수가_없거나_실패하거나_비어도_된다(t *testing.T) {
	s, _ := newTestStore(t)
	recentSessions(t, s, "g", 5)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]SessionDigest{
		"nil":   nil,
		"empty": func(host, session string) (LearnDigest, error) { return LearnDigest{}, nil },
		"error": func(host, session string) (LearnDigest, error) { return LearnDigest{}, errors.New("no transcript") },
	} {
		m, err := s.LearnMaterial(tk.Ticket, LearnOptions{Digest: d})
		if err != nil || len(m.Sessions) != 5 {
			t.Fatalf("%s: %d sessions %v", name, len(m.Sessions), err)
		}
		for _, ss := range m.Sessions {
			if ss.Digest != nil {
				t.Fatalf("%s: digest %+v", name, ss.Digest)
			}
		}
		if name == "error" && m.DigestErrors != 5 {
			t.Fatalf("digest errors %d", m.DigestErrors)
		}
	}
}

func TestLearnMaterial_4만_자를_넘으면_오래된_세션부터_덜어_내고_수를_적는다(t *testing.T) {
	s, _ := newTestStore(t)
	ids := recentSessions(t, s, "big", 8)
	big := strings.Repeat("가", 9000) // 세션 하나에 9천 자: 다섯이면 넘는다
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.LearnMaterial(tk.Ticket, LearnOptions{Digest: func(host, session string) (LearnDigest, error) {
		return LearnDigest{Prompts: []string{session + " " + big}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Runes > LearnMaterialMaxRunes || m.Runes != utf8.RuneCountInString(mustJSON(t, m)) {
		t.Fatalf("runes %d", m.Runes)
	}
	if m.DroppedSessions == 0 || m.DroppedSessions+len(m.Sessions) != 8 {
		t.Fatalf("dropped %d kept %d", m.DroppedSessions, len(m.Sessions))
	}
	// 남은 것은 가장 최근 세션들이다.
	kept := ids[m.DroppedSessions:]
	for i, ss := range m.Sessions {
		if ss.Session != kept[i] {
			t.Fatalf("kept %d = %s, want %s", i, ss.Session, kept[i])
		}
	}
}

// 재료(대화 발췌)는 응답으로만 나가고 DB 파일(WAL 포함)에는 쓰이지 않는다.
func TestLearnMaterial_재료는_DB에_쓰지_않는다(t *testing.T) {
	testtier.Heavy(t, "SQLite")
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	recentSessions(t, s, "w", 5)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	marker := "zq-digest-marker-7731"
	if _, err := s.LearnMaterial(tk.Ticket, LearnOptions{Digest: func(host, session string) (LearnDigest, error) {
		return LearnDigest{Prompts: []string{marker}, Replies: []string{marker}, Tools: []string{marker}}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	files, _ := filepath.Glob(path + "*")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte(marker)) {
			t.Fatalf("%s holds the material", f)
		}
	}
}

// 첫 정리는 최근 7일 세션만 본다.
func TestLearnMaterial_첫_정리는_최근_7일만_본다(t *testing.T) {
	s, _ := newTestStore(t)
	now := s.nowMs()
	humanSessions(t, s, learnHost, "old", now-8*24*time.Hour.Milliseconds())
	recentSessions(t, s, "new", 5)
	tk, err := s.LearnAcquire(learnHost)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.LearnMaterial(tk.Ticket, LearnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sessionOf(m, "old-0"); ok || len(m.Sessions) != 5 {
		t.Fatalf("sessions %d", len(m.Sessions))
	}
}
