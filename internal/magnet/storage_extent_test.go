package magnet

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// A payload that was checked in full and holds no piece needs no second check.
// One that could not be read may still hold some.
func TestCheckedEmptyPayloadIsUntouched(t *testing.T) {
	info := &metainfo.Info{Name: "payload", PieceLength: 4, Length: 8, Pieces: make([]byte, 40)}
	manifest := Manifest{Total: 8, Files: []PayloadFile{{Path: []string{"payload"}, Size: 8}}, extents: []int{0}}
	for name, tc := range map[string]struct {
		found      []bool // what the check says of each piece it reaches
		unreadable bool
		untouched  bool
	}{
		"none found":        {found: []bool{false, false}, untouched: true},
		"one found":         {found: []bool{false, true}},
		"check interrupted": {found: []bool{false}},
		"unreadable":        {found: []bool{false, false}, unreadable: true},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := os.Create(filepath.Join(t.TempDir(), "payload"))
			if err != nil {
				t.Fatal(err)
			}
			st := NewFileStorage(manifest, file, true)
			defer st.Close()
			tor, err := st.OpenTorrent(t.Context(), info, metainfo.Hash{})
			if err != nil {
				t.Fatal(err)
			}
			if tc.unreadable {
				_ = file.Close()
			}
			for i, complete := range tc.found {
				piece := tor.Piece(info.Piece(i))
				if _, err := piece.ReadAt(make([]byte, 4), 0); errors.Is(err, io.EOF) == tc.unreadable {
					t.Fatalf("reading a piece: %v", err)
				}
				mark := piece.MarkNotComplete
				if complete {
					mark = piece.MarkComplete
				}
				if err := mark(); err != nil {
					t.Fatal(err)
				}
			}
			if got := st.Untouched(); got != tc.untouched {
				t.Errorf("untouched = %v", got)
			}
		})
	}
}

// A new payload has nothing to hash. While no byte came, the next attempt has
// nothing to hash either.
func TestUntouchedPayloadNeedsNoCheck(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "payload"))
	if err != nil {
		t.Fatal(err)
	}
	info := &metainfo.Info{Name: "payload", PieceLength: 4, Length: 8, Pieces: make([]byte, 40)}
	manifest := Manifest{Total: 8, Files: []PayloadFile{{Path: []string{"payload"}, Size: 8}}, extents: []int{0}}
	saved := NewFileStorage(manifest, file, true)
	if saved.Untouched() {
		t.Error("a payload that may hold pieces counts as untouched")
	}
	st := NewFileStorage(manifest, file, false)
	defer st.Close()
	for _, s := range []StagedPayload{saved, st} {
		tor, err := s.OpenTorrent(t.Context(), info, metainfo.Hash{})
		if err != nil {
			t.Fatal(err)
		}
		if known := tor.Piece(info.Piece(0)).Completion().Ok; known != (s == st) {
			t.Errorf("piece state known = %v", known)
		}
		if s == saved {
			continue
		}
		if !s.Untouched() {
			t.Error("an unused payload counts as written")
		}
		if _, err := tor.Piece(info.Piece(1)).WriteAt([]byte("data"), 0); err != nil {
			t.Fatal(err)
		}
		if s.Untouched() {
			t.Error("a written payload counts as untouched")
		}
	}
}
