<p align="center">
  <img src="app/build/appicon.png" alt="NimGet icon" width="92">
</p>

<h1 align="center">NimGet</h1>

<p align="center">
  Fast, resumable download manager for Windows and macOS, with a CLI and headless queue service that also run on Linux.
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><img src="https://img.shields.io/badge/version-v1.5.0-0d7a6b" alt="Version v1.5.0"></a>
  <a href="https://github.com/amemiya02/nimget/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/amemiya02/nimget/ci.yml?branch=main&label=CI" alt="CI status on main"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white" alt="Go 1.27+"></a>
  <img src="https://img.shields.io/badge/platforms-Windows%20%7C%20macOS%20%7C%20Linux-555" alt="Windows, macOS, and Linux">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="Apache-2.0 license"></a>
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><strong>Download</strong></a>
  · <a href="#benchmarks">Benchmarks</a>
  · <a href="#verification-and-tests">Test results</a>
  · <a href="#command-line-usage">CLI</a>
  · <a href="docs/usage.md">Documentation</a>
</p>

<p align="center"><strong>English</strong> · <a href="README.zh-CN.md">简体中文</a></p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/nimget-desktop-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/nimget-desktop.png">
    <img src="docs/assets/nimget-desktop.png" alt="NimGet desktop download queue showing active, paused, queued, and completed downloads" width="100%">
  </picture>
</p>

<p align="center"><sub>Desktop queue in light and dark mode (follows GitHub appearance automatically). Compact and comfortable row density are configurable in Settings.</sub></p>

## What NimGet does

- Splits HTTP(S) files across up to 32 parallel connections, steals remaining byte ranges from slow connections, and resumes eligible transfers from verified checkpoints after a crash or restart.
- Manages persistent queues in SQLite with priorities, per-host connection caps, global and per-task speed limits, time-window schedules, and bulk actions across thousands of entries.
- Downloads public BitTorrent v1, v2, and hybrid magnet links with parallel piece verification, and streams AES-128-CBC HLS playlists directly in order with optional FFmpeg MP4 conversion ([supported downloads](docs/usage.md)).
- Pairs with Chrome and Edge via a Manifest V3 companion extension for manual link handoff, optional automatic download capture, and authenticated website sessions ([browser handoff](docs/browser-handoff.md)).
- Runs the same engine as a standalone CLI (`nimget download`) or a loopback queue service (`nimget service`) with no desktop dependency on Linux, macOS, or Windows.

<details>
<summary>Browser companion extension preview</summary>
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/nimget-extension-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/nimget-extension.png">
    <img src="docs/assets/nimget-extension.png" alt="NimGet browser companion popup showing connection status and automatic capture exclusions" width="336">
  </picture>
</p>
</details>

## Benchmarks

### Mainstream downloader comparison (macOS, Apple M4 Pro)

Measured with `tools/bench -suite -gate` on loopback with rotating interleaved rounds, isolated proxy settings, OS-reported CPU time and peak RSS, and SHA-256 verification on every output. Clients tested: NimGet v1.5.0, NimGet v1.4.11 (`4d87dd1`), curl 8.14.1, GNU Wget 1.25.0, and yt-dlp 2026.08.19 (`aria2c`, `axel`, and `wget2` are also supported and auto-discovered when installed).

| Scenario | NimGet v1.5.0 | NimGet v1.4.11 | curl (1) | wget (1) | yt-dlp |
| --- | ---: | ---: | ---: | ---: | ---: |
| Throttled CDN (32 MiB, 4 MiB/s/conn, 15 ms RTT) | **0.59 s** (53.8 MiB/s) | 0.60 s (53.5 MiB/s) | 8.01 s (4.0 MiB/s) | 8.01 s (4.0 MiB/s) | 8.56 s (3.7 MiB/s) |
| Straggler edge (32 MiB, one 0.5 MiB/s stream) | **3.94 s** (8.1 MiB/s) | 3.95 s (8.1 MiB/s) | 8.02 s (4.0 MiB/s) | 8.02 s (4.0 MiB/s) | 8.46 s (3.8 MiB/s) |
| Uncapped loopback (512 MiB, full `fsync` on NimGet) | **0.26 s** (1,979 MiB/s) | 0.28 s (1,820 MiB/s) | 0.33 s (1,571 MiB/s) | 0.14 s (3,565 MiB/s)\* | 0.54 s (943 MiB/s) |
| Non-range fallback (128 MiB, 7 rounds) | **0.06 s** (2,256 MiB/s) | 0.06 s (2,316 MiB/s) | 0.08 s (1,527 MiB/s) | 0.04 s (3,309 MiB/s)\* | 0.40 s (317 MiB/s) |
| AES-128-CBC HLS (64 x 256 KiB MPEG-TS, 8 workers) | **0.06 s** (270 MiB/s) | 0.09 s (185 MiB/s) | n/a | n/a | 0.60 s (26.7 MiB/s) |

- On the throttled CDN workload, NimGet runs 13.5x faster than curl and wget while using 0.27 CPU cores normalized to 1 Gbps (versus 0.49 for curl and 2.00 for yt-dlp).
- On the 512 MiB uncapped gate, NimGet uses 0.04 CPU cores at 1 Gbps (gate: under 1.0) and 34.8 MB peak RSS (gate: under 100 MB).
- On encrypted AES-128-CBC HLS, NimGet's in-order sliding-window streamer runs 1.46x faster than v1.4.11 and 10.1x faster than yt-dlp, using 16x less CPU (0.29 vs 4.61 cores at 1 Gbps) and half the peak RSS (38.4 MB vs 76.5 MB).
- \*`wget` and `curl` exit without calling `fsync()`. NimGet syncs both the file and its parent directory before placing the completed download.

### Windows 11 comparison against aria2 and curl

On Windows 11 (Intel Core i9-13900H, NTFS SSD, five rotating rounds per test), NimGet finished first in both loopback tests, reaching 3.2x aria2's throughput and 4.9x Windows curl's throughput on the uncapped 512 MiB run:

| Windows 11 loopback test | NimGet | Windows curl | aria2 |
| --- | ---: | ---: | ---: |
| 512 MiB uncapped (NimGet 8 conns, aria2 16 conns) | **1.24 s** | 6.14 s | 3.97 s |
| 64 MiB, 4 MiB/s/conn, 350 ms delay (6 conns each) | **3.52 s** | 16.39 s | 4.11 s |

Public download speeds vary by server and network. Full methodology, Windows measurements, and reproduction commands are in [docs/http-benchmarks.md](docs/http-benchmarks.md).

### Queue, engine, and UI micro-benchmarks (v1.4.11 vs v1.5.0)

| Hot path | v1.4.11 | v1.5.0 | Gain |
| --- | ---: | ---: | ---: |
| Pending-queue check (`HasPending`, 2,000 tasks) | 3,254,721 ns (37,856 allocs) | 17.6 ns (0 allocs) | 184,822x |
| Queue scheduler pass (`schedule`, 2,000 tasks) | 6,137 ns (62 allocs) | 14.9 ns (0 allocs) | 411x |
| Orphan requeue scan (`requeueOrphans`, 2,000 tasks) | 4,393 ns (62 allocs) | 14.7 ns (0 allocs) | 299x |
| Queue snapshot read (`List`, 2,000 tasks) | 3.25 ms (37,856 allocs) | 59.2 us (2 allocs) | 54.9x |
| Destination collision add (12,000+ collisions, incl. SQLite) | 2.59 ms (23,077 allocs) | 102 us (275 allocs) | 25.4x |
| Unlimited rate-limiter hot path (16 MiB, 8 workers) | 329 us | 3.02 us | 109x |
| Parallel magnet directory verification (16 MiB) | 11.81 ms (1.42 GB/s) | 1.16 ms (14.47 GB/s) | 10.2x |
| Frontend queue store burst (500 events, 10,000 tasks) | 261.0 ms | 0.135 ms | 1,933x |
| Frontend filter switch (500 switches, 10,000 tasks) | 8.28 ms | 0.014 ms | 591x |

## Verification and tests

Every release check runs against the Go core, Wails desktop host, browser extension, React UI, and CLI benchmark harness:

| Suite | Command | Result |
| --- | --- | --- |
| Go core, CLI, and 32 randomized property tests | `go vet ./... && go test -race ./...` | Pass (all 20+ packages, race detector enabled) |
| Wails desktop host (`app/`) | `cd app && go vet -tags production ./... && go test ./...` | Pass |
| Browser extension unit and property tests | `node --test tests/extension/*.test.mjs` | 29/29 pass |
| Desktop UI E2E and property tests | `cd app/frontend && npm run build && npx playwright test` | 56/56 pass |
| Live 2,000-task UI stress benchmark | `NIMGET_QUEUE_FIXTURE=... npx playwright test tests/large-queue-benchmark.spec.ts` | Pass (209 ms ready, 0 long tasks, 201 ms script time across 128 live updates) |
| Mainstream downloader benchmark suite | `go test -race -count=1 ./tools/bench` | 6/6 pass (SHA-256 parity + CPU/RSS gates) |
| CLI build isolation | `go list -deps ./cmd/nimget \| grep -i wails` | Clean (no Wails dependency in CLI) |

The 42 property-based test suites across Go (`internal/proptest`), the extension, and Playwright guard every historical bug fix, including filename sanitization on Windows reserved names, dangling-symlink confinement, AES-128-CBC streaming alignment, multi-header `Content-Encoding`, cURL quoting and header-injection checks, SQLite URI path escaping, and keyring-less manual proxy fail-closed startup.

## Install on Windows

Download the x64 installer and `SHA256SUMS.txt` from the [latest release](https://github.com/amemiya02/nimget/releases/latest). NimGet runs on Windows 10 and 11 with the WebView2 Runtime. See the [Windows installer guide](docs/windows-installer.md) for checksum verification steps.

## Install on macOS

Download the universal DMG and `SHA256SUMS-macos.txt` from the [latest release](https://github.com/amemiya02/nimget/releases/latest). NimGet runs on Apple silicon and Intel Macs on macOS 13 or later.

Verify the image with `shasum -a 256 NimGet-*.dmg`, open it, and drag NimGet to Applications. If macOS blocks the ad-hoc-signed build on first launch, open **System Settings -> Privacy & Security** and select **Open Anyway**.

## Get started

1. Open NimGet, select **New download** (`Cmd+N` or `Ctrl+N`), and paste an HTTP(S) URL, batch pattern (`img[001-120].jpg`), magnet link, or "Copy as cURL" command.
2. For Chrome or Edge, download the Chromium extension ZIP from the same release and follow the [browser pairing guide](docs/browser-pairing.md).
3. Select **Check for updates** in the sidebar to check GitHub releases. NimGet verifies the installer checksum before moving it to completed downloads.

## Command-line usage

Use the CLI directly for single transfers or control the background queue from any terminal:

```sh
# Direct multi-connection download (no daemon required)
nimget download --connections 16 https://example.com/archive.tar.zst ./archive.tar.zst

# Start the headless queue service and manage tasks
nimget service
nimget add https://example.com/archive.tar.zst
nimget list
```

The client commands also talk to the desktop app when it is running.

## Build from source

Building the CLI on Windows, macOS, or Linux requires Git and Go 1.27 or later:

```sh
git clone https://github.com/amemiya02/nimget.git
cd nimget
go build -o nimget ./cmd/nimget
./nimget download https://github.com/amemiya02/nimget/releases/latest/download/SHA256SUMS.txt ./nimget-checksums.txt
```

Building the desktop app also requires Node.js 22.12 or later and the platform prerequisites listed in [docs/source.md](docs/source.md):

```sh
cd app/frontend
npm ci
npm run build
cd ..
go run .
```

## Contributing

Run `go test -race ./...` from the repository root, `go test ./...` from `app/`, `node --test tests/extension/*.test.mjs`, and `npx playwright test` from `app/frontend/`. See [docs/source.md](docs/source.md) for development setup, [docs/desktop-checklist.md](docs/desktop-checklist.md) for manual desktop checks, and [DESIGN.md](DESIGN.md) for engine architecture.

## License

[Apache-2.0](LICENSE). Third-party notices are in [NOTICE](NOTICE).
