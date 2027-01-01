package memory

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// 본문 한도는 저장과 고침이 같다. 이미 받아들인 글은 이 한도로 잃지 않는다.

var tooLong = strings.Repeat("a", 32<<10+1)

func isBodySizeRefusal(err error) bool {
	return errors.Is(err, ErrInvalid) && err.Error() == checkBodySize(tooLong).Error()
}

// lengthen은 한도가 없던 때에 고쳐 길어진 기억으로 만든다.
func lengthen(t *testing.T, s *Store, id string) {
	t.Helper()
	l := &Late{Op: "l-4444000000a1", Seen: seenNow(t, s)}
	to := l.Seen[id].Content
	to.Body = tooLong
	l.Mine = map[string]Content{id: to}
	if err := asLate(s, l, s.Now(), s.Now(), bodyEdit(id, tooLong)); err != nil || l.Outcome != LateApplied {
		t.Fatalf("이미 받아들인 긴 고침이 거절됐다: %q %v", l.Outcome, err)
	}
}

func TestUpdate_본문은_저장과_같은_한도를_지킨다(t *testing.T) {
	s, _ := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "본문", ""))
	if err := bodyEdit(oldID, tooLong)(s); !isBodySizeRefusal(err) {
		t.Errorf("%v", err)
	}
	if m := getNow(t, s, oldID); m.Body != "본문" || m.Version != 1 {
		t.Errorf("버전 %d", m.Version)
	}
	// 처음 도는 쓰기(보낼 목록에 들어갈 것)는 쓴 사람이 바로 듣는다
	if err := asLate(s, &Late{Op: "l-4444000000b1", First: true}, s.Now(), s.Now(), bodyEdit(oldID, tooLong)); !isBodySizeRefusal(err) {
		t.Errorf("보낼 쓰기: %v", err)
	}
	if err := bodyEdit(oldID, tooLong[1:])(s); err != nil {
		t.Errorf("한도에 꼭 맞는 본문: %v", err)
	}
}

func TestUpdate_이미_긴_기억도_본문을_바꾸지_않는_고침은_된다(t *testing.T) {
	s, c := newTestStore(t)
	seedMemory(t, s, oldID, fact("기억", "본문", ""))
	lengthen(t, s, oldID)
	c.t = c.t.Add(time.Hour)
	same := tooLong
	for name, run := range map[string]func(*Store) error{
		"태그":        tagEdit(oldID, "태그"),
		"제목":        updateBy(UpdateInput{ID: oldID, Title: textOf("새 제목")}),
		"같은 본문과 주제": updateBy(UpdateInput{ID: oldID, Body: &same, Topic: textOf("주제")}),
	} {
		if err := run(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if m := getNow(t, s, oldID); m.Body != tooLong || m.Title != "새 제목" || m.Topic != "주제" || len(m.Tags) != 1 {
		t.Errorf("제목 %q 주제 %q 태그 %q 본문 %d바이트", m.Title, m.Topic, m.Tags, len(m.Body))
	}
	if err := bodyEdit(oldID, tooLong+"b")(s); !isBodySizeRefusal(err) {
		t.Errorf("긴 본문을 다른 긴 본문으로: %v", err)
	}
	if err := bodyEdit(oldID, "짧은 본문")(s); err != nil {
		t.Errorf("줄이는 고침: %v", err)
	}
}
