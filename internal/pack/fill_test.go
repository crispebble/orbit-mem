package pack

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

func ptr[T any](v T) *T { return &v }

func TestFill_새것부터_모두_채우고_할_일이_없으면_실행기를_띄우지_않는다(t *testing.T) {
	b := newBox(t)
	b.saveMany(3)
	var got []string
	var steps [][2]int
	in := b.input(func(text string) ([]byte, error) { got = append(got, text); return works(text) })
	in.Progress = func(done, total int) { steps = append(steps, [2]int{done, total}) }
	r := b.fill(in)
	if want := []string{"계약 2", "계약 1", "계약 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("차례 %q", got)
	}
	if r != (FillResult{Total: 3, Made: 3}) || !reflect.DeepEqual(steps, [][2]int{{1, 3}, {2, 3}, {3, 3}}) {
		t.Fatalf("%+v %v", r, steps)
	}
	b.wantAllFilled()
	in.NewEncoder = func(context.Context) (Encoder, error) { t.Error("실행기를 띄웠다"); return nil, errors.New("x") }
	if r := b.fill(in); r != (FillResult{Total: 3}) {
		t.Fatalf("%+v", r)
	}
}

// Fill은 설정을 보지 않는다: 설치는 켜기 전에 채운다.
func TestFill_설정이_없거나_옛_버전이거나_꺼져_있어도_채운다(t *testing.T) {
	b := newBox(t)
	for i, p := range []*config.SearchPack{nil, {Name: b.m.Name, Version: "0", On: true}, {Name: b.m.Name, Version: b.m.Version}} {
		b.choose(p)
		b.save(fmt.Sprintf("계약 %d", i))
		if r := b.fill(b.input(works)); r.Made != 1 {
			t.Fatalf("%+v: %+v", p, r)
		}
		b.wantAllFilled()
	}
}

func TestFill_채우는_중에_저장한_기억도_찬다(t *testing.T) {
	b := newBox(t)
	b.saveMany(2)
	in := b.input(works)
	late := 0
	in.Progress = func(int, int) {
		if late++; late <= 2 {
			b.save(fmt.Sprintf("나중 %d", late))
		}
	}
	if r := b.fill(in); r.Made != 4 || r.Total != 4 {
		t.Fatalf("%+v", r)
	}
	b.wantAllFilled()
}

// 글을 만드는 동안 고친 기억에는 옛 글의 벡터를 쓰지 않고 새 글로 다시 만든다.
func TestFill_만드는_동안_고친_글로_다시_만든다(t *testing.T) {
	b := newBox(t)
	m := b.save("계약")
	first := true
	in := b.input(func(text string) ([]byte, error) {
		if first {
			if _, err := b.store.Update(memory.UpdateInput{ID: m.ID, Body: ptr("새 본문")}); err != nil {
				t.Fatal(err)
			}
		} else if !strings.Contains(text, "새 본문") {
			t.Errorf("옛 글로 만들었다: %q", text)
		}
		return works(text)
	})
	in.Progress = func(int, int) {
		if first && len(b.stored()) != 0 {
			t.Error("옛 글의 벡터를 썼다")
		}
		first = false
	}
	b.fill(in)
	b.wantAllFilled()
}

func TestFill_고친_기억만_다시_만들고_핵심_표시는_상관없다(t *testing.T) {
	b := newBox(t)
	b.save("그대로")
	m := b.save("계약")
	b.fill(b.input(works))
	if _, err := b.store.Update(memory.UpdateInput{ID: m.ID, Aliases: ptr([]string{"약정"})}); err != nil {
		t.Fatal(err)
	}
	if r := b.fill(b.input(works)); r.Made != 1 {
		t.Fatalf("%+v", r)
	}
	b.wantAllFilled()
}

func TestFill_만드는_동안_영구_삭제한_기억의_벡터를_남기지_않는다(t *testing.T) {
	b := newBox(t)
	keep, gone := b.save("남는 것"), b.save("지울 것")
	b.fill(b.input(func(text string) ([]byte, error) {
		if text == "지울 것" {
			b.forget(gone.ID)
		}
		return works(text)
	}))
	if s := b.stored(); len(s) != 1 || s[keep.ID] == "" {
		t.Fatalf("%v", s)
	}
}

// 기억이 있는지 본 뒤와 쓰기 사이에 지우면, 지우는 쪽은 아직 없는 벡터를 지나친다.
func TestFill_확인과_쓰기_사이에_영구_삭제한_기억의_벡터를_남기지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("남는 것")
	gone, bad := b.save("지울 것"), b.save("실패할 것")
	in := b.input(func(text string) ([]byte, error) {
		if text == "실패할 것" {
			return nil, errors.New("x")
		}
		return works(text)
	})
	in.checked = func(id string) {
		if id == gone.ID || id == bad.ID {
			b.forget(id)
		}
	}
	// 채우기가 끝까지 가지 못해도 남지 않아야 하므로, 다음 바퀴가 치우기 전에 본다.
	in.Progress = func(int, int) {
		if _, left := b.stored()[gone.ID]; left || len(b.tries()) != 0 {
			t.Errorf("쓴 뒤에 다시 보지 않았다: %v", b.tries())
		}
	}
	b.fill(in)
	b.wantAllFilled()
	if n := b.tries(); len(n) != 0 {
		t.Fatalf("지운 기억의 실패가 남았다: %v", n)
	}
}

func TestFill_현재값이_아닌_기억의_벡터를_지우고_다른_지문은_건드리지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("남는 것")
	old := b.save("치울 것")
	b.fill(b.input(works))
	db := b.raw()
	for _, q := range []string{
		`INSERT INTO vectors VALUES('다른 지문', 'm-gone', x'00', x'')`,
		`INSERT INTO skips VALUES('다른 지문', 'm-gone', x'00', 1, 'x')`,
		`INSERT INTO skips VALUES('` + b.fingerprint() + `', 'm-gone', x'00', 1, 'x')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.store.SetState(old.ID, memory.StateRemoved, "x"); err != nil {
		t.Fatal(err)
	}
	b.fill(b.input(works))
	b.wantAllFilled()
	var vectors, skips int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM vectors WHERE fingerprint='다른 지문'), (SELECT COUNT(*) FROM skips)`).Scan(&vectors, &skips); err != nil || vectors != 1 || skips != 1 {
		t.Fatalf("다른 지문의 벡터 %d, 실패 %d %v", vectors, skips, err)
	}
}

func TestFill_아는_단어가_없는_글은_빈_벡터로_남는다(t *testing.T) {
	b := newBox(t)
	b.save("기억")
	for want := 1; want >= 0; want-- {
		if r := b.fill(b.input(func(string) ([]byte, error) { return []byte{}, nil })); r.Made != want {
			t.Fatalf("%+v, want %d", r, want)
		}
	}
	b.wantAllFilled()
}

func TestFill_할_일이_아니게_되면_쓰지_않고_멈춘다(t *testing.T) {
	b := newBox(t)
	b.saveMany(5)
	made, valid := 0, true
	in := b.input(func(text string) ([]byte, error) {
		if made++; made == 3 {
			valid = false
		}
		return works(text)
	})
	in.Valid = func() bool { return valid }
	r := b.fill(in)
	if !r.Stopped || r.Made != 2 || made != 3 || len(b.stored()) != 2 {
		t.Fatalf("%+v, 만든 것 %d, 쓴 것 %d", r, made, len(b.stored()))
	}
}

// 잠금을 기다리는 사이에 확장팩을 지웠으면 벡터 파일을 다시 만들지 않는다.
func TestFill_처음부터_할_일이_아니면_벡터_파일을_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	in := b.input(works)
	in.Valid = func() bool { return false }
	if r := b.fill(in); !r.Stopped {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(b.vectorsPath()); !os.IsNotExist(err) {
		t.Fatalf("벡터 파일이 생겼다: %v", err)
	}
}

func TestFill_취소하면_실패로_세지_않는다(t *testing.T) {
	b := newBox(t)
	b.saveMany(3)
	b.behave(fake{On: "계약 1", Do: "hang"})
	in := b.input(nil)
	in.NewEncoder = nil // 확장팩의 실행기
	ctx, cancel := context.WithCancel(context.Background())
	go func() { b.wait("hang", 1); cancel() }()
	if _, err := Fill(ctx, in); !errors.Is(err, context.Canceled) || errors.Is(err, ErrEncoder) {
		t.Fatal(err)
	}
	if e, _ := b.fault(); e != "" || len(b.tries()) != 0 || len(b.stored()) != 1 {
		t.Fatalf("%q %v", e, b.tries())
	}
}

func TestFill_준비를_기다리다_취소하면_고장으로_적지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.behave(fake{Start: "silent"})
	in := b.input(nil)
	in.NewEncoder = nil
	ctx, cancel := context.WithCancel(context.Background())
	go func() { b.wait("start", 1); cancel() }()
	if _, err := Fill(ctx, in); !errors.Is(err, context.Canceled) || errors.Is(err, ErrEncoder) {
		t.Fatal(err)
	}
	if text, _ := b.fault(); text != "" {
		t.Fatalf("%q", text)
	}
}

func TestFill_실행기의_고장은_까닭을_적고_기억의_실패로_세지_않는다(t *testing.T) {
	for name, c := range map[string]struct {
		f    fake
		want string
	}{
		"준비되지 않는다":   {fake{Start: "exit"}, "body.onnx: no such file"},
		"모든 글에서 멈춘다": {fake{On: "*", Do: "hang"}, "too long"},
		// 오류 답은 상한에 세지 않으므로, 자가 점검이 없으면 모든 기억을 실패로 적는다.
		"모든 글에 오류로 답한다": {fake{On: "*", Do: "error"}, "could not encode"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.saveMany(20)
			b.behave(c.f)
			in := b.input(nil)
			in.NewEncoder = b.start
			if _, err := Fill(context.Background(), in); !errors.Is(err, ErrEncoder) || !strings.Contains(err.Error(), c.want) {
				t.Fatal(err)
			}
			text, at := b.fault()
			if !strings.Contains(text, c.want) || at == 0 || len(b.tries()) != 0 || len(b.stored()) != 0 {
				t.Fatalf("%q %d %v", text, at, b.tries())
			}
			if n := b.count("start"); n > 2 {
				t.Fatalf("실행기를 %d번 띄웠다", n)
			}
			// 이어지는 같은 고장은 새 오류가 아니다: 처음 생긴 때가 그대로다.
			time.Sleep(5 * time.Millisecond)
			if _, err := Fill(context.Background(), in); !errors.Is(err, ErrEncoder) {
				t.Fatal(err)
			}
			if _, again := b.fault(); again != at {
				t.Fatalf("오류가 생긴 때가 %d에서 %d로 바뀌었다", at, again)
			}
			b.behave(fake{})
			b.fill(in)
			if text, at := b.fault(); text != "" || at != 0 {
				t.Fatalf("나은 뒤에도 오류가 남았다: %q %d", text, at)
			}
			b.wantAllFilled()
		})
	}
}

// 60초씩 기다리는 멈춤이 기억 수만큼 이어지지 않는다. 앞은 다시 띄워도 낫지 않는 실행기, 뒤는 띄울 때마다 몇 건만 되는 실행기다.
func TestFill_몇_건_성공한_뒤_멈추는_실행기는_곧_고장으로_끝난다(t *testing.T) {
	for name, f := range map[string]fake{"다시 띄워도": {Sick: 3}, "띄울 때마다": {Tired: 3}, "자가 점검만 된다": {On: "계약 ", Do: "hang"}} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.saveMany(60)
			b.behave(f)
			in := b.input(nil)
			in.NewEncoder = b.start
			r, err := Fill(context.Background(), in)
			if !errors.Is(err, ErrEncoder) {
				t.Fatalf("%+v %v", r, err)
			}
			if text, _ := b.fault(); text == "" {
				t.Fatal("오류를 적지 않았다")
			}
			if n := b.count("start"); n > maxFailures+1 {
				t.Fatalf("실행기를 %d번 띄웠다", n)
			}
		})
	}
}

func TestFill_늘_실패하는_기억은_나머지를_막지_않고_세_번_뒤에_건너뛴다(t *testing.T) {
	b := newBox(t)
	b.saveMany(4)
	one, two := b.save("독 하나"), b.save("독 둘") // 가장 새것이라 늘 맨 먼저다
	b.behave(fake{On: "독", Do: "crash"})
	in := b.input(nil)
	in.NewEncoder = nil
	for try := 1; try <= 3; try++ {
		if r := b.fill(in); r.Failed != 2 {
			t.Fatalf("%d번째: %+v", try, r)
		}
		b.wantAllFilled(one.ID, two.ID)
		if n := b.tries(); n[one.ID] != try || n[two.ID] != try || len(n) != 2 {
			t.Fatalf("%d번째: %v", try, n)
		}
	}
	if e, _ := b.fault(); e != "" {
		t.Fatalf("기억의 실패를 고장으로 적었다: %q", e)
	}
	starts := b.count("start")
	if r := b.fill(in); r != (FillResult{Total: 6, Skipped: 2}) || b.count("start") != starts {
		t.Fatalf("건너뛰지 않았다: %+v", r)
	}
	// 글이 바뀌면 다시 해 본다.
	if _, err := b.store.Update(memory.UpdateInput{ID: one.ID, Title: ptr("나은 하나")}); err != nil {
		t.Fatal(err)
	}
	if r := b.fill(in); r.Made != 1 || r.Skipped != 1 {
		t.Fatalf("%+v", r)
	}
	b.wantAllFilled(two.ID)
	if n := b.tries(); len(n) != 1 || n[two.ID] != 3 {
		t.Fatalf("성공한 기억의 실패가 남았다: %v", n)
	}
	in.Retry = true
	if r := b.fill(in); r.Failed != 1 || b.tries()[two.ID] != 1 {
		t.Fatalf("처음부터 다시 하지 않았다: %+v %v", r, b.tries())
	}
}

func TestFill_실패한_뒤_고친_글은_새로_센다(t *testing.T) {
	b := newBox(t)
	m := b.save("독")
	fails := b.input(func(text string) ([]byte, error) {
		if strings.HasPrefix(text, "독") {
			return nil, errors.New("x")
		}
		return works(text)
	})
	b.fill(fails)
	b.fill(fails)
	if _, err := b.store.Update(memory.UpdateInput{ID: m.ID, Title: ptr("독 둘")}); err != nil {
		t.Fatal(err)
	}
	b.fill(fails)
	if n := b.tries()[m.ID]; n != 1 {
		t.Fatalf("바뀐 글의 실패 %d번", n)
	}
}

func TestFill_남기는_오류에_기억의_글이_없다(t *testing.T) {
	for _, do := range []string{"crash", "error", "garbage"} {
		b := newBox(t)
		b.save("비밀 계약")
		b.behave(fake{On: "비밀", Do: do})
		in := b.input(nil)
		in.NewEncoder = nil
		b.fill(in)
		var text string
		if err := b.raw().QueryRow(`SELECT error FROM skips`).Scan(&text); err != nil || text == "" || strings.Contains(text, "비밀") {
			t.Fatalf("%s: %q %v", do, text, err)
		}
	}
}

// 오류 답은 빨라서 많아도 나머지를 막을 까닭이 없다. 가장 새것이 늘 실패하면 상한에 걸리는 채우기는 다시 불러도 한 건도 못 만든다.
func TestFill_오류_답을_받는_기억이_많아도_한_번에_나머지가_모두_찬다(t *testing.T) {
	b := newBox(t)
	b.saveMany(20)
	var bad []string
	for i := range 2 * maxFailures {
		bad = append(bad, b.save(fmt.Sprintf("독 %d", i)).ID)
	}
	b.behave(fake{On: "독", Do: "error"})
	in := b.input(nil)
	in.NewEncoder = nil
	in.Retry = true
	for range 2 {
		if r := b.fill(in); r.Failed != len(bad) {
			t.Fatalf("%+v", r)
		}
		b.wantAllFilled(bad...)
		if e, _ := b.fault(); e != "" || len(b.tries()) != len(bad) {
			t.Fatalf("고장 %q, 실패 %v", e, b.tries())
		}
	}
}

// 규약의 오류 답이 아닌 실패는 얼마나 걸렸는지 모르므로 센다.
func TestFill_까닭을_모르는_실패가_이어지면_고장으로_끝난다(t *testing.T) {
	b := newBox(t)
	b.saveMany(maxFailures + 1)
	r, err := Fill(context.Background(), b.input(func(text string) ([]byte, error) {
		if strings.HasPrefix(text, "점검") {
			return works(text)
		}
		return nil, errors.New("x")
	}))
	if !errors.Is(err, ErrEncoder) || r.Failed != maxFailures {
		t.Fatalf("%+v %v", r, err)
	}
}

// 기억마다 실패해 고장으로 끝낼 때도 실행기가 한 말을 옮기지 않는다.
func TestFill_이어진_실패로_적는_고장에도_기억의_글이_없다(t *testing.T) {
	b := newBox(t)
	for i := range maxFailures {
		b.save(fmt.Sprintf("비밀 %d", i))
	}
	b.behave(fake{On: "비밀", Do: "crash"})
	in := b.input(nil)
	in.NewEncoder = nil
	_, err := Fill(context.Background(), in)
	if !errors.Is(err, ErrEncoder) || strings.Contains(err.Error(), "비밀") {
		t.Fatal(err)
	}
	if text, _ := b.fault(); text == "" || strings.Contains(text, "비밀") {
		t.Fatalf("%q", text)
	}
}

func TestFill_기억_DB에_쓰지_않고_실행기를_기다리는_동안_쥐지_않는다(t *testing.T) {
	b := newBox(t)
	b.saveMany(3)
	other, err := sqlitedb.OpenWith(b.store.Path(), sqlitedb.Options{Existing: true})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	version := func() (v int) {
		if err := other.QueryRow(`PRAGMA data_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := version()
	b.fill(b.input(func(text string) ([]byte, error) {
		// 읽는 트랜잭션이 열려 있으면 TRUNCATE 체크포인트가 기다림 없이는 끝나지 않는다.
		var busy, a, c int
		if err := other.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &a, &c); err != nil || busy != 0 {
			t.Errorf("기억 DB를 쥐고 있다: %d %v", busy, err)
		}
		return works(text)
	}))
	if got := version(); got != before {
		t.Fatalf("기억 DB에 썼다: %d → %d", before, got)
	}
}

func TestFill_스키마가_맞지_않는_기억_DB에서는_아무것도_하지_않고_까닭을_준다(t *testing.T) {
	for name, change := range map[string]string{
		"더 새 버전": `UPDATE meta SET value='999' WHERE key='schema.version'`,
		"옛 버전":   `UPDATE meta SET value='7' WHERE key='schema.version'`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.save("계약")
			if _, err := b.store.DB().Exec(change); err != nil {
				t.Fatal(err)
			}
			in := b.input(func(string) ([]byte, error) { t.Error("벡터를 만들었다"); return works("") })
			if _, err := Fill(context.Background(), in); !errors.Is(err, ErrSchema) {
				t.Fatal(err)
			}
			if err := Work(context.Background(), b.home); !errors.Is(err, ErrSchema) {
				t.Fatal(err)
			}
			if _, err := os.Stat(b.vectorsPath()); !os.IsNotExist(err) {
				t.Fatalf("벡터 파일을 만들었다: %v", err)
			}
		})
	}
}

func TestFill_벡터_파일은_주인만_읽는다(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX permissions")
	}
	b := newBox(t)
	b.saveMany(2)
	check := func(string) ([]byte, error) {
		for _, name := range []string{VectorsName, VectorsName + "-wal", VectorsName + "-shm"} {
			if st, err := os.Stat(filepath.Join(b.home, name)); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", name, st, err)
			}
		}
		return works("")
	}
	b.fill(b.input(check))
	b.work()
	if st, err := os.Stat(filepath.Join(b.home, LockName)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("잠금 파일: %v %v", st, err)
	}
	// 권한이 느슨해진 파일도 다시 조인다.
	if err := os.Chmod(b.vectorsPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	b.save("새것")
	b.fill(b.input(check))
}

// spoil damages the vector file in one of the ways a crash or another program can.
func (b *box) spoil(how string) {
	b.t.Helper()
	path := b.vectorsPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	switch how {
	case "없음":
		err = os.Remove(path)
	case "빈 파일":
		err = os.WriteFile(path, nil, 0o600)
	case "다른 내용":
		err = os.WriteFile(path, []byte(strings.Repeat("이것은 DB가 아니다", 1000)), 0o600)
	case "잘린 파일":
		err = os.WriteFile(path, raw[:4096+100], 0o600)
	case "깨진 장":
		for i := 4096; i < len(raw); i++ {
			raw[i] = 0xff
		}
		err = os.WriteFile(path, raw, 0o600)
	case "표가 없다":
		_, err = b.raw().Exec(`DROP TABLE vectors`)
	case "딸린 파일만 남았다":
		if err = os.Remove(path); err == nil {
			err = os.WriteFile(path+"-wal", []byte("옛 기록"), 0o600)
		}
	default:
		b.t.Fatal(how)
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

var spoils = []string{"없음", "빈 파일", "다른 내용", "잘린 파일", "깨진 장", "표가 없다", "딸린 파일만 남았다"}

func TestWork_벡터_파일이_깨져도_검색은_끝나고_새로_채우며_옛_파일이_남지_않는다(t *testing.T) {
	for _, how := range spoils {
		t.Run(how, func(t *testing.T) {
			b := newBox(t)
			b.saveMany(3)
			b.work()
			if b.find("계약") == nil {
				t.Fatal("채운 뒤에도 뜻 점수가 없다")
			}
			b.spoil(how)
			if m := b.find("계약"); m != nil {
				t.Fatalf("깨진 파일에서 점수를 주었다: %+v", m)
			}
			b.work()
			b.wantAllFilled()
			if m := b.find("계약"); m == nil || len(m.Scores) != 3 {
				t.Fatalf("%+v", m)
			}
			for _, name := range b.files() {
				if strings.HasPrefix(name, VectorsName) && name != VectorsName {
					t.Errorf("옛 파일이 남았다: %s", name)
				}
			}
		})
	}
}

func (b *box) files() []string {
	b.t.Helper()
	list, err := os.ReadDir(b.home)
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func TestFill_더_새_벡터_파일은_지우지_않는다(t *testing.T) {
	b := newBox(t)
	m := b.save("계약")
	b.work()
	if _, err := b.raw().Exec(`PRAGMA user_version=2`); err != nil {
		t.Fatal(err)
	}
	if _, err := Fill(context.Background(), b.input(works)); err == nil {
		t.Fatal("더 새 파일에 썼다")
	}
	if b.find("계약") != nil || Forget(b.home, []string{m.ID}) == nil {
		t.Fatal("모르는 파일을 읽거나, 지우지 못한 것을 알리지 않았다")
	}
	if len(b.stored()) != 1 {
		t.Fatal("더 새 파일을 지웠다")
	}
}

func TestWork_확장팩이_없거나_꺼져_있으면_아무_파일도_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	for _, p := range []*config.SearchPack{nil, {Name: b.m.Name, Version: b.m.Version}} {
		b.choose(p)
		before := b.files()
		b.work()
		if got := b.files(); !reflect.DeepEqual(got, before) {
			t.Fatalf("%+v: %v → %v", p, before, got)
		}
	}
}

func TestWork_쓸_수_없는_확장팩은_까닭을_주고_벡터_파일을_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.choose(&config.SearchPack{Name: b.m.Name, Version: "없는 버전", On: true})
	if err := Work(context.Background(), b.home); err == nil {
		t.Fatal("목록에 없는 버전으로 채웠다")
	}
	b.turn(true)
	if err := os.Remove(filepath.Join(b.dir, "pack.json")); err != nil {
		t.Fatal(err)
	}
	if err := Work(context.Background(), b.home); err == nil {
		t.Fatal("설명 파일 없이 채웠다")
	}
	if _, err := os.Stat(b.vectorsPath()); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestWork_기억_DB가_없으면_할_일이_없다(t *testing.T) {
	b := newBox(t)
	b.store.Close()
	for _, n := range []string{"memory.db", "memory.db-wal", "memory.db-shm"} {
		os.Remove(filepath.Join(b.home, n))
	}
	b.work()
	if _, err := os.Stat(b.store.Path()); !os.IsNotExist(err) {
		t.Fatal("기억 DB를 만들었다")
	}
}

func TestWork_끄면_다음_기억에서_멈춘다(t *testing.T) {
	b := newBox(t)
	b.saveMany(20)
	b.behave(fake{Gate: 3})
	go func() {
		if b.wait("gate", 1) { // 셋을 쓰고 넷째 글을 맡긴 때다
			b.turn(false)
			b.open()
		}
	}()
	b.work()
	if made, stored := b.count("made"), len(b.stored()); made != 4 || stored != 3 {
		t.Fatalf("벡터를 %d개 만들어 %d개 썼다", made, stored)
	}
}

// 설정 파일은 한 번에 바뀌지 않아, 쓰는 중에 읽으면 깨져 보인다.
func TestWork_도는_중에_설정을_읽지_못하면_그대로_이어_간다(t *testing.T) {
	b := newBox(t)
	b.saveMany(5)
	w := &worker{home: b.home}
	var broken atomic.Bool
	w.filled = func() {
		if !broken.Load() {
			t.Error("설정이 깨지기 전에 끝났다")
		}
		b.wantAllFilled()
		b.turn(true)
	}
	b.behave(fake{Gate: 1})
	go func() {
		if b.wait("gate", 1) {
			os.WriteFile(b.config(), []byte(`{"searchPa`), 0o600)
			broken.Store(true)
			b.open()
		}
	}()
	if err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.wantAllFilled()
}

// 잠금을 쥔 채 마지막으로 살핀 뒤 푸는 사이에 저장하면, 그 저장이 부른 Work는 잠금을 얻지 못하고 끝난다.
func TestWork_잠금을_풀기_직전에_저장한_기억도_찬다(t *testing.T) {
	b := newBox(t)
	b.saveMany(2)
	w := &worker{home: b.home}
	rounds := 0
	w.filled = func() {
		if rounds++; rounds == 1 {
			b.save("막바지")
			b.work()
			if len(b.stored()) != 2 {
				t.Error("잠금을 쥔 동안 다른 Work가 채웠다")
			}
		}
	}
	if err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rounds != 2 {
		t.Fatalf("%d번 채웠다", rounds)
	}
	b.wantAllFilled()
}

// 실패한 기억이 남아 있어도 다시 살핀 뒤 끝난다.
func TestWork_한_번의_실행에서_같은_기억은_한_번만_시도한다(t *testing.T) {
	b := newBox(t)
	b.save("독")
	b.behave(fake{On: "독", Do: "error"})
	w := &worker{home: b.home}
	rounds := 0
	w.filled = func() {
		if rounds++; rounds == 1 {
			b.save("막바지")
		}
	}
	if err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, n := range b.tries() {
		if n != 1 {
			t.Fatalf("%s를 %d번 시도했다", id, n)
		}
	}
	if rounds != 2 || len(b.tries()) != 1 || len(b.stored()) != 1 {
		t.Fatalf("%d번, 실패 %v, 벡터 %d", rounds, b.tries(), len(b.stored()))
	}
}

// 채우는 동안 설정이 다른 확장팩을 가리키면 그 확장팩으로 바꿔 채운다.
func TestWork_도는_중에_확장팩이_바뀌면_새_확장팩으로_채운다(t *testing.T) {
	b := newBox(t)
	b.saveMany(30)
	b.behave(fake{Gate: 2})
	next := catalog[len(catalog)-1]
	next.Version = "next"
	was := catalog
	t.Cleanup(func() { catalog = was })
	catalog = append(append([]CatalogEntry{}, was...), next)
	_, m := testPack(t, b.home, next.Name, next.Version)
	go func() {
		if b.wait("gate", 1) {
			b.choose(&config.SearchPack{Name: next.Name, Version: next.Version, On: true})
			b.open()
		}
	}()
	b.work()
	old := len(b.stored())
	b.m = m
	b.wantAllFilled()
	if old != 2 {
		t.Fatalf("앞 확장팩의 벡터 %d개", old)
	}
}

func TestWork_프로세스_셋이_함께_채워도_실행기는_하나이고_모두_찬다(t *testing.T) {
	b := newBox(t)
	b.saveMany(30)
	b.behave(fake{DelayMS: 10})
	var wg sync.WaitGroup
	for range 3 {
		cmd := b.other()
		wg.Go(func() {
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v %s", err, out)
			}
		})
	}
	wg.Wait()
	b.wantAllFilled()
	if n := b.count("start"); n != 1 || b.count("made") != 30 {
		t.Fatalf("실행기 %d개가 %d번 만들었다", n, b.count("made"))
	}
}

func TestWork_강제_종료해도_이어서_채우고_실행기와_반쪽_줄이_남지_않는다(t *testing.T) {
	b := newBox(t)
	b.saveMany(40)
	for round := 1; round <= 3; round++ {
		// 종료가 늦어도 다 채우지 못하게 멈추는 곳을 두고, 앞 라운드가 더 만든 것을 이번 것으로 세지 않는다.
		before := b.count("made")
		b.behave(fake{DelayMS: 15, Sick: before + 12})
		cmd := b.other()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		b.wait("made", before+5)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait()
		b.wait("end", round) // 부모가 죽은 뒤에 실행기가 남으면 여기서 시험의 시간 한도에 걸린다
	}
	b.behave(fake{})
	kept := len(b.stored())
	if kept == 0 || kept == 40 {
		t.Fatalf("종료한 뒤 벡터 %d개", kept)
	}
	made := b.count("made")
	b.work()
	b.wantAllFilled()
	if again := b.count("made") - made; again != 40-kept {
		t.Fatalf("남은 %d개를 채우는 데 %d번 만들었다", 40-kept, again)
	}
}

func TestWork_다른_쪽이_잠금을_쥐고_있으면_바로_끝난다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	unlock, ok, err := Lock(b.home, 0)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	b.work()
	if b.count("start") != 0 {
		t.Fatal("잠금 없이 채웠다")
	}
	unlock()
	b.work()
	b.wantAllFilled()
}

// 잠금을 푼 뒤 살필 때 다른 쪽이 파일을 닫거나 만들고 있을 수 있다. 모르는 채로 끝내면 그사이 저장한 기억이 빠진다.
func TestWork_다_찼는지_볼_수_없으면_남았다고_본다(t *testing.T) {
	b := newBox(t)
	b.save("계약")
	b.work()
	p, err := openPack(b.home, b.m.Name, b.m.Version)
	if err != nil {
		t.Fatal(err)
	}
	w := &worker{home: b.home}
	if left, err := w.left(p); err != nil || left {
		t.Fatalf("다 찼는데 남았다고 한다: %v %v", left, err)
	}
	holder := b.raw()
	if _, err := holder.Exec(`PRAGMA locking_mode=EXCLUSIVE; UPDATE models SET told_at=1`); err != nil {
		t.Fatal(err)
	}
	if left, err := w.left(p); err != nil || !left {
		t.Fatalf("남았는지 모르는데 끝낸다: %v %v", left, err)
	}
}

// 저장, 고치기, 영구 삭제가 채우기 여럿과 한꺼번에 돌아도 끝에는 현재 기억과 벡터가 꼭 맞는다.
func TestWork_저장과_삭제가_한꺼번에_돌아도_끝에는_꼭_맞는다(t *testing.T) {
	b := newBox(t)
	b.behave(fake{DelayMS: 2})
	var wg sync.WaitGroup
	works := func() {
		cmd := b.other()
		wg.Go(func() {
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v %s", err, out)
			}
		})
	}
	var ids []string
	late := false // 벡터 파일이 바빠 지우지 못했고, 그것을 치울 채우기는 이미 끝났을 수 있다
	for i := range 40 {
		ids = append(ids, b.save(fmt.Sprintf("계약 %d", i)).ID)
		works()
		switch i % 4 {
		case 1:
			if _, err := b.store.Update(memory.UpdateInput{ID: ids[i/2+1], Body: ptr(fmt.Sprintf("해지 %d", i))}); err == nil {
				works()
			}
		case 3:
			busy, err := b.tryForget(ids[i-1])
			if err != nil {
				t.Fatal(err)
			}
			late = late || busy
		}
	}
	wg.Wait()
	if late {
		b.work()
	}
	b.wantAllFilled()
	db := b.raw()
	var skips int
	if err := db.QueryRow(`SELECT COUNT(*) FROM skips`).Scan(&skips); err != nil || skips != 0 {
		t.Fatalf("실패 %d건 %v", skips, err)
	}
}

// tryForget is forget; when the vector file is busy, the next fill has to remove the vector.
func (b *box) tryForget(id string) (busy bool, err error) {
	testtier.Heavy(b.t, "file SQLite")
	if _, err := b.store.Forget(memory.ForgetInput{IDs: []string{id}}); err != nil {
		return false, err
	}
	if err = Forget(b.home, []string{id}); sqlitedb.IsBusy(err) {
		return true, nil
	}
	return false, err
}

func TestForget_꺼져_있어도_모든_지문에서_지운다(t *testing.T) {
	b := newBox(t)
	keep, gone := b.save("남는 것"), b.save("지울 것")
	b.fill(b.input(works))
	db := b.raw()
	for _, q := range []string{
		`INSERT INTO vectors SELECT '다른 지문', memory_id, text_key, v FROM vectors`,
		`INSERT INTO skips SELECT fingerprint, memory_id, text_key, 1, 'x' FROM vectors`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	b.turn(false)
	if err := Forget(b.home, []string{gone.ID, "m-없는것"}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"vectors", "skips"} {
		if got := idsIn(t, db, table); !reflect.DeepEqual(got, []string{keep.ID, keep.ID}) {
			t.Errorf("%s: %v", table, got)
		}
	}
	// 채우기가 잠금을 쥐고 있어도 기다리지 않는다.
	unlock, _, err := Lock(b.home, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := Forget(b.home, []string{keep.ID}); err != nil || len(idsIn(t, db, "vectors")) != 0 {
		t.Fatal(err)
	}
}

func idsIn(t *testing.T, db *sql.DB, table string) (ids []string) {
	t.Helper()
	rows, err := db.Query(`SELECT memory_id FROM ` + table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestForget_벡터_파일이_없으면_아무것도_만들지_않는다(t *testing.T) {
	b := newBox(t)
	b.choose(nil)
	before := b.files()
	if err := Forget(b.home, []string{"m-1"}); err != nil {
		t.Fatal(err)
	}
	if got := b.files(); !reflect.DeepEqual(got, before) {
		t.Fatalf("%v → %v", before, got)
	}
}

// 만드는 쪽은 잠금을 쥐고, 읽는 쪽과 지우는 쪽은 잠금을 보지 않는다. 표와 판은 한 번에 생기므로 둘을 따로 읽으면 어긋나 보인다.
func TestForget_벡터_파일을_만드는_중에_불러도_깨졌다고_하지_않는다(t *testing.T) {
	testtier.Heavy(t, "file SQLite")
	for round := range 40 {
		home := t.TempDir()
		unlock, ok, err := Lock(home, 0)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		made := make(chan error, 1)
		go func() {
			f, err := makeVectors(home)
			if err == nil {
				f.close()
			}
			made <- err
		}()
		for making := true; making; {
			select {
			case err := <-made:
				if err != nil {
					t.Fatal(err)
				}
				making = false
			default:
			}
			if err := Forget(home, []string{"m-1"}); err != nil && !sqlitedb.IsBusy(err) {
				t.Fatalf("%d번째: %v", round, err)
			}
			time.Sleep(50 * time.Microsecond) // 쉬지 않고 열면 만드는 쪽이 WAL로 바꿀 틈을 얻지 못한다
		}
		unlock()
	}
}

// 꺼진 확장팩은 채우기가 고쳐 주지 않는다. 깨진 파일에 지울 벡터가 남아 있을 수 있으니 여기서 지운다.
func TestForget_깨진_벡터_파일은_지운다(t *testing.T) {
	for _, how := range []string{"다른 내용", "깨진 장", "표가 없다"} {
		t.Run(how, func(t *testing.T) {
			b := newBox(t)
			m := b.save("계약")
			b.fill(b.input(works))
			b.turn(false)
			b.spoil(how)
			if err := Forget(b.home, []string{m.ID}); err != nil {
				t.Fatal(err)
			}
			for _, name := range b.files() {
				if strings.HasPrefix(name, VectorsName) {
					t.Errorf("%s가 남았다", name)
				}
			}
		})
	}
}

// leftovers is a box whose vectors, of two packs, are of a memory that is current, one that was replaced, one that was
// put away, and one that a program without packs removed for good.
func leftovers(t *testing.T) (b *box, kept []string) {
	t.Helper()
	b = newBox(t)
	old, away, gone := b.save("계약 옛값"), b.save("치울 것"), b.save("지울 것")
	b.fill(b.input(works))
	if _, err := b.raw().Exec(`INSERT INTO vectors SELECT '다른 지문', memory_id, text_key, v FROM vectors;
		INSERT INTO skips SELECT '셋째 지문', memory_id, text_key, 1, 'x' FROM vectors WHERE fingerprint='다른 지문'`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Save(memory.SaveInput{Kind: memory.KindFact, Title: "계약 새 값", Scope: memory.ScopeGlobal,
		Source: memory.Source{Kind: memory.SourceSession}, Supersedes: []string{old.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.SetState(away.ID, memory.StateRemoved, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Forget(memory.ForgetInput{IDs: []string{gone.ID}}); err != nil {
		t.Fatal(err)
	}
	kept = []string{old.ID, away.ID}
	slices.Sort(kept)
	return b, kept
}

// others are the memories with a row of a fingerprint that is not that of the pack.
func (b *box) others(table string) []string {
	b.t.Helper()
	rows, err := b.raw().Query(`SELECT memory_id FROM `+table+` WHERE fingerprint<>? ORDER BY memory_id`, b.fingerprint())
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			b.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestWork_영구_삭제한_기억의_벡터를_어떤_상태에서도_지운다(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*box)
		fails  bool
	}{
		"켜져 있다":    {func(*box) {}, false},
		"꺼져 있다":    {func(b *box) { b.turn(false) }, false},
		"설정에 없다":   {func(b *box) { b.choose(nil) }, false},
		"파일이 망가졌다": {func(b *box) { os.Remove(filepath.Join(b.dir, "pack.json")) }, true},
		"모르는 버전이다": {func(b *box) { b.choose(&config.SearchPack{Name: b.m.Name, Version: "없는 버전", On: true}) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			b, kept := leftovers(t)
			c.change(b)
			if err := Work(context.Background(), b.home); (err != nil) != c.fails {
				t.Fatal(err)
			}
			for _, table := range []string{"vectors", "skips"} {
				if got := b.others(table); !slices.Equal(got, kept) {
					t.Errorf("%s: %v, want %v", table, got, kept)
				}
			}
			if name != "켜져 있다" {
				if got := b.stored(); len(got) != 2 {
					t.Errorf("이 확장팩의 벡터 %d개", len(got))
				}
			}
		})
	}
}

// 채우는 쪽이 잠금을 쥔 사이에 시작한 세션은 치우지 못하고 끝난다. 그때 지워져 있던 것은 채우던 쪽이 끝나기 전에 치운다.
func TestWork_채우는_사이에_영구_삭제한_기억의_벡터도_끝나기_전에_지운다(t *testing.T) {
	b := newBox(t)
	gone := b.save("계약 해지")
	b.save("백업 복구")
	w := worker{home: b.home}
	w.filled = func() {
		w.filled = nil
		// 확장팩을 모르는 orbit-mem은 기억만 지우고 벡터를 둔다.
		if _, err := b.store.Forget(memory.ForgetInput{IDs: []string{gone.ID}}); err != nil {
			t.Error(err)
		}
		if err := Work(context.Background(), b.home); err != nil {
			t.Error(err)
		}
		if _, left := b.stored()[gone.ID]; !left {
			t.Error("잠금을 쥔 쪽이 있는데 다른 쪽이 치웠다")
		}
	}
	if err := w.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.stored(); len(got) != 1 {
		t.Errorf("남은 벡터 %d개, want 1", len(got))
	}
}

func TestWork_기억을_확실히_모르면_벡터를_지우지_않는다(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*box) (undo func())
		fails  bool
	}{
		"기억 DB가 없다": {func(b *box) func() {
			b.store.Close()
			for _, n := range []string{"memory.db", "memory.db-wal", "memory.db-shm"} {
				os.Remove(filepath.Join(b.home, n))
			}
			return nil
		}, false},
		"스키마가 다르다": {func(b *box) func() {
			if _, err := b.store.DB().Exec(`UPDATE meta SET value='999' WHERE key='schema.version'`); err != nil {
				b.t.Fatal(err)
			}
			return nil
		}, false}, // 꺼진 확장팩에는 고칠 것이 없다
		"목록을 읽지 못한다": {func(b *box) func() {
			if _, err := b.store.DB().Exec(`UPDATE memories SET created_at='x'`); err != nil {
				b.t.Fatal(err)
			}
			return nil
		}, true},
		"다른 쪽이 벡터를 쓴다": {func(b *box) func() {
			unlock, ok, err := Lock(b.home, 0)
			if err != nil || !ok {
				b.t.Fatal(ok, err)
			}
			return unlock
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := leftovers(t)
			b.turn(false)
			undo := c.change(b)
			if err := Work(context.Background(), b.home); (err != nil) != c.fails {
				t.Errorf("%v", err)
			}
			if undo != nil {
				undo()
			}
			if v, s := b.others("vectors"), b.others("skips"); len(v) != 3 || len(s) != 3 {
				t.Errorf("지웠다: %v %v", v, s)
			}
		})
	}
}

func TestWork_꺼져_있어도_깨진_벡터_파일은_지우고_더_새_파일은_둔다(t *testing.T) {
	for _, how := range []string{"다른 내용", "깨진 장", "표가 없다"} {
		t.Run(how, func(t *testing.T) {
			b := newBox(t)
			b.save("계약")
			b.fill(b.input(works))
			b.turn(false)
			b.spoil(how)
			b.work()
			for _, name := range b.files() {
				if strings.HasPrefix(name, VectorsName) {
					t.Errorf("%s가 남았다", name)
				}
			}
		})
	}
	b, _ := leftovers(t)
	b.turn(false)
	if _, err := b.raw().Exec(`PRAGMA user_version=2`); err != nil {
		t.Fatal(err)
	}
	b.work()
	if got := b.others("vectors"); len(got) != 3 {
		t.Errorf("더 새 파일을 고쳤다: %v", got)
	}
}
