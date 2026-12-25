package pack

import (
	"errors"
	"time"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/i18n"
	"github.com/crispebble/orbit-mem/internal/memory"
)

// Problem is something wrong with the pack of the settings. Its text does not hold the text of a memory.
type Problem struct {
	ID   string // unusable | files | encoder | self-check
	Fix  string // the command that mends it
	text func() string
}

func (p *Problem) Error() string { return p.text() }

const (
	fixInstall = "orbit-mem pack install"
	fixOn      = "orbit-mem pack on"
	fixUpdate  = "orbit-mem update"
)

// openWhole is openPack, and looks whether every file is there with its size. Its error is a *Problem.
func openWhole(home string, set config.SearchPack) (installed, error) {
	if _, ok := Usable(set.Name, set.Version); !ok {
		return installed{}, &Problem{ID: "unusable", Fix: fixInstall,
			text: func() string { return i18n.T("pack.problem.unusable", set.Name, set.Version) }}
	}
	p, err := openPack(home, set.Name, set.Version)
	if err == nil {
		err = p.manifest.Sizes(p.dir)
	}
	if err != nil {
		return p, filesProblem(err)
	}
	return p, nil
}

func filesProblem(err error) *Problem {
	return &Problem{ID: "files", Fix: fixInstall, text: func() string { return i18n.T("pack.problem.files", err) }}
}

// The states of Status.
const (
	StateNone    = "none"    // no pack is set up
	StateOn      = "on"      // finds use it
	StateOff     = "off"     // it is there and not used
	StateProblem = "problem" // it is on and something is wrong with it
)

// Status is how the pack of a home does.
type Status struct {
	State   string `json:"state"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Model   string `json:"model,omitempty"`
	// Vectors is how many of the Total memories have the vector of their text, Skipped how many are not tried any more.
	// Counted is false when the memory DB could not be read.
	Vectors int  `json:"vectors"`
	Total   int  `json:"total"`
	Skipped int  `json:"skipped"`
	Counted bool `json:"counted"`
	// LastError is why the encoder last failed, until it works again.
	LastError   string     `json:"lastError,omitempty"`
	LastErrorAt *time.Time `json:"lastErrorAt,omitempty"`
	Bytes       int64      `json:"bytes"` // on the disk, vectors included
	Problems    []*Problem `json:"-"`
}

// Inspect looks at the pack that set, the setting of home, names. It writes nothing and starts nothing.
func Inspect(home string, set *config.SearchPack) Status {
	s := Status{State: StateNone}
	_, s.Bytes = Installed(home, set)
	if set == nil {
		return s
	}
	s.Name, s.Version, s.State = set.Name, set.Version, StateOff
	p, err := openWhole(home, *set)
	var problem *Problem
	if errors.As(err, &problem) {
		s.Problems = append(s.Problems, problem)
	}
	s.Model = p.manifest.Model.Name
	vectors, err := openVectors(home)
	if err != nil { // 없거나 깨졌으면 벡터가 없는 것과 같다. 다음 채우기가 새로 만든다
		vectors = nil
	} else {
		defer vectors.close()
		if m, err := vectors.model(set.Name, set.Version); err == nil && m.fault != "" {
			at := time.UnixMilli(m.faultAt)
			s.LastError, s.LastErrorAt = m.fault, &at
			if problem == nil {
				// 크기가 같은 채 망가진 파일은 내용을 읽어야 보인다. 1초쯤 걸려, 모델이 실패했을 때만 읽는다.
				if err := p.manifest.Verify(p.dir); err != nil {
					problem = filesProblem(err)
					s.Problems = append(s.Problems, problem)
				}
			}
			score := scoreFault(m.fault)
			if score != nil {
				s.LastError = i18n.T("pack.problem.scores", score.Got, score.Want)
			}
			switch {
			case problem != nil: // 파일이 망가졌으면 그것이 까닭이고, 고치는 명령도 하나다
			case score != nil:
				s.Problems = append(s.Problems, &Problem{ID: "self-check", Fix: fixUpdate,
					text: func() string { return i18n.T("pack.problem.self_check", score.Got, score.Want) }})
			default:
				s.Problems = append(s.Problems, &Problem{ID: "encoder", Fix: fixOn,
					text: func() string { return i18n.T("pack.problem.encoder", m.fault) }})
			}
		}
	}
	s.count(home, p, vectors)
	if set.On {
		s.State = StateOn
		if len(s.Problems) > 0 {
			s.State = StateProblem
		}
	}
	return s
}

func (s *Status) count(home string, p installed, vectors *vectorFile) {
	store, err := readStore(home)
	if err != nil {
		return
	}
	if store == nil {
		s.Counted = true
		return
	}
	defer store.Close()
	if vectors == nil || p.manifest.Name == "" {
		list, err := store.List(memory.StateCurrent)
		s.Total, s.Counted = len(list), err == nil
		return
	}
	got, err := look(store, vectors, p.manifest.Fingerprint(memory.MeaningTextRule), nil)
	if err != nil {
		return
	}
	s.Total, s.Skipped, s.Vectors, s.Counted = got.current, got.skipped, got.current-got.skipped-len(got.todo), true
}

// Newer is the pack to install when it is another than set and this platform can download it.
func Newer(set config.SearchPack) (CatalogEntry, Download, bool) {
	e, ok := Current()
	d := e.Platforms[platform]
	return e, d, ok && d.published() && (e.Name != set.Name || e.Version != set.Version)
}

// published says whether the archive is made: without its hash nothing could tell whether a file is it.
func (d Download) published() bool { return d.URL != "" && d.SHA256 != "" && d.Size > 0 }

// Notice gives the ID of the problem with the pack set names that a session that starts should tell of, or "": one is told
// once, until it is over and another begins. A problem with the files is noticed here, for no fill may have come upon it yet. When there
// is no vector file to keep in that it was told, or a fill holds the lock, it gives none. Without a pack that is on it opens
// no file.
func Notice(home string, set *config.SearchPack) string {
	if set == nil || !set.On {
		return ""
	}
	_, problem := openWhole(home, *set)
	if f, err := openVectors(home); err != nil {
		return ""
	} else {
		m, err := f.model(set.Name, set.Version)
		f.close()
		if err != nil || (problem == nil && !m.untold()) || (problem != nil && m.fault != "" && !m.untold()) {
			return "" // 알릴 것이 없으면 잠금을 건드리지 않는다: 그때 온 채우기를 막는다
		}
	}
	unlock, ok, err := Lock(home, 0)
	if err != nil || !ok {
		return ""
	}
	defer unlock()
	f, err := openVectors(home)
	if err != nil {
		return ""
	}
	defer f.close()
	m, err := f.model(set.Name, set.Version)
	if err != nil {
		return ""
	}
	if problem != nil && m.fault == "" {
		if f.setFault(m.fingerprint, problem.Error(), time.Now()) != nil {
			return ""
		}
		if m, err = f.model(set.Name, set.Version); err != nil {
			return ""
		}
	}
	if !m.untold() || f.write(statement{`UPDATE models SET told_at=error_at WHERE fingerprint=?`, []any{m.fingerprint}}) != nil {
		return ""
	}
	var p *Problem
	switch {
	case errors.As(problem, &p):
		return p.ID
	case scoreFault(m.fault) != nil:
		return "self-check"
	}
	return "encoder"
}

// modelRow is what the vector file keeps about a pack.
type modelRow struct {
	fingerprint     string
	fault           string
	faultAt, toldAt int64
}

func (m modelRow) untold() bool { return m.fault != "" && m.toldAt < m.faultAt }

// model reads the row of a pack. A pack whose manifest cannot be read has no fingerprint to ask by, so it is found by
// name and version; when the rule for the text of a memory changed between two rows, the one used last counts.
func (f *vectorFile) model(name, version string) (modelRow, error) {
	var m modelRow
	err := f.db.QueryRow(`SELECT fingerprint, error, error_at, told_at FROM models WHERE name=? AND version=? ORDER BY rowid DESC LIMIT 1`,
		name, version).Scan(&m.fingerprint, &m.fault, &m.faultAt, &m.toldAt)
	return m, err
}
