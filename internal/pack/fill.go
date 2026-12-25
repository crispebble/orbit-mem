package pack

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// 채우기가 지키는 것:
//   - 벡터 파일에 쓰는 것은 잠금을 쥔 하나뿐이고, 벡터 하나가 트랜잭션 하나다. 언제 죽어도 다음 실행이 남은 것을 잇는다.
//   - 기억 DB는 읽기만 하고, 실행기를 기다리는 동안 트랜잭션도 결과 줄도 쥐지 않는다. 저장과 다른 훅이 이것 때문에 기다리지 않는다.
//   - 글을 읽은 때와 벡터를 쓰는 때 사이에 기억이 바뀌거나 지워질 수 있다. 쓰기 전에 글이 같은지 보고, 쓴 뒤에 아직 있는지 본다.
//     영구 삭제는 기억을 먼저 지우고 벡터를 지우므로(Forget), 두 순서 가운데 어느 쪽이든 하나가 벡터를 지운다.

const (
	// maxTries is how many fills try a memory that cannot be encoded.
	maxTries = 3
	// maxFailures is how many times the encoder may become useless at a memory in one fill, by taking too long, by
	// ending, or by leaving the protocol, before the encoder is what is wrong, even though it passes the check in
	// between: each time can take a whole time limit, and an encoder that works for a few texts after every start
	// would go on like that through all memories. An answer that a text cannot be encoded does not count, however
	// many there are: it comes fast, and those memories must not keep the others from being filled.
	maxFailures = 5
)

// ErrSchema is the error of a fill from a memory DB whose schema is not the one of this program. Nothing was done.
var ErrSchema = errors.New("pack: the memory DB has another schema version")

// FillInput says what to fill. The caller holds Lock.
type FillInput struct {
	Home     string            // ORBIT_HOME, where the vector file is
	Dir      string            // the pack folder
	Manifest manifest.Manifest // of the pack in Dir
	Store    *memory.Store     // only read
	// NewEncoder starts an encoder; nil starts the one of the pack in Dir. It is called when there is something to
	// encode, and again after a failure.
	NewEncoder func(ctx context.Context) (Encoder, error)
	// Valid says whether the work is still wanted; nil is always. It is asked around every memory, and a false ends
	// the fill (FillResult.Stopped).
	Valid func() bool
	// Progress, when set, is told after every memory how many of those known so far are done, failures included.
	Progress func(done, total int)
	// Retry forgets the failures and the error earlier fills kept for this pack, so everything is tried again.
	Retry bool

	// tried are the texts that already failed in this run.
	tried map[attempt]string
	// checked, when set, runs between the last look at a memory and the write about it (tests change it there).
	checked func(id string)
}

// attempt is a memory tried with a pack.
type attempt struct{ fingerprint, id string }

// FillResult is what a fill did.
type FillResult struct {
	Total   int  // current memories
	Made    int  // vectors made
	Failed  int  // memories that failed now
	Skipped int  // memories not tried any more, for they failed in three fills
	Stopped bool // Valid ended the fill
}

// Fill makes the vectors the current memories lack, the newest memory first, until every one has the vector of its
// text or failed, those saved meanwhile included. It removes the vectors of this pack whose memory is not current any
// more, and leaves those of other packs alone. It does not look at the settings.
//
// A memory that fails while the encoder passes the self check of the pack is left for the next fill, three times at
// most as long as its text is the same. When the encoder does not start, fails the self check, or hangs or ends at one
// memory after another, the error is ErrEncoder, and the reason is kept in the vector file until a vector can be made
// again. Memories for which the encoder answers with an error never end the fill, however many they are. The error is
// ErrSchema for a memory DB this program should not read, and that of ctx when it ends.
func Fill(ctx context.Context, in FillInput) (FillResult, error) {
	if in.NewEncoder == nil {
		in.NewEncoder = func(ctx context.Context) (Encoder, error) { return StartEncoder(ctx, in.Dir) }
	}
	if in.Valid == nil {
		in.Valid = func() bool { return true }
	}
	if in.tried == nil {
		in.tried = map[attempt]string{}
	}
	f := &filler{FillInput: in, fingerprint: in.Manifest.Fingerprint(memory.MeaningTextRule)}
	if err := checkSchema(in.Store); err != nil {
		return f.result, err
	}
	if !in.Valid() { // 잠금을 얻는 사이에 확장팩을 지웠을 수 있다: 벡터 파일을 다시 만들지 않는다
		f.result.Stopped = true
		return f.result, nil
	}
	var err error
	if f.vectors, err = makeVectors(in.Home); err != nil {
		return f.result, fmt.Errorf("pack: open the vector file: %w", err)
	}
	defer f.vectors.close()
	defer f.closeEncoder()
	if err := f.vectors.use(f.fingerprint, in.Manifest.Name, in.Manifest.Version, in.Retry); err != nil {
		return f.result, err
	}
	err = f.run(ctx)
	return f.result, err
}

func checkSchema(s *memory.Store) error {
	info, err := s.Schema()
	if err != nil {
		return err
	}
	if info.State != memory.SchemaOK {
		return fmt.Errorf("%w: %s", ErrSchema, info.State)
	}
	return nil
}

type filler struct {
	FillInput
	fingerprint string
	vectors     *vectorFile
	encoder     Encoder // nil until it is needed
	useless     int     // how often a memory left the encoder of no use (maxFailures)
	result      FillResult
}

// run goes round after round: a round takes the memories that lack a vector at its start.
func (f *filler) run(ctx context.Context) error {
	done := 0
	for {
		s, err := look(f.Store, f.vectors, f.fingerprint, f.tried)
		if err != nil {
			return err
		}
		if err := f.vectors.drop(f.fingerprint, s.gone); err != nil {
			return err
		}
		f.result.Total, f.result.Skipped = s.current, s.skipped
		if len(s.todo) == 0 {
			return nil
		}
		total := done + len(s.todo)
		for _, id := range s.todo {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := f.one(ctx, id); err != nil {
				if errors.Is(err, errUnwanted) {
					f.result.Stopped = true
					return nil
				}
				return err
			}
			if done++; f.Progress != nil {
				f.Progress(done, total)
			}
		}
	}
}

// errUnwanted says that Valid ended the fill.
var errUnwanted = errors.New("pack: the fill is not wanted any more")

// one makes and stores the vector of one memory, or keeps its failure.
func (f *filler) one(ctx context.Context, id string) error {
	if !f.Valid() {
		return errUnwanted
	}
	text, key, ok, err := currentText(f.Store, id)
	if err != nil || !ok {
		return err
	}
	if f.encoder == nil {
		if f.encoder, err = f.NewEncoder(ctx); err != nil {
			f.encoder = nil
			return f.fault(ctx, err)
		}
	}
	v, failed := f.encoder.Encode(ctx, text)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !f.Valid() {
		return errUnwanted
	}
	if failed != nil {
		if err := f.selfCheck(ctx); err != nil {
			return f.fault(ctx, err)
		}
	}
	if err := f.store(id, key, v, failed); err != nil {
		return err
	}
	if failed == nil || refused(failed) {
		return nil
	}
	if f.useless++; f.useless >= maxFailures {
		// failed를 감싸지 않고 글만 옮긴다: 이 실행기는 기억의 글을 읽었으니 그것이 한 말을 남기면 안 된다.
		return f.fault(ctx, fmt.Errorf("the encoder failed %d times, the last time because %s", f.useless, strings.TrimPrefix(failed.Error(), "pack: ")))
	}
	return nil
}

// store writes what came out for the memory, unless its text is another one by now.
func (f *filler) store(id, key string, v []byte, failed error) error {
	if _, now, ok, err := currentText(f.Store, id); err != nil || !ok || now != key {
		return err // 글이 바뀌었으면 다음 바퀴가 새 글로 한다
	}
	if f.checked != nil {
		f.checked(id)
	}
	if failed != nil {
		f.tried[attempt{f.fingerprint, id}] = key
		f.result.Failed++
		if err := f.vectors.putFailure(f.fingerprint, id, key, failed.Error()); err != nil {
			return err
		}
	} else {
		if err := f.vectors.put(f.fingerprint, id, key, v); err != nil {
			return err
		}
		f.result.Made++
	}
	// 확인하지 못했으면 지운다. 벡터는 다시 만들 수 있지만, 지운 기억의 벡터는 남으면 안 된다.
	if _, _, ok, err := currentText(f.Store, id); err != nil || !ok {
		return errors.Join(err, f.vectors.drop(f.fingerprint, []string{id}))
	}
	return nil
}

// selfCheck starts the encoder anew and has it encode a text of the pack: after a failure it tells whether the
// encoder or the memory is to blame.
func (f *filler) selfCheck(ctx context.Context) error {
	f.closeEncoder()
	var err error
	if f.encoder, err = f.NewEncoder(ctx); err != nil {
		f.encoder = nil
		return err
	}
	_, err = f.encoder.Encode(ctx, f.Manifest.SelfCheck.Texts[0])
	return err
}

// fault keeps why the encoder does not work and gives the error of the fill.
func (f *filler) fault(ctx context.Context, cause error) error {
	if ctx.Err() != nil { // 멈추라고 해서 끝난 것은 고장이 아니다
		return ctx.Err()
	}
	text := faultText(cause)
	return errors.Join(fmt.Errorf("%w: %s", ErrEncoder, text), f.vectors.setFault(f.fingerprint, text, time.Now()))
}

func (f *filler) closeEncoder() {
	if f.encoder != nil {
		_ = f.encoder.Close()
		f.encoder = nil
	}
}

// currentText reads the text of a current memory and its key. ok is false when the memory is not there or not current.
func currentText(s *memory.Store, id string) (text, key string, ok bool, err error) {
	m, err := s.Get(id)
	if errors.Is(err, memory.ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil || m.State != memory.StateCurrent {
		return "", "", false, err
	}
	return memory.MeaningText(m), memory.MeaningTextKey(m), true, nil
}

// survey is how the vectors of a pack stand against the memories.
type survey struct {
	current int      // current memories
	todo    []string // those to encode, the newest first
	skipped int      // those that failed too often
	gone    []string // memories with rows of the pack that are not current
}

// look compares the vectors with the memories. It only reads.
func look(store *memory.Store, vectors *vectorFile, fingerprint string, tried map[attempt]string) (survey, error) {
	var s survey
	list, err := store.List(memory.StateCurrent)
	if err != nil {
		return s, err
	}
	have := map[string]string{}
	if err := vectors.each(fingerprint, func(id, key string, _ []byte) { have[id] = key }); err != nil {
		return s, err
	}
	skips, err := vectors.skips(fingerprint)
	if err != nil {
		return s, err
	}
	s.current = len(list)
	current := make(map[string]bool, len(list))
	for _, m := range list {
		current[m.ID] = true
		key := memory.MeaningTextKey(m)
		if k, ok := have[m.ID]; ok && k == key {
			continue
		}
		if skip, ok := skips[m.ID]; ok && skip.textKey == key && skip.tries >= maxTries {
			s.skipped++
			continue
		}
		if tried[attempt{fingerprint, m.ID}] != key {
			s.todo = append(s.todo, m.ID)
		}
	}
	for id := range have {
		if !current[id] {
			s.gone = append(s.gone, id)
		}
	}
	for id := range skips {
		if _, twice := have[id]; !current[id] && !twice {
			s.gone = append(s.gone, id)
		}
	}
	return s, nil
}

// installed is a pack that this program can use.
type installed struct {
	entry    CatalogEntry
	dir      string
	manifest manifest.Manifest
}

// openPack finds the pack the settings name.
func openPack(home, name, version string) (installed, error) {
	// 폴더 경로에 넣기 전에 목록에서 찾는다: 설정 파일의 이름은 사람이 쓴 값이다.
	entry, ok := Usable(name, version)
	if !ok {
		return installed{}, fmt.Errorf("pack: this orbit-mem cannot use %q version %q", name, version)
	}
	p := installed{entry: entry, dir: Dir(home, name, version)}
	var err error
	if p.manifest, err = manifest.Read(p.dir); err != nil {
		return installed{}, err
	}
	if p.manifest.Name != name || p.manifest.Version != version {
		return installed{}, fmt.Errorf("pack: %s holds %q version %q", p.dir, p.manifest.Name, p.manifest.Version)
	}
	return p, nil
}

// Work fills the vectors of the pack the settings name, as Fill does, until no memory lacks one, and ends early when
// the settings do not name it any more or switch it off. It is what a background process runs after memories changed.
// When another holder has the lock it ends at once: one that runs Work looks again after it gave the lock back, and
// so finds what this call was for. Without a pack that is on, and without a memory DB, it does nothing and makes no
// file. A memory that fails is tried once.
//
// First, and also without a pack that is on, it removes the vectors, those of every pack, of memories that are not in the
// memory DB any more: an orbit-mem that knows no packs removes a memory for good and leaves them.
func Work(ctx context.Context, home string) error { return (&worker{home: home}).run(ctx) }

type worker struct {
	home  string
	tried map[attempt]string
	// filled, when set, runs after a fill, before the lock is given back (tests save a memory there).
	filled func()
}

func (w *worker) run(ctx context.Context) error {
	w.tried = map[attempt]string{}
	purged := w.purge()
	return errors.Join(purged, w.fillAll(ctx))
}

// purge removes the vectors and failures of memories that are gone for good. It does nothing when it cannot be sure
// which those are, or when another holder has the lock.
func (w *worker) purge() error {
	if _, err := os.Lstat(filepath.Join(w.home, VectorsName)); err != nil {
		return nil // 잠금 파일도 만들지 않는다
	}
	unlock, ok, err := Lock(w.home, 0)
	if err != nil || !ok {
		return err
	}
	defer unlock()
	// 기억을 읽는 것은 잠금을 얻은 뒤다: 지금 있는 벡터의 기억은 모두 그 전에 저장되었으니, 목록에 없으면 지운 것이다.
	store, err := w.store()
	if errors.Is(err, ErrSchema) {
		return nil // 이 기억 DB를 읽는 판이 지운다. 켜져 있으면 채우기가 까닭을 말한다
	} else if err != nil || store == nil {
		return err
	}
	defer store.Close()
	list, err := store.List()
	if err != nil {
		return err
	}
	there := make(map[string]bool, len(list))
	for _, m := range list {
		there[m.ID] = true
	}
	err = dropGone(w.home, there)
	switch {
	case damaged(err):
		return removeVectors(w.home)
	case errors.Is(err, errNewer):
		return nil // 이것도 그 파일을 만든 판이 지운다
	}
	return err
}

func dropGone(home string, there map[string]bool) error {
	f, err := openVectorsWithin(home, fillBusy)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer f.close()
	ids, err := f.ids()
	if err != nil {
		return err
	}
	return f.drop("", slices.DeleteFunc(ids, func(id string) bool { return there[id] }))
}

// fillAll fills until no memory lacks a vector.
func (w *worker) fillAll(ctx context.Context) error {
	for again := false; ; again = true {
		set, err := w.setting()
		if err != nil || set == nil || !set.On {
			return err
		}
		p, err := openPack(w.home, set.Name, set.Version)
		if err != nil {
			return err
		}
		if again {
			// 잠금을 푼 뒤에 살펴야 빠지는 것이 없다: 그 전에 저장하거나 지운 쪽은 잠금을 얻지 못하고 끝났고, 그 뒤에 하는 쪽은
			// 잠금을 얻는다.
			if err := w.purge(); err != nil {
				return err
			}
			if left, err := w.left(p); err != nil || !left {
				return err
			}
		}
		if ran, err := w.fill(ctx, *set, p); err != nil || !ran {
			return err
		}
	}
}

// setting reads which pack to use. The settings file is not replaced in one step, so a read that fails is done again.
func (w *worker) setting() (*config.SearchPack, error) {
	path := config.Paths{Home: w.home}.Config()
	c, err := config.Load(path)
	if err != nil {
		time.Sleep(20 * time.Millisecond)
		if c, err = config.Load(path); err != nil {
			return nil, err
		}
	}
	return c.SearchPack, nil
}

// store opens the memory DB to read it; nil when there is none.
func (w *worker) store() (*memory.Store, error) {
	s, info, err := memory.OpenRead(config.Paths{Home: w.home}.DB())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil && info.State != memory.SchemaOK {
		s.Close()
		return nil, fmt.Errorf("%w: %s", ErrSchema, info.State)
	}
	return s, err
}

// fill does one fill with the lock. ran is false when there is nothing to fill from, or another holder has the lock.
func (w *worker) fill(ctx context.Context, set config.SearchPack, p installed) (ran bool, err error) {
	store, err := w.store()
	if err != nil || store == nil {
		return false, err
	}
	defer store.Close()
	unlock, ok, err := Lock(w.home, 0)
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	_, err = Fill(ctx, FillInput{Home: w.home, Dir: p.dir, Manifest: p.manifest, Store: store, tried: w.tried, Valid: func() bool {
		now, err := w.setting()
		return err != nil || (now != nil && *now == set)
	}})
	if err == nil && w.filled != nil {
		w.filled()
	}
	return true, err
}

// left says whether a memory lacks a vector that this run has not tried.
func (w *worker) left(p installed) (bool, error) {
	store, err := w.store()
	if err != nil || store == nil {
		return false, err
	}
	defer store.Close()
	vectors, err := openVectors(w.home)
	var s survey
	if err == nil {
		s, err = look(store, vectors, p.manifest.Fingerprint(memory.MeaningTextRule), w.tried)
		vectors.close()
	}
	// 바쁘면 남았는지 알 수 없다. 남았다고 보면 잠금이 가른다: 다른 쪽이 쥐고 있으면 그쪽이 다시 살피고, 아니면 이쪽이 채운다.
	if errors.Is(err, fs.ErrNotExist) || damaged(err) || sqlitedb.IsBusy(err) {
		return true, nil
	}
	return len(s.todo) > 0, err
}
