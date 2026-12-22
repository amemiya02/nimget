package manager_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/engine"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/manager"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/partialfile"
	"github.com/amemiya02/nimget/internal/settings"
)

// slowStopRunner takes a moment to stop, as a real transfer does while it
// saves its state, and records whether two transfers ever overlapped.
type slowStopRunner struct {
	funcRunner
	running, starts atomic.Int32
	overlapped      atomic.Bool
}

func startSlowStop(t *testing.T) (*manager.Manager, *memoryRepository, *slowStopRunner, string) {
	t.Helper()
	runner := &slowStopRunner{}
	runner.download = func(ctx context.Context, progress func(download.Progress)) error {
		if runner.running.Add(1) > 1 {
			runner.overlapped.Store(true)
		}
		defer runner.running.Add(-1)
		runner.starts.Add(1)
		progress(download.Progress{Completed: 1, Total: 2})
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		return ctx.Err()
	}
	root, repo := t.TempDir(), newMemoryRepository()
	m, _, _ := newManager(t, repo, runner, root, nil)
	// With one slot, a stopping transfer would hold up its successor anyway.
	s := m.Settings()
	s.MaxConcurrent = 2
	if err := m.UpdateSettings(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	item, err := m.Add(context.Background(), download.Request{URL: "https://example.com/a.bin", Destination: filepath.Join(root, "a.bin")})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the transfer to start", func() bool { return runner.starts.Load() == 1 })
	return m, repo, runner, item.ID
}

// Pause then Resume in quick succession must work: the user cannot see that
// the old transfer is still saving its state.
func TestResumeRightAfterPause(t *testing.T) {
	m, repo, runner, id := startSlowStop(t)
	if err := m.Pause(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(context.Background(), id); err != nil {
		t.Fatalf("Resume right after Pause: %v", err)
	}
	waitFor(t, "the transfer to start again", func() bool { return runner.starts.Load() == 2 })
	if runner.overlapped.Load() {
		t.Fatal("two transfers wrote the same destination at once")
	}
	if got := repo.get(t, id).Status; got != download.StatusRunning {
		t.Fatalf("status = %s, want running", got)
	}
}

// Removing a running download stops it first, whichever caller asks.
func TestDeleteStopsARunningDownload(t *testing.T) {
	for name, remove := range map[string]func(m *manager.Manager, id string) error{
		"single": func(m *manager.Manager, id string) error {
			return m.Delete(context.Background(), id, true)
		},
		"bulk": func(m *manager.Manager, id string) error {
			results, err := m.ApplyTaskAction(context.Background(), download.TaskActionRemoveFiles, []string{id})
			if err == nil && results[0].Error != "" {
				err = errors.New(results[0].Error)
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, repo, runner, id := startSlowStop(t)
			if err := remove(m, id); err != nil {
				t.Fatalf("remove a running download: %v", err)
			}
			if _, err := repo.Get(context.Background(), id); !errors.Is(err, download.ErrNotFound) {
				t.Fatalf("row still stored: %v", err)
			}
			runner.mu.Lock()
			defer runner.mu.Unlock()
			if runner.running.Load() != 0 || len(runner.discarded) != 1 {
				t.Fatalf("running=%d discarded=%v, want the transfer stopped and then its partial files discarded",
					runner.running.Load(), runner.discarded)
			}
		})
	}
}

// The idle rows of a bulk removal must not wait for, or fail with, a transfer
// that is slow to stop.
func TestBulkRemovalIsNotHeldUpByASlowDownload(t *testing.T) {
	stop := make(chan struct{})
	runner := &funcRunner{download: func(ctx context.Context, _ func(download.Progress)) error {
		<-ctx.Done()
		<-stop
		return ctx.Err()
	}}
	root, repo := t.TempDir(), newMemoryRepository()
	m, _, _ := newManager(t, repo, runner, root, nil)
	defer close(stop)
	var ids []string
	for _, name := range []string{"busy", "idle"} {
		item, err := m.Add(t.Context(), download.Request{URL: "https://example.com/" + name, Destination: filepath.Join(root, name)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	waitFor(t, "the first download to start", func() bool { return len(runner.started()) == 1 })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	results, err := m.ApplyTaskAction(ctx, download.TaskActionRemoveRecords, ids)
	if err != nil || results[0].Error == "" || results[1].Error != "" {
		t.Fatalf("results = %+v, %v; want only the busy download to fail", results, err)
	}
	if left, _ := m.List(t.Context()); len(left) != 1 || left[0].ID != ids[0] || left[0].Status != download.StatusPaused {
		t.Fatalf("left in the queue: %+v; want the busy download, paused", left)
	}
}

// slowDiscard holds the removal of partial files until release is closed.
type slowDiscard struct {
	funcRunner
	entered, release chan struct{}
}

func (r *slowDiscard) Discard(download.Spec) error {
	close(r.entered)
	<-r.release
	return nil
}

func TestRemovalKeepsTheNameUntilTheFilesAreGone(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "a.bin")
	runner := &slowDiscard{entered: make(chan struct{}), release: make(chan struct{})}
	runner.download = func(ctx context.Context, _ func(download.Progress)) error { <-ctx.Done(); return ctx.Err() }
	m, _, _ := newManager(t, newMemoryRepository(seeded("a", dest, download.StatusPaused)), runner, root, nil)
	deleted := make(chan error, 1)
	go func() { deleted <- m.Delete(context.Background(), "a", true) }()
	<-runner.entered
	req := download.Request{URL: "https://example.com/new", Destination: dest}
	if _, err := m.Add(t.Context(), req); err == nil {
		t.Error("a new download got the name while the old files were being removed")
	}
	close(runner.release)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(t.Context(), req); err != nil {
		t.Fatalf("the name is still taken after the removal: %v", err)
	}
}

// A pause that was not stored stops nothing, so there is nothing to wait for.
func TestPauseReportsAStoreFailureAtOnce(t *testing.T) {
	s := settings.Default()
	s.Proxy = netproxy.Config{Mode: netproxy.ModeNone}
	h := newHarness(t, s, nil)
	item, err := h.m.Add(t.Context(), download.Request{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Directory: h.root})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the magnet to run", func() bool { return h.repo.get(t, item.ID).Status == download.StatusRunning })
	h.repo.setFailUpdate(true)
	defer h.repo.setFailUpdate(false)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := h.m.Pause(ctx, item.ID); err == nil || ctx.Err() != nil {
		t.Fatalf("Pause = %v (waited: %v), want the store's error at once", err, ctx.Err() != nil)
	}
}

// sparseMagnet creates the finished payload of a magnet. The file is sparse, so
// only hashing it takes time.
func sparseMagnet(t *testing.T, name string, size int64) (dir string, object download.MagnetObject) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	digest, err := magnet.FileDigest(t.Context(), f, size)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rootID, err := partialfile.RootIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	file, err := partialfile.InspectRooted(root, name)
	if err != nil {
		t.Fatal(err)
	}
	return dir, download.MagnetObject{RootID: rootID, Name: name, ID: file.ID, Size: size, Digest: digest}
}

// magnetRow is a stored magnet named big.bin whose payload has fully arrived.
func magnetRow(dir string, status download.Status, size int64, source download.Magnet) download.Item {
	it := seeded("torrent", filepath.Join(dir, "big.bin"), status)
	source.Directory = dir
	it.SourceKind, it.Directory, it.Name, it.Magnet = download.SourceMagnet, dir, "big.bin", &source
	it.Completed, it.Total = size, size
	return it
}

// The service closes the store and the process exits once Run returns. A
// removal cut off there would leave files that no row knows about.
func TestShutdownWaitsForFileRemoval(t *testing.T) {
	const size = 512 << 20
	dir, object := sparseMagnet(t, "big.bin", size)
	repo := newMemoryRepository(magnetRow(dir, download.StatusCompleted, size, download.Magnet{Output: &object}),
		seeded("late", filepath.Join(dir, "late.bin"), download.StatusCompleted))
	m, cancel, done := newManager(t, repo, blockingRunner(), dir, nil)
	deleted := make(chan error, 1)
	caller, giveUp := context.WithCancel(context.Background())
	go func() { deleted <- m.Delete(caller, "torrent", true) }()
	waitFor(t, "the removal to begin", func() bool {
		moved, _ := filepath.Glob(filepath.Join(dir, ".nimget-cleanup-*"))
		return len(moved) == 1
	})
	giveUp()
	cancel()
	<-done
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("a process exiting now would leave %v and no row", left)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(context.Background(), "late", true); err == nil {
		t.Fatal("a removal began after shutdown")
	}
	repo.get(t, "late")
}

// Deleting a magnet whose move was interrupted finishes the move first. That
// may need another name, and recording it must not stop the move.
func TestDeleteFinishesAMoveUnderAnotherName(t *testing.T) {
	const size = 1 << 20
	for _, status := range []download.Status{download.StatusPaused, download.StatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			dir, object := sparseMagnet(t, ".nimget-magnet-TEST.part", size)
			foreign := filepath.Join(dir, "big.bin")
			if err := os.WriteFile(foreign, []byte("not ours"), 0o600); err != nil {
				t.Fatal(err)
			}
			repo := newMemoryRepository(magnetRow(dir, status, size, download.Magnet{
				Stage: &object, Publication: &download.MagnetPublication{BaseName: "big.bin"},
			}))
			m, _, _ := newManager(t, repo, blockingRunner(), dir, nil)
			if err := m.Delete(t.Context(), "torrent", true); err != nil {
				t.Fatal(err)
			}
			if left, _ := os.ReadDir(dir); len(left) != 1 || left[0].Name() != "big.bin" {
				t.Fatalf("left on disk: %v, want only the user's own big.bin", left)
			}
		})
	}
}

// Moving a finished file needs no network, so a closed queue window must not
// stop it.
func TestPublicationIgnoresTheSchedule(t *testing.T) {
	const size = 128 << 20
	dir, object := sparseMagnet(t, ".nimget-magnet-TEST.part", size)
	repo := newMemoryRepository(magnetRow(dir, download.StatusQueued, size, download.Magnet{
		Stage: &object, Publication: &download.MagnetPublication{BaseName: "big.bin"},
	}))
	clock := &fakeClock{}
	clock.Set("12:00")
	s := settings.Default()
	s.Schedule.Start, s.Schedule.Stop = "01:00", "02:00"
	m, err := manager.New(repo, blockingRunner(), manager.Options{Defaults: s, DownloadRoots: []string{dir}, Now: clock.Now, FlushInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run(t, m)
	waitFor(t, "the file to be published", func() bool { return repo.get(t, "torrent").Status == download.StatusCompleted })
}

// run starts m and stops it at the end of the test, or earlier when the
// returned function is called.
func run(t *testing.T, m *manager.Manager) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

// Hashing a finished torrent takes seconds to minutes. The queue must stay
// usable meanwhile, both when a publication is recovered and when the files
// are checked before removal.
func TestQueueStaysResponsiveWhileHashingAMagnet(t *testing.T) {
	const size = 512 << 20
	runner := &funcRunner{download: func(context.Context, func(download.Progress)) error { return nil }}
	// check calls List until done is closed and compares the slowest call with
	// the whole operation.
	check := func(t *testing.T, m *manager.Manager, start time.Time, done <-chan struct{}) {
		var slowest time.Duration
		for finished := false; !finished; {
			select {
			case <-done:
				finished = true
			case <-time.After(time.Millisecond):
			}
			called := time.Now()
			if _, err := m.List(context.Background()); err != nil {
				t.Fatal(err)
			}
			slowest = max(slowest, time.Since(called))
		}
		if total := time.Since(start); slowest > total/4 {
			t.Fatalf("List blocked for %v of the %v spent on hashing", slowest, total)
		}
	}

	t.Run("remove files", func(t *testing.T) {
		dir, object := sparseMagnet(t, "big.bin", size)
		repo := newMemoryRepository(magnetRow(dir, download.StatusCompleted, size, download.Magnet{Output: &object}))
		m, _, _ := newManager(t, repo, runner, dir, nil)
		start, done := time.Now(), make(chan struct{})
		go func() {
			defer close(done)
			if err := m.Delete(context.Background(), "torrent", true); err != nil {
				t.Error(err)
			}
		}()
		check(t, m, start, done)
		if _, err := os.Stat(filepath.Join(dir, "big.bin")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("output still exists: %v", err)
		}
	})
	t.Run("recover publication", func(t *testing.T) {
		dir, object := sparseMagnet(t, ".nimget-magnet-TEST.part", size)
		repo := newMemoryRepository(magnetRow(dir, download.StatusQueued, size, download.Magnet{
			Stage: &object, Publication: &download.MagnetPublication{BaseName: "big.bin"},
		}), seeded("web", filepath.Join(dir, "web.bin"), download.StatusQueued))
		done := make(chan struct{})
		start := time.Now()
		var completed []string
		m, _, _ := newManager(t, repo, runner, dir, func(event download.Event) {
			if event.TaskCompleted {
				completed = append(completed, event.Item.ID)
			}
			if event.TaskCompleted && event.Item.ID == "torrent" {
				close(done)
			}
		})
		check(t, m, start, done)
		// The move leaves the only download slot to the web download.
		if !slices.Equal(completed, []string{"web", "torrent"}) {
			t.Fatalf("completed in order %v", completed)
		}
		if info, err := os.Stat(filepath.Join(dir, "big.bin")); err != nil || info.Size() != size {
			t.Fatalf("published output: %v, %v", info, err)
		}
	})
}

// A caller that gives up on a slow magnet must not read that the other
// downloads of the same request were not paused.
func TestPauseReportsEachDownloadByItself(t *testing.T) {
	dir, object := sparseMagnet(t, ".nimget-magnet-TEST.part", 512<<20)
	repo := newMemoryRepository(magnetRow(dir, download.StatusQueued, 512<<20, download.Magnet{
		Stage: &object, Publication: &download.MagnetPublication{BaseName: "big.bin"},
	}), seeded("web", filepath.Join(dir, "web.bin"), download.StatusQueued))
	started := make(chan struct{})
	runner := &funcRunner{download: func(ctx context.Context, _ func(download.Progress)) error {
		close(started) // by then the magnet is being moved
		<-ctx.Done()
		return ctx.Err()
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m, _, _ := newManager(t, repo, runner, dir, func(event download.Event) {
		if event.Item.ID == "torrent" && event.Item.Status == download.StatusPaused {
			cancel() // the caller gives up while the magnet still stops
		}
	})
	<-started
	results, err := m.ApplyTaskAction(ctx, download.TaskActionPause, []string{"web", "torrent"})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Error != "" || repo.get(t, "web").Status != download.StatusPaused {
		t.Fatalf("results %+v, but the web download is %s", results, repo.get(t, "web").Status)
	}
}

// A lost connection must not end an unattended download: it waits longer each
// time, starts over once bytes arrive again, and finally gives up.
func TestLostConnectionRetriesWithBackoff(t *testing.T) {
	h := newHarness(t, settings.Default(), nil)
	lost := &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
	outcome := make(chan func(func(download.Progress)) error)
	h.runner.download = func(ctx context.Context, progress func(download.Progress)) error {
		select {
		case run := <-outcome:
			return run(progress)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	item, err := h.m.Add(t.Context(), download.Request{URL: "https://a.test/f.bin", Destination: filepath.Join(h.root, "f.bin")})
	if err != nil {
		t.Fatal(err)
	}
	get := func() download.Item {
		got, err := h.m.Get(t.Context(), item.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	run := func(result func(func(download.Progress)) error) download.Item {
		t.Helper()
		outcome <- result
		waitFor(t, "the run to end", func() bool { return get().Status != download.StatusRunning })
		return get()
	}
	fail := func(func(download.Progress)) error { return lost }
	advance := h.clock.Advance
	wantWait := func(got download.Item, wait time.Duration) {
		t.Helper()
		if got.Status != download.StatusQueued || got.Failure != download.FailureNetwork || got.Error == "" || !got.RetryAt.Equal(h.clock.Now().Add(wait)) {
			t.Fatalf("after a lost connection: %+v, want a retry in %v", got, wait)
		}
	}

	wantWait(run(fail), 10*time.Second)
	advance(9 * time.Second)
	time.Sleep(30 * time.Millisecond) // several scheduler ticks
	if n := len(h.runner.started()); n != 1 {
		t.Fatalf("started %d times before the wait was over", n)
	}
	advance(time.Second)
	wantWait(run(fail), 20*time.Second)

	// The user need not wait.
	if err := h.m.Retry(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	// Bytes arrived, so the server is worth a quick retry again.
	wantWait(run(func(progress func(download.Progress)) error {
		progress(download.Progress{Completed: 5, Total: 10})
		return lost
	}), 10*time.Second)

	// A server that cannot resume starts over each time and gets no further.
	exhaust := func() {
		t.Helper()
		var last download.Item
		for i := range 12 {
			advance(10 * time.Minute)
			last = run(func(progress func(download.Progress)) error {
				progress(download.Progress{Completed: int64(i%5) + 1, Total: 10})
				return lost
			})
		}
		if last.Status != download.StatusFailed || last.Failure != download.FailureNetwork || !last.RetryAt.IsZero() {
			t.Fatalf("after an hour without getting further: %+v, want failed", last)
		}
	}
	exhaust()

	// The user's own Retry and a new link both start counting again.
	if err := h.m.Retry(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	wantWait(run(func(progress func(download.Progress)) error {
		progress(download.Progress{Completed: 5, Total: 10})
		return lost
	}), 10*time.Second)
	exhaust()
	fresh := "https://a.test/fresh.bin"
	if err := h.m.Update(t.Context(), item.ID, download.Patch{URL: &fresh}); err != nil {
		t.Fatal(err)
	}
	wantWait(run(fail), 10*time.Second)

	// Anything the user has to fix fails at once.
	advance(10 * time.Second)
	if got := run(func(func(download.Progress)) error { return errors.New("checksum mismatch") }); got.Status != download.StatusFailed {
		t.Fatalf("after a permanent failure: %+v, want failed", got)
	}
}

// budgetWriter drops the connection once the server has sent its budget.
type budgetWriter struct {
	http.ResponseWriter
	left *atomic.Int64
}

func (w budgetWriter) Write(p []byte) (int, error) {
	n := max(min(int64(len(p)), w.left.Add(-int64(len(p)))+int64(len(p))), 0)
	_, _ = w.ResponseWriter.Write(p[:n])
	if n < int64(len(p)) {
		_ = http.NewResponseController(w.ResponseWriter).Flush()
		panic(http.ErrAbortHandler)
	}
	return len(p), nil
}

// fickleSource serves a file and drops every connection once its budget is
// spent. It can also answer with something else.
type fickleSource struct {
	payload  []byte
	etag     string
	modified time.Time
	noRanges bool
	instead  atomic.Pointer[string] // an HTML page or a JSON document
	budget   atomic.Int64
	sent     atomic.Int64
}

func (s *fickleSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if other := s.instead.Load(); other != nil {
		w.Header().Set("Content-Type", map[byte]string{'<': "text/html", '{': "application/json"}[(*other)[0]])
		_, _ = io.WriteString(w, *other)
		return
	}
	if s.etag != "" {
		w.Header().Set("ETag", s.etag)
	}
	if s.noRanges {
		r.Header.Del("Range")
	}
	before := s.budget.Load()
	defer func() { s.sent.Add(before - max(s.budget.Load(), 0)) }()
	http.ServeContent(budgetWriter{w, &s.budget}, r, "f.iso", s.modified, bytes.NewReader(s.payload))
}

const loginPage, errorDocument = "<html>Sign in to the Wi-Fi</html>", `{"error":"try later"}`

// After an outage, the first answer may come from a Wi-Fi login page. It must
// not replace the bytes already saved, let alone count as the finished file,
// and once the user has signed in the download must continue by itself.
func TestDownloadWaitsForALoginPageToGo(t *testing.T) {
	for name, tc := range map[string]struct {
		source  *fickleSource
		restart bool // of the service, before it meets the page
		saved   bool
	}{
		"with an ETag":             {source: &fickleSource{etag: `"v1"`}, saved: true},
		"with a date":              {source: &fickleSource{modified: time.Now().Add(-time.Hour)}, saved: true},
		"after a service restart":  {source: &fickleSource{etag: `"v1"`}, saved: true, restart: true},
		"without any saved bytes":  {source: &fickleSource{noRanges: true}},
		"nothing saved, restarted": {source: &fickleSource{noRanges: true}, restart: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.source.payload = bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MiB
			h := newSourceHarness(t, tc.source)
			tc.source.budget.Store(2 << 20)
			item := h.add(t)
			waitFor(t, "the connection to be lost", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
			lost := h.repo.get(t, item.ID)
			if lost.Failure != download.FailureNetwork || (lost.Completed > 0) != tc.saved || lost.Total != int64(len(tc.source.payload)) {
				t.Fatalf("after the loss: %+v", lost)
			}

			page := loginPage
			tc.source.instead.Store(&page)
			if tc.restart {
				h.restart(t)
			}
			h.clock.Advance(time.Minute)
			waitFor(t, "the login page to be refused", func() bool { return h.repo.get(t, item.ID).Failure == download.FailureWebPage })
			got := h.repo.get(t, item.ID)
			if got.Status != download.StatusQueued || got.RetryAt.IsZero() || got.Recovery != "" || got.Completed != lost.Completed || got.Total != lost.Total {
				t.Fatalf("after the login page: %+v, want a waiting download with its bytes", got)
			}

			tc.source.instead.Store(nil)
			tc.source.budget.Store(1 << 30)
			before := tc.source.sent.Load()
			h.clock.Advance(time.Hour)
			h.requireFinished(t, item.ID)
			if sent := tc.source.sent.Load() - before; tc.saved && sent > int64(len(tc.source.payload))-lost.Completed+1 {
				t.Fatalf("sent %d bytes after the login, although %d were saved", sent, lost.Completed)
			}
		})
	}
}

// When the source offers another file, the user decides. Until then nothing is
// discarded, so trying the same link again is always possible.
func TestRetryAfterTheSourceIsRightAgain(t *testing.T) {
	source := &fickleSource{modified: time.Now().Add(-time.Hour), payload: bytes.Repeat([]byte("0123456789abcdef"), 1<<18)}
	h := newSourceHarness(t, source)
	source.budget.Store(2 << 20)
	item := h.add(t)
	waitFor(t, "the connection to be lost", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
	saved := h.repo.get(t, item.ID).Completed

	document := errorDocument
	source.instead.Store(&document)
	h.clock.Advance(time.Minute)
	for range 2 { // a retry that meets the same document changes nothing
		waitFor(t, "the other file to be refused", func() bool { return h.repo.get(t, item.ID).Status == download.StatusFailed })
		if got := h.repo.get(t, item.ID); got.Recovery != download.RecoveryRestartRequired || got.Completed != saved {
			t.Fatalf("after another file: %+v, want %d saved bytes and a request to restart", got, saved)
		}
		if err := h.m.Retry(t.Context(), item.ID); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the second refusal", func() bool { return h.repo.get(t, item.ID).Status == download.StatusFailed })

	source.instead.Store(nil)
	source.budget.Store(1 << 30)
	before := source.sent.Load()
	if err := h.m.Retry(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	h.requireFinished(t, item.ID)
	if sent := source.sent.Load() - before; sent > int64(len(source.payload))-saved+1 {
		t.Fatalf("sent %d bytes, although %d were saved", sent, saved)
	}
}

// An unattended retry must not take a short document for a file of known size,
// even if the server cannot resume and there are no saved bytes to lose.
func TestAnotherSizeIsTheUsersDecision(t *testing.T) {
	for _, name := range []string{"the right file", "a new version"} {
		t.Run(name, func(t *testing.T) { testAnotherSize(t, name) })
	}
}

func testAnotherSize(t *testing.T, name string) {
	source := &fickleSource{noRanges: true, payload: bytes.Repeat([]byte("0123456789abcdef"), 1<<18)}
	h := newSourceHarness(t, source)
	source.budget.Store(2 << 20)
	item := h.add(t)
	waitFor(t, "the connection to be lost", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
	document := errorDocument
	source.instead.Store(&document)
	h.clock.Advance(time.Minute)
	refused := func() bool {
		got := h.repo.get(t, item.ID)
		return got.Status == download.StatusFailed && got.Recovery == download.RecoveryRestartRequired
	}
	waitFor(t, "the document to be refused", refused)
	if err := h.m.Retry(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the document to be refused again", refused)

	source.instead.Store(nil)
	source.budget.Store(1 << 30)
	if name == "the right file" {
		if err := h.m.Retry(t.Context(), item.ID); err != nil { // nothing was saved, so nothing is in the way
			t.Fatal(err)
		}
	} else {
		source.payload = source.payload[:3<<20]
		if err := h.m.Restart(t.Context(), item.ID); err != nil {
			t.Fatal(err)
		}
	}
	h.requireFinished(t, item.ID)
}

// The refused page may be what the user wants. Its size can differ each time,
// so without a restart that download would never finish.
func TestRestartAcceptsAWebPage(t *testing.T) {
	source := &fickleSource{etag: `"v1"`, payload: bytes.Repeat([]byte("0123456789abcdef"), 1<<18)}
	h := newSourceHarness(t, source)
	source.budget.Store(2 << 20)
	item := h.add(t)
	waitFor(t, "the connection to be lost", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
	if err := h.m.Restart(t.Context(), item.ID); !errors.Is(err, download.ErrInvalidTransition) {
		t.Fatalf("Restart after a lost connection = %v, want ErrInvalidTransition", err)
	}
	page := loginPage
	source.instead.Store(&page)
	h.clock.Advance(time.Minute)
	waitFor(t, "the page to be refused", func() bool { return h.repo.get(t, item.ID).Failure == download.FailureWebPage })
	if err := h.m.Restart(t.Context(), item.ID); err != nil { // while it waits for its next retry
		t.Fatal(err)
	}
	source.payload = []byte(page)
	h.requireFinished(t, item.ID)
}

// Once a refreshed link is accepted, the saved bytes are its own. A connection
// lost after that is an ordinary one, also for a source that cannot resume.
func TestLossAfterARefreshedLink(t *testing.T) {
	for name, source := range map[string]*fickleSource{
		"no ranges":               {noRanges: true},
		"another ETag afterwards": {etag: `"mirror 1"`}, // the saved bytes start over, as in any download
	} {
		t.Run(name, func(t *testing.T) { testLossAfterARefreshedLink(t, source) })
	}
}

func testLossAfterARefreshedLink(t *testing.T, source *fickleSource) {
	source.payload = bytes.Repeat([]byte("0123456789abcdef"), 1<<18)
	h := newSourceHarness(t, source)
	fresh := h.url
	h.url = "http://127.0.0.1:1/f.iso" // refuses the connection
	item := h.add(t)
	waitFor(t, "the refusal", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
	source.budget.Store(2 << 20)
	if err := h.m.Update(t.Context(), item.ID, download.Patch{URL: &fresh}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the connection to be lost again", func() bool {
		got := h.repo.get(t, item.ID)
		return got.URL == fresh && source.budget.Load() <= 0 && !got.RetryAt.IsZero()
	})
	if source.etag != "" {
		source.etag = `"mirror 2"`
	}
	source.budget.Store(1 << 30)
	h.clock.Advance(time.Hour)
	h.requireFinished(t, item.ID)
}

// A link can be replaced while the transfer from the old one still stops. That
// end says nothing about the new link, which must be validated.
func TestRefreshWhileStoppingStaysValidated(t *testing.T) {
	root := t.TempDir()
	item := seeded("a", filepath.Join(root, "a.bin"), download.StatusQueued)
	item.Recovery = download.RecoveryValidateSource
	repo := newMemoryRepository(item)
	stopping, started := make(chan struct{}), make(chan struct{}, 2)
	runner := &funcRunner{download: func(ctx context.Context, progress func(download.Progress)) error {
		started <- struct{}{}
		progress(download.Progress{Completed: 7, Total: 100})
		<-ctx.Done()
		<-stopping
		return ctx.Err()
	}}
	m, err := manager.New(repo, runner, manager.Options{DownloadRoots: []string{root}, FlushInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run(t, m)
	<-started
	waitFor(t, "progress", func() bool { return repo.get(t, "a").Completed == 7 })
	paused := make(chan error, 1)
	go func() { paused <- m.Pause(t.Context(), "a") }()
	waitFor(t, "the pause", func() bool { return repo.get(t, "a").Status == download.StatusPaused })
	fresh := "https://example.test/fresh"
	if err := m.Update(t.Context(), "a", download.Patch{URL: &fresh}); err != nil {
		t.Fatal(err)
	}
	close(stopping)
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	<-started
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if spec := runner.specs[1]; spec.URL != fresh || !spec.ValidateSource {
		t.Fatalf("second run %+v, want the fresh link with validation", spec)
	}
}

// A page can also mean that the link has expired. A fresh link must not have
// to wait until the retries of the old one run out.
func TestSourceCanBeRefreshedWhileWaiting(t *testing.T) {
	source := &fickleSource{etag: `"v1"`, payload: bytes.Repeat([]byte("0123456789abcdef"), 1<<18)}
	h := newSourceHarness(t, source)
	source.budget.Store(2 << 20)
	item := h.add(t)
	waitFor(t, "the connection to be lost", func() bool { return !h.repo.get(t, item.ID).RetryAt.IsZero() })
	source.budget.Store(1 << 30)
	if err := h.m.Update(t.Context(), item.ID, download.Patch{URL: &item.URL}); err != nil {
		t.Fatal(err)
	}
	h.requireFinished(t, item.ID)
}

type sourceHarness struct {
	m     *manager.Manager
	repo  *memoryRepository
	clock *fakeClock
	url   string
	want  *fickleSource
	root  string
	stop  func()
}

func newSourceHarness(t *testing.T, source *fickleSource) *sourceHarness {
	t.Helper()
	server := httptest.NewServer(source)
	t.Cleanup(server.Close)
	h := &sourceHarness{repo: newMemoryRepository(), clock: &fakeClock{}, url: server.URL + "/f.iso", want: source, root: t.TempDir(), stop: func() {}}
	h.clock.Set("12:00")
	h.restart(t)
	return h
}

func (h *sourceHarness) restart(t *testing.T) {
	t.Helper()
	h.stop()
	h.repo.mu.Lock()
	for id, item := range h.repo.items { // SQLite does not store it
		item.RetryAt = time.Time{}
		h.repo.items[id] = item
	}
	h.repo.mu.Unlock()
	runner, err := engine.NewRunner(engine.Config{BaseBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond, MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	h.m, err = manager.New(h.repo, runner, manager.Options{DownloadRoots: []string{h.root}, Now: h.clock.Now, FlushInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	h.stop = run(t, h.m)
}

func (h *sourceHarness) add(t *testing.T) download.Item {
	t.Helper()
	item, err := h.m.Add(t.Context(), download.Request{URL: h.url, Destination: filepath.Join(h.root, "f.iso"), Connections: 1})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (h *sourceHarness) requireFinished(t *testing.T, id string) {
	t.Helper()
	waitFor(t, "the download to finish", func() bool { return h.repo.get(t, id).Status == download.StatusCompleted })
	if data, err := os.ReadFile(filepath.Join(h.root, "f.iso")); err != nil || !bytes.Equal(data, h.want.payload) {
		t.Fatalf("wrong file: %d bytes, %v", len(data), err)
	}
}

// unreadableRow cannot return the sealed headers of one download until it is mended.
type unreadableRow struct {
	*memoryRepository
	id     string
	mended atomic.Bool
}

func (r *unreadableRow) Get(ctx context.Context, id string) (download.Item, error) {
	if id == r.id && !r.mended.Load() {
		return download.Item{}, errors.New("unseal request headers")
	}
	return r.memoryRepository.Get(ctx, id)
}

// A download that cannot be read does not block the queue. The cause may be a
// busy database, so it is tried again before it fails.
func TestUnreadableDownloadDoesNotBlockTheQueue(t *testing.T) {
	root := t.TempDir()
	first, second := seeded("a", filepath.Join(root, "a"), download.StatusQueued), seeded("b", filepath.Join(root, "b"), download.StatusQueued)
	second.CreatedAt = first.CreatedAt.Add(time.Second)
	repo, clock := &unreadableRow{memoryRepository: newMemoryRepository(first, second), id: "a"}, &fakeClock{}
	clock.Set("12:00")
	runner := &funcRunner{download: func(context.Context, func(download.Progress)) error { return nil }}
	m, err := manager.New(repo, runner, manager.Options{DownloadRoots: []string{root}, Now: clock.Now, FlushInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run(t, m)
	waitFor(t, "the healthy download to finish", func() bool { return repo.get(t, "b").Status == download.StatusCompleted })
	if got := repo.get(t, "a"); got.Status != download.StatusQueued || got.RetryAt.IsZero() || !strings.Contains(got.Error, "unseal request headers") {
		t.Fatalf("unreadable download: %+v, want one that waits and says why", got)
	}
	for range 12 {
		clock.Advance(time.Hour)
		before := clock.Now()
		waitFor(t, "another try", func() bool {
			got := repo.get(t, "a")
			return got.Status == download.StatusFailed || got.RetryAt.After(before)
		})
	}
	if got := repo.get(t, "a"); got.Status != download.StatusFailed {
		t.Fatalf("after all tries: %+v, want a failure", got)
	}
	repo.mended.Store(true)
	if err := m.Retry(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the mended download to finish", func() bool { return repo.get(t, "a").Status == download.StatusCompleted })
}

// lockedRows can neither be read nor written while the database is locked.
type lockedRows struct {
	*memoryRepository
	locked atomic.Bool
	reads  atomic.Int64
}

var errLocked = errors.New("database is locked")

func (r *lockedRows) Get(ctx context.Context, id string) (download.Item, error) {
	if r.reads.Add(1); r.locked.Load() {
		return download.Item{}, errLocked
	}
	return r.memoryRepository.Get(ctx, id)
}

func (r *lockedRows) Update(ctx context.Context, items ...download.Item) error {
	if r.locked.Load() {
		return errLocked
	}
	return r.memoryRepository.Update(ctx, items...)
}

// Tries that a locked database swallowed do not count as lost connections.
func TestLockedDatabaseUsesUpNoRetries(t *testing.T) {
	root := t.TempDir()
	repo := &lockedRows{memoryRepository: newMemoryRepository(seeded("a", filepath.Join(root, "a"), download.StatusQueued))}
	repo.locked.Store(true)
	runner := &funcRunner{download: func(context.Context, func(download.Progress)) error { return download.ErrStalled }}
	m, err := manager.New(repo, runner, manager.Options{DownloadRoots: []string{root}, FlushInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run(t, m)
	waitFor(t, "more tries than a download has", func() bool { return repo.reads.Load() > 20 })
	repo.locked.Store(false)
	waitFor(t, "the lost connection", func() bool { return repo.get(t, "a").Error != "" })
	if got := repo.get(t, "a"); got.Status != download.StatusQueued || got.RetryAt.IsZero() {
		t.Fatalf("after the first lost connection: %+v, want a waiting download", got)
	}
}

// Progress is only in memory between ticks. A crash may cost no more than one.
func TestProgressIsStoredWhileRunning(t *testing.T) {
	root := t.TempDir()
	repo := newMemoryRepository(seeded("a", filepath.Join(root, "a.bin"), download.StatusQueued))
	runner := &funcRunner{download: func(ctx context.Context, progress func(download.Progress)) error {
		progress(download.Progress{Completed: 7, Total: 100})
		<-ctx.Done()
		return ctx.Err()
	}}
	m, err := manager.New(repo, runner, manager.Options{DownloadRoots: []string{root}, FlushInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	run(t, m)
	waitFor(t, "the progress to be stored", func() bool {
		got := repo.get(t, "a")
		return got.Status == download.StatusRunning && got.Completed == 7 && got.Total == 100
	})
}
