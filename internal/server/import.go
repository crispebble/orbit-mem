package server

import (
	"net/http"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// importIn puts the memories a device pushes into its account's space. The folders among them become that device's own. When
// there is no room for all of them it answers cloudapi.CodeFull: what came before stays, and the same body can be sent again.
func (s *Server) importIn(w http.ResponseWriter, r *http.Request, id Identity) {
	var in cloudapi.ImportIn
	if !read(w, r, &in) {
		return
	}
	if len(in.Memories) > cloudapi.MaxImport || len(in.Links) > cloudapi.MaxImport {
		writeError(w, http.StatusBadRequest, cloudapi.CodeBadRequest, "")
		return
	}
	out := cloudapi.ImportOut{Status: map[string]string{}}
	reason := "import: " + memory.DeviceConnection(id.Device)
	who := memory.Who{Actor: memory.ActorUser, Connection: memory.DeviceConnection(id.Device)}
	err := s.spaces.write(id, func(st *memory.Store) error {
		for _, m := range in.Memories {
			if screenImport(m) != nil {
				out.Status[m.ID] = cloudapi.ImportRefused
				continue
			}
			m.Scope, m.Project = place.ToDevice(m.Scope, m.Project, id.Device)
			res, err := st.ImportWith(m, reason, false)
			if err != nil {
				return err
			}
			out.Status[m.ID] = res.Status
			if m.Pinned && (res.Status == memory.ImportDone || res.Status == memory.ImportExists && unpinned(st, m)) {
				if _, _, err := st.SetPin(m.ID, true, who); roomless(err) {
					return err
				} else if err != nil {
					out.Unpinned = append(out.Unpinned, m.ID)
				}
			}
		}
		for _, l := range in.Links {
			if !st.Exists(l.From) || !st.Exists(l.To) {
				continue
			}
			if _, made, err := st.Link(memory.LinkInput{From: l.From, To: l.To, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason, Who: who}); roomless(err) {
				return err // 200으로 답하면 컴퓨터가 연결까지 옮긴 것으로 알고 제 기억을 뺀다
			} else if err == nil && made {
				out.Linked++
			}
		}
		return nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// unpinned says whether m, which is there already, is as an earlier import that stopped before the core left it: sent again, it
// still gets its place. 핵심에 올리거나 내리면 버전이 오르므로, 사람이 그 뒤에 내린 것은 버전이 다르다.
func unpinned(st *memory.Store, m memory.Memory) bool {
	there, err := st.Get(m.ID)
	return err == nil && !there.Pinned && there.Version == max(m.Version, 1)
}

// screenImport is the entry check of an imported memory: every way into the space has it.
func screenImport(m memory.Memory) error {
	texts := append([]string{m.Title, m.Body, m.Topic}, m.Tags...)
	return memory.ScreenEntry(append(texts, m.Aliases...), m.Sources)
}
