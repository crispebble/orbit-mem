package backup

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ErrDamaged says that a compressed copy itself is broken: not gzip, cut short or with a wrong checksum. A copy
// that could not be opened or read, or whose content could not be written, is not ErrDamaged: it may be whole.
var ErrDamaged = errors.New("the compressed copy is damaged or cut short")

var errDiffers = errors.New("the compressed copy does not unpack to the same bytes")

// sqliteHeader starts every SQLite DB file.
const sqliteHeader = "SQLite format 3\x00"

// Pack writes the gzip form of src into the file dst, which it empties first, and syncs it to the disk. After an
// error dst holds a part of it: the caller removes it.
func Pack(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// 가장 빠른 단계다: 사람이 부른 backup은 끝날 때까지 기다리고, 이 단계로도 기억 DB는 4분의 1 아래로 준다.
	zw, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err == nil {
		_, err = io.Copy(zw, in)
	}
	if err == nil {
		err = zw.Close()
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// Unpack writes the content of the compressed copy at path to w. Only a nil error says that everything was written
// and matched the checksum: after an error w may hold a part. ErrDamaged marks a broken copy.
func Unpack(path string, w io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return err
	} else if !st.Mode().IsRegular() {
		return fmt.Errorf("%s: not a file", path)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return damaged(err)
	}
	if _, err := io.Copy(w, zr); err != nil {
		return damaged(err)
	}
	return nil
}

// damaged marks the errors of the gzip format with ErrDamaged and leaves the ones of reading and writing files as
// they are.
func damaged(err error) error {
	var corrupt flate.CorruptInputError
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &corrupt) {
		return fmt.Errorf("%w (%v)", ErrDamaged, err)
	}
	return err
}

// SamePacked says with a nil error that the compressed copy at packed, read to its end, holds exactly the bytes of
// the file at plain. It keeps only small pieces of both in memory.
func SamePacked(packed, plain string) error {
	f, err := os.Open(plain)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := Unpack(packed, &sameWriter{want: f}); err != nil {
		return err
	}
	if n, err := f.Read(make([]byte, 1)); n != 0 || err != io.EOF { // 원래 파일이 더 남았다
		return errDiffers
	}
	return nil
}

// sameWriter fails at the first byte written to it that is not the next byte of want.
type sameWriter struct {
	want io.Reader
	buf  []byte
}

func (s *sameWriter) Write(p []byte) (int, error) {
	if len(s.buf) < len(p) {
		s.buf = make([]byte, len(p))
	}
	b := s.buf[:len(p)]
	if _, err := io.ReadFull(s.want, b); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			err = errDiffers
		}
		return 0, err
	}
	if !bytes.Equal(b, p) {
		return 0, errDiffers
	}
	return len(p), nil
}

// Find is path, or the compressed form of the copy when only that one is there.
func Find(path string) string {
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return path
	}
	if st, err := os.Stat(path + PackedExt); err == nil && st.Mode().IsRegular() {
		return path + PackedExt
	}
	return path
}

// SettlePairs leaves one form of each day whose daily memory copy has both, which a run that died between naming the
// new form and removing the other leaves. The uncompressed one goes only after the compressed one was read to its
// end and is whole. A damaged compressed one goes instead. Both stay when the compressed one could not be read, or
// when the uncompressed one was written later: it holds memories the compressed one does not. It returns the
// removed names; call it under Lock.
func SettlePairs(dir string) ([]string, error) {
	removed := []string{}
	list, err := List(dir)
	if err != nil {
		return removed, err
	}
	plain := map[string]Copy{}
	for _, c := range list {
		if c.Kind == KindMemory && filepath.Ext(c.Name) != PackedExt {
			plain[c.Name+PackedExt] = c
		}
	}
	var firstErr error
	for _, gz := range list {
		p, both := plain[gz.Name]
		if !both {
			continue
		}
		drop, err := p, checkPacked(gz.Path)
		switch {
		case errors.Is(err, ErrDamaged):
			drop, err = gz, nil
		case err == nil && p.At.After(gz.At):
			continue
		}
		if err == nil {
			err = os.Remove(drop.Path)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed = append(removed, drop.Name)
	}
	return removed, firstErr
}

// checkPacked reads the compressed copy at path to its end. One that is not a SQLite DB is ErrDamaged too: gzip of
// nothing also has a good checksum.
func checkPacked(path string) error {
	var head headWriter
	if err := Unpack(path, &head); err != nil {
		return err
	}
	if string(head) != sqliteHeader {
		return fmt.Errorf("%w (not a SQLite DB)", ErrDamaged)
	}
	return nil
}

// headWriter keeps the first bytes written to it, as many as sqliteHeader has.
type headWriter []byte

func (h *headWriter) Write(p []byte) (int, error) {
	if left := len(sqliteHeader) - len(*h); left > 0 {
		*h = append(*h, p[:min(left, len(p))]...)
	}
	return len(p), nil
}

// RemoveOther removes the other form of the daily copy at path, once path holds a newer copy of that day. The
// folder is synced first, so that a power cut cannot keep the removal and lose the new name. Only a regular file
// with a daily memory name is removed; one that cannot be removed stays for SettlePairs.
func RemoveOther(path string) {
	other := path + PackedExt
	if filepath.Ext(path) == PackedExt {
		other = path[:len(path)-len(PackedExt)]
	}
	if !IsDaily(filepath.Base(other), PrefixMemory) {
		return
	}
	if st, err := os.Lstat(other); err != nil || !st.Mode().IsRegular() {
		return
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync() // 폴더를 내려 쓰지 못하는 플랫폼(Windows)도 있다
		d.Close()
	}
	_ = os.Remove(other)
}
