// Package manifest reads and checks pack.json, the file that describes a search model pack. It
// imports the standard library only, so that both the program and the encoder of a pack can use it.
//
// A pack is one folder that holds pack.json and the files it lists.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The version of pack.json and the kind of vectors that this code understands.
const (
	Protocol   = 1
	KindSparse = "sparse"
)

// The names of the files of a pack, as paths inside its folder with slashes.
const (
	FileName           = "pack.json"
	EncoderFile        = "orbit-mem-encoder"
	EncoderFileWindows = "orbit-mem-encoder.exe"
	BodyFile           = "body.onnx"
	HeadFile           = "head.onnx"
	VocabFile          = "vocab.bin"
	LibraryDarwin      = "lib/libonnxruntime.dylib"
	LibraryLinux       = "lib/libonnxruntime.so"
	LibraryWindows     = "lib/onnxruntime.dll"
	NoticeFile         = "NOTICE"
	LicensesDir        = "LICENSES"
)

// maxBytes is the largest pack.json that is read.
const maxBytes = 1 << 20

// Manifest is the content of pack.json.
type Manifest struct {
	Protocol  int      `json:"protocol"`
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	Kind      string   `json:"kind"`
	Model     Model    `json:"model"`
	License   string   `json:"license"`
	Languages []string `json:"languages"`
	// MaxTokens is the number of tokens a stored text is cut at.
	MaxTokens int `json:"maxTokens"`
	// Scale is the value that the highest strength of a stored vector stands for.
	Scale       float64   `json:"scale"`
	MinMemoryMB int       `json:"minMemoryMB"`
	Files       []File    `json:"files"`
	SelfCheck   SelfCheck `json:"selfCheck"`
}

// Model says which model the pack was made from.
type Model struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
}

// File is one file of the pack.
type File struct {
	Path string `json:"path"` // inside the pack folder, with slashes
	Size int64  `json:"size"` // in bytes
	// SHA256 is in lower case hexadecimal.
	SHA256 string `json:"sha256"`
}

// SelfCheck is a question, three texts and the score each text must get, to see that an installed
// pack computes what it computed when it was made.
type SelfCheck struct {
	Query  string    `json:"query"`
	Texts  []string  `json:"texts"`
	Scores []float64 `json:"scores"`
}

// selfCheckTexts is the number of texts of a SelfCheck.
const selfCheckTexts = 3

// safeSegment is a name that can be a folder of its own on every platform: the name and the version
// form the folder a pack is installed in.
var safeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// Read reads pack.json in dir and checks it: the protocol number, the required fields, and that
// every listed path stays inside the folder. The body model, the head model and the word table must
// be listed. Fields it does not know are ignored. It does not look at the listed files; see Sizes
// and Verify.
func Read(dir string) (Manifest, error) {
	m, err := read(filepath.Join(dir, FileName))
	if err != nil {
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	return m, nil
}

func read(name string) (Manifest, error) {
	var m Manifest
	f, err := os.Open(name)
	if err != nil {
		return m, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return m, err
	}
	if len(b) > maxBytes {
		return m, fmt.Errorf("%s is larger than %d bytes", FileName, maxBytes)
	}
	// 규약 번호를 먼저 본다: 다른 규약은 칸의 모양도 다를 수 있고, 그때 알릴 것은 번호다.
	var head struct {
		Protocol int `json:"protocol"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return m, err
	}
	if head.Protocol != Protocol {
		return m, fmt.Errorf("protocol %d is not supported, only %d", head.Protocol, Protocol)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	return m, m.check()
}

func (m Manifest) check() error {
	switch {
	case !safeSegment.MatchString(m.Name):
		return fmt.Errorf("wrong name %q", m.Name)
	case !safeSegment.MatchString(m.Version):
		return fmt.Errorf("wrong version %q", m.Version)
	case m.Kind != KindSparse:
		return fmt.Errorf("kind %q is not supported", m.Kind)
	case m.Model.Name == "" || m.Model.URL == "" || m.Model.Commit == "":
		return errors.New("model needs a name, a url and a commit")
	case m.License == "":
		return errors.New("no license")
	case len(m.Languages) == 0:
		return errors.New("no languages")
	case m.MaxTokens <= 0:
		return errors.New("maxTokens must be positive")
	case !(m.Scale > 0 && m.Scale <= math.MaxFloat64):
		return errors.New("scale must be positive")
	case m.MinMemoryMB <= 0:
		return errors.New("minMemoryMB must be positive")
	case m.SelfCheck.Query == "" || len(m.SelfCheck.Texts) != selfCheckTexts || len(m.SelfCheck.Scores) != selfCheckTexts:
		return fmt.Errorf("selfCheck needs a query, %d texts and %d scores", selfCheckTexts, selfCheckTexts)
	}
	for _, t := range m.SelfCheck.Texts {
		if t == "" {
			return errors.New("selfCheck has an empty text")
		}
	}
	listed := map[string]bool{}
	for _, f := range m.Files {
		switch {
		case !inside(f.Path):
			return fmt.Errorf("wrong path %q", f.Path)
		case listed[f.Path]:
			return fmt.Errorf("%q is listed twice", f.Path)
		case f.Size < 0:
			return fmt.Errorf("%q has a negative size", f.Path)
		case !isSHA256(f.SHA256):
			return fmt.Errorf("%q has no SHA-256 in lower case hexadecimal", f.Path)
		}
		listed[f.Path] = true
	}
	for _, name := range []string{BodyFile, HeadFile, VocabFile} {
		if !listed[name] {
			return fmt.Errorf("%s is not listed", name)
		}
	}
	return nil
}

// inside tells whether p names a file below the pack folder, on every platform in the same way.
func inside(p string) bool {
	return p != FileName && p != "." && path.Clean(p) == p && !strings.ContainsAny(p, `\:`) &&
		filepath.IsLocal(filepath.FromSlash(p))
}

func isSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && strings.ToLower(s) == s
}

// Sizes checks that every listed file is a regular file in dir with the listed size. A link that
// leads out of dir is an error.
func (m Manifest) Sizes(dir string) error {
	return m.each(dir, func(*os.Root, File) error { return nil })
}

// Verify checks what Sizes checks and the SHA-256 of every listed file.
func (m Manifest) Verify(dir string) error {
	return m.each(dir, func(root *os.Root, f File) error {
		file, err := root.Open(filepath.FromSlash(f.Path))
		if err != nil {
			return err
		}
		defer file.Close()
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return fmt.Errorf("%q has another content", f.Path)
		}
		return nil
	})
}

// each looks at the size of every listed file and then calls then for it.
func (m Manifest) each(dir string, then func(*os.Root, File) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	defer root.Close()
	for _, f := range m.Files {
		// 열기 전에 종류를 본다: 이름 있는 파이프는 여는 것부터 멈춘다.
		info, err := root.Stat(filepath.FromSlash(f.Path))
		switch {
		case err != nil:
		case !info.Mode().IsRegular():
			err = &fs.PathError{Op: "check", Path: f.Path, Err: errors.New("not a regular file")}
		case info.Size() != f.Size:
			err = fmt.Errorf("%q has %d bytes, not %d", f.Path, info.Size(), f.Size)
		default:
			err = then(root, f)
		}
		if err != nil {
			return fmt.Errorf("manifest: %w", err)
		}
	}
	return nil
}

// Fingerprint names everything that decides what the vectors of the pack are: its kind, name,
// version and maxTokens, the number textRule of the rule that makes the text of a memory, and the
// content of the two models and the word table. Vectors of different fingerprints are not to be
// compared. It is 16 hexadecimal digits.
func (m Manifest) Fingerprint(textRule int) string {
	hashes := map[string]string{}
	for _, f := range m.Files {
		hashes[f.Path] = f.SHA256
	}
	// 칸 사이를 줄바꿈으로 나눈다. 붙여 쓰면 서로 다른 값의 이음이 같은 글이 될 수 있다.
	sum := sha256.Sum256([]byte(strings.Join([]string{
		m.Kind, m.Name, m.Version, strconv.Itoa(m.MaxTokens), strconv.Itoa(textRule),
		hashes[BodyFile], hashes[HeadFile], hashes[VocabFile],
	}, "\n")))
	return hex.EncodeToString(sum[:8])
}
