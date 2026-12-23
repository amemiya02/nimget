package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/testfixture"
)

func TestFullDiskRefusesAMagnetBeforeStaging(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := handoffServiceConfig(t)
	c := magnetClient(t, startHandoffService(t, cfg), cfg.TokenPath)
	prefs, err := c.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prefs.Proxy = netproxy.Config{Mode: netproxy.ModeNone}
	if _, err := c.PutSettings(ctx, prefs); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cfg.DownloadRoots[0], "full")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	free := testfixture.FillDisk(t, dir)
	files := directoryFixtureFiles()
	link, _ := trackedDirectoryMagnet(t, "field-notes", files, "v1")
	item, err := c.Add(ctx, download.Request{URL: link, Directory: dir})
	if err != nil {
		t.Fatal(err)
	}
	list := func() ([]download.Item, error) { return c.List(ctx) }
	failed := waitForMagnetTask(t, ctx, list, item.ID)
	if failed.Status != download.StatusFailed || failed.Failure != download.FailureDiskSpace {
		t.Fatalf("magnet on a full disk: %+v", failed)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("a refused magnet left %v behind (%v)", left, err)
	}
	free()
	if err := c.Retry(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	done := waitForMagnetState(t, ctx, list, item.ID, func(item download.Item) bool {
		return item.Status == download.StatusCompleted
	})
	assertMagnetDirectory(t, done, filepath.Join(dir, "field-notes"), files)
}
