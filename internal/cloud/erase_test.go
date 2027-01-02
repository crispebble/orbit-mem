package cloud

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// filesWith는 dir 아래에서 words를 바이트로 담은 파일이다.
func filesWith(t *testing.T, dir, words string) (found []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(words)) {
			found = append(found, filepath.Base(path))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

// 기억을 완전히 지우면 서버, 지운 컴퓨터, 그것을 받은 다른 컴퓨터의 어느 파일에도 글이 남지 않고, 둘 다 이어 받는다.
func TestForget_서버와_모든_컴퓨터의_파일에_글이_남지_않는다(t *testing.T) {
	s := newServer(t)
	a, b := s.device("노트북"), s.device("데스크톱")
	const words = "qzxwvkjhgq"
	gone := s.save(words + " " + strings.Repeat("긴 글 ", 20) + words)
	kept := s.save("남는 기억")
	for _, d := range []Dir{a, b} {
		if _, err := d.Sync(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
	}
	before := b.position()
	if len(filesWith(t, string(b), words)) == 0 || len(filesWith(t, s.dir, words)) == 0 {
		t.Fatal("지우기 전에 글이 없어 시험하지 못한다")
	}
	if _, err := a.Forget(ForgetPlan{Server: []string{gone.ID}}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Sync(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"서버": s.dir, "지운 컴퓨터": string(a), "받은 컴퓨터": string(b)} {
		if found := filesWith(t, dir, words); len(found) > 0 {
			t.Errorf("%s의 %v에 지운 글이 남았다", name, found)
		}
	}
	later := s.save("그 뒤의 기억")
	for _, d := range []Dir{a, b} {
		if did, err := d.Sync(t.Context(), 0); err != nil || did.Changes > 5 || !has(t, d, later.ID) || !has(t, d, kept.ID) || has(t, d, gone.ID) {
			t.Errorf("이어 받지 못한다: %+v %v", did, err)
		}
	}
	if at := b.position(); at.Epoch != before.Epoch || at.Seq <= before.Seq {
		t.Errorf("위치 %+v → %+v", before, at)
	}
}

// 사본을 다시 쓰다 꺼진 프로세스가 남긴 임시 파일에는 기억의 글이 있다: 연결을 끊으면 함께 없어진다.
func TestDisconnect_다시_쓰다_남은_임시_사본도_지운다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	if err := os.WriteFile(filepath.Join(string(d), ".rewrite-1.tmp"), []byte("기억의 글"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Disconnect(); err != nil {
		t.Fatal(err)
	}
	if found := filesWith(t, string(d), "기억의 글"); len(found) > 0 {
		t.Error(found)
	}
}

// 갈라짐 줄에만 제목이 든 세션 묶음도, 그 기억을 완전히 지운 뒤에 없어지면 사본의 파일에서 비운다.
func TestForget_갈라짐_줄에만_든_제목도_묶음이_없어지면_사본에서_비운다(t *testing.T) {
	const title = "배포 시간" // split이 만드는 기억의 제목이다
	korean(t)
	a, _, id := split(t)
	if text := a.start("claude", "next"); !strings.Contains(text, splitWords) {
		t.Fatalf("준비: 갈라짐 줄이 없다:\n%s", text)
	}
	_, err := a.d.Forget(ForgetPlan{Server: []string{id}}, "", "")
	must(t, err)
	if len(filesWith(t, string(a.d), title)) == 0 {
		t.Fatal("준비: 진행 중인 세션의 묶음에 제목이 없다")
	}
	a.hook(func(local *memory.Store, cloud *inject.Cloud) {
		must(t, cloud.Store.ResetSession("claude", "next"))
	})
	must(t, a.sync())
	if found := filesWith(t, string(a.d), title); len(found) > 0 {
		t.Errorf("지운 기억의 제목이 %q에 남았다", found)
	}
}
