package pack

import (
	"os"
	"path/filepath"

	"github.com/crispebble/orbit-mem/internal/config"
	"github.com/crispebble/orbit-mem/internal/memory"
	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
)

// Searcher gives the function that scores the memories in home by meaning. Every call asks load for the settings, so
// a server that is already running follows the pack being switched on and off, and reads the vectors that are there
// at that moment. It gives nil, for a find by keywords alone, when no pack is on, before any file is opened, and
// whenever something is wrong with the pack, the vector file or the settings. It makes no file and starts no process.
func Searcher(home string, load func() (config.Config, error)) memory.MeaningFunc {
	return func(phrases []string) *memory.Meaning {
		c, err := load()
		if err != nil || c.SearchPack == nil || !c.SearchPack.On || len(phrases) == 0 {
			return nil
		}
		m, err := meaning(home, *c.SearchPack, phrases)
		if err != nil || len(m.Scores) == 0 {
			return nil
		}
		return m
	}
}

func meaning(home string, set config.SearchPack, phrases []string) (*memory.Meaning, error) {
	p, err := openPack(home, set.Name, set.Version)
	if err != nil {
		return nil, err
	}
	vectors, err := openVectors(home)
	if err != nil {
		return nil, err
	}
	defer vectors.close()
	b, err := os.ReadFile(filepath.Join(p.dir, manifest.VocabFile))
	if err != nil {
		return nil, err
	}
	vocab, err := sparse.OpenVocab(b)
	if err != nil {
		return nil, err
	}
	query := vocab.Query(phrases)
	m := &memory.Meaning{Scores: map[string]memory.MeaningScore{}, Keyword: p.entry.Keyword, Sure: p.entry.Sure, Candidate: p.entry.Candidate}
	err = vectors.each(p.manifest.Fingerprint(memory.MeaningTextRule), func(id, key string, v []byte) {
		m.Scores[id] = memory.MeaningScore{Value: query.Score(v, p.manifest.Scale), TextKey: key}
	})
	return m, err
}
