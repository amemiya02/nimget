package manager

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// folders resolves the symlinks in folders, each folder once, for the length of
// one command. A download's destination is checked anew when it starts.
type folders struct {
	mu   sync.Mutex // not held while a folder, perhaps on a slow share, is read
	real map[string]func() (string, error)
}

func (f *folders) resolve(dir string) (string, error) {
	f.mu.Lock()
	real := f.real[dir]
	if real == nil {
		if f.real == nil {
			f.real = make(map[string]func() (string, error))
		}
		real = sync.OnceValues(func() (string, error) { return resolveExisting(dir) })
		f.real[dir] = real
	}
	f.mu.Unlock()
	return real()
}

// orSelf is resolve, except that an unresolvable folder stands for itself.
func (f *folders) orSelf(dir string) string {
	if real, err := f.resolve(dir); err == nil {
		return real
	}
	return dir
}

// file resolves the path of a file that usually does not exist yet.
func (f *folders) file(path string) (string, error) {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return resolveExisting(path)
	}
	dir, err := f.resolve(filepath.Dir(path))
	return filepath.Join(dir, filepath.Base(path)), err
}

// resolveRoots returns the absolute, symlink-resolved download roots.
func (f *folders) resolveRoots(roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, errors.New("at least one download root is required")
	}
	resolved := make([]string, 0, len(roots))
	for _, root := range roots {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("resolve download root %q: %w", root, err)
		}
		real, err := f.resolve(abs)
		if err != nil {
			return nil, fmt.Errorf("resolve download root %q: %w", root, err)
		}
		resolved = append(resolved, real)
	}
	return resolved, nil
}

// confine validates that destination resolves, after following symlinks in
// its existing ancestors, to a file inside one of roots and outside known
// autostart locations. It returns the cleaned destination.
func (f *folders) confine(roots []string, destination string) (string, error) {
	if destination == "" {
		return "", errors.New("destination is required")
	}
	if !filepath.IsAbs(destination) {
		return "", errors.New("destination must be an absolute path")
	}
	destination = filepath.Clean(destination)
	if runtime.GOOS == "windows" {
		// Windows ignores trailing dots and spaces and treats ':' as an
		// alternate data stream, so "Startup." or "Startup::$DATA" would alias
		// a denied directory while comparing as a different name.
		for _, part := range strings.Split(destination[len(filepath.VolumeName(destination)):], `\`) {
			if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || strings.Contains(part, ":") {
				return "", fmt.Errorf("destination component %q is not allowed on Windows", part)
			}
		}
	}
	real, err := f.file(destination)
	if err != nil {
		return "", fmt.Errorf("resolve destination: %w", err)
	}
	inside := false
	for _, root := range roots {
		if within(root, real) {
			inside = true
			break
		}
	}
	if !inside {
		return "", fmt.Errorf("destination %s is outside the allowed download roots", destination)
	}
	if inAutostart(real) {
		return "", fmt.Errorf("destination %s is inside an autostart location", destination)
	}
	return destination, nil
}

type autostartCache struct {
	key  string
	dirs []string
}

var cachedAutostart atomic.Pointer[autostartCache]

func resolvedAutostartDirs() []string {
	home, _ := os.UserHomeDir()
	key := home + "\x00" + os.Getenv("APPDATA") + "\x00" + os.Getenv("ProgramData")
	if c := cachedAutostart.Load(); c != nil && c.key == key {
		return c.dirs
	}
	raw := autostartDirs()
	resolved := make([]string, 0, len(raw))
	for _, dir := range raw {
		if r, err := resolveExisting(dir); err == nil {
			resolved = append(resolved, r)
		}
	}
	cachedAutostart.Store(&autostartCache{key: key, dirs: resolved})
	return resolved
}

func inAutostart(path string) bool {
	for _, resolved := range resolvedAutostartDirs() {
		if samePath(resolved, path) || within(resolved, path) {
			return true
		}
	}
	return false
}

// resolveExisting follows symlinks in the longest existing prefix of path
// (including dangling symlinks) and re-appends the components that do not exist yet.
func resolveExisting(path string) (string, error) {
	return resolveExistingDepth(path, 0)
}

func resolveExistingDepth(path string, depth int) (string, error) {
	const maxSymlinkHops = 40
	if depth > maxSymlinkHops {
		return "", errors.New("too many symbolic link levels")
	}
	var missing []string
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			if len(missing) == 0 {
				return real, nil
			}
			parts := make([]string, 1+len(missing))
			parts[0] = real
			for i := range missing {
				parts[1+i] = missing[len(missing)-1-i]
			}
			return filepath.Join(parts...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// Detect dangling symlinks: EvalSymlinks returns ErrNotExist when a
		// symlink's target does not exist yet, so resolve the link target.
		if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			target, rerr := os.Readlink(path)
			if rerr != nil {
				return "", rerr
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(path), target)
			}
			target = filepath.Clean(target)
			for i := len(missing) - 1; i >= 0; i-- {
				target = filepath.Join(target, missing[i])
			}
			return resolveExistingDepth(target, depth+1)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		missing = append(missing, filepath.Base(path))
		path = parent
	}
}

// foldCase reflects the case-insensitive default file systems of macOS and
// Windows. ponytail: on a case-sensitive APFS volume this treats ~/downloads
// as inside ~/Downloads; both are the same user's siblings, and symlinks are
// already resolved, so it cannot reach an autostart location.
func foldCase(path string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// samePath reports whether two cleaned destinations name the same file.
func samePath(a, b string) bool {
	return foldCase(a) == foldCase(b)
}

// within reports whether path is strictly below dir.
func within(dir, path string) bool {
	dir, path = foldCase(dir), foldCase(path)
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// autostartDirs lists directories where a written file can run code at login.
// ponytail: a best-effort denylist; root confinement is the real control, so
// this only matters when a user configures a broad root such as $HOME.
func autostartDirs() []string {
	home, _ := os.UserHomeDir()
	var dirs []string
	switch runtime.GOOS {
	case "darwin":
		dirs = []string{"/Library/LaunchAgents", "/Library/LaunchDaemons", "/Library/StartupItems"}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "LaunchAgents"))
		}
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"))
		}
		if programData := os.Getenv("ProgramData"); programData != "" {
			dirs = append(dirs, filepath.Join(programData, "Microsoft", "Windows", "Start Menu", "Programs", "StartUp"))
		}
	default:
		dirs = []string{"/etc"}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".config", "autostart"), filepath.Join(home, ".config", "systemd"))
		}
	}
	return dirs
}
