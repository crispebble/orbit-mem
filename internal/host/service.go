package host

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/mcpserver"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// Upkeep is the port of what runs after a main session's context (the daily copy and tidy the
// assembly point starts). It runs in the record stage, so it ends before the operation does.
type Upkeep interface {
	AfterSessionStart(s *memory.Store, cfg config.Config)
}

// UpkeepFunc is an Upkeep from a function.
type UpkeepFunc func(s *memory.Store, cfg config.Config)

func (f UpkeepFunc) AfterSessionStart(s *memory.Store, cfg config.Config) { f(s, cfg) }

// UtteranceSource is the port of a reader of the host's own record of a conversation (Request.Trail).
// Record reads the part of the record at trail it has not read for
// host and session and keeps in s how far it read, with the record's path and the session it carries on from
// (memory.Store.AdvanceTranscript). It must skip with no error a trail it cannot read; of one that is not
// written yet it may keep the path, for those who read the record later.
// It runs in a recall's record stage and shares the operation's time limit; its error is dropped.
type UtteranceSource interface {
	Record(s *memory.Store, host, session, trail string) error
}

// Setup is what the assembly point gives a Service: nothing in this package reads the environment.
type Setup struct {
	DB string // 기억 DB 경로
	// Open, when set, opens DB in the place of memory.Open and memory.OpenRead: for a caller that runs many operations one
	// after another on a file it keeps open. The store it gives has the schema of this binary, and is closed as ever.
	Open       func() *memory.Store
	LoadConfig func() (config.Config, error) // op마다 부른다. 없으면 기본 설정
	Upkeep     Upkeep                        // 없어도 된다
	Utterances UtteranceSource               // 대화 기록 읽기. 없으면 trail을 읽지 않는다
	Launcher   string                        // 활동 기록의 launcher
	Parent     string                        // 요청에 parent가 없을 때의 활동 부모
	// Meaning scores the memories by meaning for the recall of a request and for memory_find (the search model
	// pack). nil, a nil answer, a panic, or an answer that takes more than half of the time left is keywords alone:
	// an operation never fails for it.
	Meaning memory.MeaningFunc
	// Changed is called in the record stage of a call whose write tool succeeded, once. Without time left it is not.
	Changed func()
	// LocalFiles says the calls come from this computer, so the paths they name are files this process may read and
	// write (memory.Store.LocalFiles) and a request's cwd is a folder it may resolve with git. A server leaves it off:
	// a request with a cwd then has to say where it is (Request.Where).
	LocalFiles bool
	// Cloud gives the replica of the memories the account keeps on its server; the recall operations read it beside DB,
	// and a call reads and writes it (mcpserver.Cloud). It is asked at each use. nil, false, or a replica this binary cannot read is this computer's memories alone.
	Cloud func() (Cloud, bool)
	Now   func() time.Time // 기억 저장소의 시계와 활동 시각의 기본값. 없으면 time.Now
}

// Cloud is the account's space on a server: its replica on this device and the way to write there.
type Cloud = mcpserver.Cloud

// Options are the choices of one run that the JSON contract does not carry.
type Options struct {
	Actor string // call로 쓰는 쪽. 없으면 AI
	// TrustLimit is the highest trust a call's saves may get: the channel the assembly point stands for,
	// which the contract request cannot raise (its trust only lowers). Empty is agent (memory.ResolveTrust).
	TrustLimit string
	// Connection is what the caller is connected over (memory.DeviceConnection, memory.WebConnection), which the caller
	// itself cannot say: the ledger lines keep it, and the folders of a device get keys of their own (place.DeviceKey).
	// Empty is this computer.
	Connection string
	// ConnectionNames gives the names of the connections the memories were written over, by id, asked only when one is shown.
	// nil, or a connection that is not among them: the id is shown.
	ConnectionNames func() map[string]string
	// Guarded says that the caller is an app, whose words may be those of someone else (memory.Store.Guarded). Off is every
	// other caller.
	Guarded bool
	// Room and RemovalRoom are those of the memory DB (memory.Store): what a server lets an account take. nil, the local
	// product, measures nothing.
	Room, RemovalRoom func(used int64) error
	At                int64 // 활동 시각(Unix ms). 0이면 Start 때
	// Late makes a call of a write tool a late write (memory.Late), made at At: the memories get that time, and the ledger
	// the service's own (Late.Recorded, when it is nil). The run works on a copy. What the write gives (Late.Outcome and the
	// others) is there once Result has given an answer of the tool or its error; after a timeout it never is, for the write
	// still goes on.
	Late *memory.Late
	// Unread says that nobody reads the answer: the close memories of a save and how full the core is, hints of that answer, are
	// not looked for.
	Unread bool
	// CleanupAgent says the hook that makes this call may tell a session to start the cleanup agent: the assembly point works
	// it out from the host and the plugin version the hook was called with, so a
	// host with no such agent, or a plugin that does not carry it, never takes the lock. Without it a recall never
	// gives the instruction, whatever the settings say. The JSON contract does not carry it.
	CleanupAgent bool
	// SessionNotes gives the note lines of a main session start (설계 보완 T-20). The context op calls it
	// only when it builds the session's bundle anew (a new session, or a resume whose bundle holds a
	// memory no longer current), and saves its lines at the end of the bundle, so a resumed session
	// whose memories did not change gets the same bytes. Not called for a subagent or with recall off.
	// nil: none.
	SessionNotes func() []string
	// SessionTold is given the text of a session start as it goes out, so that a line of SessionNotes counts as said only
	// when it is in it. nil: none.
	SessionTold func(text string)
}

// DeviceOptions are the options of a tool call from a device of an account, the same on the server that applies a write and
// on the device that shows it ahead of the server: device is the id of the connection, and person says a person gave the
// command and not an AI. The caller adds what is only its own (Guarded, Room, Late).
func DeviceOptions(device string, person bool) Options {
	o := Options{Actor: memory.ActorAI, TrustLimit: memory.TrustAgent, Connection: memory.DeviceConnection(device)}
	if person {
		o.Actor, o.TrustLimit = memory.ActorUser, memory.TrustOwner
	}
	return o
}

// EventFail is the diagnostic event of an operation that ended in an error or a timeout
// (data {op, code}). It is kept only in a DB this binary reads, and only when it can be written.
const EventFail = memory.EventHostFail

// Service runs contract operations over one memory DB.
type Service struct {
	setup Setup
	wg    sync.WaitGroup
}

// New makes a Service.
func New(s Setup) *Service { return &Service{setup: s} }

// Wait waits until every operation this Service started has ended, its record stage included.
func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) now() time.Time {
	if s.setup.Now != nil {
		return s.setup.Now()
	}
	return time.Now()
}

func (s *Service) config() (config.Config, error) {
	if s.setup.LoadConfig == nil {
		return config.Default(), nil
	}
	return s.setup.LoadConfig()
}

// Run is one operation under way. Its result comes as soon as the computing is done (Result);
// the records (marks, events, activity, upkeep) follow within the time left (Recorded).
type Run struct {
	deadline time.Time
	write    bool // 쓰기 도구의 call: 그 timeout은 반영됐을 수 있다
	state    atomic.Int32
	res      chan outcome
	once     sync.Once
	out      any
	err      *Error
	recorded chan struct{}
	give     func() // 답이 한도 안에 났을 때, 답을 건네기 바로 앞에 부른 쪽의 Late를 채운다. 없으면 nil
}

type outcome struct {
	out any
	err *Error
}

const (
	pending int32 = iota
	inTime
	late
)

// Result waits for the result until the time limit. A result computed after the limit is a timeout too.
func (r *Run) Result() (any, *Error) {
	r.once.Do(func() {
		timer := time.NewTimer(time.Until(r.deadline))
		defer timer.Stop()
		var o outcome
		select {
		case o = <-r.res:
		case <-timer.C:
			if r.state.CompareAndSwap(pending, late) {
				r.err = r.timeout()
				return
			}
			o = <-r.res // 계산이 한도 안에 끝났다고 이미 정했다: 곧 온다
		}
		r.out, r.err = o.out, o.err
	})
	return r.out, r.err
}

// Recorded is closed when the record stage has ended.
func (r *Run) Recorded() <-chan struct{} { return r.recorded }

// Deadline is when the operation's time limit runs out.
func (r *Run) Deadline() time.Time { return r.deadline }

// Finish waits for the result, then for the records until the time limit.
func (r *Run) Finish() {
	r.Result()
	timer := time.NewTimer(time.Until(r.deadline))
	defer timer.Stop()
	select {
	case <-r.recorded:
	case <-timer.C:
	}
}

// timeout is the run's timeout error. The computing of a write tool goes on past the limit and
// may still commit, so its timeout says the write may have been applied.
func (r *Run) timeout() *Error {
	e := fail(CodeTimeout)
	e.MayHaveApplied = r.write
	return e
}

// settle decides whether the computed result is in time and hands it to Result. It reports
// whether the result counts (false: a timeout).
func (r *Run) settle(out any, err *Error) bool {
	if time.Now().After(r.deadline) {
		r.state.CompareAndSwap(pending, late)
	} else {
		r.state.CompareAndSwap(pending, inTime)
	}
	if r.state.Load() == late {
		r.res <- outcome{err: r.timeout()}
		return false
	}
	if err != nil && err.Code == CodeTimeout { // 계산이 한도에 걸려 스스로 멈췄다
		err = r.timeout()
	} else if r.give != nil {
		r.give()
	}
	r.res <- outcome{out: out, err: err}
	return true
}

// done is a run that ended before it started (a usage or contract error).
func done(err *Error) *Run {
	r := &Run{deadline: time.Now(), res: make(chan outcome, 1), recorded: make(chan struct{})}
	r.state.Store(inTime)
	r.res <- outcome{err: err}
	close(r.recorded)
	return r
}

// Do runs an operation: its result, after the records have ended or the time limit has run out.
func (s *Service) Do(op string, req Request, o Options) (any, *Error) {
	r := s.Start(op, req, o)
	out, err := r.Result()
	r.Finish()
	return out, err
}

// Start starts an operation. The request is checked first (usage and contract errors come back at
// once); then the operation runs in its own goroutine within the time limit of its op (hostTimeouts).
//
// Settings that cannot be read stop the recall-shaped operations (an internal error: the defaults
// would turn on a recall the person turned off), while version and call go on with the defaults
// (a broken settings file does not block the memory tools, as the old tool command did not).
func (s *Service) Start(op string, req Request, o Options) *Run {
	if !slices.Contains(Ops, op) {
		return done(usageError(DetailUnknownOp, op))
	}
	if req.Contract == 0 {
		req.Contract = ContractV1
	}
	if !slices.Contains(Contracts, req.Contract) {
		return done(&Error{Code: CodeContract, Message: fmt.Sprintf("contract %d is not %d", req.Contract, Contract),
			Detail: &Detail{Reason: DetailContract, Args: []string{strconv.Itoa(req.Contract), strconv.Itoa(Contract)}}})
	}
	if op == OpTrail && req.Contract > ContractV1 { // 계약 2에는 trail op가 없다(기록 경로는 recall의 trail 칸이 남긴다)
		return done(usageError(DetailUnknownOp, op))
	}
	if err := check(op, &req); err != nil {
		return done(err)
	}
	if err := s.checkWhere(op, &req); err != nil {
		return done(err)
	}
	cfg, cerr := s.config()
	if cerr != nil {
		if op != OpVersion && op != OpCall {
			return done(&Error{Code: CodeInternal, Message: cerr.Error()})
		}
		cfg = config.Default()
	}
	if o.At == 0 {
		o.At = s.now().UnixMilli()
	}
	r := &Run{deadline: time.Now().Add(cfg.HostTimeout(op)), write: op == OpCall && slices.Contains(writeTools, req.Name),
		res: make(chan outcome, 1), recorded: make(chan struct{})}
	if given := o.Late; given != nil { // 시간 초과 뒤에도 계산은 계속된다: 부른 쪽이 가진 것은 건드리지 않는다
		own := &memory.Late{Op: given.Op, Memory: given.Memory, Unapplied: given.Unapplied, Recorded: given.Recorded, First: given.First, Named: slices.Clone(given.Named),
			Seen: maps.Clone(given.Seen), Mine: maps.Clone(given.Mine), Splits: slices.Clone(given.Splits),
			Undone: slices.Clone(given.Undone), Made: given.Made}
		if own.Recorded == nil {
			own.Recorded = s.now
		}
		o.Late = own
		r.give = func() {
			given.Seen, given.Mine, given.Undone, given.Touched = own.Seen, own.Mine, own.Undone, own.Touched
			given.Outcome, given.Notes, given.Err = own.Outcome, own.Notes, own.Err
		}
	}
	s.wg.Add(1)
	go s.run(r, op, req, o, cfg)
	return r
}

func (s *Service) run(r *Run, op string, req Request, o Options, cfg config.Config) {
	defer s.wg.Done()
	defer close(r.recorded)
	c := &call{svc: s, req: req, opts: o, cfg: cfg, deadline: r.deadline}
	defer c.close()
	var out any
	var err *Error
	func() {
		defer func() {
			if p := recover(); p != nil {
				out, err = nil, &Error{Code: CodeInternal, Message: fmt.Sprint(p)}
			}
		}()
		out, err = c.compute(op)
	}()
	if !r.settle(out, err) {
		c.fail(op, CodeTimeout)
		return
	}
	if err != nil {
		c.fail(op, err.Code)
		return
	}
	c.record()
}

// usageError is a usage error about reason and its arguments. Its message is the same in parts,
// for a reader of the Go error (the CLI words it from Detail).
func usageError(reason string, args ...string) *Error {
	msg := reason
	if len(args) > 0 {
		msg += ": " + strings.Join(args, ", ")
	}
	return &Error{Code: CodeUsage, Message: msg, Detail: &Detail{Reason: reason, Args: args}}
}

// check reads the fields an operation needs; a missing or unknown value is a usage error.
func check(op string, req *Request) *Error {
	if _, err := req.trustLevel(); err != nil {
		return err
	}
	switch op {
	case OpContext:
		if !slices.Contains([]string{"", SourceStartup, SourceResume, SourceFork, SourceCompact, SourceClear}, req.Source) {
			return usageError(DetailBadValue, "source", req.Source)
		}
		if !slices.Contains([]string{"", AudienceMain, AudienceSubagent}, req.Audience) {
			return usageError(DetailBadValue, "audience", req.Audience)
		}
	case OpRecall:
		if !slices.Contains([]string{"", OriginUser, OriginAgent, OriginSystem}, req.Origin) {
			return usageError(DetailBadValue, "origin", req.Origin)
		}
	case OpCall:
		if req.Name == "" {
			return usageError(DetailMissing, "name")
		}
	case OpDelivered:
		var ids []string
		for _, id := range req.MemoryIDs {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
		var missing []string
		if req.Session == "" {
			missing = append(missing, "session")
		}
		if len(ids) == 0 {
			missing = append(missing, "memoryIds")
		}
		if len(missing) > 0 {
			return usageError(DetailMissing, missing...)
		}
		req.MemoryIDs = ids
	}
	return nil
}
