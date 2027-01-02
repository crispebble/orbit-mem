// Package place says where a memory applies and where a session works: the applies-to values (user, product:<name>, product:?, repo:<key>) and their
// stored scope values, the product map that ties repositories and folders to products, and which
// memories a session in a folder sees.
package place

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/crispebble/orbit-mem/internal/project"
)

// Stored scope values. The memories table keeps "global" and "project:<key>" as before (옛 판 실행
// 파일과 회고 제출이 같은 DB를 쓴다); S3 adds the two product forms.
const (
	ScopeGlobal     = "global"
	projectPrefix   = "project:"
	productPrefix   = "product:"
	ScopeUnknown    = "product:?"
	appliesUser     = "user"
	appliesRepo     = "repo:"
	remoteSpecifity = 1 << 20 // 원격 키는 어떤 폴더 줄보다 구체적이다
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// ValidName says whether name can name a product.
func ValidName(name string) bool { return nameRE.MatchString(name) && len(name) <= 64 }

// ValidScope says whether s is a stored scope value: global, project:<key>, product:<name> or product:?.
func ValidScope(s string) bool {
	switch {
	case s == ScopeGlobal, s == ScopeUnknown:
		return true
	case strings.HasPrefix(s, projectPrefix):
		return len(s) > len(projectPrefix)
	case strings.HasPrefix(s, productPrefix):
		return ValidName(s[len(productPrefix):])
	}
	return false
}

// AppliesTo is the applies-to value of a stored scope: global → user, project:<key> → repo:<key>.
func AppliesTo(scope string) string {
	switch {
	case scope == ScopeGlobal:
		return appliesUser
	case strings.HasPrefix(scope, projectPrefix):
		return appliesRepo + scope[len(projectPrefix):]
	}
	return scope
}

// ScopeOf is the stored scope of a full applies-to value (user, repo:<key>, product:<name>, product:?).
func ScopeOf(applies string) (string, bool) {
	switch {
	case applies == appliesUser:
		return ScopeGlobal, true
	case applies == ScopeUnknown:
		return ScopeUnknown, true
	case strings.HasPrefix(applies, appliesRepo) && len(applies) > len(appliesRepo):
		return projectPrefix + applies[len(appliesRepo):], true
	case strings.HasPrefix(applies, productPrefix) && ValidName(applies[len(productPrefix):]):
		return applies, true
	}
	return "", false
}

// ProductOf is the product name of a product:<name> scope, or "".
func ProductOf(scope string) string {
	if strings.HasPrefix(scope, productPrefix) && scope != ScopeUnknown {
		return scope[len(productPrefix):]
	}
	return ""
}

// Product is one product of the map: what ties a folder to it and the words that name it in a request.
type Product struct {
	// Match lines: a git remote key (host/owner/repo) or a folder (starting with / or ~), which may hold
	// * ? […] globs. A folder line matches the folder and everything under it.
	Match []string `json:"match"`
	// Names are words that name the product in a request (the product name always does).
	Names []string `json:"names,omitempty"`
}

// Map is the product map: product name → product (config "products").
type Map map[string]Product

// Validate checks a hand-written product map.
func (m Map) Validate() error {
	fail := func(f string, a ...any) error { return fmt.Errorf("products: "+f, a...) }
	for name, p := range m {
		if !ValidName(name) {
			return fail("%q is not a product name (lowercase letters, digits, . _ -)", name)
		}
		if len(p.Match) == 0 {
			return fail("%s has no match lines", name)
		}
		for _, line := range p.Match {
			line = strings.TrimSpace(line)
			switch {
			case line == "":
				return fail("%s has an empty match line", name)
			case isFolder(line):
				if _, err := path.Match(expand(line, "/h"), "/"); errors.Is(err, path.ErrBadPattern) {
					return fail("%s: bad glob %q", name, line)
				}
			case strings.HasPrefix(line, ".") || strings.ContainsAny(line, "*?[\\ "):
				return fail("%s: %q is neither a git remote key nor a folder starting with / or ~", name, line)
			}
		}
		for _, n := range p.Names {
			if strings.TrimSpace(n) == "" {
				return fail("%s has an empty name", name)
			}
		}
	}
	return nil
}

// IsFolder says whether the key of a scope is a folder, not a git remote.
func IsFolder(key string) bool { return isFolder(key) }

// remoteRE: 호스트(포트까지), 그 뒤에 / 나 :, 그 뒤에 경로. git의 짧은 꼴(host:path)은 사용자 이름이 없으면 :이 그대로 남는다.
var remoteRE = regexp.MustCompile(`^(?:[a-z0-9][a-z0-9._-]*|\[[0-9a-f:.]+\])(?::[0-9]+)?[/:][^\s\p{Cc}]+$`)

// IsRemote says whether key has the form project.NormalizeRemote gives a git remote: a host and then a path, in lower case. A
// folder, a path that climbs (. or ..) and a whole address (scheme://) are not of it.
func IsRemote(key string) bool {
	if isFolder(key) || !remoteRE.MatchString(key) || key != strings.ToLower(key) || strings.Contains(key, "://") {
		return false
	}
	steps := strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == ':' })
	return !slices.Contains(steps, ".") && !slices.Contains(steps, "..")
}

func isFolder(line string) bool {
	return strings.HasPrefix(line, "/") || strings.HasPrefix(line, "~") || filepath.IsAbs(line) || (len(line) > 2 && line[1] == ':' && (line[2] == '/' || line[2] == '\\'))
}

// expand turns ~ into home and the line into a clean slash path.
func expand(line, home string) string {
	line = strings.TrimSpace(line)
	if line == "~" || strings.HasPrefix(line, "~/") || strings.HasPrefix(line, `~\`) {
		line = home + line[1:]
	}
	return path.Clean(filepath.ToSlash(line))
}

// realLine resolves the symbolic links of the part of a folder line before its first glob, as the scope
// of a folder is (project.Resolve), so /tmp/x matches /private/tmp/x on macOS.
func realLine(pat string) string {
	parts := strings.Split(pat, "/")
	i := len(parts)
	for j, seg := range parts {
		if strings.ContainsAny(seg, "*?[") {
			i = j
			break
		}
	}
	head := strings.Join(parts[:i], "/")
	if head == "" {
		return pat
	}
	real, err := filepath.EvalSymlinks(filepath.FromSlash(head))
	if err != nil {
		return pat
	}
	return path.Join(append([]string{filepath.ToSlash(real)}, parts[i:]...)...)
}

// foldCase says whether this computer's folders compare without case: the default file systems of macOS and Windows.
var foldCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

func (m Machine) fold(s string) string {
	if m.FoldCase {
		return strings.ToLower(s)
	}
	return s
}

// Place is where a session works: its scope key ("project:<key>"), the session folder and the products
// the map gives it.
type Place struct {
	Scope    string
	Products []string // 가장 구체적인 줄의 제품, 이름 순. 둘 이상이면 여러 제품 폴더
	// Dir is the session folder as a real slash path (S3 명세 2.2b): the folder whose parents a session
	// inherits the memories of (S3-R2). For a folder scope without a session folder it is the folder.
	Dir   string
	on    Machine
	names map[string][]string
	also  *Place // 같은 폴더를 다른 공간이 부르는 이름(With)
}

// With is p that also sees what q does: one folder, as the memories of two stores name it.
func (p Place) With(q Place) Place {
	p.also = &q
	return p
}

// Multi says whether the folder belongs to several products (a parent folder like ~/work/acme).
func (p Place) Multi() bool { return len(p.Products) > 1 }

// Product is the one product of the folder, or "" when it has none or several.
func (p Place) Product() string {
	if len(p.Products) == 1 {
		return p.Products[0]
	}
	return ""
}

// Label is the scope key without its prefix (the remote key or the folder).
func (p Place) Label() string { return strings.TrimPrefix(p.Scope, projectPrefix) }

// Machine is what a place needs to know of the computer a session's folder is on: its folders are compared by the
// rules of that computer, which is not always the one this process runs on.
type Machine struct {
	Home     string // 홈 폴더의 실제 경로(슬래시)
	FoldCase bool   // 폴더를 대소문자 없이 견준다
	// ID tells the folders of this computer from those of the others that keep memories in the same DB: its folder
	// keys are DeviceKey(ID, folder). Empty for the local product, whose folder keys are the folders themselves.
	ID string
}

const devicePrefix = "@"

// DeviceKey is the key of a folder of device id: @<id>/home/me/app, or @<id>/C:/src/app. The same path on two devices
// is two folders. With no id it is the folder itself.
func DeviceKey(id, folder string) string {
	if id == "" {
		return folder
	}
	return devicePrefix + id + "/" + strings.TrimPrefix(folder, "/")
}

// splitDevice is the device and the folder of a DeviceKey; any other key comes back whole, with no device.
func splitDevice(key string) (id, rest string) {
	if !strings.HasPrefix(key, devicePrefix) {
		return "", key
	}
	id, rest, ok := strings.Cut(key[len(devicePrefix):], "/")
	if !ok || id == "" {
		return "", key
	}
	if !isFolder(rest) { // 드라이브 글자로 시작하지 않으면 /로 시작하던 경로다
		rest = "/" + rest
	}
	return id, rest
}

// ToDevice is the scope and the folder label of a memory of this computer as the memories that several devices share name
// them: a folder becomes one of device id.
func ToDevice(scope, label, id string) (string, string) {
	if key, ok := strings.CutPrefix(scope, projectPrefix); ok && isFolder(key) {
		scope = projectPrefix + DeviceKey(id, key)
	}
	if isFolder(label) {
		label = DeviceKey(id, label)
	}
	return scope, label
}

// DeviceOf is the device whose folder the scope or the label of a memory names (ToDevice), empty when neither names one.
func DeviceOf(scope, label string) string {
	if key, ok := strings.CutPrefix(scope, projectPrefix); ok {
		if id, _ := splitDevice(key); id != "" {
			return id
		}
	}
	id, _ := splitDevice(label)
	return id
}

// FromDevice is ToDevice undone on device id. ok is false for a folder of another device: it is nowhere here.
func FromDevice(scope, label, id string) (_, _ string, ok bool) {
	plain := func(key string) (string, bool) {
		of, rest := splitDevice(key)
		return rest, of == "" || of == id
	}
	ok = true
	if key, is := strings.CutPrefix(scope, projectPrefix); is {
		var mine bool
		key, mine = plain(key)
		scope, ok = projectPrefix+key, mine
	}
	label, mine := plain(label)
	return scope, label, ok && mine
}

// Keyed is a scope key as a session at p means it: a folder is one of its own computer.
func (p Place) Keyed(key string) string {
	if isFolder(key) {
		return DeviceKey(p.on.ID, key)
	}
	return key
}

// ThisMachine is the computer this process runs on.
func ThisMachine() Machine {
	home, _ := os.UserHomeDir()
	return machineAt(home)
}

// machineAt is this computer with home given.
func machineAt(home string) Machine {
	if real, err := filepath.EvalSymlinks(home); err == nil && home != "" {
		home = real // 세션 폴더는 실제 경로다: 홈도 실제 경로로 견준다
	}
	return Machine{Home: path.Clean(filepath.ToSlash(home)), FoldCase: foldCase}
}

// Folder is a session's folder as the caller resolved it: a place is made from it without asking git or keeping
// anything between calls.
type Folder struct {
	Scope string // 범위 키("project:<키>")
	Dir   string // 세션 폴더의 실제 경로. 비우면 폴더 범위의 폴더
	Machine
	// Products are the products the folder's own computer gave it from its product map: that map then decides and the
	// one here is not asked. nil: this side's map decides. Empty but not nil: the folder has no product.
	Products []Named
}

// Named is a product of a folder with the words that name it in a request.
type Named struct {
	Name  string
	Names []string
}

// FolderOf is the folder of a project resolved on this computer.
func FolderOf(p project.Project) Folder {
	return Folder{Scope: p.Scope, Dir: p.Dir, Machine: ThisMachine()}
}

// On is f as device id's folder: how the memories that id's devices share name it. A folder without a remote is told
// apart by its device; a repository is the same one on every device.
func (f Folder) On(id string) Folder {
	f.ID = id
	if key, ok := strings.CutPrefix(f.Scope, projectPrefix); ok && isFolder(key) {
		f.Scope = projectPrefix + DeviceKey(id, key)
	}
	return f
}

// In is the place of a session in folder f, by the product map m.
func In(f Folder, m Map) Place {
	if f.Products != nil {
		m = nil
	}
	p := resolveOn(f.Scope, m, f.Machine)
	if f.Products != nil {
		p.name(f.Products)
	}
	if f.Dir != "" {
		p.Dir = path.Clean(filepath.ToSlash(f.Dir))
	}
	return p
}

// AtIn is In for a folder of this computer with home given. An empty dir is the folder of a folder scope.
func AtIn(scope, dir string, m Map, home string) Place {
	return In(Folder{Scope: scope, Dir: dir, Machine: machineAt(home)}, m)
}

// ResolveIn is the place of a scope key on this computer with home given.
func ResolveIn(scope string, m Map, home string) Place { return resolveOn(scope, m, machineAt(home)) }

// resolveOn is the place of a scope key on computer on. A remote key line matches the scope of a repository with that
// remote; a folder line matches a folder scope that is the folder or under it (a repository with a remote
// is found by its remote key only, S3 명세 2.2). The most specific lines win: a remote key, then the folder
// with the most path segments, a plain folder before a glob of as many; their products are the place's.
func resolveOn(scope string, m Map, on Machine) Place {
	p := Place{Scope: scope, on: on}
	key := strings.TrimPrefix(scope, projectPrefix)
	if scope == "" || key == scope {
		return p
	}
	id, key := splitDevice(key)
	folder := isFolder(key) && id == on.ID // 다른 컴퓨터의 폴더는 이 지도의 폴더 줄에 맞지 않는다
	if folder {
		p.Dir = path.Clean(filepath.ToSlash(key))
	}
	var dirs []string
	if folder {
		for d := path.Clean(filepath.ToSlash(key)); ; d = path.Dir(d) {
			dirs = append(dirs, on.fold(d))
			if next := path.Dir(d); next == d {
				break
			}
		}
	}
	best := 0
	for name, prod := range m {
		spec := 0
		for _, line := range prod.Match {
			line = strings.TrimSpace(line)
			switch {
			case !isFolder(line):
				if !folder && strings.EqualFold(line, key) {
					spec = remoteSpecifity
				}
			case folder:
				pat := on.fold(realLine(expand(line, on.Home)))
				plain := 0
				if !strings.ContainsAny(pat, "*?[") {
					plain = 1
				}
				for _, d := range dirs {
					if ok, _ := path.Match(pat, d); ok {
						spec = max(spec, 2*segments(pat)+plain)
						break
					}
				}
			}
		}
		switch {
		case spec == 0:
		case spec > best:
			best, p.Products = spec, []string{name}
		case spec == best:
			p.Products = append(p.Products, name)
		}
	}
	named := make([]Named, 0, len(p.Products))
	for _, name := range p.Products {
		named = append(named, Named{Name: name, Names: m[name].Names})
	}
	p.name(named)
	return p
}

// name sets the products of the place, by name, with the words that name them.
func (p *Place) name(products []Named) {
	p.Products, p.names = nil, map[string][]string{}
	for _, prod := range products {
		words := []string{strings.ToLower(prod.Name)}
		for _, n := range prod.Names {
			words = append(words, strings.ToLower(strings.TrimSpace(n)))
		}
		if _, ok := p.names[prod.Name]; !ok {
			p.Products = append(p.Products, prod.Name)
		}
		p.names[prod.Name] = words
	}
	sort.Strings(p.Products)
}

func segments(p string) int { return len(strings.Split(strings.Trim(p, "/"), "/")) }

// Sees says whether a memory with this stored scope (and saving folder, for product:?) applies here:
// user everywhere, a product in its folders and in a folder of several products that includes it, a
// repository or a folder (repo:<key>, product:? with its folder) in that repository or folder and in
// every folder under it (S3-R2: the session inherits the memories of its parent folders).
func (p Place) Sees(scope, project string) bool {
	if p.also != nil && p.also.Sees(scope, project) {
		return true
	}
	switch {
	case scope == ScopeGlobal:
		return true
	case scope == ScopeUnknown:
		return project != "" && p.within(project)
	case strings.HasPrefix(scope, productPrefix):
		return slices.Contains(p.Products, scope[len(productPrefix):])
	case strings.HasPrefix(scope, projectPrefix):
		return p.within(scope[len(projectPrefix):])
	}
	return false
}

// within says whether the session works in the repository or folder key: the session's own scope key, or
// a folder that is the session folder or one of its parents. Parents stop below home (the folder right
// under home is the last), and outside home above the top folder (/opt is not a parent, /opt/work is).
func (p Place) within(key string) bool {
	if p.Scope != "" && projectPrefix+key == p.Scope {
		return true
	}
	id, key := splitDevice(key)
	if p.Dir == "" || !isFolder(key) || id != p.on.ID {
		return false
	}
	k, d := p.on.fold(path.Clean(filepath.ToSlash(key))), p.on.fold(p.Dir)
	if k == d {
		return true
	}
	if !strings.HasPrefix(d, strings.TrimSuffix(k, "/")+"/") {
		return false
	}
	home := p.on.Home
	h := p.on.fold(home)
	if home != "" && (d == h || strings.HasPrefix(d, h+"/")) {
		return strings.HasPrefix(k, h+"/")
	}
	return segments(k) >= 2 && !(home != "" && (k == h || strings.HasPrefix(h, k+"/")))
}

// Default is the stored scope of a memory saved here without an applies-to (S3-R1): the folder's product;
// in a folder of several products the one its text names (S3-R2b); else, in a git checkout, this
// repository; else product:? (this folder). A temporary folder is always product:? (S3-R4).
func (p Place) Default(git, temp bool, text string) string {
	switch {
	case temp:
	case p.Product() != "":
		return productPrefix + p.Product()
	case p.Multi() && p.Narrow(text) != "":
		return productPrefix + p.Narrow(text)
	case git && p.Scope != "":
		return p.Scope
	}
	return ScopeUnknown
}

// Local says whether a memory belongs to this folder more than to the user: this repository, the
// folder's product, the products a request names in a folder of several, the folder of a product:?.
func (p Place) Local(scope, project string, named []string) bool {
	if p.also != nil && p.also.Local(scope, project, named) {
		return true
	}
	switch {
	case scope == ScopeGlobal:
		return false
	case strings.HasPrefix(scope, productPrefix) && scope != ScopeUnknown:
		name := scope[len(productPrefix):]
		return (p.Product() == name) || slices.Contains(named, name)
	default:
		return p.Sees(scope, project)
	}
}

// Named are the products of this place that a request names (a product name or one of its names).
func (p Place) Named(prompt string) []string {
	text := strings.ToLower(prompt)
	var out []string
	for _, name := range p.Products {
		for _, w := range p.names[name] {
			if w != "" && containsWord(text, w) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// Narrow is the one product of this folder that a saved memory's text names (S3-R2b: a folder of several
// products narrows to the product named once), or "" when it names none or several. Words only, no model.
func (p Place) Narrow(text string) string {
	if named := p.Named(text); len(named) == 1 {
		return named[0]
	}
	return ""
}

// containsWord finds w in text as a word: no ASCII letter or digit right before or after it, so app is
// not in apple but is in "app의" (lowercase text and w).
func containsWord(text, w string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], w)
		if j < 0 {
			return false
		}
		at := i + j
		end := at + len(w)
		if (at == 0 || !asciiWord(text[at-1])) && (end == len(text) || !asciiWord(text[end])) {
			return true
		}
		i = at + 1
	}
}

func asciiWord(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
