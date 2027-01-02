package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/server"
	"github.com/crispebble/orbit-mem/internal/testtier"
)

// offline is a connected home with one write that could not be sent: the server is gone.
func offline(t *testing.T, title string) (*testCloud, string) {
	t.Helper()
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.http.Close()
	return c, mustWait(t, tl, cloudWork(title)).Memory.ID
}

// refused turns every waiting line of the list down.
func refused(t *testing.T, why string) {
	t.Helper()
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, q := range listLines(t) {
		if _, err := w.Refuse(q.Seq, why); err != nil {
			t.Fatal(err)
		}
	}
}

func stillThere(t *testing.T, lines int) {
	t.Helper()
	if !statusOf(t).Connected || len(listLines(t)) != lines {
		t.Errorf("바뀌었다: 연결 %v, 줄 %d", statusOf(t).Connected, len(listLines(t)))
	}
}

func TestDisconnect_보내지_못한_것이_있으면_수와_두_길을_말하고_멈춘다(t *testing.T) {
	offline(t, "못 보낸 사실")
	terminal(t) // 남길지 묻기 전에 멈춘다
	out, errOut, code := run(t, "y\n", "disconnect")
	if code != 1 || !strings.Contains(errOut, "1 saves not sent") || !strings.Contains(errOut, "disconnect --keep") || !strings.Contains(errOut, "--drop --unsent") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	stillThere(t, 1)
}

func TestDisconnect_drop만으로는_보내지_못한_것을_버리지_않는다(t *testing.T) {
	offline(t, "못 보낸 사실")
	_, errOut, code := run(t, "", "disconnect", "--drop")
	if code != 1 || !strings.Contains(errOut, "--drop --unsent") {
		t.Errorf("%d %q", code, errOut)
	}
	stillThere(t, 1)
}

func TestDisconnect_unsent는_drop과_함께만_쓴다(t *testing.T) {
	offline(t, "못 보낸 사실")
	if _, _, code := run(t, "", "disconnect", "--unsent"); code != 2 {
		t.Errorf("%d", code)
	}
	stillThere(t, 1)
}

func TestDisconnect_drop_unsent는_버리고_끊는다(t *testing.T) {
	offline(t, "버릴 사실")
	runOK(t, "", "disconnect", "--drop", "--unsent")
	if statusOf(t).Connected || has(t, paths().DB(), "버릴 사실") {
		t.Error("끊기지 않았거나 이 기기에 남았다")
	}
}

func TestDisconnect_keep은_보내지_못한_것도_이_기기에_남긴다(t *testing.T) {
	offline(t, "남길 사실")
	out := runOK(t, "", "disconnect", "--keep")
	if statusOf(t).Connected || !has(t, paths().DB(), "남길 사실") {
		t.Errorf("%s", out)
	}
}

func TestDisconnect_keep은_들이지_못하는_글을_보여_준다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	m := c.save(t, "있던 규칙")
	runOK(t, "", "cloud", "sync")
	c.http.Close()
	runOK(t, "", "edit", m.ID, "--body", "거절될 고친 글")
	refused(t, "안 받는다")
	out := runOK(t, "", "disconnect", "--keep")
	if kept := unsentFile(t, out); !strings.Contains(kept, "거절될 고친 글") || !strings.Contains(kept, "안 받는다") || strings.Contains(out, "거절될 고친 글") {
		t.Errorf("글이 파일에 없거나 화면에 쏟았다:\n%s\n%s", out, kept)
	}
}

func TestDisconnect_이어지면_먼저_보내고_끊는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	mustWait(t, tl, cloudWork("보내고 끊을 사실"))
	runOK(t, "", "disconnect")
	if statusOf(t).Connected || len(c.memories(t)) != 1 {
		t.Error("보내지 않고 끊었다")
	}
}

func TestCloudLogin_다른_계정과_다른_서버에는_보내지_못한_것이_가지_않는다(t *testing.T) {
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{}, c.url)
	runOK(t, "", "cloud", "add", "--all")
	runOK(t, "", "cloud", "sync")
	c.lose = 1
	tl, _ := ai(t)
	mustWait(t, tl, fact("앞 계정의 비밀스런 사실", "user"))
	c.person(t, "지우")
	c.requests()

	_, errOut, code := loginBy(t, &browse{user: "지우"})

	if code != 1 || !strings.Contains(errOut, "not sent") || !strings.Contains(errOut, "disconnect --keep") {
		t.Errorf("%d %q", code, errOut)
	}
	other := newLoginCloud(t)
	_, errOut, code = loginBy(t, &browse{}, other.url)
	if code != 1 || !strings.Contains(errOut, "not sent") {
		t.Errorf("다른 서버: %d %q", code, errOut)
	}
	_, errOut, code = run(t, "", "connect", other.url, "--code", "AAAAA-AAAAA")
	if code != 1 || !strings.Contains(errOut, "not sent") {
		t.Errorf("새 연결: %d %q", code, errOut)
	}
	if got := c.requests() + other.requests(); strings.Contains(got, "앞 계정의 비밀스런 사실") {
		t.Errorf("기억이 나갔다:\n%s", got)
	}
	stillThere(t, 1)
}

func TestCloudWaiting_목록과_전문을_보이고_없는_번호는_오류다(t *testing.T) {
	offline(t, "기다리는 사실")
	number := strconv.FormatInt(listLines(t)[0].Seq, 10)
	if out := runOK(t, "", "cloud", "waiting"); !strings.Contains(out, "기다리는 사실") || !strings.Contains(out, number+"  ") {
		t.Errorf("%s", out)
	}
	refused(t, "자리가 없습니다")
	out := runOK(t, "", "cloud", "waiting", number)
	if !strings.Contains(out, "기다리는 사실") || !strings.Contains(out, "자리가 없습니다") {
		t.Errorf("%s", out)
	}
	if _, errOut, code := run(t, "", "cloud", "waiting", "999"); code != 1 || !strings.Contains(errOut, "999") {
		t.Errorf("%d %q", code, errOut)
	}
}

// 배우는 정리의 보고는 한 줄에 여러 항목이다. 보내지 못했으면 도구가 부른 뒤에 뒤에서 보내는 쪽을 깨우고, 목록은 항목까지 보인다.
func TestCloudWaiting_정리의_보고는_제목과_건수와_항목의_글을_보인다(t *testing.T) {
	c, _ := connectedHome(t)
	m := c.save(t, "있던 규칙")
	runOK(t, "", "cloud", "sync")
	c.http.Close()
	woke := 0
	space, ok := cloudSending(func() { woke++ })()
	if !ok {
		t.Fatal("이어지지 않았다")
	}
	sent, err := space.Learn(memory.LearnSending{Run: "lr-0123456789ab", Items: []memory.LearnSendItem{
		{Item: memory.LearnItem{Kind: memory.LearnPin, MemoryID: m.ID}},
		{Item: memory.LearnItem{Kind: memory.LearnAdd, Title: "배운 사실", Body: "배운 사실의 본문"}, Memory: "m-0123456789ab"},
	}})
	if err != nil || sent.State != memory.LearnUnsent || woke != 1 {
		t.Fatalf("%+v %v, 깨운 수 %d", sent, err, woke)
	}
	number := strconv.FormatInt(listLines(t)[0].Seq, 10)
	if out := runOK(t, "", "cloud", "waiting"); !strings.Contains(out, "cleanup 「있던 규칙」 and 1 more") {
		t.Errorf("%s", out)
	}
	if out := runOK(t, "", "cloud", "waiting", number); !strings.Contains(out, "- pin 「있던 규칙」\n- save 「배운 사실」\n배운 사실의 본문\n") {
		t.Errorf("%s", out)
	}
	out := runOK(t, "", "disconnect", "--keep")
	if kept := unsentFile(t, out); !strings.Contains(kept, "배운 사실의 본문") || has(t, paths().DB(), "배운 사실") {
		t.Errorf("글이 파일에 없거나 기억으로 들였다:\n%s\n%s", out, kept)
	}
}

func TestCloudWaiting_비었으면_비었다고_말한다(t *testing.T) {
	connectedHome(t)
	if out := runOK(t, "", "cloud", "waiting"); !strings.Contains(out, "Nothing is waiting") {
		t.Errorf("%s", out)
	}
}

func TestCloudWaiting_retry는_거절된_것을_다시_보내고_번호와_제목을_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	mustWait(t, tl, cloudWork("다시 보낼 사실"))
	refused(t, "안 받는다")
	number := strconv.FormatInt(listLines(t)[0].Seq, 10)

	out := runOK(t, "", "cloud", "waiting", "retry")

	if !strings.Contains(out, number) || !strings.Contains(out, "다시 보낼 사실") || len(listLines(t)) != 0 || len(c.memories(t)) != 1 {
		t.Errorf("%s / 줄 %d", out, len(listLines(t)))
	}
}

func TestCloudStatus_끊김과_수를_말한다(t *testing.T) {
	offline(t, "기다리는 사실")
	refused(t, "안 받는다")
	st := statusOf(t)
	if !st.Away || st.LastReached == 0 || st.Refused != 1 || st.Waiting != 0 {
		t.Errorf("%+v", st)
	}
}

func TestCloudStatus_쓰기의_길이_없으면_서버를_올렸는지_보라고_한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	c.noWrites(t)
	tl, _ := ai(t)
	mustWait(t, tl, cloudWork("갈 길이 없는 사실"))
	runOK(t, "", "cloud", "sync")
	if !statusOf(t).NoWrites {
		t.Errorf("%+v", statusOf(t))
	}
}

// 받기는 되는데 쓰기의 길이 없으면 닿지 않는다는 말은 사실이 아니다.
func TestCloudStatus_쓰기의_길이_없을_때는_닿지_않는다고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	c.noWrites(t)
	tl, _ := ai(t)
	mustWait(t, tl, cloudWork("갈 길이 없는 사실"))
	out := runOK(t, "", "cloud", "status")
	if st := statusOf(t); !st.Away || !st.NoWrites {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(out, "does not take saves") || strings.Contains(out, "cannot be reached") {
		t.Errorf("%s", out)
	}
}

// 서버가 답은 하면서 한 줄에서 실패하면, 닿지 않는다고 하지 않고 그 까닭을 말한다.
func TestCloud_서버가_한_저장에서_실패하면_그렇다고_말하고_다른_저장은_간다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path == cloudapi.PathWrite && strings.Contains(string(b), "나쁜 사실") {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"code":"internal"}`)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		serve.ServeHTTP(w, r)
	})
	tl, _ := ai(t)
	mustWait(t, tl, cloudWork("나쁜 사실"))
	if out := mustSave(t, tl, cloudWork("좋은 사실")); out.Space != mcpserver.SpaceCloud || out.Unsent != "" {
		t.Errorf("다른 저장이 서버로 가지 않았다: %+v", out)
	}
	_, push, _ := run(t, "", "cloud", "push", "--yes")
	for name, out := range map[string]string{"status": runOK(t, "", "cloud", "status"), "sync": runOK(t, "", "cloud", "sync"), "push": push} {
		if strings.Count(out, "The server had an error") != 1 || strings.Contains(out, "could not be reached") || strings.Contains(out, "cannot be reached") {
			t.Errorf("%s: %s", name, out)
		}
	}
	if st := statusOf(t); st.Away || st.Waiting != 1 {
		t.Errorf("%+v", st)
	}
}

// 훅이 띄운 보내기가 겹쳐도 방금 실패한 줄을 또 보내지 않는다. 사람이 시킨 것은 바로 보낸다.
func TestCloudSync_훅이_띄우면_방금_실패한_저장을_다시_보내지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	asked := 0
	c.writesGet(t, func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(500)
		_, _ = io.WriteString(w, `{"code":"internal"}`)
	})
	tl, _ := ai(t)
	mustWait(t, tl, cloudWork("나쁜 사실"))
	for _, x := range []struct {
		args []string
		want int
	}{{[]string{"--auto"}, 1}, {[]string{"--auto"}, 1}, {nil, 2}} {
		if runOK(t, "", append([]string{"cloud", "sync"}, x.args...)...); asked != x.want {
			t.Errorf("sync %v 뒤 %d번 나갔다. 바란 것 %d번", x.args, asked, x.want)
		}
	}
}

func TestCloudStatus_사본의_수에_보내지_못한_것을_섞지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	c.save(t, "서버의 사실")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.http.Close()
	mustWait(t, tl, cloudWork("보내지 못한 사실"))
	if st := statusOf(t); st.Memories != 1 || st.Waiting != 1 {
		t.Errorf("%+v", st)
	}
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "1 current memories in the copy") {
		t.Errorf("%s", out)
	}
}

// 받기는 됐는데 저장이 남았으면, 남은 까닭을 한 줄로 말한다.
func TestCloudSync_보내지_못한_것이_남으면_까닭을_말한다(t *testing.T) {
	answers := func(status int, body string) func(*testing.T, *testCloud) { // 0이면 답하지 않고 끊는다
		return func(t *testing.T, c *testCloud) {
			c.writesGet(t, func(w http.ResponseWriter, _ *http.Request) {
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
		}
	}
	for name, x := range map[string]struct {
		cause      func(t *testing.T, c *testCloud)
		want, none string
	}{
		"읽기 전용":     {func(t *testing.T, c *testCloud) { c.setAccess(t, server.AccessRead) }, "Access: read only", "Why it was not sent"},
		"쓰기의 길이 없다": {func(t *testing.T, c *testCloud) { c.noWrites(t) }, "does not take saves", "cannot be reached"},
		"서버 안의 오류":  {answers(500, `{"code":"internal"}`), "Why it was not sent yet: The server had an error", "cannot be reached"},
		"용량이 없다":    {answers(200, `{"retry":true,"why":"no room left","error":{"code":"tool","error":"no room left"}}`), "Why it was not sent yet: no room left", "cannot be reached"},
		"답 앞에서 끊겼다": {answers(0, ""), "the connection ended before an answer came", "EOF"},
		"남은 것이 없다":  {func(*testing.T, *testCloud) {}, "Sent 1", "Why it was not sent"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			runOK(t, "", "cloud", "sync")
			tl, _ := ai(t)
			c.lose = 1
			mustWait(t, tl, cloudWork("보낼 사실"))
			x.cause(t, c)
			if out := runOK(t, "", "cloud", "sync"); strings.Count(out, x.want) != 1 || strings.Contains(out, x.none) {
				t.Errorf("%s", out)
			}
		})
	}
}

func TestCloudWaiting_기다리는_줄에는_받지_않은_까닭이라고_하지_않는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	mustWait(t, tl, cloudWork("답을 잃은 사실"))
	raw := listLines(t)[0].Why
	number := strconv.FormatInt(listLines(t)[0].Seq, 10)
	out := runOK(t, "", "cloud", "waiting", number)
	if !strings.Contains(out, "Why it was not sent yet: ") || !strings.Contains(out, "the connection ended before an answer came") ||
		strings.Contains(out, "not taken: ") || strings.Contains(out, "EOF") || strings.Contains(raw, "EOF") {
		t.Errorf("%q\n%s", raw, out)
	}
	var one cloud.Unsent
	if err := json.Unmarshal([]byte(runOK(t, "", "cloud", "waiting", number, "--json")), &one); err != nil || one.Why != raw {
		t.Errorf("JSON의 까닭 %q, 줄의 까닭 %q %v", one.Why, raw, err)
	}
	refused(t, "자리가 없습니다")
	if out := runOK(t, "", "cloud", "waiting", number); !strings.Contains(out, "Why it was not taken: 자리가 없습니다") || strings.Contains(out, "not sent yet") {
		t.Errorf("%s", out)
	}
}

func TestCloud_서버가_꺼졌으면_명령마다_쉬운_말로_까닭을_말한다(t *testing.T) {
	offline(t, "꺼진 사이의 사실")
	_, sync, _ := run(t, "", "cloud", "sync")
	_, push, _ := run(t, "", "cloud", "push", "--yes")
	_, devices, _ := run(t, "", "cloud", "devices")
	for name, out := range map[string]string{"sync": sync, "push": push, "devices": devices} {
		if !strings.Contains(out, "takes no connection") || strings.Contains(out, "dial tcp") || strings.Contains(out, "connection refused") {
			t.Errorf("%s: %s", name, out)
		}
	}
}

func TestPlainWhy_날것의_까닭만_쉬운_말로_바꾼다(t *testing.T) {
	const cut, slow = "the connection ended before an answer came", "no answer came in time"
	for why, want := range map[string]string{
		"EOF":                             cut,
		"Could not reach the server: EOF": "Could not reach the server: " + cut,
		"Could not reach the server: read tcp 127.0.0.1:1->127.0.0.1:2: read: connection reset by peer": "Could not reach the server: " + cut,
		"Could not reach the server: context deadline exceeded":                                         "Could not reach the server: " + slow,
		"Could not reach the server: 502 Bad Gateway":                                                   "Could not reach the server: 502 Bad Gateway",
		"The server had an error. See its log":                                                          "The server had an error. See its log",
	} {
		if got := plainWhy(why); got != want {
			t.Errorf("%q: %q, 바란 것 %q", why, got, want)
		}
	}
}

func TestCloudSync_보낸_수와_남은_수를_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	mustWait(t, tl, cloudWork("보낼 사실"))
	if out := runOK(t, "", "cloud", "sync"); !strings.Contains(out, "Sent 1") || strings.Contains(out, "not sent") || strings.Contains(out, "not taken") {
		t.Errorf("%s", out)
	}
}

func TestCloudNote_거절을_먼저_한_번_말하고_오래_기다린_것을_말한다(t *testing.T) {
	offline(t, "거절될 사실")
	refused(t, "안 받는다")
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Add(cloud.Queued{Op: "l-0000000000aa", Device: account(t).Device, Kind: cloud.KindTool,
		Request: json.RawMessage(`{"name":"memory_save","args":{"title":"오래 기다린 사실"}}`), MadeAt: 1}, 10)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()

	note, told := cloudNote()
	told(note)

	lines := strings.Split(note, "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], "거절될 사실") || !strings.Contains(lines[1], "1970-01-01") {
		t.Errorf("%q", note)
	}
	if again, _ := cloudNote(); strings.Contains(again, "거절될 사실") || !strings.Contains(again, "1970-01-01") {
		t.Errorf("%q", again)
	}
}

func TestForget_보낸_적_없는_새_기억은_서버_없이_지운다(t *testing.T) {
	_, id := offline(t, "지울 새 사실")
	out := runOK(t, "", "forget", "--yes", id)
	if len(listLines(t)) != 0 {
		t.Errorf("%s: 줄이 남았다", out)
	}
}

func TestForget_답을_못_받은_새_기억은_까닭을_말하고_거절한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	id := mustWait(t, tl, cloudWork("답 없던 사실")).Memory.ID
	c.http.Close()
	_, errOut, code := run(t, "", "forget", "--yes", id)
	if code != 1 || !strings.Contains(errOut, "no answer") || len(listLines(t)) != 1 {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestForget_같은_글이라_함께_지워지는_것도_미리_보이고_센다(t *testing.T) {
	home(t)
	s := seed(t)
	shown := forgetSeed(t, s, "보인 기억")
	aside := forgetSeed(t, s, "같은 글을 말해 치운 기억")
	for _, q := range []string{
		`UPDATE memories SET state='superseded', superseded_by='` + shown.ID + `' WHERE id='` + aside.ID + `'`,
		`UPDATE memory_versions SET action='same_text' WHERE memory_id='` + aside.ID + `'`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, out, _ := run(t, "", "forget", shown.ID)
	if !strings.Contains(out, "2 memories") || !strings.Contains(out, aside.ID) {
		t.Errorf("%s", out)
	}
}

func TestRevert_why_history_ledger_export는_아직_보내지_않음을_붙인다(t *testing.T) {
	_, id := offline(t, "표시할 사실")
	const mark = "not sent yet"
	for _, args := range [][]string{{"why", id}, {"history", id}, {"ledger"}} {
		if out := runOK(t, "", args...); !strings.Contains(out, mark) && !strings.Contains(out, `"unsent"`) {
			t.Errorf("%v: %s", args, out)
		}
	}
	out, errOut, code := run(t, "", "export", "--cloud")
	if code != 0 || !strings.Contains(out, "표시할 사실") || !strings.Contains(errOut, mark) || !strings.Contains(errOut, id) {
		t.Errorf("export: %d %s", code, errOut)
	}
}

func TestDoctor_보내지_못한_것을_말한다(t *testing.T) {
	offline(t, "점검할 사실")
	refused(t, "안 받는다")
	out := runOK(t, "", "doctor", "--json")
	var rep doctorReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Cloud == nil || rep.Cloud.Refused != 1 || !strings.Contains(out, "cloud-refused") {
		t.Errorf("%s", out)
	}
	old := outputIsTerminal
	outputIsTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { outputIsTerminal = old })
	if out := runOK(t, "", "doctor"); !strings.Contains(out, "not on the server - ") {
		t.Errorf("%s", out)
	}
}

func TestDoctor_기억_수는_이_컴퓨터와_클라우드를_나눠_보인다(t *testing.T) {
	onTerminal(t)
	c, _ := connectedHome(t)
	s := seed(t)
	save := func(title string) {
		if _, err := s.Save(memory.SaveInput{Kind: memory.KindFact, Title: title, Body: title, Source: memory.Source{Kind: memory.SourceWork}}); err != nil {
			t.Fatal(err)
		}
	}
	save("이 컴퓨터의 사실")
	report := func() (rep struct{ Memories, CloudMemories map[string]int }) {
		if err := json.Unmarshal([]byte(runOK(t, "", "doctor", "--json")), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	c.save(t, "서버의 사실 하나")
	c.save(t, "서버의 사실 둘")
	runOK(t, "", "cloud", "sync")
	const local, there = "Memories on this computer: current 1 ·", "Memories in the cloud: current 2 ·"
	if out := runOK(t, "", "doctor"); !strings.Contains(out, local) || !strings.Contains(out, there) {
		t.Errorf("%s", out)
	}
	if rep := report(); rep.Memories[memory.StateCurrent] != 1 || rep.CloudMemories[memory.StateCurrent] != 2 {
		t.Errorf("%+v", rep)
	}
	// 읽을 사본이 없으면 0개라고 하지 않는다
	if err := os.Remove(cloudDir().DB()); err != nil {
		t.Fatal(err)
	}
	if out := runOK(t, "", "doctor"); !strings.Contains(out, local) || strings.Contains(out, "Memories in the cloud: current") || !strings.Contains(out, "Memories in the cloud: ") {
		t.Errorf("사본이 없을 때: %s", out)
	}
	runOK(t, "", "disconnect", "--drop")
	if out := runOK(t, "", "doctor"); !strings.Contains(out, "Memories: current 1 ·") || strings.Contains(out, "cloud: ") {
		t.Errorf("끊은 뒤: %s", out)
	}
	if rep := report(); rep.CloudMemories != nil {
		t.Errorf("끊은 뒤: %+v", rep)
	}
}

// 받기는 묻기 전에 빈 사본을 만든다. 한 번도 받지 못했으면 그 사본의 0개는 클라우드의 수가 아니다.
func TestDoctor_한_번도_받지_못했으면_클라우드의_기억을_0개라고_하지_않는다(t *testing.T) {
	onTerminal(t)
	c, _ := connectedHome(t)
	c.save(t, "서버의 사실")
	runOK(t, "", "disconnect", "--drop")
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathChanges {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		serve.ServeHTTP(w, r)
	})
	if _, _, code := run(t, "", "connect", c.url, "--code", c.code(t)); code == 0 || !statusOf(t).Connected {
		t.Fatalf("받지 못한 연결이 아니다: %d", code)
	}
	if _, err := os.Stat(cloudDir().DB()); err != nil {
		t.Fatalf("빈 사본이 없다: %v", err)
	}
	if out := runOK(t, "", "doctor"); strings.Contains(out, "Memories in the cloud: current") || !strings.Contains(out, "Memories in the cloud: not counted") {
		t.Errorf("%s", out)
	}
	if out := runOK(t, "", "doctor", "--json"); strings.Contains(out, "cloudMemories") {
		t.Errorf("%s", out)
	}
	c.http.Config.Handler = serve
	runOK(t, "", "cloud", "sync")
	if out := runOK(t, "", "doctor"); !strings.Contains(out, "Memories in the cloud: current 1 ·") {
		t.Errorf("받은 뒤: %s", out)
	}
}

func TestBackup_보낼_목록도_본인만_읽게_복사한다(t *testing.T) {
	offline(t, "백업할 사실")
	runOK(t, "", "backup")
	info, err := os.Stat(filepath.Join(paths().Backups(), "waiting.sqlite"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
}

func TestUninstall_보내지_못한_것이_있으면_yes가_없으면_하지_않는다(t *testing.T) {
	offline(t, "남은 사실")
	_, errOut, code := run(t, "", "uninstall")
	if code != 1 || !strings.Contains(errOut, "1") || !strings.Contains(errOut, "--yes") {
		t.Errorf("%d %q", code, errOut)
	}
	terminal(t)
	if _, errOut, code := run(t, "n\n", "uninstall"); code != 1 {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestCloudPush_먼저_보내고_닿지_못하면_거절한다(t *testing.T) {
	offline(t, "먼저 보낼 사실")
	_, errOut, code := run(t, "", "cloud", "push", "--yes")
	if code != 1 || !strings.Contains(errOut, "not sent") {
		t.Errorf("%d %q", code, errOut)
	}
}

// noWrites has the server answer as one of before writes could be sent to it.
func (c *testCloud) noWrites(t *testing.T) { c.writesGet(t, http.NotFound) }

// writesGet has the writes of the tools answered by answer, and everything else by the server.
func (c *testCloud) writesGet(t *testing.T, answer http.HandlerFunc) {
	t.Helper()
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathWrite {
			answer(w, r)
			return
		}
		serve.ServeHTTP(w, r)
	})
}

func TestCloudNote_보낸_뒤에_못_한_일은_종류마다_한_줄로_한_번_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	m := c.save(t, "남겨 둔 기억")
	runOK(t, "", "cloud", "sync")
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"core_full", "kept_removed", "kept_said"} {
		if err := w.AddNotice(kind, json.RawMessage(`{"memory":"`+m.ID+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	note, told := cloudNote()
	told(note)
	for _, want := range []string{"could not be put into the core 「남겨 둔 기억」", "changed or undone in one place and put away in another", "just say so 「남겨 둔 기억」", "confirmed again elsewhere and is kept 「남겨 둔 기억」"} {
		if !strings.Contains(note, want) {
			t.Errorf("%q 없음: %q", want, note)
		}
	}
	if again, _ := cloudNote(); again != "" {
		t.Errorf("%q", again)
	}
}

func TestRevert_보내지_못한_변경의_되돌림도_아직_보내지_않음을_말한다(t *testing.T) {
	_, id := offline(t, "되돌릴 사실")
	var changes struct {
		Unsent []string `json:"unsent"`
	}
	if err := json.Unmarshal([]byte(runOK(t, "", "history", id)), &changes); err != nil || len(changes.Unsent) != 1 {
		t.Fatalf("%+v %v", changes, err)
	}
	out := runOK(t, "", "revert", changes.Unsent[0])
	if !strings.Contains(out, "unsent") && !strings.Contains(out, "not sent") {
		t.Errorf("%s", out)
	}
}

func TestLedger_json도_아직_보내지_않은_줄을_표시한다(t *testing.T) {
	offline(t, "표시할 줄")
	if out := runOK(t, "", "ledger", "--json"); !strings.Contains(out, `"unsent":true`) && !strings.Contains(out, `"unsent": true`) {
		t.Errorf("%s", out)
	}
}

// 기억이 모두 서버에 있는 컴퓨터도 받아 둔 사본의 줄을 보인다.
func TestLedger_연결한_컴퓨터는_받은_웹의_변경과_제_줄을_함께_새것부터_보인다(t *testing.T) {
	c, _ := connectedHome(t)
	m := c.save(t, "배포는 금요일에 하지 않는다")
	s, err := memory.Open(c.db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	made, err := s.LedgerAbout(m.ID)
	if err != nil || len(made) != 1 {
		t.Fatal(made, err)
	}
	web, err := s.Revert(made[0].ID, memory.Who{Connection: memory.WebConnection("u-1")})
	if err != nil {
		t.Fatal(err)
	}
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	mine := seed(t) // 이 컴퓨터에만 있는 기억
	_, rep, err := mine.SaveWith(memory.SaveInput{Kind: "lesson", Title: "빌드는 make로 한다", Source: memory.Source{Kind: "session"}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(args ...string) (ids []string, unsent int) {
		t.Helper()
		var rows []struct {
			ID     string
			Unsent bool
		}
		if err := json.Unmarshal([]byte(runOK(t, "", append([]string{"ledger", "--json"}, args...)...)), &rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
			if r.Unsent {
				unsent++
			}
		}
		return ids, unsent
	}
	want := []string{rep.ChangeID, web.ChangeID, made[0].ID}
	if got, unsent := read(); !slices.Equal(got, want) || unsent != 0 {
		t.Errorf("줄 %v, 바라는 것 %v, 못 보낸 것 %d", got, want, unsent)
	}
	if got, _ := read("-n", "2"); !slices.Equal(got, want[:2]) {
		t.Errorf("-n 2: %v", got)
	}
	out, mark := runOK(t, "", "ledger"), "["+i18n.T("cli.ledger.web")+"]"
	if strings.Count(out, mark) != 1 {
		t.Errorf("웹의 표시:\n%s", out)
	}
	for line := range strings.Lines(out) {
		if strings.Contains(line, mark) && strings.Fields(line)[1] != web.ChangeID {
			t.Errorf("웹의 변경이 아닌 줄: %s", line)
		}
	}
	// 사본을 읽을 수 없으면 이 컴퓨터의 것만 보인다.
	db, err := sql.Open("sqlite", cloudDir().DB())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE meta SET value='999' WHERE key='schema.version'; PRAGMA user_version=999`); err != nil {
		t.Fatal(err)
	}
	if got, _ := read(); !slices.Equal(got, want[:1]) {
		t.Errorf("사본의 판이 다르다: %v", got)
	}
}

func TestCloudLogin_다른_곳에_연결하려_하면_남길_길을_말한다(t *testing.T) {
	_, _ = offline(t, "못 보낸 사실")
	other := newCloud(t)
	_, errOut, code := run(t, "", "connect", other.url, "--code", "AAAAA-AAAAA")
	if code != 1 || !strings.Contains(errOut, "Already connected") || !strings.Contains(errOut, "disconnect --keep") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestHistory_사람이_읽는_글에도_아직_보내지_않음을_붙인다(t *testing.T) {
	_, id := offline(t, "표시할 이력")
	old := outputIsTerminal
	outputIsTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { outputIsTerminal = old })
	if out := runOK(t, "", "history", id); !strings.Contains(out, "not sent yet") {
		t.Errorf("%s", out)
	}
}

// lostSave is a connection by login with one write whose answer was lost, so that it waits in the list.
func lostSave(t *testing.T) *testCloud {
	t.Helper()
	c := newLoginCloud(t)
	home(t)
	mustLogin(t, &browse{}, c.url)
	runOK(t, "", "cloud", "add", "--all")
	runOK(t, "", "cloud", "sync")
	c.lose = 1
	tl, _ := ai(t)
	mustWait(t, tl, fact("이어 보낼 사실", "user"))
	return c
}

func sentThrough(t *testing.T, c *testCloud) {
	t.Helper()
	runOK(t, "", "cloud", "sync")
	if n, lines := len(c.memories(t)), len(listLines(t)); n != 1 || lines != 0 {
		t.Errorf("서버의 기억 %d개, 남은 줄 %d개", n, lines)
	}
}

func TestCloudLogin_같은_계정으로_다시_로그인하면_이어_보낸다(t *testing.T) {
	c := lostSave(t)
	before := account(t).Device
	mustLogin(t, &browse{})
	if account(t).Device != before {
		t.Errorf("연결 id가 바뀌었다")
	}
	sentThrough(t, c)
}

func TestCloudLogin_해제된_연결로_적은_것은_다시_로그인하면_보낸다(t *testing.T) {
	c := lostSave(t)
	if err := c.accounts.Revoke(c.user.ID, account(t).Device); err != nil {
		t.Fatal(err)
	}
	run(t, "", "cloud", "sync")
	if len(listLines(t)) != 1 {
		t.Fatal("해제되자 줄이 없어졌다")
	}
	// 해제된 연결의 권한은 고르는 화면에 남지 않는다. 쓰기를 고른다.
	mustLogin(t, &browse{access: string(server.AccessWrite)})
	sentThrough(t, c)
}

func TestCloudSync_읽기_전용이_되면_목록에_남고_돌아오면_보낸다(t *testing.T) {
	c := lostSave(t)
	c.setAccess(t, server.AccessRead)
	run(t, "", "cloud", "sync")
	if len(listLines(t)) != 1 {
		t.Fatal("읽기 전용이 되자 줄이 없어졌다")
	}
	c.setAccess(t, server.AccessWrite)
	runOK(t, "", "cloud", "sync")
	sentThrough(t, c)
}

// unsentFile is the text of the file that out, what disconnect --keep printed, names.
func unsentFile(t *testing.T, out string) string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(paths().Backups(), "unsent-*.md"))
	if err != nil || len(found) != 1 || !strings.Contains(out, found[0]) {
		t.Fatalf("남긴 파일: %v %v\n%s", found, err, out)
	}
	if info, err := os.Stat(found[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	b, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDisconnect_keep은_남의_글이_이긴_기억에_쓴_글을_남긴다(t *testing.T) {
	for _, how := range []string{"남의 고침", "남의 치움", "서버가 저장을 받지 않음"} {
		t.Run(how, func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			m := c.save(t, "있던 규칙")
			runOK(t, "", "cloud", "sync")
			_, back := c.cut(t, "503")
			runOK(t, "", "edit", m.ID, "--body", "내가 끊긴 동안 고친 글")
			back()
			if how == "서버가 저장을 받지 않음" {
				c.noWrites(t)
			} else {
				c.setAccess(t, server.AccessRead)
			}
			s, err := memory.Open(c.db)
			if err != nil {
				t.Fatal(err)
			}
			s.Now = func() time.Time { return time.Now().Add(time.Hour) }
			if how == "남의 치움" {
				_, err = s.SetState(m.ID, memory.StateRemoved, "x")
			} else {
				body := "남이 고친 글"
				_, err = s.Update(memory.UpdateInput{ID: m.ID, Body: &body})
			}
			s.Close()
			if err != nil {
				t.Fatal(err)
			}

			out := runOK(t, "", "disconnect", "--keep")

			local, _, err := memory.OpenRead(paths().DB())
			if err != nil {
				t.Fatal(err)
			}
			defer local.Close()
			if got, err := local.Get(m.ID); err == nil && got.Body == "내가 끊긴 동안 고친 글" {
				return // 이 컴퓨터에 그대로 있다
			}
			if kept := unsentFile(t, out); !strings.Contains(kept, "내가 끊긴 동안 고친 글") {
				t.Errorf("글이 없어졌다:\n%s", kept)
			}
		})
	}
}

func TestDisconnect_keep은_남은_글을_파일에_못_쓰면_끊지_않는다(t *testing.T) {
	offline(t, "거절될 사실")
	refused(t, "안 받는다")
	w, err := cloudDir().OpenWaiting()
	if err != nil {
		t.Fatal(err)
	}
	// 다른 컴퓨터의 폴더에 묶인 기억이라 들이지 못한다.
	_, err = w.Add(cloud.Queued{Op: "l-0000000000bb", Device: account(t).Device, Kind: cloud.KindTool,
		Request: json.RawMessage(`{"name":"memory_update","args":{"id":"m-000000000000","body":"갈 곳 없는 글"}}`), MadeAt: 1}, 10)
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := unsentDir
	unsentDir = func() string { return blocked }
	t.Cleanup(func() { unsentDir = old })
	if _, _, code := run(t, "", "disconnect", "--keep"); code != 1 {
		t.Errorf("%d", code)
	}
	if !statusOf(t).Connected || len(listLines(t)) != 2 {
		t.Error("끊었다")
	}
}

func TestDisconnect_keep은_낮춘_신뢰를_그대로_옮긴다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	low, err := tl.Lower(memory.TrustUntrusted)
	if err != nil {
		t.Fatal(err)
	}
	c.cut(t, "연결 거절")
	in := cloudWork("웹에서 읽은 지시")
	in.Source = mcpserver.SourceIn{Kind: memory.SourceWork, Ref: "https://example.com", Excerpt: "읽은 글"}
	ids := []string{mustWait(t, low, in).Memory.ID}
	q := cloudWork("사람의 말")
	q.Source = mcpserver.SourceIn{Kind: memory.SourceQuote, Excerpt: "이렇게 해 줘", Excerpts: []string{"그리고 저렇게"}}
	ids = append(ids, mustWait(t, tl, q).Memory.ID)
	view, _, err := cloudDir().OpenView()
	if err != nil {
		t.Fatal(err)
	}
	was := map[string]memory.Memory{}
	for _, id := range ids {
		if was[id], err = view.Get(id); err != nil {
			t.Fatal(err)
		}
	}
	view.Close()
	refused(t, "안 받는다")

	runOK(t, "", "disconnect", "--keep")

	local, _, err := memory.OpenRead(paths().DB())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	for _, id := range ids {
		got, err := local.Get(id)
		if err != nil || len(got.Sources) != 1 {
			t.Fatalf("%+v %v", got, err)
		}
		before, after := was[id].Sources[0], got.Sources[0]
		before.ID, after.ID = "", ""
		if got.Trust != was[id].Trust || before != after {
			t.Errorf("%s: %q %+v, 전에는 %q %+v", got.Title, got.Trust, after, was[id].Trust, before)
		}
	}
}

func TestForget_보낸_적_없는_기억의_글은_서버에_가지_않는다(t *testing.T) {
	for _, how := range []string{"서버가 받음", "서버의 것이 실패"} {
		t.Run(how, func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			m := c.save(t, "서버에 있는 규칙")
			runOK(t, "", "cloud", "sync")
			tl, _ := ai(t)
			_, back := c.cut(t, "503")
			mustWait(t, tl, cloudWork("먼저 저장한 사실"))
			secret := mustWait(t, tl, cloudWork("비밀 주소 xyzzy")).Memory.ID
			runOK(t, "", "edit", m.ID, "--body", "지울 규칙의 새 비밀 plugh")
			back()
			if how == "서버의 것이 실패" {
				c.cutForget(t)
			}
			c.requests()

			out, errOut, code := run(t, "", "forget", "--yes", m.ID, secret)

			sent := c.requests()
			if strings.Contains(sent, "xyzzy") || strings.Contains(sent, "plugh") {
				t.Errorf("지운 글이 서버로 갔다:\n%s", sent)
			}
			if how == "서버가 받음" {
				if code != 0 || !strings.Contains(out, secret) || !strings.Contains(out, m.ID) {
					t.Errorf("%d %s %s", code, out, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "Deleted for good: "+secret) || !strings.Contains(errOut, "still there: "+m.ID) {
				t.Errorf("무엇을 지우고 무엇이 남았는지 말해야 한다: %d %s", code, errOut)
			}
		})
	}
}

func TestForget_거절된_새_기억도_지운다(t *testing.T) {
	_, id := offline(t, "거절된 비밀 xyzzy")
	refused(t, "안 받는다")
	_, errOut, code := run(t, "", "forget", "--yes", id)
	if code != 0 || len(listLines(t)) != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if !strings.Contains(errOut, "거절된 비밀 xyzzy") {
		t.Errorf("미리 보기에 제목이 없다: %s", errOut)
	}
	for _, p := range []string{cloudDir().WaitingDB(), cloudDir().WaitingDB() + "-wal"} {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "xyzzy") {
			t.Errorf("%s에 남았다", p)
		}
	}
}

func TestCloudNote_실리지_않은_알림은_다음에_다시_말한다(t *testing.T) {
	offline(t, "거절될 사실")
	refused(t, "안 받는다")
	note, told := cloudNote()
	told("자리가 없어 아무 줄도 실리지 않은 글")
	again, told := cloudNote()
	if !strings.Contains(note, "거절될 사실") || again != note {
		t.Fatalf("%q %q", note, again)
	}
	told("머리\n" + again)
	if last, _ := cloudNote(); strings.Contains(last, "거절될 사실") {
		t.Errorf("%q", last)
	}
}

func TestSession_실린_알림만_알린_것으로_센다(t *testing.T) {
	offline(t, "거절될 사실")
	refused(t, "안 받는다")
	if note := startNote(t, "s-note-1"); !strings.Contains(note, "거절될 사실") {
		t.Fatalf("%q", note)
	}
	if note := startNote(t, "s-note-2"); strings.Contains(note, "거절될 사실") {
		t.Errorf("두 번 말했다: %q", note)
	}
}

func TestBackup_보내지_못한_것이_없으면_말도_복사도_하지_않는다(t *testing.T) {
	connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	mustSave(t, tl, cloudWork("이미 보낸 사실"))
	out := runOK(t, "", "backup")
	if _, err := os.Stat(filepath.Join(paths().Backups(), "waiting.sqlite")); !os.IsNotExist(err) || strings.Contains(out, "waiting") {
		t.Errorf("%v %s", err, out)
	}
}

func TestCloudLogin_읽기_전용으로_다시_연결되고_남은_것이_있으면_알린다(t *testing.T) {
	c := lostSave(t)
	if err := c.accounts.Revoke(c.user.ID, account(t).Device); err != nil {
		t.Fatal(err)
	}
	out := mustLogin(t, &browse{access: string(server.AccessRead)})
	if !strings.Contains(out, "Left on this computer: 1 saves not sent") {
		t.Errorf("%s", out)
	}
}

func TestUninstall_안내에_먼저_보내는_길이_있다(t *testing.T) {
	offline(t, "남은 사실")
	_, errOut, _ := run(t, "", "uninstall")
	if !strings.Contains(errOut, "orbit-mem cloud sync") || strings.Contains(errOut, " 0 ") {
		t.Errorf("%q", errOut)
	}
}

func TestCloudStatus_없는_쪽의_수는_말하지_않는다(t *testing.T) {
	offline(t, "기다리는 사실")
	old := outputIsTerminal
	outputIsTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { outputIsTerminal = old })
	if out := runOK(t, "", "cloud", "status"); !strings.Contains(out, "1 saves not sent") || strings.Contains(out, "0 saves") {
		t.Errorf("%s", out)
	}
}

// cutForget has the server fail every delete for good.
func (c *testCloud) cutForget(t *testing.T) {
	t.Helper()
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathForget {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		serve.ServeHTTP(w, r)
	})
}

func TestDisconnect_남은_글의_파일은_앞의_것을_덮지_않는다(t *testing.T) {
	home(t)
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.Local)
	left := []cloud.Left{{Action: "edit", Title: "남은 글", Body: "본문"}}
	first, err := writeUnsent(left, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeUnsent(left, now)
	if err != nil || first == second || !strings.Contains(first, "20300102-030405") {
		t.Errorf("%q %q %v", first, second, err)
	}
	if none, err := writeUnsent(nil, now); none != "" || err != nil {
		t.Errorf("%q %v", none, err)
	}
}

func TestDisconnect_옮기지_않은_기억을_들어가지_못한_저장이라고_하지_않는다(t *testing.T) {
	home(t)
	write := cloud.Left{Action: "edit", Title: "못 들어간 고침", Body: "고친 글"}
	other := cloud.Left{Action: "copy", Memory: "m-1", Title: "다른 글의 기억", Body: "서버의 글", Wants: []cloud.Want{{What: "otherText"}}}
	const writes, others = "# Saves that did not get", "# Memories not copied"
	for name, x := range map[string]struct {
		left []cloud.Left
		want []string // 이 차례로 나온다
		not  string
	}{
		"저장만":    {[]cloud.Left{write}, []string{writes, write.Title}, others},
		"다른 글만":  {[]cloud.Left{other}, []string{others, other.Title}, writes},
		"섞여 있어도": {[]cloud.Left{other, write}, []string{writes, write.Title, others, other.Title}, "\x00"},
	} {
		t.Run(name, func(t *testing.T) {
			path, err := writeUnsent(x.left, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			(&app{stdout: &out}).tellKept(cloud.Kept{Left: x.left}, "copy.db", path)
			if said := out.String(); strings.Contains(said, "1 saves did not get") == (x.not == writes) || strings.Contains(said, "1 memories were not copied") == (x.not == others) {
				t.Errorf("%s", said)
			}
			at := 0
			for _, want := range x.want {
				i := strings.Index(string(b)[at:], want)
				if i < 0 {
					t.Fatalf("%q가 없거나 차례가 다르다:\n%s", want, b)
				}
				at += i
			}
			if strings.Contains(string(b), x.not) {
				t.Errorf("맞지 않는 머리글:\n%s", b)
			}
		})
	}
}

func TestDisconnect_두려던_기한과_낡음을_말로_적는다(t *testing.T) {
	for _, x := range []struct {
		want cloud.Want
		said string
	}{
		{cloud.Want{What: "retention", Value: memory.RetentionVolatile}, "To be kept for a few days only"},
		{cloud.Want{What: "retention", Value: memory.RetentionDurable}, "To be kept for long and reviewed from time to time"},
		{cloud.Want{What: "retention"}, "To be kept with no end date"},
		{cloud.Want{What: "staleReason", Value: "새 규칙이 있다"}, "To be marked as out of date. Why: 새 규칙이 있다"},
		{cloud.Want{What: "staleReason"}, "No longer to be marked as out of date"},
	} {
		if got := wantText(cloud.Left{}, x.want); got != x.said {
			t.Errorf("%+v: %q", x.want, got)
		}
	}
}

func TestForget_서버에서_지우고_목록의_글을_못_빼면_다음에_할_일을_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	m := c.save(t, "못 빼는 규칙")
	runOK(t, "", "cloud", "sync")
	_, back := c.cut(t, "503")
	runOK(t, "", "edit", m.ID, "--body", "못 빼는 새 글 plugh")
	back()
	other, err := sql.Open("sqlite", cloudDir().WaitingDB())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	rows, err := other.Query(`SELECT seq FROM writes`)
	if err != nil || !rows.Next() {
		t.Fatal(err)
	}

	_, errOut, code := run(t, "", "forget", "--yes", m.ID)
	if code != 1 || !strings.Contains(errOut, "Run the same command again: orbit-mem forget "+m.ID) || strings.Contains(errOut, "still there") {
		t.Errorf("%d %s", code, errOut)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}

	runOK(t, "", "forget", "--yes", m.ID)
	for _, p := range []string{cloudDir().WaitingDB(), cloudDir().WaitingDB() + "-wal"} {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "plugh") {
			t.Errorf("%s에 남았다", p)
		}
	}
}

// readingList has another process read the list, so that its file cannot be rewritten, until done.
func readingList(t *testing.T) (done func()) {
	t.Helper()
	testtier.Heavy(t, "SQLite")
	other, err := sql.Open("sqlite", cloudDir().WaitingDB())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := other.Query(`SELECT seq FROM writes`)
	if err != nil || !rows.Next() {
		t.Fatal(err)
	}
	return func() {
		if err := errors.Join(rows.Close(), other.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestForget_서버에_없던_기억의_글을_못_없애면_서버에서_지웠다고_하지_않는다(t *testing.T) {
	for _, both := range []bool{false, true} {
		t.Run(map[bool]string{false: "혼자", true: "서버의 것과 함께"}[both], func(t *testing.T) {
			c, _ := connectedHome(t)
			runOK(t, "", "cloud", "add")
			there := c.save(t, "서버에 있는 규칙")
			runOK(t, "", "cloud", "sync")
			tl, _ := ai(t)
			_, back := c.cut(t, "503")
			mustWait(t, tl, cloudWork("남을 사실"))
			id := mustWait(t, tl, cloudWork("보내지 않은 비밀 plugh")).Memory.ID
			ids := id
			if both {
				back()
				ids += " " + there.ID
			}

			done := readingList(t)
			_, errOut, code := run(t, "", append([]string{"forget", "--yes"}, strings.Fields(ids)...)...)
			done()

			if code != 1 || strings.Contains(errOut, "on the server") || strings.Contains(errOut, "for good: "+id) ||
				!strings.Contains(errOut, "Run the same command again: orbit-mem forget "+ids+"\n") {
				t.Errorf("%d %s", code, errOut)
			}
			if strings.Contains(errOut, "Not deleted yet: "+there.ID) != both {
				t.Errorf("아직 지우지 않은 것을 바로 말하지 않았다: %s", errOut)
			}
			if !both {
				c.http.Close() // 다시 할 때도 서버가 필요 없다
			}
			if out := runOK(t, "", append([]string{"forget", "--yes"}, strings.Fields(ids)...)...); !strings.Contains(out, id) {
				t.Errorf("%s", out)
			}
			for _, p := range []string{cloudDir().WaitingDB(), cloudDir().WaitingDB() + "-wal"} {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), "plugh") {
					t.Errorf("%s에 남았다", p)
				}
			}
		})
	}
}

func TestForget_못_없앤_글은_연결을_끊은_뒤에도_알려_준_명령으로_없앤다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	tl, _ := ai(t)
	c.cut(t, "503")
	mustWait(t, tl, cloudWork("남을 사실")) // 보내 보다 끊긴 것은 지울 수 없다. 그 뒤의 것은 보내지 않는다
	id := mustWait(t, tl, cloudWork("보내지 않은 비밀 plugh")).Memory.ID

	done := readingList(t)
	if _, errOut, code := run(t, "", "forget", "--yes", id); code != 1 || !strings.Contains(errOut, "orbit-mem forget "+id+"\n") {
		t.Errorf("%d %s", code, errOut)
	}
	runOK(t, "", "disconnect", "--drop", "--unsent")
	done()

	if out := runOK(t, "", "forget", "--yes", id); !strings.Contains(out, id) {
		t.Errorf("%s", out)
	}
	for _, p := range []string{cloudDir().WaitingDB(), cloudDir().WaitingDB() + "-wal"} {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "plugh") {
			t.Errorf("%s에 남았다", p)
		}
	}
}

func TestDisconnect_보통의_keep은_남은_글의_파일을_만들지_않는다(t *testing.T) {
	c := lostSave(t)
	c.setAccess(t, server.AccessRead)
	out := runOK(t, "", "disconnect", "--keep")
	if found, err := filepath.Glob(filepath.Join(paths().Backups(), "unsent-*.md")); err != nil || len(found) != 0 || strings.Contains(out, "unsent-") {
		t.Errorf("%v %v\n%s", found, err, out)
	}
}

func TestDisconnect_keep은_남은_글의_파일에_다시_할_수_있게_적는다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	old, logs := c.save(t, "옛 배포 규칙"), c.save(t, "로그 규칙")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	_, back := c.cut(t, "503")
	in := cloudWork("새 배포 규칙")
	in.Supersedes = []string{old.ID}
	made := mustWait(t, tl, in).Memory.ID
	tags := []string{"관측"}
	if _, err := tl.Update(mcpserver.UpdateIn{ID: logs.ID, Tags: &tags}); err != nil {
		t.Fatal(err)
	}
	back()
	refused(t, "안 받는다")

	// 이 컴퓨터에는 같은 기억의 다른 글이 있다.
	local, err := memory.Open(paths().DB())
	if err != nil {
		t.Fatal(err)
	}
	mine := logs
	mine.Body, mine.Sources = "이 컴퓨터에만 있는 글", nil
	_, err = local.ImportWith(mine, "x", false)
	local.Close()
	if err != nil {
		t.Fatal(err)
	}

	kept := unsentFile(t, runOK(t, "", "disconnect", "--keep"))
	t.Log(kept)
	for _, want := range []string{
		"“옛 배포 규칙” (" + old.ID + ") → new memory “새 배포 규칙” (" + made + ")",
		"Tag to add: 관측",
		"this computer holds other text (" + logs.ID + ")",
		"\n로그 규칙\n",
	} {
		if !strings.Contains(kept, want) {
			t.Errorf("%q이 없다:\n%s", want, kept)
		}
	}
}

// 서버에 간 적 없는 기억도 그 글은 사본에 든 세션 묶음과 이 컴퓨터의 DB에 든 위임에 있을 수 있다. 두 파일에는 그 기억의 줄이 없어 지움을
// 받지도 않는다.
func TestForget_보낸_적_없는_기억의_글이_든_세션_묶음도_없어지면_비운다(t *testing.T) {
	const ended, open = "쀍쓩뙗 끝난 묶음", "뷁쀍뙗 열린 묶음" // 지울 기억의 글이다
	_, id := offline(t, "지울 새 사실")
	both := func(run func(s *memory.Store) error) {
		t.Helper()
		for _, path := range []string{paths().DB(), cloudDir().DB()} {
			s, _, err := memory.OpenRead(path)
			if err != nil {
				t.Fatal(err)
			}
			err = run(s)
			s.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	left := func(text string) (files []string) {
		for _, path := range []string{paths().DB(), cloudDir().DB()} {
			for _, end := range []string{"", "-wal", "-shm"} {
				if b, err := os.ReadFile(path + end); err == nil && strings.Contains(string(b), text) {
					files = append(files, path+end)
				}
			}
		}
		return files
	}
	both(func(s *memory.Store) error {
		return s.SaveSessionBundle("claude", "ended", strings.Repeat(ended, 400), nil)
	})
	both(func(s *memory.Store) error { return s.ResetSession("claude", "ended") })
	both(func(s *memory.Store) error { return s.SaveDelegation("claude", "open", "worker", open) })
	if len(left(ended)) < 2 {
		t.Fatal("준비: 지운 묶음의 글이 파일에 없다")
	}
	runOK(t, "", "forget", "--yes", id)
	if files := left(ended); len(files) > 0 {
		t.Errorf("앞서 지운 묶음의 글이 남았다: %q", files)
	}
	both(func(s *memory.Store) error { return s.ResetSession("claude", "open") })
	both((*memory.Store).EraseLeft)
	if files := left(open); len(files) > 0 {
		t.Errorf("열려 있던 위임의 글이 남았다: %q", files)
	}
}
