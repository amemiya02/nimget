package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/diskspace"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/testfixture"
)

func TestFullDiskRefusesANewDownload(t *testing.T) {
	data := randomData(t, 1<<20)
	for name, srv := range map[string]*fileServer{
		"ranged": {data: data, etag: `"v1"`},
		"single": {data: data, etag: `"v1"`, noRanges: true},
	} {
		t.Run(name, func(t *testing.T) {
			server := srv.start(t)
			dir := t.TempDir()
			dest := filepath.Join(dir, "out.bin")
			free := testfixture.FillDisk(t, dir)
			if err := run(t, testConfig(), server.URL, dest); !errors.Is(err, download.ErrDiskSpace) {
				t.Fatalf("download on a full disk = %v; want ErrDiskSpace", err)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
				t.Fatalf("a refused download left %v behind (%v)", left, err)
			}
			free()
			if err := run(t, testConfig(), server.URL, dest); err != nil {
				t.Fatal(err)
			}
			requireFile(t, dest, data)
		})
	}
}

func TestFullDiskKeepsSavedBytes(t *testing.T) {
	data := randomData(t, 8<<20)
	srv := &fileServer{data: data, etag: `"v1"`, piece: 64 << 10, pause: 2 * time.Millisecond}
	server := srv.start(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.bin")
	if err := cancelAfter(t, testConfig(), srv, server.URL, dest, 3<<20); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	before, err := readCheckpoint(dest + ".part.meta")
	if err != nil {
		t.Fatal(err)
	}
	free := testfixture.FillDisk(t, dir)
	if part, err := os.Open(dest + ".part"); err != nil {
		t.Fatal(err)
	} else {
		missing := diskspace.Missing(part, int64(len(data)))
		_ = part.Close()
		if missing == 0 {
			// This file system gave the file all its space at the start.
			if err := run(t, testConfig(), server.URL, dest); err != nil {
				t.Fatalf("resume that needs no more space: %v", err)
			}
			requireFile(t, dest, data)
			return
		}
	}
	if err := run(t, testConfig(), server.URL, dest); !errors.Is(err, download.ErrDiskSpace) {
		t.Fatalf("resume on a full disk = %v; want ErrDiskSpace", err)
	}
	after, err := readCheckpoint(dest + ".part.meta")
	if err != nil || totalSize(after.Remaining) != totalSize(before.Remaining) {
		t.Fatalf("a refused resume changed the saved state: %+v, %v", after, err)
	}
	free()
	if err := run(t, testConfig(), server.URL, dest); err != nil {
		t.Fatal(err)
	}
	requireFile(t, dest, data)
}

// A stream that starts over needs all of its space again.
func TestStartOverForgetsSavedBytes(t *testing.T) {
	e, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(t.TempDir(), "out.bin.part")
	j := &job{engine: e, part: part, meta: part + ".meta", progress: &progressReporter{}}
	j.progress.completed.Store(5)
	if err := j.startOver(); err != nil || j.progress.completed.Load() != 0 {
		t.Fatalf("%d bytes still count as saved, %v", j.progress.completed.Load(), err)
	}
}
