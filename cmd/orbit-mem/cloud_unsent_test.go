package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/server"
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
	if !strings.Contains(out, "거절될 고친 글") {
		t.Errorf("글이 사라졌다:\n%s", out)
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

func TestCloudSync_보낸_수와_남은_수를_말한다(t *testing.T) {
	c, _ := connectedHome(t)
	runOK(t, "", "cloud", "add")
	runOK(t, "", "cloud", "sync")
	tl, _ := ai(t)
	c.lose = 1
	mustWait(t, tl, cloudWork("보낼 사실"))
	if out := runOK(t, "", "cloud", "sync"); !strings.Contains(out, "Sent 1") || !strings.Contains(out, "0 left") {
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

	note := cloudNote()

	lines := strings.Split(note, "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], "거절될 사실") || !strings.Contains(lines[1], "1970-01-01") {
		t.Errorf("%q", note)
	}
	if again := cloudNote(); strings.Contains(again, "거절될 사실") || !strings.Contains(again, "1970-01-01") {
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
func (c *testCloud) noWrites(t *testing.T) {
	t.Helper()
	serve := c.http.Config.Handler
	c.http.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == cloudapi.PathWrite {
			http.NotFound(w, r)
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
	note := cloudNote()
	for _, want := range []string{"could not be put into the core 「남겨 둔 기억」", "put away 「남겨 둔 기억」", "confirmed again elsewhere and is kept 「남겨 둔 기억」"} {
		if !strings.Contains(note, want) {
			t.Errorf("%q 없음: %q", want, note)
		}
	}
	if again := cloudNote(); again != "" {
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
