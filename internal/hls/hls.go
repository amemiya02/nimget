// Package hls downloads HTTP Live Streaming (RFC 8216) video-on-demand streams
// into a single file, as specified in DESIGN.md sections 3.7 and 3.10.
package hls

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/httporigin"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/transfer"
)

const (
	hlsBufferSize       = transfer.BufferSize
	maxInMemorySegment  = 4 << 20
	maxReorderWindowMem = 32 << 20
)

var (
	hlsWriterPool = sync.Pool{
		New: func() any {
			return bufio.NewWriterSize(io.Discard, hlsBufferSize)
		},
	}
	hlsSegBufPool = sync.Pool{
		New: func() any {
			b := bytes.NewBuffer(make([]byte, 0, hlsBufferSize))
			return b
		},
	}
	defaultTransportOnce sync.Once
	defaultTransport     *http.Transport
)

func sharedDefaultTransport() *http.Transport {
	defaultTransportOnce.Do(func() {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		t.MaxIdleConnsPerHost = 32
		t.MaxIdleConns = 64
		t.ReadBufferSize = hlsBufferSize
		t.WriteBufferSize = 32 << 10
		defaultTransport = t
	})
	return defaultTransport
}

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
	// RequireFresh refuses to replace saved segments when a source is refreshed.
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
	keys        map[string]*keyEntry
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

type keyEntry struct {
	once  sync.Once
	block cipher.Block
	err   error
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
		if err := partialfile.RequireAbsent(work, dest+".part", dest+".part.meta"); err != nil {
			return err
		}
	} else if err := partialfile.RejectExisting(dest+".part", dest+".part.meta"); err != nil {
		return err
	}
	d := &downloader{opts: opts, prog: &tracker{cb: progress}, keys: map[string]*keyEntry{}}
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
	owner := workOwner(identity)
	if err := prepareWorkDir(work, rawURL, owner, opts, items); err != nil {
		return err
	}
	d.prog.segments = len(items)
	preExisting := make([]bool, len(items))
	var pending []int
	for i := range items {
		if fi, err := os.Stat(segPath(work, i)); err == nil {
			preExisting[i] = true
			d.prog.live.Add(fi.Size())
			d.prog.done++
			d.prog.doneBytes += fi.Size()
		} else {
			pending = append(pending, i)
		}
	}
	d.prog.report(true)

	// Open the single output assembly file up front so in-order completed
	// segments stream directly to disk once without per-segment temp files.
	streamer, err := newOrderedStreamer(work, len(items), preExisting)
	if err != nil {
		return err
	}
	if err := d.fetchAll(ctx, work, items, pending, streamer); err != nil {
		d.prog.report(true)
		_ = streamer.spillForResume()
		return err
	}
	return streamer.commit(work, dest, owner)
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

type readySegment struct {
	buf      *bytes.Buffer
	plainLen int
	segFile  string // set when spilled to disk (e.g., > maxInMemorySegment or window cap)
}

func (r *readySegment) release() {
	if r.buf != nil {
		if r.buf.Cap() <= maxInMemorySegment {
			r.buf.Reset()
			hlsSegBufPool.Put(r.buf)
		}
		r.buf = nil
	}
}

// orderedStreamer writes completed segments directly into the final assembly
// file in order (Winner 3D), eliminating double disk I/O on the happy path while
// preserving full .seg resumability on cancellation or error.
type orderedStreamer struct {
	work         string
	total        int
	preExisting  []bool
	out          *os.File
	bw           *bufio.Writer
	partPath     string
	mu           sync.Mutex
	nextWrite    int
	writtenSizes []int64
	ready        map[int]*readySegment
	readyBytes   int64
	writeErr     error
	closed       bool
}

func newOrderedStreamer(work string, total int, preExisting []bool) (*orderedStreamer, error) {
	f, err := os.CreateTemp(work, ".assembly-*")
	if err != nil {
		return nil, fmt.Errorf("open partial file: %w", err)
	}
	bw := hlsWriterPool.Get().(*bufio.Writer)
	bw.Reset(f)
	s := &orderedStreamer{
		work:         work,
		total:        total,
		preExisting:  preExisting,
		out:          f,
		bw:           bw,
		partPath:     f.Name(),
		writtenSizes: make([]int64, total),
		ready:        make(map[int]*readySegment, 16),
	}
	// Copy any contiguous pre-existing resumed prefix right away.
	if err := s.advanceLocked(); err != nil {
		s.cleanup()
		return nil, err
	}
	return s, nil
}

func (s *orderedStreamer) cleanup() {
	if s.bw != nil {
		s.bw.Reset(io.Discard)
		hlsWriterPool.Put(s.bw)
		s.bw = nil
	}
	if s.out != nil && !s.closed {
		_ = s.out.Close()
		s.closed = true
	}
	if s.partPath != "" {
		_ = os.Remove(s.partPath)
	}
	for _, r := range s.ready {
		r.release()
	}
	clear(s.ready)
}

func (s *orderedStreamer) submit(idx int, seg *readySegment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		seg.release()
		return s.writeErr
	}
	// If out-of-order RAM window exceeds cap and this segment isn't next, spill it to .seg.
	if idx != s.nextWrite && seg.buf != nil && s.readyBytes+int64(seg.plainLen) > maxReorderWindowMem {
		path := segPath(s.work, idx)
		if err := writeSegmentFile(s.work, path, seg.buf.Bytes()[:seg.plainLen]); err != nil {
			seg.release()
			s.writeErr = err
			return err
		}
		seg.release()
		seg.segFile = path
	}
	s.ready[idx] = seg
	if seg.buf != nil {
		s.readyBytes += int64(seg.plainLen)
	}
	return s.advanceLocked()
}

func (s *orderedStreamer) advanceLocked() error {
	for s.nextWrite < s.total {
		if s.preExisting[s.nextWrite] {
			n, err := copySegmentToWriter(s.bw, segPath(s.work, s.nextWrite))
			if err != nil {
				s.writeErr = fmt.Errorf("concatenate segment %d: %w", s.nextWrite, err)
				return s.writeErr
			}
			s.writtenSizes[s.nextWrite] = n
			s.nextWrite++
			continue
		}
		seg, ok := s.ready[s.nextWrite]
		if !ok {
			return nil
		}
		delete(s.ready, s.nextWrite)
		if seg.buf != nil {
			data := seg.buf.Bytes()[:seg.plainLen]
			s.readyBytes -= int64(seg.plainLen)
			_, err := s.bw.Write(data)
			seg.release()
			if err != nil {
				s.writeErr = fmt.Errorf("write segment %d: %w", s.nextWrite, err)
				return s.writeErr
			}
			s.writtenSizes[s.nextWrite] = int64(len(data))
		} else {
			n, err := copySegmentToWriter(s.bw, seg.segFile)
			_ = os.Remove(seg.segFile)
			if err != nil {
				s.writeErr = fmt.Errorf("concatenate segment %d: %w", s.nextWrite, err)
				return s.writeErr
			}
			s.writtenSizes[s.nextWrite] = n
		}
		s.nextWrite++
	}
	return nil
}

// spillForResume persists every completed segment (both already streamed into
// .assembly and buffered out-of-order in RAM) as a .seg file on cancel/error.
func (s *orderedStreamer) spillForResume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bw != nil {
		_ = s.bw.Flush()
		s.bw.Reset(io.Discard)
		hlsWriterPool.Put(s.bw)
		s.bw = nil
	}
	// Persist in-memory out-of-order completed segments.
	for idx, seg := range s.ready {
		if seg.buf != nil {
			_ = writeSegmentFile(s.work, segPath(s.work, idx), seg.buf.Bytes()[:seg.plainLen])
		}
		seg.release()
	}
	clear(s.ready)

	// Slice already-streamed prefix back out into .seg files so Resume skips them.
	if s.out != nil && !s.closed {
		var off int64
		bufPtr := transfer.GetBuffer()
		buf := *bufPtr
		for i := range s.nextWrite {
			sz := s.writtenSizes[i]
			if !s.preExisting[i] {
				if tmp, err := os.CreateTemp(s.work, ".dl-*"); err == nil {
					sr := io.NewSectionReader(s.out, off, sz)
					_, cerr := io.CopyBuffer(transfer.WriterOnly{Writer: tmp}, sr, buf)
					clerr := tmp.Close()
					if cerr == nil && clerr == nil {
						_ = os.Rename(tmp.Name(), segPath(s.work, i))
					} else {
						_ = os.Remove(tmp.Name())
					}
				}
			}
			off += sz
		}
		transfer.PutBuffer(bufPtr)
		_ = s.out.Close()
		s.closed = true
	}
	if s.partPath != "" {
		_ = os.Remove(s.partPath)
	}
	return nil
}

func (s *orderedStreamer) commit(work, dest, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.advanceLocked(); err != nil {
		s.cleanup()
		return err
	}
	if s.bw != nil {
		err := s.bw.Flush()
		s.bw.Reset(io.Discard)
		hlsWriterPool.Put(s.bw)
		s.bw = nil
		if err != nil {
			s.cleanup()
			return fmt.Errorf("flush partial file: %w", err)
		}
	}
	if err := s.out.Sync(); err != nil {
		s.cleanup()
		return fmt.Errorf("sync partial file: %w", err)
	}
	if err := s.out.Close(); err != nil {
		s.closed = true
		s.cleanup()
		return fmt.Errorf("close partial file: %w", err)
	}
	s.closed = true
	if err := transfer.Place(s.partPath, dest, false, ErrDestinationExists); err != nil {
		_ = os.Remove(s.partPath)
		return err
	}
	s.partPath = ""
	transfer.SyncDir(filepath.Dir(dest))
	_ = removeWorkDir(work, owner) // dest is committed; leftovers are harmless
	return nil
}

func writeSegmentFile(work, dst string, data []byte) error {
	tmp, err := os.CreateTemp(work, ".dl-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func copySegmentToWriter(w io.Writer, path string) (int64, error) {
	seg, err := partialfile.Open(path, os.O_RDONLY, 0)
	if err != nil {
		return 0, err
	}
	defer seg.Close()
	bufPtr := transfer.GetBuffer()
	defer transfer.PutBuffer(bufPtr)
	dst := w
	if runtime.GOOS != "linux" {
		dst = transfer.WriterOnly{Writer: w}
	}
	return io.CopyBuffer(dst, seg, *bufPtr)
}

// fetchAll downloads the pending items with bounded concurrency. The first
// failure cancels the rest.
func (d *downloader) fetchAll(ctx context.Context, work string, items []item, pending []int, streamer *orderedStreamer) error {
	if len(pending) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(d.opts.Concurrency, len(pending)) {
		wg.Go(func() {
			for i := range next {
				if err := d.fetchItem(ctx, work, i, items[i], streamer); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
feed:
	for _, i := range pending {
		select {
		case next <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

// hybridSegSink buffers segments up to maxInMemorySegment in RAM (allowing
// zero-copy in-place AES-CBC decryption and direct in-order streaming) and
// transparently spills to a temp file in work if a segment exceeds the cap.
type hybridSegSink struct {
	work     string
	buf      *bytes.Buffer
	spilled  *os.File
	spilledB *bufio.Writer
	block    cipher.Block
	iv       []byte
	dec      *cbcDecryptSink
}

func (h *hybridSegSink) Write(p []byte) (int, error) {
	if h.spilled != nil {
		if h.dec != nil {
			return h.dec.Write(p)
		}
		return h.spilledB.Write(p)
	}
	if h.buf.Len()+len(p) <= maxInMemorySegment {
		return h.buf.Write(p)
	}
	// Spill buffered bytes to a temp file and switch to streaming mode.
	f, err := os.CreateTemp(h.work, ".dl-*")
	if err != nil {
		return 0, err
	}
	bw := hlsWriterPool.Get().(*bufio.Writer)
	bw.Reset(f)
	h.spilled = f
	h.spilledB = bw
	var dst io.Writer = bw
	if h.block != nil {
		h.dec = newCBCDecryptSinkWithBlock(f, bw, h.block, h.iv)
		dst = h.dec
	}
	if h.buf.Len() > 0 {
		if _, err := dst.Write(h.buf.Bytes()); err != nil {
			return 0, err
		}
		h.buf.Reset()
	}
	return dst.Write(p)
}

func (h *hybridSegSink) reset() error {
	if h.spilled != nil {
		if h.dec != nil {
			return h.dec.reset()
		}
		if err := h.spilled.Truncate(0); err != nil {
			return err
		}
		if _, err := h.spilled.Seek(0, io.SeekStart); err != nil {
			return err
		}
		h.spilledB.Reset(h.spilled)
		return nil
	}
	h.buf.Reset()
	return nil
}

func (h *hybridSegSink) closeTemp() {
	if h.dec != nil {
		h.dec.release()
		h.dec = nil
	}
	if h.spilledB != nil {
		h.spilledB.Reset(io.Discard)
		hlsWriterPool.Put(h.spilledB)
		h.spilledB = nil
	}
	if h.spilled != nil {
		name := h.spilled.Name()
		_ = h.spilled.Close()
		_ = os.Remove(name)
		h.spilled = nil
	}
	if h.buf != nil {
		if h.buf.Cap() <= maxInMemorySegment {
			h.buf.Reset()
			hlsSegBufPool.Put(h.buf)
		}
		h.buf = nil
	}
}

func decryptInPlace(block cipher.Block, iv, buf []byte) (int, error) {
	if len(buf) == 0 || len(buf)%aes.BlockSize != 0 {
		return 0, fmt.Errorf("decrypt: ciphertext length %d is not a positive multiple of 16", len(buf))
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(buf, buf)
	pad := int(buf[len(buf)-1])
	if pad == 0 || pad > aes.BlockSize {
		return 0, errors.New("decrypt: bad PKCS#7 padding (wrong key or IV?)")
	}
	for i := len(buf) - pad; i < len(buf); i++ {
		if buf[i] != byte(pad) {
			return 0, errors.New("decrypt: bad PKCS#7 padding (wrong key or IV?)")
		}
	}
	return len(buf) - pad, nil
}

// fetchItem fetches one segment, decrypts AES-128-CBC in place when buffered,
// and submits it to the in-order streamer.
func (d *downloader) fetchItem(ctx context.Context, work string, i int, it item, streamer *orderedStreamer) error {
	var block cipher.Block
	if it.KeyURI != "" {
		var err error
		if block, err = d.keyBlock(ctx, it.KeyURI); err != nil {
			return err
		}
	}
	buf := hlsSegBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	hs := &hybridSegSink{work: work, buf: buf, block: block, iv: it.IV}
	defer hs.closeTemp()

	_, size, err := d.fetch(ctx, it.URI, "HLS segment", it.Off, it.Len, true, -1, hs)
	if err != nil {
		return fmt.Errorf("segment %d: %w", i, err)
	}

	if hs.spilled != nil {
		if hs.dec != nil {
			if err := hs.dec.finish(); err != nil {
				return fmt.Errorf("segment %d: %w", i, err)
			}
			hs.dec.release()
			hs.dec = nil
		} else if err := hs.spilledB.Flush(); err != nil {
			return fmt.Errorf("segment %d: %w", i, err)
		}
		hs.spilledB.Reset(io.Discard)
		hlsWriterPool.Put(hs.spilledB)
		hs.spilledB = nil
		name := hs.spilled.Name()
		if err := hs.spilled.Close(); err != nil {
			_ = os.Remove(name)
			hs.spilled = nil
			return err
		}
		hs.spilled = nil
		segFile := segPath(work, i)
		if err := os.Rename(name, segFile); err != nil {
			_ = os.Remove(name)
			return fmt.Errorf("segment %d: %w", i, err)
		}
		if err := streamer.submit(i, &readySegment{segFile: segFile}); err != nil {
			return err
		}
		d.prog.finish(size)
		return nil
	}

	data := hs.buf.Bytes()
	plainLen := len(data)
	if block != nil {
		var derr error
		plainLen, derr = decryptInPlace(block, it.IV, data)
		if derr != nil {
			return fmt.Errorf("segment %d: %w", i, derr)
		}
	}
	// Transfer buffer ownership to orderedStreamer.
	outBuf := hs.buf
	hs.buf = nil
	if err := streamer.submit(i, &readySegment{buf: outBuf, plainLen: plainLen}); err != nil {
		return err
	}
	d.prog.finish(int64(plainLen))
	return nil
}

// keyBlock fetches each key URI once and caches its expanded AES cipher.Block.
func (d *downloader) keyBlock(ctx context.Context, uri string) (cipher.Block, error) {
	d.mu.Lock()
	e := d.keys[uri]
	if e == nil {
		e = &keyEntry{}
		d.keys[uri] = e
	}
	d.mu.Unlock()
	e.once.Do(func() {
		body, _, err := d.get(ctx, uri, "HLS key")
		switch {
		case err != nil:
			e.err = err
		case len(body) != 16:
			e.err = fmt.Errorf("HLS key has %d bytes, want 16", len(body))
		default:
			e.block, e.err = aes.NewCipher(body)
		}
	})
	return e.block, e.err
}

// cbcDecryptSink streams AES-128-CBC decryption with PKCS#7 padding directly
// to bw for huge segments that spill beyond maxInMemorySegment.
type cbcDecryptSink struct {
	bufferedFileSink
	block    cipher.Block
	iv       []byte
	mode     cipher.BlockMode
	scratch  *[]byte
	carry    [aes.BlockSize]byte
	carryLen int
	held     [aes.BlockSize]byte
	hasHeld  bool
	total    int64
}

func newCBCDecryptSinkWithBlock(f *os.File, bw *bufio.Writer, block cipher.Block, iv []byte) *cbcDecryptSink {
	return &cbcDecryptSink{
		bufferedFileSink: bufferedFileSink{f: f, bw: bw},
		block:            block,
		iv:               iv,
		mode:             cipher.NewCBCDecrypter(block, iv),
		scratch:          transfer.GetBuffer(),
	}
}

func (c *cbcDecryptSink) release() {
	if c.scratch != nil {
		transfer.PutBuffer(c.scratch)
		c.scratch = nil
	}
}

func (c *cbcDecryptSink) reset() error {
	if err := c.bufferedFileSink.reset(); err != nil {
		return err
	}
	c.mode = cipher.NewCBCDecrypter(c.block, c.iv)
	c.carryLen = 0
	c.hasHeld = false
	c.total = 0
	return nil
}

func (c *cbcDecryptSink) flushHeld() error {
	if !c.hasHeld {
		return nil
	}
	var plain [aes.BlockSize]byte
	c.mode.CryptBlocks(plain[:], c.held[:])
	_, err := c.bw.Write(plain[:])
	return err
}

func (c *cbcDecryptSink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	origLen := len(p)
	c.total += int64(origLen)
	out := *c.scratch

	if c.carryLen > 0 {
		need := aes.BlockSize - c.carryLen
		if len(p) < need {
			copy(c.carry[c.carryLen:], p)
			c.carryLen += len(p)
			return origLen, nil
		}
		copy(c.carry[c.carryLen:], p[:need])
		p = p[need:]
		c.carryLen = 0
		if err := c.flushHeld(); err != nil {
			return 0, err
		}
		c.held = c.carry
		c.hasHeld = true
	}

	fullBytes := len(p) &^ (aes.BlockSize - 1)
	if fullBytes > 0 {
		if err := c.flushHeld(); err != nil {
			return 0, err
		}
		toDecrypt := fullBytes - aes.BlockSize
		off := 0
		for off < toDecrypt {
			chunk := min(len(out), toDecrypt-off)
			c.mode.CryptBlocks(out[:chunk], p[off:off+chunk])
			if _, err := c.bw.Write(out[:chunk]); err != nil {
				return 0, err
			}
			off += chunk
		}
		copy(c.held[:], p[toDecrypt:fullBytes])
		c.hasHeld = true
		p = p[fullBytes:]
	}

	if len(p) > 0 {
		copy(c.carry[:], p)
		c.carryLen = len(p)
	}
	return origLen, nil
}

func (c *cbcDecryptSink) finish() error {
	if c.total == 0 || c.carryLen != 0 || !c.hasHeld {
		return fmt.Errorf("decrypt: ciphertext length %d is not a positive multiple of 16", c.total)
	}
	var last [aes.BlockSize]byte
	c.mode.CryptBlocks(last[:], c.held[:])
	pad := int(last[aes.BlockSize-1])
	if pad == 0 || pad > aes.BlockSize {
		return errors.New("decrypt: bad PKCS#7 padding (wrong key or IV?)")
	}
	for i := aes.BlockSize - pad; i < aes.BlockSize; i++ {
		if last[i] != byte(pad) {
			return errors.New("decrypt: bad PKCS#7 padding (wrong key or IV?)")
		}
	}
	if pad < aes.BlockSize {
		if _, err := c.bw.Write(last[:aes.BlockSize-pad]); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func segPath(work string, i int) string { return filepath.Join(work, fmt.Sprintf("%06d.seg", i)) }

// prepareWorkDir keeps cached segments only for the same playlist plan.
// Creates the directory atomically via a temporary sibling so a crash before
// state.json is written never leaves an unrecoverable empty .hls directory.
func prepareWorkDir(work, playlistURL, owner string, opts Options, items []item) error {
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err := enc.Encode(struct {
		Playlist  string
		UserAgent string
		Headers   http.Header
		Items     []item
	}{playlistURL, opts.UserAgent, opts.Headers, items}); err != nil {
		return err
	}
	state := workState{Version: 2, Owner: owner, Fingerprint: hex.EncodeToString(h.Sum(nil))}
	existing, err := readWorkState(work)
	if err == nil && existing == state {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := removeWorkDir(work, owner); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(work), ".hls-init-*")
	if err != nil {
		return fmt.Errorf("create work dir: %w", err)
	}
	encoded, _ := json.Marshal(state)
	if err := transfer.WriteFileAtomic(filepath.Join(tmpDir, "state.json"), encoded, ".tmp-*", false); err != nil {
		_ = os.RemoveAll(tmpDir)
		return fmt.Errorf("write state.json: %w", err)
	}
	if err := os.Rename(tmpDir, work); err != nil {
		_ = os.RemoveAll(tmpDir)
		return fmt.Errorf("create work dir: %w", err)
	}
	return nil
}

type workState struct {
	Owner       string `json:"owner,omitempty"`
	Version     int    `json:"version,omitempty"`
	Fingerprint string `json:"fingerprint"`
}

func readWorkState(work string) (workState, error) {
	if err := partialfile.CheckDirectory(work); err != nil {
		return workState{}, err
	}
	invalid := errors.New("unrecognized HLS work directory; rename it and retry")
	stateFile, err := partialfile.Open(filepath.Join(work, "state.json"), os.O_RDONLY, 0)
	if err != nil {
		return workState{}, invalid
	}
	defer stateFile.Close()
	data, err := io.ReadAll(io.LimitReader(stateFile, 1024))
	var state workState
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&state) != nil || decoder.Decode(new(any)) != io.EOF {
		return workState{}, invalid
	}
	if hash, err := hex.DecodeString(state.Fingerprint); err != nil || len(hash) != sha256.Size ||
		(state.Version < 0 || state.Version > 2) {
		return workState{}, invalid
	}
	return state, nil
}

var workArtifact = regexp.MustCompile(`^(state\.json|[0-9]{6,}\.seg|\.(dl|dec|tmp|assembly)-[0-9]+)$`)

func workOwner(identity string) string {
	if identity == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(hash[:])
}

// Only work directories whose marker belongs to the caller can be removed.
func removeWorkDir(work, owner string) error {
	state, err := readWorkState(work)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if owner == "" || state.Owner != owner {
		return partialfile.Collision("HLS work belongs to a different or unverified download")
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !workArtifact.MatchString(entry.Name()) {
			return errors.New("HLS work directory contains unrecognized files; rename it and retry")
		}
	}
	if err := os.RemoveAll(work); err != nil {
		return fmt.Errorf("discard stale work dir: %w", err)
	}
	return nil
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
