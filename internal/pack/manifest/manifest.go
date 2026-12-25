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
// pack computes what it computed when it was made. A score is what sparse.Query.Score returns for the
// question as its only phrase and the vector of the text, with the scale of the pack.
type SelfCheck struct {
	Query  string    `json:"query"`
	Texts  []string  `json:"texts"`
	Scores []float64 `json:"scores"`
}

// selfCheckTexts is the number of texts of a SelfCheck.
const selfCheckTexts = 3

// safeSegment is what the name and the version may be made of: they form the folder a pack is
// installed in. See also portable.
var safeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// deviceName matches the names that Windows takes as a device, with or without an extension.
var deviceName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|conin\$|conout\$|com[0-9¹²³]|lpt[0-9¹²³]) *(\..*)?$`)

// portable tells whether one segment of a path is read as the same file name on every platform:
// Windows takes a device name as the device and drops dots and spaces at the end of a name.
func portable(segment string) bool {
	return !deviceName.MatchString(segment) && !strings.HasSuffix(segment, ".") && !strings.HasSuffix(segment, " ")
}

// Read reads pack.json in dir and checks it: the protocol number, the required fields, and that
// every listed path stays inside the folder. A name, a version or a path with a device name of
// Windows, or with a segment that ends in a dot or a space, is an error on every platform. The body
// model, the head model and the word table must be listed. Fields it does not know are ignored.
// pack.json must be a regular file. A link there, or at a listed file, must be relative and stay
// inside dir: an absolute one is refused even when it points into dir. Read does not look at the
// listed files; see Sizes and Verify.
func Read(dir string) (Manifest, error) {
	m, err := read(dir)
	if err != nil {
		return Manifest{}, fmt.Errorf("manifest: %s: %w", dir, err)
	}
	return m, nil
}

// openDir opens the pack folder.
func openDir(dir string) (*os.Root, error) {
	// os.OpenRoot은 열고 나서 폴더인지 본다. 그 자리가 이름 있는 파이프면 여는 데서 멈춘다.
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("not a folder")
	}
	return os.OpenRoot(dir)
}

// openRegular opens a regular file below root and returns what it found there before opening it.
func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	name = filepath.FromSlash(name)
	// 열기 전에 종류를 본다: 이름 있는 파이프는 여는 것부터 멈춘다.
	info, err := root.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("not a regular file")}
	}
	f, err := root.Open(name)
	return f, info, err
}

func read(dir string) (Manifest, error) {
	var m Manifest
	root, err := openDir(dir)
	if err != nil {
		return m, err
	}
	defer root.Close()
	f, _, err := openRegular(root, FileName)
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
	case !safeSegment.MatchString(m.Name) || !portable(m.Name):
		return fmt.Errorf("wrong name %q", m.Name)
	case !safeSegment.MatchString(m.Version) || !portable(m.Version):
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

// inside tells whether p names a file below the pack folder. Backslashes and colons, which only
// Windows reads as parts of a path, and segments that are not portable are refused everywhere.
func inside(p string) bool {
	if p == FileName || p == "." || path.Clean(p) != p || strings.ContainsAny(p, `\:`) ||
		!filepath.IsLocal(filepath.FromSlash(p)) {
		return false
	}
	for segment := range strings.SplitSeq(p, "/") {
		if !portable(segment) {
			return false
		}
	}
	return true
}

func isSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && strings.ToLower(s) == s
}

// Sizes checks that every listed file is a regular file in dir with the listed size. A link that
// leads out of dir is an error.
func (m Manifest) Sizes(dir string) error {
	return m.each(dir, func(File, io.Reader) error { return nil })
}

// Verify checks what Sizes checks and the SHA-256 of every listed file.
func (m Manifest) Verify(dir string) error {
	return m.each(dir, func(f File, content io.Reader) error {
		h := sha256.New()
		if _, err := io.Copy(h, content); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return fmt.Errorf("%q has another content", f.Path)
		}
		return nil
	})
}

// each opens every listed file, looks at its size and then calls then with its content.
func (m Manifest) each(dir string, then func(File, io.Reader) error) error {
	root, err := openDir(dir)
	if err != nil {
		return fmt.Errorf("manifest: %s: %w", dir, err)
	}
	defer root.Close()
	check := func(f File) error {
		file, info, err := openRegular(root, f.Path)
		if err != nil {
			return err
		}
		defer file.Close()
		if info.Size() != f.Size {
			return fmt.Errorf("%q has %d bytes, not %d", f.Path, info.Size(), f.Size)
		}
		return then(f, file)
	}
	for _, f := range m.Files {
		if err := check(f); err != nil {
			return fmt.Errorf("manifest: %s: %w", dir, err)
		}
	}
	return nil
}

// Fingerprint tells apart the vectors of packs. It is made of the kind, name, version, maxTokens and
// scale, the number textRule of the rule that makes the text of a memory, and the SHA-256 of the two
// models and the word table. The encoder and the runtime library differ between platforms and are
// not part of it. Vectors of different fingerprints are not to be compared. It is 16 hexadecimal
// digits.
func (m Manifest) Fingerprint(textRule int) string {
	hashes := map[string]string{}
	for _, f := range m.Files {
		hashes[f.Path] = f.SHA256
	}
	// 칸 사이를 줄바꿈으로 나눈다. 붙여 쓰면 서로 다른 값의 이음이 같은 글이 될 수 있다.
	sum := sha256.Sum256([]byte(strings.Join([]string{
		m.Kind, m.Name, m.Version, strconv.Itoa(m.MaxTokens), strconv.FormatFloat(m.Scale, 'g', -1, 64),
		strconv.Itoa(textRule), hashes[BodyFile], hashes[HeadFile], hashes[VocabFile],
	}, "\n")))
	return hex.EncodeToString(sum[:8])
}
