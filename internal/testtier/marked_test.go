package testtier

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/crispebble/orbit-mem"

// boundaryCalls cross a real boundary: a SQLite database, a process, a localhost server.
// The key is the import path, the value the functions of it.
var boundaryCalls = map[string][]string{
	"database/sql":      {"Open"},
	"os/exec":           {"Command", "CommandContext"},
	"net/http/httptest": {"NewServer", "NewTLSServer", "NewUnstartedServer"},
}

// localHeavy are helpers that make a test heavy without a boundary call of their own, by
// directory. In cmd/orbit-mem, home makes the $ORBIT_HOME the commands open the database in.
var localHeavy = map[string][]string{
	"cmd/orbit-mem": {"home"},
}

// 끝 기준: 시험 파일에서 무거운 호출을 하는 함수는 모두 testtier.Heavy로 표지가 붙어 있다(직접,
// 또는 표지가 붙은 같은 패키지 도우미를 불러서). 무거운 호출은 DB 열기·하위 프로세스·localhost
// 서버이고, 그것을 하는 제품 함수(memory.Open, bench.Prepare 등)를 부르는 것도 같다.
// 그래서 `go test -short ./...`는 가벼운 층만 돈다.
func TestHeavyCallsAreMarked(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	bad := analyze(fset, parseModule(t, fset, root))
	if len(bad) > 0 {
		t.Fatalf("무거운 호출을 하는데 testtier.Heavy 표지가 없는 함수 %d개:\n%s", len(bad), strings.Join(bad, "\n"))
	}
}

// 끝 기준: 검사는 표지 없는 무거운 시험을 실제로 잡는다(도우미·제품 함수를 거쳐도). 표지는 무거운
// 호출보다 앞선 함수 맨 위 문장이어야 한다: 클로저·if 안의 표지, testing.Short()만 부르는 것은 표지가 아니다.
func TestAnalyze_표지_없는_무거운_시험을_잡는다(t *testing.T) {
	src := map[string]map[string]string{
		"internal/store": {"store.go": `package store
import "database/sql"
func Open(p string) error { _, err := sql.Open("sqlite", p); return err }
func open2(p string) error { return Open(p) }
func Reopen(p string) error { return open2(p) }
func Pure() int { return 1 }`},
		"internal/use": {"use_test.go": `package use
import (
	"testing"
	"github.com/crispebble/orbit-mem/internal/store"
	"github.com/crispebble/orbit-mem/internal/testtier"
)
func TestDirect(t *testing.T) { store.Open("x") }
func TestViaProduct(t *testing.T) { store.Reopen("x") }
func TestMarked(t *testing.T) { testtier.Heavy(t, "SQLite"); store.Open("x") }
func helper(t *testing.T) { t.Helper(); testtier.Heavy(t, "SQLite"); store.Open("x") }
func TestViaMarkedHelper(t *testing.T) { helper(t) }
func plain() { store.Open("x") }
func TestViaPlainHelper(t *testing.T) { plain() }
func TestPure(t *testing.T) { store.Pure() }
func BenchmarkOpen(b *testing.B) { store.Open("x") }
func TestHeavyBeforeMarkedHelper(t *testing.T) { store.Open("x"); helper(t) }
func TestMarkInClosure(t *testing.T) { store.Open("x"); t.Run("a", func(t *testing.T) { testtier.Heavy(t, "x") }) }
func TestMarkInIf(t *testing.T) { store.Open("x"); if true { testtier.Heavy(t, "x") } }
func TestShortOnly(t *testing.T) { store.Open("x"); _ = testing.Short() }
func valued(t *testing.T) int { testtier.Heavy(t, "SQLite"); return 1 }
func TestMarkedHelperFirst(t *testing.T) { helper(t); store.Open("x") }
func TestAssignedMarkedHelperFirst(t *testing.T) { n := valued(t); _ = n; store.Open("x") }
func TestMarkedInLoopBody(t *testing.T) { for i := 0; i < 2; i++ { helper(t); store.Open("x") } }
func TestMarkedInSubtest(t *testing.T) { t.Run("a", func(t *testing.T) { testtier.Heavy(t, "x"); store.Open("x") }) }
func TestUnmarkedSubtest(t *testing.T) { t.Run("a", func(t *testing.T) { store.Open("x") }) }`},
	}
	fset := token.NewFileSet()
	var groups []*group
	for dir, files := range src {
		g := &group{dir: dir}
		for name, body := range files {
			f, err := parser.ParseFile(fset, dir+"/"+name, body, 0)
			if err != nil {
				t.Fatal(err)
			}
			g.name = f.Name.Name
			g.files = append(g.files, file{ast: f, test: strings.HasSuffix(name, "_test.go")})
		}
		groups = append(groups, g)
	}
	got := strings.Join(analyze(fset, groups), "\n")
	for _, want := range []string{"TestDirect", "TestViaProduct", "TestViaPlainHelper",
		"TestHeavyBeforeMarkedHelper", "TestMarkInClosure", "TestMarkInIf", "TestShortOnly", "TestUnmarkedSubtest"} {
		if !strings.Contains(got, " "+want+" ") {
			t.Errorf("%s를 잡지 않았다:\n%s", want, got)
		}
	}
	for _, clean := range []string{"TestMarked", "TestViaMarkedHelper", "helper", "TestPure", "BenchmarkOpen",
		"valued", "TestMarkedHelperFirst", "TestAssignedMarkedHelperFirst", "TestMarkedInLoopBody", "TestMarkedInSubtest"} {
		if strings.Contains(got, " "+clean+" ") {
			t.Errorf("%s는 잡으면 안 된다:\n%s", clean, got)
		}
	}
}

type file struct {
	ast  *ast.File
	test bool
}

// group is one Go package of one directory. An external _test package is its own group: it
// cannot call the other's unexported functions.
type group struct {
	dir   string // 모듈 뿌리 기준, 슬래시
	name  string
	files []file
}

func (g *group) importPath() string { return module + "/" + g.dir }

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatal("go.mod not found")
		}
		dir = up
	}
}

func parseModule(t *testing.T, fset *token.FileSet, root string) []*group {
	t.Helper()
	groups := map[string]*group{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "dist" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		dir := filepath.ToSlash(rel)
		key := dir + " " + f.Name.Name
		g := groups[key]
		if g == nil {
			g = &group{dir: dir, name: f.Name.Name}
			groups[key] = g
		}
		g.files = append(g.files, file{ast: f, test: strings.HasSuffix(p, "_test.go")})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []*group
	for _, g := range groups {
		out = append(out, g)
	}
	return out
}

type call struct{ path, name string } // path가 비면 같은 패키지 함수

// site is one call. pos is where the call ends, when it has run: the arguments run first.
// top is true for a call that runs whenever its function body runs from the start: in a
// statement of the body itself (`f(t)`, `x := f(t)`, `var x = f(t)`, `return f(t)`, the
// init and condition of an if or switch, a statement of a loop body), not inside a branch, a
// defer or a closure.
type site struct {
	call
	pos token.Pos
	top bool
}

// scope is the body of a function or of a closure in it. A closure that takes a testing value
// and is marked (`t.Run(name, func(t *testing.T) { testtier.Heavy(t, …); … })`) skips its own
// heavy calls; those of another closure belong to the function around it.
type scope struct {
	sites  []site
	subs   []*scope
	takesT bool
}

type funcInfo struct {
	g      *group
	decl   *ast.FuncDecl
	test   bool // 시험 파일의 함수
	body   *scope
	heavy  []string
	marked bool
}

type heavySite struct {
	why string
	pos token.Pos
}

func buildScope(body *ast.BlockStmt, takesT bool, resolve func(*ast.CallExpr) (call, bool)) *scope {
	sc := &scope{takesT: takesT}
	top := map[*ast.CallExpr]bool{}
	for _, st := range body.List {
		for _, root := range topExprs(st) {
			ast.Inspect(root, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					return false
				case *ast.CallExpr:
					top[x] = true
				}
				return true
			})
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			sc.subs = append(sc.subs, buildScope(x.Body, len(testingParams(x.Type)) > 0, resolve))
			return false
		case *ast.CallExpr:
			if c, ok := resolve(x); ok {
				sc.sites = append(sc.sites, site{c, x.End(), top[x]})
			}
		}
		return true
	})
	return sc
}

// topExprs are the expressions of st that run whenever st runs.
func topExprs(st ast.Stmt) []ast.Expr {
	switch s := st.(type) {
	case *ast.ExprStmt:
		return []ast.Expr{s.X}
	case *ast.AssignStmt:
		return s.Rhs
	case *ast.ReturnStmt:
		return s.Results
	case *ast.DeclStmt:
		var out []ast.Expr
		if gd, ok := s.Decl.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok {
					out = append(out, vs.Values...)
				}
			}
		}
		return out
	case *ast.IfStmt:
		var out []ast.Expr
		if s.Init != nil {
			out = append(out, topExprs(s.Init)...)
		}
		return append(out, s.Cond)
	case *ast.SwitchStmt:
		var out []ast.Expr
		if s.Init != nil {
			out = append(out, topExprs(s.Init)...)
		}
		if s.Tag != nil {
			out = append(out, s.Tag)
		}
		return out
	case *ast.ForStmt:
		// 몸체가 한 번도 돌지 않으면 그 안의 무거운 호출도 돌지 않는다. 그래서 몸체 문장도 맨 위로 본다.
		var out []ast.Expr
		if s.Init != nil {
			out = append(out, topExprs(s.Init)...)
		}
		if s.Cond != nil {
			out = append(out, s.Cond)
		}
		return append(out, blockExprs(s.Body)...)
	case *ast.RangeStmt:
		return append([]ast.Expr{s.X}, blockExprs(s.Body)...)
	case *ast.BlockStmt:
		return blockExprs(s)
	}
	return nil
}

func blockExprs(b *ast.BlockStmt) []ast.Expr {
	var out []ast.Expr
	for _, st := range b.List {
		out = append(out, topExprs(st)...)
	}
	return out
}

// analyze lists the test functions that make a heavy call and are not marked. A call is heavy
// when it crosses a boundary, or reaches a function of the module that does (by name, through
// any number of functions; methods and function values are not followed). A function is marked
// when a top call of its body (see site), ending no later than its first heavy call, is
// testtier.Heavy or a marked helper.
func analyze(fset *token.FileSet, groups []*group) []string {
	var all []*funcInfo
	local := map[*group]map[string]*funcInfo{}
	for _, g := range groups {
		local[g] = map[string]*funcInfo{}
		for _, f := range g.files {
			imports := importNames(f.ast)
			resolve := func(c *ast.CallExpr) (call, bool) {
				switch fn := c.Fun.(type) {
				case *ast.SelectorExpr:
					if x, ok := fn.X.(*ast.Ident); ok {
						if path, ok := imports[x.Name]; ok {
							return call{path, fn.Sel.Name}, true
						}
					}
				case *ast.Ident:
					return call{"", fn.Name}, true
				}
				return call{}, false
			}
			for _, d := range f.ast.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				fi := &funcInfo{g: g, decl: fd, test: f.test, body: buildScope(fd.Body, takesT(fd), resolve)}
				all = append(all, fi)
				if fd.Recv == nil {
					local[g][fd.Name.Name] = fi
				}
			}
		}
	}
	exported := map[call]*funcInfo{} // 다른 패키지가 부를 수 있는 제품 함수
	for _, g := range groups {
		if strings.HasSuffix(g.name, "_test") {
			continue
		}
		for name, fi := range local[g] {
			if !fi.test && ast.IsExported(name) {
				exported[call{g.importPath(), name}] = fi
			}
		}
	}
	isBoundary := func(c call) bool {
		for _, n := range boundaryCalls[c.path] {
			if n == c.name {
				return true
			}
		}
		return false
	}
	isLocalHeavy := func(fi *funcInfo, name string) bool {
		for _, n := range localHeavy[fi.g.dir] {
			if n == name && fi.decl.Name.Name != n {
				return true
			}
		}
		return false
	}
	// evalScope works out a scope of fi from what is known of the functions it calls: the heavy
	// calls it leaves to the code around it, and whether it is marked.
	var evalScope func(fi *funcInfo, sc *scope) ([]heavySite, bool)
	evalScope = func(fi *funcInfo, sc *scope) ([]heavySite, bool) {
		var heavy []heavySite
		var markPos token.Pos
		for _, st := range sc.sites {
			var callee *funcInfo
			mark := st.path == module+"/internal/testtier" && st.name == "Heavy"
			if st.path == "" {
				callee = local[fi.g][st.name]
				if isLocalHeavy(fi, st.name) && (callee == nil || !callee.marked) {
					heavy = append(heavy, heavySite{st.name, st.pos})
				}
			} else {
				callee = exported[st.call]
				if isBoundary(st.call) {
					heavy = append(heavy, heavySite{shortPath(st.path) + "." + st.name, st.pos})
				}
			}
			if callee != nil && callee != fi {
				// 표지가 붙은 도우미를 부르면 표지다.
				if callee.marked {
					mark = true
				}
				// 무거운 함수를 부르면 무겁다. t를 받아 스스로 표지를 붙일 수 있는 시험 도우미는
				// 그 도우미 자리에서 잡으므로 부르는 쪽으로 올리지 않는다.
				if len(callee.heavy) > 0 && !callee.marked && !(callee.test && takesT(callee.decl)) {
					name := st.name
					if st.path != "" {
						name = shortPath(st.path) + "." + st.name
					}
					heavy = append(heavy, heavySite{name, st.pos})
				}
			}
			if mark && st.top && (!markPos.IsValid() || st.pos < markPos) {
				markPos = st.pos
			}
		}
		for _, sub := range sc.subs {
			if h, marked := evalScope(fi, sub); !(sub.takesT && marked) {
				heavy = append(heavy, h...)
			}
		}
		marked := markPos.IsValid()
		for _, h := range heavy {
			if h.pos < markPos {
				marked = false
			}
		}
		return heavy, marked
	}
	for i := 0; i < 100; i++ {
		changed := false
		for _, fi := range all {
			sites, marked := evalScope(fi, fi.body)
			var heavy []string
			seen := map[string]bool{}
			for _, h := range sites {
				if !seen[h.why] {
					seen[h.why] = true
					heavy = append(heavy, h.why)
				}
			}
			if marked != fi.marked || len(heavy) != len(fi.heavy) {
				changed = true
			}
			fi.heavy, fi.marked = heavy, marked
		}
		if !changed {
			break
		}
	}
	var bad []string
	for _, fi := range all {
		// t를 받지 않는 시험 함수는 부르는 쪽이 맡는다(메서드는 받는 쪽 값의 t로 표지를 붙인다).
		// 성능 시험은 -short와 상관없이 -bench로만 돈다.
		if !fi.test || len(fi.heavy) == 0 || fi.marked || (!takesT(fi.decl) && fi.decl.Recv == nil) || (takesT(fi.decl) && onlyB(fi.decl)) {
			continue
		}
		pos := fset.Position(fi.decl.Pos())
		rel := fi.g.dir + "/" + filepath.Base(pos.Filename)
		bad = append(bad, fmt.Sprintf("%s:%d %s (%s)", rel, pos.Line, funcName(fi.decl), strings.Join(fi.heavy, ", ")))
	}
	sort.Strings(bad)
	return bad
}

func shortPath(p string) string { return p[strings.LastIndex(p, "/")+1:] }

// testingParams lists the testing types of the parameters of ft (T, B, TB, F).
func testingParams(ft *ast.FuncType) []string {
	var out []string
	for _, p := range ft.Params.List {
		typ := p.Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		if sel, ok := typ.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "testing" {
				out = append(out, sel.Sel.Name)
			}
		}
	}
	return out
}

func takesT(fd *ast.FuncDecl) bool { return len(testingParams(fd.Type)) > 0 }

func onlyB(fd *ast.FuncDecl) bool {
	for _, p := range testingParams(fd.Type) {
		if p != "B" {
			return false
		}
	}
	return true
}

func importNames(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		name := shortPath(path)
		if im.Name != nil {
			name = im.Name.Name
		}
		out[name] = path
	}
	return out
}

func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	typ := fd.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if idx, ok := typ.(*ast.IndexExpr); ok {
		typ = idx.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}
