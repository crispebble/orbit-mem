package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 기억 하나는 한 공간에만 있다: 이 기기의 DB이거나 계정의 클라우드 공간이다. 읽기는 이 기기의 DB와 클라우드 공간의 사본을 함께
// 본다. 쓰기는 한 곳으로만 간다.
//
//   - 새 기억: 적용 대상(appliesTo)을 사람이 클라우드에 두기로 골랐으면 클라우드, 아니면 이 기기.
//   - 고침과 되돌리기: 그 기억이나 변경이 있는 곳. 고른 것이 그새 달라졌어도 옮기지 않는다.
//
// 클라우드로 가는 쓰기는 서버가 판정하고 적는다. 닿지 못하면 이 컴퓨터의 보낼 목록에 남기고 성공으로 답한다(MemoryOut.Unsent). 이
// 기기의 DB에 대신 적지 않는다: 어디에 있는지 모르는 기억이 생기지 않게 한다. 비밀값 검사는 보내기 전에 이 기기가 한다.

// Cloud is the account's space on a server, as this device reaches it.
type Cloud struct {
	DB string // 사본
	// Open opens what this device reads of the space: the replica with the writes that wait to be sent. nil: DB alone. Its
	// results are those of memory.OpenRead.
	Open   func() (*memory.Store, memory.SchemaInfo, error)
	Device string // 서버가 준 기기 id. 원격이 없는 폴더의 기억을 다른 기기의 것과 가른다
	Name   string // 사람과 AI에게 보일 서버의 이름
	// Takes says whether new memories of a scope go to the space. nil: none do.
	Takes func(scope string) bool
	// Early gives the ids of the marks of split texts that writes of this device left and no learning cleanup has dealt
	// with, so that one is brought forward (memory.LearnOptions.Early), and Settled drops those one did
	// (memory.LearnOptions.Settled). nil: none.
	Early   func() []string
	Settled func(ids []string)
	// Fresh says whether a learning cleanup may start now: the replica is recent enough for what the account keeps on
	// the server. nil: it may.
	Fresh func() bool
	// Send runs a write tool in the space and brings the replica up to it. The answer of a write that the server has not
	// got yet has the field "unsent" (MemoryOut.Unsent, RevertOut.Unsent). nil: the space is only read.
	Send func(Sending) (json.RawMessage, error)
	// Learn has the space apply the items of a cleanup report, as memory.LearnOptions.Send, and LearnMax is its SendMax. nil: the
	// space is only read.
	Learn    func(memory.LearnSending) (memory.LearnSent, error)
	LearnMax int
	// Sync brings the replica up to date.
	Sync func() error
	// ReadOnly says that this connection is known to only read the space: new memories stay on this device (Takes is then
	// false) and the answer says why. Send still asks the server, whose answer is what holds.
	ReadOnly bool
	// Confirm, set when ReadOnly, asks the server before a write acts on that. It gives the space as it is to be written
	// to, with ok false when this connection still only reads it. A connection that was ended is given as one that may
	// write, so that what is sent is refused as any such connection's is.
	Confirm func() (c Cloud, ok bool)
	// Sent says why a save with the caller's idempotency key must not be kept on this device: the server has it, or may
	// have it. nil error when it does not. nil func: the space is never sent to.
	Sent func(key string) error
	// Broken is why the settings of the space cannot be read: nothing is then written, since it is not known where to.
	Broken error
}

// ErrReadOnly is a change of the space that this connection may not make. Nothing was changed, here either.
var ErrReadOnly = i18n.Err("cloud.err.read_only")

// Sending is a write tool's call to the space.
type Sending struct {
	Name string
	Args any
	// Key is the caller's idempotency key of a memory_save, empty without one, and ArgsHash the hash the server compares a
	// repeated call by.
	Key, ArgsHash string
	// Save is a memory_save as this device checked it, with its scope and project as the space names them: what it may write
	// over is looked for with it (memory.Store.SavesOver). It is not sent.
	Save     *memory.SaveInput
	Person   bool   // 사람이 부른 명령
	Trust    string // 출처 등급의 상한
	Host     string
	Session  string
	Folder   *place.Folder // 폴더에 묶인 기억일 때만: 폴더의 경로를 까닭 없이 보내지 않는다
	Evidence *Evidence
}

// Spaces of a memory (MemoryOut.Space), given only on a device that is connected to a server.
const (
	SpaceDevice = "device"
	SpaceCloud  = "cloud"
)

// space is the cloud space for one call. s is the replica, nil when there is none this binary reads.
type space struct {
	Cloud
	s *memory.Store
}

// cloud opens the space, nil on a device that is not connected.
func (h handlers) cloud() *space {
	if h.o.Cloud == nil {
		return nil
	}
	c, ok := h.o.Cloud()
	if !ok {
		return nil
	}
	sp := &space{Cloud: c}
	sp.open(h.s)
	return sp
}

// View opens what this device reads of the space (Open, DB).
func (c Cloud) View() (*memory.Store, memory.SchemaInfo, error) {
	if c.Open != nil {
		return c.Open()
	}
	return memory.OpenRead(c.DB)
}

func (sp *space) open(local *memory.Store) {
	s, info, err := sp.View()
	if err != nil {
		return
	}
	if info.State != memory.SchemaOK {
		s.Close()
		return
	}
	s.Policy, s.Now = local.Policy, local.Now
	sp.s = s
}

func (sp *space) close() {
	if sp != nil && sp.s != nil {
		sp.s.Close()
	}
}

// confirm asks the server before a write acts on the belief that this connection only reads (Cloud.Confirm).
func (sp *space) confirm() {
	if sp != nil && sp.Confirm != nil {
		if now, ok := sp.Confirm(); ok {
			sp.Cloud = now
		}
	}
}

// replica says whether there is a replica to read.
func (sp *space) replica() bool { return sp != nil && sp.s != nil }

func (sp *space) takes(scope string) bool { return sp.Cloud.Takes != nil && sp.Cloud.Takes(scope) }

// refresh reads the replica again after a sync.
func (sp *space) refresh(local *memory.Store) {
	if sp.Sync == nil || sp.Sync() != nil {
		return
	}
	sp.close()
	sp.s = nil
	sp.open(local)
}

// at is h over the space's replica.
func (h handlers) at(sp *space) handlers {
	h.s = sp.s
	return h
}

// owns says whether a write to what has finds belongs to the space: this device does not have it and the replica does.
// What neither has is looked for once more after a sync, and is this device's to refuse if it is still not there: an id
// typed wrong must not send what was written for it.
func (h handlers) owns(sp *space, has func(*memory.Store) bool) bool {
	if sp == nil || has(h.s) {
		return false
	}
	if sp.replica() && has(sp.s) {
		return true
	}
	sp.refresh(h.s)
	return sp.replica() && has(sp.s)
}

func hasMemory(id string) func(*memory.Store) bool {
	return func(s *memory.Store) bool { _, err := s.Get(id); return err == nil }
}

func hasChange(id string) func(*memory.Store) bool {
	return func(s *memory.Store) bool { _, err := s.LedgerEntry(id); return err == nil }
}

func hasSession(id string) func(*memory.Store) bool {
	return func(s *memory.Store) bool {
		lines, err := s.Ledger(memory.LedgerFilter{})
		return err == nil && slices.ContainsFunc(lines, func(e memory.LedgerEntry) bool { return e.Session == id })
	}
}

// send runs a write in the space and reads its answer into out.
func (h handlers) send(sp *space, in Sending, out any) error {
	if sp.Broken != nil {
		return sp.Broken
	}
	if sp.Send == nil {
		return ErrReadOnly
	}
	in.Person = h.o.Actor == memory.ActorUser
	in.Trust, in.Host, in.Session = h.o.TrustLimit, h.o.Host, h.o.Session
	raw, err := sp.Cloud.Send(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// folderFor is the session's folder when scope or label names a folder, nil otherwise: only then does the server need it.
func (h handlers) folderFor(scope, label string) *place.Folder {
	if scope != place.ScopeUnknown && !place.IsFolder(strings.TrimPrefix(scope, "project:")) {
		return nil
	}
	f := h.o.folder()
	if place.IsFolder(label) { // 세션 폴더가 아니라 이름을 댄 폴더의 것일 수 있다
		f.Scope, f.Dir = "project:"+label, label
	}
	return &f
}

// linksIn refuses a link or a replacement from a memory of the space to one of this device: a memory names only those
// beside it. An id this device does not have either is the server's to judge.
func (h handlers) linksIn(sp *space, ids []string) error {
	for _, id := range ids {
		if hasMemory(id)(h.s) && !(sp.replica() && hasMemory(id)(sp.s)) {
			return fmt.Errorf("%w: %s", memory.ErrInvalid, i18n.T("cloud.err.other_space", id))
		}
	}
	return nil
}

// maskSource hides the secrets of a source before it leaves the device, as a save does before it is stored.
func maskSource(s SourceIn) SourceIn {
	s.Excerpt, s.Ref = memory.MaskSecrets(s.Excerpt), memory.MaskSecrets(s.Ref)
	s.Excerpts = slices.Clone(s.Excerpts)
	for i, t := range s.Excerpts {
		s.Excerpts[i] = memory.MaskSecrets(t)
	}
	return s
}

func notes(links []LinkIn, unlinks []UnlinkIn) []string {
	var out []string
	for _, l := range links {
		out = append(out, l.Note)
	}
	for _, l := range unlinks {
		out = append(out, l.Reason)
	}
	return out
}

// savedHere says whether this device has saved with the caller's key: such a save is answered from here, wherever a new
// one would go.
func (h handlers) savedHere(key string) bool {
	if key == "" {
		return false
	}
	_, ok, _ := h.s.SaveRequest(key) // 읽지 못하면 저장할 때 같은 오류가 난다
	return ok
}

// mayKeep says with nil that the save in may be kept on this device: the server does not have it under the caller's key,
// and, when the space may only be read, it changes nothing there.
func (h handlers) mayKeep(sp *space, in SaveIn) error {
	if sp == nil {
		return nil
	}
	if in.IdempotencyKey != "" && sp.Sent != nil {
		if err := sp.Sent(in.IdempotencyKey); err != nil {
			return err
		}
	}
	if sp.ReadOnly {
		return h.pointsThere(sp, append(linkIDs(in.Links), in.Supersedes...))
	}
	return nil
}

// pointsThere refuses a save kept on this device because the space may only be read, when it replaces or links a memory
// of the space: that would change the space, and a memory on this device cannot name one that is only there.
func (h handlers) pointsThere(sp *space, ids []string) error {
	for _, id := range ids {
		if h.owns(sp, hasMemory(id)) {
			return fmt.Errorf("%w: %s", ErrReadOnly, i18n.T("cloud.err.read_only_target", id))
		}
	}
	return nil
}

// cloudSave sends a save that passed this device's checks (si, from in) to the space. hash is saveHash of the call as it came.
func (h handlers) cloudSave(sp *space, in SaveIn, si memory.SaveInput, hash string) (SaveOut, error) {
	if err := h.linksIn(sp, append(linkIDs(in.Links), in.Supersedes...)); err != nil {
		return SaveOut{}, err
	}
	if err := memory.ScreenEntry(notes(in.Links, nil), nil); err != nil {
		return SaveOut{}, err
	}
	in.AppliesTo, in.Scope, in.Project = place.AppliesTo(si.Scope), "", ""
	in.ReviewAfterDays, in.Source = si.ReviewAfterDays, maskSource(in.Source)
	there := si
	there.Scope, there.Project = place.ToDevice(si.Scope, si.Project, sp.Device)
	req := Sending{Name: "memory_save", Args: in, Key: in.IdempotencyKey, ArgsHash: hash, Save: &there, Folder: h.folderFor(si.Scope, si.Project)}
	if si.Source.Rechecked || si.Source.Hash != "" {
		req.Evidence = &Evidence{Rechecked: si.Source.Rechecked, Hash: si.Source.Hash}
	}
	var out SaveOut
	if err := h.send(sp, req, &out); err != nil {
		return SaveOut{}, err
	}
	out.Space = SpaceCloud
	return out, nil
}

// cloudUpdate sends an update of a memory of the space.
func (h handlers) cloudUpdate(sp *space, in UpdateIn) (MemoryOut, error) {
	if err := h.linksIn(sp, linkIDs(in.Link)); err != nil {
		return MemoryOut{}, err
	}
	before, err := sp.s.Get(in.ID)
	if err != nil {
		return MemoryOut{}, err
	}
	title, body := before.Title, before.Body
	texts := notes(in.Link, in.Unlink)
	if in.Title != nil {
		title = *in.Title
		texts = append(texts, title)
	}
	if in.Body != nil {
		body = *in.Body
		texts = append(texts, body)
	}
	for _, list := range []*[]string{in.Tags, in.Aliases, in.Tools} {
		if list != nil {
			texts = append(texts, *list...)
		}
	}
	if err := memory.ScreenEntry(texts, nil); err != nil {
		return MemoryOut{}, err
	}
	in.Reason = memory.MaskSecrets(in.Reason)
	rewrites := h.dated(&in, before)
	req := Sending{Name: "memory_update"}
	var warns []string
	if in.Scope != "" || in.AppliesTo != "" {
		scope, label, w, err := h.appliesTo(strings.TrimSpace(in.AppliesTo), in.Scope, in.Project, false, title+"\n"+body)
		if err != nil {
			return MemoryOut{}, err
		}
		warns = w
		in.AppliesTo, in.Scope, in.Project = place.AppliesTo(scope), "", ""
		req.Folder = h.folderFor(scope, label)
	}
	req.Args = in
	var out MemoryOut
	if err := h.send(sp, req, &out); err != nil {
		return MemoryOut{}, err
	}
	out.Space, out.Warnings, out.Rewrites = SpaceCloud, join(warns, out.Warnings), join(rewrites, out.Rewrites)
	return out, nil
}

// dated turns the relative times of the title and body that in gives the memory before into dates, as a save does: the server
// may get the edit on another day. It gives what it turned (MemoryOut.Rewrites).
func (h handlers) dated(in *UpdateIn, before memory.Memory) []string {
	texts := memory.SaveInput{Kind: before.Kind}
	if in.Kind != nil {
		texts.Kind = *in.Kind
	}
	if in.Title != nil {
		texts.Title = *in.Title
	}
	if in.Body != nil {
		texts.Body = *in.Body
	}
	for _, src := range before.Sources { // 옮겨 적은 사용자의 말은 그대로 둔다
		if src.Kind == memory.SourceQuote {
			texts.Source = memory.Source{Kind: src.Kind, Excerpt: src.Excerpt}
			break
		}
	}
	notes, err := memory.Screen(&texts, h.s.Now())
	if err != nil { // 받지 않을 글인지는 서버가 말한다
		return nil
	}
	if in.Title != nil {
		in.Title = &texts.Title
	}
	if in.Body != nil {
		in.Body = &texts.Body
	}
	return notes
}

// join is a and then what b adds to it.
func join(a, b []string) []string {
	for _, w := range b {
		if !slices.Contains(a, w) {
			a = append(a, w)
		}
	}
	return a
}

// cloudRevert undoes a change or a session's changes in the space. The changes of a session may be on both sides: the
// server's go first, since they are the ones that may not be reached, and this device's follow.
func (h handlers) cloudRevert(sp *space, in RevertIn) (RevertOut, error) {
	var out RevertOut
	err := h.send(sp, Sending{Name: "memory_revert", Args: in}, &out)
	return out, err
}

// errTried ends a revert that was only tried.
var errTried = errors.New("tried")

// tryRevert says why the session cannot be reverted on this device, nil when it can. Nothing is changed.
//
// 따로 연 저장소로 해 본다: 이 저장소의 Room을 바꾸면 그사이 함께 온 다른 부름의 저장이 errTried로 끝난다.
func (h handlers) tryRevert(session string) error {
	s, err := memory.Open(h.s.Path())
	if err != nil {
		return err
	}
	defer s.Close()
	s.Policy, s.Now, s.LocalFiles, s.Guarded = h.s.Policy, h.s.Now, h.s.LocalFiles, h.s.Guarded
	s.Room = func(used int64) error { // 쓸 것을 다 쓴 뒤, 커밋하기 전에 묻는 곳이다
		if h.s.Room != nil {
			if err := h.s.Room(used); err != nil {
				return err
			}
		}
		return errTried
	}
	if _, err = s.RevertSession(session, h.o.who("", "")); errors.Is(err, errTried) {
		return nil
	}
	return err
}

// nothingToRevert says whether err is that session has nothing left to undo (memory.Store.RevertSession), which is no refusal.
// 기억 쪽의 이 오류에는 가려 볼 이름이 없고 ErrInvalid는 다른 거절도 감싼다. 그래서 같은 글로 가린다.
func nothingToRevert(err error, session string) bool {
	return errors.Is(err, memory.ErrInvalid) && err.Error() == i18n.Errorf("memory.err.session_nothing", memory.ErrInvalid, session).Error()
}

// revertBoth is cloudRevert and then the same session on this device. This device's part is tried first, so that the two are
// done together or not at all: only what changes here in between can still come between them. When nothing of the session is
// left to undo on this device, the space's part is all there is to do.
func (h handlers) revertBoth(sp *space, session string) (RevertOut, error) {
	if err := h.tryRevert(session); nothingToRevert(err, session) {
		return h.cloudRevert(sp, RevertIn{Session: session})
	} else if err != nil {
		return RevertOut{}, err
	}
	res, err := h.cloudRevert(sp, RevertIn{Session: session})
	if err != nil {
		return res, err
	}
	mine, err := h.s.RevertSession(session, h.o.who("", ""))
	if err != nil {
		return RevertOut{}, fmt.Errorf("%s: %w", i18n.T("cloud.err.half_reverted", strings.Join(res.Changes, ", ")), err)
	}
	res.Changes = append(res.Changes, mine.Changes...)
	res.Reverted = append(res.Reverted, mine.Reverted...)
	res.Changed = append(res.Changed, mine.Changed...)
	res.PinDropped = append(res.PinDropped, mine.PinDropped...)
	return res, nil
}

// Space opens the cloud space's replica for a command that reads or writes past the tools: nil when the device is not
// connected or has no replica yet. The caller closes it.
func (t Tools) Space() (*memory.Store, func()) {
	sp := t.h.cloud()
	if !sp.replica() {
		return nil, func() {}
	}
	return sp.s, sp.close
}

// InCloud says whether memory id is one of the cloud space.
func (t Tools) InCloud(id string) bool { return t.inCloud(hasMemory(id)) }

// ChangeInCloud says whether change id is one of the cloud space.
func (t Tools) ChangeInCloud(id string) bool { return t.inCloud(hasChange(id)) }

func (t Tools) inCloud(has func(*memory.Store) bool) bool {
	sp := t.h.cloud()
	defer func() { sp.close() }()
	return t.h.owns(sp, has)
}

func fails[Out any](err error) (*mcp.CallToolResult, Out, error) {
	var zero Out
	r, _ := toolError(err)
	return r, zero, nil
}
