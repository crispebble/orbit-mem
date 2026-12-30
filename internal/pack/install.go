package pack

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/diskfree"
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
//     같은 것을 기억마다 묻는다. 그래서 켜진 것을 끄는 off와 설정에 있는 것을 지우는 remove는 도는 설치나 켜기를 기다리지 않고
//     이긴다. 꺼져 있거나 설정에 없으면 off가 바꿀 것이 없어 이길 수 없다: 이미 꺼져 있다고 하지 않고, 켜는 중이라고 말한다.
//   - packs 바로 아래의 임시 폴더에서 받고 푼다. 제자리에는 다 확인한 폴더만 이름을 바꿔 놓는다. 임시 폴더는 설치 잠금을 쥔 쪽의
//     것이므로, 그 잠금을 얻은 쪽이 보는 임시 폴더는 모두 죽은 설치의 것이다. 켜기도 설치 잠금을 쥔다.
//   - 폴더를 지우는 일은 removeOwn 하나가 하고, 우리가 만든 것만 지운다(folders.go). 지우지 못한 것은 다른 일을 막지
//     않고 끝에 알린다(Result.Unremoved).
//   - 온전한 폴더가 있을 때만 켠다. 벡터 잠금을 얻은 뒤와 설정을 쓰기 바로 앞에서 본다. 그 잠금 없이는 우리 가운데 누구도 폴더를
//     지우지 않는다.
//   - 지우기는 설정에서 먼저 빼고 폴더를 지운다. 순서가 반대면 켜져 있는데 폴더가 없는 때가 생긴다.
//   - 잠금은 설치 잠금, 벡터 잠금(Lock) 차례로 얻는다. remove는 벡터 잠금을 쥔 채 설치 잠금을 기다리지 않고 얻어 본다.

// InstallLockName is the lock in ORBIT_HOME of the one install or switch-on that runs. Like that of the vectors it
// always stays.
const InstallLockName = "search-pack-install.lock"

const (
	// minFreeBytes is the free space an install needs: the archive, the files in it and the vectors.
	minFreeBytes = 1_000_000_000
	// minMemory is a computer sold with 8 GB. Linux and Windows leave out what the kernel and the graphics take, so
	// such a computer reports up to an eighth less.
	minMemory = 8 << 30 / 8 * 7
	// scoreSlack is how far a score of the self check may be off: processors differ a little in whole-number math.
	scoreSlack = 0.05
)

// Variables so that tests can stand in for another computer, and need not hurry on a busy one.
var (
	platform       = runtime.GOOS + "-" + runtime.GOARCH
	freeSpace      = diskfree.Of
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

	errBusy = i18n.Err("pack.err.busy")
)

// DownloadError is an archive that could not be had: a download that failed, or a file that is not the archive.
type DownloadError struct {
	Download
	From string // the file the person gave; empty for a download
	Err  error
}

func (e *DownloadError) Error() string {
	if e.From != "" {
		return e.From + ": " + e.Err.Error()
	}
	return i18n.T("pack.err.download", e.Err)
}
func (e *DownloadError) Unwrap() error { return e.Err }

// StartError is an encoder that could not be started.
type StartError struct {
	Path string // what holds it: the archive the person gave, else the pack folder
	Err  error
}

func (e *StartError) Error() string { return i18n.T("pack.err.start", faultText(e.Err)) }
func (e *StartError) Unwrap() error { return e.Err }

// EncoderError is an encoder that started and then did not work.
type EncoderError struct{ Err error }

func (e *EncoderError) Error() string {
	return i18n.T("pack.err.encoder", strings.TrimPrefix(e.Err.Error(), ErrEncoder.Error()+": "))
}
func (e *EncoderError) Unwrap() error { return e.Err }

// ScoreError is a model that computes something else on this computer than it should, though its files are right. To
// switch the pack on again does not help.
type ScoreError struct{ Got, Want float64 }

func (e *ScoreError) Error() string { return i18n.T("pack.err.self_check", e.Got, e.Want) }

// scoreMark starts what the vector file keeps for a ScoreError; its JSON follows. The words of an encoder never come first
// in a fault, so none can look like it.
const scoreMark = "score-error:"

// faultOf is what the vector file keeps for an error of the check of a pack.
func faultOf(err error) string {
	var (
		score   *ScoreError
		start   *StartError
		encoder *EncoderError
	)
	switch {
	case errors.As(err, &score):
		b, _ := json.Marshal(score)
		return scoreMark + string(b)
	case errors.As(err, &start):
		return faultText(start.Err)
	case errors.As(err, &encoder):
		return encoder.Err.Error()
	}
	return err.Error()
}

// scoreFault is the ScoreError that faultOf made fault of, or nil.
func scoreFault(fault string) *ScoreError {
	raw, ok := strings.CutPrefix(fault, scoreMark)
	var e ScoreError
	if !ok || json.Unmarshal([]byte(raw), &e) != nil {
		return nil
	}
	return &e
}

// told is an error in words for a person. The error itself is for the log and the code.
type told struct {
	cause error
	text  func() string
}

func (e told) Error() string { return e.text() }
func (e told) Unwrap() error { return e.cause }

// explain puts an error of the work in the background, which is written for the log, in words for a person.
func explain(err error) error {
	switch {
	case errors.Is(err, ErrEncoder):
		return &EncoderError{Err: err}
	case errors.Is(err, ErrNotApplied):
		return told{err, func() string { return i18n.T("pack.err.not_applied") }}
	case errors.Is(err, ErrSchema):
		return told{err, func() string { return i18n.T("pack.err.schema") }}
	case errors.Is(err, errNewer):
		return told{err, func() string { return i18n.T("pack.err.newer_vectors") }}
	}
	return err
}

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
	if err := ownFolders(home, e.Name, e.Version); err != nil {
		return Offer{}, err
	}
	if free, err := freeSpace(existing(home)); err != nil {
		return Offer{}, err
	} else if free < minFreeBytes && free+deadBytes(home) < minFreeBytes {
		return Offer{}, i18n.Errorf("pack.err.disk", float64(free)/1e6)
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
	// Unremoved is about folders and vectors no one uses that could not be removed, whether or not the pack is on. Only
	// the next install, switch-on or remove tries again.
	Unremoved error
}

// Install downloads, checks and switches on the newest pack. Until the settings change, at its end, whatever fails or
// stops leaves the settings and a pack that was on as they were. A pack that was unpacked and checked stays, and so do
// the vectors made: the next Install goes on from there. The pack is left off when past searches do clearly worse with
// it (Check.Worse), and nothing is removed then. Once it is on, the other versions orbit-mem installed and every vector it
// does not use are.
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
	unlock, err := lockInstall(in.Home)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	packs := filepath.Join(in.Home, packsName)
	// 강제로 끝난 설치의 것. 지우지 못해도 설치는 하고, 끝에 다시 해 본 뒤 알린다(bring). 다만 Preflight가 빌 것으로 센 공간이다.
	if _, err := removeOwn(in.Home, isTemp); err != nil {
		if free, freeErr := freeSpace(existing(in.Home)); freeErr == nil && free < minFreeBytes {
			return Result{}, errors.Join(i18n.Errorf("pack.err.disk", float64(free)/1e6), err)
		}
	}
	if err := os.MkdirAll(packs, 0o700); err != nil {
		return Result{}, err
	}
	defer removeOwn(in.Home, isTemp)
	tmp, err := os.MkdirTemp(packs, tempPrefix)
	if err != nil {
		return Result{}, err
	}

	j := job{home: in.Home, was: was, Progress: in.Progress}
	j.pack = installed{dir: Dir(in.Home, offer.Name, offer.Version)}
	j.pack.entry, _ = Usable(offer.Name, offer.Version)
	there := j.reusable(ctx, offer.Download)
	if err := ctx.Err(); err != nil { // 확인을 멈춘 것이지, 받아 둔 것이 틀린 것이 아니다
		return Result{}, err
	}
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
		if err := ownFolders(in.Home, offer.Name, offer.Version); err != nil {
			return Result{}, err
		}
		if fresh != "" {
			if err := putInPlace(fresh, j.pack.dir, filepath.Join(tmp, "replaced")); err != nil {
				return Result{}, err
			}
		} else if _, err := j.whole(); err != nil {
			return Result{}, ErrChanged // 잠금을 기다리는 사이에 remove나 다른 버전의 on이 지웠다
		}
		return j.bring(ctx, false)
	})
	return r, err
}

// lockInstall takes the lock of the one install or switch-on without waiting; the error says that another has it.
func lockInstall(home string) (unlock func(), err error) {
	unlock, ok, err := filelock.Lock(filepath.Join(home, InstallLockName), 0)
	if err == nil && !ok {
		err = errBusy
	}
	return unlock, err
}

// whole opens the pack of the job where the settings would find it.
func (j *job) whole() (installed, error) {
	return openWhole(j.home, config.SearchPack{Name: j.pack.entry.Name, Version: j.pack.entry.Version})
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
			if ctx.Err() != nil {
				return none, ctx.Err()
			}
			return none, &DownloadError{Download: offer.Download, From: in.From, Err: err}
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
	if err := checkPack(ctx, fresh, m); err != nil {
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

// checkPack is selfCheck, and tells damaged files apart: when the check fails and a file has another content, the error
// is the *Problem that says so. So a *StartError is about a pack whose files are right.
func checkPack(ctx context.Context, dir string, m manifest.Manifest) error {
	err := selfCheck(ctx, dir, m)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if files := m.Verify(dir); files != nil {
		return filesProblem(files)
	}
	return err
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
			return &EncoderError{Err: errors.New(faultText(err))} // 확장팩에 든 글이라 실행기가 한 말을 보여도 된다
		}
		got[i] = query.Score(v, m.Scale)
	}
	for i, want := range m.SelfCheck.Scores {
		if !(math.Abs(got[i]-want) <= scoreSlack*math.Abs(want)) {
			return &ScoreError{Got: got[i], Want: want}
		}
		for k, other := range m.SelfCheck.Scores {
			if want > other && !(got[i] > got[k]) {
				return &ScoreError{Got: got[i], Want: want}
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

// TurnOn switches the pack of the settings on again: it checks the encoder, tries every memory without a vector again,
// also those that failed before, and compares past searches as Install does. When they do clearly worse the pack stays
// as it was, unless force. Like Install it does not start while another of the two runs.
func TurnOn(ctx context.Context, home string, force bool, p Progress) (Result, error) {
	was, err := readSetting(home)
	if err != nil {
		return Result{}, err
	}
	if was == nil {
		return Result{}, ErrNoPack
	}
	if err := ownFolders(home, was.Name, was.Version); err != nil {
		return Result{}, err
	}
	unlock, err := lockInstall(home)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	j := job{home: home, was: was, Progress: p}
	return j.locked(ctx, func() (Result, error) {
		if j.pack, err = openWhole(home, *was); err != nil {
			return Result{}, err
		}
		p.step(StepSelfCheck)
		if err := checkPack(ctx, j.pack.dir, j.pack.manifest); err != nil {
			if ctx.Err() == nil {
				keepFault(home, *was, err) // doctor와 status도 이것을 말하게 한다
			}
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
		r.Late = explain(Work(ctx, j.home)) // 설정에 켜져 있는 확장팩을 채운다. 켜지 않았으면 쓰던 것일 수 있다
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

// bring fills the vectors of the pack, compares and switches it on. The caller holds the lock of the install and Lock.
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
			if errors.Is(err, ErrNotApplied) && !same(j.was, on) {
				err = told{err, func() string { return i18n.T("pack.err.not_applied_off") }}
			}
			return r, err
		}
	}
	j.step(StepSwitch)
	if err := ctx.Err(); err != nil {
		return r, err
	}
	if _, err := j.whole(); err != nil { // 없는 것을 켜지 않는다
		return r, err
	}
	fingerprint := j.pack.manifest.Fingerprint(memory.MeaningTextRule)
	if r.Check.Worse && !force {
		// 켜지 않았으면 아무것도 지우지 않는다: 켜져 있던 버전은 계속 쓰이고, 받은 것은 다시 켜 볼 때 쓴다.
		// 켜져 있었어도 찾기가 쓸 수 없는 버전이면 지킬 것이 없다. 새 버전을 꺼진 채로 적어 on --force로 켤 수 있게 한다.
		_, r.Unremoved = removeOwn(j.home, isTemp)
		if j.was != nil && j.was.On && usedByFinds(j.home, *j.was) {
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
	// 다른 명령이 껐거나 지웠거나, 전에 읽은 설정을 저장해 옛 버전으로 돌려놓았을 수 있다. 그 버전이 쓰일 것을 지우지 않는다.
	now, err := readSetting(j.home)
	if err == nil && !same(now, on) {
		r.On = false
		return r, ErrChanged
	}
	if err != nil {
		r.Late = errors.Join(r.Late, err)
		return r, nil
	}
	_, err = removeOwn(j.home, func(o own) bool { return o.name != r.Name || o.version != r.Version }) // 임시 폴더도
	r.Unremoved = errors.Join(err, keepVectors(j.home, fingerprint))
	return r, nil
}

// usedByFinds says whether finds can use the pack set names.
func usedByFinds(home string, set config.SearchPack) bool {
	_, err := openPack(home, set.Name, set.Version)
	return err == nil
}

// keepFault keeps why the pack of the settings does not work, where a fill keeps it. Without vectors there is no place.
func keepFault(home string, set config.SearchPack, cause error) {
	f, err := openVectors(home)
	if err != nil {
		return
	}
	defer f.close()
	if m, err := f.model(set.Name, set.Version); err == nil {
		_ = f.setFault(m.fingerprint, faultOf(cause), time.Now())
	}
}

func (j *job) fill(ctx context.Context, store *memory.Store, in FillInput) error {
	in.Home, in.Dir, in.Manifest, in.Store = j.home, j.pack.dir, j.pack.manifest, store
	got, err := Fill(ctx, in)
	if err == nil && got.Stopped {
		return ErrChanged
	}
	if errors.Is(err, ErrEncoder) { // 고장은 Fill이 적어 두었다. doctor와 같은 명령을 권한다
		if files := j.pack.manifest.Verify(j.pack.dir); files != nil {
			return filesProblem(files)
		}
	}
	return explain(err)
}

// Compare is Check with the pack of the settings, whether or not it is on. begin is called when there is something to
// compare. It changes nothing.
func Compare(ctx context.Context, home string, begin func()) (CheckResult, error) {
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
	begin()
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
		return a.r, explain(a.err)
	case <-ctx.Done():
		return CheckResult{}, ctx.Err()
	}
}

// TurnOff switches the pack of the settings off. was says whether it was on. A fill that runs ends at the next memory.
// When it is not on and an install or a switch-on runs, the error says so: that one would still switch it on.
func TurnOff(home string) (was bool, err error) {
	// 설정보다 잠금이 먼저다: 잠금을 얻고 읽은 「꺼짐」은 뒤집을 쪽이 없는 꺼짐이다. 설치한 적이 없으면 잠금 파일도 만들지 않는다.
	var busy error
	if _, err := os.Lstat(filepath.Join(home, InstallLockName)); err == nil {
		unlock, err := lockInstall(home)
		if err == nil {
			defer unlock()
		} else if busy = err; errors.Is(err, errBusy) {
			busy = i18n.Errorf("pack.err.switching")
		}
	}
	set, err := readSetting(home)
	switch {
	case err != nil:
		return false, err
	case set != nil && set.On:
		off := *set
		off.On = false
		return true, changeSetting(home, set, &off)
	case busy != nil:
		return false, busy
	case set == nil:
		return false, ErrNoPack
	}
	return false, nil
}

// Left is what Remove did not touch.
type Left struct {
	Install bool // the folder of an install, for one or a switch-on still runs
	Others  bool // folders and files that orbit-mem did not make, or a link in the place of its folder
}

// Remove takes the pack out of the settings and then removes the packs, every version, and the vectors. waiting is
// called when it has to wait for a fill, which ends at its next memory. The folder of an install that is still
// downloading is left to it. Nothing below packs that orbit-mem did not make is touched.
func Remove(ctx context.Context, home string, waiting func()) (left Left, err error) {
	if err := unset(home); err != nil {
		return left, err
	}
	unlock, err := waitLock(ctx, home, waiting)
	if err != nil {
		return left, err
	}
	defer unlock()
	// 기다리는 사이에 끝난 설치가 켰을 수 있다.
	if err := unset(home); err != nil {
		return left, err
	}
	unlockInstall, alone, err := filelock.Lock(filepath.Join(home, InstallLockName), 0)
	if err != nil {
		return left, err
	}
	if alone {
		defer unlockInstall()
	}
	left.Others, err = removeOwn(home, func(o own) bool {
		if isTemp(o) && !isGone(o) && !alone {
			left.Install = true
			return false
		}
		return true
	})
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
	return s, explain(err)
}
