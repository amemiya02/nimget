package hls

import (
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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/transfer"
)

const (
	maxInMemorySegment = 4 << 20  // a larger segment moves to a file as it arrives
	maxWaitingMemory   = 32 << 20 // finished segments waiting for an earlier one
	checkpointInterval = 2 * time.Second
)

// assembly joins finished segments, in playlist order, into one file that is
// renamed to the destination at the end. state.json records how much of that
// file is safely on disk, so a crash costs only what finished since the last
// checkpoint. A stopped download also keeps the segments that were waiting for
// an earlier one, as NNNNNN.seg files.
type assembly struct {
	work  string
	f     *os.File
	saved workState // the last checkpoint; used by one goroutine at a time

	mu      sync.Mutex
	next    int   // the first segment missing from f
	size    int64 // bytes of f holding the segments before next
	ready   map[int]*segment
	waiting int64 // bytes of ready held in memory
}

// openAssembly continues the assembly in work. It returns the segments still
// to fetch and the bytes of those an earlier run finished.
func openAssembly(work string, state workState, total int) (a *assembly, pending []int, have int64, err error) {
	entries, err := os.ReadDir(work)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("resume partial file: %w", err)
	}
	for _, entry := range entries {
		// Temporary files are never trusted after a crash.
		if name := entry.Name(); strings.HasPrefix(name, ".") && workArtifact.MatchString(name) {
			_ = os.Remove(filepath.Join(work, name))
		}
	}
	f, err := partialfile.Open(filepath.Join(work, "assembly"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("open partial file: %w", err)
	}
	info, err := f.Stat()
	if err == nil {
		if info.Size() < state.Bytes || state.Segments > total {
			state.Segments, state.Bytes = 0, 0
		}
		err = f.Truncate(state.Bytes)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, 0, fmt.Errorf("resume partial file: %w", err)
	}
	a = &assembly{work: work, f: f, saved: state, next: state.Segments, size: state.Bytes, ready: map[int]*segment{}}
	have = state.Bytes
	for i := a.next; i < total; i++ {
		if info, err := os.Lstat(segPath(work, i)); err == nil {
			a.ready[i] = &segment{work: work, i: i}
			have += info.Size()
		} else {
			pending = append(pending, i)
		}
	}
	return a, pending, have, nil
}

// add takes over a finished segment.
func (a *assembly) add(seg *segment) error {
	a.mu.Lock()
	full := seg.i != a.next && a.waiting+seg.inMemory() > maxWaitingMemory
	a.mu.Unlock()
	if full {
		if err := seg.flush(); err != nil {
			seg.release()
			return fmt.Errorf("segment %d: %w", seg.i, err)
		}
	}
	a.mu.Lock()
	a.ready[seg.i] = seg
	a.waiting += seg.inMemory()
	a.mu.Unlock()
	return a.advance()
}

// advance appends every segment whose turn has come. It takes the lock per
// segment so that a long run of saved segments does not hold up the others.
func (a *assembly) advance() error {
	for {
		a.mu.Lock()
		seg := a.ready[a.next]
		if seg == nil {
			a.mu.Unlock()
			return nil
		}
		n, err := seg.appendTo(a.f, a.size)
		if err == nil {
			delete(a.ready, a.next)
			a.waiting -= seg.inMemory()
			a.next++
			a.size += n
		}
		a.mu.Unlock()
		if err != nil {
			return fmt.Errorf("assemble segment %d: %w", seg.i, err)
		}
		seg.release()
	}
}

func (a *assembly) state() workState {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := a.saved
	state.Segments, state.Bytes = a.next, a.size
	return state
}

// checkpoint makes the assembled segments durable and then records them. The
// sync runs without the lock, so segments keep arriving meanwhile.
func (a *assembly) checkpoint() error {
	state := a.state()
	if state == a.saved {
		return nil
	}
	if err := a.f.Sync(); err != nil {
		return fmt.Errorf("sync partial file: %w", err)
	}
	if err := state.write(a.work); err != nil {
		return err
	}
	for i := a.saved.Segments; i < state.Segments; i++ {
		_ = os.Remove(segPath(a.work, i))
	}
	a.saved = state
	return nil
}

// checkpointUntil records progress regularly until ctx ends.
func (a *assembly) checkpointUntil(ctx context.Context) error {
	ticker := time.NewTicker(checkpointInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := a.checkpoint(); err != nil {
				return err
			}
		}
	}
}

// park keeps everything a stopped download has finished.
func (a *assembly) park() {
	_ = a.checkpoint()
	for _, seg := range a.ready {
		_ = seg.save()
		seg.release()
	}
	_ = a.f.Close()
}

// commit publishes the complete assembly as dest.
func (a *assembly) commit(dest string) error {
	if err := errors.Join(a.f.Chmod(transfer.FileMode), a.f.Sync(), a.f.Close()); err != nil {
		return fmt.Errorf("sync partial file: %w", err)
	}
	if err := transfer.Place(a.f.Name(), dest, false, ErrDestinationExists); err != nil {
		_ = a.state().write(a.work) // a retry has nothing left to fetch
		return err
	}
	transfer.SyncDir(filepath.Dir(dest))
	_ = removeWorkDir(a.work, a.saved.Owner) // dest is committed; leftovers are harmless
	return nil
}

var segmentBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// segment holds one segment's plaintext: first the bytes in file, if any, then
// those in buf. One saved by an earlier run has neither and is read from its
// NNNNNN.seg file.
type segment struct {
	work    string
	i       int
	buf     *bytes.Buffer
	file    *os.File
	spilled int64 // bytes in file
}

func newSegment(work string, i int) *segment {
	return &segment{work: work, i: i, buf: segmentBuffers.Get().(*bytes.Buffer)}
}

func (s *segment) inMemory() int64 {
	if s.buf == nil {
		return 0
	}
	return int64(s.buf.Len())
}

func (s *segment) Write(p []byte) (int, error) {
	if s.buf.Len() > 0 && s.buf.Len()+len(p) > maxInMemorySegment {
		if err := s.flush(); err != nil {
			return 0, err
		}
	}
	return s.buf.Write(p)
}

// flush moves the bytes in memory to the segment's temporary file.
func (s *segment) flush() error {
	if s.file == nil {
		f, err := os.CreateTemp(s.work, ".dl-*")
		if err != nil {
			return err
		}
		s.file = f
	}
	n, err := s.file.WriteAt(s.buf.Bytes(), s.spilled)
	if err != nil {
		return err
	}
	s.spilled += int64(n)
	s.buf.Reset()
	return nil
}

// reset drops a failed attempt's bytes.
func (s *segment) reset() error {
	s.buf.Reset()
	s.spilled = 0
	if s.file == nil {
		return nil
	}
	return s.file.Truncate(0)
}

func (s *segment) appendTo(f *os.File, off int64) (int64, error) {
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	if s.buf == nil {
		saved, err := partialfile.Open(segPath(s.work, s.i), os.O_RDONLY, 0)
		if err != nil {
			return 0, err
		}
		defer saved.Close()
		return copyFile(f, saved)
	}
	var copied int64
	if s.file != nil {
		if _, err := s.file.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		n, err := copyFile(f, s.file)
		if err != nil {
			return 0, err
		}
		copied = n
	}
	n, err := f.Write(s.buf.Bytes())
	return copied + int64(n), err
}

func copyFile(dst, src *os.File) (int64, error) {
	if runtime.GOOS == "linux" {
		return io.Copy(dst, src) // copy_file_range
	}
	buf := transfer.GetBuffer()
	defer transfer.PutBuffer(buf)
	return io.CopyBuffer(transfer.WriterOnly{Writer: dst}, src, *buf)
}

// save makes the segment durable as its NNNNNN.seg file.
func (s *segment) save() error {
	if s.buf == nil {
		return nil
	}
	if err := s.flush(); err != nil {
		return err
	}
	name := s.file.Name()
	err := errors.Join(s.file.Sync(), s.file.Close())
	s.file = nil
	if err == nil {
		err = os.Rename(name, segPath(s.work, s.i))
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// release frees the segment's memory and temporary file.
func (s *segment) release() {
	if s.file != nil {
		_ = s.file.Close()
		_ = os.Remove(s.file.Name())
		s.file = nil
	}
	if s.buf != nil {
		s.buf.Reset()
		segmentBuffers.Put(s.buf)
		s.buf = nil
	}
}

// cbcSink decrypts AES-128-CBC with PKCS#7 padding on the way to dst.
type cbcSink struct {
	dst   sink
	block cipher.Block
	iv    []byte
	mode  cipher.BlockMode
	held  *[]byte // ciphertext not yet decrypted
	n     int
}

func newCBCSink(dst sink, block cipher.Block, iv []byte) *cbcSink {
	return &cbcSink{dst: dst, block: block, iv: iv, mode: cipher.NewCBCDecrypter(block, iv), held: transfer.GetBuffer()}
}

func (c *cbcSink) Write(p []byte) (int, error) {
	total, held := len(p), *c.held
	for len(p) > 0 {
		k := copy(held[c.n:], p)
		c.n += k
		p = p[k:]
		// The last block stays behind: it may carry the padding.
		if full := (c.n - 1) / aes.BlockSize * aes.BlockSize; full > 0 {
			c.mode.CryptBlocks(held[:full], held[:full])
			if _, err := c.dst.Write(held[:full]); err != nil {
				return 0, err
			}
			c.n = copy(held, held[full:c.n])
		}
	}
	return total, nil
}

func (c *cbcSink) reset() error {
	c.mode, c.n = cipher.NewCBCDecrypter(c.block, c.iv), 0
	return c.dst.reset()
}

// finish checks and strips the padding.
func (c *cbcSink) finish() error {
	if c.n != aes.BlockSize {
		return errors.New("decrypt: ciphertext length is not a positive multiple of 16")
	}
	last := (*c.held)[:aes.BlockSize]
	c.mode.CryptBlocks(last, last)
	pad := int(last[aes.BlockSize-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.Equal(last[aes.BlockSize-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return errors.New("decrypt: bad PKCS#7 padding (wrong key or IV?)")
	}
	_, err := c.dst.Write(last[:aes.BlockSize-pad])
	return err
}

func (c *cbcSink) release() { transfer.PutBuffer(c.held) }

func segPath(work string, i int) string { return filepath.Join(work, fmt.Sprintf("%06d.seg", i)) }

// workState is state.json: who owns the work directory, which plan it belongs
// to, and how much of the plan is assembled.
type workState struct {
	Owner       string `json:"owner,omitempty"`
	Version     int    `json:"version,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Planned     int    `json:"planned,omitempty"` // segments in the plan
	Segments    int    `json:"segments,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
}

func (s workState) write(work string) error {
	encoded, err := json.Marshal(s)
	if err == nil {
		err = transfer.WriteFileAtomic(filepath.Join(work, "state.json"), encoded, ".tmp-*", false)
	}
	if err != nil {
		return fmt.Errorf("write state.json: %w", err)
	}
	return nil
}

// prepareWorkDir keeps saved segments only for the same playlist plan. It
// creates the directory through a temporary sibling, so a crash never leaves
// one without its state.json.
func prepareWorkDir(work, playlistURL, owner string, opts Options, items []item) (workState, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(struct {
		Playlist  string
		UserAgent string
		Headers   http.Header
		Items     []item
	}{playlistURL, opts.UserAgent, opts.Headers, items}); err != nil {
		return workState{}, err
	}
	state := workState{Version: 2, Owner: owner, Fingerprint: hex.EncodeToString(h.Sum(nil)), Planned: len(items)}
	existing, err := readWorkState(work)
	if err == nil && existing.Version == state.Version && existing.Owner == owner && existing.Fingerprint == state.Fingerprint {
		existing.Planned = state.Planned // version 1.5.1 did not record it
		return existing, nil
	}
	// A changed plan of the same length has fresh links. One of another length is
	// another stream, such as the clip of an expired link, which a queued
	// download does not take without the user.
	otherStream := opts.ResumeKey != "" && existing.Planned > 0 && existing.Planned != len(items)
	if err == nil && existing.Owner == owner && (opts.RequireFresh || otherStream) {
		return workState{}, partialfile.ErrExists
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return workState{}, err
	}
	if err := removeWorkDir(work, owner); err != nil {
		return workState{}, err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(work), ".hls-init-*")
	if err != nil {
		return workState{}, fmt.Errorf("create work dir: %w", err)
	}
	if err = state.write(tmpDir); err == nil {
		err = os.Rename(tmpDir, work)
	}
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return workState{}, fmt.Errorf("create work dir: %w", err)
	}
	return state, nil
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
		state.Version < 0 || state.Version > 2 || state.Segments < 0 || state.Bytes < 0 {
		return workState{}, invalid
	}
	return state, nil
}

// workArtifact matches the files this package and earlier versions create.
var workArtifact = regexp.MustCompile(`^(state\.json|assembly|[0-9]{6,}\.seg|\.(dl|dec|tmp|assembly)-[0-9]+)$`)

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
