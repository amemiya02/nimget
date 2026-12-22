package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"golang.org/x/time/rate"
)

// A rate limit slows the download without tripping the stall timeout, whose
// clock must not run while a read waits on a limiter.
func TestRateLimitCapsThroughputWithoutStalling(t *testing.T) {
	for _, noRanges := range []bool{false, true} {
		data := randomData(t, 768<<10)
		srv := &fileServer{data: data, etag: `"v1"`, noRanges: noRanges}
		server := srv.start(t)
		cfg := testConfig()
		cfg.MaxAttempts = 1
		cfg.StallTimeout = 100 * time.Millisecond
		// 256 KiB burst, then 512 KiB at 1 MiB/s: about 0.5 s, with single
		// waits of 250 ms, longer than the stall timeout.
		cfg.Limiters = []*rate.Limiter{rate.NewLimiter(rate.Inf, bufferSize), rate.NewLimiter(1<<20, bufferSize)}
		dest := filepath.Join(t.TempDir(), "limited.bin")
		began := time.Now()
		if err := run(t, cfg, server.URL, dest); err != nil {
			t.Fatalf("noRanges=%v: %v", noRanges, err)
		}
		if elapsed := time.Since(began); elapsed < 400*time.Millisecond {
			t.Fatalf("noRanges=%v: limited download took %v, want >= 400ms", noRanges, elapsed)
		}
		requireFile(t, dest, data)
	}
}

func TestInspectReportsDispositionAndFinalURL(t *testing.T) {
	srv := &fileServer{data: randomData(t, 1000), etag: `"v1"`}
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/files/real.bin", http.StatusFound)
	})
	mux.HandleFunc("/files/real.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="fallback.txt"; filename*=UTF-8''na%C3%AFve%20file.txt`)
		w.Header().Set("Content-Type", "text/plain")
		srv.ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	e, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	remote, err := e.Inspect(context.Background(), server.URL+"/start")
	if err != nil {
		t.Fatal(err)
	}
	if remote.Filename != "naïve file.txt" || remote.URL != server.URL+"/files/real.bin" || remote.Size != 1000 || remote.ContentType != "text/plain" {
		t.Fatalf("remote = %+v", remote)
	}
}

// Headers the caller set stay with the original host across a redirect.
func TestRedirectToAnotherHostDropsCustomHeaders(t *testing.T) {
	var got http.Header
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Range", "bytes 0-0/1")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("x"))
	}))
	defer other.Close()
	// 127.0.0.1 and localhost are different hosts to the redirect check.
	target := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+"/f", http.StatusFound)
	}))
	defer origin.Close()
	cfg := testConfig()
	cfg.Headers = http.Header{"X-Api-Key": {"secret"}, "Referer": {"https://example.com/"}}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Inspect(context.Background(), origin.URL+"/f"); err != nil {
		t.Fatal(err)
	}
	if got.Get("X-Api-Key") != "" || got.Get("Referer") == "" {
		t.Fatalf("redirected request headers = %v", got)
	}
}

func TestDispositionNameIsLenient(t *testing.T) {
	for header, want := range map[string]string{
		`attachment; filename="a b.zip"`:             "a b.zip",
		`attachment; filename=my file.zip`:           "my file.zip",
		`attachment; filename*=UTF-8''%E2%82%AC.txt`: "€.txt",
		`inline`: "",
	} {
		if got := dispositionName(header); got != want {
			t.Errorf("dispositionName(%q) = %q, want %q", header, got, want)
		}
	}
}

// A new limit applies to a running download at once: lowering it leaves no
// debt to sit out, a low limit moves progress steadily, and removing it does
// not wait for bytes reserved at the old speed.
func TestLimitChangesApplyPromptly(t *testing.T) {
	for _, source := range []string{"ranged", "single", "hls"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			srv := &fileServer{data: randomData(t, 8<<20), etag: `"v1"`, noRanges: source == "single"}
			url := srv.start(t).URL
			limiter, reached := rate.NewLimiter(8<<20, bufferSize), int64(1<<20)
			if source == "hls" {
				// The HLS source sizes its reads once per segment, so lowering the
				// limit is smooth from the next segment on. Start with the low one.
				limiter, reached = rate.NewLimiter(64<<10, bufferSize), 200<<10
				stream, server := newHLSServer(t, 4)
				for i := range stream.segments {
					stream.segments[i] = srv.data[i*2<<20 : (i+1)*2<<20]
				}
				url = server.URL + "/v/index.m3u8"
			}
			cfg := testConfig()
			cfg.Limiters = []*rate.Limiter{rate.NewLimiter(rate.Inf, bufferSize), limiter}
			e, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var completed atomic.Int64
			done := make(chan error, 1)
			dest := filepath.Join(t.TempDir(), "out.bin")
			go func() {
				done <- e.Download(t.Context(), url, dest, func(p Progress) { completed.Store(p.Completed) })
			}()
			for completed.Load() < reached {
				time.Sleep(time.Millisecond)
			}

			limiter.SetLimit(64 << 10)
			last, lastAt := completed.Load(), time.Now()
			for began := time.Now(); time.Since(began) < 1500*time.Millisecond; time.Sleep(time.Millisecond) {
				if now := completed.Load(); now != last {
					last, lastAt = now, time.Now()
				} else if gap := time.Since(lastAt); gap > 700*time.Millisecond {
					t.Fatalf("no progress for %v after lowering the limit", gap)
				}
			}

			limiter.SetLimit(rate.Inf)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("still limited 2s after the limit was removed")
			}
		})
	}
}

// The magnet client reserves from the global limiter ahead of time. A download
// that only waited its turn would get a few percent of the shared limit.
func TestLimitIsSharedWithAnotherReservingUser(t *testing.T) {
	server := (&fileServer{data: randomData(t, 16<<20), etag: `"v1"`}).start(t)
	global := rate.NewLimiter(4<<20, bufferSize)
	ctx, cancel := context.WithCancel(t.Context())
	var others, completed atomic.Int64
	for range 5 {
		go func() {
			for ctx.Err() == nil {
				time.Sleep(global.ReserveN(time.Now(), 128<<10).Delay())
				others.Add(128 << 10)
			}
		}()
	}
	cfg := testConfig()
	cfg.Connections = 8
	cfg.Limiters = []*rate.Limiter{global}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(3*time.Second, cancel)
	_ = e.Download(ctx, server.URL, filepath.Join(t.TempDir(), "out.bin"), func(p Progress) { completed.Store(p.Completed) })
	ours, theirs := completed.Load(), others.Load()
	if share := float64(ours) / float64(ours+theirs); share < 0.3 || share > 0.9 {
		t.Fatalf("the download got %.0f%% of the shared limit", 100*share)
	}
}

// Downloads divide the common limit equally, also when some have a limit of
// their own. Before, those with small grants emptied the common limiter before
// it could afford a large one, and an unlimited download got 7%.
func TestCommonLimitIsDividedEqually(t *testing.T) {
	for name, own := range map[string][]rate.Limit{
		"no own limits":      {rate.Inf, rate.Inf, rate.Inf},
		"two of three":       {rate.Inf, 512 << 10, 512 << 10},
		"one nearly as high": {rate.Inf, 943718},
		"four of five":       {rate.Inf, 256 << 10, 256 << 10, 256 << 10, 256 << 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := (&fileServer{data: randomData(t, 16<<20), etag: `"v1"`}).start(t)
			runner, err := NewRunner(testConfig())
			if err != nil {
				t.Fatal(err)
			}
			common := rate.NewLimiter(1<<20, bufferSize)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			completed := make([]atomic.Int64, len(own))
			dir := t.TempDir()
			var downloads sync.WaitGroup
			for i, limit := range own {
				downloads.Go(func() {
					_ = runner.Download(ctx, download.Spec{
						URL: server.URL, Destination: filepath.Join(dir, strconv.Itoa(i)), Connections: 4,
						Limiters: []*rate.Limiter{common, rate.NewLimiter(limit, bufferSize)},
					}, func(p Progress) { completed[i].Store(p.Completed) })
				})
			}
			downloads.Wait()
			var sum int64
			for i := range completed {
				sum += completed[i].Load()
			}
			if sum < 3<<20 {
				t.Errorf("only %d KiB in 4s at 1 MiB/s", sum>>10)
			}
			for i := range completed {
				share := float64(completed[i].Load()) / float64(sum) * float64(len(own))
				if share < 0.75 || share > 1.35 {
					t.Errorf("download %d with own limit %v got %.2f of an equal share", i, own[i], share)
				}
			}
		})
	}
}
