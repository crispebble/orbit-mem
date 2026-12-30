package cloud

import (
	"errors"
	"os"
	"testing"
)

func TestSent_깨진_파일은_빈_것으로_읽고_다시_적는다(t *testing.T) {
	saved := func(*sentKey) *sentKey { return &sentKey{Saved: true} }
	for name, content := range map[string]string{"빈 파일": "", "잘린 파일": `{"device":"d-1","ke`, "다른 꼴": `{"device":"d-1","keys":"k"}`} {
		t.Run(name, func(t *testing.T) {
			d := Dir(t.TempDir())
			if err := os.WriteFile(d.sentPath(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := d.sent("d-1", "k"); err != nil {
				t.Errorf("깨진 파일을 두고 물음: %v", err)
			}
			if err := d.setSent("d-1", "k", saved); err != nil {
				t.Fatalf("깨진 파일 위에 적음: %v", err)
			}
			if err := d.sent("d-1", "k"); !errors.Is(err, ErrSavedThere) {
				t.Errorf("적은 뒤: %v", err)
			}
		})
	}
}

// 있는 것을 읽지 못하면 적힌 키가 있는지 알 수 없다. 빈 것으로 보고 덮어쓰면 두 번 저장된다.
func TestSent_읽지_못하는_파일은_오류다(t *testing.T) {
	d := Dir(t.TempDir())
	if err := os.Mkdir(d.sentPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.sent("d-1", "k"); err == nil || errors.Is(err, ErrSavedThere) || errors.Is(err, ErrUnsure) {
		t.Errorf("물음: %v", err)
	}
	if err := d.setSent("d-1", "k", func(*sentKey) *sentKey { return &sentKey{} }); err == nil {
		t.Error("읽지 못했는데 적었다")
	}
}
