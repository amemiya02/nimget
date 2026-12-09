package magnet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func TestDirectoryStorageHandlePoolUpgradeEvictionAndSync(t *testing.T) {
	// Exceed maxCachedFiles (64) to exercise LRU eviction, read->write upgrade,
	// concurrent access under -race, and dirty-evicted Sync().
	const numFiles = 80
	const fileSize = 32 << 10
	srcDir := t.TempDir()
	rootDir := filepath.Join(srcDir, "many")
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	for i := range numFiles {
		p := filepath.Join(rootDir, fmt.Sprintf("f-%03d.bin", i))
		if err := os.WriteFile(p, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 32 << 10}
	if err := info.BuildFromFilePath(rootDir); err != nil {
		t.Fatal(err)
	}
	raw, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: raw}
	parsedInfo, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	m, err := readManifest(&parsedInfo)
	if err != nil {
		t.Fatal(err)
	}

	stageDir := t.TempDir()
	for _, f := range m.Files {
		if f.Pad {
			continue
		}
		p := filepath.Join(stageDir, filepath.FromSlash(strings.Join(f.Path, "/")))
		if err := os.WriteFile(p, make([]byte, f.Size), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var opens atomic.Int64
	openFn := func(rel string, write bool) (*os.File, error) {
		opens.Add(1)
		flag := os.O_RDONLY
		if write {
			flag = os.O_RDWR
		}
		return os.OpenFile(filepath.Join(stageDir, filepath.FromSlash(rel)), flag, 0)
	}
	var dirSynced atomic.Bool
	st := NewDirectoryStorage(m, openFn, func() error {
		dirSynced.Store(true)
		return nil
	}, func() error { return nil }, false)

	tor, err := st.OpenTorrent(context.Background(), m.info, metainfo.Hash{})
	if err != nil {
		t.Fatal(err)
	}

	// First read every piece (opens read-only), then concurrently write & read
	// every piece (upgrades to read-write and triggers eviction > 64).
	var wg sync.WaitGroup
	for pi := range m.info.NumPieces() {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p := tor.Piece(m.info.Piece(idx))
			buf := make([]byte, 16<<10)
			if _, err := p.ReadAt(buf, 0); err != nil {
				t.Errorf("initial read piece %d: %v", idx, err)
				return
			}
			if _, err := p.WriteAt(payload[:16<<10], 0); err != nil {
				t.Errorf("write piece %d first half: %v", idx, err)
				return
			}
			if _, err := p.WriteAt(payload[16<<10:], 16<<10); err != nil {
				t.Errorf("write piece %d second half: %v", idx, err)
				return
			}
			got := make([]byte, fileSize)
			if _, err := p.ReadAt(got, 0); err != nil {
				t.Errorf("verify read piece %d: %v", idx, err)
				return
			}
			for i := range got {
				if got[i] != payload[i] {
					t.Errorf("piece %d byte %d = %d, want %d", idx, i, got[i], payload[i])
					return
				}
			}
		}(pi)
	}
	wg.Wait()

	if err := st.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if !dirSynced.Load() {
		t.Fatal("directory sync callback was not called")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Verify every staged file matches payload on disk.
	for i := range numFiles {
		got, err := os.ReadFile(filepath.Join(stageDir, fmt.Sprintf("f-%03d.bin", i)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(payload) {
			t.Fatalf("file %d content mismatch after Close", i)
		}
	}
}
