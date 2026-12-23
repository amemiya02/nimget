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
	// children counts the owned paths and the folders with children in a folder.
	children map[string]int
}

func newReservations() *reservations {
	return &reservations{owners: make(map[string][]string), paths: make(map[string][2]string), children: make(map[string]int)}
}

func (r *reservations) set(id, dest string, f *folders) {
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
	own := [2]string{raw, foldCase(filepath.Join(f.orSelf(filepath.Dir(dest)), filepath.Base(dest)))}
	r.paths[id] = own
	for _, path := range distinct(own) {
		r.owners[path] = append(r.owners[path], id)
		if len(r.owners[path]) == 1 {
			r.count(path, 1)
		}
	}
}

// count adds path to the children of its folder, or takes it out, and does the
// same for every folder above that gains its first child or loses its last.
func (r *reservations) count(path string, change int) {
	for {
		dir := filepath.Dir(path)
		if dir == path {
			return
		}
		before := r.children[dir]
		if after := before + change; after != 0 {
			r.children[dir] = after
			if before != 0 {
				return
			}
		} else {
			delete(r.children, dir)
		}
		path = dir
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
			r.count(path, -1)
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
	if r.children[own[0]] == 0 && r.children[own[1]] == 0 {
		return ""
	}
	inside := [2]string{own[0] + string(filepath.Separator), own[1] + string(filepath.Separator)}
	for id, other := range r.paths {
		if id != exclude && (strings.HasPrefix(other[0], inside[0]) || strings.HasPrefix(other[1], inside[1])) {
			return id
		}
	}
	return ""
}

// freeName picks a name in dir that neither a download nor a file on disk uses.
// realDir is dir with its symlinks resolved.
func (r *reservations) freeName(dir, realDir, name, exclude string) (string, error) {
	return freeName(dir, name, func(dest string) bool { return r.owner(dest, realDir, exclude) != "" })
}
