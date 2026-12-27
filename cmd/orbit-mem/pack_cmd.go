package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/pack"
)

// cmdPack is the command for the optional search model pack. `pack work` is not in the help: it is the background run
// that startPackWork starts.
func cmdPack(a *app, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "install":
		return packInstall(a, rest)
	case "status":
		return packStatus(a, rest)
	case "check":
		return packCheck(a, rest)
	case "on":
		return packOn(a, rest)
	case "off":
		return packOff(a, rest)
	case "remove":
		return packRemove(a, rest)
	case "work":
		if len(rest) == 0 {
			packWork()
			return nil
		}
	}
	return errUsage
}

// packWork never fails; problems go to logs/pack.log.
func packWork() {
	ctx, cancel := signalContext()
	defer cancel()
	// pack의 오류에는 기억의 글이 들지 않는다(실행기가 한 말은 옮기지 않는다). 그래서 그대로 적어도 된다.
	if err := pack.Work(ctx, paths().Home); err != nil && ctx.Err() == nil {
		appendLog(paths(), "pack.log", "pack work: "+strings.ReplaceAll(err.Error(), "\n", "; "))
	}
}

func packInstall(a *app, args []string) error {
	fs := a.flags("pack install")
	yes := fs.Bool("yes", false, i18n.T("flag.pack.yes_install"))
	from := fs.String("from", "", i18n.T("flag.pack.from"))
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return errUsage
	}
	home := paths().Home
	offer, err := pack.Preflight(home, *from) // 할 수 없는 설치는 묻지 않는다
	if err != nil {
		return err
	}
	a.packOffer(offer, *from)
	if !*yes {
		if ok, err := a.agrees(i18n.T("cli.pack.ask_install"), i18n.Err("cli.pack.need_yes_install")); !ok {
			return err
		}
	}
	ctx, cancel := signalContext() // 물음에서는 Ctrl+C가 프로그램을 바로 끝낸다
	defer cancel()
	progress, endLine := a.packProgress()
	// 받거나 푼 것은 채우기 앞에서야 제자리에 놓인다. 그 전에 멈추면 모두 버린다.
	lost, show := false, progress.Step
	progress.Step = func(s pack.Step) {
		lost = s < pack.StepFill && (lost || s == pack.StepDownload || s == pack.StepUnpack)
		show(s)
	}
	res, err := pack.Install(ctx, pack.InstallInput{Home: home, From: *from, Progress: progress})
	endLine()
	if err != nil {
		said := a.packFailed(ctx, err)
		if stopped(ctx, err) && lost {
			if *from != "" {
				return i18n.Err("cli.pack.err.stopped_unpack")
			}
			return i18n.Err("cli.pack.err.stopped_download")
		}
		return said
	}
	a.packResult(res)
	return nil
}

// packOffer says what the install will do.
func (a *app) packOffer(o pack.Offer, from string) {
	say := func(s string) { fmt.Fprintln(a.stdout, s) }
	say(i18n.T("cli.pack.offer.head", o.Name, o.Version))
	say(i18n.T("cli.pack.offer.what"))
	if from != "" {
		say(i18n.T("cli.pack.offer.from", from))
	} else {
		host := o.Download.URL
		if u, err := url.Parse(host); err == nil && u.Host != "" {
			host = u.Host
		}
		say(i18n.T("cli.pack.offer.download", megabytes(o.Download.Size), host))
	}
	size := i18n.T("cli.pack.offer.size_unknown")
	if o.Download.Unpacked > 0 {
		size = i18n.T("cli.pack.offer.size", megabytes(o.Download.Unpacked))
	}
	say(i18n.T("cli.pack.offer.disk", size))
	// 기억 약 1,600건에 6분쯤 걸리는 것으로 어림한다.
	say(i18n.T("cli.pack.offer.time", max(1, (o.Memories*6+1579)/1580), o.Memories))
	say(i18n.T("cli.pack.offer.memory"))
	say(i18n.T("cli.pack.offer.undo"))
}

// agrees asks a person on a terminal. Without a terminal it gives the error needYes; a no is no error.
func (a *app) agrees(question string, needYes error) (bool, error) {
	if !stdinIsTerminal(a.stdin) {
		return false, needYes
	}
	fmt.Fprint(a.stdout, question)
	line, _ := bufio.NewReader(a.stdin).ReadString('\n')
	if ans := strings.ToLower(strings.TrimSpace(line)); ans == "y" || ans == "yes" {
		return true, nil
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.pack.cancelled"))
	return false, nil
}

func megabytes(n int64) float64 { return float64(n) / 1e6 }

// packProgress prints the steps, and how far a long one is: on a terminal in one line, elsewhere at every tenth. Call
// endLine before anything else is printed.
func (a *app) packProgress() (p pack.Progress, endLine func()) {
	live, open, last := outputIsTerminal(a.stdout), false, -1
	endLine = func() {
		if open {
			fmt.Fprintln(a.stdout)
		}
		open, last = false, -1
	}
	line := func(done, total int64, text func(percent int) string) {
		percent := 100
		if total > 0 {
			percent = int(done * 100 / total)
		}
		if !live {
			percent = percent / 10 * 10
		}
		if percent == last {
			return
		}
		last = percent
		if live {
			fmt.Fprint(a.stdout, "\r"+text(percent))
			open = true
			return
		}
		fmt.Fprintln(a.stdout, text(percent))
	}
	texts := map[pack.Step]string{
		pack.StepDownload:  i18n.T("cli.pack.step.download"),
		pack.StepReuse:     i18n.T("cli.pack.step.reuse"),
		pack.StepUnpack:    i18n.T("cli.pack.step.unpack"),
		pack.StepSelfCheck: i18n.T("cli.pack.step.self_check"),
		pack.StepWait:      i18n.T("cli.pack.step.wait"),
		pack.StepFill:      i18n.T("cli.pack.step.fill"),
		pack.StepCompare:   i18n.T("cli.pack.step.compare"),
		pack.StepFinish:    i18n.T("cli.pack.step.finish"),
	}
	return pack.Progress{
		Step: func(s pack.Step) {
			endLine()
			if text := texts[s]; text != "" {
				fmt.Fprintln(a.stdout, text)
			}
		},
		Download: func(done, total int64) {
			line(done, total, func(p int) string {
				return i18n.T("cli.pack.progress.download", p, megabytes(done), megabytes(total))
			})
		},
		Fill: func(done, total int) {
			line(int64(done), int64(total), func(p int) string { return i18n.T("cli.pack.progress.fill", p, done, total) })
		},
	}, endLine
}

// stopped says whether err is that of work the person ended.
func stopped(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, context.Canceled)
}

// packFailed adds to an error of install, on or check what the person can do about it.
func (a *app) packFailed(ctx context.Context, err error) error {
	// 이 명령이 잠금을 쥔 동안 온 채우기는 하는 일 없이 끝났다. 켜져 있는 확장팩이 있으면 다시 띄운다.
	packChanged(loadConfig)()
	if stopped(ctx, err) {
		return i18n.Err("cli.pack.err.stopped")
	}
	var (
		download *pack.DownloadError
		start    *pack.StartError
	)
	switch {
	case errors.As(err, &download) && download.From != "":
		return errors.New(err.Error() + "\n" + i18n.T("cli.pack.help.archive", download.URL, download.SHA256))
	case errors.As(err, &download):
		return errors.New(strings.Join([]string{err.Error(), i18n.T("cli.pack.help.proxy"), i18n.T("cli.pack.help.from", download.URL, download.SHA256)}, "\n"))
	case errors.As(err, &start) && runtime.GOOS == "darwin" && start.Path != "":
		return errors.New(err.Error() + "\n" + i18n.T("cli.pack.help.quarantine", strings.ReplaceAll(start.Path, "'", `'\''`)))
	}
	return withFix(err)
}

// withFix adds the command that mends the pack to an error that has one.
func withFix(err error) error {
	var problem *pack.Problem
	if errors.As(err, &problem) {
		return i18n.Errorf("cli.pack.fix", err, problem.Fix)
	}
	return err
}

// packResult says how an install or a switch-on ended.
func (a *app) packResult(r pack.Result) {
	say := func(s string) { fmt.Fprintln(a.stdout, s) }
	a.packComparison(r.Check)
	if r.Unremoved != nil {
		defer fmt.Fprintln(a.stderr, i18n.T("cli.pack.unremoved", r.Unremoved))
	}
	switch {
	case r.Check.Worse && r.On && r.Kept != "":
		say(i18n.T("cli.pack.worse_on"))
		return
	case r.Kept != "":
		say(i18n.T("cli.pack.worse_kept", r.Kept))
		return
	case !r.On:
		say(i18n.T("cli.pack.worse_off"))
		return
	}
	say(i18n.T("cli.pack.on", r.Name, r.Version, r.Vectors, r.Total))
	if missing := r.Total - r.Vectors; missing*10 > r.Total {
		say(i18n.T("cli.pack.missing", missing, missing*100/r.Total))
	}
	if errors.Is(r.Late, context.Canceled) {
		fmt.Fprintln(a.stderr, i18n.T("cli.pack.late_stopped"))
	} else if r.Late != nil {
		fmt.Fprintln(a.stderr, i18n.T("cli.pack.late", withFix(r.Late)))
	}
}

func (a *app) packComparison(c pack.CheckResult) {
	if c.Skipped {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.check.skipped", c.Searches))
		return
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.pack.check.result", c.Searches, c.Without, c.With))
	if c.Worse {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.check.worse"))
	} else {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.check.fine"))
	}
}

func packStatus(a *app, args []string) error {
	fs := a.flags("pack status")
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return errUsage
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	s := pack.Inspect(paths().Home, cfg.SearchPack)
	if a.wantJSON(*asJSON) {
		type problem struct {
			ID      string `json:"id"`
			Message string `json:"message"`
			Fix     string `json:"fix"`
		}
		list := []problem{}
		for _, p := range s.Problems {
			list = append(list, problem{p.ID, p.Error(), p.Fix})
		}
		return a.json(struct {
			pack.Status
			Problems []problem `json:"problems"`
		}{s, list})
	}
	say := func(text string) { fmt.Fprintln(a.stdout, text) }
	say(i18n.T("cli.pack.status.state", map[string]string{
		pack.StateNone:    i18n.T("cli.pack.state.none"),
		pack.StateOn:      i18n.T("cli.pack.state.on"),
		pack.StateOff:     i18n.T("cli.pack.state.off"),
		pack.StateProblem: i18n.T("cli.pack.state.problem"),
	}[s.State]))
	if s.State == pack.StateNone {
		if s.Bytes > 0 {
			say(i18n.T("cli.pack.status.disk", megabytes(s.Bytes)))
			say(i18n.T("cli.pack.status.leftover"))
		} else {
			say(i18n.T("cli.pack.status.install"))
		}
		return nil
	}
	say(i18n.T("cli.pack.status.version", s.Name, s.Version))
	if s.Model != "" {
		say(i18n.T("cli.pack.status.model", s.Model))
	}
	if s.Counted {
		say(i18n.T("cli.pack.status.vectors", s.Vectors, s.Total, s.Skipped))
	} else {
		say(i18n.T("cli.pack.status.uncounted"))
	}
	if s.LastError != "" {
		say(i18n.T("cli.pack.status.error", s.LastError, timeText(s.LastErrorAt.Format(time.RFC3339))))
	}
	say(i18n.T("cli.pack.status.disk", megabytes(s.Bytes)))
	for _, p := range s.Problems {
		say(i18n.T("cli.doctor.problem", p.Error(), p.Fix))
	}
	return nil
}

func packCheck(a *app, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	ctx, cancel := signalContext()
	defer cancel()
	r, err := pack.Compare(ctx, paths().Home, func() { fmt.Fprintln(a.stdout, i18n.T("cli.pack.step.compare")) })
	if err != nil {
		if ctx.Err() != nil {
			return i18n.Err("cli.pack.err.check_stopped")
		}
		return a.packFailed(ctx, err)
	}
	a.packComparison(r)
	return nil
}

func packOn(a *app, args []string) error {
	fs := a.flags("pack on")
	force := fs.Bool("force", false, i18n.T("flag.pack.force"))
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return errUsage
	}
	ctx, cancel := signalContext()
	defer cancel()
	progress, endLine := a.packProgress()
	res, err := pack.TurnOn(ctx, paths().Home, *force, progress)
	endLine()
	if err != nil {
		return a.packFailed(ctx, err)
	}
	a.packResult(res)
	return nil
}

func packOff(a *app, args []string) error {
	if len(args) > 0 {
		return errUsage
	}
	was, err := pack.TurnOff(paths().Home)
	if err != nil {
		return err
	}
	if !was {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.off_already"))
		return nil
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.pack.off"))
	return nil
}

func packRemove(a *app, args []string) error {
	fs := a.flags("pack remove")
	yes := fs.Bool("yes", false, i18n.T("flag.pack.yes_remove"))
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return errUsage
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	home := paths().Home
	there, bytes := pack.Installed(home, cfg.SearchPack)
	if !there {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.remove.none"))
		return nil
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.pack.remove.plan", megabytes(bytes)))
	if !*yes {
		if ok, err := a.agrees(i18n.T("cli.pack.ask_remove"), i18n.Err("cli.pack.need_yes_remove")); !ok {
			return err
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	left, err := pack.Remove(ctx, home, func() { fmt.Fprintln(a.stdout, i18n.T("cli.pack.step.wait")) })
	if err != nil {
		if stopped(ctx, err) {
			return i18n.Err("cli.pack.err.remove_stopped")
		}
		return err
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.pack.remove.done"))
	if left.Install {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.remove.left"))
	}
	if left.Others {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.remove.others", filepath.Join(home, "packs")))
	}
	return nil
}

// notUsedWithPack are the settings a memory with a vector is not measured by: a find with the pack goes by the numbers
// of the pack. They still count in how many lines the recall fills with such memories.
var notUsedWithPack = []string{"recallMinScore", "recallMinCoverage", "recallMinCoverageOneWord", "recallMinRelative", "recallCandidateMinScore", "recallCandidateMinRelative"}

func packOnIn(cfg config.Config) bool { return cfg.SearchPack != nil && cfg.SearchPack.On }

// packConfigNote adds to what `config show` prints which settings the pack leaves unused, and says so in words on
// stderr: stdout is JSON.
func (a *app) packConfigNote(cfg config.Config, all map[string]any) {
	if packOnIn(cfg) {
		all["notUsedWithSearchPack"] = slices.Clone(notUsedWithPack)
		fmt.Fprintln(a.stderr, i18n.T("cli.pack.config_note"))
	}
}

// packNewer tells on w of a newer pack than the one that is set up, when this platform can download it.
func packNewer(w io.Writer) {
	cfg, err := loadConfig()
	if err != nil || cfg.SearchPack == nil {
		return
	}
	if e, d, ok := pack.Newer(*cfg.SearchPack); ok {
		fmt.Fprintln(w, i18n.T("cli.pack.newer", e.Name, e.Version, megabytes(d.Size)))
	}
}

// packLeft tells of a pack that uninstall leaves behind.
func (a *app) packLeft() {
	cfg, _ := loadConfig()
	if there, bytes := pack.Installed(paths().Home, cfg.SearchPack); there {
		fmt.Fprintln(a.stdout, i18n.T("cli.pack.uninstall_left", megabytes(bytes)))
	}
}

// packNote is the session-start note line when something new is wrong with the pack that is on, else "". The context
// is for the AI, so the line is Korean.
func packNote(cfg config.Config) string {
	switch pack.Notice(paths().Home, cfg.SearchPack) {
	case "":
		return ""
	case "self-check":
		return "orbit-mem 검색 모델 확장팩은 계산이 맞지 않아 이 컴퓨터에서 쓸 수 없습니다: 사용자에게 `orbit-mem pack off`로 끄고, 새 버전이 나오면 `orbit-mem update`로 올리라고 알리세요." // i18n:keep AI가 읽는 세션 문맥
	}
	return "orbit-mem 검색 모델 확장팩에 문제가 생겨, 전부 또는 새 기억을 키워드로만 찾습니다: 사용자에게 `orbit-mem doctor`로 까닭과 고치는 명령을 볼 수 있다고 알리세요." // i18n:keep AI가 읽는 세션 문맥
}

// packProblems gives doctor what is wrong with the pack that is on.
func packProblems(cfg config.Config) (*pack.Status, []problem) {
	if cfg.SearchPack == nil {
		return nil, nil
	}
	s := pack.Inspect(paths().Home, cfg.SearchPack)
	var out []problem
	if cfg.SearchPack.On { // 꺼 둔 확장팩의 문제는 켤 때 말한다
		for _, p := range s.Problems {
			out = append(out, problem{ID: "search-pack-" + p.ID, Message: i18n.T("cli.doctor.problem.search-pack-"+p.ID, p), Fix: p.Fix})
		}
	}
	return &s, out
}
