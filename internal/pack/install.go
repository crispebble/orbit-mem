package pack

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/filelock"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
)

// 설치, 켜기, 끄기, 지우기가 지키는 것:
//   - 설정은 비교까지 끝난 뒤 한 번 바뀐다. 그 전에 어디서 멈추거나 죽어도 설정은 그대로이고, 켜져 있던 확장팩의 폴더와 벡터도
//     그대로라 계속 쓰인다.
//   - 설정은 쓰기 직전에 다시 읽어 searchPack만 바꾸고, 시작할 때 읽은 값과 다르면 바꾸지 않고 멈춘다(changeSetting). 채우기도
//     같은 것을 기억마다 묻는다. 그래서 off와 remove는 도는 설치를 기다리지 않고 이긴다.
//   - packs 바로 아래의 임시 폴더에서 받고 푼다. 제자리에는 다 확인한 폴더만 이름을 바꿔 놓는다. 임시 폴더는 설치 잠금을 쥔 쪽의
//     것이므로, 그 잠금을 얻은 쪽이 보는 임시 폴더는 모두 죽은 설치의 것이다.
//   - 지우기는 설정에서 먼저 빼고 폴더를 지운다. 순서가 반대면 켜져 있는데 폴더가 없는 때가 생긴다.
//   - 잠금은 설치 잠금, 벡터 잠금(Lock) 차례로 얻는다. remove는 벡터 잠금을 쥔 채 설치 잠금을 기다리지 않고 얻어 본다.

// InstallLockName is the lock in ORBIT_HOME of the one install that runs. Like that of the vectors it always stays.
const InstallLockName = "search-pack-install.lock"

const (
	packsName = "packs"
	// tempPrefix starts the names of the folders an install works in. No pack has a name that starts with a dot.
	tempPrefix = ".install-"
	// receiptName is a file an install adds to a pack folder: the SHA-256 of the archive it came from.
	receiptName = ".archive-sha256"
	// minFreeBytes is the free space an install needs: the archive, the files in it and the vectors.
	minFreeBytes = 1 << 30
	// minMemory is a computer sold with 8 GB. Linux and Windows leave out what the kernel and the graphics take, so
	// such a computer reports up to an eighth less.
	minMemory = 8 << 30 / 8 * 7
	// scoreSlack is how far a score of the self check may be off: processors differ a little in whole-number math.
	scoreSlack = 0.05
)

// Variables so that tests can stand in for another computer, and need not hurry on a busy one.
var (
	platform       = runtime.GOOS + "-" + runtime.GOARCH
	freeSpace      = freeBytes
	totalMemory    = memoryBytes
	selfCheckLimit = 30 * time.Second
)

// Step is a part of the work a person waits for.
type Step int

const (
	StepDownload  Step = iota // the archive is downloaded
	StepReuse                 // the pack is there already, from an install that did not end
	StepUnpack                // the archive is unpacked and its files are checked
	StepSelfCheck             // the encoder computes the example of the pack
	StepWait                  // another process works on the vectors; Ctrl+C ends the wait
	StepFill                  // the memories are turned into vectors
	StepCompare               // past searches are run again, without and with the pack
	StepSwitch                // the settings are about to change
	StepFinish                // the settings have changed; what is left is tidying up
)

// Progress tells how the work goes. Any of the functions may be nil.
type Progress struct {
	Step     func(Step)
	Download func(done, total int64) // bytes
	Fill     func(done, total int)   // memories
}

func (p Progress) step(s Step) {
	if p.Step != nil {
		p.Step(s)
	}
}

// Errors a caller can tell apart. None of them holds the text of a memory.
var (
	// ErrNoPack says that no pack is set up.
	ErrNoPack = i18n.Err("pack.err.none")
	// ErrChanged says that another command changed which pack is used, or whether, while this one worked.
	ErrChanged = i18n.Err("pack.err.changed")
)

// DownloadError is a download that failed, or gave something other than the archive.
type DownloadError struct {
	Download
	Err error
}

func (e *DownloadError) Error() string { return i18n.T("pack.err.download", e.Err) }
func (e *DownloadError) Unwrap() error { return e.Err }

// StartError is an encoder that could not be started.
type StartError struct {
	Path string // what holds it: the archive the person gave, else the pack folder
	Err  error
}

func (e *StartError) Error() string { return i18n.T("pack.err.start", faultText(e.Err)) }
func (e *StartError) Unwrap() error { return e.Err }

// Offer is what an install would do, to show before it is agreed to.
type Offer struct {
	Name, Version string
	Download      Download
	// Memories is how many memories would be turned into vectors.
	Memories int
}

// Preflight says what Install would do, or why it cannot: this platform or computer has no pack, the archive is not
// published, the disk is full, the memory DB has to be migrated first. from is that of InstallInput. It changes nothing.
func Preflight(home, from string) (Offer, error) {
	e, ok := Current()
	if !ok {
		return Offer{}, i18n.Errorf("pack.err.no_current")
	}
	d, ok := e.Platforms[platform]
	if !ok {
		return Offer{}, i18n.Errorf("pack.err.platform", platform)
	}
	if !d.published() { // --from도 같다
		return Offer{}, i18n.Errorf("pack.err.unpublished", e.Name, e.Version, platform)
	}
	if n, err := totalMemory(); err == nil && n < minMemory { // 크기를 모르면 막지 않는다
		return Offer{}, i18n.Errorf("pack.err.memory", float64(n)/(1<<30))
	}
	if from != "" {
		if st, err := os.Stat(from); err != nil {
			return Offer{}, err
		} else if !st.Mode().IsRegular() {
			return Offer{}, i18n.Errorf("pack.err.not_a_file", from)
		}
	}
	if err := ownFolders(home, e.Name); err != nil {
		return Offer{}, err
	}
	if free, err := freeSpace(existing(home)); err != nil {
		return Offer{}, err
	} else if free < minFreeBytes {
		return Offer{}, i18n.Errorf("pack.err.disk", float64(free)/(1<<20))
	}
	if _, err := readSetting(home); err != nil {
		return Offer{}, err
	}
	o := Offer{Name: e.Name, Version: e.Version, Download: d}
	store, err := readStore(home)
	if err != nil || store == nil {
		return o, err
	}
	defer store.Close()
	list, err := store.List(memory.StateCurrent)
	o.Memories = len(list)
	return o, err
}

// existing is dir or the nearest folder above it that is there.
func existing(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil || filepath.Dir(dir) == dir {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}

// ownFolders refuses a home whose folder for packs, or for the versions of this one, is a link: what is written and
// removed there would be outside of it.
func ownFolders(home, name string) error {
	for _, dir := range []string{filepath.Join(home, packsName), filepath.Join(home, packsName, name)} {
		if st, err := os.Lstat(dir); err == nil && !st.IsDir() {
			return i18n.Errorf("pack.err.not_a_folder", dir)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// InstallInput says how to install.
type InstallInput struct {
	Home string
	// From is an archive on this computer to use instead of a download. It must be the one the catalog lists.
	From string
	Progress
}

// Result is what Install and TurnOn did.
type Result struct {
	Name, Version string
	// On says whether finds use the pack now.
	On bool
	// Kept is the version that was on before and still is, for this one did worse (Check.Worse).
	Kept string
	// Check is the comparison with no pack. It is the zero value, with Skipped, when there is no memory DB yet.
	Check CheckResult
	// Vectors is how many of the Total memories have a vector.
	Vectors, Total int
	// Late is what went wrong after the pack was switched on. The next change of a memory, or session, goes on from there.
	Late error
}

// Install downloads, checks and switches on the newest pack. Until the settings change, at its end, whatever fails or
// stops leaves the settings and a pack that was on as they were. A pack that was unpacked and checked stays, and so do
// the vectors made: the next Install goes on from there. The pack is left off when past searches do clearly worse with
// it (Check.Worse), and nothing is removed then. Once it is on, every other version and every vector it does not use is.
//
// Ending ctx stops it. The caller should start a Work after an error too, for one that came while Install held the lock
// did nothing.
func Install(ctx context.Context, in InstallInput) (Result, error) {
	was, err := readSetting(in.Home) // 다른 명령이 바꾸는 것을 처음부터 알아보게 먼저 읽는다
	if err != nil {
		return Result{}, err
	}
	offer, err := Preflight(in.Home, in.From)
	if err != nil {
		return Result{}, err
	}
	unlock, ok, err := filelock.Lock(filepath.Join(in.Home, InstallLockName), 0)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, i18n.Errorf("pack.err.busy")
	}
	defer unlock()
	packs := filepath.Join(in.Home, packsName)
	if err := removeLeftovers(packs); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(packs, 0o700); err != nil {
		return Result{}, err
	}
	defer os.Remove(packs) // 비었을 때만 지워진다
	tmp, err := os.MkdirTemp(packs, tempPrefix)
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(tmp)

	j := job{home: in.Home, was: was, Progress: in.Progress}
	j.pack = installed{dir: Dir(in.Home, offer.Name, offer.Version)}
	j.pack.entry, _ = Usable(offer.Name, offer.Version)
	there := j.reusable(ctx, offer.Download)
	fresh := ""
	if there && in.From == "" {
		in.step(StepReuse)
	} else {
		fresh = filepath.Join(tmp, "pack")
		m, err := prepare(ctx, in, offer, tmp, fresh)
		if err != nil {
			return Result{}, err
		}
		if !there { // 온전한 폴더는 바꾸지 않는다: 바꾸는 사이에 찾기가 빈자리를 본다
			j.pack.manifest = m
		} else {
			fresh = ""
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	r, err := j.locked(ctx, func() (Result, error) {
		if fresh != "" {
			if err := putInPlace(fresh, j.pack.dir, filepath.Join(tmp, "replaced")); err != nil {
				return Result{}, err
			}
		}
		return j.bring(ctx, false)
	})
	return r, err
}

// prepare puts a checked pack into the folder fresh.
func prepare(ctx context.Context, in InstallInput, offer Offer, tmp, fresh string) (manifest.Manifest, error) {
	var none manifest.Manifest
	archive := filepath.Join(tmp, "archive")
	if in.From == "" {
		in.step(StepDownload)
		if err := download(ctx, offer.Download, archive, in.Download); err != nil {
			if ctx.Err() != nil {
				return none, ctx.Err()
			}
			return none, &DownloadError{Download: offer.Download, Err: err}
		}
	}
	in.step(StepUnpack)
	if in.From != "" {
		f, err := os.Open(in.From)
		if err != nil {
			return none, err
		}
		err = fetch(ctx, f, offer.Download, archive, nil)
		f.Close()
		if err != nil {
			return none, fmt.Errorf("%s: %w", in.From, err)
		}
	}
	if err := unpack(ctx, archive, fresh); err != nil {
		return none, err
	}
	_ = os.Remove(archive) // 디스크를 일찍 비운다. 남아도 임시 폴더와 함께 지워진다
	m, err := manifest.Read(fresh)
	if err != nil {
		return none, err
	}
	if m.Name != offer.Name || m.Version != offer.Version {
		return none, i18n.Errorf("pack.err.other_archive")
	}
	if err := m.Verify(fresh); err != nil {
		return none, err
	}
	in.step(StepSelfCheck)
	if err := selfCheck(ctx, fresh, m); err != nil {
		var start *StartError
		if errors.As(err, &start) {
			start.Path = in.From // 임시 폴더는 곧 없어진다
		}
		return none, err
	}
	return m, os.WriteFile(filepath.Join(fresh, receiptName), []byte(offer.Download.SHA256+"\n"), 0o600)
}

// reusable says whether the pack folder is already what the archive d would give, and reads its manifest. Only a folder
// an install made from that archive counts: one that a person unpacked was never compared with the catalog.
func (j *job) reusable(ctx context.Context, d Download) bool {
	b, err := os.ReadFile(filepath.Join(j.pack.dir, receiptName))
	if err != nil || strings.TrimSpace(string(b)) != d.SHA256 {
		return false
	}
	p, err := openPack(j.home, j.pack.entry.Name, j.pack.entry.Version)
	if err != nil || p.manifest.Verify(p.dir) != nil || selfCheck(ctx, p.dir, p.manifest) != nil {
		return false
	}
	j.pack = p
	return true
}

// selfCheck has the encoder of the pack in dir compute the example of the pack.
func selfCheck(ctx context.Context, dir string, m manifest.Manifest) error {
	limited, cancel := context.WithTimeoutCause(ctx, selfCheckLimit, i18n.Errorf("pack.err.self_check_slow"))
	defer cancel()
	b, err := os.ReadFile(filepath.Join(dir, manifest.VocabFile))
	if err != nil {
		return err
	}
	vocab, err := sparse.OpenVocab(b)
	if err != nil {
		return err
	}
	encoder, err := StartEncoder(limited, dir)
	if err != nil {
		if limited.Err() != nil {
			return context.Cause(limited)
		}
		return &StartError{Path: dir, Err: err}
	}
	defer encoder.Close()
	query := vocab.Query([]string{m.SelfCheck.Query})
	got := make([]float64, len(m.SelfCheck.Texts))
	for i, text := range m.SelfCheck.Texts {
		v, err := encoder.Encode(limited, text)
		if err != nil {
			if limited.Err() != nil {
				return context.Cause(limited)
			}
			return errors.New(faultText(err)) // 확장팩에 든 글이라 실행기가 한 말을 보여도 된다
		}
		got[i] = query.Score(v, m.Scale)
	}
	for i, want := range m.SelfCheck.Scores {
		if !(math.Abs(got[i]-want) <= scoreSlack*math.Abs(want)) {
			return i18n.Errorf("pack.err.self_check", got[i], want)
		}
		for k, other := range m.SelfCheck.Scores {
			if want > other && !(got[i] > got[k]) {
				return i18n.Errorf("pack.err.self_check", got[i], want)
			}
		}
	}
	return nil
}

// putInPlace moves the folder fresh to dst. What is at dst, a damaged pack, goes to aside, and comes back when fresh cannot
// take its place.
func putInPlace(fresh, dst, aside string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	err := os.Rename(dst, aside)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	replaced := err == nil
	if err = os.Rename(fresh, dst); err != nil && replaced {
		err = errors.Join(err, os.Rename(aside, dst))
	}
	return err
}

// removeLeftovers removes the folders of installs that were killed. The caller holds the install lock.
func removeLeftovers(packs string) error {
	list, err := os.ReadDir(packs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range list {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			err = errors.Join(err, os.RemoveAll(filepath.Join(packs, e.Name())))
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// TurnOn switches the pack of the settings on again: it checks the encoder, tries every memory without a vector again,
// also those that failed before, and compares past searches as Install does. When they do clearly worse the pack stays
// as it was, unless force.
func TurnOn(ctx context.Context, home string, force bool, p Progress) (Result, error) {
	was, err := readSetting(home)
	if err != nil {
		return Result{}, err
	}
	if was == nil {
		return Result{}, ErrNoPack
	}
	j := job{home: home, was: was, Progress: p}
	return j.locked(ctx, func() (Result, error) {
		if j.pack, err = openWhole(home, *was); err != nil {
			return Result{}, err
		}
		p.step(StepSelfCheck)
		if err := selfCheck(ctx, j.pack.dir, j.pack.manifest); err != nil {
			return Result{}, err
		}
		return j.bring(ctx, force)
	})
}

// job is a pack on its way to be switched on.
type job struct {
	Progress
	home string
	was  *config.SearchPack // the setting when the work began
	pack installed
}

// locked runs do with the lock of the vectors, unless the settings changed before it was free. Then it fills what was
// saved while no Work could get the lock.
func (j *job) locked(ctx context.Context, do func() (Result, error)) (Result, error) {
	unlock, err := waitLock(ctx, j.home, func() { j.step(StepWait) })
	if err != nil {
		return Result{}, err
	}
	r, err := func() (Result, error) {
		defer unlock()
		if !j.still(j.was)() {
			return Result{}, ErrChanged
		}
		return do()
	}()
	if err == nil && r.Late == nil {
		r.Late = Work(ctx, j.home) // 설정에 켜져 있는 확장팩을 채운다. 켜지 않았으면 쓰던 것일 수 있다
	}
	return r, err
}

// waitLock takes the lock of the vectors, however long another process has it. waiting is called once when it has to.
func waitLock(ctx context.Context, home string, waiting func()) (unlock func(), err error) {
	for first := true; ; first = false {
		wait := 200 * time.Millisecond
		if first {
			wait = 0
		}
		unlock, ok, err := Lock(home, wait)
		if err != nil {
			return nil, err
		}
		if ok {
			return unlock, nil
		}
		if first {
			waiting()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// still gives the question whether the settings are as set says. Settings that cannot be read count as unchanged, as in
// Work: changeSetting reads them again before it writes.
func (j *job) still(set *config.SearchPack) func() bool {
	return func() bool {
		now, err := readSetting(j.home)
		return err != nil || same(now, set)
	}
}

// bring fills the vectors of the pack, compares and switches it on. The caller holds Lock.
func (j *job) bring(ctx context.Context, force bool) (Result, error) {
	r := Result{Name: j.pack.entry.Name, Version: j.pack.entry.Version, Check: CheckResult{Skipped: true}}
	on := &config.SearchPack{Name: r.Name, Version: r.Version, On: true}
	store, err := readStore(j.home)
	if err != nil {
		return r, err
	}
	if store != nil { // 기억 DB가 아직 없으면 채울 것도 견줄 것도 없다
		defer store.Close()
		j.step(StepFill)
		if err := j.fill(ctx, store, FillInput{Valid: j.still(j.was), Progress: j.Fill, Retry: true}); err != nil {
			return r, err
		}
		j.step(StepCompare)
		if r.Check, err = compare(ctx, j.home, store, *on); err != nil {
			return r, err
		}
	}
	j.step(StepSwitch)
	if err := ctx.Err(); err != nil {
		return r, err
	}
	fingerprint := j.pack.manifest.Fingerprint(memory.MeaningTextRule)
	if r.Check.Worse && !force {
		// 켜지 않았으면 아무것도 지우지 않는다: 켜져 있던 버전은 계속 쓰이고, 받은 것은 다시 켜 볼 때 쓴다.
		if j.was != nil && j.was.On {
			r.On, r.Kept = same(j.was, on), j.was.Version
			return r, nil
		}
		off := *on
		off.On = false
		return r, changeSetting(j.home, j.was, &off)
	}
	if err := changeSetting(j.home, j.was, on); err != nil {
		return r, err
	}
	r.On = true
	// 여기부터는 설정이 바뀌었다: 멈추라고 해도 옛 버전을 치우는 데까지 가고, 잘못된 것은 Late로 알린다.
	j.step(StepFinish)
	if store != nil {
		// 비교하는 동안 저장한 기억은 채우기를 띄웠어도 잠금에 막혔다.
		r.Late = j.fill(ctx, store, FillInput{Valid: j.still(on)})
		if v, err := openVectors(j.home); err == nil {
			if s, err := look(store, v, fingerprint, nil); err == nil {
				r.Total, r.Vectors = s.current, s.current-len(s.todo)-s.skipped
			}
			v.close()
		}
	}
	r.Late = errors.Join(r.Late, removeOthers(j.home, j.pack.dir), keepVectors(j.home, fingerprint))
	if errors.Is(r.Late, ErrChanged) { // 켜자마자 다른 명령이 껐거나 지웠다
		r.On = false
		return r, r.Late
	}
	return r, nil
}

func (j *job) fill(ctx context.Context, store *memory.Store, in FillInput) error {
	in.Home, in.Dir, in.Manifest, in.Store = j.home, j.pack.dir, j.pack.manifest, store
	got, err := Fill(ctx, in)
	if err == nil && got.Stopped {
		return ErrChanged
	}
	return err
}

// Compare is Check with the pack of the settings, whether or not it is on. It changes nothing.
func Compare(ctx context.Context, home string) (CheckResult, error) {
	set, err := readSetting(home)
	if err != nil {
		return CheckResult{}, err
	}
	if set == nil {
		return CheckResult{}, ErrNoPack
	}
	if _, err := openWhole(home, *set); err != nil {
		return CheckResult{}, err
	}
	store, err := readStore(home)
	if err != nil {
		return CheckResult{}, err
	}
	if store == nil {
		return CheckResult{Skipped: true}, nil
	}
	defer store.Close()
	return compare(ctx, home, store, *set)
}

// compare runs Check as if the settings had set switched on.
func compare(ctx context.Context, home string, store *memory.Store, set config.SearchPack) (CheckResult, error) {
	c, err := config.Load(config.Paths{Home: home}.Config())
	if err != nil {
		return CheckResult{}, err
	}
	set.On = true
	mean := Searcher(home, func() (config.Config, error) { return config.Config{SearchPack: &set}, nil })
	type answer struct {
		r   CheckResult
		err error
	}
	// 비교는 1분쯤 걸리고 도중에 멈출 줄 모른다. 멈추라고 하면 기다리지 않고 버린다: 읽기만 하므로 남는 것이 없다.
	done := make(chan answer, 1)
	go func() {
		r, err := Check(store, mean, c.FindStripParticles)
		done <- answer{r, err}
	}()
	select {
	case a := <-done:
		if errors.Is(a.err, ErrNotApplied) {
			return a.r, i18n.Errorf("pack.err.not_applied", a.err)
		}
		return a.r, a.err
	case <-ctx.Done():
		return CheckResult{}, ctx.Err()
	}
}

// TurnOff switches the pack of the settings off. was says whether it was on. A fill that runs ends at the next memory.
func TurnOff(home string) (was bool, err error) {
	set, err := readSetting(home)
	if err != nil {
		return false, err
	}
	if set == nil {
		return false, ErrNoPack
	}
	off := *set
	off.On = false
	if !set.On {
		return false, nil
	}
	return true, changeSetting(home, set, &off)
}

// Installed says whether there is anything for Remove: a setting, a pack folder or vectors. bytes is what they take.
func Installed(home string, set *config.SearchPack) (there bool, bytes int64) {
	there = set != nil
	packs := filepath.Join(home, packsName)
	if _, err := os.Lstat(packs); err == nil {
		there = true
		_ = filepath.WalkDir(packs, func(_ string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if st, err := e.Info(); err == nil {
					bytes += st.Size()
				}
			}
			return nil
		})
	}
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

// Remove takes the pack out of the settings and then removes the packs, every version, and the vectors. waiting is
// called when it has to wait for a fill, which ends at its next memory. The folder of an install that is still
// downloading is left to it: left is true then.
func Remove(ctx context.Context, home string, waiting func()) (left bool, err error) {
	if err := unset(home); err != nil {
		return false, err
	}
	unlock, err := waitLock(ctx, home, waiting)
	if err != nil {
		return false, err
	}
	defer unlock()
	// 기다리는 사이에 끝난 설치가 켰을 수 있다.
	if err := unset(home); err != nil {
		return false, err
	}
	packs := filepath.Join(home, packsName)
	if st, err := os.Lstat(packs); err == nil && !st.IsDir() {
		return false, errors.Join(os.Remove(packs), removeVectors(home)) // 링크만 지운다. 가리키는 곳은 우리 것이 아니다
	}
	unlockInstall, alone, err := filelock.Lock(filepath.Join(home, InstallLockName), 0)
	if err != nil {
		return false, err
	}
	if alone {
		defer unlockInstall()
	}
	list, err := os.ReadDir(packs)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	for _, e := range list {
		if !alone && strings.HasPrefix(e.Name(), tempPrefix) {
			left = true
			continue
		}
		err = errors.Join(err, os.RemoveAll(filepath.Join(packs, e.Name())))
	}
	if err == nil && !left {
		if err = os.Remove(packs); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	return left, errors.Join(err, removeVectors(home))
}

// unset takes the pack out of the settings, whichever it is.
func unset(home string) error {
	set, err := readSetting(home)
	for err == nil && set != nil {
		if err = changeSetting(home, set, nil); errors.Is(err, ErrChanged) {
			set, err = readSetting(home)
			continue
		}
		break
	}
	return err
}

// removeOthers removes every pack folder but keep, and nothing that is not one: it follows no link.
func removeOthers(home, keep string) error {
	packs := filepath.Join(home, packsName)
	names, err := os.ReadDir(packs)
	for _, name := range names {
		if !name.IsDir() || strings.HasPrefix(name.Name(), tempPrefix) { // 링크는 IsDir가 아니다
			continue
		}
		versions, readErr := os.ReadDir(filepath.Join(packs, name.Name()))
		err = errors.Join(err, readErr)
		for _, version := range versions {
			if dir := filepath.Join(packs, name.Name(), version.Name()); dir != keep {
				err = errors.Join(err, os.RemoveAll(dir))
			}
		}
		_ = os.Remove(filepath.Join(packs, name.Name())) // 비었을 때만 지워진다
	}
	return err
}

// keepVectors removes the vectors of every fingerprint but one, those too that were made for the same version by another
// rule for the text of a memory. The caller holds Lock.
func keepVectors(home, fingerprint string) error {
	f, err := openVectors(home)
	if errors.Is(err, fs.ErrNotExist) || damaged(err) { // 깨진 파일은 다음 채우기가 통째로 지운다
		return nil
	} else if err != nil {
		return err
	}
	defer f.close()
	return f.write(
		statement{`DELETE FROM vectors WHERE fingerprint<>?`, []any{fingerprint}},
		statement{`DELETE FROM skips WHERE fingerprint<>?`, []any{fingerprint}},
		statement{`DELETE FROM models WHERE fingerprint<>?`, []any{fingerprint}})
}

func readSetting(home string) (*config.SearchPack, error) { return (&worker{home: home}).setting() }

func same(a, b *config.SearchPack) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// changeSetting makes to the pack of the settings, when it is was until now, and leaves every other setting as the
// file has it at this moment. ErrChanged when it is another.
func changeSetting(home string, was, to *config.SearchPack) error {
	path := config.Paths{Home: home}.Config()
	c, err := config.Load(path)
	if err != nil {
		return err
	}
	if !same(c.SearchPack, was) {
		return ErrChanged
	}
	if same(was, to) {
		return nil
	}
	c.SearchPack = to
	return config.Save(path, c)
}

// readStore opens the memory DB to read it; nil when there is none.
func readStore(home string) (*memory.Store, error) {
	s, err := (&worker{home: home}).store()
	if errors.Is(err, ErrSchema) {
		return nil, i18n.Errorf("pack.err.schema", err)
	}
	return s, err
}
