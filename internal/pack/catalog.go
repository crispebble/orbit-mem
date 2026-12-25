// Package pack is the optional search model pack of orbit-mem: which packs this program knows, the
// file that holds the vectors of the memories, the work that fills it, and the meaning scores finds
// get from it. A pack turns text into vectors with a program of its own (the encoder); a find reads
// stored vectors only and starts nothing.
//
// The vectors are data that can be made again at any time. Whatever goes wrong with them, a find goes
// by the keywords alone, and the next fill makes what is missing.
package pack

import (
	_ "embed"
	"encoding/json"
	"path/filepath"

	"github.com/crispebble/orbit-mem/internal/memory"
)

// CatalogEntry is a pack this program knows. The numbers are measured for one pack and one way of
// scoring the keywords, so they belong to the program and not to the pack.
type CatalogEntry struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// ScoreRule is the memory.ScoreRule the numbers below were measured with.
	ScoreRule int `json:"scoreRule"`
	// Keyword, Sure and Candidate are those of memory.Meaning.
	Keyword   float64 `json:"keyword"`
	Sure      float64 `json:"sure"`
	Candidate float64 `json:"candidate"`
	// Recall is nil in an entry whose numbers of the recall were not measured: the recall of a request then goes by
	// the keywords alone, and memory_find still uses the pack.
	Recall *RecallNumbers `json:"recall,omitempty"`
	// Platforms are the downloads by GOOS-GOARCH. A platform that is not here has no pack.
	Platforms map[string]Download `json:"platforms"`
}

// RecallNumbers are what memory.MeaningRecall is made from.
//
// The base score of a request is (n × median + Prior × (Slope × √W + Offset)) ÷ (n + Prior): n vectors, the median of
// their scores, and W the sum of the weights of the words of the request.
type RecallNumbers struct {
	// Slope and Offset guess the score of an unrelated memory from the request alone. With few memories the median is
	// the score of a related one, so the guess counts as much as Prior vectors.
	Slope  float64 `json:"slope"`
	Offset float64 `json:"offset"`
	Prior  float64 `json:"prior"`
	// Kinds, Sure, Candidate and Floor are those of memory.MeaningRecall.
	Kinds     map[string]float64 `json:"kinds"`
	Sure      float64            `json:"sure"`
	Candidate float64            `json:"candidate"`
	Floor     float64            `json:"floor"`
}

// Download is the archive of a pack for one platform. It is the zero value until the archive is made.
type Download struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"` // in bytes
	SHA256 string `json:"sha256"`
	// Unpacked is the size of the files in it, in bytes; 0 when the catalog does not say.
	Unpacked int64 `json:"unpacked,omitempty"`
}

//go:embed catalog.json
var catalogJSON []byte

// catalog are the known packs, the newest last.
var catalog = func() []CatalogEntry {
	var c struct {
		Packs []CatalogEntry `json:"packs"`
	}
	if err := json.Unmarshal(catalogJSON, &c); err != nil {
		panic("pack: catalog.json: " + err.Error())
	}
	return c.Packs
}()

// Usable is the entry of a pack that finds and fills may use: it is in the catalog, and its numbers
// were measured with the keyword score of this program.
func Usable(name, version string) (CatalogEntry, bool) {
	for _, e := range catalog {
		if e.Name == name && e.Version == version && e.ScoreRule == memory.ScoreRule {
			return e, true
		}
	}
	return CatalogEntry{}, false
}

// Current is the newest pack that Usable gives, the one to install.
func Current() (CatalogEntry, bool) {
	for i := len(catalog) - 1; i >= 0; i-- {
		if catalog[i].ScoreRule == memory.ScoreRule {
			return catalog[i], true
		}
	}
	return CatalogEntry{}, false
}

// SwapCatalog puts other entries in place of the known packs until restore is called. It is for tests only, those of
// other packages too: no command and no setting leads to it, for the catalog is what says which archive may be installed.
func SwapCatalog(entries []CatalogEntry) (restore func()) {
	was := catalog
	catalog = entries
	return func() { catalog = was }
}

// Dir is the folder a pack is installed in. name and version must be checked first (Usable, or a read
// manifest): they become parts of the path.
func Dir(home, name, version string) string {
	return filepath.Join(home, "packs", name, version)
}
