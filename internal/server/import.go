package server

import (
	"net/http"

	"github.com/crispebble/orbit-mem/internal/cloudapi"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/place"
)

// importIn puts the memories a device pushes into its account's space. The folders among them become that device's own.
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
			if res.Status == memory.ImportDone && m.Pinned {
				if _, _, err := st.SetPin(m.ID, true, who); err != nil {
					out.Unpinned = append(out.Unpinned, m.ID)
				}
			}
		}
		for _, l := range in.Links {
			if !st.Exists(l.From) || !st.Exists(l.To) {
				continue
			}
			if _, made, err := st.Link(memory.LinkInput{From: l.From, To: l.To, Kind: l.Kind, Note: l.Note, Origin: l.Origin, OriginRef: reason, Who: who}); err == nil && made {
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

// screenImport is the entry check of an imported memory: every way into the space has it.
func screenImport(m memory.Memory) error {
	texts := append([]string{m.Title, m.Body, m.Topic}, m.Tags...)
	return memory.ScreenEntry(append(texts, m.Aliases...), m.Sources)
}
