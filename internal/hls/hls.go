// Package hls downloads HTTP Live Streaming (RFC 8216) video-on-demand streams
// into a single file, as specified in DESIGN.md sections 3.7 and 3.10.
package hls

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/transfer"
)

var sharedDefaultTransport = sync.OnceValue(func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	t.MaxIdleConnsPerHost = 32
	t.MaxIdleConns = 64
	t.ReadBufferSize = transfer.BufferSize
	t.WriteBufferSize = 32 << 10
	return t
})

var (
	ErrLive              = errors.New("live HLS playlists are not supported (no EXT-X-ENDLIST)")
	ErrUnsupported       = errors.New("unsupported HLS feature")
	ErrDestinationExists = errors.New("destination already exists")
	ErrLocked            = errors.New("destination is locked by another download")
)

// Limiter throttles body reads; *rate.Limiter from golang.org/x/time/rate
// satisfies it.
type Limiter interface {
	WaitN(ctx context.Context, n int) error
	Burst() int
}

// Options configures Download. Zero values select the defaults.
type Options struct {
	Client                  *http.Client // default: shared pooled transport without compression
	Headers                 http.Header  // credentials are sent only to the playlist origin
	UserAgent               string       // default "nimget/1.0"
	Concurrency             int          // parallel segment fetches, default 4
	MaxAttempts             int          // per request, default 5
	BaseBackoff, MaxBackoff time.Duration
	StallTimeout            time.Duration // fail a request idle this long, default 30s
	Limiters                []Limiter
	// RequireFresh refuses to replace the saved segments of another playlist.
	RequireFresh bool
	// ResumeKey identifies the task that owns the work directory.
	ResumeKey string
}

// Progress reports a download's state. Callbacks are serialized.
type Progress struct {
	Completed              int64 // bytes so far, including resumed segments
	Total                  int64 // estimate; -1 until a few segments are done
	Segments, SegmentsDone int   // media segments plus init sections
}

func (o *Options) normalize() {
	if o.Concurrency <= 0 {
		o.Concurrency = 4
	}
	if o.Client == nil {
		o.Client = &http.Client{Transport: sharedDefaultTransport()}
	}
	o.Client = httporigin.Client(o.Client)
	if o.UserAgent == "" {
		o.UserAgent = "nimget/1.0"
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&o.BaseBackoff, 300 * time.Millisecond}, {&o.MaxBackoff, 10 * time.Second}, {&o.StallTimeout, 30 * time.Second}} {
		if *d.v <= 0 {
			*d.v = d.def
		}
	}
	o.MaxBackoff = max(o.MaxBackoff, o.BaseBackoff)
}

type downloader struct {
	opts Options
	// origin is the original playlist URL's security origin.
	origin      *url.URL
	baseHeaders http.Header
	prog        *tracker
	mu          sync.Mutex
	keys        map[string]func() (cipher.Block, error)
}

func (d *downloader) initHeaders() {
	base := d.opts.Headers.Clone()
	if base == nil {
		base = make(http.Header)
	}
	if base.Get("User-Agent") == "" {
		base.Set("User-Agent", d.opts.UserAgent)
	}
	base.Set("Accept-Encoding", "identity")
	d.baseHeaders = base
}

// Download fetches the playlist at rawURL and writes the stream to dest. It
// resumes from the segments kept by an earlier interrupted run, provided the
// playlist is unchanged.
func Download(ctx context.Context, rawURL, dest string, opts Options, progress func(Progress)) error {
	opts.normalize()
	release, err := lock(dest)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Lstat(dest); err == nil {
		return ErrDestinationExists
	}

	work := dest + ".hls"
	if opts.RequireFresh {
		if err := partialfile.RequireAbsent(dest+".part", dest+".part.meta"); err != nil {
			return err
		}
	} else if err := partialfile.RejectExisting(dest+".part", dest+".part.meta"); err != nil {
		return err
	}
	d := &downloader{opts: opts, prog: &tracker{cb: progress}, keys: map[string]func() (cipher.Block, error){}}
	if u, err := url.Parse(rawURL); err == nil {
		d.origin = u
	}
	d.initHeaders()
	items, err := d.resolve(ctx, rawURL)
	if err != nil {
		return err
	}
	identity := opts.ResumeKey
	if identity == "" {
		identity = rawURL
	}
	state, err := prepareWorkDir(work, rawURL, workOwner(identity), opts, items)
	if err != nil {
		return err
	}
	a, pending, have, err := openAssembly(work, state, len(items))
	if err != nil {
		return err
	}
	d.prog.segments, d.prog.done, d.prog.doneBytes = len(items), len(items)-len(pending), have
	d.prog.live.Store(have)
	d.prog.report(true)

	if err = a.advance(); err == nil {
		err = d.fetchAll(ctx, items, pending, a)
	}
	if err != nil {
		d.prog.report(true)
		a.park()
		return err
	}
	return a.commit(dest)
}

// Owns reports whether the segment directory kept for dest belongs to identity.
func Owns(dest, identity string) bool {
	state, err := readWorkState(dest + ".hls")
	return err == nil && state.Owner == workOwner(identity)
}

// Discard removes the owned segment directory kept for dest.
func Discard(dest, identity string) error {
	release, err := lock(dest)
	if err != nil {
		return err
	}
	defer release()
	return removeWorkDir(dest+".hls", workOwner(identity))
}

// Detect reports whether a response looks like an HLS playlist, judging by its
// Content-Type, its URL path or the first bytes of its body.
func Detect(contentType, rawURL string, head []byte) bool {
	if mt, _, err := mime.ParseMediaType(contentType); err == nil {
		switch mt {
		// Not audio/mpegurl: plain M3U radio playlists use it too.
		case "application/vnd.apple.mpegurl", "application/x-mpegurl":
			return true
		}
	}
	if u, err := url.Parse(rawURL); err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
		return true
	}
	return bytes.HasPrefix(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")), []byte("#EXTM3U"))
}

func lock(dest string) (func() error, error) {
	return transfer.AcquireLock(dest, ErrLocked)
}

// resolve fetches the playlist, following a master playlist to its best variant.
func (d *downloader) resolve(ctx context.Context, rawURL string) ([]item, error) {
	for range 2 {
		body, final, err := d.get(ctx, rawURL, "HLS playlist")
		if err != nil {
			return nil, err
		}
		variant, items, err := parsePlaylist(body, final)
		if err != nil || variant == "" {
			return items, err
		}
		rawURL = variant
	}
	return nil, fmt.Errorf("%w: nested master playlists", ErrUnsupported)
}

// fetchAll downloads the pending items into a with bounded concurrency. The
// first failure cancels the rest.
func (d *downloader) fetchAll(ctx context.Context, items []item, pending []int, a *assembly) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan int)
	var workers, saver sync.WaitGroup
	for range min(d.opts.Concurrency, len(pending)) {
		workers.Go(func() {
			for i := range next {
				if err := d.fetchItem(ctx, i, items[i], a); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	saver.Go(func() {
		if err := a.checkpointUntil(ctx); err != nil {
			cancel(err)
		}
	})
feed:
	for _, i := range pending {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	workers.Wait()
	err := context.Cause(ctx)
	cancel(nil)
	saver.Wait()
	return err
}

// fetchItem fetches and decrypts one segment and hands it to the assembly.
func (d *downloader) fetchItem(ctx context.Context, i int, it item, a *assembly) error {
	seg := newSegment(a.work, i)
	if err := d.fill(ctx, seg, it); err != nil {
		seg.release()
		return fmt.Errorf("segment %d: %w", i, err)
	}
	size := seg.spilled + seg.inMemory()
	if err := a.add(seg); err != nil {
		return err
	}
	d.prog.finish(size)
	return nil
}

func (d *downloader) fill(ctx context.Context, seg *segment, it item) error {
	if it.KeyURI == "" {
		_, _, err := d.fetch(ctx, it.URI, "HLS segment", it.Off, it.Len, true, -1, seg)
		return err
	}
	block, err := d.keyBlock(ctx, it.KeyURI)
	if err != nil {
		return err
	}
	plain := newCBCSink(seg, block, it.IV)
	defer plain.release()
	if _, _, err := d.fetch(ctx, it.URI, "HLS segment", it.Off, it.Len, true, -1, plain); err != nil {
		return err
	}
	return plain.finish()
}

// keyBlock fetches each key URI once and keeps its expanded cipher.
func (d *downloader) keyBlock(ctx context.Context, uri string) (cipher.Block, error) {
	d.mu.Lock()
	key := d.keys[uri]
	if key == nil {
		key = sync.OnceValues(func() (cipher.Block, error) {
			body, _, err := d.get(ctx, uri, keyLabel)
			if err != nil {
				return nil, err
			}
			if len(body) != 16 {
				return nil, fmt.Errorf("HLS key has %d bytes, want 16", len(body))
			}
			return aes.NewCipher(body)
		})
		d.keys[uri] = key
	}
	d.mu.Unlock()
	return key()
}

// tracker serializes progress callbacks: every finished item reports, byte
// updates at most every 250 ms.
type tracker struct {
	cb   func(Progress)
	live atomic.Int64

	mu             sync.Mutex
	last           time.Time
	segments, done int
	doneBytes      int64
}

func (t *tracker) add(n int64) {
	t.live.Add(n)
	t.report(false)
}

func (t *tracker) finish(n int64) {
	t.mu.Lock()
	t.done++
	t.doneBytes += n
	t.mu.Unlock()
	t.report(true)
}

func (t *tracker) report(force bool) {
	if t.cb == nil {
		return
	}
	if force {
		t.mu.Lock()
	} else if !t.mu.TryLock() {
		return
	}
	defer t.mu.Unlock()
	now := time.Now()
	if !force && now.Sub(t.last) < 250*time.Millisecond {
		return
	}
	t.last = now
	p := Progress{Completed: t.live.Load(), Total: -1, Segments: t.segments, SegmentsDone: t.done}
	if t.done > 0 && t.done >= min(3, t.segments) {
		p.Total = max(p.Completed, t.doneBytes+t.doneBytes/int64(t.done)*int64(t.segments-t.done))
	}
	t.cb(p)
}
