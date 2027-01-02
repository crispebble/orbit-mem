// Command orbit-mem is the shared memory of this computer for AI hosts: memories with
// their sources, the activity log of host sessions, and its own Claude Code and
// Codex plugin (the memory MCP server, hooks and skills) that it builds and
// registers itself. A host without hooks or MCP uses orbit-mem host (the host
// contract: one JSON request in, one JSON result out) or its older names
// orbit-mem inject and orbit-mem tool. It never runs a model that writes
// text or a headless host and knows no other product: the model-free tidy runs once a day behind the session-start
// hook. The one model it runs is that of the optional search model pack (orbit-mem pack), which scores memories.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

type command struct {
	name, usage string // usage is a catalog key
	run         func(a *app, args []string) error
}

var errUsage = i18n.Err("cli.err.usage")

// exitCode ends orbit-mem with a child's exit code without printing anything.
type exitCode int

func (c exitCode) Error() string { return "" }

func commands() []command {
	return []command{
		{"version", "usage.version", cmdVersion},
		{"install", "usage.install", cmdInstall},
		{"update", "usage.update", cmdUpdate},
		{"uninstall", "usage.uninstall", cmdUninstall},
		{"doctor", "usage.doctor", cmdDoctor},
		{"host-memory", "usage.host-memory", cmdHostMemory},
		{"search", "usage.search", cmdSearch},
		{"show", "usage.show", cmdShow},
		{"list", "usage.list", cmdList},
		{"edit", "usage.edit", cmdEdit},
		{"remove", "usage.remove", cmdRemove},
		{"stale", "usage.stale", cmdRemove}, // remove의 옛 이름
		{"revert", "usage.revert", cmdRevert},
		{"restore", "usage.restore", cmdRestore},
		{"history", "usage.history", cmdHistory},
		{"forget", "usage.forget", cmdForget},
		{"export", "usage.export", cmdExport},
		{"import", "usage.import", cmdImport},
		{"activity", "usage.activity", cmdActivity},
		{"proposals", "usage.proposals", cmdProposals},
		{"mcp", "usage.mcp", cmdMCP},
		{"hook", "usage.hook", cmdHook},
		{"host", "usage.host", cmdHost},
		{"inject", "usage.inject", cmdInject},
		{"tool", "usage.tool", cmdTool},
		{"why", "usage.why", cmdWhy},
		{"place", "usage.place", cmdPlace},
		{"core", "usage.core", cmdCore},
		{"product", "usage.product", cmdProduct},
		{"plugin", "usage.plugin", cmdPlugin},
		{"config", "usage.config", cmdConfig},
		{"backup", "usage.backup", cmdBackup},
		{"tidy", "usage.tidy", cmdTidy},
		{"migrate", "usage.migrate", cmdMigrate},
		{"stats", "usage.stats", cmdStats},
		{"ledger", "usage.ledger", cmdLedger},
		{"audit", "usage.audit", cmdAudit},
		{"bench", "usage.bench", cmdBench},
		{"pack", "usage.pack", cmdPack},
		{"login", "usage.login", cmdLogin},
		{"connect", "usage.connect", cmdConnect},
		{"disconnect", "usage.disconnect", cmdDisconnect},
		{"cloud", "usage.cloud", cmdCloud},
	}
}

func (a *app) usage() {
	fmt.Fprintln(a.stderr, i18n.T("cli.usage_head"))
	for _, c := range commands() {
		fmt.Fprintln(a.stderr, "  "+i18n.T(c.usage))
	}
}

func (a *app) main(args []string) int {
	i18n.Set(i18n.Resolve(os.Getenv(i18n.EnvVar), config.Language(paths().Config())))
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		a.usage()
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	for _, c := range commands() {
		if c.name != args[0] {
			continue
		}
		err := c.run(a, args[1:])
		if err == nil {
			if changesMemories(args) {
				packChanged(loadConfig)()
			}
			return 0
		}
		var code exitCode
		if errors.As(err, &code) {
			return int(code)
		}
		if errors.Is(err, flag.ErrHelp) { // a.flags already printed the usage
			return 2
		}
		if errors.Is(err, errUsage) {
			fmt.Fprintln(a.stderr, i18n.T("cli.usage_line", i18n.T(c.usage)))
			return 2
		}
		fmt.Fprintln(a.stderr, "orbit-mem "+c.name+": "+sqlitedb.Told(err, config.Home()).Error())
		return 1
	}
	fmt.Fprintln(a.stderr, i18n.T("cli.unknown_command", args[0]))
	a.usage()
	return 2
}

func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	cmd, _, _ := strings.Cut(name, " ")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), i18n.T("cli.usage_line", i18n.T("usage."+cmd)))
		fs.PrintDefaults()
	}
	return fs
}

// parse lets flags appear after positional arguments too.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func (a *app) json(v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// signalContext ends with Ctrl-C, which then no longer ends the program by itself. Tests replace it.
var signalContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	a := &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	os.Exit(a.main(os.Args[1:]))
}
