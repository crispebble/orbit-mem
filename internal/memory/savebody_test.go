package memory

import (
	"fmt"
	"slices"
	"testing"
)

// 같은 제목 경로는 본문 말고도 태그·주제·도구·보존 등급·재검토 주기를 받아 버린다. 달라서 반영되지 않은 칸을 알린다.
func TestSave_같은_제목_다른_칸은_FieldsKept로_알린다(t *testing.T) {
	s, _ := newTestStore(t)
	base := SaveInput{Kind: KindFact, Title: "배포 창은 화요일", Body: "화요일 오전", Scope: ScopeGlobal, Tags: []string{"배포"},
		Topic: "배포 창", Tools: []string{"Bash"}, Retention: RetentionDurable, ReviewAfterDays: 30, Source: Source{Kind: SourceSession, Ref: "s-1"}}
	if _, _, err := s.SaveWith(base); err != nil {
		t.Fatal(err)
	}

	// 같은 값(태그 공백·주제 공백 차이 포함)이거나 주지 않은 칸은 알리지 않는다.
	same := base
	same.Tags, same.Topic, same.Source.Ref = []string{" 배포 "}, " 배포  창", "s-2"
	_, rep, err := s.SaveWith(same)
	if err != nil || len(rep.FieldsKept) != 0 || rep.BodyChanged {
		t.Fatalf("같은 값인데 알렸습니다: %v %+v", err, rep)
	}
	none := SaveInput{Kind: KindFact, Title: "배포 창은 화요일", Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "s-3"}}
	if _, rep, err = s.SaveWith(none); err != nil || len(rep.FieldsKept) != 0 {
		t.Fatalf("주지 않은 칸을 알렸습니다: %v %+v", err, rep)
	}

	diff := base
	// 휘발로 바꾼 저장은 같은 제목이어도 다른 기억이라(휘발은 얹힌다) 보존 등급 칸은 normal로 본다.
	diff.Tags, diff.Topic, diff.Tools, diff.Retention, diff.ReviewAfterDays, diff.Source.Ref = []string{"다른"}, "다른 주제", []string{"Edit"}, "normal", 60, "s-4"
	_, rep, err = s.SaveWith(diff)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tags", "topic", "tools", "retention", "reviewAfterDays"}
	if !slices.Equal(rep.FieldsKept, want) {
		t.Errorf("FieldsKept = %v, want %v", rep.FieldsKept, want)
	}
}

// AC-3: 같은 제목으로 다시 저장할 때 정규화한 본문이 다르면 같은 기억의 새 판이 되고, 같으면(앞뒤·줄 바꿈 공백 차이) 판을 올리지
// 않고 성공으로 답한다. 본문을 주지 않으면 비교할 것이 없어 판이 오르지 않는다. 출처는 어느 쪽이든 더해진다.
func TestSave_같은_제목_다른_본문이면_새_판이고_같은_본문이면_판을_올리지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	first, _, err := s.SaveWith(SaveInput{Kind: KindFact, Title: "배포 창은 화요일", Body: "화요일 오전", Scope: ScopeGlobal,
		Source: Source{Kind: SourceSession, Ref: "s-1"}})
	if err != nil {
		t.Fatal(err)
	}
	m, rep, err := s.SaveWith(SaveInput{Kind: KindFact, Title: "배포 창은 화요일", Body: "화요일 오후로 바뀜", Scope: ScopeGlobal,
		Source: Source{Kind: SourceSession, Ref: "s-2"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != first.ID || !rep.BodyChanged || m.Body != "화요일 오후로 바뀜" || m.Version != first.Version+1 || len(m.Sources) != 2 {
		t.Fatalf("다른 본문이 새 판이 아니다: %+v %+v", m, rep)
	}
	for i, body := range []string{" 화요일  오후로\n바뀜 \n", ""} {
		again, rep, err := s.SaveWith(SaveInput{Kind: KindFact, Title: "배포 창은 화요일", Body: body, Scope: ScopeGlobal,
			Source: Source{Kind: SourceSession, Ref: fmt.Sprintf("s-%d", i+3)}})
		if err != nil {
			t.Fatal(err)
		}
		if again.Version != m.Version || rep.BodyChanged || again.Body != m.Body || len(again.Sources) != 3+i {
			t.Fatalf("본문 %q: 판이 올랐거나 출처가 없다: %+v %+v", body, again, rep)
		}
		hist, err := s.History(m.ID)
		if err != nil || len(hist) != m.Version {
			t.Fatalf("판 이력 %d개, 판 %d: %v", len(hist), m.Version, err)
		}
	}
}

// AC-3(memory_update): 정규화한 본문이 같고 다른 칸도 그대로인 고침은 판을 올리지 않고 성공한다. 다른 본문이면 새 판이다.
func TestUpdate_같은_본문의_고침은_판을_올리지_않는다(t *testing.T) {
	s, _ := newTestStore(t)
	m, err := s.Save(SaveInput{Kind: KindFact, Title: "빌드는 make", Body: "make all 로 빌드한다", Scope: ScopeGlobal,
		Source: Source{Kind: SourceSession, Ref: "s-1"}})
	if err != nil {
		t.Fatal(err)
	}
	same := "make all 로\n빌드한다 "
	for _, action := range []string{"", "edit"} { // memory_update는 action edit을 넘긴다
		got, err := s.Update(UpdateInput{ID: m.ID, Body: &same, Action: action, Who: Who{Actor: ActorAI}})
		if err != nil || got.Version != m.Version || got.Body != m.Body {
			t.Fatalf("같은 본문 고침(action %q) %+v %v", action, got, err)
		}
	}
	diff := "go build 로 빌드한다"
	got, err := s.Update(UpdateInput{ID: m.ID, Body: &diff, Who: Who{Actor: ActorAI}})
	if err != nil || got.Version != m.Version+1 || got.Body != diff {
		t.Fatalf("다른 본문 고침 %+v %v", got, err)
	}
}

// 같은 제목에 준 값만 비교한다: 기본값이 채워진 값이나 주지 않은 칸은 알리지 않고, ttlDays와 normal 명시는 알린다.
func TestSave_같은_제목_보존_칸은_준_값으로만_비교한다(t *testing.T) {
	s, _ := newTestStore(t)
	save := func(title string, mod func(*SaveInput)) SaveReport {
		in := SaveInput{Kind: KindFact, Title: title, Scope: ScopeGlobal, Source: Source{Kind: SourceSession, Ref: "s"}}
		mod(&in)
		_, rep, err := s.SaveWith(in)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	save("휘발 값", func(in *SaveInput) { in.Retention, in.TTLDays = RetentionVolatile, 1 })
	if rep := save("휘발 값", func(in *SaveInput) { in.Retention, in.TTLDays = RetentionVolatile, 6 }); !slices.Equal(rep.FieldsKept, []string{"ttlDays"}) {
		t.Errorf("ttl만 다른데 FieldsKept = %v", rep.FieldsKept)
	}
	if rep := save("휘발 값", func(in *SaveInput) { in.Retention, in.TTLDays = RetentionVolatile, 1 }); len(rep.FieldsKept) != 0 {
		t.Errorf("같은 ttl인데 알렸습니다: %v", rep.FieldsKept)
	}

	save("영구 값", func(in *SaveInput) { in.Retention, in.ReviewAfterDays = RetentionDurable, 30 })
	if rep := save("영구 값", func(in *SaveInput) { in.Retention = RetentionDurable }); len(rep.FieldsKept) != 0 {
		t.Errorf("주지 않은 재검토 주기(기본 90 채움)를 알렸습니다: %v", rep.FieldsKept)
	}
	if rep := save("영구 값", func(in *SaveInput) { in.Retention = "normal" }); !slices.Equal(rep.FieldsKept, []string{"retention"}) {
		t.Errorf("normal 명시를 알리지 않았습니다: %v", rep.FieldsKept)
	}

	save("태그 값", func(in *SaveInput) { in.Tags = []string{"가", "나"} })
	if rep := save("태그 값", func(in *SaveInput) { in.Tags = []string{"나", "가"} }); len(rep.FieldsKept) != 0 {
		t.Errorf("태그 순서만 다른데 알렸습니다: %v", rep.FieldsKept)
	}
}
