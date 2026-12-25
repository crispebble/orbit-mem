package main

import (
	"errors"
	"io"
	"strings"
	"testing"
)

// echo stands in for the model.
func echo(text string) ([]byte, error) {
	if text == "" {
		return nil, errors.New("빈 글\n\"따옴표\"")
	}
	return []byte(text), nil
}

func TestReady_규약의_첫_줄을_쓴다(t *testing.T) {
	var out strings.Builder
	if err := ready(&out); err != nil || out.String() != `{"protocol":1,"ready":true}`+"\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
}

func TestServe_줄마다_답하고_입력이_끝나면_끝난다(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"입력이 없다", "", ""},
		{"정상", `{"id":1,"text":"ab"}` + "\n" + `{"id":2,"text":"c"}` + "\n", `{"id":1,"vector":"YWI="}` + "\n" + `{"id":2,"vector":"Yw=="}` + "\n"},
		{"줄바꿈 없이 끝난 줄", `{"id":1,"text":"ab"}`, `{"id":1,"vector":"YWI="}` + "\n"},
		{"CRLF", "{\"id\":1,\"text\":\"ab\"}\r\n", `{"id":1,"vector":"YWI="}` + "\n"},
		{"모르는 칸", `{"id":1,"text":"ab","more":[1]}` + "\n", `{"id":1,"vector":"YWI="}` + "\n"},
		{"모델의 오류", `{"id":7,"text":""}` + "\n", `{"id":7,"error":"빈 글\n\"따옴표\""}` + "\n"},
	} {
		var out strings.Builder
		if err := serve(strings.NewReader(c.in), &out, echo); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if out.String() != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, out.String(), c.want)
		}
	}
}

func TestServe_깨진_줄은_오류로_답하고_다음_줄을_받는다(t *testing.T) {
	for _, c := range []struct{ name, line, id string }{
		{"빈 줄", "", "0"},
		{"JSON이 아니다", "안녕", "0"},
		{"잘린 JSON", `{"id":3,"text":"a`, "0"},
		{"뒤에 더 있다", `{"id":3,"text":"a"} {"id":4}`, "0"},
		{"null", "null", "0"},
		{"배열", "[1]", "0"},
		{"번호가 없다", `{"text":"a"}`, "0"},
		{"번호가 글이다", `{"id":"3","text":"a"}`, "0"},
		{"번호가 넘친다", `{"id":99999999999999999999,"text":"a"}`, "0"},
		{"글이 없다", `{"id":3}`, "3"},
		{"글이 수다", `{"id":3,"text":5}`, "3"},
		{"글이 null", `{"id":3,"text":null}`, "3"},
		{"날것의 NUL", "{\"id\":3,\"text\":\"a\x00\"}", "0"},
		{"깊은 중첩", `{"id":3,"more":` + strings.Repeat("[", 200000), "0"},
		{"너무 긴 줄", `{"id":3,"text":"` + strings.Repeat("a", maxLine) + `"}`, "0"},
	} {
		var out strings.Builder
		if err := serve(strings.NewReader(c.line+"\n"+`{"id":9,"text":"ok"}`+"\n"), &out, echo); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		first, rest, _ := strings.Cut(out.String(), "\n")
		if !strings.HasPrefix(first, `{"id":`+c.id+`,"error":"`) || rest != `{"id":9,"vector":"b2s="}`+"\n" {
			t.Errorf("%s: %.200s", c.name, out.String())
		}
	}
}

func TestServe_수_MB_글과_이상한_글자도_받는다(t *testing.T) {
	long := strings.Repeat("가", 2<<20)
	var got []string
	in := `{"id":1,"text":"` + long + `"}` + "\n" + `{"id":2,"text":"a\u0000b"}` + "\n" + "{\"id\":3,\"text\":\"a\xff\xfeb\"}\n"
	err := serve(strings.NewReader(in), io.Discard, func(s string) ([]byte, error) {
		got = append(got, s)
		return []byte{1}, nil
	})
	if err != nil || len(got) != 3 || got[0] != long || got[1] != "a\x00b" || got[2] != "a\ufffd\ufffdb" {
		t.Errorf("%v, %d개", err, len(got))
	}
}

type brokenPipe struct{ after int }

func (b *brokenPipe) Write(p []byte) (int, error) {
	if b.after--; b.after < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

type brokenInput struct{}

func (brokenInput) Read([]byte) (int, error) { return 0, errors.New("끊겼다") }

func TestServe_답을_쓸_수_없거나_입력이_끊기면_멈춘다(t *testing.T) {
	n := 0
	in := strings.Repeat(`{"id":1,"text":"a"}`+"\n", 5)
	err := serve(strings.NewReader(in), &brokenPipe{after: 1}, func(string) ([]byte, error) { n++; return []byte{1}, nil })
	if !errors.Is(err, io.ErrClosedPipe) || n != 2 {
		t.Errorf("%v, %d번 계산했다", err, n)
	}
	if err := serve(brokenInput{}, io.Discard, echo); err == nil {
		t.Error("입력 오류를 버렸다")
	}
}
