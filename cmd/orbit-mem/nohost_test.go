package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// execAllowed are the files that may import os/exec, and why. None of them runs a host or a model that writes text.
var execAllowed = map[string]string{
	"internal/install/install.go":     "registers the plugin in the hosts (claude plugin …, codex config) and removes the old OS schedule (launchctl, schtasks)",
	"cmd/orbit-mem/ops_cmds.go":       "LookPath only: which orbit-mem is on PATH (install, doctor)",
	"internal/project/project.go":     "git: resolves a working directory to its project",
	"cmd/orbit-mem/backup_cmd.go":     "starts itself (orbit-mem backup auto) for the session-start hook's daily copy",
	"cmd/orbit-mem/update_cmd.go":     "runs the new orbit-mem's install after update replaced the binary (to match the host plugins); not a model run",
	"cmd/orbit-mem/detach_unix.go":    "detaches that orbit-mem backup auto process from the hook",
	"cmd/orbit-mem/detach_windows.go": "detaches that orbit-mem backup auto process from the hook",
	"cmd/orbit-mem/login_cmd.go":      "opens the login page in the person's browser (open, xdg-open, rundll32), the address as one argument; not a model run",
	"internal/pack/runner.go":         "runs the encoder of the search model pack the user installed (orbit-mem-encoder): on this computer it turns the text of a memory into a vector for finds, and it writes no text",
}

// hostArgs are argument literals of a headless host run: claude -p … and codex exec ….
var hostArgs = []string{"-p", "--print", "--output-format", "--ephemeral", "--strict-mcp-config", "--mcp-config", "--allowedTools",
	"--no-session-persistence", "--skip-git-repo-check", "--dangerously-skip-permissions"}

// K2: orbit-mem keeps the memory and never runs a headless host or a model that writes text (the model
// retrospectives were removed); the one program it runs over memories is the encoder of the
// optional search model pack. No file imports os/exec unless the allow-list says
// why, and no file carries the argument literals of a headless host run. orbit-mem calls no
// orb either (no "orb" literal): other tools call orbit-mem, never the other way.
func TestNoHostCalls(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if name := d.Name(); rel != "." && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "plugin") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "os/exec" {
				if _, ok := execAllowed[rel]; !ok {
					t.Errorf("%s imports os/exec: orbit-mem does not start host processes (add it to execAllowed only with a reason that is not a model run)", rel)
				}
			}
		}
		var codexExec bool
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(lit.Value)
			for _, a := range hostArgs {
				if s == a {
					t.Errorf("%s:%d has the headless host argument %q", rel, fset.Position(lit.Pos()).Line, s)
				}
			}
			codexExec = codexExec || s == "exec"
			if s == "orb" || s == "orb.exe" || strings.Contains(s, "ORBIT_ORB") {
				t.Errorf("%s:%d has the literal %q: orbit-mem does not call orbit-code's orb", rel, fset.Position(lit.Pos()).Line, s)
			}
			return true
		})
		if codexExec {
			t.Errorf(`%s has the literal "exec" (codex exec): orbit-mem does not run codex`, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 50 {
		t.Fatalf("checked only %d files: wrong module root %s", checked, root)
	}
}
