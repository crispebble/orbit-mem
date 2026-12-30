package server

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

func many(n int, writes bool) (out []connectionView) {
	for i := range n {
		out = append(out, connectionView{ID: fmt.Sprintf("d-%d", i), Name: fmt.Sprintf("연결 %d", i), Writes: writes, App: i%2 == 1})
	}
	return out
}

func TestDrawConnections_쓰는_것은_안쪽에_읽는_것은_바깥쪽에_둔다(t *testing.T) {
	d := drawConnections(append(many(2, true), many(3, false)...))
	if len(d.Inner) != 2 || len(d.Outer) != 3 {
		t.Fatalf("안쪽 %d, 바깥쪽 %d", len(d.Inner), len(d.Outer))
	}
	for _, x := range []struct {
		nodes  []node
		radius float64
	}{{d.Inner, innerOrbit}, {d.Outer, outerOrbit}} {
		for _, n := range x.nodes {
			if got := math.Hypot(n.X, n.Y); math.Abs(got-x.radius) > 0.2 {
				t.Errorf("%s: 가운데에서 %.1f, 바라는 것 %.0f", n.Label, got, x.radius)
			}
		}
	}
	if empty := drawConnections(nil); len(empty.Inner)+len(empty.Outer) != 0 {
		t.Errorf("없는 연결을 그렸다: %+v", empty)
	}
}

// covers is what a node takes: the ring of its seat (반지름 25) and its label, 글자 하나를 7로 잡은 폭과 13의 높이.
func covers(n node) [][4]float64 {
	half := float64(labelColumns) * 7 / 2
	return [][4]float64{{n.X - 25, n.Y - 25, n.X + 25, n.Y + 25}, {n.X - half, n.Y + n.LabelY - 11, n.X + half, n.Y + n.LabelY + 3}}
}

func meet(a, b [4]float64) bool { return a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3] }

// 자리와 이름이 서로와 가운데의 표식과 궤도의 이름을 덮지 않는다. 넘치는 것은 몇 개인지 한 자리에 적는다.
func TestDrawConnections_많아도_겹치지_않는다(t *testing.T) {
	fixed := map[string][4]float64{"표식": {-62, -62, 62, 62}, "안쪽 궤도의 이름": {-28, -134, 28, -121}, "바깥 궤도의 이름": {-28, -238, 28, -225}}
	for inner := range 12 {
		for outer := range 12 {
			d := drawConnections(append(many(inner, true), many(outer, false)...))
			if len(d.Inner) > innerSeats || len(d.Outer) > outerSeats || drawn(d.Inner) != inner || drawn(d.Outer) != outer {
				t.Fatalf("안쪽 %d, 바깥쪽 %d: %+v", inner, outer, d)
			}
			all := append(slices.Clone(d.Inner), d.Outer...)
			for i, a := range all {
				for _, r := range covers(a) {
					for what, f := range fixed {
						if meet(r, f) {
							t.Errorf("안쪽 %d, 바깥쪽 %d: %q가 %s을 덮는다", inner, outer, a.Label, what)
						}
					}
					for _, b := range all[i+1:] {
						if o := covers(b); meet(r, o[0]) || meet(r, o[1]) {
							t.Errorf("안쪽 %d, 바깥쪽 %d: %q와 %q가 겹친다", inner, outer, a.Label, b.Label)
						}
					}
				}
			}
		}
	}
}

// drawn is how many connections nodes stand for.
func drawn(nodes []node) (n int) {
	for _, x := range nodes {
		n += max(x.More, 1)
	}
	return n
}

func TestNodeOf_이름을_자리에_맞게_줄인다(t *testing.T) {
	for name, want := range map[string]struct{ label, initial string }{
		"Claude":                            {"Claude", "C"},
		"회사 데스크톱":                           {"회사 데스크톱", "회"},
		"build-server-ubuntu-24.04-seoul-2": {"build-server-…", "B"},
		"가나다라마바사아자차":                        {"가나다라마바…", "가"},
		"🚀 rocket":                          {"🚀 rocket", "R"},
		"…":                                 {"…", ""},
	} {
		n := nodeOf(connectionView{Name: name, App: true})
		if n.Label != want.label || n.Initial != want.initial {
			t.Errorf("%q: %q %q, 바라는 것 %q %q", name, n.Label, n.Initial, want.label, want.initial)
		}
	}
}

func TestAgo_가까운_때는_얼마나_지났는지로_말한다(t *testing.T) {
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	ko, en := &view{Lang: i18n.KO}, &view{Lang: i18n.EN}
	for past, want := range map[time.Duration][2]string{
		-time.Hour:                      {"방금 전", "just now"}, // 시계가 어긋난 서버
		0:                               {"방금 전", "just now"},
		59 * time.Second:                {"방금 전", "just now"},
		time.Minute:                     {"1분 전", "1m ago"},
		59*time.Minute + 59*time.Second: {"59분 전", "59m ago"},
		time.Hour:                       {"1시간 전", "1h ago"},
		24*time.Hour - time.Second:      {"23시간 전", "23h ago"},
		24 * time.Hour:                  {"1일 전", "1d ago"},
		7*24*time.Hour - time.Second:    {"6일 전", "6d ago"},
		7 * 24 * time.Hour:              {"2026년 12월 23일", "Dec 23, 2026"},
		(365 + 200) * 24 * time.Hour:    {"2025년 6월 13일", "Jun 13, 2025"},
	} {
		at := now.Add(-past)
		if got := [2]string{ko.ago(at, now), en.ago(at, now)}; got != want {
			t.Errorf("%v: %q, 바라는 것 %q", past, got, want)
		}
	}
}

// 고르는 화면의 그림은 고른 권한을 따라 바뀐다. 앱이면 핵심 기억을 고치지 못한다고 알리고, 컴퓨터에는 말하지 않는다.
func TestConsentPage_그림과_권한의_설명은_무엇이_연결되는지를_따른다(t *testing.T) {
	app, computer := consentFor("https://claude.ai/api/mcp/auth_callback"), consentFor("http://127.0.0.1:53123/callback")
	computer.Computer, computer.Name = true, "작업용 노트북"
	const limit = "핵심 기억은 수정할 수 없습니다"
	body := renderConsent(t, false, app, "ko", nil).Body.String()
	has(t, body, "link-choose", ">C</text>", limit, "Claude에서 내 기억 접근을 요청합니다")
	body = renderConsent(t, false, computer, "ko", nil).Body.String()
	has(t, body, "link-choose", "작업용 노트북</text>", "이 컴퓨터에서 내 기억 접근을 요청합니다")
	if strings.Contains(body, limit) {
		t.Error("컴퓨터에 앱의 제한을 알렸다")
	}
	has(t, renderConsent(t, true, app, "ko", nil).Body.String(), "link-none")
}

// CSP가 막는 것은 화면에 두지 않는다: 인라인 style과 스크립트, 밖의 것.
func TestPages_인라인_style과_스크립트가_없다(t *testing.T) {
	bodies := map[string]string{
		"로그인": renderConsent(t, true, consentFor("https://claude.ai/cb"), "ko", nil).Body.String(),
		"고르기": renderConsent(t, false, consentFor("https://claude.ai/cb"), "ko", ErrBadName).Body.String(),
	}
	for name, body := range bodies {
		for _, bad := range []string{" style=", "<style", "<script", " onclick", "<img", "http-equiv"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: %q가 있다", name, bad)
			}
		}
	}
}
