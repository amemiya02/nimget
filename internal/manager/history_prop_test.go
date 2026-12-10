package manager

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/magnet"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/proptest"
	"github.com/amemiya02/nimget/internal/secrets"
	"github.com/amemiya02/nimget/internal/settings"
	"github.com/amemiya02/nimget/internal/store"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Property tests converting historical manager bug fixes and implicit assumptions
// into permanent randomized invariants:
//   - Assumption 2.3: sanitizeFilename never returns Windows reserved device names (even after truncation)
//   - Assumption 2.1: confine rejects dangling symlinks escaping DownloadRoots
//   - Assumption 2.2: reservationView & freeName cover .hls and match brute-force oracle + lowest-free-slot
//   - 1d26b46 / 6732d38 / e5b9f3d / Assumption 2.8: magnetDirectoryEntries post-order & foldUnicodePath equivalence
//   - 7dc5314: monotonic snapshot/event sequencing & cache-SQLite coherence
//   - ab71b86 / 1de34ad / 2cce672: ApplyTaskAction deduplication, order, & isolation
//   - bb19a93 / 3ebfc88 / 2cce672: TorrentIdentity.Contains & matchesMagnetClaim invariants

func TestPropManager_SanitizeFilenameNeverReservedOrUnsafe(t *testing.T) {
	// Guards Assumption 2.3 and filename sanitization security boundaries.
	proptest.Check(t, "manager.sanitize_filename_safe", 500, func(g *proptest.Gen) error {
		var raw string
		switch g.IntN(4) {
		case 0:
			// Adversarial truncation attack: reserved name + padding spaces/dots + tail > 200 bytes.
			pad := strings.Repeat(proptest.OneOf(g, " ", "."), g.IntRange(180, 230))
			ext := proptest.OneOf(g, ".txt", ".exe", ".zip", "")
			raw = g.WindowsReserved() + pad + g.AlphaNum(1, 5) + ext
		case 1:
			// Bidi overrides, control characters, path separators, invalid UTF-8.
			raw = g.AlphaNum(0, 10) + proptest.OneOf(g, "\u202Efdp.exe", "../etc/passwd", `a\b:c*d?e"f<g>h|i`, "\x00\x1f", string([]byte{0xff, 0xfe})) + g.AlphaNum(0, 10)
		case 2:
			// Direct reserved names with arbitrary whitespace and extensions.
			raw = "  " + g.WindowsReserved() + proptest.OneOf(g, "", ".txt", " .tar.gz", "...") + " "
		default:
			// General long Unicode / ASCII strings.
			raw = g.StringFrom("abcXYZ012. -_/\\:\u0000", 0, 260)
		}

		got := sanitizeFilename(raw)
		if got == "" {
			return nil
		}
		if !utf8.ValidString(got) {
			return fmt.Errorf("invalid UTF-8 output %q from %q", got, raw)
		}
		if strings.ContainsAny(got, `/\<>:"|?*`) {
			return fmt.Errorf("unsafe path character in %q from %q", got, raw)
		}
		if strings.HasPrefix(got, ".") || strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") || strings.HasPrefix(got, " ") {
			return fmt.Errorf("leading/trailing dot or space in %q from %q", got, raw)
		}
		if len(got) > maxNameBytes+1 {
			return fmt.Errorf("len(%q)=%d exceeds bound %d", got, len(got), maxNameBytes+1)
		}
		if strings.IndexFunc(got, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
			return fmt.Errorf("control/bidi rune survived in %q from %q", got, raw)
		}
		stem, _, _ := strings.Cut(got, ".")
		if reservedWindowsName(strings.TrimSpace(stem)) {
			return fmt.Errorf("reserved Windows device name %q survived sanitization of %q", got, raw)
		}
		return nil
	})
}

func TestPropManager_ReservationViewAndFreeNameMatchOracle(t *testing.T) {
	// Guards Assumption 2.2 (.hls) and Variant 2B lowest-free-slot equivalence against brute-force oracle.
	root := t.TempDir()
	proptest.Check(t, "manager.reservation_oracle_and_freename", 150, func(g *proptest.Gen) error {
		sub := filepath.Join(root, fmt.Sprintf("t%d", g.IntRange(0, 1000000)))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return err
		}
		idx := newReservationIndex()
		var entries []download.DestinationEntry
		n := g.IntRange(1, 35)
		for i := range n {
			id := fmt.Sprintf("id-%d", i)
			var dest string
			switch g.IntN(4) {
			case 0:
				k := g.IntRange(0, 12)
				name := "archive.zip"
				if k > 0 {
					name = fmt.Sprintf("archive (%d).zip", k)
				}
				dest = filepath.Join(sub, name)
			case 1:
				sfx := proptest.OneOf(g, ".part", ".part.meta", ".lock", ".hls")
				dest = filepath.Join(sub, "archive.zip"+sfx)
			case 2:
				dest = filepath.Join(sub, "nested", fmt.Sprintf("file-%d.bin", g.IntRange(0, 5)))
			default:
				dest = filepath.Join(sub, fmt.Sprintf("other-%d.bin", g.IntRange(0, 8)))
			}
			idx.set(id, dest)
			entries = append(entries, download.DestinationEntry{ID: id, Destination: dest})
		}
		// Randomly delete some items to create holes and verify slot reclamation!
		if len(entries) > 3 {
			delIdx := g.IntN(len(entries))
			delID := entries[delIdx].ID
			idx.remove(delID)
			entries = append(entries[:delIdx], entries[delIdx+1:]...)
		}

		view := newReservationView(idx)
		// Test owner() agreement with brute-force reservationsClash oracle across probes.
		probes := []string{
			filepath.Join(sub, "archive.zip"),
			filepath.Join(sub, "archive (1).zip"),
			filepath.Join(sub, "archive.zip.hls"),
			filepath.Join(sub, "archive.zip.part"),
			filepath.Join(sub, "nested"),
			filepath.Join(sub, "nested", "child.bin"),
		}
		for _, cand := range probes {
			gotOwner := view.owner(cand, "")
			wantClash := false
			for _, e := range entries {
				if reservationsClash(e.Destination, cand) {
					wantClash = true
					break
				}
			}
			if (gotOwner != "") != wantClash {
				return fmt.Errorf("owner(%q) = %q, oracle clash = %v", cand, gotOwner, wantClash)
			}
		}

		// Test view.freeName returns the EXACT same lowest free name as brute-force freeName!
		gotDest, err := view.freeName(sub, "archive.zip", "")
		if err != nil {
			return err
		}
		wantDest, err := freeName(sub, "archive.zip", func(p string) bool {
			for _, e := range entries {
				if reservationsClash(e.Destination, p) {
					return true
				}
			}
			return false
		})
		if err != nil {
			return err
		}
		if gotDest != wantDest {
			return fmt.Errorf("view.freeName = %q, oracle freeName = %q", gotDest, wantDest)
		}
		return nil
	})
}

func TestPropManager_ConfineRejectsDanglingSymlinkEscape(t *testing.T) {
	// Guards Assumption 2.1.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	proptest.Check(t, "manager.confine_dangling_symlink", 50, func(g *proptest.Gen) error {
		base := t.TempDir()
		allowed := filepath.Join(base, "downloads")
		outside := filepath.Join(base, "outside-"+g.AlphaNum(4, 10))
		if err := os.MkdirAll(allowed, 0o755); err != nil {
			return err
		}
		roots, err := resolveRoots([]string{allowed})
		if err != nil {
			return err
		}
		// Target does NOT exist -> dangling symlink inside allowed root pointing outside.
		link := filepath.Join(allowed, "escape-"+g.AlphaNum(4, 8))
		target := filepath.Join(outside, g.AlphaNum(4, 8)+".bin")
		if err := os.Symlink(target, link); err != nil {
			return err
		}
		if dest, err := confine(roots, link); err == nil {
			return fmt.Errorf("confine accepted dangling symlink escape %q -> %q (got %q)", link, target, dest)
		}
		if dest, err := confine(roots, filepath.Join(link, "nested.bin")); err == nil {
			return fmt.Errorf("confine accepted child under dangling symlink %q (got %q)", link, dest)
		}
		return nil
	})
}

func TestPropManager_MagnetDirectoryEntriesPostOrderAndFoldEquivalence(t *testing.T) {
	// Guards commits 1d26b46, 6732d38, e5b9f3d and Assumption 2.8.
	proptest.Check(t, "manager.magnet_entries_postorder_and_fold", 200, func(g *proptest.Gen) error {
		// 1. foldUnicodePath must equal norm.NFC(cases.Fold(s)) on all ASCII & Unicode strings.
		sample := g.StringFrom("abcXYZ012_-/", 0, 20)
		if g.Bool() {
			sample += proptest.OneOf(g, "café", "cafe\u0301", "Straße", "Ωmega", "文件")
		}
		if got, want := foldUnicodePath(sample), norm.NFC.String(cases.Fold().String(sample)); got != want {
			return fmt.Errorf("foldUnicodePath(%q) = %q, want %q", sample, got, want)
		}

		// 2. Valid multi-file manifests always emit ancestors strictly before descendants.
		nFiles := g.IntRange(1, 10)
		var files []magnet.PayloadFile
		seen := make(map[string]bool)
		var off int64
		for i := range nFiles {
			depth := g.IntRange(1, 3)
			parts := make([]string, depth+1)
			for d := range depth {
				parts[d] = fmt.Sprintf("dir%d", g.IntRange(0, 2))
			}
			parts[depth] = fmt.Sprintf("file-%d.bin", i)
			rel := strings.Join(parts, "/")
			if seen[rel] {
				continue
			}
			seen[rel] = true
			sz := g.Int64Range(0, 1<<20)
			files = append(files, magnet.PayloadFile{Path: parts, Size: sz, Offset: off})
			off += sz
		}
		entries, err := magnetDirectoryEntries(magnet.Manifest{Files: files, Directory: true, Total: off})
		if err != nil {
			return fmt.Errorf("valid manifest rejected: %v", err)
		}
		seenDirs := make(map[string]bool)
		for _, e := range entries {
			if idx := strings.LastIndexByte(e.Path, '/'); idx > 0 {
				parent := e.Path[:idx]
				if !seenDirs[parent] {
					return fmt.Errorf("entry %q emitted before parent directory %q", e.Path, parent)
				}
			}
			if e.Directory {
				seenDirs[e.Path] = true
			}
		}
		return nil
	})
}

type propRunner struct{}

func (propRunner) Inspect(context.Context, string, http.Header) (download.Remote, error) {
	return download.Remote{Filename: "file.bin", Size: 1024}, nil
}
func (propRunner) Download(ctx context.Context, _ download.Spec, _ func(download.Progress)) error {
	<-ctx.Done()
	return ctx.Err()
}
func (propRunner) Discard(download.Spec) error { return nil }

func TestPropManager_SnapshotSequenceQueueCacheAndBulkCoherence(t *testing.T) {
	// Guards commits 7dc5314, ab71b86, 1de34ad, 2cce672 and queueCache coherency.
	ctx := context.Background()
	proptest.Check(t, "manager.queue_cache_and_bulk_coherence", 25, func(g *proptest.Gen) error {
		dir := t.TempDir()
		root := filepath.Join(dir, "dl")
		if err := os.MkdirAll(root, 0o755); err != nil {
			return err
		}
		db, err := store.Open(filepath.Join(dir, "nimget.db"), nil)
		if err != nil {
			return err
		}
		defer db.Close()

		var lastSeq int64
		var seqErr error
		mgr, err := New(db, propRunner{}, Options{
			DownloadRoots: []string{root},
			Publish: func(ev download.Event) {
				if ev.Sequence <= lastSeq {
					seqErr = fmt.Errorf("non-monotonic event sequence %d <= %d", ev.Sequence, lastSeq)
				}
				lastSeq = ev.Sequence
			},
		})
		if err != nil {
			return err
		}

		var ids []string
		steps := g.IntRange(6, 20)
		for step := range steps {
			switch g.IntN(5) {
			case 0, 1: // Add
				it, err := mgr.Add(ctx, download.Request{
					URL:       fmt.Sprintf("https://example.test/f-%d.bin", step),
					Directory: root,
				})
				if err != nil {
					return err
				}
				ids = append(ids, it.ID)
			case 2: // Bulk Pause (with duplicates + missing ID)
				if len(ids) > 0 {
					batch := append([]string{ids[0], "missing-id"}, ids...)
					res, err := mgr.ApplyTaskAction(ctx, download.TaskActionPause, batch)
					if err != nil {
						return err
					}
					// Deduplicated count must equal unique IDs.
					if len(res) != len(ids)+1 {
						return fmt.Errorf("ApplyTaskAction len=%d, want %d", len(res), len(ids)+1)
					}
				}
			case 3: // Bulk Resume
				if len(ids) > 0 {
					_, _ = mgr.ApplyTaskAction(ctx, download.TaskActionResume, ids)
				}
			case 4: // Direct external DB create (verifies QueueVersion coherence!)
				extID := fmt.Sprintf("ext-%d", step)
				now := time.Now().UTC()
				if err := db.Create(ctx, download.Item{
					ID:          extID,
					URL:         fmt.Sprintf("https://example.test/ext-%d.bin", step),
					Destination: filepath.Join(root, fmt.Sprintf("ext-%d.bin", step)),
					Status:      download.StatusPaused,
					CreatedAt:   now,
					UpdatedAt:   now,
				}); err != nil {
					return err
				}
				ids = append(ids, extID)
			}
			// Snapshot sequence must strictly exceed previous event/snapshot sequence,
			// and cached List must match SQLite ListPublic item-for-item!
			gotItems, snapSeq, err := mgr.ListSnapshot(ctx)
			if err != nil {
				return err
			}
			if seqErr != nil {
				return seqErr
			}
			if snapSeq <= lastSeq {
				return fmt.Errorf("snapshot seq %d <= last seq %d", snapSeq, lastSeq)
			}
			lastSeq = snapSeq

			wantItems, err := db.ListPublic(ctx)
			if err != nil {
				return err
			}
			if len(gotItems) != len(wantItems) {
				return fmt.Errorf("cache len %d != SQLite len %d", len(gotItems), len(wantItems))
			}
			for i := range gotItems {
				if gotItems[i].ID != wantItems[i].ID || gotItems[i].Status != wantItems[i].Status || gotItems[i].Destination != wantItems[i].Destination {
					return fmt.Errorf("cache item[%d] = (%s,%s,%s) != SQLite (%s,%s,%s)",
						i, gotItems[i].ID, gotItems[i].Status, gotItems[i].Destination,
						wantItems[i].ID, wantItems[i].Status, wantItems[i].Destination)
				}
			}
			// HasPending must agree with presence of Queued/Running items.
			hasPend, err := mgr.HasPending(ctx)
			if err != nil {
				return err
			}
			wantPend := false
			for _, w := range wantItems {
				if w.Status == download.StatusQueued || w.Status == download.StatusRunning {
					wantPend = true
					break
				}
			}
			if hasPend != wantPend {
				return fmt.Errorf("HasPending() = %v, want %v", hasPend, wantPend)
			}
		}
		return nil
	})
}

func TestPropManager_MagnetIdentityAliasMatching(t *testing.T) {
	// Guards commits bb19a93, 3ebfc88, 2cce672.
	proptest.Check(t, "manager.magnet_identity_matching", 200, func(g *proptest.Gen) error {
		v1 := g.Hex(20)
		v2 := g.Hex(32)
		hybrid := download.TorrentIdentity{V1: v1, V2: v2}
		v1Only := download.TorrentIdentity{V1: v1}
		v2Only := download.TorrentIdentity{V2: v2}
		other := download.TorrentIdentity{V1: g.Hex(20)}

		if !hybrid.Contains(v1Only) || !hybrid.Contains(v2Only) || !hybrid.Contains(hybrid) {
			return fmt.Errorf("hybrid identity must contain v1, v2, and itself")
		}
		if hybrid.Contains(download.TorrentIdentity{}) {
			return fmt.Errorf("Contains must reject empty claim")
		}
		if other.V1 != v1 && hybrid.Contains(other) {
			return fmt.Errorf("hybrid matched unrelated v1 hash")
		}
		// Unverified v1 owner must NOT deduplicate an unverified v2 claim (could be unrelated).
		unverifiedOwner := download.Item{
			Status: download.StatusQueued,
			Magnet: &download.Magnet{TorrentIdentity: v1Only},
		}
		if matchesMagnetClaim(unverifiedOwner, v2Only) {
			return fmt.Errorf("unverified v1 owner falsely matched unverified v2 claim")
		}
		// Once verified as hybrid, it MUST match both v1Only and v2Only!
		verifiedOwner := download.Item{
			Status: download.StatusQueued,
			Magnet: &download.Magnet{TorrentIdentity: v1Only, Verified: &hybrid},
		}
		if !matchesMagnetClaim(verifiedOwner, v1Only) || !matchesMagnetClaim(verifiedOwner, v2Only) {
			return fmt.Errorf("verified hybrid owner failed to match v1/v2 alias")
		}
		return nil
	})
}

func TestPropManager_KeyringlessManualProxyPreservesSettingsAndFailsClosed(t *testing.T) {
	// Guards Assumption 4.1: when the OS keyring is unavailable on startup and
	// a manual proxy URL cannot be decrypted, non-proxy settings must be preserved
	// and proxy routing must remain ModeManual (failing closed) instead of wiping
	// settings back to defaults.
	root := t.TempDir()
	proptest.Check(t, "manager.keyringless_manual_proxy_fail_closed", 30, func(g *proptest.Gen) error {
		sub := filepath.Join(root, "kr-"+g.AlphaNum(6, 12))
		dlDir := filepath.Join(sub, "dl")
		if err := os.MkdirAll(dlDir, 0o755); err != nil {
			return err
		}
		dbPath := filepath.Join(sub, "queue.db")
		keyA := make([]byte, 32)
		keyB := make([]byte, 32)
		for i := range keyA {
			keyA[i] = byte(g.IntRange(0, 255))
			keyB[i] = keyA[i] ^ 0xAA
		}
		sealerA, err := secrets.New(keyA)
		if err != nil {
			return err
		}
		sealerB, err := secrets.New(keyB)
		if err != nil {
			return err
		}

		wantConcurrent := g.IntRange(1, 10)
		wantSpeed := g.Int64Range(100_000, 50_000_000)
		saved := settings.Default()
		saved.MaxConcurrent = wantConcurrent
		saved.SpeedLimit = wantSpeed
		saved.Proxy = netproxy.Config{Mode: netproxy.ModeManual, URL: "http://user:pw@proxy.test:8080"}

		s1, err := store.Open(dbPath, sealerA)
		if err != nil {
			return err
		}
		if err := s1.SaveSettings(context.Background(), saved); err != nil {
			_ = s1.Close()
			return err
		}
		_ = s1.Close()

		// Reopen with unreadable sealerB and construct Manager.
		s2, err := store.Open(dbPath, sealerB)
		if err != nil {
			return err
		}
		defer s2.Close()
		mgr, err := New(s2, propRunner{}, Options{DownloadRoots: []string{dlDir}})
		if err != nil {
			return fmt.Errorf("New manager under unreadable keyring failed: %w", err)
		}
		got := mgr.Settings()
		if got.MaxConcurrent != wantConcurrent || got.SpeedLimit != wantSpeed {
			return fmt.Errorf("non-proxy settings wiped on keyringless startup: got MaxConcurrent=%d SpeedLimit=%d, want %d/%d",
				got.MaxConcurrent, got.SpeedLimit, wantConcurrent, wantSpeed)
		}
		if got.Proxy.Mode != netproxy.ModeManual || got.Proxy.URL != "" {
			return fmt.Errorf("expected fail-closed manual proxy with empty URL, got %+v", got.Proxy)
		}
		if !netproxy.Effective(got.Proxy) {
			return fmt.Errorf("expected netproxy.Effective to remain true (fail closed)")
		}
		return nil
	})
}
