package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// verdictName and targetName are the ledger names a person reads; an unknown code is shown as is.
func verdictName(v string) string {
	if !contains([]string{memory.VerdictPending, memory.VerdictHelped, memory.VerdictHarmful, memory.VerdictNoEffect, memory.VerdictMixed}, v) {
		return v
	}
	return i18n.T("verdict." + v)
}

func targetName(t string) string {
	if !contains([]string{memory.TargetMemory, memory.TargetHarness, memory.TargetInstruction}, t) {
		return t
	}
	return i18n.T("target." + t)
}

// cmdLedger prints the change effect ledger, newest first: the lines of this computer and, on a connected one, those of the
// account's ledger it has received or not sent yet.
func cmdLedger(a *app, args []string) error {
	fs := a.flags("ledger")
	all := fs.Bool("all", false, i18n.T("flag.ledger.all"))
	n := fs.Int("n", 30, i18n.T("flag.count"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	if _, err := parse(fs, args); err != nil {
		return err
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	rows, err := s.Ledger(memory.LedgerFilter{Limit: *n})
	if err != nil {
		return err
	}
	theirs, unsent, err := accountLines(*n)
	if err != nil {
		return err
	}
	if len(theirs) > 0 {
		rows = append(rows, theirs...)
		slices.SortStableFunc(rows, func(a, b memory.LedgerEntry) int { return cmp.Compare(b.At, a.At) })
		if *n > 0 && len(rows) > *n {
			rows = rows[:*n]
		}
	}
	if *asJSON {
		// 보내지 못한 줄은 JSON에도 표시한다: 서버에는 아직 없는 변경이다.
		type row struct {
			memory.LedgerEntry
			Unsent bool `json:"unsent,omitempty"`
		}
		out := []row{}
		for _, e := range rows {
			out = append(out, row{e, unsent[e.ID]})
		}
		return a.json(out)
	}
	if len(rows) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.ledger.empty"))
		return nil
	}
	for _, e := range rows {
		verdict := verdictName(e.Verdict)
		if e.Verdict != memory.VerdictPending && !e.Evidence {
			verdict = i18n.T("cli.ledger.no_evidence", verdict)
		}
		title, _, _ := strings.Cut(e.Basis, "\n")
		if e.Channel == memory.ChannelWeb {
			title = "[" + i18n.T("cli.ledger.web") + "] " + title
		}
		if unsent[e.ID] {
			title = "[" + i18n.T("cli.unsent_mark") + "] " + title
		}
		fmt.Fprintf(a.stdout, "%s %s %-6s %s %s · %s %s\n", time.UnixMilli(e.At).Format("2006-01-02"), e.ID, verdict, e.ProposalKind,
			oneLine(title, 60), targetName(e.TargetKind), oneLine(strings.Join(e.Targets, ", "), 80))
		if e.Verdict != memory.VerdictPending {
			o := e.Observation
			fmt.Fprintln(a.stdout, "    "+i18n.T("cli.ledger.observation", o.Before.Bad, o.Before.Irrelevant, o.Before.Sessions,
				o.After.Bad, o.After.Irrelevant, o.After.Sessions))
		}
		for _, link := range []struct{ label, id string }{{i18n.T("cli.ledger.lesson"), e.LessonID}, {i18n.T("cli.ledger.reverted_by"), e.RevertedBy}, {i18n.T("cli.ledger.revert_of"), e.RevertOf}} {
			if link.id != "" {
				fmt.Fprintf(a.stdout, "    %s: %s\n", link.label, link.id)
			}
		}
		if *all {
			fmt.Fprintln(a.stdout, "    "+strings.ReplaceAll(strings.TrimSpace(e.Change), "\n", "\n    "))
		}
	}
	return nil
}

// accountLines are the newest n lines (all for 0) of the account's ledger as this computer has it, with the changes made here that
// the server does not have yet: unsent holds the ids of those. None when the computer has no copy (it is not connected) or the copy
// has a schema this version does not read. Any other failure to read the copy is the error.
func accountLines(n int) (rows []memory.LedgerEntry, unsent map[string]bool, err error) {
	view, info, err := cloudDir().OpenView()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer view.Close()
	if info.State != memory.SchemaOK {
		return nil, nil, nil
	}
	if rows, err = view.Ledger(memory.LedgerFilter{Limit: n}); err != nil {
		return nil, nil, err
	}
	unsent = map[string]bool{}
	for _, e := range rows {
		if view.Unsent(e.ID) {
			unsent[e.ID] = true
		}
	}
	return rows, unsent, nil
}
