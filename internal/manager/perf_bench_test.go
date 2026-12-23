package manager

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/secrets"
	"github.com/amemiya02/nimget/internal/settings"
	"github.com/amemiya02/nimget/internal/store"
)

type benchRunner struct{}

func (benchRunner) Inspect(context.Context, string, http.Header) (download.Remote, error) {
	return download.Remote{Filename: "download.bin", Size: 1 << 20}, nil
}

func (benchRunner) Download(ctx context.Context, _ download.Spec, _ func(download.Progress)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (benchRunner) Discard(download.Spec) error { return nil }

func openSeededManager(b *testing.B, count int, queued int) (*Manager, *store.SQLite, string) {
	b.Helper()
	ctx := context.Background()
	dir := b.TempDir()
	dbPath := filepath.Join(dir, "nimget.db")
	downloadRoot := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloadRoot, 0o755); err != nil {
		b.Fatal(err)
	}
	sealer, err := secrets.New(make([]byte, 32))
	if err != nil {
		b.Fatal(err)
	}
	db, err := store.Open(dbPath, sealer)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	prefs := settings.Default()
	prefs.MaxConcurrent = 4
	if err := db.SaveSettings(ctx, prefs); err != nil {
		b.Fatal(err)
	}
	created := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	for i := range count {
		id := fmt.Sprintf("task-%05d", i)
		status := download.StatusCompleted
		done := int64(16 << 20)
		if i < queued {
			status, done = download.StatusQueued, 0
		} else if i%10 == 0 {
			status, done = download.StatusPaused, 8<<20
		} else if i%10 == 1 {
			status, done = download.StatusFailed, 0
		}
		when := created.Add(time.Duration(i) * time.Second)
		if err := db.Create(ctx, download.Item{
			ID:          id,
			URL:         fmt.Sprintf("https://example.test/files/%s.zip", id),
			Destination: filepath.Join(downloadRoot, fmt.Sprintf("%s.zip", id)),
			Status:      status,
			Total:       16 << 20,
			Completed:   done,
			Headers:     map[string]string{"Cookie": "session=secret-token-value"},
			CreatedAt:   when,
			UpdatedAt:   when,
			Connections: 8,
		}); err != nil {
			b.Fatal(err)
		}
	}
	mgr, err := New(db, benchRunner{}, Options{DownloadRoots: []string{downloadRoot}})
	if err != nil {
		b.Fatal(err)
	}
	return mgr, db, downloadRoot
}

func BenchmarkManagerAddLargeQueue(b *testing.B) {
	mgr, _, root := openSeededManager(b, 2000, 0)
	ctx := context.Background()
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(root, fmt.Sprintf("added-%06d.bin", i))
		if _, err := mgr.Add(ctx, download.Request{
			URL:         fmt.Sprintf("https://example.test/new-%d.bin", i),
			Destination: dest,
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkManagerAddAll1000(b *testing.B) {
	reqs := make([]download.Request, 1000)
	for i := range reqs {
		reqs[i].URL = fmt.Sprintf("https://example.test/f-%d.bin", i)
	}
	for range b.N {
		b.StopTimer()
		mgr, _, _ := openSeededManager(b, 2000, 0)
		b.StartTimer()
		mgr.AddAll(b.Context(), reqs, func(_ download.Item, err error) {
			if err != nil {
				b.Error(err)
			}
		})
	}
}

func BenchmarkManagerAddNamedCollisionLargeQueue(b *testing.B) {
	mgr, _, root := openSeededManager(b, 2000, 0)
	ctx := context.Background()
	for i := range 10 {
		name := "download.bin"
		if i > 0 {
			name = fmt.Sprintf("download (%d).bin", i)
		}
		if _, err := mgr.Add(ctx, download.Request{
			URL: fmt.Sprintf("https://example.test/same-%d", i), Destination: filepath.Join(root, name),
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := range b.N {
		if _, err := mgr.Add(ctx, download.Request{
			URL:       fmt.Sprintf("https://example.test/collide-%d", i),
			Directory: root,
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkManagerScheduleLargeQueue(b *testing.B) {
	mgr, _, _ := openSeededManager(b, 2000, 0)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		mgr.schedule(ctx)
	}
}

func BenchmarkManagerRequeueOrphansLargeQueue(b *testing.B) {
	mgr, _, _ := openSeededManager(b, 2000, 0)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		mgr.requeueOrphans(ctx)
	}
}

func BenchmarkStoreList2000(b *testing.B) {
	_, db, _ := openSeededManager(b, 2000, 4)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		items, err := db.List(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(items) != 2000 {
			b.Fatalf("len = %d", len(items))
		}
	}
}

func BenchmarkManagerList2000(b *testing.B) {
	mgr, _, _ := openSeededManager(b, 2000, 4)
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		items, err := mgr.List(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(items) != 2000 {
			b.Fatalf("len = %d", len(items))
		}
	}
}

func BenchmarkMagnetTreeStageWriteAndCheck(b *testing.B) {
	const numFiles = 32
	const fileSize = 256 << 10
	files := make([]magnet.PayloadFile, numFiles)
	var off int64
	for i := range numFiles {
		files[i] = magnet.PayloadFile{
			Path:   []string{fmt.Sprintf("disc-%02d", i/8), fmt.Sprintf("sub-%02d", i%4), fmt.Sprintf("track-%03d.bin", i)},
			Size:   fileSize,
			Offset: off,
		}
		off += fileSize
	}
	manifest := magnet.Manifest{Files: files, Directory: true, Name: "album", Total: off}
	entries, err := magnetDirectoryEntries(manifest)
	if err != nil {
		b.Fatal(err)
	}
	chunk := make([]byte, 16<<10)
	b.ResetTimer()
	for range b.N {
		dir := b.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			b.Fatal(err)
		}
		eCopy := append([]download.MagnetEntry(nil), entries...)
		space := &magnetSpace{dir: dir, total: manifest.Total, job: new(job)}
		staged, stage, _, err := openMagnetDirectoryStage(root, nil, manifest, eCopy, space, "")
		if err != nil {
			root.Close()
			b.Fatal(err)
		}
		tree, err := openMagnetTree(root, stage.Name, stage)
		if err != nil {
			staged.Close()
			root.Close()
			b.Fatal(err)
		}
		// Simulate writing 256 16KiB chunks across the nested files via tree.openFile
		for i := range 256 {
			rel := fmt.Sprintf("disc-%02d/sub-%02d/track-%03d.bin", (i%numFiles)/8, (i%numFiles)%4, i%numFiles)
			f, err := tree.openFile(rel, true)
			if err != nil {
				b.Fatal(err)
			}
			_, err = f.WriteAt(chunk, int64((i/numFiles)*len(chunk)))
			f.Close()
			if err != nil {
				b.Fatal(err)
			}
		}
		if err := tree.checkLayout(); err != nil {
			b.Fatal(err)
		}
		tree.Close()
		_ = staged.Close()
		root.Close()
		space.release()
	}
}

func BenchmarkManagerHasPending2000(b *testing.B) {
	mgr, _, _ := openSeededManager(b, 2000, 0)
	b.ResetTimer()
	for range b.N {
		if mgr.HasPending() {
			b.Fatal("nothing is pending")
		}
	}
}

func BenchmarkManagerApplyTaskActionBulk100(b *testing.B) {
	mgr, _, _ := openSeededManager(b, 2000, 100)
	ctx := context.Background()
	ids := make([]string, 100)
	for i := range 100 {
		ids[i] = fmt.Sprintf("task-%05d", i)
	}
	b.ResetTimer()
	for i := range b.N {
		action := download.TaskActionPause
		if i%2 == 1 {
			action = download.TaskActionResume
		}
		res, err := mgr.ApplyTaskAction(ctx, action, ids)
		if err != nil || len(res) != 100 {
			b.Fatalf("err=%v len=%d", err, len(res))
		}
	}
}
