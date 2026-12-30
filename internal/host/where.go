package host

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/crispebble/orbit-mem/internal/project"
)

// Kinds of a Where's key.
const (
	WhereRemote = "remote" // git 원격 키(host/owner/repo)
	WhereFolder = "folder" // 폴더의 실제 경로
)

// Where is the session's folder as the caller's computer resolved it (contract 3): the operation goes by it and neither
// opens the folder nor asks git, and cwd is kept in the activity log only. A caller whose git gave no answer leaves it
// out rather than guessing: a guess would tie the memories to a wrong key.
type Where struct {
	Key      string `json:"key"`            // 원격 키 또는 폴더의 실제 경로(슬래시)
	Kind     string `json:"kind"`           // WhereRemote, WhereFolder
	Dir      string `json:"dir,omitempty"`  // 세션 폴더의 실제 경로. 폴더 키에서 비우면 그 폴더
	Home     string `json:"home,omitempty"` // 그 컴퓨터의 홈
	FoldCase bool   `json:"foldCase,omitempty"`
	Git      bool   `json:"git,omitempty"`
	Temp     bool   `json:"temp,omitempty"`
	// Products are the products that computer's map gives the folder. Left out, this side's map decides; [] is none.
	Products []WhereProduct `json:"products,omitzero"`
}

// WhereProduct is a product of a Where and the words that name it in a request.
type WhereProduct struct {
	Name  string   `json:"name"`
	Names []string `json:"names,omitempty"`
}

// Evidence is what the caller's computer read of the file a memory_save's source names (contract 3). It is the word of
// the program that sends the request, not of the AI: the tool's arguments cannot carry it. A Service that may read the
// file itself (Setup.LocalFiles) does so and does not go by it. It is no part of what an idempotency key is
// compared by: the same save sent again after the file changed is still the same save.
type Evidence struct {
	Rechecked bool   `json:"rechecked,omitempty"` // 검증 출처의 발췌가 그 파일에 있었다
	Hash      string `json:"hash,omitempty"`      // 파일 출처의 SHA-256(소문자 16진수)
}

const maxWhereRunes = 4096

var hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// placed are the operations that go by the session's folder.
var placed = []string{OpContext, OpRecall, OpToolContext, OpCall, OpSessionEnd}

// checkWhere reads where and evidence of a contract 3 request, and refuses a request whose folder this Service could
// only guess at: one with a cwd and no where, when the calls do not come from this computer. A request with neither
// has no folder, as before.
func (s *Service) checkWhere(op string, req *Request) *Error {
	req.where, req.evidence = nil, nil
	if req.Contract >= Contract {
		if given(req.Where) {
			var w Where
			if err := json.Unmarshal(req.Where, &w); err != nil {
				return usageError(DetailBadValue, "where", string(req.Where))
			}
			if err := w.check(); err != nil {
				return err
			}
			req.where = &w
		}
		if given(req.Evidence) {
			var e Evidence
			if err := json.Unmarshal(req.Evidence, &e); err != nil {
				return usageError(DetailBadValue, "evidence", string(req.Evidence))
			}
			if e.Hash != "" && !hashRE.MatchString(e.Hash) {
				return usageError(DetailBadValue, "evidence.hash", e.Hash)
			}
			req.evidence = &e
		}
	}
	if req.where == nil && req.Cwd != "" && !s.setup.LocalFiles && slices.Contains(placed, op) {
		return usageError(DetailMissing, "where")
	}
	return nil
}

func given(raw json.RawMessage) bool {
	v := strings.TrimSpace(string(raw))
	return v != "" && v != "null"
}

func (w Where) check() *Error {
	bad := func(field, value string) *Error { return usageError(DetailBadValue, "where."+field, value) }
	text := func(s string) bool { // 저장되는 키와 비교되는 경로다: 줄바꿈 같은 제어 글자는 받지 않는다
		return len(s) <= maxWhereRunes && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
	}
	if w.Key == "" {
		return usageError(DetailMissing, "where.key")
	}
	switch w.Kind {
	case "":
		return usageError(DetailMissing, "where.kind")
	case WhereRemote:
		// @로 시작하는 키는 서버가 기기의 폴더에 붙이는 꼴이라 기기가 스스로 대지 못한다.
		if place.IsFolder(w.Key) || strings.HasPrefix(w.Key, "@") || !text(w.Key) || strings.TrimSpace(w.Key) != w.Key {
			return bad("key", w.Key)
		}
	case WhereFolder:
		if !absolute(w.Key) || !text(w.Key) {
			return bad("key", w.Key)
		}
	default:
		return bad("kind", w.Kind)
	}
	if w.Dir != "" && (!absolute(w.Dir) || !text(w.Dir)) {
		return bad("dir", w.Dir)
	}
	if w.Home != "" && (!absolute(w.Home) || !text(w.Home)) {
		return bad("home", w.Home)
	}
	for _, p := range w.Products {
		if !place.ValidName(p.Name) {
			return bad("products", p.Name)
		}
		for _, n := range p.Names {
			if strings.TrimSpace(n) == "" || !text(n) {
				return bad("products", n)
			}
		}
	}
	return nil
}

// absolute says whether p is an absolute path of any computer: this one's rules are not the caller's.
func absolute(p string) bool { return place.IsFolder(p) && !strings.HasPrefix(p, "~") }

// slash is a clean slash path of any computer: filepath.ToSlash alone leaves the separators of a Windows path as they
// are on another system.
func slash(p string) string {
	if p == "" {
		return ""
	}
	if len(p) > 1 && p[1] == ':' {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	return path.Clean(filepath.ToSlash(p))
}

// key is the scope key of the folder; that of a folder without a remote is told apart by the device it is on ("" is
// none, the local product).
func (w Where) key(device string) string {
	if w.Kind == WhereFolder {
		return place.DeviceKey(device, slash(w.Key))
	}
	return w.Key
}

func (w Where) dir() string {
	if w.Dir == "" && w.Kind == WhereFolder {
		return slash(w.Key)
	}
	return slash(w.Dir)
}

func (w Where) project(device string) project.Project {
	return project.Project{Scope: "project:" + w.key(device), Label: w.key(device), Dir: w.dir(), Git: w.Git, Temp: w.Temp}
}

func (w Where) folder(device string) place.Folder {
	f := place.Folder{Scope: "project:" + w.key(device), Dir: w.dir(), Machine: place.Machine{Home: slash(w.Home), FoldCase: w.FoldCase, ID: device}}
	if w.Products != nil {
		f.Products = make([]place.Named, 0, len(w.Products))
		for _, p := range w.Products {
			f.Products = append(f.Products, place.Named{Name: p.Name, Names: p.Names})
		}
	}
	return f
}

// WhereOf is the Where of a folder of this computer, for a request to a Service on another one.
func WhereOf(f place.Folder) Where {
	key := strings.TrimPrefix(f.Scope, "project:")
	w := Where{Key: key, Kind: WhereRemote, Dir: f.Dir, Home: f.Home, FoldCase: f.FoldCase}
	if place.IsFolder(key) {
		w.Kind = WhereFolder
	}
	return w
}

func (e *Evidence) sent() *mcpserver.Evidence {
	if e == nil {
		return nil
	}
	return &mcpserver.Evidence{Rechecked: e.Rechecked, Hash: e.Hash}
}
