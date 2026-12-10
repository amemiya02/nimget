package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/proptest"
	"github.com/amemiya02/nimget/internal/secrets"
	"github.com/amemiya02/nimget/internal/settings"
)

// Property tests converting historical store bug fixes and implicit assumptions:
//   - Assumption 4.2: sqliteDSN safely opens paths containing ?, #, and %
//   - 2f69828: site credentials stay attached to their saved rules under unreadable keyring
//   - Queue cache coherence: UpdateMany / DeleteMany preserve sealed headers and bump QueueVersion

func TestSQLiteDSNFormatting(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		prefix string
	}{
		{name: "posix absolute with hash", path: "/tmp/dir#1/queue.db", prefix: "file:///tmp/dir%231/queue.db?_pragma="},
		{name: "windows drive letter with hash", path: "C:/Users/runner/dir_x#frag/queue.db", prefix: "file:///C:/Users/runner/dir_x%23frag/queue.db?_pragma="},
		{name: "windows UNC path with percent", path: "//server/share/p%20q/queue.db", prefix: "file:////server/share/p%2520q/queue.db?_pragma="},
		{name: "relative path with hash", path: "rel#dir/queue.db", prefix: "file:rel%23dir/queue.db?_pragma="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sqliteDSN(tc.path)
			if !strings.HasPrefix(got, tc.prefix) {
				t.Fatalf("sqliteDSN(%q) = %q, want prefix %q", tc.path, got, tc.prefix)
			}
		})
	}
}

func TestPropStore_TimestampChronologicalOrder(t *testing.T) {
	// Guards fixed-width UTC nanosecond formatting so SQLite TEXT ORDER BY
	// created_at, id never inverts ".123450Z" vs ".123451Z".
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "ts.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	base := time.Date(2026, 12, 10, 7, 38, 32, 0, time.UTC)
	offsets := []time.Duration{
		0,
		100 * time.Microsecond,
		123450 * time.Microsecond, // variable-width RFC3339Nano would emit ".12345Z"
		123451 * time.Microsecond, // variable-width RFC3339Nano would emit ".123451Z" (< ".12345Z" lexically!)
		500000 * time.Microsecond,
		500001 * time.Nanosecond,
		999999999 * time.Nanosecond,
	}
	// Insert out of chronological order and with inverted IDs to ensure
	// ordering comes strictly from created_at.
	for i := len(offsets) - 1; i >= 0; i-- {
		ts := base.Add(offsets[i])
		item := download.Item{
			ID:          fmt.Sprintf("item-%02d", len(offsets)-i),
			URL:         fmt.Sprintf("https://example.com/%d", i),
			Destination: filepath.Join(root, fmt.Sprintf("f-%d.bin", i)),
			Status:      download.StatusQueued,
			CreatedAt:   ts,
			UpdatedAt:   ts,
		}
		if err := s.Create(ctx, item); err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
	}
	listed, err := s.ListPublic(ctx)
	if err != nil {
		t.Fatalf("ListPublic: %v", err)
	}
	if len(listed) != len(offsets) {
		t.Fatalf("ListPublic returned %d items, want %d", len(listed), len(offsets))
	}
	for i := 1; i < len(listed); i++ {
		if listed[i-1].CreatedAt.After(listed[i].CreatedAt) {
			t.Fatalf("ListPublic out of chronological order at index %d: %s > %s",
				i, listed[i-1].CreatedAt.Format(time.RFC3339Nano), listed[i].CreatedAt.Format(time.RFC3339Nano))
		}
	}
}

func TestPropStore_SQLitePathWithURISpecialChars(t *testing.T) {
	// Guards Assumption 4.2.
	root := t.TempDir()
	specials := []string{"x#frag", "p%20q", "combo#b%25c"}
	tails := []string{"v1", "s#1", "p%25"}
	if runtime.GOOS != "windows" {
		// '?' is illegal in NTFS filenames but valid on POSIX filesystems.
		specials = append(specials, "a?b=1", "combo?a=1#b%25c")
		tails = append(tails, "v2?mode=ro")
	}
	proptest.Check(t, "store.sqlite_special_chars_path", 40, func(g *proptest.Gen) error {
		sub := fmt.Sprintf("dir_%s_%s_%s",
			proptest.OneOf(g, specials...),
			g.AlphaNum(3, 8),
			proptest.OneOf(g, tails...),
		)
		path := filepath.Join(root, sub, "queue.db")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		s, err := Open(path, nil)
		if err != nil {
			return fmt.Errorf("OpenSQLite(%q) failed: %w", path, err)
		}
		defer s.Close()

		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Second)
		item := download.Item{
			ID:          "task-" + g.AlphaNum(4, 10),
			URL:         "https://example.com/" + g.AlphaNum(3, 10),
			Destination: filepath.Join(root, "file.bin"),
			Status:      download.StatusQueued,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := s.Create(ctx, item); err != nil {
			return fmt.Errorf("Create failed: %w", err)
		}
		got, err := s.Get(ctx, item.ID)
		if err != nil {
			return fmt.Errorf("Get failed: %w", err)
		}
		if got.URL != item.URL || got.ID != item.ID {
			return fmt.Errorf("round-trip mismatch: got %+v want %+v", got, item)
		}
		return nil
	})
}

func TestPropStore_UnreadableKeyringKeepsSiteCredentialsBound(t *testing.T) {
	// Guards commit 2f69828 & Assumption 4.1.
	root := t.TempDir()
	proptest.Check(t, "store.site_credentials_bound_unreadable_keyring", 60, func(g *proptest.Gen) error {
		dbPath := filepath.Join(root, fmt.Sprintf("keyring-%s.db", g.AlphaNum(6, 12)))
		ctx := context.Background()

		sealerA, err := secrets.New(bytes32(g))
		if err != nil {
			return err
		}
		sealerB, err := secrets.New(bytes32Different(g, bytes32(g)))
		if err != nil {
			return err
		}
		s1, err := Open(dbPath, sealerA)
		if err != nil {
			return err
		}
		host1 := g.Host()
		host2 := g.Host()
		for host2 == host1 {
			host2 = g.Host()
		}
		pw1 := "pw-" + g.AlphaNum(6, 14)
		pw2 := "pw-" + g.AlphaNum(6, 14)
		orig := settings.Default()
		orig.MaxConcurrent = g.IntRange(1, 8)
		orig.Proxy = netproxy.Config{Mode: netproxy.ModeManual, URL: "http://user:" + g.AlphaNum(4, 10) + "@proxy.example:8080"}
		orig.Sites = []settings.Site{
			{Host: host1, Username: "u1", Password: pw1, Headers: map[string]string{"X-Api": "k1"}},
			{Host: host2, Username: "u2", Password: pw2},
		}
		if err := s1.SaveSettings(ctx, orig); err != nil {
			_ = s1.Close()
			return fmt.Errorf("initial SaveSettings: %w", err)
		}
		_ = s1.Close()

		// Reopen with unreadable keyring (different key).
		s2, err := Open(dbPath, sealerB)
		if err != nil {
			return err
		}
		loaded, ok, err := s2.LoadSettings(ctx)
		if err != nil || !ok {
			_ = s2.Close()
			return fmt.Errorf("LoadSettings under unreadable keyring: ok=%v err=%v", ok, err)
		}
		if loaded.MaxConcurrent != orig.MaxConcurrent {
			_ = s2.Close()
			return fmt.Errorf("non-secret setting lost: MaxConcurrent=%d want %d", loaded.MaxConcurrent, orig.MaxConcurrent)
		}
		// Editing non-secret settings while keeping Sites unchanged must succeed and preserve sealed blob.
		edited := loaded
		edited.MaxConcurrent = g.IntRange(1, 10)
		if err := s2.SaveSettings(ctx, edited); err != nil {
			_ = s2.Close()
			return fmt.Errorf("saving non-secret settings failed: %w", err)
		}
		// Reordering or editing site rules must be rejected to prevent shifting credentials onto another host.
		reordered := edited
		reordered.Sites = []settings.Site{edited.Sites[1], edited.Sites[0]}
		if err := s2.SaveSettings(ctx, reordered); !errors.Is(err, download.ErrInvalidSettings) {
			_ = s2.Close()
			return fmt.Errorf("expected ErrInvalidSettings on site reorder with unreadable keyring, got %v", err)
		}
		_ = s2.Close()

		// Reopen with original sealer: both site passwords and proxy URL must be completely intact!
		s3, err := Open(dbPath, sealerA)
		if err != nil {
			return err
		}
		defer s3.Close()
		restored, ok, err := s3.LoadSettings(ctx)
		if err != nil || !ok {
			return fmt.Errorf("restore LoadSettings: ok=%v err=%v", ok, err)
		}
		if restored.Sites[0].Password != pw1 || restored.Sites[1].Password != pw2 || restored.Proxy.URL != orig.Proxy.URL {
			return fmt.Errorf("sealed credentials corrupted after non-secret save: got %+v", restored)
		}
		if restored.MaxConcurrent != edited.MaxConcurrent {
			return fmt.Errorf("edited MaxConcurrent not persisted: got %d want %d", restored.MaxConcurrent, edited.MaxConcurrent)
		}
		return nil
	})
}

func TestPropStore_BatchMutationsPreserveSealedHeadersAndBumpVersion(t *testing.T) {
	// Guards single-transaction UpdateMany/DeleteMany atomicity, sealed header preservation, and QueueVersion monotonicity.
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "batch.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	proptest.Check(t, "store.batch_mutations_version_and_headers", 60, func(g *proptest.Gen) error {
		n := g.IntRange(2, 12)
		now := time.Now().UTC().Truncate(time.Second)
		var items []download.Item
		secretHeaders := make(map[string]map[string]string, n)
		for i := range n {
			id := fmt.Sprintf("b-%d-%s", i, g.AlphaNum(4, 8))
			hdr := map[string]string{"Authorization": "Bearer " + g.AlphaNum(8, 16)}
			secretHeaders[id] = hdr
			item := download.Item{
				ID:          id,
				URL:         "https://example.com/" + id,
				Destination: filepath.Join(root, id+".bin"),
				Status:      download.StatusQueued,
				Headers:     hdr,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			vBefore := s.QueueVersion()
			if err := s.Create(ctx, item); err != nil {
				return err
			}
			if s.QueueVersion() <= vBefore {
				return fmt.Errorf("Create did not increment QueueVersion")
			}
			items = append(items, item)
		}

		// UpdateMany with stripped Headers (as Manager's public cache does): stored headers MUST stay intact!
		var updates []download.Item
		for _, it := range items {
			cp := it
			cp.Headers = nil
			cp.Status = download.StatusPaused
			cp.Completed = g.Int64Range(0, 10000)
			updates = append(updates, cp)
		}
		vBefore := s.QueueVersion()
		if err := s.UpdateMany(ctx, updates); err != nil {
			return fmt.Errorf("UpdateMany: %w", err)
		}
		if s.QueueVersion() <= vBefore {
			return fmt.Errorf("UpdateMany did not increment QueueVersion")
		}
		for _, it := range updates {
			got, err := s.Get(ctx, it.ID)
			if err != nil {
				return err
			}
			if got.Status != download.StatusPaused || got.Completed != it.Completed {
				return fmt.Errorf("UpdateMany state mismatch for %s", it.ID)
			}
			if got.Headers["Authorization"] != secretHeaders[it.ID]["Authorization"] {
				return fmt.Errorf("UpdateMany clobbered sealed header for %s: got %q want %q", it.ID, got.Headers["Authorization"], secretHeaders[it.ID]["Authorization"])
			}
		}

		// DeleteMany removes every specified ID and bumps QueueVersion.
		var delIDs []string
		for _, it := range items {
			delIDs = append(delIDs, it.ID)
		}
		vBefore = s.QueueVersion()
		if err := s.DeleteMany(ctx, delIDs); err != nil {
			return fmt.Errorf("DeleteMany: %w", err)
		}
		if s.QueueVersion() <= vBefore {
			return fmt.Errorf("DeleteMany did not increment QueueVersion")
		}
		remaining, err := s.ListPublic(ctx)
		if err != nil {
			return err
		}
		for _, r := range remaining {
			if slices.Contains(delIDs, r.ID) || strings.HasPrefix(r.ID, delIDs[0][:6]) && slices.Contains(delIDs, r.ID) {
				return fmt.Errorf("deleted ID %s still present", r.ID)
			}
		}
		return nil
	})
}

func bytes32(g *proptest.Gen) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(g.IntRange(0, 255))
	}
	return b
}

func bytes32Different(g *proptest.Gen, other []byte) []byte {
	b := bytes32(g)
	b[0] = other[0] ^ 0xFF
	return b
}
