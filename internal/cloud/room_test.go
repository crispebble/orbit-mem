package cloud

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// 크기를 잴 때 고른 기억을 디스크에 적지 않는다: 도중에 죽어도 남는 파일이 없다. 값은 파일 DB에서 잰 것과 같다.
func TestPushRoom_디스크에_적지_않고_잰다(t *testing.T) {
	s := newServer(t)
	d := s.device("노트북")
	if _, err := d.Sync(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	var list []memory.Memory
	for i := range 200 {
		list = append(list, s.save("보낼 기억 "+strconv.Itoa(i)+" "+strings.Repeat("긴 글 ", 20)))
	}
	file, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	empty, err := file.Used()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if _, err := file.ImportWith(m, "room", false); err != nil {
			t.Fatal(err)
		}
	}
	used, err := file.Used()
	if err != nil {
		t.Fatal(err)
	}
	// 사본을 열어 두어 그 파일들이 이미 있게 한 다음, 폴더에 무엇이 생겼다 없어지는지 본다
	have, _, err := memory.OpenRead(d.DB())
	if err != nil {
		t.Fatal(err)
	}
	defer have.Close()
	have.Exists("")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(string(d), old, old); err != nil {
		t.Fatal(err)
	}
	need, err := d.sizeOfNew(list)
	if err != nil || need != (used-empty)*11/10 || need == 0 {
		t.Errorf("%d %d %v", need, (used-empty)*11/10, err)
	}
	if fi, err := os.Stat(string(d)); err != nil || !fi.ModTime().Equal(old) {
		t.Errorf("클라우드 폴더에 무엇을 만들었다: %v", err)
	}
}
