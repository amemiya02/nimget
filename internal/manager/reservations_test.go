package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/settings"
	"github.com/amemiya02/nimget/internal/store"
)

const testMagnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"

// newStoreManager returns a manager with an SQLite store and one download
// root. It does not run yet.
func newStoreManager(t *testing.T) (m *Manager, root string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "nimget.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := settings.Default()
	s.Proxy = netproxy.Config{Mode: netproxy.ModeNone}
	m, err = New(db, propRunner{}, Options{Defaults: s, DownloadRoots: []string{root}, MagnetLoopbackOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	return m, root
}

// A magnet reserves its name before its files are staged and the name is
// stored. A change to the task in between must not free the name.
func TestMagnetKeepsItsNameWhilePreparing(t *testing.T) {
	m, root := newStoreManager(t)
	added, err := m.Add(t.Context(), download.Request{URL: testMagnet, Directory: root})
	if err != nil {
		t.Fatal(err)
	}
	reserved, _, err := m.reserveMagnet(t.Context(), m.tasks[added.ID], "movie.mkv", nil)
	if err != nil {
		t.Fatal(err)
	}
	high := download.PriorityHigh
	if err := m.Update(t.Context(), added.ID, download.Patch{Priority: &high}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(t.Context(), download.Request{URL: "https://a.test/movie.mkv", Destination: reserved.Destination}); err == nil {
		t.Fatalf("a second download may write to %s", reserved.Destination)
	}
}

// Whoever pauses a magnet may move or delete its files next, so it must have
// left the swarm by then.
func TestPauseWaitsForAMagnetToStop(t *testing.T) {
	m, root := newStoreManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	item, err := m.Add(t.Context(), download.Request{URL: testMagnet, Directory: root})
	if err != nil {
		t.Fatal(err)
	}
	job := func() *job {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.tasks[item.ID].job
	}
	for deadline := time.Now().Add(5 * time.Second); job() == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the magnet did not start")
		}
	}
	if err := m.Pause(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	if job() != nil {
		t.Fatal("Pause returned while the magnet was still running")
	}
}

// reservation is one reserved destination in these tests.
type reservation struct{ ID, Destination string }

// Brute-force reference oracles kept in tests to cross-check reservations.
func clashes(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	for _, suffix := range helperSuffixes {
		if samePath(a+suffix, b) || samePath(a, b+suffix) {
			return true
		}
	}
	return false
}

func reservationsClash(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	overlaps := func(a, b string) bool {
		return clashes(a, b) || within(a, b) || within(b, a)
	}
	return overlaps(a, b) || overlaps(reservationPath(a), reservationPath(b))
}

func reservationPath(path string) string {
	parent, err := resolveExisting(filepath.Dir(path))
	if err != nil {
		return path
	}
	return filepath.Join(parent, filepath.Base(path))
}

func TestReservationsMatchBruteForce(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(base, "real")
	nestedDir := filepath.Join(realDir, "nested")
	otherDir := filepath.Join(base, "other")
	for _, d := range []string{nestedDir, otherDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	entries := []reservation{
		{ID: "t1", Destination: filepath.Join(realDir, "archive.zip")},
		{ID: "t2", Destination: filepath.Join(linkDir, "movie.mkv.part")},
		{ID: "t3", Destination: filepath.Join(realDir, "album")},
		{ID: "t4", Destination: filepath.Join(nestedDir, "deep.bin")},
		{ID: "t5", Destination: filepath.Join(otherDir, "doc.pdf")},
	}
	reserved := newReservations()
	for _, e := range entries {
		reserved.set(e.ID, e.Destination, resolveDir)
	}

	candidates := []string{
		filepath.Join(realDir, "archive.zip"),
		filepath.Join(linkDir, "archive.zip"),
		filepath.Join(realDir, "archive.zip.part"),
		filepath.Join(linkDir, "archive.zip.part.meta"),
		filepath.Join(realDir, "archive.zip.lock"),
		filepath.Join(realDir, "ARCHIVE.ZIP"),
		filepath.Join(realDir, "movie.mkv"),
		filepath.Join(linkDir, "movie.mkv"),
		filepath.Join(realDir, "movie.mkv.part.meta"),
		filepath.Join(realDir, "album", "track1.mp3"),
		filepath.Join(linkDir, "album", "sub", "track1.mp3"),
		filepath.Join(realDir, "album2", "track1.mp3"),
		filepath.Join(realDir, "nested"),
		filepath.Join(linkDir, "nested"),
		realDir,
		linkDir,
		filepath.Join(otherDir, "fresh.bin"),
		filepath.Join(realDir, "future", "nonexistent", "file.bin"),
		filepath.Join(linkDir, "future", "nonexistent", "file.bin"),
	}

	for _, exclude := range []string{"", "t1", "t3", "t4"} {
		for _, cand := range candidates {
			want := ""
			for _, e := range entries {
				if e.ID != exclude && reservationsClash(e.Destination, cand) {
					want = e.ID
					break
				}
			}
			got := reserved.owner(cand, resolveDir(filepath.Dir(cand)), exclude)
			if (want != "") != (got != "") {
				t.Errorf("owner(%q, exclude=%q) = %q, brute force = %q", cand, exclude, got, want)
			}
		}
	}

	dirs := []string{
		realDir,
		filepath.Join(realDir, "album"),
		filepath.Join(realDir, "album", "disc1"),
		filepath.Join(realDir, "archive.zip"),
		filepath.Join(realDir, "archive.zip", "inside"),
		filepath.Join(realDir, "nested"),
		filepath.Join(otherDir, "fresh"),
	}
	for _, exclude := range []string{"", "t1", "t3"} {
		for _, d := range dirs {
			want := false
			for _, e := range entries {
				if e.ID == exclude {
					continue
				}
				reserved := reservationPath(e.Destination)
				if samePath(reserved, d) || within(reserved, d) {
					want = true
					break
				}
			}
			got := reserved.around(d, exclude) != ""
			if got != want {
				t.Errorf("around(%q, exclude=%q) = %v, want %v", d, exclude, got, want)
			}
		}
	}
}
