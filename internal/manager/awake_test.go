package manager_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/manager"
	"github.com/amemiya02/nimget/internal/settings"
)

func TestComputerStaysAwakeOnlyWhileSomethingDownloads(t *testing.T) {
	var held, taken atomic.Int64
	finish := make(chan struct{})
	runner := &funcRunner{download: func(ctx context.Context, _ func(download.Progress)) error {
		select {
		case <-finish:
			return errors.New("the server is broken")
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	defaults := settings.Default()
	defaults.MaxConcurrent = 2
	m, err := manager.New(newMemoryRepository(), runner, manager.Options{
		Defaults: defaults, DownloadRoots: []string{t.TempDir()}, FlushInterval: time.Hour,
		KeepAwake: func(string) (func(), error) {
			held.Add(1)
			taken.Add(1)
			return func() { held.Add(-1) }, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	expect := func(want int64, when string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); held.Load() != want; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d holds %s; want %d", held.Load(), when, want)
			}
		}
	}
	var ids []string
	for _, url := range []string{"https://a.test/1", "https://a.test/2", "https://a.test/3"} {
		item, err := m.Add(t.Context(), download.Request{URL: url})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	expect(0, "before the queue runs")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done; expect(0, "after the service stopped") }()
	expect(1, "while two downloads run")
	for _, id := range ids {
		if err := m.Pause(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	expect(0, "while everything is paused")
	if err := m.Resume(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	expect(1, "after resuming")
	close(finish)
	expect(0, "after the last download failed")
	if taken.Load() < 2 {
		t.Fatalf("held %d times", taken.Load())
	}
}
