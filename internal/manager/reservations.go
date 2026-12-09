package manager

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/amemiya02/nimget/internal/download"
)

type destinationStore interface {
	DestinationVersion() uint64
	ListDestinations(context.Context) ([]download.DestinationEntry, error)
}

type statusListStore interface {
	ListByStatus(context.Context, download.Status) ([]download.Item, error)
}

type activeMagnetStore interface {
	ListActiveMagnets(context.Context) ([]download.Item, error)
}

type publicListStore interface {
	ListPublic(context.Context) ([]download.Item, error)
}

type batchGetStore interface {
	GetPublicMany(context.Context, []string) ([]download.Item, error)
}

// reservationIndex indexes reserved download destinations by parent directory
// and folded basename so collision checks avoid O(N) EvalSymlinks scans.
// Guarded by Manager.mu.
type reservationIndex struct {
	loaded   bool
	version  uint64
	byID     map[string]string
	rawDirOf map[string]string            // folded parent dir -> original parent dir
	dirFiles map[string]map[string]string // folded parent dir -> folded base -> task ID
}

func newReservationIndex() *reservationIndex {
	return &reservationIndex{
		byID:     make(map[string]string),
		rawDirOf: make(map[string]string),
		dirFiles: make(map[string]map[string]string),
	}
}

func (idx *reservationIndex) reset(entries []download.DestinationEntry) {
	clear(idx.byID)
	clear(idx.rawDirOf)
	clear(idx.dirFiles)
	for _, e := range entries {
		if e.Destination != "" {
			idx.set(e.ID, e.Destination)
		}
	}
}

func (idx *reservationIndex) set(id, dest string) {
	if prev, ok := idx.byID[id]; ok {
		if prev == dest {
			return
		}
		idx.remove(id)
	}
	if dest == "" {
		return
	}
	dest = filepath.Clean(dest)
	dir := filepath.Dir(dest)
	fdir := foldCase(dir)
	fbase := foldCase(filepath.Base(dest))
	idx.byID[id] = dest
	if _, ok := idx.rawDirOf[fdir]; !ok {
		idx.rawDirOf[fdir] = dir
	}
	files := idx.dirFiles[fdir]
	if files == nil {
		files = make(map[string]string)
		idx.dirFiles[fdir] = files
	}
	files[fbase] = id
}

func (idx *reservationIndex) remove(id string) {
	prev, ok := idx.byID[id]
	if !ok {
		return
	}
	delete(idx.byID, id)
	fdir := foldCase(filepath.Dir(prev))
	fbase := foldCase(filepath.Base(prev))
	if files := idx.dirFiles[fdir]; files != nil {
		if files[fbase] == id {
			delete(files, fbase)
		}
		if len(files) == 0 {
			delete(idx.dirFiles, fdir)
			delete(idx.rawDirOf, fdir)
		}
	}
}

// reservationView resolves each unique parent directory's symlinks once for
// the duration of one Add or destination-reservation call.
type reservationView struct {
	idx       *reservationIndex
	realDirOf map[string]string   // folded raw parent dir -> resolved real parent dir
	byRealDir map[string][]string // folded resolved real parent dir -> list of folded raw parent dirs
	dirCache  map[string]string   // candidate raw dir -> resolved real dir
}

func newReservationView(idx *reservationIndex) *reservationView {
	n := len(idx.rawDirOf)
	v := &reservationView{
		idx:       idx,
		realDirOf: make(map[string]string, n),
		byRealDir: make(map[string][]string, n),
		dirCache:  make(map[string]string, n+1),
	}
	for fdir, rawDir := range idx.rawDirOf {
		realDir := rawDir
		if resolved, err := resolveExisting(rawDir); err == nil {
			realDir = resolved
		}
		v.realDirOf[fdir] = realDir
		v.dirCache[rawDir] = realDir
		freal := foldCase(realDir)
		v.byRealDir[freal] = append(v.byRealDir[freal], fdir)
	}
	return v
}

func (v *reservationView) resolveDir(rawDir string) string {
	if realDir, ok := v.dirCache[rawDir]; ok {
		return realDir
	}
	realDir := rawDir
	if resolved, err := resolveExisting(rawDir); err == nil {
		realDir = resolved
	}
	v.dirCache[rawDir] = realDir
	return realDir
}

func clashInDir(files map[string]string, fbase, excludeID string) string {
	if len(files) == 0 {
		return ""
	}
	if id := files[fbase]; id != "" && id != excludeID {
		return id
	}
	for _, suffix := range helperSuffixes {
		if id := files[fbase+suffix]; id != "" && id != excludeID {
			return id
		}
		if trimmed, ok := strings.CutSuffix(fbase, suffix); ok {
			if id := files[trimmed]; id != "" && id != excludeID {
				return id
			}
		}
	}
	return ""
}

// owner returns the ID of an existing reservation that clashes with candidate
// (ignoring excludeID), matching reservationsClash semantics exactly.
func (v *reservationView) owner(candidate, excludeID string) string {
	if candidate == "" || len(v.idx.dirFiles) == 0 {
		return ""
	}
	candidate = filepath.Clean(candidate)
	candDir := filepath.Dir(candidate)
	candBase := filepath.Base(candidate)
	fCandDir := foldCase(candDir)
	fCandBase := foldCase(candBase)

	// 1. Direct or helper-suffix clash on raw path.
	if id := clashInDir(v.idx.dirFiles[fCandDir], fCandBase, excludeID); id != "" {
		return id
	}

	// 2. Direct or helper-suffix clash on symlink-resolved path.
	candRealDir := v.resolveDir(candDir)
	candRes := filepath.Join(candRealDir, candBase)
	fCandRealDir := foldCase(candRealDir)
	for _, fdir := range v.byRealDir[fCandRealDir] {
		if id := clashInDir(v.idx.dirFiles[fdir], fCandBase, excludeID); id != "" {
			return id
		}
	}

	// 3. An existing reservation is a strict ancestor of candidate (raw).
	for p := candDir; ; {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		if id := v.idx.dirFiles[foldCase(parent)][foldCase(filepath.Base(p))]; id != "" && id != excludeID {
			return id
		}
		p = parent
	}

	// 4. An existing reservation is a strict ancestor of candidate (resolved).
	for p := candRealDir; ; {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		fbase := foldCase(filepath.Base(p))
		for _, fdir := range v.byRealDir[foldCase(parent)] {
			if id := v.idx.dirFiles[fdir][fbase]; id != "" && id != excludeID {
				return id
			}
		}
		p = parent
	}

	// 5. Candidate is a strict ancestor of an existing reservation (raw or resolved).
	for fdir, files := range v.idx.dirFiles {
		rawDir := v.idx.rawDirOf[fdir]
		realDir := v.realDirOf[fdir]
		if samePath(candidate, rawDir) || within(candidate, rawDir) ||
			samePath(candRes, realDir) || within(candRes, realDir) {
			for _, id := range files {
				if id != excludeID {
					return id
				}
			}
		}
	}
	return ""
}

// dirBlocked reports whether dir equals or lies inside any existing resolved
// reservation (ignoring excludeID).
func (v *reservationView) dirBlocked(dir, excludeID string) bool {
	if dir == "" || len(v.idx.dirFiles) == 0 {
		return false
	}
	for p := filepath.Clean(dir); ; {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		fbase := foldCase(filepath.Base(p))
		for _, fdir := range v.byRealDir[foldCase(parent)] {
			if id := v.idx.dirFiles[fdir][fbase]; id != "" && id != excludeID {
				return true
			}
		}
		p = parent
	}
	return false
}

// reservationViewLocked returns a view synchronized with the repository.
// The caller holds m.mu.
func (m *Manager) reservationViewLocked(ctx context.Context) (*reservationView, error) {
	if ds, ok := m.repo.(destinationStore); ok {
		v := ds.DestinationVersion()
		if !m.reservations.loaded || m.reservations.version != v {
			entries, err := ds.ListDestinations(ctx)
			if err != nil {
				return nil, err
			}
			m.reservations.reset(entries)
			m.reservations.version = v
			m.reservations.loaded = true
		}
		return newReservationView(m.reservations), nil
	}
	items, err := m.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	idx := newReservationIndex()
	for _, item := range items {
		if item.Destination != "" {
			idx.set(item.ID, item.Destination)
		}
	}
	return newReservationView(idx), nil
}

// noteDestinationAdded updates the cached index in place when no external
// mutation happened concurrently. The caller holds m.mu.
func (m *Manager) noteDestinationLocked(id, dest string) {
	ds, ok := m.repo.(destinationStore)
	if !ok || !m.reservations.loaded {
		return
	}
	if ds.DestinationVersion() == m.reservations.version+1 {
		m.reservations.set(id, dest)
		m.reservations.version++
	}
}

func (m *Manager) noteDestinationDeletedLocked(id string) {
	ds, ok := m.repo.(destinationStore)
	if !ok || !m.reservations.loaded {
		return
	}
	if ds.DestinationVersion() == m.reservations.version+1 {
		m.reservations.remove(id)
		m.reservations.version++
	}
}
