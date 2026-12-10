package magnet

import (
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting historical magnet bug fixes and implicit assumptions
// into permanent randomized invariants:
//   - 06091bf / e5b9f3d / Assumption 3.8: IsLink colon check, v1/v2/hybrid Parse normalization,
//     tracker hint stripping from publicURL, invalid tracker rejection
//   - Assumption 1.6: handlePool.Sync covers evicted dirty files even after read-only re-caching

func TestPropMagnet_LinkParsingAndIsLink(t *testing.T) {
	// Guards commits 06091bf, e5b9f3d and Assumption 3.8.
	proptest.Check(t, "magnet.link_parse_and_islink", 300, func(g *proptest.Gen) error {
		// Bare word "magnet" without colon must NEVER be classified as a magnet link.
		if IsLink("magnet") || IsLink("MAGNET") || IsLink("magnet-file.zip") {
			return fmt.Errorf("IsLink matched string without colon")
		}

		v1Bytes := g.Bytes(20, 20)
		v1Hex := hex.EncodeToString(v1Bytes)
		v1B32 := base32.StdEncoding.EncodeToString(v1Bytes)
		v2Hex := g.Hex(32)
		secretTracker := "https://tracker." + g.Host() + "/announce?passkey=" + g.Hex(8)

		var uri string
		wantV1, wantV2 := "", ""
		switch g.IntN(3) {
		case 0: // v1 (hex or base32, random case)
			h := v1Hex
			if g.Bool() {
				h = v1B32
			}
			if g.Bool() {
				h = strings.ToUpper(h)
			}
			uri = fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=test&tr=%s", h, secretTracker)
			wantV1 = v1Hex
		case 1: // v2
			h := v2Hex
			if g.Bool() {
				h = strings.ToUpper(h)
			}
			uri = fmt.Sprintf("magnet:?xt=urn:btmh:1220%s&tr=%s", h, secretTracker)
			wantV2 = v2Hex
		case 2: // hybrid v1 + v2
			uri = fmt.Sprintf("magnet:?xt=urn:btih:%s&xt=urn:btmh:1220%s&tr=%s", v1Hex, v2Hex, secretTracker)
			wantV1, wantV2 = v1Hex, v2Hex
		}

		if !IsLink(uri) {
			return fmt.Errorf("IsLink(%q) = false", uri)
		}
		src, _, pub, err := Parse(uri)
		if err != nil {
			return fmt.Errorf("Parse(%q) failed: %v", uri, err)
		}
		if src.V1 != wantV1 || src.V2 != wantV2 {
			return fmt.Errorf("parsed (%q,%q) != want (%q,%q)", src.V1, src.V2, wantV1, wantV2)
		}
		// Public URL must NEVER contain tracker passkeys/hints.
		if strings.Contains(pub, "passkey") || strings.Contains(pub, "tr=") {
			return fmt.Errorf("publicURL leaked tracker hint: %q", pub)
		}
		return nil
	})
}

func TestPropMagnet_HandlePoolSyncCoversEvictedDirtyReadOnlyReopen(t *testing.T) {
	// Guards Assumption 1.6 (evicted dirty file re-opened read-only must STILL be fsynced by Sync).
	proptest.Check(t, "magnet.handle_pool_sync_evicted_dirty", 15, func(g *proptest.Gen) error {
		dir := t.TempDir()
		numFiles := maxCachedFiles + g.IntRange(4, 16)
		for i := range numFiles {
			p := filepath.Join(dir, fmt.Sprintf("f-%03d.bin", i))
			if err := os.WriteFile(p, make([]byte, 32), 0o600); err != nil {
				return err
			}
		}
		pool := newHandlePool(func(rel string, write bool) (*os.File, error) {
			flags := os.O_RDONLY
			if write {
				flags = os.O_RDWR
			}
			return os.OpenFile(filepath.Join(dir, rel), flags, 0o600)
		}, nil, nil)
		defer pool.Close()

		// 1. Write to file 0 -> dirty in cache.
		h0, err := pool.acquire("f-000.bin", true)
		if err != nil {
			return err
		}
		if _, err := h0.file.WriteAt([]byte("hello"), 0); err != nil {
			return err
		}
		if err := pool.release(h0, true); err != nil {
			return err
		}

		// 2. Evict file 0 by opening maxCachedFiles+ other files.
		for i := 1; i < numFiles; i++ {
			rel := fmt.Sprintf("f-%03d.bin", i)
			h, err := pool.acquire(rel, false)
			if err != nil {
				return err
			}
			_ = pool.release(h, false)
		}

		// 3. Re-cache file 0 read-only (h.dirty == false while f-000.bin is in evictedDirty!).
		h0ro, err := pool.acquire("f-000.bin", false)
		if err != nil {
			return err
		}
		_ = pool.release(h0ro, false)

		// 4. Sync() MUST sync f-000.bin and clear it from evictedDirty!
		if err := pool.Sync(); err != nil {
			return fmt.Errorf("pool.Sync: %v", err)
		}
		pool.mu.Lock()
		_, stillDirty := pool.evictedDirty["f-000.bin"]
		pool.mu.Unlock()
		if stillDirty {
			return fmt.Errorf("f-000.bin remained unsynced in evictedDirty after Sync()")
		}
		return nil
	})
}
