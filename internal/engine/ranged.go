package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/logging"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/transfer"
)

var (
	errNeedsHTTP2 = errors.New("server refused HTTP/1.1")
	// errSlow aborts a request so the range reconnects on a fresh connection.
	errSlow = errors.New("connection replaced for being slow")
)

const (
	// A connection slower than slowFraction of the average, sampled for at
	// least slowMinAge, is replaced.
	slowFraction = 0.3
	slowMinAge   = 3 * time.Second
)

// rangedRun downloads one file over parallel HTTP range requests.
type rangedRun struct {
	job   *job
	info  probeInfo
	want  checkpoint
	file  *os.File
	sched *scheduler
	// noIfRange is set when the server answers a Last-Modified If-Range with
	// a full body; ranges are then validated by Content-Range alone.
	noIfRange atomic.Bool
	// alive counts connections that have not exhausted their attempts.
	alive atomic.Int32
	quiet quietTime
	// saved is how many bytes the last checkpoint left to download, or -1.
	saved int64
	// began and baseBytes give the run's average per-connection speed.
	began     time.Time
	baseBytes int64
}

// quietTime is what the server asked for with its last Retry-After header.
type quietTime struct {
	sync.Mutex
	until     time.Time
	completed int64        // bytes of the download by then
	rounds    int          // of waiting without a byte
	refusals  atomic.Int64 // orders events that one tick of the clock cannot
}

// refused records an answer with Retry-After. It reports whether the server
// has sent nothing but such answers for as many rounds as a connection tries.
func (r *rangedRun) refused(wait time.Duration) bool {
	q := &r.quiet
	q.Lock()
	defer q.Unlock()
	now, completed := time.Now(), r.job.progress.completed.Load()
	if completed > q.completed {
		q.rounds = 0
	}
	if q.rounds == 0 || !now.Before(q.until) {
		q.rounds++
	}
	q.until, q.completed = now.Add(wait), completed
	q.refusals.Add(1)
	return q.rounds >= r.job.engine.cfg.MaxAttempts
}

// keepQuiet holds a connection back for as long as the server asked, unless
// the server has sent it data since: served is the number of refusals there
// were by then.
func (r *rangedRun) keepQuiet(ctx context.Context, served int64) error {
	for {
		r.quiet.Lock()
		refusals, wait := r.quiet.refusals.Load(), time.Until(r.quiet.until)
		r.quiet.Unlock()
		if wait <= 0 || served == refusals {
			return nil
		}
		if err := transfer.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (j *job) ranged(ctx context.Context, info probeInfo) (*os.File, error) {
	e := j.engine
	want := checkpoint{
		Version: checkpointVersion, Identity: j.identity, Size: info.size,
		SourceScope: info.sourceScope, ETag: info.etag, LastModified: info.lastModified,
	}
	f, remaining, err := j.openPart(ctx, info, &want)
	if err != nil {
		return nil, err
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = f.Close()
		}
	}()
	j.progress.total.Store(info.size)
	j.progress.completed.Store(info.size - totalSize(remaining))
	release, err := j.claimSpace(f, info.size)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := diskspace.Allocate(f, info.size); err != nil {
		release() // other claims must not measure a closed file
		j.dropEmpty(f)
		return nil, fmt.Errorf("size partial file: %w", err)
	}

	r := &rangedRun{
		job: j, info: info, want: want, file: f,
		sched: newScheduler(remaining, e.cfg.MinSplitSize, j.connections),
		began: time.Now(), baseBytes: j.progress.completed.Load(), saved: -1,
	}
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var workers sync.WaitGroup
	workerCount := min(j.connections, max(1, len(r.sched.pending)))
	r.alive.Store(int32(workerCount))
	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			r.worker(workCtx, cancel)
		}()
	}
	stop := make(chan struct{})
	var background sync.WaitGroup
	background.Add(2)
	go func() {
		defer background.Done()
		r.every(stop, e.cfg.CheckpointInterval, func() {
			if err := r.checkpoint(); err != nil {
				cancel(err)
			}
		})
	}()
	go func() {
		defer background.Done()
		r.every(stop, time.Second, r.replaceSlow)
	}()
	workers.Wait()
	close(stop)
	background.Wait()

	// The connection that finds no work left cancels workCtx without a cause.
	cause := context.Cause(workCtx)
	if errors.Is(cause, context.Canceled) {
		cause = ctx.Err()
	}
	if left := totalSize(r.sched.remaining()); cause == nil && left > 0 {
		cause = fmt.Errorf("download stopped with %d bytes left", left)
	}
	// Persist a final resume checkpoint when interrupted or failed; on a clean
	// completion commit() immediately removes .part.meta, so a single data sync
	// suffices before placement.
	if cause != nil {
		return nil, errors.Join(cause, r.checkpoint())
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("sync partial file: %w", err)
	}
	keepOpen = true
	return f, nil
}

// openPart resumes a compatible checkpoint or creates an empty .part file.
// Workers write through this same validated handle.
func (j *job) openPart(ctx context.Context, source probeInfo, want *checkpoint) (*os.File, []interval, error) {
	validateSource := j.engine.cfg.ValidateSource
	f, cp, err := loadPartial(j.part, j.meta, j.identity, j.url)
	if err == nil {
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("stat partial file: %w", statErr)
		}
		legacy := cp.FileID == ""
		if info.Size() == want.Size {
			expected := *want
			if legacy && !validateSource && cp.Identity == j.url {
				expected.Identity = j.url
			}
			// Validators prove that nothing changed at the same URL.
			same := cp.resumable(expected) && (!validateSource || cp.SourceScope != "")
			// The same ETag on a different URI also needs byte comparison.
			compareNewSource := cp.ETag != "" && cp.SourceScope != "" && cp.SourceScope != want.SourceScope &&
				(validateSource || j.engine.cfg.ResumeKey != "")
			expected.SourceScope = cp.SourceScope
			if same || (compareNewSource && cp.resumable(expected)) {
				r := rangedRun{job: j, info: source, file: f}
				verifyErr := r.verifyPartial(ctx, cp, want, !same)
				if verifyErr == nil {
					return f, cp.Remaining, nil
				}
				if legacy || !errors.Is(verifyErr, ErrSourceChanged) {
					return nil, nil, errors.Join(verifyErr, f.Close())
				}
			}
		}
		if err := f.Close(); err != nil {
			return nil, nil, fmt.Errorf("close stale partial file: %w", err)
		}
		if legacy {
			return nil, nil, partialfile.Collision("legacy partial ownership could not be verified")
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("open partial file: %w", err)
	}
	if err := j.startOver(); err != nil {
		return nil, nil, err
	}
	remaining := []interval{{0, want.Size}}
	want.Remaining = remaining
	f, want.FileID, err = j.createPartial(*want)
	if err != nil {
		return nil, nil, fmt.Errorf("create partial file: %w", err)
	}
	return f, remaining, nil
}

func (r *rangedRun) verifyPartial(ctx context.Context, cp checkpoint, want *checkpoint, compare bool) error {
	legacy := cp.FileID == ""
	if legacy && totalSize(cp.Remaining) >= cp.Size {
		return partialfile.Collision("legacy checkpoint contains no saved bytes to verify")
	}
	if legacy || compare {
		if err := r.verifySaved(ctx, cp); err != nil {
			if legacy && errors.Is(err, ErrSourceChanged) {
				return partialfile.Collision("saved legacy bytes do not match the source")
			}
			return err
		}
	}
	if !legacy {
		want.FileID = cp.FileID
		return nil
	}
	fileID, err := partialfile.Identity(r.file)
	if err != nil {
		return err
	}
	want.FileID = fileID
	state := *want
	state.Remaining = cp.Remaining
	return writeCheckpoint(r.job.meta, state)
}

// verifySaved compares the complement of the missing ranges without writing
// the file, updating progress, or changing the old checkpoint on interruption.
func (r *rangedRun) verifySaved(ctx context.Context, cp checkpoint) error {
	sortIntervals(cp.Remaining)
	bufPtr, savedPtr := transfer.GetBuffer(), transfer.GetBuffer()
	defer transfer.PutBuffer(bufPtr)
	defer transfer.PutBuffer(savedPtr)
	buf, saved := *bufPtr, *savedPtr
	verify := func(start, end int64) error {
		if start == end {
			return nil
		}
		_, err := r.fetch(ctx, newSegment(start, end), buf, saved)
		return err
	}
	var start int64
	for _, missing := range cp.Remaining {
		if err := verify(start, missing.Start); err != nil {
			return err
		}
		start = missing.End
	}
	return verify(start, cp.Size)
}

// checkpoint persists progress. The snapshot is taken before the data sync:
// every byte it omits was written before the snapshot, so the sync makes the
// claim true before the metadata is replaced.
func (r *rangedRun) checkpoint() error {
	if r.want.ETag == "" && r.want.LastModified == "" {
		return nil // not resumable across sessions anyway (DESIGN.md 3.3)
	}
	state := r.want
	state.Remaining = r.sched.remaining()
	left := totalSize(state.Remaining)
	if left == r.saved {
		return nil // no byte arrived since the last checkpoint
	}
	if err := r.file.Sync(); err != nil {
		return fmt.Errorf("checkpoint file sync: %w", err)
	}
	if err := writeCheckpoint(r.job.meta, state); err != nil {
		return err
	}
	r.saved = left
	return nil
}

func (r *rangedRun) every(stop <-chan struct{}, interval time.Duration, fn func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			fn()
		case <-stop:
			return
		}
	}
}

// replaceSlow aborts requests far below the average speed so the range
// reconnects on a fresh connection; idle connections also steal half of it.
// ponytail: all-busy slow ranges only reconnect (at most every slowMinAge);
// spawning an extra connection to take the upper half is the upgrade path.
func (r *rangedRun) replaceSlow() {
	if r.job.engine.limited() {
		return // every connection is slow on purpose
	}
	now := time.Now()
	type sample struct {
		seg   *segment
		speed float64
	}
	var samples []sample
	var sum float64
	for _, seg := range r.sched.segments() {
		age := now.Sub(time.Unix(0, seg.started.Load()))
		if seg.started.Load() == 0 || age < slowMinAge {
			continue
		}
		speed := float64(seg.bytes.Load()) / age.Seconds()
		samples = append(samples, sample{seg, speed})
		sum += speed
	}
	if len(samples) == 0 {
		return
	}
	// Compare against the live average and against the run's history, so a
	// slow tail range is still caught after the fast connections finished.
	reference := float64(r.job.progress.completed.Load()-r.baseBytes) / now.Sub(r.began).Seconds() / float64(r.job.connections)
	if len(samples) >= 2 {
		reference = max(reference, sum/float64(len(samples)))
	}
	for _, s := range samples {
		// Reconnecting costs one request; it pays off when this connection
		// would need longer than slowMinAge for what it has left.
		if s.speed < reference*slowFraction && float64(s.seg.remaining()) > s.speed*slowMinAge.Seconds() {
			if abort := s.seg.abort.Load(); abort != nil {
				(*abort)()
			}
		}
	}
}

// worker downloads ranges until every byte is written, stop is called, or its
// attempts run out while other connections are still alive.
func (r *rangedRun) worker(ctx context.Context, stop context.CancelCauseFunc) {
	e := r.job.engine
	bufPtr := transfer.GetBuffer()
	defer transfer.PutBuffer(bufPtr)
	buf := *bufPtr
	failures := 0
	served := int64(-1) // refusals there were when this connection last received data
	for ctx.Err() == nil {
		// Idle connections take over a failed range at once, but not one after
		// another when the server asked for quiet.
		if err := r.keepQuiet(ctx, served); err != nil {
			return
		}
		seg := r.sched.next()
		if seg == nil {
			if !r.sched.wait() {
				stop(nil) // wakes connections still waiting to retry
				return
			}
			continue
		}
		progressed, err := r.fetch(ctx, seg, buf, nil)
		var aerr *transfer.AttemptError
		exhausted := false
		if errors.As(err, &aerr) {
			wait := transfer.ParseRetryAfter(aerr.RetryAfter, time.Now())
			exhausted = wait > 0 && r.refused(min(wait, transfer.MaxRetryAfter))
		}
		if progressed {
			served = r.quiet.refusals.Load()
		}
		r.sched.release(seg)                                  // also wakes the idle connections, before any return
		exhausted = exhausted && len(r.sched.segments()) == 0 // the server may still serve the others
		if err == nil {
			failures = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errSlow) {
			continue
		}
		if aerr == nil || !aerr.Retryable || exhausted {
			stop(err)
			return
		}
		if progressed {
			failures = 0
		}
		failures++
		if failures >= e.cfg.MaxAttempts {
			// The others take over the released range; the last one fails.
			if r.alive.Add(-1) == 0 {
				stop(err)
			}
			return
		}
		if err := transfer.SleepBeforeRetry(ctx, failures-1, aerr.RetryAfter, e.cfg.BaseBackoff, e.cfg.MaxBackoff); err != nil {
			return
		}
	}
}

// fetch downloads a segment, or compares it to the file when saved is supplied.
func (r *rangedRun) fetch(ctx context.Context, seg *segment, buf, saved []byte) (progressed bool, err error) {
	e := r.job.engine
	start, end := seg.cursor.Load(), seg.end.Load()
	if start >= end {
		return false, nil
	}

	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := transfer.NewStallTimer(e.cfg.StallTimeout, func() { cancel(ErrStalled) })
	defer stall.Stop()
	reqCtx = stall.Trace(reqCtx)
	abort := func() { cancel(errSlow) }
	seg.abort.Store(&abort)
	defer seg.abort.Store(nil)
	seg.resetSample(time.Now())

	// interrupted maps a failure to its cause: a stall, a slow-connection
	// replacement, cancellation, or a plain network error.
	interrupted := func(err error) error {
		switch cause := context.Cause(reqCtx); {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(cause, errSlow):
			return errSlow
		case errors.Is(cause, ErrStalled):
			return transfer.Retryable(fmt.Errorf("range %d-%d: %w", start, end-1, ErrStalled))
		}
		return transfer.Retryable(fmt.Errorf("range %d-%d: %w", start, end-1, err))
	}

	req, err := e.newRequest(reqCtx, r.job.url)
	if err != nil {
		return false, transfer.Fatal(err)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
	ifRange := r.info.etag
	if ifRange == "" && !r.noIfRange.Load() {
		ifRange = r.info.lastModified
	}
	if ifRange != "" {
		req.Header.Set("If-Range", ifRange)
	}
	client := r.job.segments
	if r.info.size < 2*e.cfg.MinSplitSize {
		// Too small to split: one connection does, and the probe left one open.
		client = e.cfg.ProbeClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "no application protocol") {
			return false, transfer.Fatal(errNeedsHTTP2)
		}
		return false, interrupted(logging.HTTPError(err))
	}
	defer resp.Body.Close()
	if aerr := r.validate(resp, start, end, ifRange); aerr != nil {
		return false, aerr
	}

	body := limitedBody{engine: e, ctx: reqCtx, body: resp.Body, stall: stall}
	sawEOF := false
	for {
		cursor, n := seg.window(int64(len(buf)))
		if n <= 0 {
			if !sawEOF && cursor >= end {
				// Trigger Go's net/http body EOF accounting so keep-alive
				// connections return to the pool instead of closing.
				stall.Resume()
				var drain [1]byte
				_, _ = resp.Body.Read(drain[:])
			}
			return progressed, nil // done, or the rest was stolen
		}
		// Write whatever each read returns: progress and checkpoints then move
		// with the data even on a slow connection, and a write never exceeds
		// the buffer, which keeps steals from cutting through it.
		m, readErr := body.Read(buf[:n])
		if m > 0 {
			if saved == nil {
				if _, err := r.file.WriteAt(buf[:m], cursor); err != nil {
					return progressed, transfer.Fatal(fmt.Errorf("write partial file: %w", err))
				}
			} else {
				if _, err := r.file.ReadAt(saved[:m], cursor); err != nil {
					return progressed, transfer.Fatal(fmt.Errorf("read partial file: %w", err))
				}
				if !bytes.Equal(buf[:m], saved[:m]) {
					return progressed, transfer.Fatal(ErrSourceChanged)
				}
			}
			seg.advance(int64(m))
			seg.bytes.Add(int64(m))
			if saved == nil {
				r.job.progress.completed.Add(int64(m))
			}
			progressed = true
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && int64(m) == n {
				sawEOF = true
				continue // the next window reports completion
			}
			if errors.Is(readErr, io.EOF) {
				readErr = io.ErrUnexpectedEOF
			}
			return progressed, interrupted(readErr)
		}
	}
}

// validate checks a range response against the probed representation.
func (r *rangedRun) validate(resp *http.Response, start, end int64, ifRange string) *transfer.AttemptError {
	if err := transfer.IdentityEncoding(resp); err != nil {
		return transfer.Fatal(err)
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		if r.changed(resp) || (ifRange != "" && ifRange == r.info.lastModified && resp.Header.Get("Last-Modified") == "") {
			return transfer.Fatal(ErrSourceChanged)
		}
		// Some servers return 200 for a range covering the entire file.
		if start == 0 && end == r.info.size && resp.ContentLength == r.info.size && resp.Header.Get("Content-Range") == "" {
			return nil
		}
		if ifRange != "" && ifRange == r.info.lastModified && resp.Header.Get("Last-Modified") == r.info.lastModified {
			// Same representation, yet a full body: the server does not honour
			// date validators in If-Range.
			r.noIfRange.Store(true)
			return transfer.Retryable(errors.New("server ignored If-Range with a date; retrying without it"))
		}
		return transfer.Fatal(ErrRangeUnsupported)
	case http.StatusPreconditionFailed, http.StatusRequestedRangeNotSatisfiable:
		return transfer.Fatal(ErrSourceChanged)
	default:
		return transfer.StatusError(fmt.Sprintf("range %d-%d", start, end-1), resp)
	}
	if r.changed(resp) {
		return transfer.Fatal(ErrSourceChanged)
	}
	gotStart, gotEnd, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || gotStart != start || gotEnd != end-1 || total != r.info.size {
		return transfer.Fatal(fmt.Errorf("%w: unexpected Content-Range for bytes %d-%d", ErrSourceChanged, start, end-1))
	}
	if resp.ContentLength >= 0 && resp.ContentLength != end-start {
		return transfer.Fatal(fmt.Errorf("range %d-%d has Content-Length %d", start, end-1, resp.ContentLength))
	}
	return nil
}

// changed reports a response whose validators differ from the probe's.
func (r *rangedRun) changed(resp *http.Response) bool {
	if r.info.sourceScope != sourceScope(resp.Request.URL) {
		// Some hosts sign a new redirect URL for every request; GitHub does
		// so for release assets requested with cookies. A strong ETag on the
		// same path still identifies the same file.
		if r.info.etag == "" || r.info.sourcePath != sourcePath(resp.Request.URL) {
			return true
		}
	}
	if r.info.etag != "" {
		return strongETag(resp.Header.Get("ETag")) != r.info.etag
	}
	lm := resp.Header.Get("Last-Modified")
	return r.info.lastModified != "" && lm != "" && lm != r.info.lastModified
}
