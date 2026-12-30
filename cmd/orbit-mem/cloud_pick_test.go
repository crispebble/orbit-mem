package main

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

func start(t *testing.T, args ...string) *session {
	t.Helper()
	in, typed := io.Pipe()
	s := &session{out: &heard{}, errOut: &heard{}, typed: typed, done: make(chan int, 1)}
	t.Cleanup(func() { typed.Close() })
	a := &app{stdin: in, stdout: s.out, stderr: s.errOut}
	go func() { s.done <- a.main(args) }()
	return s
}

// unconnected is a computer in a repository, with one memory of the repository, one of the product shop and one of the
// person, and no connection yet.
func unconnected(t *testing.T, product bool) (*testCloud, map[string]string) {
	t.Helper()
	c, _ := connectedHome(t)
	runOK(t, "", "disconnect", "--drop")
	if product {
		if err := os.WriteFile(paths().Config(), []byte(`{"products":{"shop":{"match":["`+testRepo+`"]}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tl, _ := ai(t)
	ids := map[string]string{}
	for name, applies := range map[string]string{"repo": "repo", "product": "product:shop", "user": "user"} {
		ids[name] = mustSave(t, tl, fact(name+"의 사실", applies)).Memory.ID
	}
	c.requests()
	terminal(t)
	return c, ids
}

func pickAsked(t *testing.T, s *session, times int) {
	t.Helper()
	s.out.until(t, "(?s)"+strings.Repeat(regexp.QuoteMeta(i18n.T("cli.cloud.pick.ask"))+".*?", times))
}

func left(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range mustList(t, seed(t)) {
		out = append(out, m.ID)
	}
	slices.Sort(out)
	return out
}

func sorted(ids ...string) []string { slices.Sort(ids); return ids }

// AC-34
func TestPick_고른_것을_고르고_옮긴다(t *testing.T) {
	for name, at := range map[string]struct {
		product bool
		answers []string
		moved   []string
		choice  cloud.Choice
	}{
		"1":          {true, []string{"1", "y"}, []string{"repo", "product", "user"}, cloud.Choice{All: true}},
		"2 제품":       {true, []string{"2"}, []string{"product"}, cloud.Choice{Scopes: []string{"product:shop"}}},
		"2 저장소":      {false, []string{"2"}, []string{"repo"}, cloud.Choice{Scopes: []string{"project:" + testRepo}}},
		"3":          {true, []string{"3"}, nil, cloud.Choice{}},
		"Enter":      {true, []string{""}, nil, cloud.Choice{}},
		"1 다음 Enter": {true, []string{"1", ""}, nil, cloud.Choice{}},
		"1 다음 n":     {true, []string{"1", "n"}, nil, cloud.Choice{}},
		"입력이 끝남":     {true, nil, nil, cloud.Choice{}},
		"모르는 답 다음 1": {true, []string{"네", "1", "y"}, []string{"repo", "product", "user"}, cloud.Choice{All: true}},
	} {
		t.Run(name, func(t *testing.T) {
			c, ids := unconnected(t, at.product)
			s := start(t, "connect", c.url, "--code", c.code(t))
			pickAsked(t, s, 1)
			menu := s.out.String()
			two := i18n.T("cli.cloud.pick.repo", testRepo, "1")
			if at.product {
				two = i18n.T("cli.cloud.pick.product", "shop", "1")
			}
			for _, want := range []string{i18n.T("cli.cloud.pick.head"), i18n.T("cli.cloud.pick.all", "3"), two, i18n.T("cli.cloud.pick.later")} {
				if !strings.Contains(menu, want) {
					t.Errorf("%q가 없다: %s", want, menu)
				}
			}
			if at.answers == nil {
				s.typed.Close()
			}
			asked := 1
			for i, answer := range at.answers {
				switch {
				case i == 0:
				case at.answers[i-1] == "1": // 모든 기억은 개수를 보이고 한 번 더 묻는다
					s.out.until(t, regexp.QuoteMeta(i18n.T("cli.cloud.pick.confirm_all", "3")))
				default:
					asked++
					pickAsked(t, s, asked)
				}
				s.enter(t, answer)
			}
			if code := s.end(t); code != 0 {
				t.Fatalf("%d %s %s", code, s.out.String(), s.errOut.String())
			}
			var stay, gone []string
			for name, id := range ids {
				if slices.Contains(at.moved, name) {
					gone = append(gone, id)
				} else {
					stay = append(stay, id)
				}
			}
			if at.moved != nil { // 고른 것은 한 번만 말하고, 곧 옮기면서 「있던 곳에 있다」고 하지 않는다
				out := s.out.String()
				line := choiceLine(at.choice)
				if n := strings.Count(out, line); n != 1 || strings.Contains(out, i18n.T("cli.cloud.choice.from_now")) ||
					!strings.Contains(out, line+"\n"+i18n.T("cli.cloud.push.plan", len(at.moved))) {
					t.Errorf("고른 말 %d번: %s", n, out)
				}
			}
			if got := left(t); !slices.Equal(got, sorted(stay...)) {
				t.Errorf("남은 것 %v, want %v", got, stay)
			}
			var there []string
			for _, m := range c.memories(t) {
				there = append(there, m.ID)
			}
			if !slices.Equal(sorted(there...), sorted(gone...)) {
				t.Errorf("서버 %v, want %v", there, gone)
			}
			if got := statusOf(t).Choice; got.All != at.choice.All || !slices.Equal(got.Scopes, at.choice.Scopes) {
				t.Errorf("고른 것 %+v", got)
			}
			if at.moved == nil && strings.Contains(c.requests(), "/v1/import") {
				t.Error("보냈다")
			}
		})
	}
}

func TestPick_제품도_원격_저장소도_모르면_2번이_없다(t *testing.T) {
	c := newCloud(t)
	home(t)
	t.Setenv("CLAUDE_PROJECT_DIR", t.TempDir())
	terminal(t)
	s := start(t, "connect", c.url, "--code", c.code(t))
	pickAsked(t, s, 1)
	if got := s.out.String(); strings.Contains(got, "2)") || !strings.Contains(got, "3)") {
		t.Errorf("%s", got)
	}
	s.enter(t, "2")
	pickAsked(t, s, 2)
	s.enter(t, "")
	if code := s.end(t); code != 0 || statusOf(t).Choice.All {
		t.Errorf("%d %s", code, s.errOut.String())
	}
}

// AC-35
func TestPick_묻지_않는_때(t *testing.T) {
	ask := i18n.T("cli.cloud.pick.head")
	t.Run("터미널이 아님", func(t *testing.T) {
		c := newCloud(t)
		home(t)
		if out := runOK(t, "1\n", "connect", c.url, "--code", c.code(t)); strings.Contains(out, ask) || statusOf(t).Choice.All {
			t.Errorf("%s", out)
		}
	})
	t.Run("AI가 돌린 명령", func(t *testing.T) {
		c := newCloud(t)
		home(t)
		terminal(t)
		t.Setenv("CLAUDECODE", "1")
		out, errOut, code := run(t, "1\n", "connect", c.url, "--code", c.code(t))
		if code != 0 || strings.Contains(out, ask) || statusOf(t).Choice.All {
			t.Errorf("%d %s %s", code, out, errOut)
		}
	})
	t.Run("이미 고른 컴퓨터", func(t *testing.T) {
		c := newLoginCloud(t)
		home(t)
		mustLogin(t, &browse{access: "write"}, c.url)
		runOK(t, "", "cloud", "add", "--personal")
		terminal(t)
		if out := mustLogin(t, &browse{}); strings.Contains(out, ask) {
			t.Errorf("%s", out)
		}
	})
	t.Run("읽기 전용", func(t *testing.T) {
		c := newLoginCloud(t)
		home(t)
		terminal(t)
		out := mustLogin(t, &browse{access: "read"}, c.url)
		if strings.Contains(out, ask) || !strings.Contains(out, i18n.T("cli.cloud.pick.read_only", c.url)) {
			t.Errorf("%s", out)
		}
	})
}

// 로그인을 기다리는 동안 친 줄은 다음 물음의 답이 아니다.
func TestPick_로그인을_기다리며_친_줄은_답이_아니다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	tl, _ := ai(t)
	id := mustSave(t, tl, fact("개인 사실", "user")).Memory.ID
	terminal(t)
	noBrowser(t)
	waitLimit(t, 20*time.Second)
	s := start(t, "login", c.url, "--no-browser")
	address := s.address(t, c)
	back := (&browse{access: "write"}).agree(t, address)
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			if _, err := io.WriteString(s.typed, "1\n"); err != nil {
				t.Error(err)
			}
		}
		serve.ServeHTTP(w, r)
	})
	s.enter(t, back)
	pickAsked(t, s, 1)
	s.enter(t, "")
	if code := s.end(t); code != 0 {
		t.Fatal(s.errOut.String())
	}
	if got := left(t); !slices.Equal(got, []string{id}) || statusOf(t).Choice.All {
		t.Errorf("친 줄이 답이 됐다: %v", got)
	}
}

func TestGrouped(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1731: "1,731", 1234567: "1,234,567"} {
		if got := grouped(n); got != want {
			t.Errorf("%d: %q", n, got)
		}
	}
}
