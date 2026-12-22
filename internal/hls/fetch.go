package hls

import (
	"bytes"
	"context"
	"crypto/aes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/logging"
	"github.com/amemiya02/nimget/internal/transfer"
)

const keyLabel = "HLS key"

// maxInMemory bounds a playlist or key, which are held in memory whole.
const maxInMemory = 16 << 20

// sink receives one response body; reset rewinds it before a retry.
type sink interface {
	io.Writer
	reset() error
}

type memSink struct{ bytes.Buffer }

func (m *memSink) reset() error { m.Buffer.Reset(); return nil }

// get fetches a small resource (a playlist or key) into memory. It returns
// the body and the URL after redirects.
func (d *downloader) get(ctx context.Context, uri, label string) ([]byte, *url.URL, error) {
	var buf memSink
	final, n, err := d.fetch(ctx, uri, label, 0, -1, false, maxInMemory, &buf)
	if err != nil {
		return nil, nil, err
	}
	return buf.Bytes()[:n], final, nil
}

// fetch streams uri, or its byte range [off, off+n) when n >= 0, into w,
// retrying transient failures, and returns the final URL and the byte count.
// limit bounds the body (-1 for none). When counted, received bytes feed the
// progress tracker.
func (d *downloader) fetch(ctx context.Context, uri, label string, off, n int64, counted bool, limit int64, w sink) (*url.URL, int64, error) {
	var last *transfer.AttemptError
	for attempt := 0; attempt < d.opts.MaxAttempts; attempt++ {
		if last != nil {
			if err := transfer.SleepBeforeRetry(ctx, attempt-1, last.RetryAfter, d.opts.BaseBackoff, d.opts.MaxBackoff); err != nil {
				return nil, 0, err
			}
			if err := w.reset(); err != nil {
				return nil, 0, err
			}
		}
		var got int64
		final, written, aerr := d.getOnce(ctx, uri, label, off, n, limit, w, func(k int) {
			if counted {
				got += int64(k)
				d.prog.add(int64(k))
			}
		})
		if aerr == nil {
			return final, written, nil
		}
		d.prog.add(-got)
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		if last = aerr; !aerr.Retryable {
			break
		}
	}
	return nil, 0, last
}

func (d *downloader) getOnce(ctx context.Context, uri, label string, off, n, limit int64, w sink, onRead func(int)) (*url.URL, int64, *transfer.AttemptError) {
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := transfer.NewStallTimer(d.opts.StallTimeout, func() { cancel(download.ErrStalled) })
	defer stall.Stop()
	interrupted := func(err error) *transfer.AttemptError {
		if errors.Is(context.Cause(reqCtx), download.ErrStalled) && ctx.Err() == nil {
			err = download.ErrStalled
		}
		return transfer.Retryable(fmt.Errorf("GET %s: %w", label, err))
	}

	req, err := http.NewRequestWithContext(stall.Trace(reqCtx), http.MethodGet, uri, nil)
	if err != nil {
		return nil, 0, transfer.Fatal(errors.New("invalid HLS resource URL"))
	}
	req.Header = d.baseHeaders.Clone()
	if !httporigin.Same(req.URL, d.origin) {
		httporigin.Restrict(req, d.origin)
	}
	if n >= 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	}
	resp, err := d.opts.Client.Do(req)
	if err != nil {
		return nil, 0, interrupted(logging.HTTPError(err))
	}
	defer resp.Body.Close()
	if err := transfer.IdentityEncoding(resp); err != nil {
		return nil, 0, transfer.Fatal(fmt.Errorf("GET %s: unsupported Content-Encoding", label))
	}
	skip, want := int64(0), n
	switch {
	case resp.StatusCode == http.StatusPartialContent && n >= 0:
		if start, ok := rangeStart(resp.Header.Get("Content-Range")); !ok || start != off {
			return nil, 0, transfer.Fatal(fmt.Errorf("GET %s: Content-Range does not start at %d", label, off))
		}
	case resp.StatusCode == http.StatusOK && n >= 0:
		skip = off // the server ignored Range; cut the sub-range out ourselves
	case resp.StatusCode == http.StatusOK:
		want = resp.ContentLength
	default:
		return nil, 0, transfer.StatusError("GET "+label, resp)
	}
	if limit >= 0 && want > limit {
		return nil, 0, transfer.Fatal(fmt.Errorf("GET %s: %d bytes exceeds the %d-byte limit", label, want, limit))
	}

	var written int64
	bufPtr := transfer.GetBuffer()
	defer transfer.PutBuffer(bufPtr)
	chunk := (*bufPtr)[:d.readSize()]
	hasLimiters := len(d.opts.Limiters) > 0
	sawEOF := false
	for want < 0 || written < want {
		k, readErr := resp.Body.Read(chunk)
		if k > 0 {
			key := label == keyLabel && k == aes.BlockSize // it can look like anything
			if written == 0 && !key && webPage(resp.Header, chunk[:k]) {
				return nil, 0, transfer.Retryable(fmt.Errorf("GET %s: %w", label, download.ErrWebPage))
			}
			stall.Pause() // waiting on a rate limiter is not a stall
			if hasLimiters {
				for _, l := range d.opts.Limiters {
					if err := l.WaitN(reqCtx, k); err != nil {
						if reqCtx.Err() != nil {
							return nil, 0, interrupted(err)
						}
						return nil, 0, transfer.Fatal(fmt.Errorf("rate limiter: %w", err))
					}
				}
			}
			keep := chunk[min(int64(k), skip):k]
			skip -= int64(k - len(keep))
			if want >= 0 {
				keep = keep[:min(int64(len(keep)), want-written)]
			}
			if _, err := w.Write(keep); err != nil {
				return nil, 0, transfer.Fatal(fmt.Errorf("GET %s: write: %w", label, err))
			}
			stall.Resume()
			written += int64(len(keep))
			onRead(len(keep))
			if limit >= 0 && written > limit {
				return nil, 0, transfer.Fatal(fmt.Errorf("GET %s: body exceeds the %d-byte limit", label, limit))
			}
		}
		if errors.Is(readErr, io.EOF) {
			sawEOF = true
			break
		}
		if readErr != nil {
			return nil, 0, interrupted(readErr)
		}
	}
	if !sawEOF && want >= 0 && written == want && resp.ContentLength == want && skip == 0 {
		// Trigger Go's net/http body EOF detection so keep-alive connections
		// return to the pool instead of closing after every segment.
		var drain [1]byte
		_, _ = resp.Body.Read(drain[:])
	}
	if want >= 0 && written != want {
		return nil, 0, transfer.Retryable(fmt.Errorf("GET %s: short response: got %d bytes, want %d", label, written, want))
	}
	return resp.Request.URL, written, nil
}

// webPage reports whether a response starts like a web page. Some servers label
// segments and keys as text/html, so the label counts only for content that
// starts with a tag.
func webPage(header http.Header, start []byte) bool {
	kind := http.DetectContentType(start)
	tag := bytes.HasPrefix(bytes.TrimSpace(bytes.TrimPrefix(start, []byte("\xef\xbb\xbf"))), []byte("<"))
	return strings.HasPrefix(kind, "text/html") ||
		tag && strings.HasPrefix(kind, "text/") && strings.HasPrefix(strings.ToLower(header.Get("Content-Type")), "text/html")
}

// rangeStart reads the first byte position of "bytes a-b/c" (case-insensitive unit).
func rangeStart(header string) (int64, bool) {
	trimmed := strings.TrimSpace(header)
	if len(trimmed) < 6 || !strings.EqualFold(trimmed[:5], "bytes") || (trimmed[5] != ' ' && trimmed[5] != '\t') {
		return 0, false
	}
	spec := strings.TrimSpace(trimmed[6:])
	first, _, ok := strings.Cut(spec, "-")
	start, err := strconv.ParseInt(first, 10, 64)
	return start, ok && err == nil && start >= 0
}

// readSize keeps each read within every limiter's burst so WaitN never fails.
func (d *downloader) readSize() int {
	size := transfer.BufferSize
	for _, l := range d.opts.Limiters {
		if b := l.Burst(); b > 0 {
			size = min(size, b)
		}
	}
	return size
}
