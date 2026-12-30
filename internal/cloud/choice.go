package cloud

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// Choice is what the person keeps in the cloud space: new memories of these scopes go there and those of any other stay
// on this device. A memory saved before stays where it is. The zero Choice sends nothing.
type Choice struct {
	All      bool     `json:"all,omitempty"`      // 모두. 원격이 없는 폴더의 기억도(그 기기에서만 보인다)
	Personal bool     `json:"personal,omitempty"` // 모든 일에 적용되는 기억(user)
	Scopes   []string `json:"scopes,omitempty"`   // 저장소(project:<원격 키>)와 제품(product:<이름>)
}

// Takes says whether a new memory of scope goes to the space.
func (c Choice) Takes(scope string) bool {
	switch {
	case c.All:
		return true
	case scope == memory.ScopeGlobal:
		return c.Personal
	}
	return slices.Contains(c.Scopes, scope)
}

// ErrScope is a scope that cannot be chosen (Choosable).
var ErrScope = i18n.Err("cloud.err.scope")

// Choosable says whether scope is one a person may choose by itself: a repository with a remote or a product. A folder
// is another one on each device, so it goes with everything or not at all.
func Choosable(scope string) bool {
	if name := place.ProductOf(scope); name != "" {
		return place.ValidName(name)
	}
	key, ok := strings.CutPrefix(scope, "project:")
	return ok && key != "" && !place.IsFolder(key) && !strings.HasPrefix(key, "@")
}

func (d Dir) choice() string { return filepath.Join(string(d), "choice.json") }

// Choice reads what the person chose.
func (d Dir) Choice() (Choice, error) {
	var c Choice
	b, err := os.ReadFile(d.choice())
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

// Choose changes the choice.
func (d Dir) Choose(change func(*Choice) error) (Choice, error) {
	unlock, err := d.lock(10 * time.Second)
	if err != nil {
		return Choice{}, err
	}
	defer unlock()
	c, err := d.Choice()
	if err != nil {
		return c, err
	}
	if err := change(&c); err != nil {
		return c, err
	}
	slices.Sort(c.Scopes)
	c.Scopes = slices.Compact(c.Scopes)
	return c, d.writeJSON(d.choice(), c)
}
