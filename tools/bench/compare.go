//go:build unix || windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

type clientBins struct {
	aria2c string
	axel   string
	wget2  string
	curl   string
	wget   string
	ytdlp  string
}

type clientRunner struct {
	name      string
	kind      string // "nimget", "baseline", "aria2c", "axel", "wget2", "curl", "wget", "yt-dlp"
	run       func(src source, dir string) result
	supportsH bool // supports HTTP direct files
	supportsS bool // supports HLS playlists
}

type suiteConfig struct {
	nimget        string
	baseline      string
	bins          clientBins
	connections   int
	rounds        int
	cappedMiB     int
	uncappedMiB   int
	cappedRate    float64
	stragglerRate float64
	latency       time.Duration
	hlsSegments   int
	hlsSegKiB     int
	gate          bool
}

type clientSummary struct {
	name         string
	kind         string
	medianWall   time.Duration
	medianCPU    time.Duration
	medianRSS    int64
	bytes        int64
	verified     int
	rounds       int
	coresAt1Gbps float64
	mbps         float64
}

func summarize(runs []result) clientSummary {
	walls := make([]time.Duration, len(runs))
	cpus := make([]time.Duration, len(runs))
	rss := make([]int64, len(runs))
	verified := 0
	for i, r := range runs {
		walls[i] = r.wall
		cpus[i] = r.cpu
		rss[i] = r.maxRSS
		if r.correct {
			verified++
		}
	}
	mw := medianDuration(walls)
	mc := medianDuration(cpus)
	mr := medianInt64(rss)
	rep := result{bytes: runs[0].bytes, wall: mw, cpu: mc, maxRSS: mr}
	return clientSummary{
		name:         runs[0].name,
		medianWall:   mw,
		medianCPU:    mc,
		medianRSS:    mr,
		bytes:        runs[0].bytes,
		verified:     verified,
		rounds:       len(runs),
		coresAt1Gbps: rep.coresAt1Gbps(),
		mbps:         rep.mbps(),
	}
}

func medianDuration(vals []time.Duration) time.Duration {
	cp := slices.Clone(vals)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 0 && mid > 0 {
		return cp[mid-1] + (cp[mid]-cp[mid-1])/2
	}
	return cp[mid]
}

func medianInt64(vals []int64) int64 {
	cp := slices.Clone(vals)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 0 && mid > 0 {
		return cp[mid-1] + (cp[mid]-cp[mid-1])/2
	}
	return cp[mid]
}

func discoverClients(nimget, baseline string, bins clientBins, conns int) (found []clientRunner, skipped []string) {
	if _, err := exec.LookPath(nimget); err != nil {
		check(fmt.Errorf("nimget binary not found at %q: %w", nimget, err))
	}
	found = append(found, clientRunner{
		name:      fmt.Sprintf("NimGet (%d)", conns),
		kind:      "nimget",
		supportsH: true,
		supportsS: true,
		run: func(src source, dir string) result {
			c := conns
			if src.isHLS {
				c = min(conns, 8)
			}
			return runNimget(nimget, src, dir, fmt.Sprintf("NimGet (%d)", c), c)
		},
	})
	if baseline != "" {
		if _, err := exec.LookPath(baseline); err != nil {
			check(fmt.Errorf("baseline binary not found at %q: %w", baseline, err))
		}
		found = append(found, clientRunner{
			name:      fmt.Sprintf("NimGet baseline (%d)", conns),
			kind:      "baseline",
			supportsH: true,
			supportsS: true,
			run: func(src source, dir string) result {
				c := conns
				if src.isHLS {
					c = min(conns, 8)
				}
				return runNimget(baseline, src, dir, fmt.Sprintf("NimGet baseline (%d)", c), c)
			},
		})
	}
	ariaConns := min(conns, 16)
	if bins.aria2c != "" {
		if path, err := exec.LookPath(bins.aria2c); err == nil {
			found = append(found, clientRunner{
				name:      fmt.Sprintf("aria2c (%d)", ariaConns),
				kind:      "aria2c",
				supportsH: true,
				run: func(src source, dir string) result {
					return runAria(path, src, dir, fmt.Sprintf("aria2c (%d)", ariaConns), ariaConns)
				},
			})
		} else {
			skipped = append(skipped, "aria2c")
		}
	}
	if bins.axel != "" {
		if path, err := exec.LookPath(bins.axel); err == nil {
			found = append(found, clientRunner{
				name:      fmt.Sprintf("axel (%d)", conns),
				kind:      "axel",
				supportsH: true,
				run: func(src source, dir string) result {
					return runAxel(path, src, dir, fmt.Sprintf("axel (%d)", conns), conns)
				},
			})
		} else {
			skipped = append(skipped, "axel")
		}
	}
	if bins.wget2 != "" {
		if path, err := exec.LookPath(bins.wget2); err == nil {
			found = append(found, clientRunner{
				name:      fmt.Sprintf("wget2 (%d)", conns),
				kind:      "wget2",
				supportsH: true,
				run: func(src source, dir string) result {
					return runWget2(path, src, dir, fmt.Sprintf("wget2 (%d)", conns), conns)
				},
			})
		} else {
			skipped = append(skipped, "wget2")
		}
	}
	if bins.curl != "" {
		if path, err := exec.LookPath(bins.curl); err == nil {
			found = append(found, clientRunner{
				name:      "curl (1)",
				kind:      "curl",
				supportsH: true,
				run:       func(src source, dir string) result { return runCurl(path, src, dir) },
			})
		} else {
			skipped = append(skipped, "curl")
		}
	}
	if bins.wget != "" {
		if path, err := exec.LookPath(bins.wget); err == nil {
			found = append(found, clientRunner{
				name:      "wget (1)",
				kind:      "wget",
				supportsH: true,
				run:       func(src source, dir string) result { return runWget(path, src, dir) },
			})
		} else {
			skipped = append(skipped, "wget")
		}
	}
	if bins.ytdlp != "" {
		if path, err := exec.LookPath(bins.ytdlp); err == nil {
			found = append(found, clientRunner{
				name:      "yt-dlp",
				kind:      "yt-dlp",
				supportsH: true,
				supportsS: true,
				run: func(src source, dir string) result {
					if src.isHLS {
						c := min(conns, 8)
						return runYtDlp(path, src, dir, fmt.Sprintf("yt-dlp HLS (%d)", c), c, true)
					}
					return runYtDlp(path, src, dir, "yt-dlp (1)", 1, false)
				},
			})
		} else {
			skipped = append(skipped, "yt-dlp")
		}
	}
	return found, skipped
}

func runScenario(title string, src source, clients []clientRunner, rounds int) []clientSummary {
	dir := os.TempDir()
	active := make([]clientRunner, 0, len(clients))
	for _, c := range clients {
		if (src.isHLS && c.supportsS) || (!src.isHLS && c.supportsH) {
			active = append(active, c)
		}
	}
	fmt.Printf("\n### %s\n\n", title)
	samples := make([][]result, len(active))
	for round := range rounds {
		for i := range active {
			idx := (round + i) % len(active)
			r := active[idx].run(src, dir)
			if !r.correct {
				check(fmt.Errorf("%s round %d, %s: output SHA-256 differs from source", title, round+1, r.name))
			}
			samples[idx] = append(samples[idx], r)
		}
	}
	summaries := make([]clientSummary, len(active))
	refMbps := 0.0
	for i, runs := range samples {
		s := summarize(runs)
		s.kind = active[i].kind
		summaries[i] = s
		if active[i].kind == "curl" || (src.isHLS && active[i].kind == "yt-dlp") {
			refMbps = s.mbps
		}
	}

	fmt.Println("| Client | Median wall | Median MiB/s | vs ref | CPU cores @ 1 Gbps | Peak RSS | SHA-256 |")
	fmt.Println("| --- | ---: | ---: | ---: | ---: | ---: | --- |")
	for _, s := range summaries {
		rss := "n/a"
		if hasPeakRSS {
			rss = fmt.Sprintf("%.1f MB", float64(s.medianRSS)/1e6)
		}
		vs := "—"
		if refMbps > 0 {
			vs = fmt.Sprintf("%.2fx", s.mbps/refMbps)
		}
		fmt.Printf("| %s | %.2fs | %.1f | %s | %.2f | %s | %d/%d |\n",
			s.name, s.medianWall.Seconds(), s.mbps, vs, s.coresAt1Gbps, rss, s.verified, s.rounds)
	}
	return summaries
}

func runSuite(cfg suiteConfig) {
	clients, skipped := discoverClients(cfg.nimget, cfg.baseline, cfg.bins, cfg.connections)
	names := make([]string, len(clients))
	for i, c := range clients {
		names[i] = c.name
	}
	fmt.Printf("# Mainstream Downloader Benchmark Suite\n\n")
	fmt.Printf("- **Clients tested**: %s\n", strings.Join(names, ", "))
	if len(skipped) > 0 {
		fmt.Printf("- **Not installed (skipped)**: %s\n", strings.Join(skipped, ", "))
	}
	fmt.Printf("- **Interleaved rounds per scenario**: %d\n", cfg.rounds)

	var failures []string

	// 1. Per-Connection Throttled CDN (classic multi-connection workload).
	cdnSrc := spawnServer(cfg.cappedMiB, cfg.cappedRate, 0, cfg.latency, false)
	cdnSums := runScenario(
		fmt.Sprintf("1. Per-Connection Throttled CDN (%d MiB, %.1f MiB/s/conn, %v RTT)", cfg.cappedMiB, cfg.cappedRate, cfg.latency),
		cdnSrc, clients, cfg.rounds,
	)
	var nimCDN, ariaCDN *clientSummary
	for i := range cdnSums {
		switch cdnSums[i].kind {
		case "nimget":
			nimCDN = &cdnSums[i]
		case "aria2c":
			ariaCDN = &cdnSums[i]
		}
	}
	if nimCDN != nil && ariaCDN != nil && nimCDN.mbps/ariaCDN.mbps < 0.95 {
		failures = append(failures, fmt.Sprintf("CDN throughput %.1f MiB/s is %.0f%% of aria2c (gate: 95%%)", nimCDN.mbps, nimCDN.mbps/ariaCDN.mbps*100))
	}

	// 2. Straggler / Slow-Tail Connection (work-stealing differentiator).
	stragglerSrc := spawnServer(cfg.cappedMiB, cfg.cappedRate, cfg.stragglerRate, cfg.latency, false)
	runScenario(
		fmt.Sprintf("2. Straggler Edge Connection (%d MiB, %.1f MiB/s normal, %.1f MiB/s straggler, %v RTT)", cfg.cappedMiB, cfg.cappedRate, cfg.stragglerRate, cfg.latency),
		stragglerSrc, clients, cfg.rounds,
	)

	// 3. High-Throughput Uncapped (M1 CPU + RSS + raw I/O gate).
	uncappedSrc := spawnServer(cfg.uncappedMiB, 0, 0, 0, false)
	uncappedSums := runScenario(
		fmt.Sprintf("3. High-Throughput Uncapped (%d MiB, loopback)", cfg.uncappedMiB),
		uncappedSrc, clients, cfg.rounds,
	)
	for _, s := range uncappedSums {
		if s.kind == "nimget" {
			if hasPeakRSS && s.medianRSS >= 100e6 {
				failures = append(failures, fmt.Sprintf("uncapped peak RSS %.1f MB >= 100 MB", float64(s.medianRSS)/1e6))
			}
			if s.coresAt1Gbps >= 1.0 {
				failures = append(failures, fmt.Sprintf("uncapped CPU %.2f cores at 1 Gbps >= 1.0", s.coresAt1Gbps))
			}
		}
	}

	// 4. Non-Range Server Fallback (single-stream efficiency).
	noRangeMiB := min(cfg.uncappedMiB, 128)
	noRangeSrc := spawnServer(noRangeMiB, 0, 0, 0, true)
	runScenario(
		fmt.Sprintf("4. Non-Range Single-Stream Fallback (%d MiB, Accept-Ranges disabled)", noRangeMiB),
		noRangeSrc, clients, cfg.rounds,
	)

	// 5. Encrypted AES-128-CBC HLS Stream (NimGet vs yt-dlp).
	hlsSrc := spawnHLSServer(cfg.hlsSegments, cfg.hlsSegKiB, 0, 0)
	runScenario(
		fmt.Sprintf("5. Encrypted AES-128-CBC HLS Stream (%d × %d KiB = %.1f MiB)", cfg.hlsSegments, cfg.hlsSegKiB, float64(hlsSrc.size)/(1<<20)),
		hlsSrc, clients, cfg.rounds,
	)

	if len(failures) == 0 {
		fmt.Println("\n**Suite gate: PASS**")
		return
	}
	fmt.Println("\n**Suite gate: FAIL**")
	for _, f := range failures {
		fmt.Println("-", f)
	}
	if cfg.gate {
		os.Exit(1)
	}
}

func compareClients(src source, nimget, aria, curl, baseline string, connections, ariaConnections, rounds int) {
	dir := os.TempDir()
	clients := []func() result{
		func() result {
			return runNimget(nimget, src, dir, fmt.Sprintf("NimGet (%d)", connections), connections)
		},
		func() result {
			return runAria(aria, src, dir, fmt.Sprintf("aria2 (%d)", ariaConnections), ariaConnections)
		},
		func() result { return runCurl(curl, src, dir) },
	}
	if baseline != "" {
		clients = append(clients, func() result {
			return runNimget(baseline, src, dir, fmt.Sprintf("NimGet baseline (%d)", connections), connections)
		})
	}

	samples := make([][]result, len(clients))
	for round := range rounds {
		for i := range clients {
			index := (round + i) % len(clients)
			r := clients[index]()
			if !r.correct {
				check(fmt.Errorf("round %d, %s: output differs from the source", round+1, r.name))
			}
			samples[index] = append(samples[index], r)
			fmt.Printf("Round %d  %s  %.2f s  %.2f MiB/s\n", round+1, r.name, r.wall.Seconds(), r.mbps())
		}
	}
	fmt.Println("\n| Client (connections) | Median seconds | Median MiB/s | SHA-256 verified |")
	fmt.Println("| --- | ---: | ---: | --- |")
	for _, runs := range samples {
		s := summarize(runs)
		fmt.Printf("| %s | %.2f | %.2f | %d/%d |\n", s.name, s.medianWall.Seconds(), s.mbps, s.verified, rounds)
	}
}

func runCurl(bin string, src source, dir string) result {
	return mustMeasure("curl (1)", src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "--disable", "--noproxy", "*", "--fail", "--silent", "--show-error", "--location", "--output", out, src.url)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func runWget(bin string, src source, dir string) result {
	return mustMeasure("wget (1)", src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "--no-config", "--no-proxy", "--quiet", "--tries=1", "--output-document="+out, src.url)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func runWget2(bin string, src source, dir, name string, conns int) result {
	return mustMeasure(name, src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "--no-config", "--no-proxy", "--quiet", "--chunk-size=1M", "--max-threads="+strconv.Itoa(conns), "-O", out, src.url)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func runAxel(bin string, src source, dir, name string, conns int) result {
	return mustMeasure(name, src, dir, func(out string) *exec.Cmd {
		cmd := exec.Command(bin, "--quiet", "--num-connections="+strconv.Itoa(conns), "--output="+out, src.url)
		cmd.Env = cleanEnv()
		return cmd
	})
}

func runYtDlp(bin string, src source, dir, name string, conns int, isHLS bool) result {
	return mustMeasure(name, src, dir, func(out string) *exec.Cmd {
		args := []string{
			"--ignore-config", "--proxy", "", "--quiet", "--no-warnings",
			"--no-part", "--force-overwrites", "--fixup", "never",
			"-o", out,
		}
		if isHLS {
			args = append(args, "-N", strconv.Itoa(conns), "--hls-use-mpegts", "--downloader", "m3u8:native")
		}
		args = append(args, src.url)
		cmd := exec.Command(bin, args...)
		cmd.Env = cleanEnv()
		return cmd
	})
}
