package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/inject"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
)

// cmdWhy is the recall diagnosis: why one memory did not reach a request.
// It reads only.
func cmdWhy(a *app, args []string) error {
	fs := a.flags("why")
	cwd := fs.String("cwd", "", i18n.T("flag.inject.cwd"))
	host := fs.String("host", "", i18n.T("flag.inject.host"))
	session := fs.String("session", "", i18n.T("flag.inject.session"))
	rules := fs.String("rules", "", i18n.T("flag.inject.rules"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return errUsage
	}
	switch *rules {
	case "", "full", "brief": // 짧은 꼴(brief)은 없어졌다(T-27): 옛 호출이 깨지지 않게 받기만 하고 전문 꼴이다
	default:
		return errUsage
	}
	if _, err := os.Stat(paths().DB()); err != nil {
		return fmt.Errorf("%s", i18n.T("cli.tool.no_db"))
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	p := sessionProject()
	if *cwd != "" {
		p = project.Resolve(*cwd)
	}
	folder := place.FolderOf(p)
	if _, err := s.Get(pos[0]); errors.Is(err, memory.ErrNotFound) {
		if sp, ok := cloudSpace(); ok && t.InCloud(pos[0]) { // 표시는 그 기억이 있는 사본에 남는다
			replica, end := t.Space()
			if replica != nil {
				defer end()
				s, folder = replica, folder.On(sp.Device)
			}
		}
	}
	d := inject.Diagnose(s, cfg, inject.DiagnoseInput{ID: pos[0], Folder: folder, Prompt: strings.Join(pos[1:], " "), Host: *host, Session: *session,
		Options: inject.Options{Meaning: packSearcher(func() (config.Config, error) { return cfg, nil })}})
	if s.Unsent(d.MemoryID) {
		d.Notes = append(d.Notes, inject.Note{Code: "unsent"})
	}
	if *asJSON || !isTerminal(a.stdout) {
		return a.json(d)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.why.head", d.MemoryID, d.Title))
	for _, st := range d.Stages {
		if st.Code == "stored" && len(st.Args) == 2 {
			st.Args = []string{stateName(st.Args[0]), kindName(st.Args[1])}
		}
		fmt.Fprintf(a.stdout, "  %s %-6s %s\n", whyMark(st.Status), whyStage(st.Name), whyText(st.Code, st.Args))
	}
	for _, n := range d.Notes {
		fmt.Fprintln(a.stdout, "  · "+whyText(n.Code, n.Args))
	}
	if d.StoppedAt != "" {
		fmt.Fprintln(a.stdout, i18n.T("cli.why.stopped", whyStage(d.StoppedAt)))
	}
	return nil
}

func whyMark(status string) string {
	return map[string]string{inject.Yes: "✓", inject.No: "✗", inject.Unknown: "?", inject.Skipped: "-"}[status]
}

func whyStage(name string) string {
	switch name {
	case inject.StageStored:
		return i18n.T("cli.why.stage.stored")
	case inject.StageEligible:
		return i18n.T("cli.why.stage.eligible")
	case inject.StageSelected:
		return i18n.T("cli.why.stage.selected")
	case inject.StageInjected:
		return i18n.T("cli.why.stage.injected")
	case inject.StageDelivered:
		return i18n.T("cli.why.stage.delivered")
	case inject.StageUsed:
		return i18n.T("cli.why.stage.used")
	}
	return name
}

// whyKeys maps each diagnosis code to its message; the arguments fill it in order.
var whyKeys = map[string]string{
	"unsent": "cli.unsent_mark", "not_found": "cli.why.not_found", "hidden": "cli.why.hidden", "stale": "cli.why.stale", "stored": "cli.why.stored",
	"eligible": "cli.why.eligible", "session_rule": "cli.why.session_rule", "out_of_scope": "cli.why.out_of_scope", "journal": "cli.why.journal",
	"expired": "cli.why.expired", "held_for_review": "cli.why.held_for_review", "superseded": "cli.why.superseded", "in_bundle": "cli.why.in_bundle", "not_in_bundle": "cli.why.not_in_bundle",
	"no_prompt": "cli.why.no_prompt", "weak_match": "cli.why.weak_match", "matched": "cli.why.matched", "candidate": "cli.why.candidate", "candidate_miss": "cli.why.candidate_miss", "candidate_off": "cli.why.candidate_off",
	"meaning_sure": "cli.why.meaning_sure", "meaning_candidate": "cli.why.meaning_candidate", "meaning_low": "cli.why.meaning_low",
	"meaning_filled": "cli.why.meaning_filled", "meaning_full": "cli.why.meaning_full", "meaning_domain": "cli.why.meaning_domain",
	"meaning_below_sure": "cli.why.meaning_below_sure", "observed": "cli.why.observed",
	"would_inject": "cli.why.would_inject", "would_inject_rules": "cli.why.would_inject_rules", "would_inject_title": "cli.why.would_inject_title", "domain_line": "cli.why.domain_line", "over_budget": "cli.why.over_budget", "already_shown": "cli.why.already_shown",
	"skipped": "cli.why.skipped", "no_session": "cli.why.no_session", "delivered": "cli.why.delivered", "hook_returned": "cli.why.hook_returned",
	"not_delivered": "cli.why.not_delivered", "no_record": "cli.why.no_record", "records_kept": "cli.why.records_kept", "records_totaled": "cli.why.records_totaled", "verdict_followed": "cli.why.verdict_followed",
	"verdict_violated": "cli.why.verdict_violated", "verdict_irrelevant": "cli.why.verdict_irrelevant", "opened": "cli.why.opened",
	"no_evidence": "cli.why.no_evidence", "review_due": "cli.why.review_due", "source_changed": "cli.why.source_changed",
}

func whyText(code string, args []string) string {
	key, ok := whyKeys[code]
	if !ok {
		return code + " " + strings.Join(args, " ")
	}
	vals := make([]any, len(args))
	for i, v := range args {
		vals[i] = v
	}
	return i18n.T(key, vals...)
}
