package server

import (
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/crispebble/orbit-mem/internal/host"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// spaces are the memory DBs, one a space: <data>/spaces/<space id>/memory.db. Nothing else opens them, and the space is
// always the one of an Identity: a request cannot name another.
type spaces struct {
	dir string
	now func() time.Time // 없으면 time.Now

	mu       sync.Mutex
	services map[string]*host.Service
}

var spaceForm = regexp.MustCompile(`^s-[0-9a-f]{12}$`)

// file is the DB of id's space.
func (s *spaces) file(id Identity) (string, error) {
	if !spaceForm.MatchString(id.Space) {
		return "", ErrUnauthorized
	}
	return filepath.Join(s.dir, "spaces", id.Space, "memory.db"), nil
}

// service runs the host contract on id's space. It touches no files but the DB (Setup.LocalFiles is off) and keeps no
// record of the activity: a device calls only tools.
func (s *spaces) service(id Identity) (*host.Service, error) {
	db, err := s.file(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	svc := s.services[id.Space]
	if svc == nil {
		svc = host.New(host.Setup{DB: db, Launcher: "server", Now: s.now})
		s.services[id.Space] = svc
	}
	return svc, nil
}

// with runs f on the store of id's space. The first use of a space makes its DB, and the first of a new version of the
// server brings it to the schema.
func (s *spaces) with(id Identity, f func(st *memory.Store) error) error {
	db, err := s.file(id)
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
