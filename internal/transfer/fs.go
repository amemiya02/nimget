package transfer

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/amemiya02/nimget/internal/filelock"
)

// BufferSize is the standard I/O transfer buffer size shared across engines.
const BufferSize = 256 << 10

var bufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, BufferSize)
		return &buf
	},
}

// GetBuffer borrows a BufferSize byte slice from the shared pool.
func GetBuffer() *[]byte { return bufPool.Get().(*[]byte) }

// PutBuffer returns a buffer previously borrowed with GetBuffer.
func PutBuffer(buf *[]byte) { bufPool.Put(buf) }

// WriterOnly strips io.ReaderFrom so io.CopyBuffer uses the caller's buffer on
// platforms where os.File.ReadFrom falls back to a smaller internal buffer.
type WriterOnly struct{ io.Writer }

// AcquireLock takes the advisory destination lock beside dest.
func AcquireLock(dest string, errLocked error) (func() error, error) {
	release, err := filelock.Acquire(dest + ".lock")
	if errors.Is(err, filelock.ErrLocked) {
		return nil, errLocked
	}
	return release, err
}

// IdentityEncoding rejects any non-identity Content-Encoding header token.
func IdentityEncoding(resp *http.Response) error {
	for _, raw := range resp.Header.Values("Content-Encoding") {
		for _, tok := range strings.Split(raw, ",") {
			if enc := strings.TrimSpace(tok); enc != "" && !strings.EqualFold(enc, "identity") {
				return errors.New("server returned unsupported Content-Encoding")
			}
		}
	}
	return nil
}

// FileMode is the mode of a finished download. Partial data stays private.
const FileMode = 0o644

// Place moves src to dest. When overwrite is false it hard-links first so an
// existing destination fails atomically; file systems without hard links fall
// back to check-then-rename.
func Place(src, dest string, overwrite bool, errExists error) error {
	if !overwrite {
		err := os.Link(src, dest)
		if err == nil {
			_ = os.Remove(src)
			return nil
		}
		if errors.Is(err, fs.ErrExist) {
			return errExists
		}
		if _, err := os.Lstat(dest); err == nil {
			return errExists
		}
	}
	if err := os.Rename(src, dest); err != nil {
		return fmt.Errorf("rename completed file: %w", err)
	}
	return nil
}

// ReplaceFile replaces path with temporary using Windows Root.Rename semantics
// where available so concurrent readers can finish reading the prior version.
func ReplaceFile(temporary, path string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(temporary, path)
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Rename(filepath.Base(temporary), filepath.Base(path))
}

// WriteFileAtomic writes data to a temporary sibling file, fsyncs it, and
// atomically replaces path. When syncDirAfter is true, the parent directory is
// synced best-effort after the rename.
func WriteFileAtomic(path string, data []byte, pattern string, syncDirAfter bool) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	temporary := f.Name()
	cleanup := true
	defer func() {
		_ = f.Close()
		if cleanup {
			_ = os.Remove(temporary)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ReplaceFile(temporary, path); err != nil {
		return err
	}
	cleanup = false
	if syncDirAfter {
		SyncDir(dir)
	}
	return nil
}

// SyncDir makes a rename durable. Platforms that cannot sync directories are
// ignored because the file itself is already synced.
func SyncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
