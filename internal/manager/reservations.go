package manager

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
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

type slotKey struct {
	fdir  string
	fstem string
	fext  string
}

type slotTracker struct {
	taken    map[int]int
	nextFree int
}

// ownerSet tracks one or more task IDs claiming the same folded destination
// without allocating a slice for the common single-owner case.
type ownerSet struct {
	first string
	more  []string
}

func (o ownerSet) add(id string) ownerSet {
	if o.first == "" {
		o.first = id
		return o
	}
	if o.first == id {
		return o
	}
	for _, existing := range o.more {
		if existing == id {
			return o
		}
	}
	o.more = append(o.more, id)
	return o
}

func (o ownerSet) remove(id string) (ownerSet, bool) {
	if o.first == id {
		if len(o.more) == 0 {
			return ownerSet{}, true
		}
		o.first = o.more[0]
		o.more = o.more[1:]
		return o, false
	}
	for i, existing := range o.more {
		if existing == id {
			o.more = append(o.more[:i], o.more[i+1:]...)
			break
		}
	}
	return o, o.first == ""
}

func (o ownerSet) anyExcept(excludeID string) string {
	if o.first != "" && o.first != excludeID {
		return o.first
	}
	for _, id := range o.more {
		if id != "" && id != excludeID {
			return id
		}
	}
	return ""
}

// parseNumberedBase splits "foo.bin" -> ("foo", ".bin", 0) and
// "foo (12).bin" -> ("foo", ".bin", 12) for O(1) lowest-free-slot lookup.
func parseNumberedBase(fbase string) (fstem, fext string, slot int) {
	fext = filepath.Ext(fbase)
	base := strings.TrimSuffix(fbase, fext)
	if len(base) >= 4 && base[len(base)-1] == ')' {
		if open := strings.LastIndex(base, " ("); open > 0 {
			numStr := base[open+2 : len(base)-1]
			if n, err := strconv.Atoi(numStr); err == nil && n > 0 && strconv.Itoa(n) == numStr {
				return base[:open], fext, n
			}
		}
	}
	return base, fext, 0
}

// reservationIndex indexes reserved download destinations by parent directory,
// folded basename, strict ancestor counts, and per-stem lowest-free-slot
// watermarks (Variant 2B) so collision checks run in O(1). Guarded by Manager.mu.
type reservationIndex struct {
	loaded         bool
	version        uint64
	byID           map[string]string
	rawDirOf       map[string]string              // folded parent dir -> original parent dir
	dirFiles       map[string]map[string]ownerSet // folded parent dir -> folded base -> task IDs
	ancestorCounts map[string]int                 // folded strict ancestor dir -> count of descendant reservations
	slots          map[slotKey]*slotTracker       // (fdir, fstem, fext) -> occupied numbered slots & lowest-free watermark
}

func newReservationIndex() *reservationIndex {
	return &reservationIndex{
		byID:           make(map[string]string),
		rawDirOf:       make(map[string]string),
		dirFiles:       make(map[string]map[string]ownerSet),
		ancestorCounts: make(map[string]int),
		slots:          make(map[slotKey]*slotTracker),
	}
}

func (idx *reservationIndex) reset(entries []download.DestinationEntry) {
	clear(idx.byID)
	clear(idx.rawDirOf)
	clear(idx.dirFiles)
	clear(idx.ancestorCounts)
	clear(idx.slots)
	for _, e := range entries {
		if e.Destination != "" {
			idx.set(e.ID, e.Destination)
		}
	}
}

func (idx *reservationIndex) addAncestors(dir string, delta int) {
	for p := dir; ; {
		fp := foldCase(p)
		if next := idx.ancestorCounts[fp] + delta; next <= 0 {
			delete(idx.ancestorCounts, fp)
		} else {
			idx.ancestorCounts[fp] = next
		}
		parent := filepath.Dir(p)
		if parent == p {
			return
		}
		p = parent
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
		files = make(map[string]ownerSet)
		idx.dirFiles[fdir] = files
	}
	files[fbase] = files[fbase].add(id)
	idx.addAncestors(dir, 1)

	fstem, fext, slot := parseNumberedBase(fbase)
	key := slotKey{fdir, fstem, fext}
	tr := idx.slots[key]
	if tr == nil {
		tr = &slotTracker{taken: make(map[int]int)}
		idx.slots[key] = tr
	}
	tr.taken[slot]++
	for tr.taken[tr.nextFree] > 0 {
		tr.nextFree++
	}
}

func (idx *reservationIndex) remove(id string) {
	prev, ok := idx.byID[id]
	if !ok {
		return
	}
	delete(idx.byID, id)
	dir := filepath.Dir(prev)
	fdir := foldCase(dir)
	fbase := foldCase(filepath.Base(prev))
	if files := idx.dirFiles[fdir]; files != nil {
		if cur, ok := files[fbase]; ok {
			next, empty := cur.remove(id)
			if empty {
				delete(files, fbase)
			} else {
				files[fbase] = next
			}
		}
		if len(files) == 0 {
			delete(idx.dirFiles, fdir)
			delete(idx.rawDirOf, fdir)
		}
	}
	idx.addAncestors(dir, -1)

	fstem, fext, slot := parseNumberedBase(fbase)
	key := slotKey{fdir, fstem, fext}
	if tr := idx.slots[key]; tr != nil {
		if tr.taken[slot] <= 1 {
			delete(tr.taken, slot)
			if slot < tr.nextFree {
				tr.nextFree = slot
			}
		} else {
			tr.taken[slot]--
		}
		if len(tr.taken) == 0 {
			delete(idx.slots, key)
		}
	}
}

// reservationView resolves each unique parent directory's symlinks once for
// the duration of one Add or destination-reservation call.
type reservationView struct {
	idx                  *reservationIndex
	realDirOf            map[string]string   // folded raw parent dir -> resolved real parent dir
	byRealDir            map[string][]string // folded resolved real parent dir -> list of folded raw parent dirs
	resolvedAncestorDirs map[string][]string // folded strict resolved ancestor -> list of folded raw parent dirs below/at it
	dirCache             map[string]string   // candidate raw dir -> resolved real dir
}

func newReservationView(idx *reservationIndex) *reservationView {
	n := len(idx.rawDirOf)
	v := &reservationView{
		idx:                  idx,
		realDirOf:            make(map[string]string, n),
		byRealDir:            make(map[string][]string, n),
		resolvedAncestorDirs: make(map[string][]string, n),
		dirCache:             make(map[string]string, n+1),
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
		for p := realDir; ; {
			fp := foldCase(p)
			v.resolvedAncestorDirs[fp] = append(v.resolvedAncestorDirs[fp], fdir)
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
		}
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

func clashInDir(files map[string]ownerSet, fbase, excludeID string) string {
	if len(files) == 0 {
		return ""
	}
	if id := files[fbase].anyExcept(excludeID); id != "" {
		return id
	}
	for _, suffix := range helperSuffixes {
		if id := files[fbase+suffix].anyExcept(excludeID); id != "" {
			return id
		}
		if trimmed, ok := strings.CutSuffix(fbase, suffix); ok {
			if id := files[trimmed].anyExcept(excludeID); id != "" {
				return id
			}
		}
	}
	return ""
}

func (v *reservationView) descendantOwner(fcand, fcandRes, excludeID string) string {
	if v.idx.ancestorCounts[fcand] > 0 {
		for fdir, files := range v.idx.dirFiles {
			rawDir := v.idx.rawDirOf[fdir]
			if samePath(fcand, rawDir) || within(fcand, rawDir) {
				for _, owners := range files {
					if id := owners.anyExcept(excludeID); id != "" {
						return id
					}
				}
			}
		}
	}
	if fdirs := v.resolvedAncestorDirs[fcandRes]; len(fdirs) > 0 {
		for _, fdir := range fdirs {
			for _, owners := range v.idx.dirFiles[fdir] {
				if id := owners.anyExcept(excludeID); id != "" {
					return id
				}
			}
		}
	}
	return ""
}

// owner returns the ID of an existing reservation that clashes with candidate
// (ignoring excludeID), matching reservationsClash semantics exactly in O(1).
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
	if id := v.rawAncestorOwner(candDir, excludeID); id != "" {
		return id
	}

	// 4. An existing reservation is a strict ancestor of candidate (resolved).
	if id := v.resolvedAncestorOwner(candRealDir, excludeID); id != "" {
		return id
	}

	// 5. Candidate is a strict ancestor of an existing reservation (O(1) fast path).
	return v.descendantOwner(foldCase(candidate), foldCase(candRes), excludeID)
}

func (v *reservationView) rawAncestorOwner(dir, excludeID string) string {
	for p := dir; ; {
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		if id := v.idx.dirFiles[foldCase(parent)][foldCase(filepath.Base(p))].anyExcept(excludeID); id != "" {
			return id
		}
		p = parent
	}
}

func (v *reservationView) resolvedAncestorOwner(dir, excludeID string) string {
	for p := dir; ; {
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		fbase := foldCase(filepath.Base(p))
		for _, fdir := range v.byRealDir[foldCase(parent)] {
			if id := v.idx.dirFiles[fdir][fbase].anyExcept(excludeID); id != "" {
				return id
			}
		}
		p = parent
	}
}

// dirBlocked reports whether dir equals or lies inside any existing resolved
// reservation (ignoring excludeID).
func (v *reservationView) dirBlocked(dir, excludeID string) bool {
	if dir == "" || len(v.idx.dirFiles) == 0 {
		return false
	}
	return v.resolvedAncestorOwner(filepath.Clean(dir), excludeID) != ""
}

// freeName finds the lowest free numbered candidate in dir using the O(1)
// lowest-free-slot watermark when excludeID == "" (plus ReadDir snapshot
// fallback when multiple unmanaged files collide on disk).
func (v *reservationView) freeName(dir, name, excludeID string) (string, error) {
	cleanDir := filepath.Clean(dir)
	fCandDir := foldCase(cleanDir)
	candRealDir := v.resolveDir(cleanDir)
	fCandRealDir := foldCase(candRealDir)

	// If an existing reservation is already an ancestor of dir, no candidate inside dir is free.
	if v.rawAncestorOwner(cleanDir, excludeID) != "" || v.resolvedAncestorOwner(candRealDir, excludeID) != "" {
		return "", fmt.Errorf("no free file name for %s in %s", name, dir)
	}

	rawFiles := v.idx.dirFiles[fCandDir]
	realDirs := v.byRealDir[fCandRealDir]
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	start := 0
	// Only jump via the watermark when excludeID == "" (otherwise excludeID might own a slot < nextFree).
	if excludeID == "" && len(rawFiles) > 0 {
		if tr := v.idx.slots[slotKey{fCandDir, foldCase(stem), foldCase(ext)}]; tr != nil {
			start = tr.nextFree
		}
	}

	var diskSet map[string]struct{}
	diskHits := 0
	for i := start; i < 1000000; i++ {
		candidate := name
		if i > 0 {
			candidate = stem + " (" + strconv.Itoa(i) + ")" + ext
		}
		fbase := foldCase(candidate)
		if clashInDir(rawFiles, fbase, excludeID) != "" {
			continue
		}
		blocked := false
		for _, fdir := range realDirs {
			if clashInDir(v.idx.dirFiles[fdir], fbase, excludeID) != "" {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		dest := filepath.Join(cleanDir, candidate)
		if v.descendantOwner(foldCase(dest), foldCase(filepath.Join(candRealDir, candidate)), excludeID) != "" {
			continue
		}
		if diskSet != nil {
			if _, ok := diskSet[fbase]; ok {
				continue
			}
			helperBusy := false
			for _, suffix := range helperSuffixes {
				if _, ok := diskSet[fbase+suffix]; ok {
					helperBusy = true
					break
				}
			}
			if !helperBusy {
				return dest, nil
			}
			continue
		}
		free := true
		if _, err := os.Lstat(dest); err == nil {
			free = false
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("check destination: %w", err)
		}
		if free {
			for _, suffix := range helperSuffixes {
				if _, err := os.Lstat(dest + suffix); err == nil {
					free = false
					break
				} else if !errors.Is(err, fs.ErrNotExist) {
					return "", fmt.Errorf("check destination: %w", err)
				}
			}
		}
		if free {
			return dest, nil
		}
		diskHits++
		if diskHits == 4 {
			if entries, err := os.ReadDir(cleanDir); err == nil {
				diskSet = make(map[string]struct{}, len(entries))
				for _, e := range entries {
					diskSet[foldCase(e.Name())] = struct{}{}
				}
			}
		}
	}
	return "", fmt.Errorf("no free file name for %s in %s", name, dir)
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

// syncReservationLocked applies an in-place reservation update when no external
// mutation happened concurrently. The caller holds m.mu.
func (m *Manager) syncReservationLocked(apply func()) {
	ds, ok := m.repo.(destinationStore)
	if !ok || !m.reservations.loaded {
		return
	}
	if ds.DestinationVersion() == m.reservations.version+1 {
		apply()
		m.reservations.version++
	}
}

func (m *Manager) noteDestinationLocked(id, dest string) {
	m.syncReservationLocked(func() { m.reservations.set(id, dest) })
}

func (m *Manager) noteDestinationDeletedLocked(id string) {
	m.syncReservationLocked(func() { m.reservations.remove(id) })
}
