package memory

import (
	"strings"
	"testing"
)

// 배우는 정리의 멱등 키(learn_applied.item_key)는 DB의 솔트로 만든 해시라 짧은 인용도 글을 넣어 보는 것만으로 짐작할 수 없다.
// 옛 판이 남긴 솔트 없는 키는 이미 센 것으로 본다(다시 보낸 옛 항목을 두 번 세지 않는다).
func TestLearnOnce_키는_솔트로_만들고_옛_키도_센_것으로_본다(t *testing.T) {
	s := supStore(t)
	count := 0
	rec := func() error { count++; return nil }
	if got := s.learnOnce("r1", "h", "s", LearnCorrection, "memory:m-1", "응", rec); got != "" || count != 1 {
		t.Fatalf("첫 보고 = %q %d", got, count)
	}
	if got := s.learnOnce("r2", "h", "s", LearnCorrection, "memory:m-1", "응", rec); got != LearnRejectRepeat || count != 1 {
		t.Fatalf("같은 항목 = %q %d", got, count)
	}
	var key string
	if err := s.db.QueryRow(`SELECT item_key FROM learn_applied`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if plain := legacyLearnItemKey("h", "s", LearnCorrection, "memory:m-1", "응"); key == plain || !strings.HasPrefix(key, LearnCorrection+":") {
		t.Fatalf("키가 솔트 없는 해시다: %s", key)
	}
	// 옛 키로 이미 센 항목은 다시 세지 않는다.
	if _, err := s.db.Exec(`INSERT INTO learn_applied(item_key, run_id, applied_at) VALUES(?,?,?)`,
		legacyLearnItemKey("h", "s2", LearnCorrection, "", "옛 인용"), "old", 1); err != nil {
		t.Fatal(err)
	}
	if got := s.learnOnce("r3", "h", "s2", LearnCorrection, "", "옛 인용", rec); got != LearnRejectRepeat || count != 1 {
		t.Fatalf("옛 키 = %q %d", got, count)
	}
}
