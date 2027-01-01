package server

import (
	"cmp"
	"net/http"
	"strings"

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
	devices, err := s.accounts.Devices(id.User)
	if err != nil {
		s.fail(w, err)
		return
	}
	live := map[string]bool{}
	for _, d := range devices {
		live[d.ID] = d.RevokedAt == 0
	}
	out := cloudapi.ImportOut{Status: map[string]string{}}
	reason := "import: " + memory.DeviceConnection(id.Device)
	who := memory.Who{Actor: memory.ActorUser, Connection: memory.DeviceConnection(id.Device)}
	err = s.spaces.write(id, func(st *memory.Store) error {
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
			if res.Status == memory.ImportExists {
				if err := takeFolder(st, m, live, reason, who); err != nil {
					return err
				}
			}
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

// takeFolder gives m, which is there already as of a folder of a connection that has ended, to the same folder of the device that
// sends it now (m has its names): the folder of an ended connection is nowhere, and no device would see the memory again.
//
// 연결을 끊고 다시 잇은 컴퓨터는 다른 기기가 된다. live에 없는 기기는 옛 사본으로 되살린 서버가 모르는 것이라 끊긴 것으로 본다. 아직 이어진
// 기기의 것은 두 컴퓨터의 폴더 이름이 같을 뿐일 수 있어 그대로 둔다.
func takeFolder(st *memory.Store, m memory.Memory, live map[string]bool, reason string, who memory.Who) error {
	there, err := st.Get(m.ID)
	if err != nil {
		return err
	}
	old := place.DeviceOf(there.Scope, there.Project)
	if old == "" || live[old] {
		return nil
	}
	now := place.DeviceOf(m.Scope, m.Project)
	scope, project, mine := place.FromDevice(there.Scope, there.Project, old)
	if scope, project = place.ToDevice(scope, project, now); !mine || scope != m.Scope || project != m.Project {
		return nil
	}
	_, err = st.Update(memory.UpdateInput{ID: m.ID, Scope: &scope, Project: &project, Reason: reason, Who: who})
	return err
}

// unpinned says whether m, which is there already, is as an earlier import that stopped before the core left it: sent again, it
// still gets its place. 버전만 보지 않는다: 같은 기억을 양쪽에서 한 번씩 바꾸면 버전은 같고 내용은 다르다. 제목과 본문이 같아도 서버에서
// 태그나 주제를 고쳤거나 사람이 핵심에서 내렸을 수 있어, 들여온 뒤로 아무도 바꾸지 않았는지를 마지막 이력으로 본다.
func unpinned(st *memory.Store, m memory.Memory) bool {
	there, err := st.Get(m.ID)
	if err != nil || there.Pinned || there.Version != max(m.Version, 1) ||
		there.Title != strings.TrimSpace(m.Title) || there.Body != m.Body || there.State != m.State {
		return false
	}
	past, err := st.History(m.ID)
	return err == nil && len(past) > 0 && past[len(past)-1].Action == memory.VersionImport
}

// screenImport is the entry check of an imported memory: every way into the space has it.
func screenImport(m memory.Memory) error {
	texts := append([]string{m.Title, m.Body, m.Topic}, m.Tags...)
	return cmp.Or(memory.ScreenEntry(append(texts, m.Aliases...), m.Sources), memory.ScreenScope(m.Scope, m.Project))
}
