package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// 바꾼 기억을 되돌리는 명령: revert는 변경 하나를, restore는 기억의 한 판을 새 판으로,
// history는 한 기억이나 한 세션의 변경을 보인다. 쓰는 쪽은 ORBIT_ACTOR(기본 사람)다.

func cmdRevert(a *app, args []string) error {
	fs := a.flags("revert")
	session := fs.String("session", "", i18n.T("flag.revert.session"))
	note := fs.String("note", "", i18n.T("flag.edit.note"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if (len(pos) == 1) == (*session != "") || len(pos) > 1 || (*session != "" && *note != "") { // 세션 되돌리기는 줄마다 이유를 남기지 않는다
		return errUsage
	}
	return revertCommand(a, pos, *session, *note, *asJSON)
}

// revertCommand reverts the change pos[0] (a ledger line id, or the id of the proposal it came from), or every change of
// session, and tells the result. note is the reason kept on the undo's ledger line. The undo's own session is left empty:
// the session reverted is not the session the person's command runs in.
func revertCommand(a *app, pos []string, session, note string, asJSON bool) error {
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	who := memory.Who{Actor: actorOf("", memory.ActorUser)}
	var res mcpserver.RevertOut
	if session != "" {
		res, err = t.Revert(mcpserver.RevertIn{Session: session})
	} else if t.ChangeInCloud(pos[0]) {
		if note != "" {
			return i18n.Errorf("cli.revert.cloud_note")
		}
		res, err = t.Revert(mcpserver.RevertIn{Change: pos[0]})
	} else {
		var d memory.DecideResult
		if d, err = s.RevertChange(pos[0], who, note); err == nil {
			res.RevertResult = memory.RevertResult{ChangeID: d.LedgerID, Changes: []string{d.LedgerID}, Reverted: []string{pos[0]}, Changed: d.Changed, Unchanged: d.Unchanged}
		}
	}
	if err != nil {
		return err
	}
	if a.wantJSON(asJSON) {
		return a.json(res)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.revert.done", strings.Join(res.Reverted, ", "), strings.Join(res.Changes, ", "), strings.Join(res.Changed, ", ")))
	if res.Unchanged {
		fmt.Fprintln(a.stdout, i18n.T("cli.revert.unchanged"))
	}
	for _, d := range res.PinDropped {
		fmt.Fprintln(a.stdout, i18n.T("cli.revert.pin_dropped", d.Memory, d.Reason))
	}
	a.tellUnsent(res.Unsent)
	return nil
}

// tellUnsent tells of a write that is not at the server yet (mcpserver.MemoryOut.Unsent), nothing of any other.
func (a *app) tellUnsent(text string) {
	if text != "" {
		fmt.Fprintln(a.stdout, text)
	}
}

func cmdRestore(a *app, args []string) error {
	fs := a.flags("restore")
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errUsage
	}
	version, err := strconv.Atoi(pos[1])
	if err != nil || version <= 0 {
		return errUsage
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	if t.InCloud(pos[0]) {
		out, err := t.Update(mcpserver.UpdateIn{ID: pos[0], Action: "restore", Version: version})
		if err != nil {
			return err
		}
		if a.wantJSON(*asJSON) {
			return a.json(out)
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.restore.done", out.Memory.ID, version, out.Memory.Version, out.ChangeID))
		for _, w := range out.Warnings {
			fmt.Fprintln(a.stdout, w)
		}
		a.tellUnsent(out.Unsent)
		return nil
	}
	res, err := s.RestoreVersion(pos[0], version, memory.Who{Actor: actorOf("", memory.ActorUser)})
	if err != nil {
		return err
	}
	if a.wantJSON(*asJSON) {
		return a.json(res)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.restore.done", res.Memory.ID, version, res.Memory.Version, res.ChangeID))
	if res.PinReason != "" {
		fmt.Fprintln(a.stdout, i18n.T("cli.revert.pin_dropped", res.Memory.ID, res.PinReason))
	}
	return nil
}

// cmdHistory shows the versions and the changes of one memory, or the changes of one session (--session).
func cmdHistory(a *app, args []string) error {
	fs := a.flags("history")
	session := fs.String("session", "", i18n.T("flag.revert.session"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if (len(pos) == 1) == (*session != "") || len(pos) > 1 {
		return errUsage
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	lines, err := s.Ledger(memory.LedgerFilter{})
	if err != nil {
		return err
	}
	from := s           // 이 기억의 판이 있는 곳
	var unsent []string // 서버에 아직 없는 변경
	if replica, end := t.Space(); replica != nil {
		defer end()
		theirs, err := replica.Ledger(memory.LedgerFilter{})
		if err != nil {
			return err
		}
		lines = append(lines, theirs...)
		for _, e := range theirs {
			if replica.Unsent(e.ID) {
				unsent = append(unsent, e.ID)
			}
		}
		slices.SortStableFunc(lines, func(a, b memory.LedgerEntry) int { return cmp.Compare(b.At, a.At) })
		if *session == "" {
			if _, err := s.Get(pos[0]); errors.Is(err, memory.ErrNotFound) {
				if _, err := replica.Get(pos[0]); err == nil {
					from = replica
				}
			}
		}
	}
	var changes []memory.LedgerEntry
	for _, e := range lines {
		if (*session != "" && e.Session == *session) || (*session == "" && slices.Contains(e.Targets, pos[0])) {
			changes = append(changes, e)
		}
	}
	var versions []memory.Version
	if *session == "" {
		if versions, err = from.History(pos[0]); err != nil {
			return err
		}
	}
	if a.wantJSON(*asJSON) {
		out := map[string]any{"versions": versions, "changes": changes}
		if len(unsent) > 0 {
			out["unsent"] = unsent
		}
		return a.json(out)
	}
	if len(versions)+len(changes) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.history.none"))
		return nil
	}
	for _, v := range versions {
		fmt.Fprintln(a.stdout, i18n.T("cli.history.version", v.Version, time.UnixMilli(v.At).Format("2006-01-02 15:04"), v.Action, oneLine(v.Reason, 60)))
	}
	for _, e := range changes {
		by := e.Actor
		if e.Session != "" {
			by += "/" + e.Session
		}
		rev := ""
		if e.RevertedBy != "" {
			rev = " · " + i18n.T("cli.history.reverted_by", e.RevertedBy)
		}
		if slices.Contains(unsent, e.ID) {
			rev += " · " + i18n.T("cli.unsent_mark")
		}
		fmt.Fprintln(a.stdout, i18n.T("cli.history.change", e.ID, time.UnixMilli(e.At).Format("2006-01-02 15:04"), e.ProposalKind, by, rev))
	}
	return nil
}

// cmdRemove puts a memory away (state removed, kept and restorable). stale is its old name.
func cmdRemove(a *app, args []string) error {
	fs := a.flags("remove")
	note := fs.String("note", "", i18n.T("flag.edit.note"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	out, err := t.Update(mcpserver.UpdateIn{ID: pos[0], Action: "remove", Reason: *note})
	if err != nil {
		return err
	}
	return a.printUpdated(out, *asJSON)
}
