package pack

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 확장팩은 제가 만든 것만 지운다. 사람은 packs를 다른 폴더로 이은 링크로 바꾸거나 그 안에 제 파일을 둘 수 있다. 무엇이 우리
// 것인지는 eachOwn 하나가 정하고, 폴더를 지우는 일은 removeOwn 하나가 한다. 경로가 아니라 연 폴더(os.Root)에서 지우므로,
// 살핀 뒤에 링크로 바뀌어도 밖으로 나가지 않는다. 확장팩의 폴더는 임시 이름으로 옮긴 뒤 지운다: 지우다 끊겨 설치 표시가 먼저
// 없어져도 이름이 우리 것임을 말해, 다음 install, on, remove가 마저 지운다.

const (
	packsName = "packs"
	// tempPrefix starts the names of the folders an install works in. No pack has a name that starts with a dot.
	tempPrefix = ".install-"
	// gonePrefix starts those of the folders of packs that are being removed. An install puts a number after tempPrefix.
	gonePrefix = tempPrefix + "gone-"
	// receiptName is a file an install adds to a pack folder: the SHA-256 of the archive it came from.
	receiptName = ".archive-sha256"
)

// errNotFolder says that a link or a file is where a folder was looked for.
var errNotFolder = errors.New("pack: not a folder")

// openFolder opens the folder name in parent, and nothing a link leads to.
func openFolder(parent *os.Root, name string) (*os.Root, error) {
	seen, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !seen.IsDir() { // Windows의 접합점도 폴더로 세지 않는다
		return nil, errNotFolder
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	// 여는 것은 안을 가리키는 링크를 따라간다. 살핀 그 폴더가 열렸는지 본다.
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(seen, opened) {
		dir.Close()
		return nil, errors.Join(errNotFolder, err)
	}
	return dir, nil
}

// own is a folder orbit-mem made: that of a pack, or of an install when version is empty.
type own struct {
	packs, in     *os.Root // in is the folder it is in
	name, version string
	path          string // of packs, to tell a person
}

// at is its name in the folder it is in.
func (o own) at() string {
	if o.version == "" {
		return o.name
	}
	return o.version
}

// eachOwn visits the folders below packs that orbit-mem made: those installs work in, and those of packs, which have
// the receipt of an install or are in the catalog. others says that something else is there too, such as a folder that
// cannot be read and has not the name of a pack of the catalog. It follows no link.
func eachOwn(home string, visit func(own) error) (others bool, err error) {
	root, err := os.OpenRoot(home)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	defer root.Close()
	packs, err := openFolder(root, packsName)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case errors.Is(err, errNotFolder):
		return true, nil
	case err != nil:
		return false, err
	}
	defer packs.Close()
	path := filepath.Join(home, packsName)
	list, err := fs.ReadDir(packs.FS(), ".")
	for _, e := range list {
		if !e.IsDir() {
			others = true
			continue
		}
		if strings.HasPrefix(e.Name(), tempPrefix) {
			err = errors.Join(err, visit(own{packs: packs, in: packs, path: path, name: e.Name()}))
			continue
		}
		more, nameErr := eachVersion(packs, path, e.Name(), visit)
		others, err = others || more, errors.Join(err, nameErr)
	}
	return others, err
}

func eachVersion(packs *os.Root, path, name string, visit func(own) error) (others bool, err error) {
	dir, err := openFolder(packs, name)
	if errors.Is(err, errNotFolder) || (err != nil && !inCatalog(name)) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	defer dir.Close()
	list, err := fs.ReadDir(dir.FS(), ".")
	if err != nil && !inCatalog(name) {
		return true, nil
	}
	found := false
	for _, e := range list {
		if !e.IsDir() || !isPack(dir, name, e.Name()) {
			others = true
			continue
		}
		found = true
		err = errors.Join(err, visit(own{packs: packs, in: dir, path: path, name: name, version: e.Name()}))
	}
	// 확장팩 폴더의 이름을 바꾼 직후 끊기면 이름 폴더가 빈 채로 남는다. 사람이 만든 것일 수도 있으니 두되, 남의 것이라고 하지 않는다.
	return others || (!found && len(list) > 0 && !inCatalog(name)), err
}

func inCatalog(name string) bool {
	return slices.ContainsFunc(catalog, func(e CatalogEntry) bool { return e.Name == name })
}

// isPack says whether the folder of a name and version is one an install made. One in the catalog needs no receipt.
func isPack(dir *os.Root, name, version string) bool {
	for _, e := range catalog {
		if e.Name == name && e.Version == version {
			return true
		}
	}
	st, err := dir.Lstat(filepath.Join(version, receiptName))
	return err == nil && st.Mode().IsRegular()
}

// removeOwn removes the folders orbit-mem made that gone picks, and those above them that are empty then. Everything
// else stays as it is; others says that there is something else.
func removeOwn(home string, gone func(own) bool) (others bool, err error) {
	emptied := map[string]bool{}
	for _, e := range catalog { // 지우다 강제로 끝나면 빈 이름 폴더만 남는다
		emptied[e.Name] = true
	}
	others, err = eachOwn(home, func(o own) error {
		if !gone(o) {
			return nil
		}
		if o.version != "" {
			emptied[o.name] = true
		}
		return remove(o)
	})
	root, openErr := os.OpenRoot(home)
	if openErr != nil {
		if errors.Is(openErr, fs.ErrNotExist) {
			openErr = nil
		}
		return others, errors.Join(err, openErr)
	}
	defer root.Close()
	packs, openErr := openFolder(root, packsName)
	if openErr != nil {
		return others, err // 없거나 우리 것이 아니다
	}
	for name := range emptied {
		_ = removeEmpty(packs, name)
	}
	packs.Close() // Windows는 열려 있는 폴더를 지우지 못한다
	_ = removeEmpty(root, packsName)
	return others, err
}

// remove removes the folder of a pack in two steps, so that one that stops in between still has a name of ours.
func remove(o own) error {
	name := o.name
	if !isTemp(o) {
		var err error
		if name, err = setAside(o); err != nil {
			return i18n.Errorf("pack.err.remove", filepath.Join(o.path, o.name, o.version), err)
		}
	}
	if err := o.packs.RemoveAll(name); err != nil {
		return i18n.Errorf("pack.err.remove", filepath.Join(o.path, name), err)
	}
	return nil
}

// setAside gives the folder of a pack a name of a folder that is being removed.
func setAside(o own) (string, error) {
	seen, err := o.in.Lstat(o.version)
	if err != nil {
		return "", err
	}
	if !seen.IsDir() {
		return "", errNotFolder
	}
	from, to := filepath.Join(o.name, o.version), gonePrefix+rand.Text()
	if err := o.packs.Rename(from, to); err != nil {
		return "", err
	}
	// 살핀 뒤에 다른 것이 그 자리에 놓였으면 옮긴 것은 우리 것이 아니다.
	if moved, err := o.packs.Lstat(to); err != nil || !os.SameFile(seen, moved) {
		return "", errors.Join(errNotFolder, err, o.packs.Rename(to, from))
	}
	return to, nil
}

// removeEmpty removes the folder name in parent when it is one, and empty.
func removeEmpty(parent *os.Root, name string) error {
	if st, err := parent.Lstat(name); err != nil || !st.IsDir() {
		return err
	}
	return parent.Remove(name)
}

func isTemp(o own) bool { return o.version == "" }

// isGone says whether the folder is one whose removal stopped. No install works in it, so whoever holds Lock may go on.
func isGone(o own) bool { return isTemp(o) && strings.HasPrefix(o.name, gonePrefix) }

// size is what the files in the folder take, as far as they can be read.
func (o own) size() (bytes int64) {
	_ = fs.WalkDir(o.in.FS(), o.at(), func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if st, err := e.Info(); err == nil {
				bytes += st.Size()
			}
		}
		return nil
	})
	return bytes
}

// deadBytes is what the folders take that the next install removes first: those of installs that were killed. It is 0
// while an install runs, for they may be its own.
func deadBytes(home string) (bytes int64) {
	found := false
	_, _ = eachOwn(home, func(o own) error { found = found || isTemp(o); return nil })
	if !found { // 잠금 파일도 만들지 않는다
		return 0
	}
	unlock, err := lockInstall(home)
	if err != nil {
		return 0
	}
	defer unlock()
	_, _ = eachOwn(home, func(o own) error {
		if isTemp(o) {
			bytes += o.size()
		}
		return nil
	})
	return bytes
}

// Installed says whether there is anything for Remove: a setting, a pack folder or vectors. bytes is what they take.
func Installed(home string, set *config.SearchPack) (there bool, bytes int64) {
	there = set != nil
	_, _ = eachOwn(home, func(o own) error {
		there = true
		bytes += o.size()
		return nil
	})
	for _, p := range vectorPaths(home) {
		if st, err := os.Lstat(p); err == nil {
			there, bytes = true, bytes+st.Size()
		}
	}
	return there, bytes
}

func vectorPaths(home string) []string {
	path := filepath.Join(home, VectorsName)
	return []string{path, path + "-wal", path + "-shm"}
}

// ownFolders refuses a home where a link or a file is in the place of packs, of the folder of this pack or of that of
// this version: what is written there would be outside of the home, or replace what is not ours.
func ownFolders(home, name, version string) error {
	packs := filepath.Join(home, packsName)
	for _, dir := range []string{packs, filepath.Join(packs, name), filepath.Join(packs, name, version)} {
		if st, err := os.Lstat(dir); err == nil && !st.IsDir() {
			return i18n.Errorf("pack.err.not_a_folder", dir)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
