package magnet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sync"
)

var verifyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 256<<10)
		return &buf
	},
}

func copyExact(dst io.Writer, src io.Reader, n int64, buf []byte) error {
	written, err := io.CopyBuffer(dst, io.LimitReader(src, n), buf)
	if err != nil {
		return err
	}
	if written != n {
		return io.EOF
	}
	return nil
}

// VerifySingleFile binds the staged bytes to verified torrent metadata and
// returns the content digest used when reconciling publication and cleanup.
func (m Manifest) VerifySingleFile(ctx context.Context, f *os.File) (string, error) {
	var digest string
	err := m.VerifyDirectory(ctx, func(_ PayloadFile, verify func(*os.File) (string, error)) (err error) {
		digest, err = verify(f)
		return err
	})
	return digest, err
}

func FileDigest(ctx context.Context, f *os.File, size int64) (string, error) {
	stat, err := f.Stat()
	if err != nil {
		return "", err
	}
	if stat.Size() != size {
		return "", errors.New("download file size changed")
	}
	digest := sha256.New()
	bufPtr := verifyBufPool.Get().(*[]byte)
	defer verifyBufPool.Put(bufPtr)
	if err := copyExact(digest, cancellableReader{ctx, f}, size, *bufPtr); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

type cancellableReader struct {
	ctx context.Context
	io.Reader
}

func (r cancellableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
