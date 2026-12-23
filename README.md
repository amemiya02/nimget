<p align="center">
  <img src="app/build/appicon.png" alt="NimGet icon" width="92">
</p>

<h1 align="center">NimGet</h1>

<p align="center">
  Fast, resumable download manager for Windows and macOS, with a CLI and headless queue service that also run on Linux.
</p>

<p align="center">
  <a href="https://github.com/amemiya02/nimget/releases/latest"><img src="https://img.shields.io/badge/version-v1.6.0-1266db" alt="Version v1.6.0"></a>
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
    <img src="docs/assets/nimget-desktop.png" alt="NimGet desktop queue, grouped into downloading, queued, failed, paused, and completed downloads" width="100%">
  </picture>
</p>

<p align="center"><sub>Desktop queue in light and dark mode (follows GitHub appearance automatically).</sub></p>

## What NimGet does

- Splits HTTP(S) files across up to 32 parallel connections, steals remaining byte ranges from slow connections, and resumes eligible transfers from verified checkpoints after a crash or restart. A lost connection retries by itself.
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

Medians of five rounds of `tools/bench -suite` on December 22, 2026: loopback, clients in rotating order, no proxy, CPU time and peak RSS as reported by the OS, and SHA-256 verification of every output. Clients: NimGet with up to 16 connections, curl 8.14.1, GNU Wget 1.25.0, and yt-dlp 2026.08.19 (`aria2c`, `axel`, and `wget2` join in when installed).

| Scenario | NimGet | curl (1) | wget (1) | yt-dlp |
| --- | ---: | ---: | ---: | ---: |
| Throttled CDN (64 MiB, 4 MiB/s/conn, 15 ms RTT) | **1.06 s** (60.1 MiB/s) | 16.01 s (4.0 MiB/s) | 16.02 s (4.0 MiB/s) | 16.42 s (3.9 MiB/s) |
| Straggler edge (64 MiB, one 0.5 MiB/s stream) | **4.44 s** (14.4 MiB/s) | 16.01 s (4.0 MiB/s) | 16.02 s (4.0 MiB/s) | 16.42 s (3.9 MiB/s) |
| Uncapped loopback (512 MiB) | 0.29 s (1,789 MiB/s) | 0.37 s (1,373 MiB/s)\* | **0.17 s** (2,997 MiB/s)\* | 0.58 s (889 MiB/s) |
| Non-range fallback (128 MiB) | 0.19 s (675 MiB/s) | 0.09 s (1,362 MiB/s)\* | **0.05 s** (2,427 MiB/s)\* | 0.42 s (308 MiB/s) |
| AES-128-CBC HLS (64 x 256 KiB MPEG-TS, 8 workers) | **0.04 s** (427 MiB/s) | n/a | n/a | 0.55 s (29.1 MiB/s) |

- On the throttled CDN, NimGet is 15x faster than curl and wget and needs 0.21 CPU cores per 1 Gbps (curl 0.43, yt-dlp 0.98).
- On the 512 MiB transfer it needs 0.05 CPU cores per 1 Gbps and 36.9 MB peak RSS (gates: 1.0 core and 100 MB).
- On encrypted HLS it is 14.7x faster than yt-dlp, with 1/17 of its CPU time and half its memory (39.1 MB against 77.3 MB).
- \*`curl` and `wget` exit without `fsync()`. NimGet syncs the file and its folder before the finished download appears under its name.

### Windows 11 comparison against aria2 and curl

On Windows 11 (Intel Core i9-13900H, NTFS SSD, five rotating rounds per test), NimGet finished first in both loopback tests, reaching 3.2x aria2's throughput and 4.9x Windows curl's throughput on the uncapped 512 MiB run:

| Windows 11 loopback test | NimGet | Windows curl | aria2 |
| --- | ---: | ---: | ---: |
| 512 MiB uncapped (NimGet 8 conns, aria2 16 conns) | **1.24 s** | 6.14 s | 3.97 s |
| 64 MiB, 4 MiB/s/conn, 350 ms delay (6 conns each) | **3.52 s** | 16.39 s | 4.11 s |

Public download speeds vary by server and network. Full methodology, Windows measurements, and reproduction commands are in [docs/http-benchmarks.md](docs/http-benchmarks.md).

### Queue micro-benchmarks

Medians of at least six runs of `go test -run '^$' -bench . -benchmem ./internal/manager ./internal/magnet` on the same machine:

| Operation | Measured cost |
| --- | ---: |
| Read the queue (2,000 downloads) | 0.09 ms (1 alloc) |
| Add a download to a queue of 2,000, saved to SQLite | 0.10 ms |
| Pause or resume 100 downloads at once, saved to SQLite | 0.74 ms |
| Verify 16 MiB of a magnet download | 10.6 ms (1.48 GiB/s) |

## Verification and tests

Every release check runs against the Go core, Wails desktop host, browser extension, React UI, and CLI benchmark harness:

| Suite | Command |
| --- | --- |
| Go core and CLI, with the race detector | `go vet ./... && go test -race ./...` |
| Wails desktop host (`app/`) | `cd app && go vet -tags production ./... && go test -tags production ./...` |
| Browser extension | `node --test tests/extension/*.test.mjs` |
| Desktop UI and extension popup in a real browser | `cd app/frontend && npm run build && npx playwright test` |
| Live 2,000-task UI stress benchmark | `NIMGET_QUEUE_FIXTURE=... npx playwright test tests/large-queue-benchmark.spec.ts` |
| Downloader comparison harness | `go test -race -count=1 ./tools/bench` |
| CLI build isolation | `go list -deps ./cmd/nimget \| grep -i wails` (prints nothing) |

Property-based tests in Go (`internal/proptest`), the extension, and Playwright cover input that examples miss, including filename sanitization on Windows reserved names, dangling-symlink confinement, AES-128-CBC streaming alignment, multi-header `Content-Encoding`, cURL quoting and header-injection checks, SQLite URI path escaping, and keyring-less manual proxy fail-closed startup.

## Install on Windows

Download the x64 installer and `SHA256SUMS.txt` from the [latest release](https://github.com/amemiya02/nimget/releases/latest). NimGet runs on Windows 10 and 11 with the WebView2 Runtime. See the [Windows installer guide](docs/windows-installer.md) for checksum verification steps.

## Install on macOS

Download the universal DMG and `SHA256SUMS-macos.txt` from the [latest release](https://github.com/amemiya02/nimget/releases/latest). NimGet runs on Apple silicon and Intel Macs on macOS 13 or later.

Verify the image with `shasum -a 256 NimGet-*.dmg`, open it, and drag NimGet to Applications. If macOS blocks the ad-hoc-signed build on first launch, open **System Settings -> Privacy & Security** and select **Open Anyway**.

## Get started

1. Open NimGet, select **New download** (`Cmd+N` or `Ctrl+N`), and paste an HTTP(S) URL, batch pattern (`img[001-120].jpg`), magnet link, or "Copy as cURL" command.
2. For Chrome or Edge, download the Chromium extension ZIP from the same release and follow the [browser pairing guide](docs/browser-pairing.md).
3. Select **Settings**, **General**, **Check now** to check GitHub releases. NimGet verifies the installer checksum before moving it to completed downloads.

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
