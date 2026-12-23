package manager

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/partialfile"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

func foldUnicodePath(s string) string {
	// ASCII fast path avoids Unicode normalization and case-folding allocations.
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(s)
	}
	return norm.NFC.String(cases.Fold().String(s))
}

func magnetDirectoryEntries(manifest magnet.Manifest) ([]download.MagnetEntry, error) {
	var entries []download.MagnetEntry
	known := make(map[string]download.MagnetEntry, len(manifest.Files))
	invalid := &download.MagnetError{Reason: download.FailureMagnetMetadataInvalid, Err: errors.New("torrent metadata contains unsafe or conflicting output paths")}
	for _, file := range manifest.Files {
		if file.Pad {
			continue
		}
		if len(file.Path) == 0 {
			return nil, invalid
		}
		for i, component := range file.Path {
			if !validMagnetComponent(component) {
				return nil, invalid
			}
			rel := strings.Join(file.Path[:i+1], "/")
			key := foldUnicodePath(rel)
			dir := i < len(file.Path)-1
			if existing, ok := known[key]; ok {
				if !dir || !existing.Directory || existing.Path != rel {
					return nil, invalid
				}
				continue
			}
			entry := download.MagnetEntry{Path: rel, Directory: dir}
			if !dir {
				entry.Size = file.Size
			}
			known[key] = entry
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func validMagnetComponent(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 || !utf8.ValidString(name) ||
		strings.ContainsAny(name, `/\<>:"|?*`) || strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return false
	}
	stem, _, _ := strings.Cut(name, ".")
	return !reservedWindowsName(strings.TrimSpace(stem)) && strings.IndexFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) < 0
}

func confineMagnetEntries(destination string, entries []download.MagnetEntry) error {
	// The save directory is already checked and the validated manifest has
	// no links or traversal. Check the paths the move would actually create.
	// An occupant at the final leaf is foreign and handled by publication.
	for _, resolved := range resolvedAutostartDirs() {
		if !samePath(destination, resolved) && !within(destination, resolved) {
			continue
		}
		for _, entry := range entries {
			candidate := filepath.Join(destination, filepath.FromSlash(entry.Path))
			if samePath(resolved, candidate) || within(resolved, candidate) {
				return &download.MagnetError{Reason: download.FailureMagnetMetadataInvalid, Err: errors.New("a torrent file would be saved in an autostart location")}
			}
		}
	}
	return nil
}

// magnetTree owns rooted access to a multi-file torrent directory and caches
// verified subdirectory *os.Root handles so repeated opens avoid
// re-opening every ancestor directory from the root.
type magnetTree struct {
	root    *os.Root
	entries map[string]download.MagnetEntry
	mu      sync.Mutex
	dirs    map[string]*os.Root
}

func newMagnetTree(root *os.Root, entries []download.MagnetEntry) *magnetTree {
	tree := &magnetTree{
		root:    root,
		entries: make(map[string]download.MagnetEntry, len(entries)),
		dirs:    map[string]*os.Root{"": root},
	}
	for _, entry := range entries {
		tree.entries[entry.Path] = entry
	}
	return tree
}

// Close closes all cached subdirectory handles and the tree root.
func (t *magnetTree) Close() error {
	t.mu.Lock()
	var errs []error
	for k, r := range t.dirs {
		if k != "" {
			errs = append(errs, r.Close())
		}
	}
	clear(t.dirs)
	root := t.root
	t.root = nil
	t.mu.Unlock()
	if root != nil {
		errs = append(errs, root.Close())
	}
	return errors.Join(errs...)
}

// evictDir closes a cached subdirectory handle before removing the directory.
func (t *magnetTree) evictDir(rel string) {
	if rel == "" {
		return
	}
	t.mu.Lock()
	r := t.dirs[rel]
	delete(t.dirs, rel)
	t.mu.Unlock()
	if r != nil {
		_ = r.Close()
	}
}

func (t *magnetTree) dirRoot(rel string) (*os.Root, error) {
	t.mu.Lock()
	if r, ok := t.dirs[rel]; ok {
		t.mu.Unlock()
		return r, nil
	}
	t.mu.Unlock()

	entry := t.entries[rel]
	if !entry.Directory || entry.ID == "" {
		return nil, errors.New("download directory ownership is unavailable")
	}
	parentRel, leaf := path.Split(rel)
	parentRel = strings.TrimSuffix(parentRel, "/")
	parent, err := t.dirRoot(parentRel)
	if err != nil {
		return nil, err
	}
	child, actual, err := partialfile.OpenRootedDirectory(parent, leaf)
	if err != nil {
		return nil, err
	}
	if actual.ID != entry.ID {
		_ = child.Close()
		return nil, errors.New("an owned download directory was replaced")
	}
	t.mu.Lock()
	if t.root == nil {
		t.mu.Unlock()
		_ = child.Close()
		return nil, os.ErrClosed
	}
	if existing, ok := t.dirs[rel]; ok {
		t.mu.Unlock()
		_ = child.Close()
		return existing, nil
	}
	t.dirs[rel] = child
	t.mu.Unlock()
	return child, nil
}

// visit pins each ancestor while opening its child relative to its verified handle.
func (t *magnetTree) visit(rel string, fn func(*os.Root, string) error) error {
	parent, leaf := path.Split(rel)
	parent = strings.TrimSuffix(parent, "/")
	root, err := t.dirRoot(parent)
	if err != nil {
		return err
	}
	return fn(root, leaf)
}

func (t *magnetTree) openFile(rel string, writable bool) (*os.File, error) {
	parent, leaf := path.Split(rel)
	parent = strings.TrimSuffix(parent, "/")
	root, err := t.dirRoot(parent)
	if err != nil {
		return nil, err
	}
	return t.openLeaf(root, leaf, t.entries[rel], writable)
}

func (t *magnetTree) openLeaf(parent *os.Root, leaf string, entry download.MagnetEntry, writable bool) (*os.File, error) {
	file, actual, err := partialfile.OpenRooted(parent, leaf, writable, false)
	if err != nil {
		return nil, err
	}
	if entry.Directory || actual.ID != entry.ID {
		file.Close()
		return nil, errors.New("an owned download file was replaced")
	}
	return file, nil
}

// missing measures how much disk space the files lack.
func (t *magnetTree) missing() (bytes int64, err error) {
	for rel, entry := range t.entries {
		if entry.Size == 0 {
			continue
		}
		file, err := t.openFile(rel, false)
		if err != nil {
			return 0, err
		}
		bytes += diskspace.Missing(file, entry.Size)
		_ = file.Close()
	}
	return bytes, nil
}

// create makes the folders and files, and tells space what each file got.
func (t *magnetTree) create(entries []download.MagnetEntry, space *magnetSpace) error {
	roots := map[string]*os.Root{"": t.root}
	opened := make([]*os.Root, 0)
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for i, entry := range entries {
		parentKey, leaf := path.Split(entry.Path)
		parentKey = strings.TrimSuffix(parentKey, "/")
		parent := roots[parentKey]
		if parent == nil {
			return errors.New("download directory ownership is unavailable")
		}
		if entry.Directory {
			if err := parent.Mkdir(leaf, 0o700); err != nil {
				return err
			}
			child, actual, err := partialfile.OpenRootedDirectory(parent, leaf)
			if err != nil {
				return err
			}
			if !actual.Directory || actual.ID == "" {
				_ = child.Close()
				return errors.New("could not identify a staged directory")
			}
			roots[entry.Path] = child
			opened = append(opened, child)
			entry.ID = actual.ID
			entries[i], t.entries[entry.Path] = entry, entry
		} else {
			file, actual, err := partialfile.OpenRooted(parent, leaf, true, true)
			if err != nil {
				return err
			}
			entry.ID = actual.ID
			entries[i], t.entries[entry.Path] = entry, entry // a failure must find it again
			err = diskspace.Allocate(file, entry.Size)
			space.missing.Add(diskspace.Missing(file, entry.Size) - entry.Size)
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
		}
	}
	for i := len(opened) - 1; i >= 0; i-- {
		if err := partialfile.SyncRoot(opened[i]); err != nil {
			return err
		}
	}
	return partialfile.SyncRoot(t.root)
}

func (t *magnetTree) sync(entries []download.MagnetEntry) error {
	byParent := make(map[string][]download.MagnetEntry)
	for _, entry := range entries {
		if !entry.Directory {
			continue
		}
		parentKey, _ := path.Split(entry.Path)
		parentKey = strings.TrimSuffix(parentKey, "/")
		byParent[parentKey] = append(byParent[parentKey], entry)
	}
	var walk func(root *os.Root, dirKey string) error
	walk = func(root *os.Root, dirKey string) error {
		for _, entry := range byParent[dirKey] {
			_, leaf := path.Split(entry.Path)
			if entry.ID == "" {
				return errors.New("download directory ownership is unavailable")
			}
			child, actual, err := partialfile.OpenRootedDirectory(root, leaf)
			if err != nil {
				return err
			}
			if actual.ID != entry.ID {
				_ = child.Close()
				return errors.New("an owned download directory was replaced")
			}
			err = walk(child, entry.Path)
			_ = child.Close()
			if err != nil {
				return err
			}
		}
		return partialfile.SyncRoot(root)
	}
	return walk(t.root, "")
}
