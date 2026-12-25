package pack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/testtier"
)

const secret = "비밀 계약"

// startFake starts the encoder of a new pack that behaves as f says.
func startFake(t *testing.T, f fake) (*box, Encoder, error) {
	t.Helper()
	testtier.Heavy(t, "process")
	b := &box{t: t, home: t.TempDir()}
	b.dir, b.m = testPack(t, b.home, "p", "1")
	b.behave(f)
	e, err := StartEncoder(context.Background(), b.dir)
	if e != nil {
		t.Cleanup(func() { e.Close() })
	}
	return b, e, err
}

func TestRunner_글을_벡터로_바꾸고_닫으면_실행기가_끝난다(t *testing.T) {
	limit(t, endless)
	b, e, err := startFake(t, fake{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ text, want string }{
		{"계약 해지", "\x06\x00\xff\x07\x00\xff"},
		{"모르는 말", ""}, // 아는 단어가 없는 글은 빈 벡터이고 오류가 아니다
		{"백업\n\"복구\"", "\x08\x00\xff\x09\x00\xff"},
	} {
		v, err := e.Encode(context.Background(), c.text)
		if err != nil || v == nil || string(v) != c.want {
			t.Errorf("%q = %x %v, want %x", c.text, v, err, c.want)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if b.count("end") != 1 {
		t.Fatal("입력이 닫힌 것을 보고 끝나지 않았다")
	}
	if _, err := e.Encode(context.Background(), "계약"); err == nil {
		t.Fatal("닫은 뒤에 벡터를 주었다")
	}
}

func TestRunner_준비되지_않으면_실행기를_끝내고_까닭을_준다(t *testing.T) {
	testtier.Heavy(t, "process")
	for _, c := range []struct{ start, want string }{
		{"silent", "not ready"},
		{"exit", "body.onnx: no such file"},
		{"early", "before it was ready"},
		{"protocol", "protocol"},
		{"flood", "too long"},
	} {
		t.Run(c.start, func(t *testing.T) {
			l := endless
			if c.start == "silent" {
				l.ready = hangLimit
			}
			limit(t, l)
			_, e, err := startFake(t, fake{Start: c.start})
			if err == nil || e != nil || !strings.Contains(faultText(err), c.want) {
				t.Fatalf("%v %v, want %q", e, err, c.want)
			}
			// "not ready in time"은 한도까지 기다렸다는 뜻이다: silent만 그래야 한다.
			if late := strings.Contains(err.Error(), "in time"); late != (c.start == "silent") {
				t.Fatalf("한도까지 기다렸다 %v: %v", late, err)
			}
		})
	}
}

func TestRunner_실행기_파일이_없으면_오류다(t *testing.T) {
	testtier.Heavy(t, "process")
	if e, err := StartEncoder(context.Background(), t.TempDir()); err == nil || e != nil {
		t.Fatal(e, err)
	}
}

// 규약에 없는 답은 멈추거나 메모리를 다 쓰지 않고 오류로 끝난다. 실행기가 한 말에는 기억의 글이 들 수 있어 오류 글에 넣지 않는다.
func TestRunner_규약에_없는_답은_오류이고_기억의_글을_옮기지_않는다(t *testing.T) {
	testtier.Heavy(t, "process")
	for _, do := range []string{"hang", "crash", "error", "other-id", "garbage", "both", "neither", "bad-base64", "long", "not-triple", "flood"} {
		t.Run(do, func(t *testing.T) {
			limit(t, endless)
			_, e, err := startFake(t, fake{On: "비밀", Do: do})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Encode(context.Background(), "계약"); err != nil {
				t.Fatal(err)
			}
			if do == "hang" {
				e.(*runner).limits.text = hangLimit
			}
			v, err := e.Encode(context.Background(), secret)
			if err == nil || v != nil {
				t.Fatalf("%x %v", v, err)
			}
			if strings.Contains(err.Error(), "비밀") {
				t.Fatalf("오류에 기억의 글이 있다: %v", err)
			}
			if late := strings.Contains(err.Error(), "took too long"); late != (do == "hang") {
				t.Fatalf("한도까지 기다렸다 %v: %v", late, err)
			}
			// 오류 답만 규약에 있는 답이다: 그 뒤에는 실행기를 계속 쓸 수 있고, 나머지 뒤에는 쓰지 않는다.
			answered := do == "error"
			if _, again := e.Encode(context.Background(), "계약"); refused(err) != answered || (again == nil) != answered {
				t.Fatalf("오류 답 %v, 그 뒤의 글 %v", refused(err), again)
			}
		})
	}
}

func TestRunner_취소하면_바로_끝난다(t *testing.T) {
	limit(t, endless)
	b, e, err := startFake(t, fake{On: "*", Do: "hang"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { b.wait("hang", 1); cancel() }()
	if _, err := e.Encode(ctx, "계약"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// 파이프보다 큰 글도 주고받는다. 실행기가 읽지 않으면 쓰는 쪽이 막히는데, 그때도 시간 한도에 끝난다.
func TestRunner_큰_글을_읽지_않는_실행기도_시간_한도에_끝난다(t *testing.T) {
	testtier.Heavy(t, "process")
	limit(t, endless)
	big := strings.Repeat("계약 ", 1<<18)
	_, e, err := startFake(t, fake{})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := e.Encode(context.Background(), big); err != nil || string(v) != "\x06\x00\xff" {
		t.Fatalf("%x %v", v, err)
	}
	if _, err := os.Stat("/bin/sleep"); err != nil {
		t.Skip("no /bin/sleep")
	}
	limit(t, limits{ready: endless.ready, text: hangLimit, exit: endless.exit})
	dir := t.TempDir()
	script := "#!/bin/sh\necho '{\"protocol\":1,\"ready\":true}'\nexec /bin/sleep 3600\n"
	if err := os.WriteFile(filepath.Join(dir, "orbit-mem-encoder"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	deaf, err := StartEncoder(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer deaf.Close()
	if _, err := deaf.Encode(context.Background(), big); err == nil || !strings.Contains(err.Error(), "took too long") {
		t.Fatal(err)
	}
}

// 표준 오류로 끝없이 쓰는 실행기의 말은 앞부분만 남긴다. exec은 쓰는 쪽이 ReadFrom을 가지면 Write를 부르지 않는다.
func TestFirstBytes_io_Copy로_받아도_앞부분만_남긴다(t *testing.T) {
	f := &firstBytes{left: 5}
	n, err := io.Copy(f, struct{ io.Reader }{strings.NewReader("abcdefgh")})
	if n != 8 || err != nil || f.String() != "abcde" {
		t.Fatalf("%d %v %q", n, err, f.String())
	}
}
