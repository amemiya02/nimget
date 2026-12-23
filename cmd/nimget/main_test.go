package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/client"
	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/service"
	"github.com/amemiya02/nimget/internal/settings"
	"github.com/spf13/cobra"
)

const mainEnv = "NIMGET_TEST_RUN_MAIN"

// TestMain lets the test binary act as the nimget executable in child processes.
func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func nimget(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), mainEnv+"=1")
	return cmd
}

// throttledServer serves a deterministic file with ranges and a strong ETag,
// at about 2 MiB/s per connection, and counts the body bytes it sends.
func throttledServer(t *testing.T, data []byte, sent *atomic.Int64) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"e2e-v1"`)
		w.Header().Set("Accept-Ranges", "bytes")
		start, end := 0, len(data)-1
		status := http.StatusOK
		if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
			first, last, _ := strings.Cut(spec, "-")
			start, _ = strconv.Atoi(first)
			if last != "" {
				end, _ = strconv.Atoi(last)
			}
			status = http.StatusPartialContent
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		}
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(status)
		const piece = 256 << 10
		for offset := start; offset <= end; offset += piece {
			stop := min(offset+piece, end+1)
			n, err := w.Write(data[offset:stop])
			sent.Add(int64(n))
			if err != nil {
				return
			}
			if stop-offset == piece {
				time.Sleep(125 * time.Millisecond)
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

type serviceProcess struct {
	cmd     *exec.Cmd
	client  *client.Client
	address string
}

func startServiceProcess(t *testing.T, dir, root string) *serviceProcess {
	t.Helper()
	tokenPath := filepath.Join(dir, "token")
	cmd := nimget("service",
		"--listen", "127.0.0.1:0",
		"--database", filepath.Join(dir, "nimget.db"),
		"--token-file", tokenPath,
		"--download-root", root,
		"--log-level", "error",
	)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("service did not report its address: %v", err)
	}
	address, ok := strings.CutPrefix(strings.TrimSpace(line), "nimget service listening on ")
	if !ok {
		t.Fatalf("unexpected service output %q", line)
	}
	token, err := service.ReadToken(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	return &serviceProcess{cmd: cmd, address: "http://" + address, client: client.New("http://"+address, token, nil)}
}

func (p *serviceProcess) item(t *testing.T) download.Item {
	t.Helper()
	items, err := p.client.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v; want exactly one", items)
	}
	return items[0]
}

func TestAddCommandQueuesMagnetInSelectedDirectory(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "downloads")
	svc := startServiceProcess(t, dir, root)
	prefs, err := svc.client.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	prefs.Proxy = netproxy.Config{Mode: netproxy.ModeManual, URL: "http://127.0.0.1:1"}
	if _, err := svc.client.PutSettings(t.Context(), prefs); err != nil {
		t.Fatal(err)
	}
	const v1 = "urn:btih:0123456789abcdef0123456789abcdef01234567"
	const v2 = "urn:btmh:1220a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	const tracker = "&tr=http%3A%2F%2F127.0.0.1%3A1%2Fannounce"
	link := "magnet:?xt=" + v2 + "&xt=" + v1 + tracker
	cmd := nimget("--address", svc.address, "--token-file", filepath.Join(dir, "token"), "add", link, "--dir", filepath.Join("downloads", "magnets"))
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nimget add magnet: %v: %s", err, output)
	}
	var item download.Item
	if err := json.Unmarshal(output, &item); err != nil {
		t.Fatal(err)
	}
	wantParent, wantErr := os.Stat(dir)
	gotDirectory := filepath.Dir(item.Directory)
	gotParent, gotErr := os.Stat(filepath.Dir(gotDirectory))
	if wantErr != nil || gotErr != nil || !os.SameFile(wantParent, gotParent) || filepath.Base(gotDirectory) != "downloads" || filepath.Base(item.Directory) != "magnets" {
		t.Fatalf("save directory = %q; want magnets under %q (%v, %v)", item.Directory, root, gotErr, wantErr)
	}
	if item.SourceKind != download.SourceMagnet || item.Status != download.StatusQueued || svc.item(t).ID != item.ID {
		t.Fatalf("unexpected magnet submission: %+v", item)
	}
	repeated, err := svc.client.Add(t.Context(), download.Request{URL: "magnet:?xt=" + v1 + "&xt=" + v2 + tracker})
	if err != nil || repeated.ID != item.ID {
		t.Fatalf("service intake disagreed with CLI: %+v, %v", repeated, err)
	}
	if item.Phase != download.PhaseProxyBlocked {
		t.Fatalf("nimget add did not surface the proxy block: %+v", item)
	}
	if err := svc.client.Pause(t.Context(), item.ID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		flag string
		want bool
	}{{"--allow-direct", true}, {"--allow-direct=false", false}} {
		cmd := nimget("--address", svc.address, "--token-file", filepath.Join(dir, "token"), "set", item.ID, change.flag)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("nimget set %s: %v: %s", change.flag, err, output)
		}
		if got := svc.item(t).DirectConnectionAllowed; got != change.want {
			t.Fatalf("nimget set %s saved consent %t, want %t", change.flag, got, change.want)
		}
	}
}

func TestServiceResumesAfterKill(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end crash test takes several seconds")
	}
	// Eight connections at about 2 MiB/s each need about 8 s for 128 MiB, so
	// half the file is written and checkpointed well before the kill.
	data := make([]byte, 128<<20)
	for i := range data {
		data[i] = byte(i % 251)
	}
	var sent atomic.Int64
	server := throttledServer(t, data, &sent)

	dir := t.TempDir()
	root := filepath.Join(dir, "downloads")
	dest := filepath.Join(root, "big.bin")

	first := startServiceProcess(t, dir, root)
	if _, err := first.client.Add(context.Background(), download.Request{URL: server.URL + "/big.bin", Destination: dest}); err != nil {
		t.Fatal(err)
	}
	// The server's byte count is a precise, poll-free signal of progress.
	deadline := time.Now().Add(30 * time.Second)
	for sent.Load() < 64<<20 {
		if time.Now().After(deadline) {
			t.Fatalf("half the file was not sent: %+v", first.item(t))
		}
		time.Sleep(50 * time.Millisecond)
	}
	halfway := time.Now()
	// Checkpoints are written every 2 s; wait for one after the halfway mark.
	for {
		info, err := os.Stat(dest + ".part.meta")
		if err == nil && info.ModTime().After(halfway) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no checkpoint after the halfway mark: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if item := first.item(t); item.Status != download.StatusRunning {
		t.Fatalf("download no longer running before the kill: %+v", item)
	}
	if err := first.cmd.Process.Kill(); err != nil { // SIGKILL / TerminateProcess
		t.Fatal(err)
	}
	_ = first.cmd.Wait()
	sentBeforeKill := sent.Load()

	second := startServiceProcess(t, dir, root)
	deadline = time.Now().Add(60 * time.Second)
	for {
		item := second.item(t)
		if item.Status == download.StatusCompleted {
			break
		}
		if item.Status == download.StatusFailed || time.Now().After(deadline) {
			t.Fatalf("download after restart = %+v", item)
		}
		time.Sleep(100 * time.Millisecond)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("resumed file differs from the source")
	}
	if sentBeforeKill >= int64(len(data)) {
		t.Fatalf("the whole file was sent before the kill; the test did not interrupt anything")
	}
	resent := sent.Load() - sentBeforeKill
	if resent >= int64(len(data)) {
		t.Fatalf("restart re-downloaded %d of %d bytes; checkpointed chunks were not reused", resent, len(data))
	}
	t.Logf("sent %d bytes before the kill, %d after restart (file is %d)", sentBeforeKill, resent, len(data))
	for _, suffix := range []string{".part", ".part.meta", ".lock"} {
		if _, err := os.Stat(dest + suffix); err == nil {
			t.Errorf("temporary file %s remains", dest+suffix)
		}
	}
}

// Another file behind the URL must not replace the saved bytes, and following
// the advice in the error must be enough to go on.
func TestDownloadExplainsHowToStartOver(t *testing.T) {
	old, replaced := bytes.Repeat([]byte("old "), 1<<20), []byte("another file")
	var other atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if other.Load() {
			_, _ = w.Write(replaced)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		http.ServeContent(&cutWriter{ResponseWriter: w, left: 1 << 20}, r, "", time.Time{}, bytes.NewReader(old))
	}))
	defer server.Close()
	dest := filepath.Join(t.TempDir(), "file.bin")
	run := func() error {
		cmd := newDownloadCommand()
		cmd.SetArgs([]string{server.URL, dest, "--attempts", "1", "--connections", "1", "--proxy", "none"})
		cmd.SetErr(io.Discard)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		return cmd.ExecuteContext(t.Context())
	}
	if err := run(); err == nil {
		t.Fatal("a cut transfer was reported as complete")
	}
	other.Store(true)
	err := run()
	if err == nil || !strings.Contains(err.Error(), "delete "+dest+".part and "+dest+".part.meta") {
		t.Fatalf("error %v does not say how to start over", err)
	}
	for _, suffix := range []string{".part", ".part.meta"} {
		if err := os.Remove(dest + suffix); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, replaced) {
		t.Fatalf("got %q, %v", got, err)
	}
}

// cutWriter drops the connection after a number of bytes.
type cutWriter struct {
	http.ResponseWriter
	left int
}

func (w *cutWriter) Write(p []byte) (int, error) {
	if w.left < len(p) {
		_, _ = w.ResponseWriter.Write(p[:w.left])
		_ = http.NewResponseController(w.ResponseWriter).Flush()
		panic(http.ErrAbortHandler)
	}
	w.left -= len(p)
	return w.ResponseWriter.Write(p)
}

func TestIDCommandsHandleEveryDownloadAndExplainFailures(t *testing.T) {
	dir := t.TempDir()
	p := startServiceProcess(t, dir, dir)
	cfg, err := p.client.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A closed queue window keeps the downloads queued.
	now := time.Now()
	cfg.Schedule = settings.Schedule{Start: now.Add(time.Hour).Format("15:04"), Stop: now.Add(2 * time.Hour).Format("15:04")}
	if _, err := p.client.PutSettings(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, name := range []string{"a.bin", "b.bin"} {
		item, err := p.client.Add(t.Context(), download.Request{URL: "http://127.0.0.1:9/" + name, Destination: filepath.Join(dir, name)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	run := func(address string, args ...string) (string, error) {
		out, err := nimget(append([]string{"--address", address, "--token-file", filepath.Join(dir, "token")}, args...)...).CombinedOutput()
		return string(out), err
	}

	out, err := run(p.address, "pause", ids[0], "missing", ids[1])
	if err == nil || !strings.HasPrefix(out, "missing: Download not found") {
		t.Errorf("pause = %q, %v; want the one failure explained", out, err)
	}
	items, err := p.client.List(t.Context())
	if err != nil || len(items) != 2 || items[0].Status != download.StatusPaused || items[1].Status != download.StatusPaused {
		t.Errorf("after pause: %+v, %v; want both paused", items, err)
	}
	if out, err := run(p.address, "restart", ids[0]); err == nil || !strings.Contains(out, "does not require a restart") {
		t.Errorf("restart = %q, %v", out, err)
	}
	if out, err := run(p.address, "delete", ids[0], ids[1]); err != nil {
		t.Errorf("delete = %q, %v", out, err)
	}
	if out, err := run(p.address, "list"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("list through a pipe = %q, %v; want JSON", out, err)
	}
	closed := httptest.NewServer(nil)
	closed.Close()
	if out, err := run(closed.URL, "list"); err == nil || !strings.Contains(out, "start it with 'nimget service'") {
		t.Errorf("list without a service = %q, %v", out, err)
	}
}

func TestWriteTable(t *testing.T) {
	retryAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local)
	var out strings.Builder
	err := writeTable(&out, []download.Item{
		{ID: "one", Status: download.StatusRunning, Completed: 999, Total: 1000, Destination: "/downloads/a.iso"},
		{ID: "two", Status: download.StatusQueued, Total: -1, RetryAt: retryAt, Destination: "/downloads/b.iso", Error: "bad\x1b[31m\nanswer"},
		{ID: "three", Status: download.StatusQueued, SourceKind: download.SourceMagnet, Phase: download.PhaseProxyBlocked},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	want := [][]string{
		{"ID", "STATUS", "DONE", "SIZE", "NAME", "ERROR"},
		{"one", "running", "99%", "1000 B", "a.iso"},
		{"two", "queued until 03:04:05", "0 B", "?", "b.iso", "bad [31m answer"},
		{"three", "queued (" + string(download.PhaseProxyBlocked) + ")", "0 B", "?", "?"},
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines:\n%s", len(lines), out.String())
	}
	for i, cells := range want {
		if got := regexp.MustCompile(` {2,}`).Split(strings.TrimSpace(lines[i]), -1); !slices.Equal(got, cells) {
			t.Errorf("line %d = %q; want %q", i, got, cells)
		}
	}
}

func TestVersionCommand(t *testing.T) {
	out, err := nimget("version").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "nimget dev (commit none") {
		t.Fatalf("version output = %q, %v", out, err)
	}
}

func TestParseSpeedAndPriority(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "500": 500, "500K": 500 << 10, "2m": 2 << 20, "1.5M": 3 << 19, "1G/s": 1 << 30, "4KB": 4096} {
		if got, err := parseSpeed(in); err != nil || got != want {
			t.Errorf("parseSpeed(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"-1", "fast", "2T"} {
		if _, err := parseSpeed(bad); err == nil {
			t.Errorf("parseSpeed(%q) accepted", bad)
		}
	}
	if p, err := parsePriority("HIGH"); err != nil || p != 1 {
		t.Fatalf("parsePriority = %d, %v", p, err)
	}
	if _, err := parsePriority("urgent"); err == nil {
		t.Fatal("unknown priority accepted")
	}
}

func TestQueueCommandsKeepSourceCredentialsOutOfSharedOutput(t *testing.T) {
	dir := t.TempDir()
	p := startServiceProcess(t, dir, dir)
	cfg, err := p.client.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cfg.Schedule = settings.Schedule{Start: now.Add(time.Hour).Format("15:04"), Stop: now.Add(2 * time.Hour).Format("15:04")}
	if _, err := p.client.PutSettings(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/path-secret/file-secret.zip?sig=query-secret" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("expected bytes"))
	}))
	defer fixture.Close()
	url := fixture.URL + "/path-secret/file-secret.zip?sig=query-secret"
	if _, err := p.client.Add(t.Context(), download.Request{URL: url, Headers: map[string]string{"Cookie": "cookie-secret"}}); err != nil {
		t.Fatal(err)
	}

	command := func(args ...string) *exec.Cmd {
		return nimget(append([]string{"--address", p.address, "--token-file", filepath.Join(dir, "token")}, args...)...)
	}
	summary, err := command("export").CombinedOutput()
	if err != nil || !bytes.Contains(summary, []byte(`"mode": "summary"`)) {
		t.Fatalf("export summary: %v, %s", err, summary)
	}
	assertSafe := func(output []byte) {
		t.Helper()
		for _, marker := range []string{"path-secret", "file-secret", "query-secret", "cookie-secret"} {
			if bytes.Contains(output, []byte(marker)) {
				t.Errorf("ordinary output exposed %s", marker)
			}
		}
	}
	assertSafe(summary)
	summaryImport := command("import", "-")
	summaryImport.Stdin = bytes.NewReader(summary)
	if output, err := summaryImport.CombinedOutput(); err == nil || !bytes.Contains(output, []byte("contain no source URLs")) {
		t.Fatalf("import summary = %q, %v", output, err)
	}
	if output, err := command("export", "--include-source-urls", "-").CombinedOutput(); err == nil {
		t.Fatal("backup was written to standard output")
	} else {
		assertSafe(output)
	}

	backupPath := filepath.Join(dir, "backup.json")
	if output, err := command("export", "--include-source-urls", backupPath).CombinedOutput(); err != nil {
		t.Fatalf("export backup = %q, %v", output, err)
	}
	backup, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Contains(backup, []byte(url)) || bytes.Contains(backup, []byte("cookie-secret")) {
		t.Fatalf("invalid source backup with exact link and omitted credentials: %v", err)
	}
	if count, err := p.client.List(t.Context()); err != nil || len(count) != 1 {
		t.Fatalf("summary import added tasks: %d, %v", len(count), err)
	}

	original := p.item(t)
	if err := p.client.Delete(t.Context(), original.ID, false); err != nil {
		t.Fatal(err)
	}
	if output, err := command("import", backupPath).CombinedOutput(); err != nil {
		t.Fatalf("import backup = %q, %v", output, err)
	} else {
		assertSafe(output)
	}
	if restored := p.item(t); restored.URL != url || restored.Destination != original.Destination {
		t.Fatal("backup did not restore exact source and destination")
	}

	legacy := fmt.Sprintf(`{"version":1,"downloads":[{"url":%q},{"url":%q,"priority":2}]}`, url, url)
	unacknowledged := command("import", "-")
	unacknowledged.Stdin = strings.NewReader(legacy)
	message, err := unacknowledged.CombinedOutput()
	if err == nil || !bytes.Contains(message, []byte("--allow-legacy-urls")) {
		t.Fatalf("legacy file accepted before its URLs were acknowledged: %q, %v", message, err)
	}
	if count, err := p.client.List(t.Context()); err != nil || len(count) != 1 {
		t.Fatalf("legacy refusal added tasks: %d, %v", len(count), err)
	}
	input := command("import", "--allow-legacy-urls", "-")
	input.Stdin = strings.NewReader(legacy)
	output, err := input.CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte("Entry 2")) || !bytes.Contains(output, []byte("Added 1 of 2 downloads")) {
		t.Fatalf("partial import result = %q, %v", output, err)
	}
	assertSafe(output)
}

// A call that fails halfway used to hide which entries were refused before it.
func TestBatchAccountsForEveryEntryWhenACallFails(t *testing.T) {
	const total = 1200
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqs []download.Request
		if err := json.NewDecoder(r.Body).Decode(&reqs); err != nil {
			t.Error(err)
		}
		if calls++; calls == 2 {
			panic(http.ErrAbortHandler) // the connection breaks
		}
		results := make([]map[string]any, len(reqs))
		for i, req := range reqs {
			if strings.HasSuffix(req.URL, "/7") {
				results[i] = map[string]any{"error": map[string]string{"code": "INVALID_REQUEST"}}
			} else {
				results[i] = map[string]any{"item": download.Item{ID: "id", URL: req.URL}}
			}
		}
		_ = json.NewEncoder(w).Encode(results)
	}))
	defer server.Close()
	reqs := make([]download.Request, total)
	for i := range reqs {
		reqs[i].URL = fmt.Sprintf("https://example.test/%d", i+1)
	}
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetErr(&stderr)
	added := 0
	err := addAll(cmd, client.New(server.URL, "token", nil), reqs, map[int]bool{2: true}, func(item download.Item) error {
		if item.URL == reqs[2].URL {
			t.Error("a skipped entry was sent")
		}
		added++
		return nil
	})
	if !errors.Is(err, client.ErrNoReply) || added != 499 {
		t.Errorf("added %d, err %v", added, err)
	}
	want := "Entries 502-1001: May have been added. Check the queue before adding them again.\n" +
		"Entries 1002-1200: Not sent.\n" +
		"Entry 3: Check the link, destination, and download options.\n" +
		"Entry 7: Check the link, destination, and download options.\n"
	if stderr.String() != want {
		t.Errorf("reported:\n%s", &stderr)
	}
}

func TestBatchSplitsByEntriesAndSize(t *testing.T) {
	var calls []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > 16<<20 {
			t.Errorf("a call of %d bytes is over the limit of the service", r.ContentLength)
		}
		var reqs []download.Request
		if err := json.NewDecoder(r.Body).Decode(&reqs); err != nil {
			t.Error(err)
		}
		calls = append(calls, len(reqs))
		if len(calls) == 3 {
			w.WriteHeader(http.StatusServiceUnavailable) // it did nothing
			return
		}
		results := make([]map[string]any, len(reqs))
		for i := range reqs {
			results[i] = map[string]any{"item": download.Item{ID: "id"}}
		}
		_ = json.NewEncoder(w).Encode(results)
	}))
	defer server.Close()
	reqs := make([]download.Request, 12)
	for i := range reqs {
		reqs[i] = download.Request{URL: "https://example.test/", Headers: map[string]string{"Cookie": strings.Repeat("x", 2<<20)}}
	}
	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetErr(&stderr)
	added := 0
	err := addAll(cmd, client.New(server.URL, "token", nil), reqs, map[int]bool{8: true}, func(download.Item) error { added++; return nil })
	if err == nil || !slices.Equal(calls, []int{3, 3, 3}) || added != 6 {
		t.Errorf("calls of %v requests, %d added, %v", calls, added, err)
	}
	if want := "Entries 7-8, 10-12: Not sent.\nEntry 9: Check the link, destination, and download options.\n"; stderr.String() != want {
		t.Errorf("reported:\n%s", &stderr)
	}
}
