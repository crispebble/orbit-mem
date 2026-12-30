package hostpath

import (
	"cmp"
	"hash/fnv"
	"path/filepath"
	"slices"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// splitDB parts the memories of db over two DBs, as a device has them that keeps some in the cloud: db keeps about half
// and the replica, whose path it returns, has the rest. The values of one topic stay together.
func splitDB(db string) (string, error) {
	s, err := memory.Open(db)
	if err != nil {
		return "", err
	}
	defer s.Close()
	replica := filepath.Join(filepath.Dir(db), "cloud.db")
	if _, err := s.DB().Exec(`VACUUM INTO ?`, replica); err != nil {
		return "", err
	}
	c, err := memory.Open(replica)
	if err != nil {
		return "", err
	}
	defer c.Close()
	all, err := s.List(memory.StateCurrent, memory.StateSuperseded, memory.StateRemoved)
	if err != nil {
		return "", err
	}
	var here, there []string
	for _, m := range all {
		h := fnv.New32a()
		h.Write([]byte(cmp.Or(m.TopicSeat(), m.Title))) // id는 실행마다 다르다: 글로 가르면 늘 같은 쪽이다
		if h.Sum32()%2 == 0 {
			here = append(here, m.ID)
		} else {
			there = append(there, m.ID)
		}
	}
	if err := forget(s, there); err != nil {
		return "", err
	}
	return replica, forget(c, here)
}

func forget(s *memory.Store, ids []string) error {
	for some := range slices.Chunk(ids, 20) {
		if _, err := s.Forget(memory.ForgetInput{IDs: some}); err != nil {
			return err
		}
	}
	return nil
}
