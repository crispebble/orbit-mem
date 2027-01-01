package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/cloud"
	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

func cloudDir() cloud.Dir { return cloud.In(paths().Home) }

// cloudSpace is the account's space for the recall and the tools (host.Setup.Cloud, mcpserver.Options.Cloud), false on a device that is not connected.
func cloudSpace() (host.Cloud, bool) {
	return cloudDir().Space()
}

// cloudSending is cloudSpace with wrote called after every write that was put in the list of what goes to the server,
// whatever became of it: something may be left there.
func cloudSending(wrote func()) func() (host.Cloud, bool) {
	return func() (host.Cloud, bool) {
		c, ok := cloudSpace()
		if send := c.Send; ok && send != nil {
			c.Send = func(in mcpserver.Sending) (json.RawMessage, error) {
				defer wrote()
				return send(in)
			}
		}
		if learn := c.Learn; ok && learn != nil {
			c.Learn = func(in memory.LearnSending) (memory.LearnSent, error) {
				defer wrote()
				return learn(in)
			}
		}
		return c, ok
	}
}

// How long the commands wait for the server: a person waits for the first, the first sync may bring many memories.
const (
	cloudAskWait  = 30 * time.Second
	cloudSyncWait = 30 * time.Minute
)

// startCloudSync starts a sync behind a hook or a write when the last one is a while ago or writes wait to be sent. A device
// that is not connected costs one look for a file.
func startCloudSync() {
	if cloudDir().Due(time.Now()) {
		_ = startBackground("cloud", "sync", "--auto")
	}
}

// The bounds of what a session's start says of writes that are not on the server.
const (
	noteUnsentAfter = 10 * time.Minute // 방금 쓴 것은 곧 나간다
	noteRefusedMax  = 3
)

// cloudNote are the lines of a session's start about the connection: what needs the person, and that the connection is read
// only, which the AI must know before it saves. "" otherwise. The lines are dropped from the end when there is no room, so
// the refused writes come first, then those that wait. told is given the text that went out: it marks the notices whose
// line is in it.
func cloudNote() (note string, told func(text string)) {
	d := cloudDir()
	news, err := d.Tell(noteUnsentAfter)
	if err != nil {
		news = cloud.Told{} // 알림을 못 읽어도 세션 시작은 된다
	}
	var lines []string
	of := map[string][]int64{} // 줄이 말하는 알림
	say := func(line string, notices ...int64) {
		lines = append(lines, line)
		of[line] = append(of[line], notices...)
	}
	for i, u := range news.Refused {
		if i == noteRefusedMax {
			var rest []int64
			for _, u := range news.Refused[i:] {
				rest = append(rest, news.RefusedNotices[u.Number])
			}
			say(i18n.T("cli.cloud.note.refused_more", len(rest)), rest...)
			break
		}
		say(i18n.T("cli.cloud.note.refused", unsentTitle(u), oneLine(u.Why, 60), u.Number), news.RefusedNotices[u.Number])
	}
	if news.Waiting > 0 {
		lines = append(lines, i18n.T("cli.cloud.note.waiting", news.Waiting, clockOf(news.Oldest)))
	}
	if problem := cloudProblem(d.State()); problem != "" {
		lines = append(lines, problem)
	}
	if d.State().Error != cloud.ProblemUnauthorized && d.ReadOnly() { // 거절된 연결의 권한은 말할 것이 없다
		lines = append(lines, i18n.T("cli.cloud.note.read_only"))
	}
	if news.Dropped > 0 {
		say(i18n.T("cli.cloud.note.dropped", news.Dropped), news.DroppedNotices...)
	}
	for _, n := range lateNotes(news.Notes) {
		say(n.line, news.NoteNotices[n.kind]...)
	}
	return strings.Join(lines, "\n"), func(text string) {
		var said []int64
		for line, notices := range of {
			if strings.Contains(text, line) {
				said = append(said, notices...)
			}
		}
		_ = d.MarkTold(said) // 못 적으면 다음에 다시 말한다
	}
}

// andLeft is what is left after a send, as it follows the number sent: "" when nothing is.
func andLeft(left cloud.Counts) string {
	if words := left.Words(); words != "" {
		return ", " + words
	}
	return ""
}

// titled is a title as the lines of the notes and lists show it, "" for none.
func titled(title string) string {
	if title == "" {
		return ""
	}
	return "「" + oneLine(title, 40) + "」"
}

// lateNotes says what writes that were sent could not do as asked, one line a kind.
func lateNotes(notes []memory.LateNote) (lines []struct{ kind, line string }) {
	if len(notes) == 0 {
		return nil
	}
	views := []*memory.Store{}
	if s, info, err := cloudDir().OpenView(); err == nil {
		defer s.Close()
		if info.State == memory.SchemaOK {
			views = append(views, s)
		}
	}
	byKind := map[string][]string{}
	var kinds []string
	for _, n := range notes {
		if byKind[n.Kind] == nil {
			kinds = append(kinds, n.Kind)
			byKind[n.Kind] = []string{}
		}
		for _, s := range views {
			if m, err := s.Get(n.Memory); err == nil {
				byKind[n.Kind] = append(byKind[n.Kind], titled(m.Title))
			}
		}
	}
	for _, kind := range kinds {
		titles, line := strings.Join(byKind[kind], " "), ""
		switch kind {
		case memory.PinReasonCoreFull:
			line = i18n.T("cli.cloud.note.core_full", titles)
		case "kept_removed":
			line = i18n.T("cli.cloud.note.kept_removed", titles)
		case "kept_said":
			line = i18n.T("cli.cloud.note.kept_said", titles)
		}
		if line != "" {
			lines = append(lines, struct{ kind, line string }{kind, strings.TrimSpace(line)})
		}
	}
	return lines
}

// cloudProblem is the line of what the last sync needs the person for: "" when nothing.
func cloudProblem(st cloud.State) string {
	switch st.Error {
	case cloud.ProblemUnauthorized:
		return i18n.T("cli.cloud.note.unauthorized")
	case cloud.ProblemSchema:
		return i18n.T("cli.cloud.note.schema")
	}
	return ""
}

// cmdConnect connects this device to a server with a connect code and gets the account's memories.
func cmdConnect(a *app, args []string) error {
	fs := a.flags("connect")
	code := fs.String("code", "", i18n.T("flag.connect.code"))
	name := fs.String("name", "", i18n.T("flag.connect.name"))
	allowHTTP := fs.Bool("allow-http", false, i18n.T("flag.cloud.allow_http"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage
	}
	url, err := cloud.CleanURL(pos[0])
	if err != nil {
		return err
	}
	d := cloudDir()
	if old, ok, err := d.Account(); err != nil {
		return err
	} else if ok {
		return unsentKept(d, i18n.Errorf("cli.cloud.err.connected", old.URL))
	}
	keys := newTyped(a.stdin)
	defer keys.close()
	// 여기는 Ctrl-C를 가로채기 전이라, 묻는 동안 누르면 프로그램이 끝난다
	if err := a.allowHTTP(context.Background(), keys, url, *allowHTTP); err != nil {
		return err
	}
	if *code == "" {
		fmt.Fprint(a.stderr, i18n.T("cli.cloud.ask_code"))
		line, _ := keys.next(context.Background())
		if *code = strings.TrimSpace(line); *code == "" {
			return errUsage
		}
	}
	if *name == "" {
		if *name, _ = os.Hostname(); *name == "" {
			*name = "orbit-mem"
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	ask, end := context.WithTimeout(ctx, cloudAskWait)
	defer end()
	var access string
	c := cloud.Client{URL: url, Answered: func(got string) { access = got }}
	out, err := c.Connect(ask, *code, *name, endBefore(ask, d))
	if errors.Is(err, cloud.ErrMisdirected) { // 아직 연결이 없어 login으로 옮기라고 할 수 없다
		return i18n.Errorf("cli.cloud.connect.misdirected", url)
	}
	if err != nil {
		return err
	}
	acc := cloud.Account{URL: url, Token: out.Token, Device: out.Device, Name: *name, ConnectedAt: time.Now().UnixMilli()}
	eraseMovedNow()
	if err := d.Connect(acc); err != nil {
		_ = acc.Client().Revoke(ask, out.Device) // 토큰을 간직하지 못했다: 아무도 못 쓰는 기기를 남기지 않는다
		return err
	}
	if access != "" {
		if err := d.KeepAccess(out.Device, access); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.connected", url, *name))
	return a.afterConnect(ctx, d, out.Schema, keys)
}

// allowHTTP tells what an unencrypted address means and, without allowed, asks the person whether to go on. It comes
// before the first request to the address. Only the commands that connect call it.
func (a *app) allowHTTP(ctx context.Context, keys *typed, address string, allowed bool) error {
	if !exposedAddress(address) {
		return nil
	}
	fmt.Fprintln(a.stderr, i18n.T("cli.cloud.http.warning", address))
	switch {
	case allowed:
		return nil
	case !a.atTerminal():
		return i18n.Errorf("cli.cloud.http.need_flag")
	}
	keys.drop()
	fmt.Fprint(a.stderr, i18n.T("cli.cloud.http.ask"))
	line, _ := keys.next(ctx)
	if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
		return i18n.Errorf("cli.cloud.http.stopped")
	}
	return nil
}

// afterConnect gets the memories of a connection that was just made or logged in again, and says where new ones go.
// schema is that of the server's memories. A person at the terminal whose connection may write and who has chosen
// nothing yet is asked what to keep on the server.
func (a *app) afterConnect(ctx context.Context, d cloud.Dir, schema int, keys *typed) error {
	// 세션이 무엇을 받았는지는 이 기기의 DB에 남는다: 아직 저장한 적이 없는 기기도 클라우드 기억을 회상하게 만들어 둔다.
	if s, err := memory.Open(paths().DB()); err != nil {
		return err
	} else if err := s.Close(); err != nil {
		return err
	}
	if schema != memory.SchemaVersion {
		// 받지 않으므로 상태를 여기서 적는다: 다시 로그인한 기기에 앞 토큰의 거절이 남지 않게 한다
		if err := d.KeepSchemaDiffers(); errors.Is(err, cloud.ErrBusy) {
			return i18n.Errorf("cli.cloud.err.busy")
		} else if err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.note.schema"))
		return nil
	}
	if err := a.cloudSync(ctx); err != nil {
		if ctx.Err() != nil {
			return i18n.Errorf("cli.cloud.login.sync_stopped")
		}
		return err
	}
	choice, err := d.Choice()
	if err != nil {
		return err
	}
	if d.ReadOnly() { // 고르라고 하지 않는다
		fmt.Fprintln(a.stdout, readOnlyLine(choice))
		acc, err := connected(d)
		if err != nil {
			return err
		}
		// 공개 주소 없이 켠 서버에는 웹도 login도 없다
		ask, cancel := context.WithTimeout(ctx, cloudAskWait)
		defer cancel()
		if _, err := (cloud.Client{URL: acc.URL}).Discover(ask); errors.Is(err, cloud.ErrNoLogin) {
			fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.read_only_no_web", acc.Device))
		} else {
			fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.read_only", acc.URL))
		}
		return nil
	}
	if a.atTerminal() && !choice.All && !choice.Personal && len(choice.Scopes) == 0 {
		return a.pick(ctx, d, keys)
	}
	fmt.Fprintln(a.stdout, choiceLine(choice))
	return nil
}

// pick asks what to keep on the server and moves it there. Enter, the end of the input and Ctrl-C choose nothing.
func (a *app) pick(ctx context.Context, d cloud.Dir, keys *typed) error {
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	count := func(c cloud.Choice) (string, error) {
		list, _, err := c.ToPush(s)
		return grouped(len(list)), err
	}
	all, err := count(cloud.Choice{All: true})
	if err != nil {
		return err
	}
	// 둘째는 이 폴더의 제품이고, 모르면 원격 저장소다. 둘 다 없으면 보이지 않는다.
	here := sessionProject()
	product := place.In(place.FolderOf(here), productsOf()).Product()
	var scope, name, second string // name은 cloud add에 주는 이름이다
	switch {
	case product != "":
		scope, name = "product:"+product, "product:"+product
	case cloud.Choosable(here.Scope):
		scope, name = here.Scope, "repo"
	}
	if scope != "" {
		n, err := count(cloud.Choice{Scopes: []string{scope}})
		if err != nil {
			return err
		}
		if product != "" {
			second = i18n.T("cli.cloud.pick.product", product, n)
		} else {
			second = i18n.T("cli.cloud.pick.repo", here.Label, n)
		}
	}
	for {
		keys.drop()
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.head"))
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.all", all))
		if second != "" {
			fmt.Fprintln(a.stdout, second)
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.later"))
		fmt.Fprint(a.stdout, i18n.T("cli.cloud.pick.ask"))
		answer, ok := keys.next(ctx)
		if !ok {
			fmt.Fprintln(a.stdout)
		}
		switch answer = strings.TrimSpace(answer); {
		case answer == "" || answer == "3":
			fmt.Fprintln(a.stdout, choiceLine(cloud.Choice{}))
			return nil
		case answer == "1": // 되돌리기 어려워 한 번 더 묻는다
			keys.drop()
			fmt.Fprint(a.stdout, i18n.T("cli.cloud.pick.confirm_all", all))
			line, ok := keys.next(ctx)
			if !ok {
				fmt.Fprintln(a.stdout)
			}
			if yes := strings.ToLower(strings.TrimSpace(line)); yes != "y" && yes != "yes" {
				fmt.Fprintln(a.stdout, choiceLine(cloud.Choice{}))
				return nil
			}
			return a.keepThere(ctx, d, true, nil)
		case answer == "2" && second != "":
			return a.keepThere(ctx, d, false, []string{name})
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.pick.again"))
	}
}

// keepThere is cloud add followed by cloud push, without the question of the push: the person has just answered one.
// What was chosen is told once, by the push, and nothing says that the memories there are stay where they are.
func (a *app) keepThere(ctx context.Context, d cloud.Dir, all bool, names []string) error {
	if _, err := a.choose(d, true, all, false, names); err != nil {
		return err
	}
	err := a.cloudPush(ctx, d, true, false, false)
	if err != nil {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.pick.not_moved"))
	}
	return err
}

func (a *app) cloudSync(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
	defer cancel()
	d := cloudDir()
	drained, listed := d.Drain(ctx, 0) // 보내기가 먼저다: 받기가 보낸 것까지 가져온다. 다른 프로세스가 보내고 있으면 맡긴다
	if errors.Is(listed, cloud.ErrBusy) {
		listed = nil
	}
	did, err := d.Sync(ctx, cloudAskWait)
	if errors.Is(err, cloud.ErrBusy) {
		return i18n.Errorf("cli.cloud.err.busy")
	}
	// 받기가 실패해도 보낸 것과 남은 것은 말한다.
	left, lerr := d.Unsent()
	if drained.Sent+left.Waiting+left.Refused > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.sent", drained.Sent, andLeft(left)))
	}
	if err := errors.Join(err, listed, lerr); err != nil {
		return err
	}
	if left.Waiting > 0 {
		if line := unsentWhy(d); line != "" {
			fmt.Fprintln(a.stdout, line)
		}
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.synced", did.Changes))
	return nil
}

// unsentWhy is the line of why writes still wait after a sync that reached the server, "" when it is not known.
func unsentWhy(d cloud.Dir) string {
	if d.ReadOnly() {
		choice, _ := d.Choice() // 못 읽으면 고른 것이 없는 글이다
		return readOnlyLine(choice)
	}
	reach, err := d.Reached()
	if err != nil {
		return ""
	}
	if line := awayLine(reach); line != "" {
		return line
	}
	return lineWhy(d)
}

// lineWhy is the line of what the server said of the first write that waits, "" when it said nothing of any.
func lineWhy(d cloud.Dir) string {
	list, _ := d.UnsentWrites()
	for _, u := range list {
		if !u.Refused && u.Why != "" {
			return i18n.T("cli.cloud.waiting.why_waiting", plainWhy(u.Why))
		}
	}
	return ""
}

// awayLine says that the server does not take writes, or else that it cannot be reached; "" when neither was found.
func awayLine(r cloud.Reach) string {
	switch {
	case r.NoWrites: // 받기는 되고 있다: 닿지 않는 것이 아니다
		return i18n.T("cli.cloud.status.no_writes")
	case !r.Away:
		return ""
	case r.LastReached == 0:
		return i18n.T("cli.cloud.status.away_never")
	}
	return i18n.T("cli.cloud.status.away", clockOf(r.LastReached))
}

// plainWhy is why, as a line of the list has it, with an error of the network in it put in plain words. 0.30.0까지의 줄에는 날것이 적혀
// 있다. 그 뒤의 줄은 적을 때 이미 쉬운 말이다(internal/cloud의 plain).
func plainWhy(why string) string {
	plain := ""
	switch {
	case slices.ContainsFunc([]string{"EOF", "connection reset by peer", "broken pipe", "server closed idle connection"}, func(raw string) bool { return strings.HasSuffix(why, raw) }):
		plain = i18n.T("cloud.why.cut")
	case strings.Contains(why, "context deadline exceeded"), strings.HasSuffix(why, "i/o timeout"):
		plain = i18n.T("cloud.why.slow")
	default:
		return why
	}
	if said, _, ok := strings.Cut(why, ": "); ok { // 앞은 우리의 글이고 뒤는 주소까지 든 날것이다
		return said + ": " + plain
	}
	return plain
}

// cmdDisconnect ends the connection: the token at the server, and the connection and the replica here. Writes that the
// server does not have stop it, unless they are kept (--keep) or thrown away (--drop --unsent).
func cmdDisconnect(a *app, args []string) error {
	fs := a.flags("disconnect")
	keep := fs.Bool("keep", false, i18n.T("flag.disconnect.keep"))
	drop := fs.Bool("drop", false, i18n.T("flag.disconnect.drop"))
	unsent := fs.Bool("unsent", false, i18n.T("flag.disconnect.unsent"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || *keep && *drop || *unsent && !*drop {
		return errUsage
	}
	d := cloudDir()
	acc, err := connected(d)
	if err != nil {
		return err
	}
	if !*unsent { // 버리겠다고 하지 않았으면 먼저 보낸다. 못 보낸 것은 아래에서 센다
		ctx, cancel := context.WithTimeout(context.Background(), cloudAskWait)
		_, _ = d.Drain(ctx, 0)
		cancel()
	}
	if !*keep && !*unsent {
		left, err := d.Unsent()
		if err != nil {
			return err
		}
		if left.Waiting+left.Refused > 0 {
			return &cloud.UnsentError{Counts: left}
		}
		if !*drop && stdinIsTerminal(a.stdin) {
			fmt.Fprint(a.stdout, i18n.T("cli.cloud.ask_keep"))
			*keep = saidYes(a.stdin)
		}
	}
	if *keep { // 실패하면 아직 연결되어 있어 다시 할 수 있다
		err = a.cloudKeep(d)
	} else {
		eraseMovedNow() // 보내면서 받은 지움까지
		err = d.Leave(*unsent, nil)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloudAskWait)
	defer cancel()
	// 끊은 다음이다: 끊지 못한 연결의 토큰은 살려 둔다. 끊었다고 들을 때까지는 토큰도 적어 두어, 다음에 연결하기 전에 끊는다.
	before := cloud.Before{URL: acc.URL, Device: acc.Device, Token: acc.Token}
	_ = d.KeepBefore(before)
	rerr := acc.Client().Revoke(ctx, acc.Device)
	if rerr == nil || errors.Is(rerr, cloud.ErrUnauthorized) {
		before.Token = ""
		_ = d.KeepBefore(before)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.disconnected", acc.URL))
	if errors.Is(rerr, cloud.ErrMisdirected) { // 끊은 뒤라 주소를 옮기라는 말은 뺀다
		rerr = cloud.ErrMisdirected
	}
	if rerr != nil && !errors.Is(rerr, cloud.ErrUnauthorized) {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.token_left", acc.Device, rerr))
	}
	return nil
}

// endBefore is the device this computer was before it disconnected, "" when it was none. What the server was not told of then, it
// is told now: a connection that has not ended is not gone on with.
func endBefore(ctx context.Context, d cloud.Dir) string {
	before := d.Before()
	if before.Token != "" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = (cloud.Client{URL: before.URL, Token: before.Token}).Revoke(ctx, before.Device)
	}
	return before.Device
}

// unsentKept adds to err, a refusal to change the connection, how the writes not on the server can be kept or thrown away.
func unsentKept(d cloud.Dir, err error) error {
	left, lerr := d.Unsent()
	if lerr != nil || left.Waiting+left.Refused == 0 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, i18n.T("cli.cloud.unsent_kept", left.Words()))
}

func connected(d cloud.Dir) (cloud.Account, error) {
	acc, ok, err := d.Account()
	if err == nil && !ok {
		err = i18n.Errorf("cli.cloud.err.not_connected")
	}
	return acc, err
}

func saidYes(in io.Reader) bool {
	line, _ := bufio.NewReader(in).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

// cloudKeep copies the cloud's memories, with the writes not on the server, into this device's and ends the connection.
func (a *app) cloudKeep(d cloud.Dir) error {
	ctx, cancel := context.WithTimeout(context.Background(), cloudAskWait)
	defer cancel()
	if _, err := d.Sync(ctx, cloudAskWait); err != nil { // 서버가 없어졌어도 가진 것은 옮긴다
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.keep_stale", clockOf(d.State().OK), err))
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	copied, err := s.Snapshot(paths().Backups(), "before-keep")
	if err != nil {
		return err
	}
	var got cloud.Kept
	err = d.Leave(false, func() (err error) {
		if got, err = d.Keep(s); err != nil {
			return err
		}
		// 목록이 없어지기 전에 적는다: 적지 못하면 끊지 않는다.
		file, err := writeUnsent(got.Left, time.Now())
		if err == nil {
			a.tellKept(got, copied, file)
		}
		return err
	})
	return err
}

// leftKinds splits left into what writes wanted and the memories that were not copied because this computer holds other text.
func leftKinds(left []cloud.Left) (writes, copies []cloud.Left) {
	for _, l := range left {
		if l.Action == "copy" {
			copies = append(copies, l)
		} else {
			writes = append(writes, l)
		}
	}
	return writes, copies
}

// unsentDir is where writeUnsent writes (tests change it).
var unsentDir = func() string { return paths().Backups() }

// writeUnsent writes what did not get into this computer's memories as a file for the person, over no other one, and
// gives its path; "" when there is nothing.
func writeUnsent(left []cloud.Left, now time.Time) (path string, err error) {
	if len(left) == 0 {
		return "", nil
	}
	var b strings.Builder
	writes, copies := leftKinds(left)
	if len(writes) > 0 {
		fmt.Fprintf(&b, "# %s\n", i18n.T("cli.cloud.left.head"))
	}
	for i, l := range append(writes, copies...) {
		if i == len(writes) {
			fmt.Fprintf(&b, "%s# %s\n", strings.Repeat("\n", min(i, 1)), i18n.T("cli.cloud.left.other_head"))
		}
		fmt.Fprintf(&b, "\n## %s\n\n- %s\n- %s\n", cmp.Or(oneLine(l.Title, 100), "-"),
			i18n.T("cli.cloud.left.action", actionName(l.Action)), i18n.T("cli.cloud.left.at", clockOf(l.At)))
		if l.Why != "" {
			fmt.Fprintf(&b, "- %s\n", i18n.T("cli.cloud.left.why", oneLine(l.Why, 200)))
		}
		for _, w := range l.Wants {
			fmt.Fprintf(&b, "- %s\n", wantText(l, w))
		}
		if l.Body != "" {
			fmt.Fprintf(&b, "\n%s\n", l.Body)
		}
	}
	dir := unsentDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := "unsent-" + now.Format("20060102-150405")
	var f *os.File
	for i := 1; ; i++ {
		path = filepath.Join(dir, name+".md")
		if i > 1 {
			path = filepath.Join(dir, fmt.Sprintf("%s-%d.md", name, i))
		}
		if f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); !errors.Is(err, os.ErrExist) {
			break
		}
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(b.String())
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// wantText says one thing of a write that did not get into this computer's memories.
func wantText(l cloud.Left, w cloud.Want) string {
	value := cmp.Or(oneLine(w.Value, 200), "-")
	mine, other := oneLine(l.Title, 100), oneLine(w.Title, 100)
	switch w.What {
	case "replacedBy":
		return i18n.T("cli.cloud.want.replaced", mine, l.Memory, other, w.Memory)
	case "link":
		return i18n.T("cli.cloud.want.link", mine, l.Memory, other, w.Memory)
	case "unlink":
		return i18n.T("cli.cloud.want.unlink", mine, l.Memory, other, w.Memory)
	case "title":
		return i18n.T("cli.cloud.want.title", value)
	case "state":
		return i18n.T("cli.cloud.want.state", stateName(w.Value))
	case "kind":
		return i18n.T("cli.cloud.want.kind", kindName(w.Value))
	case "place":
		return i18n.T("cli.cloud.want.place", value)
	case "topic":
		return i18n.T("cli.cloud.want.topic", value)
	case "retention":
		switch w.Value {
		case memory.RetentionVolatile:
			return i18n.T("cli.cloud.want.volatile")
		case memory.RetentionDurable:
			return i18n.T("cli.cloud.want.durable")
		}
		return i18n.T("cli.cloud.want.normal")
	case "pin":
		return i18n.T("cli.cloud.want.pin")
	case "unpin":
		return i18n.T("cli.cloud.want.unpin")
	case "reviewDays":
		return i18n.T("cli.cloud.want.review_days", value)
	case "reviewDue":
		return i18n.T("cli.cloud.want.review_due", value)
	case "expiresAt":
		return i18n.T("cli.cloud.want.expires", value)
	case "staleReason":
		if w.Value == "" {
			return i18n.T("cli.cloud.want.not_stale")
		}
		return i18n.T("cli.cloud.want.stale", value)
	case "reviewed":
		return i18n.T("cli.cloud.want.reviewed")
	case "tag+":
		return i18n.T("cli.cloud.want.tag_add", value)
	case "tag-":
		return i18n.T("cli.cloud.want.tag_remove", value)
	case "alias+":
		return i18n.T("cli.cloud.want.alias_add", value)
	case "alias-":
		return i18n.T("cli.cloud.want.alias_remove", value)
	case "tool+":
		return i18n.T("cli.cloud.want.tool_add", value)
	case "tool-":
		return i18n.T("cli.cloud.want.tool_remove", value)
	case "tags":
		return i18n.T("cli.cloud.want.tags", value)
	case "aliases":
		return i18n.T("cli.cloud.want.aliases", value)
	case "tools":
		return i18n.T("cli.cloud.want.tools", value)
	case "revert":
		return i18n.T("cli.cloud.want.revert")
	case "otherText":
		return i18n.T("cli.cloud.want.other_text", l.Memory)
	}
	return w.What + " " + value
}

func (a *app) tellKept(got cloud.Kept, copied, file string) {
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.kept", len(got.Kept), copied))
	if len(got.Skipped) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.kept_skipped", strings.Join(got.Skipped, ", ")))
	}
	if got.Elsewhere > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.kept_elsewhere", got.Elsewhere))
	}
	if len(got.Unpinned) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.kept_unpinned", strings.Join(got.Unpinned, ", ")))
	}
	writes, copies := leftKinds(got.Left)
	tell := func(head string, left []cloud.Left) {
		if len(left) == 0 {
			return
		}
		fmt.Fprintln(a.stdout, head)
		for _, l := range left {
			fmt.Fprintf(a.stdout, "- %s %s\n", actionName(l.Action), titled(l.Title))
		}
	}
	tell(i18n.T("cli.cloud.kept_left", len(writes), file), writes)
	tell(i18n.T("cli.cloud.kept_other", len(copies), file), copies)
}

// cloudCopy opens the replica, brought up to date when the server answers.
func (a *app) cloudCopy() (*memory.Store, error) {
	d := cloudDir()
	if _, err := connected(d); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloudAskWait)
	defer cancel()
	if _, err := d.Sync(ctx, cloudAskWait); err != nil {
		fmt.Fprintln(a.stderr, i18n.T("cli.cloud.keep_stale", clockOf(d.State().OK), err))
	}
	s, info, err := d.OpenView()
	if err == nil && info.State != memory.SchemaOK {
		s.Close()
		err = memory.ErrReplicaSchema
	}
	return s, err
}

// mustWrite ends a command that only a writing connection may run. One known to be read only is asked again first: the
// person may have changed it since. A person waits for the command, so it waits as long as for any answer.
func mustWrite(ctx context.Context, d cloud.Dir) error {
	ctx, cancel := context.WithTimeout(ctx, cloudAskWait)
	defer cancel()
	readOnly, err := d.StillReadOnly(ctx)
	if err == nil && readOnly {
		err = mcpserver.ErrReadOnly
	}
	return err
}

// cloudPush moves the memories of what the person chose, saved before the choice, to the server.
func (a *app) cloudPush(ctx context.Context, d cloud.Dir, yes, dry, asJSON bool) error {
	if _, err := connected(d); err != nil {
		return err
	}
	if err := mustWrite(ctx, d); err != nil {
		return err
	}
	waiting := 0 // 먼저 보냈어야 하는데 남은 저장
	var why, unsent error
	if !dry { // 기다리는 것을 먼저 보낸다: 옮기기는 서버의 것을 보고 이 기기에서 지운다
		drained, err := d.Drain(ctx, cloudAskWait)
		if err != nil {
			return err
		}
		left, err := d.Unsent()
		if err != nil {
			return err
		}
		if waiting, why = left.Waiting, cmp.Or(drained.Away, drained.Why, cloud.ErrNotSent); waiting > 0 {
			if unsent = i18n.Errorf("cli.cloud.push.unsent", waiting, why); drained.Away != nil {
				return unsent
			}
		}
	}
	choice, err := d.Choice()
	if err != nil {
		return err
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	list, read, err := choice.ToPush(s)
	if err != nil {
		return err
	}
	var behind map[string]bool
	if unsent != nil {
		behind, err = d.PushBehind(list)
		if errors.Is(err, cloud.ErrPushBehind) || err == nil && len(behind) == len(list) { // 옮겨도 되는 것을 가를 수 없거나 없다
			return unsent
		}
		if err != nil {
			return err
		}
	}
	told := a.stdout
	if asJSON {
		told = a.stderr
	}
	fmt.Fprintln(told, choiceLine(choice))
	fmt.Fprintln(told, i18n.T("cli.cloud.push.plan", len(list)-len(behind)))
	if unsent != nil {
		fmt.Fprintln(told, i18n.T("cli.cloud.push.behind", waiting, plainWhy(why.Error()), len(behind)))
	}
	if len(list) == 0 || dry {
		for _, m := range list {
			if !cloud.Clean(m) {
				fmt.Fprintln(told, stayedLine(m, cloud.PushSecret))
				continue
			}
			fmt.Fprintln(told, i18n.T("cli.cloud.push.item", m.ID, place.AppliesTo(m.Scope), oneLine(m.Title, 80)))
		}
		if asJSON {
			return a.json(cloud.Pushed{Moved: []string{}})
		}
		return nil
	}
	if !yes {
		if !stdinIsTerminal(a.stdin) {
			fmt.Fprintln(a.stderr, i18n.T("cli.cloud.push.need_yes"))
			return exitCode(1)
		}
		fmt.Fprint(told, i18n.T("cli.cloud.push.ask"))
		if !saidYes(a.stdin) {
			return nil
		}
	}
	copied, err := s.Snapshot(paths().Backups(), "before-push")
	if err != nil {
		return err
	}
	fmt.Fprintln(told, i18n.T("cli.cloud.push.copied", copied))
	ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
	defer cancel()
	got, err := d.Push(ctx, s, list, read)
	if errors.Is(err, mcpserver.ErrReadOnly) || errors.Is(err, cloud.ErrPushCut) || errors.Is(err, cloud.ErrPushFull) || errors.Is(err, cloud.ErrNoRoom) { // 곧바로 다시 실행해도 되지 않는다
		return err
	}
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("cli.cloud.push.stopped"), err)
	}
	if asJSON {
		return a.json(got)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.push.done", len(got.Moved), len(got.Stayed), got.Linked))
	for _, m := range list {
		if why := got.Stayed[m.ID]; why != "" {
			fmt.Fprintln(a.stdout, stayedLine(m, why))
		}
	}
	if len(got.Erased) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.push.erased", len(got.Erased), strings.Join(got.Erased, " ")))
	}
	if got.Unlinked > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.push.unlinked", got.Unlinked, copied))
	}
	if len(got.Unpinned) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.unpinned", strings.Join(got.Unpinned, ", ")))
	}
	return nil
}

// stayedLine says that m stays on this device for the reason code, and of one that may not leave it (cloud.Clean) where that is.
func stayedLine(m memory.Memory, code string) string {
	why := stayedWhy(code)
	if code == cloud.PushSecret {
		var in []string
		for _, part := range cloud.Unclean(m) {
			in = append(in, partName(part))
		}
		if len(in) > 0 {
			why += " (" + strings.Join(in, ", ") + ")"
		}
	}
	return i18n.T("cli.cloud.push.stayed", m.ID, oneLine(memory.MaskSecrets(m.Title), 80), why)
}

func partName(part string) string {
	switch part {
	case cloud.PartTitle:
		return i18n.T("cli.cloud.push.part.title")
	case cloud.PartBody:
		return i18n.T("cli.cloud.push.part.body")
	case cloud.PartTopic:
		return i18n.T("cli.cloud.push.part.topic")
	case cloud.PartTags:
		return i18n.T("cli.cloud.push.part.tags")
	case cloud.PartAliases:
		return i18n.T("cli.cloud.push.part.aliases")
	case cloud.PartScope:
		return i18n.T("cli.cloud.push.part.scope")
	}
	return i18n.T("cli.cloud.push.part.sources")
}

func stayedWhy(code string) string {
	switch code {
	case cloud.PushSecret, cloudapi.ImportRefused:
		return i18n.T("cli.cloud.push.why.refused")
	case cloud.PushDiffers:
		return i18n.T("cli.cloud.push.why.differs")
	case cloud.PushElsewhere:
		return i18n.T("cli.cloud.push.why.elsewhere")
	case memory.ImportDuplicate:
		return i18n.T("cli.cloud.push.why.duplicate")
	case memory.ImportForgotten:
		return i18n.T("cli.cloud.push.why.forgotten")
	case cloud.PushWaits:
		return i18n.T("cli.cloud.push.why.waits")
	case cloud.PushChanged:
		return i18n.T("cli.cloud.push.why.changed")
	case cloud.PushMissing:
		return i18n.T("cli.cloud.push.why.missing")
	case memory.ImportInvalid:
		return i18n.T("cli.cloud.push.why.invalid")
	}
	return code
}

type cloudStatus struct {
	Connected bool   `json:"connected"`
	URL       string `json:"url,omitempty"`
	Device    string `json:"device,omitempty"`
	Name      string `json:"name,omitempty"`
	Memories  int    `json:"memories"`
	SyncedAt  int64  `json:"syncedAt,omitempty"`
	TriedAt   int64  `json:"triedAt,omitempty"`
	Problem   string `json:"problem,omitempty"`
	// Choice is what goes to the server; nothing else leaves this device.
	Choice cloud.Choice `json:"choice"`
	// Access is what the connection may do (cloudapi.AccessRead or AccessWrite), empty when the server refused it, and Unpushed how many current memories
	// of this device are of what was chosen: those saved while it could only read, or before the choice. Unpushable are those of
	// Unpushed that a push leaves here as they are, and UnpushableWhy counts them by the reason (cloud.Dir.Stays).
	Access        string         `json:"access,omitempty"`
	Unpushed      int            `json:"unpushed,omitempty"`
	Unpushable    int            `json:"unpushable,omitempty"`
	UnpushableWhy map[string]int `json:"unpushableWhy,omitempty"`
	// The writes of this device that are not on the server (cloud.Reach), and the memories of the account with two texts.
	Away        bool  `json:"away,omitempty"`
	LastReached int64 `json:"lastReached,omitempty"`
	Waiting     int   `json:"waiting,omitempty"`
	Refused     int   `json:"refused,omitempty"`
	Split       int   `json:"split,omitempty"`
	NoWrites    bool  `json:"noWrites,omitempty"`
}

// choose adds to or takes from what new memories go to the server, and gives what is chosen then. With nothing named it
// is the repository of this folder. Only a connection that may write can add.
func (a *app) choose(d cloud.Dir, add, all, personal bool, names []string) (cloud.Choice, error) {
	if _, err := connected(d); err != nil {
		return cloud.Choice{}, err
	}
	if add {
		if err := mustWrite(context.Background(), d); err != nil {
			return cloud.Choice{}, err
		}
	}
	if len(names) == 0 && !all && !personal {
		names = []string{"repo"}
	}
	var scopes []string
	for _, name := range names {
		scope, ok := place.ScopeOf(name)
		if name == "repo" {
			scope, ok = sessionProject().Scope, true
		}
		if !ok || add && !cloud.Choosable(scope) {
			return cloud.Choice{}, fmt.Errorf("%w: %s", cloud.ErrScope, name)
		}
		if name := place.ProductOf(scope); add && name != "" {
			if _, known := productsOf()[name]; !known {
				fmt.Fprintln(a.stderr, i18n.T("cli.cloud.unknown_product", name))
			}
		}
		scopes = append(scopes, scope)
	}
	return d.Choose(func(c *cloud.Choice) error {
		if all {
			c.All = add
		}
		if personal {
			c.Personal = add
		}
		if add {
			c.Scopes = append(c.Scopes, scopes...)
		} else {
			c.Scopes = slices.DeleteFunc(c.Scopes, func(s string) bool { return slices.Contains(scopes, s) })
		}
		return nil
	})
}

// cloudChoose is choose, said to the person.
func (a *app) cloudChoose(d cloud.Dir, add, all, personal bool, names []string, asJSON bool) error {
	c, err := a.choose(d, add, all, personal, names)
	if err != nil {
		return err
	}
	if asJSON {
		return a.json(c)
	}
	ask, end := context.WithTimeout(context.Background(), cloud.AskWait)
	defer end()
	if readOnly, _ := d.StillReadOnly(ask); readOnly { // 빼기만 여기 온다
		fmt.Fprintln(a.stdout, readOnlyLine(c))
		return nil
	}
	fmt.Fprintln(a.stdout, choiceLine(c))
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.choice.from_now"))
	return nil
}

// readOnlyLine says that the connection only reads, and that c is kept when something was chosen.
func readOnlyLine(c cloud.Choice) string {
	if c.All || c.Personal || len(c.Scopes) > 0 {
		return i18n.T("cli.cloud.status.access_read_chosen")
	}
	return i18n.T("cli.cloud.status.access_read")
}

// choiceLine says in one line what goes to the server.
func choiceLine(c cloud.Choice) string {
	if c.All {
		return i18n.T("cli.cloud.choice.all")
	}
	var what []string
	if c.Personal {
		what = append(what, i18n.T("cli.cloud.choice.personal"))
	}
	for _, s := range c.Scopes {
		what = append(what, place.AppliesTo(s))
	}
	if len(what) == 0 {
		return i18n.T("cli.cloud.choice.none")
	}
	return i18n.T("cli.cloud.choice.some", strings.Join(what, ", "))
}

// cmdCloud shows the connection, syncs now, and manages the account's devices.
func cmdCloud(a *app, args []string) error {
	fs := a.flags("cloud")
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	all := fs.Bool("all", false, i18n.T("flag.cloud.all"))
	personal := fs.Bool("personal", false, i18n.T("flag.cloud.personal"))
	yes := fs.Bool("yes", false, i18n.T("flag.cloud.yes"))
	dry := fs.Bool("dry-run", false, i18n.T("flag.cloud.dry_run"))
	auto := fs.Bool("auto", false, i18n.T("flag.cloud.auto"))
	readOnly := fs.Bool("read-only", false, i18n.T("flag.cloud.read_only"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"status"}
	}
	d := cloudDir()
	ctx, cancel := signalContext()
	defer cancel()
	ask, end := context.WithTimeout(ctx, cloudAskWait)
	defer end()
	switch what := strings.Join(pos[:min(2, len(pos))], " "); {
	case *readOnly && what != "code":
		return errUsage
	case pos[0] == "waiting" && !*all && !*personal:
		return a.cloudWaiting(ctx, d, pos[1:], *asJSON)
	case pos[0] == "add" || pos[0] == "remove":
		return a.cloudChoose(d, pos[0] == "add", *all, *personal, pos[1:], *asJSON)
	case *all || *personal:
		return errUsage
	case what == "push":
		return a.cloudPush(ctx, d, *yes, *dry, *asJSON)
	case what == "status":
		return a.cloudStatus(d, *asJSON)
	case what == "sync" && *auto: // 훅이 띄운 것: 아무도 보지 않는다. 결과는 state.json에 남는다
		ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
		defer cancel()
		_, _ = d.DrainUnasked(ctx, 0)
		_, _ = d.Sync(ctx, 0)
		return nil
	case what == "sync":
		if _, err := connected(d); err != nil {
			return err
		}
		return a.cloudSync(ctx)
	case what == "code":
		acc, err := connected(d)
		if err != nil {
			return err
		}
		if err := mustWrite(ctx, d); err != nil {
			return err
		}
		access := ""
		if *readOnly {
			access = cloudapi.AccessRead
		}
		out, err := d.Client(acc).NewAccessCode(ask, access)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(out)
		}
		line := i18n.T("cli.cloud.code", acc.URL, out.Code, clockOf(out.ExpiresAt))
		if *readOnly {
			line = i18n.T("cli.cloud.code_read_only", acc.URL, out.Code, clockOf(out.ExpiresAt))
		}
		fmt.Fprintln(a.stdout, line)
		return nil
	case what == "devices":
		acc, err := connected(d)
		if err != nil {
			return err
		}
		ds, err := d.Client(acc).Devices(ask)
		if errors.Is(err, mcpserver.ErrReadOnly) { // 바꾸려던 것이 아니다
			return i18n.Errorf("cli.cloud.err.read_only_devices")
		}
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(ds)
		}
		for _, v := range ds {
			what := deviceColumns(v)
			line := i18n.T("cli.cloud.device", v.ID, what, clockOf(v.UsedAt))
			switch {
			case v.RevokedAt != 0:
				line = i18n.T("cli.cloud.device_revoked", v.ID, what, clockOf(v.UsedAt))
			case v.ID == acc.Device:
				line = i18n.T("cli.cloud.device_this", v.ID, what, clockOf(v.UsedAt))
			}
			fmt.Fprintln(a.stdout, line)
		}
		return nil
	case what == "devices revoke" && len(pos) == 3:
		acc, err := connected(d)
		if err != nil {
			return err
		}
		if pos[2] == acc.Device {
			return i18n.Errorf("cli.cloud.err.this_device")
		}
		if err := d.Client(acc).Revoke(ask, pos[2]); err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.revoked", pos[2]))
		return nil
	}
	return errUsage
}

// cloudWaiting lists the writes of this device that are not on the server, shows one, or has the refused ones sent again.
func (a *app) cloudWaiting(ctx context.Context, d cloud.Dir, args []string, asJSON bool) error {
	if _, err := connected(d); err != nil {
		return err
	}
	if len(args) > 1 {
		return errUsage
	}
	if len(args) == 1 && args[0] == "retry" {
		return a.cloudRetry(ctx, d, asJSON)
	}
	list, err := d.UnsentWrites()
	if err != nil {
		return err
	}
	if len(args) == 1 {
		n, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return errUsage
		}
		i := slices.IndexFunc(list, func(u cloud.Unsent) bool { return u.Number == n })
		if i < 0 {
			return i18n.Errorf("cli.cloud.waiting.none_numbered", n)
		}
		if asJSON {
			return a.json(list[i])
		}
		u := list[i]
		fmt.Fprintln(a.stdout, unsentLine(u))
		if u.Body != "" {
			fmt.Fprintln(a.stdout, u.Body)
		}
		for _, it := range u.Items {
			fmt.Fprintln(a.stdout, strings.TrimSpace(fmt.Sprintf("- %s %s", actionName(it.Kind), cmp.Or(titled(it.Title), it.Memory))))
			if it.Body != "" {
				fmt.Fprintln(a.stdout, it.Body)
			}
		}
		if u.Why != "" {
			line := i18n.T("cli.cloud.waiting.why_waiting", plainWhy(u.Why))
			if u.Refused {
				line = i18n.T("cli.cloud.waiting.why", u.Why)
			}
			fmt.Fprintln(a.stdout, line)
		}
		return nil
	}
	if asJSON {
		if list == nil {
			list = []cloud.Unsent{}
		}
		return a.json(list)
	}
	if len(list) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.waiting.empty"))
	}
	for _, u := range list {
		fmt.Fprintln(a.stdout, unsentLine(u))
	}
	return nil
}

func unsentLine(u cloud.Unsent) string {
	state := i18n.T("cli.cloud.waiting.state.waiting")
	if u.Refused {
		state = i18n.T("cli.cloud.waiting.state.refused")
	}
	return fmt.Sprintf("%d  %s  %s  %s %s", u.Number, clockOf(u.At), state, actionName(u.Action), unsentTitle(u))
}

// unsentTitle is the title of a write, and how many more items than that one a report of the cleanup holds.
func unsentTitle(u cloud.Unsent) string {
	if len(u.Items) < 2 {
		return titled(u.Title)
	}
	return strings.TrimSpace(titled(u.Title) + " " + i18n.T("cli.cloud.waiting.more", len(u.Items)-1))
}

// actionName is what a person reads of cloud.Unsent.Action and of cloud.UnsentItem.Kind.
func actionName(action string) string {
	switch action {
	case "save", memory.LearnAdd:
		return i18n.T("cli.cloud.waiting.action.save")
	case "edit":
		return i18n.T("cli.cloud.waiting.action.edit")
	case "remove":
		return i18n.T("cli.cloud.waiting.action.remove")
	case "restore":
		return i18n.T("cli.cloud.waiting.action.restore")
	case "pin":
		return i18n.T("cli.cloud.waiting.action.pin")
	case "unpin":
		return i18n.T("cli.cloud.waiting.action.unpin")
	case "reviewed":
		return i18n.T("cli.cloud.waiting.action.reviewed")
	case "link":
		return i18n.T("cli.cloud.waiting.action.link")
	case "revert":
		return i18n.T("cli.cloud.waiting.action.revert")
	case "learn":
		return i18n.T("cli.cloud.waiting.action.learn")
	case memory.LearnSupersede:
		return i18n.T("cli.cloud.waiting.action.supersede")
	case memory.LearnMerge:
		return i18n.T("cli.cloud.waiting.action.merge")
	case memory.LearnTopic:
		return i18n.T("cli.cloud.waiting.action.topic")
	case memory.LearnResolve:
		return i18n.T("cli.cloud.waiting.action.resolve")
	case "copy":
		return i18n.T("cli.cloud.left.copy")
	}
	return action
}

func (a *app) cloudRetry(ctx context.Context, d cloud.Dir, asJSON bool) error {
	retried, stays, err := d.RetryRefused()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cloudSyncWait)
	defer cancel()
	drained, err := d.Drain(ctx, cloudAskWait)
	if err != nil {
		return err
	}
	_, _ = d.Sync(ctx, cloudAskWait) // 보낸 것이 읽히게 한다. 못 받아도 보낸 결과는 말한다
	left, err := d.Unsent()
	if err != nil {
		return err
	}
	if asJSON {
		return a.json(map[string]any{"retried": retried, "stays": stays, "sent": drained.Sent, "waiting": left.Waiting, "refused": left.Refused})
	}
	if len(retried)+len(stays) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.waiting.nothing_refused"))
	}
	for _, u := range retried {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.waiting.retried", u.Number, titled(u.Title)))
	}
	for _, u := range stays {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.waiting.stays", u.Number, titled(u.Title)))
	}
	if len(retried) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.sent", drained.Sent, andLeft(left)))
	}
	return nil
}

// deviceColumns are the name of v and, as far as the server says them, what it is and what it may do.
func deviceColumns(v cloud.Device) string {
	out := v.Name
	switch v.Kind {
	case "":
	case "app":
		out += "  " + i18n.T("cli.cloud.kind.app")
	default:
		out += "  " + i18n.T("cli.cloud.kind.device")
	}
	switch v.Access {
	case "":
	case cloudapi.AccessWrite:
		out += "  " + i18n.T("cli.cloud.access.write")
	default:
		out += "  " + i18n.T("cli.cloud.access.read")
	}
	return out
}

func clockOf(ms int64) string { return time.UnixMilli(ms).Local().Format("2006-01-02 15:04") }

func (a *app) cloudStatus(d cloud.Dir, asJSON bool) error {
	acc, ok, err := d.Account()
	if err != nil {
		return err
	}
	st := d.State()
	out := cloudStatus{Connected: ok, URL: acc.URL, Device: acc.Device, Name: acc.Name, SyncedAt: st.OK, TriedAt: st.At, Problem: st.Error}
	if out.Choice, err = d.Choice(); err != nil {
		return err
	}
	reach, err := d.Reached()
	if err != nil {
		return err
	}
	out.Away, out.LastReached, out.NoWrites = reach.Away, reach.LastReached, reach.NoWrites
	out.Waiting, out.Refused = reach.Counts.Waiting, reach.Counts.Refused
	if s, info, err := d.OpenView(); err == nil {
		if info.State == memory.SchemaOK {
			if out.Split, err = s.SplitCount(); err != nil {
				s.Close()
				return err
			}
		}
		s.Close()
	}
	// 보내지 못한 것은 따로 센다: 사본에 있는 것만 본다.
	if s, info, err := memory.OpenRead(d.DB()); err == nil {
		if info.State == memory.SchemaOK {
			list, err := s.List(memory.StateCurrent)
			if err != nil {
				s.Close()
				return err
			}
			out.Memories = len(list)
		}
		s.Close()
	}
	readOnly := d.ReadOnly()
	refused := st.Error == cloud.ProblemUnauthorized // 거절된 연결의 권한은 말할 것이 없다
	if ok {
		switch {
		case refused:
		case readOnly:
			out.Access = cloudapi.AccessRead
		default:
			out.Access = cloudapi.AccessWrite
		}
		if out.Unpushed, out.UnpushableWhy, err = unpushed(d, out.Choice); err != nil {
			return err
		}
		for _, n := range out.UnpushableWhy {
			out.Unpushable += n
		}
	}
	if asJSON {
		return a.json(out)
	}
	if !ok {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.none"))
		return nil
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.connected", acc.URL, acc.Name, acc.Device))
	if !st.Received() {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.never"))
	} else {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.synced", out.Memories, clockOf(st.OK)))
	}
	switch {
	case refused:
	case readOnly: // 고른 것은 남아 있지만 지금 서버로 가는 것은 없다
		fmt.Fprintln(a.stdout, readOnlyLine(out.Choice))
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.access_write"))
		fmt.Fprintln(a.stdout, choiceLine(out.Choice))
	}
	movable, secret := out.Unpushed-out.Unpushable, out.UnpushableWhy[cloud.PushSecret]
	switch {
	case movable == 0:
	case readOnly:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.unpushed_read", movable))
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.unpushed", movable))
	}
	switch {
	case secret == 0:
	case readOnly, refused: // 미리 보기도 거절된다
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.unpushable", secret))
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.unpushable_how", secret))
	}
	for _, line := range stayedCounts(out.UnpushableWhy) {
		fmt.Fprintln(a.stdout, line)
	}
	if again := out.Unpushable - secret - out.UnpushableWhy[memory.ImportForgotten] - out.UnpushableWhy[cloud.PushElsewhere]; again > 0 && !readOnly && !refused {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.stayed_again"))
	}
	switch st.Error {
	case "":
	case cloud.ProblemUnauthorized, cloud.ProblemSchema:
		fmt.Fprintln(a.stdout, cloudProblem(st))
	case cloud.ProblemAddress: // 세션 시작에는 말하지 않는다(cloudProblem): 서버가 잠깐 잘못 켜진 것일 수 있다
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.failed", clockOf(st.At)))
		fmt.Fprintln(a.stdout, i18n.Errorf("cloud.err.misdirected_how", cloud.ErrMisdirected, acc.URL))
	default:
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.failed", clockOf(st.At)))
	}
	away := awayLine(reach)
	if away != "" {
		fmt.Fprintln(a.stdout, away)
	}
	if out.Waiting+out.Refused > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.unsent", cloud.Counts{Waiting: out.Waiting, Refused: out.Refused}.Words()))
	}
	if out.Waiting > 0 && away == "" && !readOnly && !refused { // 닿는데도 남았다: 까닭은 위에서 말하지 않았다
		if line := lineWhy(d); line != "" {
			fmt.Fprintln(a.stdout, line)
		}
	}
	if out.Split > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.cloud.status.split", out.Split))
	}
	return nil
}

// stayedCounts says how many memories the server's answer keeps on this device, a line for each reason of cloud.Dir.Stays.
func stayedCounts(why map[string]int) (out []string) {
	if n := why[memory.ImportDuplicate]; n > 0 {
		out = append(out, i18n.T("cli.cloud.status.stayed.duplicate", n))
	}
	if n := why[cloud.PushDiffers]; n > 0 {
		out = append(out, i18n.T("cli.cloud.status.stayed.differs", n))
	}
	if n := why[cloud.PushElsewhere]; n > 0 {
		out = append(out, i18n.T("cli.cloud.status.stayed.elsewhere", n))
	}
	if n := why[memory.ImportForgotten]; n > 0 {
		out = append(out, i18n.T("cli.cloud.status.stayed.forgotten", n))
	}
	if n := why[cloudapi.ImportRefused] + why[memory.ImportInvalid]; n > 0 {
		out = append(out, i18n.T("cli.cloud.status.stayed.refused", n))
	}
	return out
}

// unpushed is how many current memories of this device are of what c sends to the server, and by reason how many of them a push
// leaves here as they are.
func unpushed(d cloud.Dir, c cloud.Choice) (all int, never map[string]int, err error) {
	s, info, err := memory.OpenRead(paths().DB())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	defer s.Close()
	if info.State != memory.SchemaOK {
		return 0, nil, nil
	}
	list, err := s.List(memory.StateCurrent)
	if err != nil {
		return 0, nil, err
	}
	stays, err := d.Stays()
	if err != nil {
		return 0, nil, err
	}
	never = map[string]int{}
	for _, m := range list {
		if !c.Takes(m.Scope) {
			continue
		}
		if m, err = s.Get(m.ID); err != nil { // 목록에는 출처가 없다
			return 0, nil, err
		}
		all++
		if why := stays(m); why != "" {
			never[why]++
		}
	}
	return all, never, nil
}
