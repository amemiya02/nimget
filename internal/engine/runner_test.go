package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
)

func TestRunnerDownloadsWithDynamicRanges(t *testing.T) {
	data := make([]byte, 2<<20)
	for i := range data {
		data[i] = byte(i % 251)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"runner-v1"`)
		w.Header().Set("Accept-Ranges", "bytes")
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(data)))
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[:1])
			return
		}
		if rangeHeader == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		parts := strings.Split(strings.TrimPrefix(rangeHeader, "bytes="), "-")
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		body := data[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	runner, err := NewRunner(Config{Connections: 4, MinSplitSize: 256 << 10, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "runner.bin")
	if err := runner.Download(context.Background(), download.Spec{URL: server.URL, Destination: dest}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("dynamic runner output differs")
	}
	for _, suffix := range []string{".part", ".part.meta", ".lock"} {
		if _, err := os.Stat(dest + suffix); !os.IsNotExist(err) {
			t.Fatalf("temporary file remains: %s", dest+suffix)
		}
	}
}

const loginPage = "<html>Please sign in again</html>"

func serveLoginPage(w http.ResponseWriter) {
	w.Header().Del("ETag")
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Length", strconv.Itoa(len(loginPage)))
	_, _ = w.Write([]byte(loginPage))
}

// resumeKnown resumes through a Runner as the manager does, with the size an
// earlier run learned, and returns every progress report.
func resumeKnown(t *testing.T, url, dest string, size int) ([]Progress, error) {
	t.Helper()
	runner, err := NewRunner(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reports []Progress
	err = runner.Download(t.Context(), download.Spec{URL: url, Destination: dest, KnownSize: int64(size)}, func(p Progress) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, p)
	})
	return reports, err
}

// An expired session answers a resume with a complete, much smaller page. It
// must not replace the bytes already saved, nor their counts.
func TestResumeKeepsSavedBytesFromAnotherSize(t *testing.T) {
	data := randomData(t, 4<<20)
	var expired atomic.Bool
	var problem atomic.Bool // answer with an error document instead of a page
	srv := &fileServer{data: data, etag: `"v1"`, piece: 64 << 10, pause: 2 * time.Millisecond}
	srv.fault = func(w http.ResponseWriter, _ *http.Request, _, _, _ int64) bool {
		if problem.Load() {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"error":"expired"}`))
		} else if expired.Load() {
			serveLoginPage(w)
		}
		return expired.Load()
	}
	server := srv.start(t)
	dest := filepath.Join(t.TempDir(), "out.bin")
	if err := cancelAfter(t, testConfig(), srv, server.URL, dest, 2<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run error = %v; want context.Canceled", err)
	}
	saved := map[string][]byte{}
	for _, path := range []string{dest + ".part", dest + ".part.meta"} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		saved[path] = content
	}

	expired.Store(true)
	for _, size := range []int{len(data), 0} { // a queued download and the command line
		problem.Store(false)
		reports, err := resumeKnown(t, server.URL, dest, size)
		if !errors.Is(err, download.ErrWebPage) || (size > 0 && len(reports) != 0) {
			t.Fatalf("resume into a login page: error %v, progress %v; want ErrWebPage and none", err, reports)
		}
		problem.Store(true)
		if _, err := resumeKnown(t, server.URL, dest, size); !errors.Is(err, download.ErrRestartRequired) {
			t.Fatalf("resume into an error document: %v; want ErrRestartRequired", err)
		}
	}
	for path, want := range saved {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s changed (read error %v)", path, err)
		}
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists after a refused resume: %v", err)
	}

	expired.Store(false)
	problem.Store(false)
	if _, err := resumeKnown(t, server.URL, dest, len(data)); err != nil {
		t.Fatal(err)
	}
	requireFile(t, dest, data)
}

// The size check leaves the rules for a source of the same size alone: a date
// still resumes, and without a validator the download starts over by itself.
func TestResumeOfTheSameSizeNeedsNoConfirmation(t *testing.T) {
	data := randomData(t, 4<<20)
	for name, tc := range map[string]struct {
		lastModified string
		resumes      bool
	}{
		"last-modified only": {"Sun, 27 Sep 2026 12:00:00 GMT", true},
		"no validator":       {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := &fileServer{data: data, lastModified: tc.lastModified, piece: 64 << 10, pause: 2 * time.Millisecond}
			server := srv.start(t)
			dest := filepath.Join(t.TempDir(), "out.bin")
			if err := cancelAfter(t, testConfig(), srv, server.URL, dest, 2<<20); !errors.Is(err, context.Canceled) {
				t.Fatalf("first run error = %v; want context.Canceled", err)
			}
			before := srv.sent.Load()
			if _, err := resumeKnown(t, server.URL, dest, len(data)); err != nil {
				t.Fatal(err)
			}
			requireFile(t, dest, data)
			if resumed := srv.sent.Load()-before < int64(len(data)); resumed != tc.resumes {
				t.Fatalf("resumed = %v, want %v", resumed, tc.resumes)
			}
		})
	}
}

// The session can also expire between the probe and the request that replaces
// its failed body.
func TestSingleStreamRefusesAnotherSizeAfterTheProbe(t *testing.T) {
	data := randomData(t, 64<<10)
	srv := &fileServer{data: data, noRanges: true}
	srv.fault = func(w http.ResponseWriter, _ *http.Request, _, _, n int64) bool {
		if n > 1 {
			serveLoginPage(w)
			return true
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data[:1024]) // the server closes the short response
		return true
	}
	server := srv.start(t)
	dest := filepath.Join(t.TempDir(), "out.bin")
	reports, err := resumeKnown(t, server.URL, dest, len(data))
	if !errors.Is(err, download.ErrWebPage) {
		t.Fatalf("error = %v; want ErrWebPage", err)
	}
	for _, p := range reports {
		if p.Total != int64(len(data)) {
			t.Fatalf("reported the size of another source: %+v", p)
		}
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists after a refused source: %v", err)
	}
}

// A laptop that joins a hotel network in the middle of a download gets its
// login page for every request, also when nothing was known before this run.
func TestLoginPageDuringTheFirstRun(t *testing.T) {
	for _, c := range []struct{ noRanges, refreshed bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		noRanges := c.noRanges
		t.Run(fmt.Sprintf("%+v", c), func(t *testing.T) {
			data := randomData(t, 4<<20)
			srv := &fileServer{data: data, etag: `"v1"`, noRanges: noRanges, piece: 64 << 10, pause: 2 * time.Millisecond}
			srv.cutAt.Store(2 << 20)
			srv.fault = func(w http.ResponseWriter, _ *http.Request, _, _, _ int64) bool {
				if srv.cut.Load() {
					serveLoginPage(w)
				}
				return srv.cut.Load()
			}
			server := srv.start(t)
			dest := filepath.Join(t.TempDir(), "movie.mkv")
			runner, err := NewRunner(testConfig())
			if err != nil {
				t.Fatal(err)
			}
			spec := download.Spec{URL: server.URL, Destination: dest, ValidateSource: c.refreshed}
			err = runner.Download(t.Context(), spec, nil)
			if _, statErr := os.Stat(dest); !errors.Is(err, download.ErrWebPage) || !os.IsNotExist(statErr) {
				t.Fatalf("error %v, destination %v; want ErrWebPage and no file", err, statErr)
			}
			srv.cut.Store(false)
			spec.ValidateSource = false // the queue drops it once a source was accepted
			before := srv.sent.Load()
			if err := runner.Download(t.Context(), spec, nil); err != nil {
				t.Fatal(err)
			}
			requireFile(t, dest, data)
			if sent := srv.sent.Load() - before; !noRanges && sent > 3<<20 {
				t.Fatalf("sent %d bytes after the login; the saved ones were lost", sent)
			}
		})
	}
}

// A link can expire in the middle of its first run and lead to a clip or a
// document that says so. A queued download must not record that as the file.
func TestAnotherFileDuringTheFirstRun(t *testing.T) {
	for _, noRanges := range []bool{false, true} {
		t.Run(fmt.Sprintf("noRanges=%v", noRanges), func(t *testing.T) {
			data := randomData(t, 4<<20)
			srv := &fileServer{data: data, etag: `"v1"`, noRanges: noRanges, piece: 64 << 10, pause: 2 * time.Millisecond}
			srv.cutAt.Store(2 << 20)
			srv.fault = func(w http.ResponseWriter, r *http.Request, _, _, _ int64) bool {
				if srv.cut.Load() {
					w.Header().Set("ETag", `"expired"`)
					if noRanges {
						r.Header.Del("Range")
					}
					http.ServeContent(w, r, "expired.mp4", time.Time{}, strings.NewReader("this link has expired"))
				}
				return srv.cut.Load()
			}
			server := srv.start(t)
			dest := filepath.Join(t.TempDir(), "movie.mp4")
			runner, err := NewRunner(testConfig())
			if err != nil {
				t.Fatal(err)
			}
			spec := download.Spec{URL: server.URL, Destination: dest}
			err = runner.Download(t.Context(), spec, nil)
			if _, statErr := os.Stat(dest); !errors.Is(err, download.ErrRestartRequired) || !os.IsNotExist(statErr) {
				t.Fatalf("error %v, destination %v; want ErrRestartRequired and no file", err, statErr)
			}
			srv.cut.Store(false)
			before := srv.sent.Load()
			if err := runner.Download(t.Context(), spec, nil); err != nil {
				t.Fatal(err)
			}
			requireFile(t, dest, data)
			if sent := srv.sent.Load() - before; !noRanges && sent > 3<<20 {
				t.Fatalf("sent %d bytes once the link was right again; the saved ones were lost", sent)
			}
		})
	}
}

// Saved bytes are kept until the user restarts, but not once they are known to
// be wrong: they would fail the checksum again on every try.
func TestWrongChecksumDiscardsProvenBytes(t *testing.T) {
	data := randomData(t, 4<<20)
	srv := &fileServer{data: data, etag: `"v1"`, piece: 64 << 10, pause: time.Millisecond}
	srv.cutAt.Store(2 << 20)
	dest := filepath.Join(t.TempDir(), "out.bin")
	config := testConfig()
	config.MaxAttempts = 1
	runner, err := NewRunner(config)
	if err != nil {
		t.Fatal(err)
	}
	spec := download.Spec{URL: srv.start(t).URL, Destination: dest, ResumeKey: "task"}
	if err := runner.Download(t.Context(), spec, nil); err == nil {
		t.Fatal("the first run finished")
	}
	if _, err := os.Stat(dest + ".part"); err != nil {
		t.Fatal(err)
	}
	srv.cut.Store(false)
	spec.ValidateSource, spec.KnownSize = true, int64(len(data))
	spec.Checksum = "sha256:" + strings.Repeat("0", 64)
	if err := runner.Download(t.Context(), spec, nil); err == nil {
		t.Fatal("a wrong checksum was accepted")
	}
	for _, path := range []string{dest, dest + ".part", dest + ".part.meta"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", path, err)
		}
	}
}

// An answer without a length can only be judged by its end. One that is too
// short is a lost connection, so the queue tries again.
func TestShortAnswerWithoutLengthIsALostConnection(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Length", "4096")
			panic(http.ErrAbortHandler)
		}
		_ = http.NewResponseController(w).Flush()
		serveLoginPage(w)
	}))
	defer server.Close()
	e, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "movie.mkv")
	j := &job{engine: e, url: server.URL, dest: dest, part: dest + ".part", meta: dest + ".part.meta", identity: server.URL, progress: startProgress(nil, 0), segments: e.cfg.SegmentClient}
	if _, _, err := j.single(t.Context(), probeInfo{size: 4096}, &singleStream{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("error = %v; want io.ErrUnexpectedEOF", err)
	}
}

// A server may name the size of a file only sometimes, for example when it is
// not cached. The end of such an answer decides whether it is the file.
func TestAnswerWithoutItsSize(t *testing.T) {
	data := randomData(t, 1<<20)
	for name, tc := range map[string]struct {
		body []byte
		want error
	}{
		"the file":         {data, nil},
		"a short document": {[]byte(`{"error":"try later"}`), io.ErrUnexpectedEOF},
		"a longer file":    {append(slices.Clone(data), data...), download.ErrRestartRequired},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/octet-stream")
				_ = http.NewResponseController(w).Flush()
				_, _ = w.Write(tc.body)
			}))
			defer server.Close()
			dest := filepath.Join(t.TempDir(), "out.bin")
			_, err := resumeKnown(t, server.URL, dest, len(data))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v; want %v", err, tc.want)
			}
			if tc.want == nil {
				requireFile(t, dest, data)
			} else if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatalf("destination exists after a refused answer: %v", err)
			}
			if n := requests.Load(); errors.Is(tc.want, download.ErrRestartRequired) && n > 2 {
				t.Fatalf("the other file was requested %d times", n)
			}
		})
	}
}

// A server that names the size only in the full answer can change the file too.
// The user must be able to start over.
func TestNewSizeAfterAnUnknownOneIsRestartable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-0/*")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
			return
		}
		w.Header().Set("Content-Length", "5000")
		_, _ = w.Write(make([]byte, 5000))
	}))
	defer server.Close()
	if _, err := resumeKnown(t, server.URL, filepath.Join(t.TempDir(), "out.bin"), 9000); !errors.Is(err, download.ErrRestartRequired) {
		t.Fatalf("error = %v; want ErrRestartRequired", err)
	}
}

// Another download may have left part of a stream beside the same name. It is
// neither touched nor in the way.
func TestWorkOfAnotherStreamIsNotInTheWay(t *testing.T) {
	stream, server := newHLSServer(t, 4)
	stream.failFrom.Store(2)
	dest := filepath.Join(t.TempDir(), "out.bin")
	cfg := testConfig()
	cfg.MaxAttempts, cfg.ResumeKey = 1, "the stream"
	if err := run(t, cfg, server.URL+"/v/index.m3u8", dest); err == nil {
		t.Fatal("the stream finished without all segments")
	}
	data := randomData(t, 1<<20)
	file := (&fileServer{data: data, etag: `"v1"`}).start(t)
	runner, err := NewRunner(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, refreshed := range []bool{false, true} {
		if err := runner.Download(t.Context(), download.Spec{URL: file.URL, Destination: dest, ResumeKey: "the file", ValidateSource: refreshed}, nil); err != nil {
			t.Fatalf("refreshed=%v: %v", refreshed, err)
		}
		requireFile(t, dest, data)
		if err := os.Remove(dest); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dest+".hls", "state.json")); err != nil {
		t.Fatalf("the work of the stream is gone: %v", err)
	}
}

// A web page is a fair answer when a page was asked for, and its size may vary.
func TestDownloadedPageMayChangeItsSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { serveLoginPage(w) }))
	defer server.Close()
	dest := filepath.Join(t.TempDir(), "index.HTML")
	if _, err := resumeKnown(t, server.URL, dest, 4<<20); err != nil {
		t.Fatal(err)
	}
	requireFile(t, dest, []byte(loginPage))
}

// A retry after a refused source must not discard saved bytes. At the same URL
// it accepts the proof that a plain resume accepts, and no less.
func TestStrictResumeAtTheSameURL(t *testing.T) {
	data := randomData(t, 4<<20)
	for name, tc := range map[string]struct {
		change func(*fileServer)
		want   error
	}{
		"the same date":  {func(*fileServer) {}, nil},
		"a newer date":   {func(s *fileServer) { s.lastModified = "Mon, 28 Sep 2026 12:00:00 GMT" }, download.ErrRestartRequired},
		"no date at all": {func(s *fileServer) { s.lastModified = "" }, download.ErrRestartRequired},
		"no ranges":      {func(s *fileServer) { s.noRanges = true }, download.ErrRestartRequired},
	} {
		t.Run(name, func(t *testing.T) {
			srv := &fileServer{data: data, lastModified: "Sun, 27 Sep 2026 12:00:00 GMT", piece: 64 << 10, pause: 2 * time.Millisecond}
			server := srv.start(t)
			dest := filepath.Join(t.TempDir(), "out.bin")
			if err := cancelAfter(t, testConfig(), srv, server.URL, dest, 2<<20); !errors.Is(err, context.Canceled) {
				t.Fatalf("first run error = %v; want context.Canceled", err)
			}
			part, err := os.ReadFile(dest + ".part")
			if err != nil {
				t.Fatal(err)
			}
			srv.mu.Lock()
			tc.change(srv)
			srv.mu.Unlock()
			before := srv.sent.Load()
			cfg := testConfig()
			cfg.ValidateSource = true
			if err := run(t, cfg, server.URL, dest); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				requireFile(t, dest+".part", part)
				return
			}
			requireFile(t, dest, data)
			if sent := srv.sent.Load() - before; sent >= int64(len(data)) {
				t.Fatalf("sent all %d bytes again", sent)
			}
		})
	}
}

func TestOfflineResumeReportsNoProgress(t *testing.T) {
	server := (&fileServer{}).start(t)
	server.Close()
	reports, err := resumeKnown(t, server.URL, filepath.Join(t.TempDir(), "out.bin"), 4<<20)
	if err == nil || len(reports) != 0 {
		t.Fatalf("error %v, progress %v; want a failure without progress", err, reports)
	}
}

// Some servers send the probed byte as 200 with a Content-Range. Its length is
// not the size of the file, which would refuse every later resume.
func TestPartialBodySentAs200HasTheSizeOfTheFile(t *testing.T) {
	data := randomData(t, 64<<10)
	srv := &fileServer{data: data, noRanges: true}
	srv.fault = func(w http.ResponseWriter, r *http.Request, _, _, _ int64) bool {
		if r.Header.Get("Range") == "" {
			return false
		}
		w.Header().Set("Content-Range", "bytes 0-0/"+strconv.Itoa(len(data)))
		w.Header().Set("Content-Length", "1")
		_, _ = w.Write(data[:1])
		return true
	}
	server := srv.start(t)
	runner, err := NewRunner(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if remote, err := runner.Inspect(t.Context(), server.URL, nil); err != nil || remote.Size != int64(len(data)) {
		t.Fatalf("inspected size %d, error %v; want %d", remote.Size, err, len(data))
	}
	dest := filepath.Join(t.TempDir(), "out.bin")
	if _, err := resumeKnown(t, server.URL, dest, len(data)); err != nil {
		t.Fatal(err)
	}
	requireFile(t, dest, data)
}
