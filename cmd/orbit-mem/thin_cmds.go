package main

// The thin commands (설계 S6): each calls the same function as the MCP tool an AI host uses
// (mcpserver.Tools), and prints a table or text on a terminal, JSON for a pipe or with --json.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/crispebble/orbit-mem/internal/cloud"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack"
)

// tools opens the store and gives the AI host tools for this directory's project.
func tools() (mcpserver.Tools, *memory.Store, error) {
	s, err := openStore()
	if err != nil {
		return mcpserver.Tools{}, nil, err
	}
	p := sessionProject()
	return mcpserver.NewTools(s, mcpserver.Options{Project: p.Scope, ProjectLabel: p.Label, Dir: p.Dir, Git: p.Git, Temp: p.Temp, Top: p.Top, Actor: actorOf("", memory.ActorUser), TrustLimit: humanTrustLimit, Products: productsOf(), SaveNearMin: saveNearMinOf(), LoadFindStripParticles: findStripParticlesOf,
		Meaning: packSearcher(loadConfig), Cloud: cloudSending(startCloudSync)}), s, nil
}

func (a *app) printSummaries(items []mcpserver.FindItem) {
	for _, m := range items {
		line := fmt.Sprintf("%s  %s·%s  %s", m.ID, kindName(m.Kind), stateName(m.State), m.Title)
		if m.Note != "" { // 현재 값이 아닌 줄(만료·옛 버전은 상태가 확정이어도)이 현재 값처럼 읽히지 않게
			line += "  [" + m.Note + "]"
		}
		fmt.Fprintln(a.stdout, line)
	}
	if len(items) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.memory.none_found"))
	}
}

func cmdSearch(a *app, args []string) error {
	fs := a.flags("search")
	var kinds multiFlag
	fs.Var(&kinds, "kind", i18n.T("flag.memory.kind"))
	all := fs.Bool("all", false, i18n.T("flag.memory.all"))
	stale := fs.Bool("stale", false, i18n.T("flag.memory.stale"))
	limit := fs.Int("n", 20, i18n.T("flag.max"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	in := mcpserver.FindIn{Query: strings.Join(pos, " "), Kinds: kinds, Limit: *limit}
	if *all {
		in.Scope = "all"
	}
	if *stale {
		in.States = memory.States
	}
	return a.find(in, *asJSON)
}

func cmdList(a *app, args []string) error {
	fs := a.flags("list")
	var kinds, states, tags multiFlag
	fs.Var(&kinds, "kind", i18n.T("flag.memory.kind"))
	fs.Var(&states, "state", i18n.T("flag.memory.state"))
	fs.Var(&tags, "tag", i18n.T("flag.memory.tag"))
	all := fs.Bool("all", false, i18n.T("flag.memory.all"))
	limit := fs.Int("n", 20, i18n.T("flag.max"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errUsage
	}
	in := mcpserver.FindIn{Kinds: kinds, States: states, Tags: tags, Limit: *limit} // 질의가 없으면 최근 것부터
	if *all {
		in.Scope = "all"
	}
	return a.find(in, *asJSON)
}

func (a *app) find(in mcpserver.FindIn, asJSON bool) error {
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	out, err := t.Find(in)
	if err != nil {
		return err
	}
	if a.wantJSON(asJSON) {
		return a.json(out)
	}
	a.printSummaries(out.Items)
	return nil
}

func cmdShow(a *app, args []string) error {
	fs := a.flags("show")
	history := fs.Bool("history", false, i18n.T("flag.memory.history"))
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
	out, err := t.Get(mcpserver.GetIn{IDs: pos, History: *history, Full: true})
	if err != nil {
		return err
	}
	if a.wantJSON(*asJSON) {
		return a.json(out)
	}
	m := out.Items[0]
	if m.Space == mcpserver.SpaceCloud {
		fmt.Fprintln(a.stdout, i18n.T("cli.memory.in_cloud"))
	}
	fmt.Fprintf(a.stdout, "%s · %s · %s · %s · v%d\n%s\n\n%s\n", m.ID, kindName(m.Kind), stateName(m.State), m.AppliesTo, m.Version, m.Title, m.Body)
	if len(m.Tags) > 0 {
		fmt.Fprintln(a.stdout, "\n"+i18n.T("cli.memory.tags", strings.Join(m.Tags, ", ")))
	}
	for _, src := range m.Sources {
		fmt.Fprintln(a.stdout, i18n.T("cli.memory.source", src.Kind, src.Ref, oneLine(src.Excerpt, 80)))
	}
	for _, l := range m.Links {
		fmt.Fprintln(a.stdout, i18n.T("cli.memory.link", l))
	}
	for _, v := range out.History[m.ID] {
		fmt.Fprintf(a.stdout, "v%d %s %s %s %s\n", v.Version.Version, time.UnixMilli(v.At).Format("2006-01-02 15:04"), v.Action, v.Reason, v.ChangeID)
	}
	return nil
}

func (a *app) printUpdated(out mcpserver.MemoryOut, asJSON bool) error {
	if a.wantJSON(asJSON) {
		return a.json(out)
	}
	m := out.Memory
	fmt.Fprintln(a.stdout, i18n.T("cli.memory.updated", m.ID, stateName(m.State), m.Version, m.Title))
	a.tellUnsent(out.Unsent)
	return nil
}

func cmdEdit(a *app, args []string) error {
	fs := a.flags("edit")
	title := fs.String("title", "", i18n.T("flag.edit.title"))
	body := fs.String("body", "", i18n.T("flag.edit.body"))
	bodyFile := fs.String("body-file", "", i18n.T("flag.edit.body_file"))
	var tags, links, unlinks multiFlag
	fs.Var(&tags, "tag", i18n.T("flag.edit.tag"))
	fs.Var(&links, "link", i18n.T("flag.edit.link"))
	fs.Var(&unlinks, "unlink", i18n.T("flag.edit.unlink"))
	note := fs.String("note", "", i18n.T("flag.edit.note"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if len(pos) != 1 || (set["body"] && set["body-file"]) {
		return errUsage
	}
	in := mcpserver.UpdateIn{ID: pos[0], Reason: *note}
	if set["title"] {
		in.Title = title
	}
	switch {
	case set["body"]:
		in.Body = body
	case set["body-file"]:
		b, err := os.ReadFile(*bodyFile)
		if err != nil {
			return err
		}
		text := string(b)
		in.Body = &text
	}
	if set["tag"] {
		t := []string(tags)
		in.Tags = &t
	}
	for _, id := range links {
		in.Link = append(in.Link, mcpserver.LinkIn{ID: id, Note: *note})
	}
	for _, id := range unlinks {
		in.Unlink = append(in.Unlink, mcpserver.UnlinkIn{ID: id, Reason: *note})
	}
	if in.Title == nil && in.Body == nil && in.Tags == nil && len(in.Link) == 0 && len(in.Unlink) == 0 {
		return errUsage
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	out, err := t.Update(in)
	if err != nil {
		return err
	}
	return a.printUpdated(out, *asJSON)
}

func cmdExport(a *app, args []string) error {
	fs := a.flags("export")
	format := fs.String("format", "jsonl", "jsonl | md")
	out := fs.String("out", "", i18n.T("flag.export.out"))
	all := fs.Bool("all", false, i18n.T("flag.export.all"))
	fromCloud := fs.Bool("cloud", false, i18n.T("flag.export.cloud"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 || (*format != "jsonl" && *format != "md") {
		return errUsage
	}
	var s *memory.Store
	if *fromCloud {
		s, err = a.cloudCopy()
	} else {
		s, err = openStore()
	}
	if err != nil {
		return err
	}
	defer s.Close()
	var states []string
	if *all {
		states = memory.States
	}
	ms, err := s.Export(states...)
	if err != nil {
		return err
	}
	var unsent []string // 서버에 아직 없는 기억(--cloud)
	for _, m := range ms {
		if s.Unsent(m.ID) {
			unsent = append(unsent, m.ID)
		}
	}
	if len(unsent) > 0 { // 내보낸 줄의 꼴은 바꾸지 않는다
		fmt.Fprintln(a.stderr, i18n.T("cli.export.unsent", strings.Join(unsent, ", ")))
	}
	var where string
	switch *format {
	case "jsonl":
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		for _, m := range ms {
			if err := enc.Encode(m); err != nil {
				return err
			}
		}
		if *out == "" { // stdout이 기본이다(파이프로 넘긴다)
			_, err := io.WriteString(a.stdout, b.String())
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*out), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(*out, []byte(b.String()), 0o600); err != nil {
			return err
		}
		where = *out
	case "md":
		where = *out
		if where == "" {
			where = "orbit-mem-export-" + time.Now().Format("20060102")
		}
		if err := exportMarkdown(where, ms, unsent...); err != nil {
			return err
		}
	}
	if a.wantJSON(*asJSON) {
		return a.json(map[string]any{"format": *format, "out": where, "count": len(ms)})
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.export.done", len(ms), where))
	return nil
}

// exportMarkdown writes one <id>.md per memory and an index.md into dir.
func exportMarkdown(dir string, ms []memory.Memory, unsent ...string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var index strings.Builder
	index.WriteString("# orbit-mem\n\n")
	for _, m := range ms {
		var b strings.Builder
		fmt.Fprintf(&b, "# %s\n\n", m.Title)
		fmt.Fprintf(&b, "- id: %s\n- kind: %s\n- state: %s\n- scope: %s\n", m.ID, m.Kind, m.State, m.Scope)
		if slices.Contains(unsent, m.ID) {
			fmt.Fprintf(&b, "- %s\n", i18n.T("cli.unsent_mark"))
		}
		if m.Project != "" {
			fmt.Fprintf(&b, "- project: %s\n", m.Project)
		}
		fmt.Fprintf(&b, "- version: %d\n- created: %s\n- updated: %s\n", m.Version, time.UnixMilli(m.CreatedAt).Format(time.RFC3339), time.UnixMilli(m.UpdatedAt).Format(time.RFC3339))
		if len(m.Tags) > 0 {
			fmt.Fprintf(&b, "- tags: %s\n", strings.Join(m.Tags, ", "))
		}
		if m.SupersededBy != "" {
			fmt.Fprintf(&b, "- superseded by: [%s](%s.md)\n", m.SupersededBy, m.SupersededBy)
		}
		if m.Body != "" {
			b.WriteString("\n" + strings.TrimRight(m.Body, "\n") + "\n")
		}
		if len(m.Sources) > 0 {
			b.WriteString("\n## Sources\n\n")
			for _, src := range m.Sources {
				fmt.Fprintf(&b, "- %s %s %s\n", src.Kind, src.Ref, oneLine(src.Excerpt, 200))
			}
		}
		if len(m.Links) > 0 {
			b.WriteString("\n## Links\n\n")
			for _, l := range m.Links {
				fmt.Fprintf(&b, "- [%s](%s.md) %s\n", l.MemoryID, l.MemoryID, l.Note)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(m.ID)+".md"), []byte(b.String()), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(&index, "- [%s](%s.md) · %s · %s\n", m.Title, m.ID, m.Kind, m.State)
	}
	return os.WriteFile(filepath.Join(dir, "index.md"), []byte(index.String()), 0o600)
}

type importSkip struct {
	ID     string `json:"id,omitempty"`
	Line   int    `json:"line"`
	Reason string `json:"reason"` // exists | duplicate | invalid
}

type importReport struct {
	DryRun   bool         `json:"dryRun"`
	Imported []string     `json:"imported"`
	Skipped  []importSkip `json:"skipped"`
	Linked   int          `json:"linked"`
	Snapshot string       `json:"snapshot,omitempty"`
	// PinDropped are the memories that left the always-on core because the one that replaced them in their topic
	// could not take the place.
	PinDropped []memory.PinDrop `json:"pinDropped,omitempty"`
}

// importPinDropLine says, for a person, which memory lost its core place in an import and why.
func importPinDropLine(d memory.PinDrop) string {
	if d.Reason == memory.PinReasonCoreFull {
		return i18n.T("cli.import.pin_dropped_full", d.Memory, d.Heir)
	}
	return i18n.T("cli.import.pin_dropped", d.Memory, d.Heir)
}

// cmdImport adds the memories of an exported jsonl: a new id is added as it was (history
// "import"), an id that is there, a same-titled memory or a broken line is skipped and named.
// Links between memories that are both there afterwards are added too.
func cmdImport(a *app, args []string) error {
	fs := a.flags("import")
	dry := fs.Bool("dry-run", false, i18n.T("flag.import.dry_run"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage
	}
	f, err := os.Open(pos[0])
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	rep := importReport{DryRun: *dry, Imported: []string{}, Skipped: []importSkip{}}
	if !*dry {
		if rep.Snapshot, err = s.Snapshot(paths().Backups(), "before-import"); err != nil {
			return err
		}
	}
	reason := memory.ImportReason(filepath.Base(pos[0]))
	var added []memory.Memory
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			rep.Skipped = append(rep.Skipped, importSkip{Line: line, Reason: memory.ImportInvalid})
			continue
		}
		res, err := s.ImportWith(m, reason, *dry)
		if err != nil {
			return err
		}
		if res.Status != memory.ImportDone {
			rep.Skipped = append(rep.Skipped, importSkip{ID: m.ID, Line: line, Reason: res.Status})
			continue
		}
		rep.PinDropped = append(rep.PinDropped, res.PinDropped...)
		rep.Imported = append(rep.Imported, m.ID)
		added = append(added, m)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, m := range added {
		if *dry {
			break
		}
		for _, l := range m.Links {
			if !s.Exists(l.MemoryID) {
				continue
			}
			if _, made, err := s.Link(memory.LinkInput{From: m.ID, To: l.MemoryID, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason}); err == nil && made {
				rep.Linked++
			}
		}
	}
	if a.wantJSON(*asJSON) {
		return a.json(rep)
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.import.done", len(rep.Imported), len(rep.Skipped), rep.Linked))
	for _, sk := range rep.Skipped {
		fmt.Fprintln(a.stdout, i18n.T("cli.import.skipped", sk.Line, sk.ID, sk.Reason))
	}
	for _, d := range rep.PinDropped {
		fmt.Fprintln(a.stdout, importPinDropLine(d))
	}
	if *dry {
		fmt.Fprintln(a.stdout, i18n.T("cli.import.dry_run"))
	}
	return nil
}

func cmdActivity(a *app, args []string) error {
	fs := a.flags("activity")
	host := fs.String("host", "", i18n.T("flag.activity.host"))
	project := fs.String("project", "", i18n.T("flag.activity.project"))
	since := fs.String("since", "", i18n.T("flag.activity.since"))
	limit := fs.Int("n", 20, i18n.T("flag.max"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	out, err := t.Activity(mcpserver.ActivityIn{Query: strings.Join(pos, " "), Host: *host, Project: *project, Since: *since, Limit: *limit})
	if err != nil {
		return err
	}
	if a.wantJSON(*asJSON) {
		return a.json(out)
	}
	for _, r := range out.Items {
		fmt.Fprintf(a.stdout, "%s  %-6s %-8s %s  %s  %s\n", time.UnixMilli(r.LastAt).Format("2006-01-02 15:04"), r.Host, r.Launcher, r.Session,
			oneLine(r.Project, 40), oneLine(r.FirstPrompt, 80))
	}
	if len(out.Items) == 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.activity.none"))
	}
	return nil
}

// stdinIsTerminal says whether forget may ask on stdin; a test swaps it to take the asking path.
var stdinIsTerminal = isTerminal

// forgetResult is what `forget` prints as JSON.
type forgetResult struct {
	Forgotten []string `json:"forgotten"`
	Touched   []string `json:"touched,omitempty"`
}

// agentShell says whether this shell belongs to an AI agent: Claude Code's shell tool sets CLAUDECODE=1, other agent
// shells AI_AGENT, and Codex's CODEX_THREAD_ID (명세 22절·계획 P-13). A person's own terminal has none of them.
func agentShell() bool {
	return os.Getenv("CLAUDECODE") == "1" || strings.TrimSpace(os.Getenv("AI_AGENT")) != "" || strings.TrimSpace(os.Getenv("CODEX_THREAD_ID")) != ""
}

// besides are the stores that plan deletes nothing from and that may have the text of its memories all the same: this
// computer's own, where a memory was before it moved, and the replica, whose session bundles show what was not sent yet. A
// memory the server deletes is erased from the replica when it is received.
func besides(own *memory.Store, d cloud.Dir, plan cloud.ForgetPlan) (stores []*memory.Store, end func()) {
	if len(plan.Local) > 0 {
		if replica, info, err := memory.OpenRead(d.DB()); err == nil {
			if info.State == memory.SchemaOK {
				return []*memory.Store{own, replica}, func() { replica.Close() }
			}
			replica.Close()
		}
	}
	return []*memory.Store{own}, func() {}
}

// cmdForget deletes memories for good. A person runs it: it first shows each memory's id and title, and
// without --yes it changes nothing (on a terminal it asks). It calls Store.Forget itself instead of the MCP
// tool, as core --pin does: the writer is ORBIT_ACTOR (default user). Only the person forgets here: an AI or an
// automation that runs it from a shell (ORBIT_ACTOR=ai·automation) is refused before anything is read, with or
// without --quote (AI는 치움만, 영구 삭제는 사람만).
func cmdForget(a *app, args []string) error {
	fs := a.flags("forget")
	reason := fs.String("reason", "", i18n.T("flag.forget.reason"))
	quote := fs.String("quote", "", i18n.T("flag.forget.quote"))
	yes := fs.Bool("yes", false, i18n.T("flag.forget.yes"))
	asJSON := fs.Bool("json", false, i18n.T("flag.json"))
	ids, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return errUsage
	}
	if actorOf("", memory.ActorUser) != memory.ActorUser {
		return i18n.Errorf("cli.forget.not_person")
	}
	if agentShell() {
		return i18n.Errorf("cli.forget.agent_shell")
	}
	t, s, err := tools()
	if err != nil {
		return err
	}
	defer s.Close()
	wantJSON := a.wantJSON(*asJSON)
	// 미리 보기·확인 질문·취소 글은 JSON이어야 하는 stdout을 더럽히지 않게 JSON 모드에서는 stderr로 보낸다.
	preview := a.stdout
	if wantJSON {
		preview = a.stderr
	}
	var lines []string
	var mine, theirs []string // 이 기기의 것과 클라우드의 것
	asked := map[string]bool{}
	d := cloudDir()
	inList, err := d.UnsentWrites()
	if err != nil {
		return err
	}
	erasing, err := d.Erasing()
	if err != nil {
		return err
	}
	replica, end := t.Space()
	defer end()
	var both []string // 양쪽에 있는 것: 완전히 지우라는 것은 어디에 있든 지우라는 것이다
	for _, id := range ids {
		id = strings.TrimSpace(id)
		asked[id] = true
		if m, err := s.Get(id); err == nil {
			if replica != nil && replica.Exists(id) {
				lines = append(lines, i18n.T("cli.forget.item_both", m.ID, oneLine(m.Title, 100)))
				both, theirs = append(both, id), append(theirs, id)
			} else {
				lines = append(lines, i18n.T("cli.forget.item", m.ID, oneLine(m.Title, 100)))
			}
		} else if t.InCloud(id) {
			title := ""
			if got, err := t.Get(mcpserver.GetIn{IDs: []string{id}}); err == nil {
				title = got.Items[0].Title
			}
			lines = append(lines, i18n.T("cli.forget.item_cloud", id, oneLine(title, 100)))
			theirs = append(theirs, id)
			continue
		} else if i := slices.IndexFunc(inList, func(u cloud.Unsent) bool { return u.Memory == id }); i >= 0 {
			// 서버가 받지 않은 새 기억처럼 목록에만 있는 것이다.
			lines = append(lines, i18n.T("cli.forget.item_cloud", id, oneLine(inList[i].Title, 100)))
			theirs = append(theirs, id)
			continue
		} else if slices.Contains(erasing, id) {
			lines = append(lines, i18n.T("cli.forget.item_left", id))
			theirs = append(theirs, id)
			continue
		} else {
			lines = append(lines, i18n.T("cli.forget.item_missing", id))
		}
		mine = append(mine, id)
	}
	// 글이 같아 함께 지워지는 것도 묻기 전에 보인다.
	also := func(from *memory.Store, set []string, say func(id, title string) string) ([]string, error) {
		all, err := from.ForgetSet(set)
		if err != nil {
			return nil, err
		}
		for _, id := range all {
			if asked[id] {
				continue
			}
			if m, err := from.Get(id); err == nil {
				lines = append(lines, say(id, oneLine(m.Title, 100)))
			}
		}
		return all, nil
	}
	if len(mine) > 0 {
		if _, err := also(s, mine, func(id, title string) string { return i18n.T("cli.forget.item_same", id, title) }); err != nil {
			return err
		}
	}
	var plan cloud.ForgetPlan
	if len(theirs) > 0 {
		all := theirs
		if replica != nil {
			if all, err = also(replica, theirs, func(id, title string) string { return i18n.T("cli.forget.item_same_cloud", id, title) }); err != nil {
				return err
			}
		}
		if plan, err = d.PlanForget(all); err != nil {
			return err
		}
		// 여기서 보내 보지 않는다: 보내는 것에 지우려는 글이 들어 있다.
		if len(plan.Unsure) > 0 {
			return i18n.Errorf("cli.forget.unsure", strings.Join(plan.Unsure, ", "))
		}
		// 서버에는 사람이 가리킨 것만 보낸다: 함께 지울 것은 서버가 넓힌다.
		if named := slices.DeleteFunc(slices.Clone(plan.Server), func(id string) bool { return !asked[id] }); len(named) > 0 {
			plan.Server = named
		}
	}
	// 읽기만 할 수 있는 연결이 이 컴퓨터의 것까지 못 지우게 하지 않는다. 클라우드에만 있는 것이 섞였으면 아무것도 지우지 않는다.
	hereOnly := func(err error) bool {
		return errors.Is(err, mcpserver.ErrReadOnly) && len(plan.Local) == 0 && !slices.ContainsFunc(plan.Server, func(id string) bool { return !slices.Contains(both, id) })
	}
	fmt.Fprintln(preview, i18n.T("cli.forget.plan", len(lines)))
	for _, line := range lines {
		fmt.Fprintln(preview, line)
	}
	if len(plan.Server) > 0 { // 지우지 못할 것을 확인해 달라고 묻지 않는다
		if err := mustWrite(context.Background(), d); hereOnly(err) {
			fmt.Fprintln(preview, i18n.T("cli.forget.both_read", strings.Join(plan.Server, ", ")))
			plan = cloud.ForgetPlan{}
		} else if err != nil {
			return err
		}
	}
	fmt.Fprintln(preview, i18n.T("cli.forget.kept"))
	if !*yes {
		if !stdinIsTerminal(a.stdin) {
			fmt.Fprintln(a.stderr, i18n.T("cli.forget.need_yes"))
			return exitCode(1)
		}
		fmt.Fprint(preview, i18n.T("cli.forget.ask"))
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Fprintln(preview, i18n.T("cli.forget.cancelled"))
			return nil
		}
	}
	var res memory.ForgetResult
	if len(plan.Server)+len(plan.Local) > 0 { // 서버에 닿지 못할 수 있는 쪽을 먼저 한다: 이 컴퓨터의 것은 그 뒤다
		beside, end := besides(s, d, plan)
		defer end()
		for _, st := range beside { // 지우기보다 먼저 적는다: 지운 뒤에 꺼져도 남는다
			if err := st.DeletedElsewhere(); err != nil {
				return err
			}
		}
		out, err := d.Forget(plan, *reason, strings.TrimSpace(*quote))
		eraseMoved(s)
		for _, st := range beside {
			_ = st.DeletedElsewhere() // 지우는 사이에 적힌 묶음까지. 못 해도 앞의 표시가 있다
			_ = st.EraseLeft()
		}
		if hereOnly(err) { // 이 컴퓨터가 아직 듣지 못한 사이에 바뀌었다
			fmt.Fprintln(preview, i18n.T("cli.forget.both_read", strings.Join(plan.Server, ", ")))
		} else if err != nil {
			a.sayForgotten(err, out.Forgotten, plan, mine)
			return err
		}
		res.Forgotten, res.Touched = out.Forgotten, out.Touched
	}
	if len(mine) > 0 {
		out, err := s.Forget(memory.ForgetInput{
			IDs:    mine,
			Reason: *reason,
			Who:    memory.Who{Actor: actorOf("", memory.ActorUser), UserQuote: strings.TrimSpace(*quote)},
		})
		if err != nil {
			if len(res.Forgotten) > 0 {
				fmt.Fprintln(a.stderr, i18n.T("cli.forget.cloud_done", strings.Join(res.Forgotten, ", ")))
			}
			return err
		}
		for _, id := range out.Forgotten {
			if !slices.Contains(res.Forgotten, id) {
				res.Forgotten = append(res.Forgotten, id)
			}
		}
		res.Touched = append(res.Touched, out.Touched...)
	}
	// 기억은 이미 지워졌다. 벡터를 못 지운 것은 알리기만 한다: 다음 채우기가 없는 기억의 벡터를 지운다.
	if err := pack.Forget(paths().Home, res.Forgotten); err != nil {
		fmt.Fprintln(a.stderr, i18n.T("cli.forget.vectors_left", err))
	}
	if wantJSON {
		return a.json(forgetResult{Forgotten: res.Forgotten, Touched: res.Touched})
	}
	fmt.Fprintln(a.stdout, i18n.T("cli.forget.done", len(res.Forgotten), strings.Join(res.Forgotten, ", ")))
	if len(res.Touched) > 0 {
		fmt.Fprintln(a.stdout, i18n.T("cli.forget.touched", strings.Join(res.Touched, ", ")))
	}
	return nil
}

// sayForgotten says, before err of cloud.Dir.Forget, what it deleted all the same and what is left to do. mine are the memories of
// this computer, which were to be deleted after it.
func (a *app) sayForgotten(err error, forgotten []string, plan cloud.ForgetPlan, mine []string) {
	if len(forgotten) == 0 {
		return
	}
	not := func(ids, in []string) []string {
		return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(in, id) })
	}
	rest := not(slices.Concat(plan.Server, mine), forgotten)
	if _, left := errors.AsType[*cloud.TextLeft](err); !left {
		fmt.Fprintln(a.stderr, i18n.T("cli.forget.partly", strings.Join(forgotten, ", "), strings.Join(rest, ", ")))
		return
	}
	// 서버의 것까지 갔으면 이 컴퓨터에만 있던 것은 다 지웠다. 그 id는 이제 없으니 다시 적게 하지 않는다.
	if there := not(forgotten, plan.Local); len(there) > 0 {
		fmt.Fprintln(a.stderr, i18n.T("cli.forget.list_left", strings.Join(slices.Concat(there, rest), " ")))
	} else {
		fmt.Fprintln(a.stderr, i18n.T("cli.forget.files_left", strings.Join(slices.Concat(forgotten, rest), " ")))
	}
	if len(rest) > 0 {
		fmt.Fprintln(a.stderr, i18n.T("cli.forget.rest", strings.Join(rest, ", ")))
	}
}
