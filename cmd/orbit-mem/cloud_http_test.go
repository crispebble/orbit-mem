package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// exposedAll treats the servers of a test, which are on this computer, as ones reached over a network.
func exposedAll(t *testing.T) {
	t.Helper()
	old := exposedAddress
	exposedAddress = func(address string) bool { return strings.HasPrefix(address, "http://") }
	t.Cleanup(func() { exposedAddress = old })
}

func warned(address string) string { return i18n.T("cli.cloud.http.warning", address) }

func TestExposedAddress_암호화되지_않고_자기_컴퓨터도_아닌_주소(t *testing.T) {
	for address, want := range map[string]bool{
		"http://192.168.0.10:8377": true, "http://mem.example.com": true, "http://203.0.113.10/mem": true,
		"https://mem.example.com": false, "http://127.0.0.1:8377": false, "http://LOCALHOST:8377": false, "http://[::1]:1": false,
	} {
		if got := exposedAddress(address); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}

// AC-13. 주소에 닿기 전에 거절하므로 실제 주소로 본다.
func TestHTTP_사람의_터미널이_아니면_allow_http가_있어야_한다(t *testing.T) {
	const address = "http://192.168.0.10:8377"
	for name, setup := range map[string]func(t *testing.T){
		"터미널이 아님":     func(*testing.T) {},
		"AI가 돌리는 터미널": func(t *testing.T) { terminal(t); t.Setenv("CLAUDECODE", "1") },
	} {
		for _, args := range [][]string{{"connect", address, "--code", "AAAAA-AAAAA"}, {"login", address, "--no-browser"}} {
			t.Run(name+" "+args[0], func(t *testing.T) {
				home(t)
				setup(t)
				noBrowser(t)
				_, errOut, code := run(t, "y\n", args...)
				if code != 1 || !strings.Contains(errOut, warned(address)) || !strings.Contains(errOut, i18n.T("cli.cloud.http.need_flag")) || statusOf(t).Connected {
					t.Errorf("%d %s", code, errOut)
				}
			})
		}
	}
}

func TestHTTP_아니라고_하면_아무것도_보내지_않는다(t *testing.T) {
	for _, answer := range []string{"", "n"} {
		c := newLoginCloud(t)
		home(t)
		exposedAll(t)
		terminal(t)
		noBrowser(t)
		for _, args := range [][]string{{"connect", c.url, "--code", c.code(t)}, {"login", c.url}} {
			s := start(t, args...)
			s.errOut.until(t, regexp.QuoteMeta(i18n.T("cli.cloud.http.ask")))
			s.enter(t, answer)
			if code := s.end(t); code != 1 || !strings.Contains(s.errOut.String(), warned(c.url)) || !strings.Contains(s.errOut.String(), i18n.T("cli.cloud.http.stopped")) {
				t.Errorf("%s %d %s", args[0], code, s.errOut.String())
			}
			if sent := c.requests(); sent != "" || statusOf(t).Connected {
				t.Errorf("%s: 보냈다 %s", args[0], sent)
			}
		}
	}
}

// AC-13: 묻는 것은 연결할 때 한 번이다.
func TestHTTP_연결할_때_한_번_묻고_그_뒤에는_묻지_않는다(t *testing.T) {
	for _, flagged := range []bool{false, true} {
		t.Run(map[bool]string{false: "y", true: "--allow-http"}[flagged], func(t *testing.T) {
			c := newCloud(t)
			home(t)
			exposedAll(t)
			c.save(t, "배포는 금요일에 하지 않는다")
			if flagged {
				_, errOut, code := run(t, "", "connect", c.url, "--code", c.code(t), "--allow-http")
				if code != 0 || !strings.Contains(errOut, warned(c.url)) || strings.Contains(errOut, i18n.T("cli.cloud.http.ask")) {
					t.Fatalf("%d %s", code, errOut)
				}
			} else {
				terminal(t)
				s := start(t, "connect", c.url, "--code", c.code(t))
				s.errOut.until(t, regexp.QuoteMeta(i18n.T("cli.cloud.http.ask")))
				s.enter(t, "y")
				s.out.until(t, regexp.QuoteMeta(i18n.T("cli.cloud.pick.ask")))
				s.enter(t, "3")
				if code := s.end(t); code != 0 {
					t.Fatal(s.errOut.String())
				}
			}
			terminal(t)
			for _, args := range [][]string{{"cloud", "sync"}, {"cloud", "sync", "--auto"}, {"cloud", "status"}} {
				out, errOut, code := run(t, "", args...)
				if code != 0 || strings.Contains(out+errOut, warned(c.url)) || strings.Contains(out+errOut, i18n.T("cli.cloud.http.ask")) {
					t.Errorf("%v: %d %s %s", args, code, out, errOut)
				}
			}
			out, errOut, _ := run(t, `{"cwd":"/tmp","session_id":"s-1","hook_event_name":"UserPromptSubmit","prompt":"배포 금요일에 해도 돼?"}`, "hook", "prompt")
			if !strings.Contains(out, "배포는 금요일에 하지 않는다") || strings.Contains(out+errOut, warned(c.url)) {
				t.Errorf("%s %s", out, errOut)
			}
		})
	}
}
