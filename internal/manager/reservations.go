package manager

import (
	"path/filepath"
	"slices"
	"strings"
)

// reservations records which download owns each destination path, so that two
// downloads never share an output, its helper files, or a folder inside it.
// Every path is indexed as written and with its parent's symlinks resolved.
type reservations struct {
	owners map[string][]string  // folded path -> download IDs
	paths  map[string][2]string // download ID -> its folded raw and resolved path
}

func newReservations() *reservations {
	return &reservations{owners: make(map[string][]string), paths: make(map[string][2]string)}
}

// resolveDir follows the symlinks in dir; an unresolvable one stands for itself.
func resolveDir(dir string) string {
	if real, err := resolveExisting(dir); err == nil {
		return real
	}
	return dir
}

// resolveDirs is resolveDir with a memory, for one pass over many paths.
func resolveDirs() func(string) string {
	seen := make(map[string]string)
	return func(dir string) string {
		real, ok := seen[dir]
		if !ok {
			real = resolveDir(dir)
			seen[dir] = real
		}
		return real
	}
}

func (r *reservations) set(id, dest string, resolve func(string) string) {
	if dest == "" {
		r.remove(id)
		return
	}
	dest = filepath.Clean(dest)
	raw := foldCase(dest)
	if old, ok := r.paths[id]; ok && old[0] == raw {
		return
	}
	r.remove(id)
	own := [2]string{raw, foldCase(filepath.Join(resolve(filepath.Dir(dest)), filepath.Base(dest)))}
	r.paths[id] = own
	for _, path := range distinct(own) {
		r.owners[path] = append(r.owners[path], id)
	}
}

func (r *reservations) remove(id string) {
	own, ok := r.paths[id]
	if !ok {
		return
	}
	delete(r.paths, id)
	for _, path := range distinct(own) {
		ids := r.owners[path]
		if len(ids) == 1 {
			delete(r.owners, path)
			continue
		}
		at := slices.Index(ids, id)
		r.owners[path] = slices.Delete(ids, at, at+1)
	}
}

func distinct(own [2]string) []string {
	if own[0] == own[1] {
		return own[:1]
	}
	return own[:]
}

func (r *reservations) at(path, exclude string) string {
	for _, id := range r.owners[path] {
		if id != exclude {
			return id
		}
	}
	return ""
}

// around returns a download other than exclude that owns path or a folder
// containing it.
func (r *reservations) around(path, exclude string) string {
	for path = foldCase(filepath.Clean(path)); ; {
		if id := r.at(path, exclude); id != "" {
			return id
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}

// owner returns a download other than exclude whose output overlaps dest: the
// same path, one of its helper files, a folder around it or a file inside it.
// realDir is dest's folder with its symlinks resolved.
func (r *reservations) owner(dest, realDir, exclude string) string {
	own := [2]string{foldCase(filepath.Clean(dest)), foldCase(filepath.Join(realDir, filepath.Base(dest)))}
	for _, path := range distinct(own) {
		if id := r.around(path, exclude); id != "" {
			return id
		}
		for _, suffix := range helperSuffixes {
			if id := r.at(path+suffix, exclude); id != "" {
				return id
			}
			if output, ok := strings.CutSuffix(path, suffix); ok {
				if id := r.at(output, exclude); id != "" {
					return id
				}
			}
		}
	}
	// ponytail: a scan over all downloads, reached a few times per Add; index
	// the parent folders if queues grow far beyond 10,000 entries.
	inside := [2]string{own[0] + string(filepath.Separator), own[1] + string(filepath.Separator)}
	for id, other := range r.paths {
		if id != exclude && (strings.HasPrefix(other[0], inside[0]) || strings.HasPrefix(other[1], inside[1])) {
			return id
		}
	}
	return ""
}

// freeName picks a name in dir that neither a download nor a file on disk uses.
func (r *reservations) freeName(dir, name, exclude string) (string, error) {
	realDir := resolveDir(dir)
	return freeName(dir, name, func(dest string) bool { return r.owner(dest, realDir, exclude) != "" })
}
