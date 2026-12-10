package manager

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/amemiya02/nimget/internal/download"
)

// Brute-force reference oracles kept in tests to cross-check reservationView.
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

func TestReservationViewMatchesBruteForce(t *testing.T) {
	base := t.TempDir()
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

	entries := []download.DestinationEntry{
		{ID: "t1", Destination: filepath.Join(realDir, "archive.zip")},
		{ID: "t2", Destination: filepath.Join(linkDir, "movie.mkv.part")},
		{ID: "t3", Destination: filepath.Join(realDir, "album")},
		{ID: "t4", Destination: filepath.Join(nestedDir, "deep.bin")},
		{ID: "t5", Destination: filepath.Join(otherDir, "doc.pdf")},
	}
	idx := newReservationIndex()
	idx.reset(entries)
	view := newReservationView(idx)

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
			got := view.owner(cand, exclude)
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
			got := view.dirBlocked(d, exclude)
			if got != want {
				t.Errorf("dirBlocked(%q, exclude=%q) = %v, want %v", d, exclude, got, want)
			}
		}
	}
}
