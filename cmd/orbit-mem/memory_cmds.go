package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	hooks "github.com/crispebble/orbit-mem/internal/hook" // 시험의 hook 도우미와 이름이 겹치지 않게
	"github.com/crispebble/orbit-mem/internal/hook/claudecode"
	"github.com/crispebble/orbit-mem/internal/hook/codex"
	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
	"github.com/crispebble/orbit-mem/internal/transcript"
	"github.com/crispebble/orbit-mem/internal/update"
	"github.com/crispebble/orbit-mem/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func paths() config.Paths { return config.Paths{Home: config.Home()} }

func loadConfig() (config.Config, error) { return config.Load(paths().Config()) }

// openStore opens this computer's memory database with the configured confirmation
// counts (A2). A configuration that does not load leaves the defaults.
func openStore() (*memory.Store, error) {
	s, err := memory.Open(paths().DB())
	if err != nil {
		return nil, err
	}
	eraseMoved(s)
	_ = s.EraseLeft()   // 못 하면 표시가 남아 다음에 한다
	s.LocalFiles = true // 이 컴퓨터의 기억이다: 원장과 출처의 경로는 여기 있는 파일이다
	if cfg, err := loadConfig(); err == nil {
		s.Policy = policyOf(cfg)
	}
	// 설정 파일을 쓸 때마다 다시 읽는다: 오래 사는 MCP 서버도 config set metrics를 따른다. 읽지 못하면 끔이다.
	s.Metrics = func() bool {
		cfg, err := loadConfig()
		return err == nil && cfg.Metrics
	}
	return s, nil
}

// eraseMoved blanks in own, this computer's store, what it still says of the memories that were deleted for good in the cloud
// (memory.Store.EraseBeside). What it cannot do now the next open does.
func eraseMoved(own *memory.Store) {
	replica, info, err := memory.OpenRead(cloudDir().DB())
	if err != nil { // 연결하지 않았으면 사본이 없다
		return
	}
	defer replica.Close()
	if info.State == memory.SchemaOK {
		_ = own.EraseBeside(replica)
	}
}

// eraseMovedNow is eraseMoved for a command that is about to end the connection: what the replica heard goes with it.
func eraseMovedNow() {
	own, info, err := memory.OpenWrite(paths().DB())
	if err != nil {
		return
	}
	defer own.Close()
	if info.State == memory.SchemaOK {
		eraseMoved(own)
		_ = own.EraseLeft()
	}
}

// policyOf is the write policy of the configuration (the repeated-correction count, A2).
func policyOf(cfg config.Config) memory.Policy {
	return memory.Policy{CorrectionSessions: cfg.CorrectionRepeatSessions}
}

// 통로마다 출처 등급의 상한(결정 D6): 조립 지점이 값으로 넣는다. 도메인은 호스트 이름을 모르고, 상한은
// actor(ORBIT_ACTOR·--actor)에서 끌어내지 않는다.
const (
	mcpTrustLimit   = memory.TrustAgent // MCP 서버: 호스트 AI
	hostTrustLimit  = memory.TrustAgent // host call·tool 별칭: 호스트 AI
	humanTrustLimit = memory.TrustOwner // 사람이 터미널에서 부르는 thin CLI
)

// actorOf is who writes through a command: the flag, else ORBIT_ACTOR, else def.
func actorOf(flag, def string) string {
	return mcpserver.ResolveActor(flag, os.Getenv("ORBIT_ACTOR"), def)
}

func cmdVersion(a *app, args []string) error {
	fmt.Fprintln(a.stdout, "orbit-mem "+version.Version)
	return nil
}

func sessionProject() project.Project {
	dir := os.Getenv("CLAUDE_PROJECT_DIR")
	if dir == "" {
		dir, _ = os.Getwd()
	}
	return project.Resolve(dir)
}

func cmdMCP(a *app, args []string) error {
	fs := a.flags("mcp")
	actor := fs.String("actor", "", i18n.T("flag.mcp.actor"))
	if _, err := parse(fs, args); err != nil {
		return err
	}
	// MCP 응답 글은 AI가 읽는다(화면 언어 대상이 아니다). 공유 오류(기억·제안)도 언어 설정과 무관하게 한국어로 낸다.
	i18n.Set(i18n.KO)
	if _, err := loadConfig(); err != nil {
		return err
	}
	p := sessionProject()
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, cancel := signalContext()
	defer cancel()
	// 서버는 오래 살고 저장의 답은 띄우기를 기다리지 않는다: 채우기를 띄우는 일은 따로 도는 고루틴이 한다.
	changes := newPackLauncher(packChanged(loadConfig))
	defer changes.close()
	resend := cloudDir().NewResender()
	defer resend.Close()
	resend.Wake()
	o := mcpOptions(p, actorOf(*actor, memory.ActorAI), changes.changed)
	o.Cloud = cloudSending(resend.Wake)
	srv := mcpserver.New(s, o)
	return srv.Run(ctx, &mcp.StdioTransport{})
}

// mcpOptions are the options of the MCP server for a session in p. Everything the settings say is read again on
// every call. changed is called after each write (mcpserver.Options.Changed).
func mcpOptions(p project.Project, actor string, changed func()) mcpserver.Options {
	// 호스트가 대화의 세션 id를 주면(Claude Code) 그 호스트의 대화다(D5): 저장 순간 대조가 실패하면 그 대화의 기록을 따라잡는다
	// (transcript.Reader가 /clear 뒤의 새 세션까지 따라간다). 세션 id가 없으면 호스트를 모르는 것이고 따라잡지 않는다.
	session, hostName := claudecode.MCPSession(os.Getenv), ""
	if session != "" {
		hostName = claudecode.Host
	}
	return mcpserver.Options{Project: p.Scope, ProjectLabel: p.Label, Dir: p.Dir, Git: p.Git, Temp: p.Temp, Top: p.Top, Version: version.Version,
		Actor: actor, TrustLimit: mcpTrustLimit, LoadProducts: func() (place.Map, error) {
			cfg, err := loadConfig()
			return cfg.Products, err
		}, LoadSaveNearMin: saveNearMinOf,
		// 찾기 질의의 조사 떼기(Q-2)도 찾을 때마다 설정을 다시 읽는다. 읽지 못하면 기본값(끔)이다.
		LoadFindStripParticles: findStripParticlesOf,
		LoadLearnPages:         learnPagesOf,
		// 저장의 세션(E-1): 호스트가 준 세션 id, 없으면 이 서버 실행 하나를 세션으로 본다(실행마다 새 id).
		// 한계: 그때 같은 대화에서 서버가 다시 뜨면 다른 세션으로 세어지고, 확정을 막는 것은 날 조건뿐이다.
		Session: firstNonEmpty(session, mcpserver.RunSessionPrefix+memory.NewID("")), Host: hostName, Transcript: transcript.Reader{},
		Meaning: packSearcher(loadConfig), Changed: changed, Cloud: cloudSpace}
}

// learnPagesOf is config autoLearnPages, read again on each call; a settings file that cannot be read leaves the default.
func learnPagesOf() int {
	cfg, err := loadConfig()
	if err != nil {
		return memory.DefaultLearnPages
	}
	return cfg.AutoLearnPages
}

// firstNonEmpty is the first of values that is not empty, or "".
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// hookAdapter is the adapter of a hook's --host: how that host's hook input becomes contract
// requests and how its context is printed. nil for a host with no hooks.
func hookAdapter(name string) hooks.Adapter {
	switch name {
	case claudecode.Host:
		return claudecode.New(os.Getenv)
	case codex.Host:
		return codex.New()
	}
	return nil
}

// cmdHook never fails the host: any problem, wrong arguments, a timeout, a locked or unreadable
// DB included, prints nothing to stdout and exits 0 (exit 2 would block a Claude Code prompt).
// It is the assembly point of the hooks: it picks the host's adapter and runs the hook's contract
// operations on the host port (session-start → context, compact·clear → reset first, prompt →
// recall, pre-tool → tool-context, subagent-start → context for a subagent, session-end →
// session-end). Each operation keeps its own time limit; the context is printed as soon as it is
// computed and its records follow within that limit.
func cmdHook(a *app, args []string) error {
	at := time.Now().UnixMilli() // 입력을 읽기 전에 찍는다
	fs := a.flags("hook")
	fs.SetOutput(io.Discard)
	hostName := fs.String("host", "claude", "claude | codex")
	pluginVersion := fs.String("plugin-version", "", "") // 플러그인 훅이 붙이는 플러그인 버전: 버전 안내 줄(시작 훅)과 정리 지시 가능 여부(모든 훅의 CleanupAgent)를 정한다
	pos, err := parse(fs, args)
	var ev hooks.Event
	ok := err == nil && len(pos) == 1
	if ok {
		ev, ok = hooks.ParseEvent(pos[0])
	}
	adapter := hookAdapter(*hostName)
	if !ok || adapter == nil {
		fmt.Fprintln(a.stderr, "orbit-mem hook: "+i18n.T("cli.hook.bad_args"))
		return nil
	}
	defer func() { _ = recover() }() // 어떤 panic도 호스트를 막지 않는다
	in, err := hooks.ReadInput(a.stdin, 4<<20, hookInputWait)
	if errors.Is(err, hooks.ErrInputWait) {
		fmt.Fprintln(a.stderr, "orbit-mem hook: "+i18n.T("cli.hook.timeout"))
		return nil
	}
	if err != nil {
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(a.stderr, "orbit-mem hook: "+i18n.T("cli.hook.config_failed", err))
		return nil
	}
	timedOut := false
	var check update.Cache
	if ev == hooks.SessionStart { // 새 판 확인은 세션 시작마다(resume 포함), 유지보수(사본·정리)보다 먼저 띄운다
		check = startUpdateCheck(cfg)
	}
	var told func(text string) // 클라우드 안내 줄이 나간 글에 있는지 본다
	hooks.Runner{
		Service: hostServiceWith(func() (config.Config, error) { return cfg, nil }, launcherHuman),
		Options: host.Options{At: at, CleanupAgent: cleanupAgentAllowed(*hostName, *pluginVersion), SessionTold: func(text string) {
			if told != nil {
				told(text)
			}
		}},
		// 세션 묶음의 판·새 판·확장팩 안내 줄. 묶음을 새로 만들 때만
		// 불리고 묶음과 함께 저장된다(설계 보완 T-20). 재개는 묶음 안 기억이 현재 값이 아니게 됐을 때만 다시 만든다.
		Notes: func(ev hooks.Event, plan hooks.Plan) []string {
			if ev != hooks.SessionStart {
				return nil
			}
			note, mark := cloudNote()
			told = mark
			return []string{versionNote(*pluginVersion), updateNote(check), packNote(cfg), note}
		},
		Failed: func(op string, e *host.Error) {
			if e.Code == host.CodeTimeout && !timedOut {
				timedOut = true
				fmt.Fprintln(a.stderr, "orbit-mem hook: "+i18n.T("cli.hook.timeout"))
			}
		},
	}.Run(adapter, ev, in, a.stdout)
	startCloudSync() // 답을 낸 뒤에 띄운다: 이번 요청은 이미 있는 사본으로 답했다
	return nil
}

// cleanupAgentAllowed says whether the hook may tell a session to start the cleanup agent (계획 D4, 명세 L-3): the
// host is Claude Code, the only host whose plugin carries it, and the plugin version the hook was called with
// (--plugin-version, which every plugin hook already carries; there is no new flag, as an older binary drops a
// hook that has a flag it does not know) is one that carries the agent. The Codex hook carries the same flag, so
// the version alone would let a Codex session take a lock nothing could use.
func cleanupAgentAllowed(hostName, pluginVersion string) bool {
	return hostName == claudecode.Host && version.PluginCarriesLearnAgent(pluginVersion)
}

// hookDeadline is how long a hook waits for its input to end before it gives up without output.
const hookDeadline = 4 * time.Second

// hookInputWait is how long a hook waits for its input to end (tests shorten it).
var hookInputWait = hookDeadline

// parentEnv names the session that started this one (the activity log's parent).
const parentEnv = "ORBIT_PARENT"

// renewsBundle says whether a session start makes the session's bundle anew: after a
// compaction or /clear the earlier context is gone, so the cache it kept is too.
// A resume keeps the bundle, unless a memory in it is no
// longer current: then the context op makes it again in place (inject.SessionBundleWith).
func renewsBundle(source string) bool { return source == "compact" || source == "clear" }

// versionNote is the session-start note line when the plugin that called the hook is another
// version than this orbit-mem (the plugin from GitHub and the installed binary can drift apart),
// else "". The context is for the AI, so it is Korean like the rest of it.
func versionNote(pluginVersion string) string {
	if pluginVersion == "" || pluginVersion == version.Version {
		return ""
	}
	return fmt.Sprintf("orbit-mem 판(%s)과 플러그인 판(%s)이 다릅니다: `orbit-mem install`로 맞추세요.", version.Version, pluginVersion) // i18n:keep AI가 읽는 세션 문맥
}

// kindName and stateName are the names a person reads; an unknown code is shown as is.
func kindName(k string) string {
	if !contains(memory.Kinds, k) {
		return k
	}
	return i18n.T("kind." + k)
}

func stateName(s string) string {
	if !contains(memory.States, s) {
		return s
	}
	return i18n.T("state." + s)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func printProposal(w io.Writer, s *memory.Store, p memory.Proposal, full bool) {
	fmt.Fprintf(w, "%s  [%s] %s\n", p.ID, p.Kind, p.Title)
	for _, id := range p.MemoryIDs {
		if m, err := s.Get(id); err == nil {
			fmt.Fprintln(w, "    "+i18n.T("cli.proposals.target", m.ID, kindName(m.Kind), stateName(m.State), m.Title))
		}
	}
	if p.Payload.Note != "" {
		fmt.Fprintln(w, "    "+i18n.T("cli.proposals.link_note", p.Payload.Note))
	}
	if full && p.Body != "" {
		fmt.Fprintln(w, "    "+strings.ReplaceAll(p.Body, "\n", "\n    "))
	}
}

func cmdProposals(a *app, args []string) error {
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := a.flags("proposals " + sub)
	all := fs.Bool("all", false, i18n.T("flag.proposals.all"))
	title := fs.String("title", "", i18n.T("flag.proposals.title"))
	body := fs.String("body", "", i18n.T("flag.proposals.body"))
	bodyFile := fs.String("body-file", "", i18n.T("flag.proposals.body_file"))
	note := fs.String("note", "", i18n.T("flag.proposals.note"))
	dryRun := fs.Bool("dry-run", false, i18n.T("flag.proposals.dry_run"))
	asJSON := fs.Bool("json", false, "JSON")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		status := memory.StatusPending
		if *all {
			status = ""
		}
		ps, err := s.Proposals(status)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(ps)
		}
		for _, p := range ps {
			printProposal(a.stdout, s, p, false)
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.proposals.list_tail", s.PendingCount()))
		return nil
	case "show":
		if len(pos) != 1 {
			return errUsage
		}
		p, err := s.GetProposal(pos[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return a.json(p)
		}
		printProposal(a.stdout, s, p, true)
		return nil
	case "approve", "reject":
		if len(pos) != 1 {
			return errUsage
		}
		in := memory.DecideInput{ID: pos[0], Decision: sub, Note: *note}
		if *title != "" {
			in.Title = title
		}
		if *bodyFile != "" {
			b, err := os.ReadFile(*bodyFile)
			if err != nil {
				return err
			}
			text := string(b)
			in.Body = &text
		} else if *body != "" {
			in.Body = body
		}
		res, err := s.Decide(in)
		if err != nil {
			return err
		}
		return a.reportDecision(res)
	case "review":
		return a.review(s)
	case "drain":
		if len(pos) != 0 {
			return errUsage
		}
		return a.drain(s, *dryRun, *asJSON)
	}
	return errUsage
}

// drain closes the pending proposals left from before the queue went away.
// With dryRun it works on a copy of the
// database and reports what would happen.
func (a *app) drain(s *memory.Store, dryRun, asJSON bool) error {
	target := s
	if dryRun {
		dir, err := os.MkdirTemp("", "orbit-mem-drain-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		path, err := s.Snapshot(dir, "drain")
		if err != nil {
			return err
		}
		if target, err = memory.Open(path); err != nil {
			return err
		}
		defer target.Close()
		target.Policy, target.LocalFiles = s.Policy, s.LocalFiles
	}
	res, err := target.DrainPending()
	if asJSON {
		if jerr := a.json(map[string]any{"dryRun": dryRun, "result": res}); jerr != nil {
			return jerr
		}
		return err
	}
	for _, it := range res.Items {
		fmt.Fprintf(a.stdout, "%s %s [%s] %s\n    %s\n", it.ProposalID, it.Kind, it.Status, it.Title, it.Note)
	}
	if dryRun {
		fmt.Fprintln(a.stdout, i18n.T("cli.proposals.drain_dry", len(res.Items), res.Applied, res.Dropped))
	} else {
		fmt.Fprintln(a.stdout, i18n.T("cli.proposals.drained", len(res.Items), res.Applied, res.Dropped))
	}
	if res.Left > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.proposals.drain_left", res.Left))
	}
	return err
}

func (a *app) reportDecision(res memory.DecideResult) error {
	switch res.Proposal.Status {
	case memory.StatusApproved:
		fmt.Fprint(a.stdout, i18n.T("decision.approved", res.Proposal.ID))
	case memory.StatusRejected:
		fmt.Fprint(a.stdout, i18n.T("decision.rejected", res.Proposal.ID))
	case memory.StatusSettled:
		note := res.Proposal.Note
		for _, k := range memory.SettledNoteKeys {
			if note == i18n.TIn(i18n.KO, k) {
				note = i18n.T(k)
			}
		}
		fmt.Fprint(a.stdout, i18n.T("decision.settled", res.Proposal.ID, note))
	default:
		fmt.Fprint(a.stdout, res.Proposal.ID+" "+res.Proposal.Status+".")
	}
	if res.Link != "" {
		if res.Proposal.Kind == memory.ProposalRevert {
			fmt.Fprint(a.stdout, " "+i18n.T("decision.unlinked", res.Link))
		} else {
			fmt.Fprint(a.stdout, " "+i18n.T("decision.linked", res.Link))
		}
	}
	if res.Created != "" {
		fmt.Fprint(a.stdout, " "+i18n.T("decision.created", res.Created))
	}
	if len(res.Changed) > 0 {
		fmt.Fprint(a.stdout, " "+i18n.T("decision.changed", strings.Join(res.Changed, ", ")))
	}
	if res.File != "" {
		fmt.Fprint(a.stdout, " "+i18n.T("decision.file", res.File))
	}
	fmt.Fprintln(a.stdout)
	return nil
}

// review walks through pending proposals one by one on the terminal.
func (a *app) review(s *memory.Store) error {
	ps, err := s.Proposals(memory.StatusPending)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.proposals.none_waiting"))
		return nil
	}
	in := bufio.NewReader(a.stdin)
	for i, p := range ps {
		fmt.Fprintf(a.stdout, "\n(%d/%d) ", i+1, len(ps))
		printProposal(a.stdout, s, p, true)
		fmt.Fprint(a.stdout, i18n.T("cli.proposals.review_prompt")+" > ")
		line, err := in.ReadString('\n')
		answer := strings.TrimSpace(line)
		switch answer {
		case "a", "r":
			decision := map[string]string{"a": "approve", "r": "reject"}[answer]
			res, derr := s.Decide(memory.DecideInput{ID: p.ID, Decision: decision})
			if derr != nil {
				fmt.Fprintln(a.stdout, i18n.T("cli.proposals.decide_failed", derr))
				continue
			}
			a.reportDecision(res)
		case "q":
			return nil
		}
		if err != nil {
			return nil
		}
	}
	fmt.Fprintln(a.stdout, "\n"+i18n.T("cli.proposals.left", s.PendingCount()))
	return nil
}

// nudgeIntervalKey is the config key kept in the store, not in config.json (계획 P-12).
const nudgeIntervalKey = "nudgeInterval"

func cmdConfig(a *app, args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "show" {
		fmt.Fprintln(a.stdout, "# "+paths().Config())
		// 기억 뜻에 닿는 설정은 저장소 메타에 있다(계획 P-12): 설정 파일의 값과 함께 보인다.
		raw, _ := json.Marshal(cfg)
		var all map[string]any
		_ = json.Unmarshal(raw, &all)
		if s, err := openStore(); err == nil {
			all["nudgeInterval"] = s.NudgeInterval()
			s.Close()
		}
		a.packConfigNote(cfg, all)
		return a.json(all)
	}
	if args[0] == "get" && len(args) == 2 && args[1] == nudgeIntervalKey {
		s, err := openStore()
		if err != nil {
			return err
		}
		defer s.Close()
		fmt.Fprintln(a.stdout, s.NudgeInterval())
		return nil
	}
	if args[0] != "set" || len(args) != 3 {
		return errUsage
	}
	key, val := args[1], args[2]
	switch key {
	case nudgeIntervalKey:
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 {
			return i18n.Errorf("cli.config.err.number", key, val)
		}
		s, err := openStore()
		if err != nil {
			return err
		}
		defer s.Close()
		if err := s.SetNudgeInterval(n); err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.config.saved", key, val))
		return nil
	case "language":
		l, ok := i18n.Parse(val)
		if !ok {
			return i18n.Errorf("config.err.language", val)
		}
		cfg.Language, val = string(l), string(l)
	case "inject":
		// 두 키를 함께 맞춘다(옛 inject 값 full·rules·off는 recall의 auto·on_demand·off와 같은 뜻).
		cfg.Inject = val
		switch val {
		case config.InjectFull:
			cfg.Recall = config.RecallAuto
		case config.InjectRules:
			cfg.Recall = config.RecallOnDemand
		case config.InjectOff:
			cfg.Recall = config.RecallOff
		}
	case "recall":
		switch val {
		case config.RecallAuto, config.RecallOnDemand, config.RecallOff:
			cfg.Recall, cfg.Inject = val, config.InjectOfRecall(val)
		default:
			return i18n.Errorf("config.err.recall", val)
		}
	case "backupKeep":
		if _, err := fmt.Sscanf(val, "%d", &cfg.BackupKeep); err != nil {
			return err
		}
	case "updateCheck":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.bool", key, val)
		}
		cfg.UpdateCheck = b
	case "autoBackup":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.bool", key, val)
		}
		cfg.AutoBackup = b
	case "autoTidy":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.bool", key, val)
		}
		cfg.AutoTidy = b
	case "metrics":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.bool", key, val)
		}
		cfg.Metrics = b
	case "autoLearn":
		b, err := strconv.ParseBool(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.bool", key, val)
		}
		cfg.AutoLearn = b
	case "recallChars", "correctionRepeatSessions", "taskRecallMinWords", "recallMaxLines", "autoLearnPages", "historyDays", "snapshotKeep":
		n, err := strconv.Atoi(val)
		if err != nil {
			return i18n.Errorf("cli.config.err.number", key, val)
		}
		*map[string]*int{"recallChars": &cfg.RecallChars,
			"correctionRepeatSessions": &cfg.CorrectionRepeatSessions, "taskRecallMinWords": &cfg.TaskRecallMinWords,
			"recallMaxLines": &cfg.RecallMaxLines, "autoLearnPages": &cfg.AutoLearnPages, "historyDays": &cfg.HistoryDays, "snapshotKeep": &cfg.SnapshotKeep}[key] = n
	case "saveNearMin":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return i18n.Errorf("cli.config.err.number", key, val)
		}
		cfg.SaveNearMin = f // 범위·NaN은 config.Save의 검증이 거절한다
	case "recallMinScore", "recallMinCoverage", "recallMinRelative", "recallMinCoverageOneWord", "taskRecallMinScore", "taskRecallMinRelative", "taskRecallMinTitleShare",
		"recallCandidateMinScore", "recallCandidateMinRelative":
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return i18n.Errorf("cli.config.err.number", key, val)
		}
		*map[string]*float64{"recallMinScore": &cfg.RecallMinScore, "recallMinCoverage": &cfg.RecallMinCoverage, "recallMinRelative": &cfg.RecallMinRelative,
			"recallMinCoverageOneWord": &cfg.RecallMinCoverageOneWord, "taskRecallMinScore": &cfg.TaskRecallMinScore, "taskRecallMinRelative": &cfg.TaskRecallMinRelative,
			"taskRecallMinTitleShare": &cfg.TaskRecallMinTitleShare,
			"recallCandidateMinScore": &cfg.RecallCandidateMinScore, "recallCandidateMinRelative": &cfg.RecallCandidateMinRelative}[key] = f // 범위·NaN은 config.Save의 검증이 거절한다
	default:
		if config.Removed(key) {
			return i18n.Errorf("cli.config.err.removed_key", key)
		}
		return i18n.Errorf("cli.config.err.unknown_key", key, "language·recall·inject·backupKeep·historyDays·snapshotKeep·autoBackup·autoTidy·autoLearn·autoLearnPages·recallChars·correctionRepeatSessions·saveNearMin·recallMinScore·recallMinCoverage·recallMinCoverageOneWord·recallMinRelative·recallCandidateMinScore·recallCandidateMinRelative·recallMaxLines·taskRecallMinScore·taskRecallMinWords·taskRecallMinRelative·taskRecallMinTitleShare·updateCheck·nudgeInterval·metrics")
	}
	if err := config.Save(paths().Config(), cfg); err != nil {
		return err
	}
	if key == "metrics" { // 지표 집계는 켜져 있던 구간만 센다: 켠 때와 끈 때를 저장소에 남긴다
		s, err := openStore()
		if err != nil {
			return err
		}
		defer s.Close()
		if err := s.MarkMetrics(cfg.Metrics); err != nil {
			return err
		}
	}
	if key == "language" {
		i18n.Set(i18n.Resolve(os.Getenv(i18n.EnvVar), cfg.Language))
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.config.saved", key, val))
	return nil
}
