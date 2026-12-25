package pack

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/crispebble/orbit-mem/internal/i18n"
)

// 묶음은 해시가 목록과 같아야 열어 본다. 내려받은 것과 사람이 준 파일(--from)이 모두 fetch 하나를 지나고, 푸는 것은 늘 fetch가
// 제 폴더에 쓴 사본이다: 견준 뒤에 바뀐 파일을 풀 일이 없다.

// stallLimit is how long a download may go without a byte. It is a variable so that tests need not wait this long.
var stallLimit = 30 * time.Second

// What an archive may hold at most. A pack is a dozen files and 240 MB.
const (
	maxUnpacked = 4 << 30
	maxEntries  = 1000
)

// errStalled is the error of a download that stopped coming.
var errStalled = i18n.Err("pack.err.stalled")

// download writes the archive of d to dst and checks it. The proxy is the one of the environment (HTTPS_PROXY).
func download(ctx context.Context, d Download, dst string, progress func(done, total int64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(stallLimit, func() { cancel(errStalled) })
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "orbit-mem-pack")
	// 전체 시간에는 한도가 없다: 느린 회선에서는 오래 걸리는 것이 정상이고, 멈춘 것은 stall이 끊는다.
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return stopCause(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return i18n.Errorf("pack.err.http", resp.Status)
	}
	body := readFunc(func(p []byte) (int, error) {
		n, err := resp.Body.Read(p)
		if n > 0 {
			stall.Reset(stallLimit)
		}
		return n, err
	})
	return stopCause(ctx, fetch(ctx, body, d, dst, progress))
}

// stopCause is why ctx ended when it did, else err.
func stopCause(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

type readFunc func(p []byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// fetch copies an archive to dst, a new file, and checks that it is the one of d. After an error dst is not to be used.
func fetch(ctx context.Context, from io.Reader, d Download, dst string, progress func(done, total int64)) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	h, done := sha256.New(), int64(0)
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := from.Read(buf)
		if done += int64(n); done > d.Size {
			return i18n.Errorf("pack.err.other_archive") // 끝없이 오는 것을 받지 않는다
		}
		h.Write(buf[:n])
		if _, err := f.Write(buf[:n]); err != nil {
			return err
		}
		if progress != nil && n > 0 {
			progress(done, d.Size)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != d.SHA256 {
		return i18n.Errorf("pack.err.other_archive")
	}
	return f.Close()
}

// unpack puts the files of the archive into dir, which it makes. Every name is looked at before the first file is
// written: an archive with a link, or a name that leads out of dir, is refused whole.
func unpack(ctx context.Context, archive, dir string) error {
	var total int64
	entries := 0
	if err := eachEntry(ctx, archive, func(h *tar.Header, _ io.Reader) error {
		if h.Typeflag != tar.TypeReg || !insideName(h.Name) {
			return i18n.Errorf("pack.err.unsafe_entry", h.Name)
		}
		entries++
		if total += h.Size; total > maxUnpacked || entries > maxEntries {
			return i18n.Errorf("pack.err.too_big")
		}
		return nil
	}); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	return eachEntry(ctx, archive, func(h *tar.Header, content io.Reader) error {
		dst := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if h.Mode&0o100 != 0 {
			mode = 0o700
		}
		// O_EXCL: 대소문자만 다른 이름이 같은 파일이 되는 디스크에서 뒤의 것이 앞의 것을 덮지 않게 한다.
		f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, content)
		if err == nil {
			err = f.Sync()
		}
		return errors.Join(err, f.Close())
	})
}

func eachEntry(ctx context.Context, archive string, visit func(*tar.Header, io.Reader) error) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	// 받은 파일이 작아도 끝없이 풀릴 수 있다.
	r := tar.NewReader(io.LimitReader(readFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return gz.Read(p)
	}), maxUnpacked+maxEntries<<10))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := visit(h, r); err != nil {
			return err
		}
	}
}

// insideName says whether name is a path below the folder it is unpacked in, on every platform.
func insideName(name string) bool {
	return name != "." && path.Clean(name) == name && !strings.ContainsAny(name, `\:`) && filepath.IsLocal(filepath.FromSlash(name))
}
