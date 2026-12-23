package manager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/engine"
	"github.com/amemiya02/nimget/internal/proptest"
	"github.com/amemiya02/nimget/internal/secrets"
	"github.com/amemiya02/nimget/internal/store"
)

// probeRunner answers Inspect like the servers of a batch.
type probeRunner struct {
	benchRunner
	inspect func(ctx context.Context, rawURL string) (download.Remote, error)
}

func (r probeRunner) Inspect(ctx context.Context, rawURL string, _ http.Header) (download.Remote, error) {
	return r.inspect(ctx, rawURL)
}

func newBatchManager(t *testing.T, timeout time.Duration, inspect func(context.Context, string) (download.Remote, error)) (*Manager, string) {
	t.Helper()
	sealer, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "nimget.db"), sealer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	root := filepath.Join(dir, "downloads")
	m, err := New(db, probeRunner{inspect: inspect}, Options{DownloadRoots: []string{root}, InspectTimeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	return m, root
}

// A dead link used to hold up everything after it for the whole timeout.
func TestBatchAsksADeadHostOnce(t *testing.T) {
	var asked atomic.Int64
	m, _ := newBatchManager(t, 200*time.Millisecond, func(ctx context.Context, rawURL string) (download.Remote, error) {
		if hostOf(rawURL) == "alive.test" {
			return download.Remote{Filename: "named by server.bin"}, nil
		}
		asked.Add(1)
		<-ctx.Done()
		return download.Remote{}, &url.Error{Op: "Get", URL: rawURL, Err: ctx.Err()}
	})
	var reqs []download.Request
	for i := range 40 {
		host := "dead.test"
		if i%4 == 0 {
			host = "alive.test"
		}
		reqs = append(reqs, download.Request{URL: fmt.Sprintf("https://%s/file-%02d.bin", host, i)})
	}
	var names []string
	m.AddAll(t.Context(), reqs, func(item download.Item, err error) {
		if err != nil {
			t.Error(err)
		}
		names = append(names, filepath.Base(item.Destination))
	})
	if n := asked.Load(); n > batchProbes {
		t.Errorf("a dead host was asked %d times", n)
	}
	for i, name := range names {
		want := fmt.Sprintf("file-%02d.bin", i)
		if i%4 == 0 {
			want = "named by server"
		}
		if !strings.HasPrefix(name, want) {
			t.Errorf("download %d is named %q; want %q", i, name, want)
		}
	}
}

func TestBatchKeepsItsOrderAndReportsEachRefusal(t *testing.T) {
	m, root := newBatchManager(t, time.Second, func(ctx context.Context, rawURL string) (download.Remote, error) {
		// The first answers come last.
		var i int
		_, _ = fmt.Sscanf(rawURL, "https://host.test/%d", &i)
		time.Sleep(time.Duration(20-i) * time.Millisecond)
		return download.Remote{Filename: "same.bin"}, nil
	})
	var reqs []download.Request
	for i := range 20 {
		reqs = append(reqs, download.Request{URL: fmt.Sprintf("https://host.test/%d", i)})
	}
	reqs[3].URL = "ftp://host.test/3"
	reqs[7] = download.Request{URL: testMagnet, Directory: root}
	reqs[11].Directory = filepath.Dir(filepath.Dir(root)) // outside the download folder
	i := 0
	m.AddAll(t.Context(), reqs, func(item download.Item, err error) {
		if refused := i == 3 || i == 11; refused != errors.Is(err, download.ErrInvalidDownload) {
			t.Errorf("request %d: %v", i, err)
		} else if !refused && item.URL != reqs[i].URL && i != 7 {
			t.Errorf("request %d was reported as %s", i, item.URL)
		}
		i++
	})
	if i != len(reqs) {
		t.Fatalf("%d of %d outcomes", i, len(reqs))
	}
	items, err := m.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	last := -1
	for _, item := range items {
		if item.SourceKind == download.SourceMagnet {
			continue
		}
		var n int
		_, _ = fmt.Sscanf(item.URL, "https://host.test/%d", &n)
		if n < last {
			t.Errorf("request %d is queued after %d", n, last)
		}
		last = n
		if seen[item.Destination] {
			t.Errorf("two downloads share %s", item.Destination)
		}
		seen[item.Destination] = true
	}
	if len(items) != len(reqs)-2 {
		t.Fatalf("%d items queued", len(items))
	}
}

func TestCanceledBatchReportsEveryRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	m, _ := newBatchManager(t, time.Minute, func(ctx context.Context, _ string) (download.Remote, error) {
		<-ctx.Done()
		return download.Remote{}, ctx.Err()
	})
	time.AfterFunc(20*time.Millisecond, cancel)
	reqs := make([]download.Request, 50)
	for i := range reqs {
		reqs[i].URL = fmt.Sprintf("https://host-%d.test/file", i)
	}
	reported := 0
	m.AddAll(ctx, reqs, func(_ download.Item, err error) {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("request %d: %v", reported, err)
		}
		reported++
	})
	if reported != len(reqs) {
		t.Fatalf("%d of %d outcomes", reported, len(reqs))
	}
}

// The folder index must agree with a scan while downloads come and go.
func TestPropReservationsStayInStepAsDownloadsLeave(t *testing.T) {
	root := t.TempDir()
	proptest.Check(t, "manager.reservation_churn", 100, func(g *proptest.Gen) error {
		f, reserved, live := new(folders), newReservations(), map[string]string{}
		path := func() string {
			parts := []string{root}
			for range g.IntRange(1, 4) {
				parts = append(parts, proptest.OneOf(g, "a", "b", "c.part"))
			}
			return filepath.Join(parts...)
		}
		for range 60 {
			id := fmt.Sprintf("t%d", g.IntN(8))
			if g.Bool() {
				live[id] = path()
				reserved.set(id, live[id], f)
			} else {
				delete(live, id)
				reserved.set(id, "", f)
			}
			dest, exclude := path(), fmt.Sprintf("t%d", g.IntN(8))
			want := false
			for id, other := range live {
				want = want || id != exclude && reservationsClash(f, other, dest)
			}
			if got := reserved.owner(dest, f.orSelf(filepath.Dir(dest)), exclude); (got != "") != want {
				return fmt.Errorf("owner(%s, not %s) = %q; clash = %v among %v", dest, exclude, got, want, live)
			}
		}
		for id := range live {
			reserved.remove(id)
		}
		if len(reserved.children) != 0 || len(reserved.owners) != 0 {
			return fmt.Errorf("left behind: %v %v", reserved.children, reserved.owners)
		}
		return nil
	})
}

// One link of a server can lead to another one that is down, or be answered
// with "come back later". Neither says anything about the other links.
func TestBatchBlamesOnlyTheServerThatDidNotAnswer(t *testing.T) {
	dead, err := net.Listen("tcp", "127.0.0.1:0") // accepts and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer dead.Close()
	var asked atomic.Int64
	go func() {
		for {
			conn, err := dead.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			defer conn.Close()
		}
	}()
	alive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "http://"+dead.Addr().String()+"/x", http.StatusFound)
		case "/busy":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.Header().Set("Content-Disposition", `attachment; filename="named.bin"`)
			_, _ = w.Write([]byte("x"))
		}
	}))
	defer alive.Close()
	runner, err := engine.NewRunner(engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := newBatchManager(t, 3*time.Second, nil) // a busy computer is no dead server
	m.runner = runner
	reqs := make([]download.Request, 10*batchProbes)
	for i := range reqs {
		reqs[i].URL = fmt.Sprintf("%s/%d", alive.URL, i)
		if i < batchProbes { // so that the others come after their answers
			reqs[i].URL = alive.URL + []string{"/moved", "/busy", "/moved"}[i%3]
		}
		if i%2 == 1 && i >= batchProbes {
			reqs[i].URL = fmt.Sprintf("http://%s/%d", dead.Addr(), i)
		}
	}
	i := 0
	m.AddAll(t.Context(), reqs, func(item download.Item, err error) {
		if err != nil {
			t.Error(err)
		}
		named := strings.HasPrefix(filepath.Base(item.Destination), "named")
		if want := i >= batchProbes && i%2 == 0; named != want {
			t.Errorf("%s was saved as %s", item.URL, filepath.Base(item.Destination))
		}
		i++
	})
	if n := asked.Load(); n > 2*batchProbes {
		t.Errorf("the dead server was asked %d times", n)
	}
}

// Adding a download holds the lock of the whole queue, so it must not wait
// there for a folder on a slow share that another link of the batch uses.
func TestSlowFolderHoldsUpNoOther(t *testing.T) {
	block, reading := make(chan struct{}), make(chan struct{})
	defer close(block)
	f := &folders{real: map[string]func() (string, error){
		"slow": func() (string, error) { close(reading); <-block; return "slow", nil },
	}}
	go f.resolve("slow")
	<-reading
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.resolve(t.TempDir())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a folder waits for another one")
	}
}

// A server that wants more time than there is used to take all of it from
// every link.
func TestBatchDoesNotWaitForABusyServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	runner, err := engine.NewRunner(engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := newBatchManager(t, time.Minute, nil)
	m.runner = runner
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	m.AddAll(ctx, []download.Request{{URL: server.URL + "/file.bin"}}, func(item download.Item, err error) {
		if err != nil || filepath.Base(item.Destination) != "file.bin" {
			t.Errorf("%s, %v", item.Destination, err)
		}
	})
}

func TestServersDifferByPort(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"https://Host.test/a", "https://host.test:443/b", true},
		{"http://host.test/", "https://host.test/", false},
		{"http://host.test/", "http://host.test:8080/", false},
	} {
		if same := serverOf(tc.a) == serverOf(tc.b); same != tc.same {
			t.Errorf("%s and %s: same server = %v", tc.a, tc.b, same)
		}
	}
}

// A folder on a share that does not answer must not stop the whole queue, whose
// lock enqueue holds.
func TestEnqueueReadsNoFolder(t *testing.T) {
	m, root := newBatchManager(t, time.Second, func(context.Context, string) (download.Remote, error) {
		return download.Remote{Filename: "named.bin"}, nil
	})
	// The place of a file that exists is found in another way.
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "named.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]download.Request{
		"category":    {URL: "https://host.test/1"},
		"folder":      {URL: "https://host.test/2", Directory: filepath.Join(root, "sub")},
		"destination": {URL: "https://host.test/3", Destination: filepath.Join(root, "other", "x.bin")},
	} {
		f := new(folders)
		p, err := m.place(t.Context(), f, req, m.inspectWithin(time.Second), "")
		if err != nil {
			t.Fatal(err)
		}
		known := len(f.real)
		if _, err := m.enqueue(t.Context(), f, p, m.create); err != nil {
			t.Fatal(err)
		}
		if len(f.real) != known {
			t.Errorf("%s: %d folders were read under the lock", name, len(f.real)-known)
		}
	}
}
