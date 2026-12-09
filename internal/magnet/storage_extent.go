package magnet

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
)

const maxCachedFiles = 64

type cachedHandle struct {
	rel      string
	file     *os.File
	writable bool
	refs     int
	evicted  bool
	dirty    bool
	lastUsed uint64
}

type handlePool struct {
	open         func(string, bool) (*os.File, error)
	syncDirs     func() error
	closeRoot    func() error
	mu           sync.Mutex
	closed       bool
	clock        uint64
	entries      map[string]*cachedHandle
	evictedDirty map[string]struct{}
}

func newHandlePool(open func(string, bool) (*os.File, error), syncDirs, closeRoot func() error) *handlePool {
	return &handlePool{
		open:         open,
		syncDirs:     syncDirs,
		closeRoot:    closeRoot,
		entries:      make(map[string]*cachedHandle),
		evictedDirty: make(map[string]struct{}),
	}
}

func (p *handlePool) access(file PayloadFile, b []byte, off int64, write bool) (int, error) {
	h, err := p.acquire(file.rel(), write)
	if err != nil {
		return 0, err
	}
	n, ioErr := accessPayloadFile(h.file, b, off, write)
	closeErr := p.release(h, write && n > 0)
	return n, errors.Join(ioErr, closeErr)
}

func (p *handlePool) acquire(rel string, write bool) (*cachedHandle, error) {
	var toClose *os.File
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, os.ErrClosed
	}
	if h := p.entries[rel]; h != nil {
		if !write || h.writable {
			h.refs++
			p.clock++
			h.lastUsed = p.clock
			p.mu.Unlock()
			return h, nil
		}
		// Upgrade read-only handle to read-write.
		delete(p.entries, rel)
		h.evicted = true
		if h.refs == 0 {
			toClose = h.file
		}
	}
	p.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}

	f, err := p.open(rel, write)
	if err != nil {
		return nil, err
	}

	var evictClose []*os.File
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = f.Close()
		return nil, os.ErrClosed
	}
	if existing := p.entries[rel]; existing != nil && (!write || existing.writable) {
		existing.refs++
		p.clock++
		existing.lastUsed = p.clock
		p.mu.Unlock()
		_ = f.Close()
		return existing, nil
	} else if existing != nil {
		delete(p.entries, rel)
		existing.evicted = true
		if existing.dirty {
			p.evictedDirty[rel] = struct{}{}
		}
		if existing.refs == 0 {
			evictClose = append(evictClose, existing.file)
		}
	}
	p.clock++
	h := &cachedHandle{rel: rel, file: f, writable: write, refs: 1, lastUsed: p.clock}
	p.entries[rel] = h
	for len(p.entries) > maxCachedFiles {
		var victim *cachedHandle
		for _, cand := range p.entries {
			if cand == h || cand.refs > 0 {
				continue
			}
			if victim == nil || cand.lastUsed < victim.lastUsed {
				victim = cand
			}
		}
		if victim == nil {
			break
		}
		delete(p.entries, victim.rel)
		victim.evicted = true
		if victim.dirty {
			p.evictedDirty[victim.rel] = struct{}{}
		}
		evictClose = append(evictClose, victim.file)
	}
	p.mu.Unlock()
	for _, ef := range evictClose {
		_ = ef.Close()
	}
	return h, nil
}

func (p *handlePool) release(h *cachedHandle, wrote bool) error {
	var toClose *os.File
	p.mu.Lock()
	if wrote {
		h.dirty = true
	}
	h.refs--
	if h.evicted && h.refs == 0 {
		if h.dirty {
			p.evictedDirty[h.rel] = struct{}{}
		}
		toClose = h.file
	}
	p.mu.Unlock()
	if toClose != nil {
		return toClose.Close()
	}
	return nil
}

func (p *handlePool) Sync() error {
	p.mu.Lock()
	dirtyHandles := make([]*cachedHandle, 0, len(p.entries))
	for _, h := range p.entries {
		if h.dirty {
			h.refs++
			dirtyHandles = append(dirtyHandles, h)
		}
	}
	evicted := make([]string, 0, len(p.evictedDirty))
	for rel := range p.evictedDirty {
		if _, cached := p.entries[rel]; !cached {
			evicted = append(evicted, rel)
		}
	}
	p.mu.Unlock()

	var errs []error
	for _, h := range dirtyHandles {
		err := h.file.Sync()
		p.mu.Lock()
		if err == nil {
			h.dirty = false
			delete(p.evictedDirty, h.rel)
		}
		h.refs--
		var toClose *os.File
		if h.evicted && h.refs == 0 {
			toClose = h.file
		}
		p.mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		if toClose != nil {
			errs = append(errs, toClose.Close())
		}
	}
	for _, rel := range evicted {
		f, err := p.open(rel, true)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(syncErr, closeErr); err != nil {
			errs = append(errs, err)
		} else {
			p.mu.Lock()
			delete(p.evictedDirty, rel)
			p.mu.Unlock()
		}
	}
	if p.syncDirs != nil {
		if err := p.syncDirs(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *handlePool) Close() error {
	p.mu.Lock()
	p.closed = true
	toClose := make([]*os.File, 0, len(p.entries))
	for rel, h := range p.entries {
		delete(p.entries, rel)
		h.evicted = true
		if h.refs == 0 {
			toClose = append(toClose, h.file)
		}
	}
	p.mu.Unlock()

	var errs []error
	for _, f := range toClose {
		errs = append(errs, f.Close())
	}
	if p.closeRoot != nil {
		errs = append(errs, p.closeRoot())
	}
	return errors.Join(errs...)
}

type mappedPayload struct {
	manifest   Manifest
	accessFile func(PayloadFile, []byte, int64, bool) (int, error)
	sync       func() error
	close      func() error
}

func NewDirectoryStorage(manifest Manifest, open func(string, bool) (*os.File, error), sync, close func() error, recheck bool) StagedPayload {
	pool := newHandlePool(open, sync, close)
	return newPieceStorage(mappedPayload{
		manifest:   manifest,
		accessFile: pool.access,
		sync:       pool.Sync,
		close:      pool.Close,
	}, recheck)
}

func NewFileStorage(manifest Manifest, file *os.File, recheck bool) StagedPayload {
	return newPieceStorage(mappedPayload{manifest: manifest, accessFile: func(_ PayloadFile, b []byte, off int64, write bool) (int, error) {
		return accessPayloadFile(file, b, off, write)
	}, sync: file.Sync, close: file.Close}, recheck)
}

func accessPayloadFile(file *os.File, b []byte, off int64, write bool) (int, error) {
	if write {
		return file.WriteAt(b, off)
	}
	return file.ReadAt(b, off)
}

func (d mappedPayload) Sync() error  { return d.sync() }
func (d mappedPayload) Close() error { return d.close() }

func (d mappedPayload) ReadAt(b []byte, off int64) (int, error) {
	return d.access(b, off, false)
}

func (d mappedPayload) WriteAt(b []byte, off int64) (int, error) {
	return d.access(b, off, true)
}

func (d mappedPayload) access(b []byte, off int64, write bool) (int, error) {
	var done int
	index := d.manifest.extentAt(off)
	for len(b) != 0 && index < len(d.manifest.extents) {
		file := d.manifest.Files[d.manifest.extents[index]]
		if off < file.Offset {
			break
		}
		part := b[:min(int64(len(b)), file.Offset+file.Size-off)]
		if file.Pad {
			if write && len(bytes.Trim(part, "\x00")) != 0 {
				return done, errors.New("torrent padding contains nonzero bytes")
			}
			if !write {
				clear(part)
			}
			done += len(part)
		} else {
			n, err := d.accessFile(file, part, off-file.Offset, write)
			done += n
			if err != nil {
				return done, err
			}
		}
		b = b[len(part):]
		off += int64(len(part))
		index++
	}
	if len(b) == 0 {
		return done, nil
	}
	if write {
		return done, io.ErrShortWrite
	}
	return done, io.EOF
}
