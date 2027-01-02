package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/sqlitedb"
)

// ErrNoTool refuses a tool call this server does not run: a name it does not know, or another contract.
var ErrNoTool = i18n.Err("server.err.no_tool")

// Errors of a write that was refused or undone. The first three are of one there is no room for.
var (
	// ErrFull says that the account has used up its storage (Accounts.LimitOf).
	ErrFull = i18n.Err("server.err.full")
	// ErrDiskLow says that the disk of the server has too little room left.
	ErrDiskLow = i18n.Err("server.err.disk_low")
	// ErrNoMeasure says that the room on the disk could not be read, so nothing is written.
	ErrNoMeasure = i18n.Err("server.err.no_measure")
	// ErrOtherAccount refuses a form that was made while another account was logged in (accountMark).
	ErrOtherAccount = i18n.Err("server.err.other_account")
	// ErrLongName refuses a call whose host, session or agent is too long to keep in every event.
	ErrLongName = i18n.Err("server.err.long_name")
)

// spaces are the memory DBs, one a space: <data>/spaces/<space id>/memory.db. Nothing else opens them, and the space of a
// request is always the one of its Identity: a request cannot name another.
//
// 읽기 전용 연결이 기억을 바꾸지 못한다는 약속과, 웹에 로그인한 사람이 제 기억만 본다는 약속은 여기서 지킨다. 공간을 여는 길은 이것뿐이고,
// 이 파일 밖에서는 이것만 쓴다(시험이 확인한다).
//
//	read      읽기 전용으로 연 저장소. 쓰려고 해도 SQLite가 거절한다
//	write     쓰는 연결만
//	call      도구 부르기. host.Service는 DB를 스스로 쓸 수 있게 열므로, 권한은 그것에 넘기기 직전에 여기서 확인한다
//	          write와 call의 쓰는 도구는 mayWrite를 거친다: 토큰을 확인한 뒤 본문이 오는 동안 권한이 바뀌었을 수 있다
//	          둘 다 room을 건다: 계정의 용량이나 디스크가 모자라면 그 쓰기는 되돌려진다(memory.Store.Room)
//	maintain  서버 자신의 일. 누구의 요청도 아니므로 Identity를 받지 않는다: upkeep.go와 공간 준비만 쓴다
//	size      크기만 읽는다
//	readOwn, madeOwn, writeOwn, roomOwn, anyOwn
//	          웹에 로그인한 사람의 것. 로그인의 토큰만 받고 공간은 그 계정에서 정한다: 화면은 남의 공간을 말할 방법이 없다.
//	          웹 요청의 Identity에는 공간도 권한도 채우지 않는다. 채우면 웹 로그인이 read, write, call까지 연다
type spaces struct {
	dir string
	now func() time.Time // 없으면 time.Now

	stillWrites func(id Identity) error          // Accounts.stillWrites. 없으면 아무도 쓰지 못한다
	session     func(token string) (User, error) // Accounts.Session. 없으면 웹에서는 아무것도 열지 못한다
	limit       func(user string) (int64, error) // Accounts.LimitOf
	free        func(dir string) (int64, error)  // diskfree.Of

	mu       sync.Mutex
	services map[string]*host.Service
}

// toolNeeds are the tools a connection may call and the access each needs. A tool that is not here is refused.
// activity_find is not one: the activity stays on the devices.
var toolNeeds = map[string]Access{
	"memory_find":   AccessRead,
	"memory_get":    AccessRead,
	"memory_save":   AccessWrite,
	"memory_update": AccessWrite,
	"memory_revert": AccessWrite,
}

// What a write must leave, and the longest texts that come with a call.
const (
	leastFree         = 1 << 30   // 저장과 하루 사본이 디스크에 남겨 두는 빈자리(바이트)
	leastFreeToRemove = 100 << 20 // 치우기만 할 때의 것
	longestReason     = 500       // 용량을 보지 않는 치우기에 실을 수 있는 까닭(글자)
	longestName       = 256       // 사건마다 남는 host, session, agent(바이트)
)

var spaceForm = regexp.MustCompile(`^s-[0-9a-f]{12}$`)

// file is the DB of space.
func (s *spaces) file(space string) (string, error) {
	if !spaceForm.MatchString(space) {
		return "", ErrUnauthorized
	}
	return filepath.Join(s.dir, "spaces", space, "memory.db"), nil
}

// read runs f on the store of id's space, open read only: a write in f fails.
func (s *spaces) read(id Identity, f func(st *memory.Store) error) error {
	if !id.Access.allows(AccessRead) {
		return ErrUnauthorized
	}
	st, err := s.openReady(id.Space)
	if err != nil {
		return err
	}
	defer st.Close()
	return f(st)
}

// mayWrite says with nil that the connection id may write, both when its token was checked and now.
func (s *spaces) mayWrite(id Identity) error {
	if !id.Access.allows(AccessWrite) || s.stillWrites == nil {
		return ErrReadOnly
	}
	return s.stillWrites(id)
}

// write runs f on the store of id's space, or gives the error of mayWrite. What f writes there is no room for is undone, and
// its error is one roomless knows.
func (s *spaces) write(id Identity, f func(st *memory.Store) error) error {
	if err := s.mayWrite(id); err != nil {
		return err
	}
	room, err := s.room(id)
	if err != nil {
		return err
	}
	return s.low(s.with(id.Space, func(st *memory.Store) error {
		st.Room = room
		return f(st)
	}))
}

// low is the error of a write, ErrDiskLow when it came of a full disk.
func (s *spaces) low(err error) error {
	if sqlitedb.NoRoom(err, s.dir) {
		return ErrDiskLow
	}
	return err
}

// room is the memory.Store.Room of the account of id: ErrFull past its limit, or the error of spare. ErrUnauthorized when the
// account was deleted meanwhile.
func (s *spaces) room(id Identity) (func(used int64) error, error) {
	limit, err := s.limit(id.User)
	if errors.Is(err, ErrNoUser) {
		err = ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	return func(used int64) error {
		if limit > 0 && used > limit {
			return ErrFull
		}
		return s.spare(leastFree)
	}, nil
}

// removalRoom is the memory.Store.RemovalRoom of every account: the limit of the account does not count.
func (s *spaces) removalRoom(int64) error { return s.spare(leastFreeToRemove) }

// spare says with nil that the disk of the data folder has least bytes left: else ErrDiskLow, or ErrNoMeasure when it cannot
// be read. 재는 법이 없는 운영체제(릴리스가 없다)에서는 막지 않는다.
func (s *spaces) spare(least int64) error {
	free, err := s.free(s.dir)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return nil
	case err != nil:
		return ErrNoMeasure
	case free < least:
		return ErrDiskLow
	}
	return nil
}

// roomless says whether err is of a write there was no room for.
func roomless(err error) bool {
	return errors.Is(err, ErrFull) || errors.Is(err, ErrDiskLow) || errors.Is(err, ErrNoMeasure)
}

// onlyRemoves says whether the call req does nothing but remove a memory, with at most a short reason. 받을 칸을 적어 두고 그 밖의
// 칸이 하나라도 있으면 아니라고 한다: 치우기에 실은 다른 고침이 용량을 지나지 않게 한다. 구조체로 읽지 않는다: 그러면 reason과
// Reason을 함께 보냈을 때 어느 것을 쓰는지가 도구와 다를 수 있어 긴 까닭이 지나간다(mcpserver는 맵으로 풀어 다시 쓴다).
func onlyRemoves(req host.Request) bool {
	var args map[string]json.RawMessage
	if req.Name != "memory_update" || json.Unmarshal(req.Args, &args) != nil {
		return false
	}
	for name := range args {
		if !slices.Contains([]string{"id", "action", "expectedVersion", "reason"}, name) {
			return false
		}
	}
	var action, reason string
	if json.Unmarshal(args["action"], &action) != nil || action != "remove" {
		return false
	}
	if raw, ok := args["reason"]; ok && json.Unmarshal(raw, &reason) != nil {
		return false
	}
	return utf8.RuneCountInString(reason) <= longestReason
}

// call runs the tool req names on id's space: the tool's answer, or the contract's error. The error at the end is this
// server's: ErrNoTool (also for a late write, Options.Late, of a tool that only reads), ErrLongName, ErrReadOnly when the tool
// needs an access the connection does not have, ErrUnauthorized when the connection of a writing tool was ended meanwhile, or
// a space that does not open. Nothing was run then. A write that failed for a full disk gets ErrDiskLow or its words.
func (s *spaces) call(id Identity, req host.Request, o host.Options) (any, *host.Error, error) {
	needs, known := toolNeeds[req.Name]
	// 옛 계약은 같은 이름의 도구가 받는 인자가 다르다. 읽는 도구는 op를 남기지 않아 쓰기로 받으면 끝났다고 답할 수 없다
	if !known || req.Contract != contractVersion || o.Late != nil && needs != AccessWrite {
		return nil, nil, ErrNoTool
	}
	if !id.Access.allows(needs) {
		return nil, nil, ErrReadOnly
	}
	// 읽기만 하는 연결도 부를 때마다 사건을 남긴다: 이 셋은 그 줄에 그대로 들어간다
	if len(req.Host) > longestName || len(req.Session) > longestName || len(req.Agent) > longestName {
		return nil, nil, ErrLongName
	}
	st, err := s.openReady(id.Space) // host.Service는 읽는 도구로는 DB를 만들거나 올리지 않는다
	if err != nil {
		if needs == AccessWrite {
			err = s.low(err)
		}
		return nil, nil, err
	}
	st.Close()
	svc, err := s.service(id.Space)
	if err != nil {
		return nil, nil, err
	}
	if needs == AccessWrite {
		if err := s.mayWrite(id); err != nil {
			return nil, nil, err
		}
	}
	if o.Room, err = s.room(id); err != nil { // 읽는 도구에도 건다: 사건을 남긴다
		return nil, nil, err
	}
	if onlyRemoves(req) {
		o.RemovalRoom = s.removalRoom
	}
	out, herr := svc.Do(host.OpCall, req, o)
	if herr != nil && herr.NoRoom { // 그 글은 이 컴퓨터의 디스크를 말한다. 부른 쪽의 디스크가 아니다
		if needs != AccessWrite { // 「찾기와 읽기는 됩니다」라고 할 수 없다
			return out, &host.Error{Code: host.CodeInternal, Name: req.Name}, nil
		}
		herr = &host.Error{Code: host.CodeTool, Message: ErrDiskLow.Error(), Name: req.Name, NoRoom: true}
	}
	return out, herr, nil
}

// own is the account that is logged in with the web session token, or ErrNoSession.
func (s *spaces) own(token string) (User, error) {
	if s.session == nil {
		return User{}, ErrNoSession
	}
	return s.session(token)
}

// readOwn runs f on the memories of who is logged in with token, open read only. ErrNoSession when nobody is.
func (s *spaces) readOwn(token string, f func(st *memory.Store) error) error {
	u, err := s.own(token)
	if err != nil {
		return err
	}
	st, err := s.openReady(u.Space)
	if err != nil {
		return err
	}
	defer st.Close()
	return f(st)
}

// madeOwn is readOwn for what only counts: a space that has no DB yet is not made, and f is not run.
func (s *spaces) madeOwn(token string, f func(st *memory.Store) error) error {
	u, err := s.own(token)
	if err != nil {
		return err
	}
	file, err := s.file(u.Space)
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return s.readOwn(token, f) // 옛 스키마의 DB는 readOwn처럼 올려서 센다
}

// writeOwn runs f on the memories of who is logged in with token. f writes with who, which the store holds to what the web may
// do. mark is the accountMark of the page the write came from: ErrOtherAccount when another account is logged in by now.
// ErrNoSession when the login has ended, also while f ran or waited: what it wrote is undone. So is what there is no room for.
//
// 로그인은 두 번 본다. 앞의 것은 어느 공간인지를 정하고, 뒤의 것은 f가 쓴 트랜잭션 안에서, 곧 공간의 쓰기 잠금을 쥔 채 커밋 바로 앞에서
// 본다(Store.Room은 줄을 하나라도 쓴 트랜잭션이 거기서 묻는 것이다). 앞의 것만으로는 잠금을 기다리는 동안의 로그아웃을 모른다.
// 계정 DB의 잠금을 쥐고 공간의 잠금을 기다리는 곳이 없어야 서로 기다리지 않는다.
func (s *spaces) writeOwn(token, mark string, f func(st *memory.Store, who memory.Who) error) error {
	u, err := s.own(token)
	if err != nil {
		return err
	}
	if mark != accountMark(u.ID) {
		return ErrOtherAccount
	}
	room, err := s.room(Identity{User: u.ID})
	if err != nil {
		return err
	}
	return s.low(s.with(u.Space, func(st *memory.Store) error {
		st.Room = func(used int64) error {
			if _, err := s.own(token); err != nil {
				return err
			}
			return room(used)
		}
		return f(st, memory.Who{Actor: memory.ActorUser, Channel: memory.ChannelWeb, Connection: memory.WebConnection(u.ID)})
	}))
}

// roomOwn says with nil that writeOwn has room now for who is logged in with token: else the error it would give (roomless).
// A page asks it before it offers a write.
func (s *spaces) roomOwn(token string) error {
	u, err := s.own(token)
	if err != nil {
		return err
	}
	room, err := s.room(Identity{User: u.ID})
	if err != nil {
		return err
	}
	used, err := s.size(u.Space)
	if err != nil {
		return err
	}
	return room(used)
}

// anyOwn says whether who is logged in with token has a memory, of any state. A space that has no DB yet is not made.
func (s *spaces) anyOwn(token string) (some bool, err error) {
	u, err := s.own(token)
	if err != nil {
		return false, err
	}
	err = s.look(u.Space, func(st *memory.Store) error {
		n, err := st.Count()
		some = n > 0
		return err
	})
	return some, err
}

// accountMark tells the pages of one account from those of another without giving its id. 한 컴퓨터가 두 계정에 기억을 옮기면 두 계정에
// 같은 id와 버전의 기억이 있다. 그래서 다른 계정으로 다시 로그인한 브라우저의 옛 화면이 지금 계정의 기억을 바꿀 수 있고, 쓰는 폼은
// 이 표시를 함께 보낸다.
func accountMark(user string) string {
	sum := sha256.Sum256([]byte(user))
	return hex.EncodeToString(sum[:6])
}

// maintain runs f on the store of space for the server itself: no connection asked for it.
func (s *spaces) maintain(space string, f func(st *memory.Store) error) error {
	return s.with(space, f)
}

// size is how many bytes the memories of space use, for the pages of the admin: 0 for a space that has no DB yet, which is
// not made. It checks no access and reads nothing but the size.
func (s *spaces) size(space string) (used int64, err error) {
	err = s.look(space, func(st *memory.Store) (err error) { used, err = st.Used(); return err })
	return used, err
}

// look runs f on the store of space as it is, open read only and only while f runs: a space that has no DB yet is not made and
// f is not run, and an older schema is not brought up. It checks no access.
func (s *spaces) look(space string, f func(st *memory.Store) error) error {
	file, err := s.file(space)
	if err != nil {
		return err
	}
	st, _, err := memory.OpenReadOnly(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer st.Close()
	return f(st)
}

// openReady opens the DB of space read only, once it is there and of this server's schema. A new account that is only
// read gets its empty DB here.
func (s *spaces) openReady(space string) (*memory.Store, error) {
	file, err := s.file(space)
	if err != nil {
		return nil, err
	}
	st, info, err := memory.OpenReadOnly(file)
	if err == nil && info.State != memory.SchemaOK {
		st.Close()
	}
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.State != memory.SchemaOK {
		if err := s.maintain(space, func(*memory.Store) error { return nil }); err != nil {
			return nil, err
		}
		st, _, err = memory.OpenReadOnly(file)
	}
	if err != nil {
		return nil, err
	}
	if s.now != nil {
		st.Now = s.now
	}
	return st, nil
}

// service runs the host contract on space. It touches no files but the DB (Setup.LocalFiles is off) and keeps no record of
// the activity: a connection calls only tools.
func (s *spaces) service(space string) (*host.Service, error) {
	db, err := s.file(space)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	svc := s.services[space]
	if svc == nil {
		svc = host.New(host.Setup{DB: db, Launcher: "server", Now: s.now})
		s.services[space] = svc
	}
	return svc, nil
}

// with runs f on the store of space, open for writing. The first use of a space makes its DB, and the first of a new
// version of the server brings it to the schema. It waits for the write lock of others (memory.OpenWrite), for less time than a
// device waits for the answer to what comes this way: a delete, a report or a push. It checks no access.
func (s *spaces) with(space string, f func(st *memory.Store) error) error {
	db, err := s.file(space)
	if err != nil {
		return err
	}
	st, info, err := memory.OpenWrite(db)
	if err == nil && info.State != memory.SchemaOK {
		st.Close()
	}
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.State != memory.SchemaOK {
		st, err = memory.Open(db)
	}
	if err != nil {
		return err
	}
	defer st.Close()
	if s.now != nil {
		st.Now = s.now
	}
	return f(st)
}

// wait ends when no operation runs any more.
func (s *spaces) wait() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, svc := range s.services {
		svc.Wait()
	}
}
