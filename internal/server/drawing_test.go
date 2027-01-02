package server

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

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

// covers is what a node takes: its seat and the box of its label.
func covers(n node) [][4]float64 {
	return [][4]float64{{n.X - seatRadius, n.Y - seatRadius, n.X + seatRadius, n.Y + seatRadius},
		{n.X - labelWidth/2, n.Y + n.LabelY, n.X + labelWidth/2, n.Y + n.LabelY + labelHeight}}
}

func meet(a, b [4]float64) bool { return a[0] < b[2] && b[0] < a[2] && a[1] < b[3] && b[1] < a[3] }

// 자리와 이름이 서로와 가운데의 표식과 궤도의 이름을 덮지 않는다. 넘치는 것은 몇 개인지 한 자리에 적는다.
func TestDrawConnections_많아도_겹치지_않는다(t *testing.T) {
	// 궤도의 이름은 긴 영어로 잰 것이다: Read and write는 84, Read-only는 52
	fixed := map[string][4]float64{"표식": {-62, -62, 62, 62}, "안쪽 궤도의 이름": {-46, -118, 46, -100}, "바깥 궤도의 이름": {-32, -222, 32, -204}}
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

// 이름 뒤에서는 궤도가 끊긴다: 궤도는 가림을 쓰고, 가림에는 그린 이름이 모두 이름의 자리에 있다.
func TestDrawing_궤도는_이름의_자리에서_끊긴다(t *testing.T) {
	p := newPages(t, publicURL)
	u, c := p.signedIn("하영")
	connect(t, p.accounts, u.ID, "작업용 노트북")
	body := p.get("/connections", c).Body.String()
	_, mask, _ := strings.Cut(body, `<mask id="under-names"`)
	mask, _, _ = strings.Cut(mask, `</mask>`)
	has(t, mask, ">작업용 노트북</text>")
	if n := strings.Count(body, `mask="url(#under-names)"`); n != 2 {
		t.Errorf("가림을 쓰는 궤도 %d개, 바라는 것 2개", n)
	}
}

// drawn is how many connections nodes stand for.
func drawn(nodes []node) (n int) {
	for _, x := range nodes {
		n += max(x.More, 1)
	}
	return n
}

func TestNodeOf_머리글자는_이름의_첫_글자다(t *testing.T) {
	for name, want := range map[string]string{"Claude": "C", "build-server": "B", "회사 데스크톱": "회", norm.NFD.String("회사 데스크톱"): "회", "🚀 rocket": "R", "7번": "7", "…": "", "": ""} {
		if n := nodeOf(connectionView{Name: name, App: true}); n.Initial != want || n.Label != name || n.Computer {
			t.Errorf("%q: %+v, 바라는 머리글자 %q", name, n, want)
		}
	}
}

// 이름의 칸은 템플릿에도 적혀 있다: 자리를 정할 때 쓴 것과 같아야 한다.
func TestDrawing_이름의_칸은_자리를_정할_때와_같다(t *testing.T) {
	b, err := pageFiles.ReadFile("web/drawing.html")
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(b), fmt.Sprintf(`<foreignObject x="%v" y="{{.LabelY}}" width="%v" height="%v">`, -labelWidth/2, labelWidth, labelHeight), fmt.Sprintf(`<circle class="seat" r="%v"/>`, seatRadius))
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
	has(t, body, "link-choose", "작업용 노트북</p>", "이 컴퓨터에서 내 기억 접근을 요청합니다")
	if strings.Contains(body, limit) {
		t.Error("컴퓨터에 앱의 제한을 알렸다")
	}
	has(t, renderConsent(t, true, app, "ko", nil).Body.String(), "link-none")
}

// noInline fails on what the CSP of the pages blocks: an inline style, a script that is not a file of this server, what is
// from elsewhere.
func noInline(t *testing.T, name, body string) {
	t.Helper()
	body = scriptFile.ReplaceAllString(body, "")
	for _, bad := range []string{" style=", "<style", "<script", " onclick", "<img", "http-equiv"} {
		if strings.Contains(body, bad) {
			t.Errorf("%s: %q가 있다", name, bad)
		}
	}
}

// scriptFile is the one form of a script tag a page may have: src of this server and nothing inside. 어느 화면에 있어도 되는지는
// TestMemories_보안_설정은…이 본다.
var scriptFile = regexp.MustCompile(`<script src="/[a-z]+\.js" defer></script>`)

// CSP가 막는 것은 화면에 두지 않는다: 인라인 style과 스크립트, 밖의 것.
func TestPages_인라인_style과_스크립트가_없다(t *testing.T) {
	bodies := map[string]string{
		"로그인": renderConsent(t, true, consentFor("https://claude.ai/cb"), "ko", nil).Body.String(),
		"고르기": renderConsent(t, false, consentFor("https://claude.ai/cb"), "ko", ErrBadName).Body.String(),
	}
	for name, body := range bodies {
		noInline(t, name, body)
		if strings.Contains(body, "<script") {
			t.Errorf("%s: 기억 화면이 아닌데 스크립트가 있다", name)
		}
	}
}
