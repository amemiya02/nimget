package engine

import (
	"context"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"

	"github.com/amemiya02/nimget/internal/logging"
	"github.com/amemiya02/nimget/internal/transfer"
)

// singleStream owns a full response returned by the probe until the first
// read takes it. Dispatch can abandon the stream before a file is opened.
type singleStream struct {
	first *streamResponse
}

func (s *singleStream) close() {
	if s.first != nil {
		s.first.close()
	}
}

type streamResponse struct {
	resp   *http.Response
	ctx    context.Context
	cancel context.CancelCauseFunc
	stall  *transfer.StallTimer
}

func newStreamResponse(ctx context.Context) *streamResponse {
	reqCtx, cancel := context.WithCancelCause(ctx)
	return &streamResponse{ctx: reqCtx, cancel: cancel}
}

func (r *streamResponse) close() {
	if r.stall != nil {
		r.stall.Stop()
	}
	r.cancel(nil)
	if r.resp != nil {
		_ = r.resp.Body.Close()
	}
}

// open takes the retained body once. Every later attempt starts a fresh GET.
func (s *singleStream) open(ctx context.Context, j *job, etag string) (*streamResponse, *transfer.AttemptError) {
	timeout := j.engine.cfg.StallTimeout
	response := s.first
	if response == nil {
		response = newStreamResponse(ctx)
	}
	s.first = nil
	response.stall = transfer.NewStallTimer(timeout, func() { response.cancel(ErrStalled) })
	if response.resp != nil {
		response.stall.Arm()
		return response, nil
	}

	req, err := j.engine.newRequest(response.stall.Trace(response.ctx), j.url)
	if err != nil {
		response.close()
		return nil, transfer.Fatal(err)
	}
	if etag != "" {
		req.Header.Set("If-Match", etag)
	}
	resp, err := j.engine.cfg.ProbeClient.Do(req)
	if err != nil {
		failure := interruptedStream(ctx, response.ctx, logging.HTTPError(err))
		response.close()
		return nil, failure
	}
	response.resp = resp
	return response, nil
}

func interruptedStream(ctx, reqCtx context.Context, err error) *transfer.AttemptError {
	if errors.Is(context.Cause(reqCtx), ErrStalled) && ctx.Err() == nil {
		err = ErrStalled
	}
	return transfer.Retryable(fmt.Errorf("download: %w", err))
}

// single downloads over one stream, using the probe body when the server
// ignored Range. Each attempt restarts from zero. Returns the open, synced
// partial file and optional inline checksum digest.
func (j *job) single(ctx context.Context, info probeInfo, stream *singleStream) (*os.File, []byte, error) {
	e := j.engine
	if err := j.discard(); err != nil {
		return nil, nil, err
	}
	if info.size > 0 {
		if err := j.checkFreeSpace(info.size); err != nil {
			return nil, nil, err
		}
	}
	f, _, err := j.createPartial(checkpoint{Version: checkpointVersion, Identity: j.identity})
	if err != nil {
		return nil, nil, fmt.Errorf("create partial file: %w", err)
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = f.Close()
		}
	}()
	if stream.first != nil {
		// A server can advertise the full size on the Range probe but leave
		// its body incomplete. A failed probe body does not consume any of
		// the ordinary GET attempts.
		digest, first := j.singleOnce(ctx, info, f, stream)
		if first == nil {
			keepOpen = true
			return f, digest, nil
		}
		if !first.Retryable {
			return nil, nil, first
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
	}
	var last *transfer.AttemptError
	for attempt := 0; attempt < e.cfg.MaxAttempts; attempt++ {
		if last != nil {
			if err := transfer.SleepBeforeRetry(ctx, attempt-1, last.RetryAfter, e.cfg.BaseBackoff, e.cfg.MaxBackoff); err != nil {
				return nil, nil, err
			}
		}
		var digest []byte
		digest, last = j.singleOnce(ctx, info, f, stream)
		if last == nil {
			keepOpen = true
			return f, digest, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if !last.Retryable {
			break
		}
	}
	return nil, nil, last
}

func (j *job) singleOnce(ctx context.Context, info probeInfo, f *os.File, stream *singleStream) ([]byte, *transfer.AttemptError) {
	e := j.engine
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, transfer.Fatal(fmt.Errorf("seek partial file: %w", err))
	}
	if err := f.Truncate(0); err != nil {
		return nil, transfer.Fatal(fmt.Errorf("truncate partial file: %w", err))
	}
	j.progress.completed.Store(0)
	j.progress.total.Store(info.size)
	var h hash.Hash
	if e.sum != nil {
		h = e.sum.new()
	}
	if info.size == 0 {
		if err := syncFile(f); err != nil {
			return nil, err
		}
		if h != nil {
			return h.Sum(nil), nil
		}
		return nil, nil
	}

	response, aerr := stream.open(ctx, j, info.etag)
	if aerr != nil {
		return nil, aerr
	}
	defer response.close()
	resp := response.resp
	if err := transfer.IdentityEncoding(resp); err != nil {
		return nil, transfer.Fatal(err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusPreconditionFailed:
		return nil, transfer.Fatal(ErrSourceChanged)
	default:
		return nil, transfer.StatusError("download", resp)
	}
	if info.etag != "" && strongETag(resp.Header.Get("ETag")) != info.etag {
		return nil, transfer.Fatal(ErrSourceChanged)
	}
	total := resp.ContentLength
	j.progress.total.Store(total)

	bufPtr := transfer.GetBuffer()
	defer transfer.PutBuffer(bufPtr)
	buf := *bufPtr
	hasLimiters := len(e.cfg.Limiters) > 0
	limitedNow := hasLimiters && e.limited()
	var sinceCheck int64
	var written int64
	for {
		if hasLimiters && !limitedNow && sinceCheck >= bufferSize {
			limitedNow = e.limited()
			sinceCheck = 0
		}
		limit := int64(bufferSize)
		if limitedNow {
			limit = e.limit(limit)
		}
		n, readErr := resp.Body.Read(buf[:limit])
		if n > 0 {
			response.stall.Pause()
			if limitedNow {
				if err := e.wait(ctx, n); err != nil {
					return nil, interruptedStream(ctx, response.ctx, err)
				}
				limitedNow = e.limited()
			} else if hasLimiters {
				sinceCheck += int64(n)
			}
			if h != nil {
				_, _ = h.Write(buf[:n])
			}
			if _, err := f.Write(buf[:n]); err != nil {
				return nil, transfer.Fatal(fmt.Errorf("write partial file: %w", err))
			}
			response.stall.Resume()
			written += int64(n)
			j.progress.completed.Store(written)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, interruptedStream(ctx, response.ctx, readErr)
		}
	}
	if total >= 0 && written != total {
		return nil, transfer.Retryable(fmt.Errorf("short response: got %d bytes, want %d", written, total))
	}
	j.progress.total.Store(written)
	if err := syncFile(f); err != nil {
		return nil, err
	}
	if h != nil {
		return h.Sum(nil), nil
	}
	return nil, nil
}

func syncFile(f *os.File) *transfer.AttemptError {
	if err := f.Sync(); err != nil {
		return transfer.Fatal(fmt.Errorf("sync partial file: %w", err))
	}
	return nil
}
