package server

import (
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// ErrNoTool refuses a tool call this server does not run: a name it does not know, or another contract.
var ErrNoTool = i18n.Err("server.err.no_tool")

// spaces are the memory DBs, one a space: <data>/spaces/<space id>/memory.db. Nothing else opens them, and the space of a
// request is always the one of its Identity: a request cannot name another.
//
// 읽기 전용 연결이 기억을 바꾸지 못한다는 약속은 여기서 지킨다. 공간을 여는 길은 넷이고, 이 파일 밖에서는 이것만 쓴다(시험이 확인한다).
//
//	read      읽기 전용으로 연 저장소. 쓰려고 해도 SQLite가 거절한다
//	write     쓰는 연결만
//	call      도구 부르기. host.Service는 DB를 스스로 쓸 수 있게 열므로, 권한은 그것에 넘기기 직전에 여기서 확인한다
//	          write와 call의 쓰는 도구는 mayWrite를 거친다: 토큰을 확인한 뒤 본문이 오는 동안 권한이 바뀌었을 수 있다
//	maintain  서버 자신의 일. 누구의 요청도 아니므로 Identity를 받지 않는다: upkeep.go와 공간 준비만 쓴다
type spaces struct {
	dir string
	now func() time.Time // 없으면 time.Now

	stillWrites func(id Identity) error // Accounts.stillWrites. 없으면 아무도 쓰지 못한다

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

// write runs f on the store of id's space, or gives the error of mayWrite.
func (s *spaces) write(id Identity, f func(st *memory.Store) error) error {
	if err := s.mayWrite(id); err != nil {
		return err
	}
	return s.with(id.Space, f)
}

// call runs the tool req names on id's space: the tool's answer, or the contract's error. The error at the end is this
// server's: ErrNoTool, ErrReadOnly when the tool needs an access the connection does not have, ErrUnauthorized when the
// connection of a writing tool was ended meanwhile, or a space that does not open. Nothing was run then.
func (s *spaces) call(id Identity, req host.Request, o host.Options) (any, *host.Error, error) {
	needs, known := toolNeeds[req.Name]
	if !known || req.Contract != contractVersion { // 옛 계약은 같은 이름의 도구가 받는 인자가 다르다
		return nil, nil, ErrNoTool
	}
	if !id.Access.allows(needs) {
		return nil, nil, ErrReadOnly
	}
	st, err := s.openReady(id.Space) // host.Service는 읽는 도구로는 DB를 만들거나 올리지 않는다
	if err != nil {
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
	out, herr := svc.Do(host.OpCall, req, o)
	return out, herr, nil
}

// maintain runs f on the store of space for the server itself: no connection asked for it.
func (s *spaces) maintain(space string, f func(st *memory.Store) error) error {
	return s.with(space, f)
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
// version of the server brings it to the schema. It checks no access.
func (s *spaces) with(space string, f func(st *memory.Store) error) error {
	db, err := s.file(space)
	if err != nil {
		return err
	}
	st, info, err := memory.OpenRead(db)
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
