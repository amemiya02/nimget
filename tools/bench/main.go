//go:build unix || windows

// Command bench measures HTTP and HLS downloads against loopback servers.
//
// Modes:
//   - Default: performance gate (throughput >= 95% of aria2c when installed,
//     < 1 CPU core at 1 Gbps, peak RSS < 100 MB).
//   - -curl <path>: interleaved multi-round comparison across NimGet, aria2c, curl,
//     and optional -baseline.
//   - -suite: comprehensive 5-scenario mainstream downloader shootout (Per-Connection
//     Throttled CDN, Straggler Work-Stealing, High-Throughput Uncapped, Non-Range
//     Fallback, and AES-128-CBC Encrypted HLS) across NimGet, optional -baseline,
//     and every auto-discovered mainstream downloader (aria2c, axel, wget2, curl,
//     wget, yt-dlp).
//
// Usage: go build -o nimget ./cmd/nimget && go run ./tools/bench -nimget ./nimget -suite
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type result struct {
	name    string
	wall    time.Duration
	cpu     time.Duration
	maxRSS  int64 // bytes
	bytes   int64
	correct bool
}

func (r result) mbps() float64 {
	if r.wall <= 0 {
		return 0
	}
	return float64(r.bytes) / r.wall.Seconds() / (1 << 20)
}

// coresAt1Gbps normalizes CPU time to a 125 MB/s transfer.
func (r result) coresAt1Gbps() float64 {
	if r.bytes <= 0 {
		return 0
	}
	return r.cpu.Seconds() / (float64(r.bytes) / 125e6)
}

func main() {
	nimget := flag.String("nimget", "./nimget", "path to the nimget binary")
	aria := flag.String("aria2c", "aria2c", "path to aria2c; skipped when missing")
	axel := flag.String("axel", "axel", "path to axel; skipped when missing")
	wget2 := flag.String("wget2", "wget2", "path to wget2; skipped when missing")
	wget := flag.String("wget", "wget", "path to wget; skipped when missing")
	ytdlp := flag.String("ytdlp", "yt-dlp", "path to yt-dlp; skipped when missing")
	curl := flag.String("curl", "", "path to curl; run comparison mode when set (or defaults to 'curl' in -suite)")
	baseline := flag.String("baseline", "", "optional earlier NimGet binary for before/after comparison")
	rounds := flag.Int("rounds", 3, "rounds per scenario in -suite or -curl comparison mode")
	ariaConns := flag.Int("aria-connections", 0, "aria2 connections in comparison mode (default: match NimGet up to 16)")
	sizeMiB := flag.Int("size", 256, "file size in MiB for the capped test or three-client comparison")
	rawMiB := flag.Int("raw-size", 512, "unthrottled file size in MiB")
	rate := flag.Float64("rate", 4, "per-connection cap in MiB/s")
	stragglerRate := flag.Float64("straggler-rate", 0, "optional slower cap in MiB/s for the first ranged connection")
	latency := flag.Duration("latency", 0, "response delay on the throttled server")
	noRanges := flag.Bool("no-ranges", false, "serve full responses even when a client requests a byte range")
	conns := flag.Int("connections", 16, "NimGet connections, also used for multi-connection competitors unless overridden")
	gate := flag.Bool("gate", false, "exit non-zero when the gate fails")
	suite := flag.Bool("suite", false, "run the 5-scenario mainstream downloader benchmark suite")
	hlsSegs := flag.Int("hls-segments", 64, "segment count for the HLS scenario in -suite")
	hlsSegKiB := flag.Int("hls-seg-kib", 256, "plaintext segment size in KiB for the HLS scenario")
	serveSize := flag.Int("serve", 0, "serve this many MiB on loopback and print the URL and SHA-256")
	serveHLSCount := flag.Int("serve-hls", 0, "serve an AES-128-CBC HLS stream with this many segments on loopback")
	flag.Parse()

	if *serveSize > 0 {
		src := serve(randomData(*serveSize<<20), *rate*(1<<20), *stragglerRate*(1<<20), *latency, *noRanges)
		fmt.Printf("%s %x\n", src.url, src.sum)
		_, _ = io.Copy(io.Discard, os.Stdin) // exit with the parent, however it ends
		return
	}
	if *serveHLSCount > 0 {
		src := serveHLS(*serveHLSCount, *hlsSegKiB<<10, *rate*(1<<20), *latency)
		fmt.Printf("%s %d %x\n", src.url, src.size, src.sum)
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	if *suite {
		curlPath := *curl
		if curlPath == "" {
			curlPath = "curl"
		}
		cfg := suiteConfig{
			nimget:        *nimget,
			baseline:      *baseline,
			bins:          clientBins{aria2c: *aria, axel: *axel, wget2: *wget2, curl: curlPath, wget: *wget, ytdlp: *ytdlp},
			connections:   *conns,
			rounds:        max(*rounds, 1),
			cappedMiB:     min(*sizeMiB, 64),
			uncappedMiB:   *rawMiB,
			cappedRate:    *rate,
			stragglerRate: 0.5,
			latency:       15 * time.Millisecond,
			hlsSegments:   *hlsSegs,
			hlsSegKiB:     *hlsSegKiB,
			gate:          *gate,
		}
		if *sizeMiB != 256 {
			cfg.cappedMiB = *sizeMiB
		}
		if *stragglerRate > 0 {
			cfg.stragglerRate = *stragglerRate
		}
		if *latency > 0 {
			cfg.latency = *latency
		}
		runSuite(cfg)
		return
	}
	if *curl != "" {
		if *gate || *rounds < 1 || *sizeMiB < 1 {
			check(errors.New("the three-client comparison requires a positive size and round count and runs separately from -gate"))
		}
		if *ariaConns == 0 {
			*ariaConns = min(*conns, 16)
		}
		for _, bin := range []string{*nimget, *aria, *curl} {
			_, err := exec.LookPath(bin)
			check(err)
		}
		if *baseline != "" {
			_, err := exec.LookPath(*baseline)
			check(err)
		}
		src := spawnServer(*sizeMiB, *rate, *stragglerRate, *latency, *noRanges)
		compareClients(src, *nimget, *aria, *curl, *baseline, *conns, *ariaConns, *rounds)
		return
	}

	dir := os.TempDir()

	// Servers run in child processes: on Linux a child's max RSS includes the
	// memory it shared with its parent before exec, so the parent stays small.
	throttled := spawnServer(*sizeMiB, *rate, *stragglerRate, *latency, *noRanges)
	unthrottled := spawnServer(*rawMiB, 0, 0, 0, *noRanges)

	// Each figure is the best of three runs, which keeps scheduler noise on
	// shared CI runners out of the 95% comparison.
	var rows []result
	nimgetThrottled := best(func() result { return runNimget(*nimget, throttled, dir, "nimget (capped)", *conns) })
	rows = append(rows, nimgetThrottled)
	var ariaThrottled *result
	if _, err := exec.LookPath(*aria); err == nil {
		r := best(func() result { return runAria(*aria, throttled, dir, "aria2c (capped)", *conns) })
		ariaThrottled = &r
		rows = append(rows, r)
	} else {
		fmt.Printf("aria2c not found (%s); skipping the comparison\n\n", *aria)
	}
	nimgetRaw := best(func() result { return runNimget(*nimget, unthrottled, dir, "nimget (uncapped)", *conns) })
	rows = append(rows, nimgetRaw)
	if ariaThrottled != nil {
		rows = append(rows, best(func() result { return runAria(*aria, unthrottled, dir, "aria2c (uncapped)", *conns) }))
	}

	fmt.Println("| run | MiB/s | wall | CPU | cores at 1 Gbps | max RSS | correct |")
	fmt.Println("| --- | ---: | ---: | ---: | ---: | ---: | --- |")
	for _, r := range rows {
		fmt.Printf("| %s | %.1f | %.2fs | %.2fs | %.2f | %.1f MB | %v |\n",
			r.name, r.mbps(), r.wall.Seconds(), r.cpu.Seconds(), r.coresAt1Gbps(), float64(r.maxRSS)/1e6, r.correct)
	}

	var failures []string
	for _, r := range []result{nimgetThrottled, nimgetRaw} {
		if !r.correct {
			failures = append(failures, r.name+": output differs from the source")
		}
		if r.maxRSS >= 100e6 {
			failures = append(failures, fmt.Sprintf("%s: max RSS %.1f MB >= 100 MB", r.name, float64(r.maxRSS)/1e6))
		}
	}
	if c := nimgetRaw.coresAt1Gbps(); c >= 1 {
		failures = append(failures, fmt.Sprintf("nimget uses %.2f cores at 1 Gbps; limit is 1", c))
	}
	if ariaThrottled != nil {
		if ratio := nimgetThrottled.mbps() / ariaThrottled.mbps(); ratio < 0.95 {
			failures = append(failures, fmt.Sprintf("nimget throughput is %.0f%% of aria2c; gate is 95%%", ratio*100))
		} else {
			fmt.Printf("\nnimget throughput is %.0f%% of aria2c\n", ratio*100)
		}
	}
	if len(failures) == 0 {
		fmt.Println("\nperformance gate: PASS")
		return
	}
	fmt.Println("\nperformance gate: FAIL")
	for _, f := range failures {
		fmt.Println("-", f)
	}
	if *gate {
		os.Exit(1)
	}
}

func best(run func() result) result {
	top := run()
	for range 2 {
		if r := run(); r.wall < top.wall {
			top = r
		}
	}
	return top
}

type source struct {
	url   string
	size  int64
	sum   [32]byte
	isHLS bool
}

// serverLifelines keeps the servers' stdin open; unreferenced, the pipes would
// be finalized and the servers would exit early.
var serverLifelines []io.WriteCloser

func spawnServer(sizeMiB int, rate, stragglerRate float64, latency time.Duration, noRanges bool) source {
	cmd := exec.Command(os.Args[0],
		"-serve", strconv.Itoa(sizeMiB),
		"-rate", strconv.FormatFloat(rate, 'f', -1, 64),
		"-straggler-rate", strconv.FormatFloat(stragglerRate, 'f', -1, 64),
		"-latency", latency.String(),
		"-no-ranges="+strconv.FormatBool(noRanges),
	)
	stdout, err := cmd.StdoutPipe()
	check(err)
	stdin, err := cmd.StdinPipe()
	check(err)
	serverLifelines = append(serverLifelines, stdin) // closed only when this process exits
	check(cmd.Start())
	var url, sum string
	_, err = fmt.Fscan(stdout, &url, &sum)
	check(err)
	digest, err := hex.DecodeString(sum)
	check(err)
	src := source{url: url, size: int64(sizeMiB) << 20}
	copy(src.sum[:], digest)
	return src
}

func spawnHLSServer(segments, segKiB int, rate float64, latency time.Duration) source {
	cmd := exec.Command(os.Args[0],
		"-serve-hls", strconv.Itoa(segments),
		"-hls-seg-kib", strconv.Itoa(segKiB),
		"-rate", strconv.FormatFloat(rate, 'f', -1, 64),
		"-latency", latency.String(),
	)
	stdout, err := cmd.StdoutPipe()
	check(err)
	stdin, err := cmd.StdinPipe()
	check(err)
	serverLifelines = append(serverLifelines, stdin)
	check(cmd.Start())
	var url, sum string
	var totalBytes int64
	_, err = fmt.Fscan(stdout, &url, &totalBytes, &sum)
	check(err)
	digest, err := hex.DecodeString(sum)
	check(err)
	src := source{url: url, size: totalBytes, isHLS: true}
	copy(src.sum[:], digest)
	return src
}

func randomData(size int) []byte {
	data := make([]byte, size)
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i+8 <= size; i += 8 {
		v := r.Uint64()
		for b := range 8 {
			data[i+b] = byte(v >> (8 * b))
		}
	}
	return data
}

// serve exposes data with a strong ETag. A positive rate caps every response
// at that many bytes per second. When stragglerRate > 0, the first ranged GET
// (simulating a congested edge connection) is capped at stragglerRate.
func serve(data []byte, rate, stragglerRate float64, latency time.Duration, noRanges bool) source {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	var rangeReqs atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if latency > 0 {
			time.Sleep(latency)
		}
		w.Header().Set("ETag", `"bench-v1"`)
		if !noRanges {
			w.Header().Set("Accept-Ranges", "bytes")
		}
		start, end := 0, len(data)-1
		status := http.StatusOK
		effRate := rate
		if spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok && !noRanges {
			first, last, _ := strings.Cut(spec, "-")
			start, _ = strconv.Atoi(first)
			if last != "" {
				end, _ = strconv.Atoi(last)
			}
			end = min(end, len(data)-1)
			status = http.StatusPartialContent
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			// Throttle one ranged GET per download wave (every 16th ranged GET, starting at #1)
			// so multi-round interleaved runs hit the straggler consistently on every client.
			if stragglerRate > 0 && r.Method == http.MethodGet {
				n := rangeReqs.Add(1)
				if n%16 == 1 && (end-start+1) > 1<<20 {
					effRate = stragglerRate
				}
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		writeThrottled(w, data[start:end+1], effRate)
	})
	go func() { _ = http.Serve(listener, handler) }()
	return source{url: "http://" + listener.Addr().String() + "/file.bin", size: int64(len(data)), sum: sha256.Sum256(data)}
}

// serveHLS exposes an AES-128-CBC encrypted HLS stream on loopback whose
// plaintext segments are valid 188-byte-framed MPEG-TS packets so both NimGet
// and mainstream HLS clients (e.g. yt-dlp) decode and verify identically.
func serveHLS(segments, segBytes int, rate float64, latency time.Duration) source {
	// Round segment size to a multiple of 188 bytes (MPEG-TS packet size).
	if rem := segBytes % 188; rem != 0 {
		segBytes += 188 - rem
	}
	key := []byte("0123456789abcdef")
	block, err := aes.NewCipher(key)
	check(err)

	rng := rand.New(rand.NewPCG(7, 42))
	encrypted := make([][]byte, segments)
	totalHash := sha256.New()
	var totalPlain int64

	var playlist strings.Builder
	playlist.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n")
	playlist.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"/key.bin\"\n")

	for i := range segments {
		plain := make([]byte, segBytes)
		for off := 0; off < segBytes; off += 188 {
			plain[off] = 0x47 // MPEG-TS sync byte
			plain[off+1] = 0x1f
			plain[off+2] = 0xff // null PID 0x1FFF (valid padding packet)
			plain[off+3] = 0x10 | byte((off/188)&0x0f)
			for p := off + 4; p+8 <= off+188; p += 8 {
				binary.LittleEndian.PutUint64(plain[p:p+8], rng.Uint64())
			}
		}
		_, _ = totalHash.Write(plain)
		totalPlain += int64(len(plain))

		// PKCS#7 pad + AES-128-CBC with default media-sequence IV.
		padLen := aes.BlockSize - (len(plain) % aes.BlockSize)
		padded := make([]byte, len(plain)+padLen)
		copy(padded, plain)
		for p := len(plain); p < len(padded); p++ {
			padded[p] = byte(padLen)
		}
		var iv [aes.BlockSize]byte
		binary.BigEndian.PutUint64(iv[8:], uint64(i))
		enc := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(enc, padded)
		encrypted[i] = enc

		fmt.Fprintf(&playlist, "#EXTINF:4.000,\n/seg-%03d.ts\n", i)
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	manifest := []byte(playlist.String())

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	mux := http.NewServeMux()
	mux.HandleFunc("/index.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Content-Length", strconv.Itoa(len(manifest)))
		_, _ = w.Write(manifest)
	})
	mux.HandleFunc("/key.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(key)))
		_, _ = w.Write(key)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/seg-") || !strings.HasSuffix(r.URL.Path, ".ts") {
			http.NotFound(w, r)
			return
		}
		numStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/seg-"), ".ts")
		idx, err := strconv.Atoi(numStr)
		if err != nil || idx < 0 || idx >= len(encrypted) {
			http.NotFound(w, r)
			return
		}
		if latency > 0 {
			time.Sleep(latency)
		}
		body := encrypted[idx]
		w.Header().Set("Content-Type", "video/mp2t")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodHead {
			return
		}
		writeThrottled(w, body, rate)
	})
	go func() { _ = http.Serve(listener, mux) }()

	var sum [32]byte
	copy(sum[:], totalHash.Sum(nil))
	return source{
		url:   "http://" + listener.Addr().String() + "/index.m3u8",
		size:  totalPlain,
		sum:   sum,
		isHLS: true,
	}
}

func writeThrottled(w http.ResponseWriter, body []byte, rate float64) {
	if rate <= 0 {
		_, _ = w.Write(body)
		return
	}
	const piece = 64 << 10
	began := time.Now()
	var sent int
	for sent < len(body) {
		n, err := w.Write(body[sent:min(sent+piece, len(body))])
		sent += n
		if err != nil {
			return
		}
		if ahead := time.Duration(float64(sent)/rate*float64(time.Second)) - time.Since(began); ahead > 0 {
			time.Sleep(ahead)
		}
	}
}

// cleanEnv strips proxy environment variables so benchmark clients always hit
// the loopback server directly regardless of host proxy settings.
func cleanEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost")
}

func runNimget(bin string, src source, dir, name string, conns int) result {
	return mustMeasure(name, src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "download", "--proxy", "none", "--connections", strconv.Itoa(conns), src.url, out)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func runAria(bin string, src source, dir, name string, conns int) result {
	n := strconv.Itoa(conns)
	return mustMeasure(name, src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "--no-conf", "--no-proxy=127.0.0.1", "-x"+n, "-s"+n, "-k1M", "--file-allocation=none",
			"--console-log-level=warn", "--summary-interval=0", "-d", filepath.Dir(out), "-o", filepath.Base(out), src.url)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func mustMeasure(name string, src source, dir string, command func(string) *exec.Cmd) result {
	r, err := measure(name, src, dir, command)
	check(err)
	return r
}

func measure(name string, src source, dir string, command func(string) *exec.Cmd) (_ result, err error) {
	sampleDir, err := os.MkdirTemp(dir, "nimget-bench-download-")
	if err != nil {
		return result{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(sampleDir)) }()
	ext := ".bin"
	if src.isHLS {
		ext = ".ts"
	}
	out := filepath.Join(sampleDir, "download"+ext)
	cmd := command(out)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	warmUp(cmd.Path)
	began := time.Now()
	if err := cmd.Start(); err != nil {
		return result{}, fmt.Errorf("start %s: %w", name, err)
	}
	peakRSS, watchErr := watchRSS(cmd)
	err = cmd.Wait()
	wall := time.Since(began)
	if err != nil {
		return result{}, fmt.Errorf("%s failed: %w\n%s", name, err, stderr.String())
	}
	if watchErr != nil {
		return result{}, watchErr
	}
	r := result{name: name, wall: wall, bytes: src.size, cpu: cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()}
	if r.maxRSS, err = peakRSS(); err != nil {
		return result{}, err
	}
	r.correct = fileSum(out) == src.sum
	return r, nil
}

var warm = map[string]bool{}

// warmUp starts a program once before it is timed. The first start reads it
// from disk, and a virus scanner checks a new one: seconds that say nothing
// about the download.
func warmUp(path string) {
	if !warm[path] {
		warm[path] = true
		_ = exec.Command(path, "--version").Run() // only the start matters
	}
}

// fileSum streams the file: reading it whole would grow this process, and on
// Linux later children would inherit that RSS in their own figures.
func fileSum(path string) (sum [32]byte) {
	f, err := os.Open(path)
	if err != nil {
		return sum
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err == nil {
		copy(sum[:], h.Sum(nil))
	}
	return sum
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
