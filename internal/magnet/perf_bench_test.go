package magnet

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func buildBenchManifest(b *testing.B, files int, fileSize int) (Manifest, string) {
	b.Helper()
	srcDir := b.TempDir()
	rootDir := filepath.Join(srcDir, "album")
	r := rand.New(rand.NewPCG(7, 11))
	buf := make([]byte, fileSize)
	for i := range files {
		sub := filepath.Join(rootDir, fmt.Sprintf("disc-%02d", i/4), fmt.Sprintf("sub-%02d", i%2))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			b.Fatal(err)
		}
		for j := 0; j+8 <= len(buf); j += 8 {
			v := r.Uint64()
			buf[j] = byte(v)
			buf[j+1] = byte(v >> 8)
			buf[j+2] = byte(v >> 16)
			buf[j+3] = byte(v >> 24)
			buf[j+4] = byte(v >> 32)
			buf[j+5] = byte(v >> 40)
			buf[j+6] = byte(v >> 48)
			buf[j+7] = byte(v >> 56)
		}
		p := filepath.Join(sub, fmt.Sprintf("track-%03d.bin", i))
		if err := os.WriteFile(p, buf, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 256 << 10}
	if err := info.BuildFromFilePath(rootDir); err != nil {
		b.Fatal(err)
	}
	raw, err := bencode.Marshal(info)
	if err != nil {
		b.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: raw}
	parsedInfo, err := mi.UnmarshalInfo()
	if err != nil {
		b.Fatal(err)
	}
	m, err := readManifest(&parsedInfo)
	if err != nil {
		b.Fatal(err)
	}
	return m, rootDir
}

func BenchmarkMagnetDirectoryWriteRead16KiBChunks(b *testing.B) {
	const numFiles = 16
	const fileSize = 512 << 10 // 8 MiB total
	m, rootDir := buildBenchManifest(b, numFiles, fileSize)
	dir := b.TempDir()
	// Create matching empty target files
	for _, f := range m.Files {
		if f.Pad {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(strings.Join(f.Path, "/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	_ = rootDir
	chunk := make([]byte, 16<<10)
	for i := range chunk {
		chunk[i] = byte(i)
	}
	readBuf := make([]byte, 16<<10)
	openFn := func(rel string, write bool) (*os.File, error) {
		flag := os.O_RDONLY
		if write {
			flag = os.O_RDWR
		}
		return os.OpenFile(filepath.Join(dir, filepath.FromSlash(rel)), flag, 0)
	}
	b.SetBytes(m.Total * 2) // write + read
	b.ResetTimer()
	for range b.N {
		st := NewDirectoryStorage(m, openFn, func() error { return nil }, func() error { return nil }, false)
		tor, err := st.OpenTorrent(context.Background(), m.info, metainfo.Hash{})
		if err != nil {
			b.Fatal(err)
		}
		for pi := range m.info.NumPieces() {
			p := tor.Piece(m.info.Piece(pi))
			plen := m.info.Piece(pi).Length()
			for off := int64(0); off < plen; off += int64(len(chunk)) {
				n := min(int64(len(chunk)), plen-off)
				if _, err := p.WriteAt(chunk[:n], off); err != nil {
					b.Fatal(err)
				}
			}
			for off := int64(0); off < plen; off += int64(len(readBuf)) {
				n := min(int64(len(readBuf)), plen-off)
				if _, err := p.ReadAt(readBuf[:n], off); err != nil {
					b.Fatal(err)
				}
			}
		}
		if err := st.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMagnetVerifyDirectory16MiB(b *testing.B) {
	const numFiles = 16
	const fileSize = 1 << 20 // 16 MiB total
	m, rootDir := buildBenchManifest(b, numFiles, fileSize)
	b.SetBytes(m.Total)
	b.ResetTimer()
	for range b.N {
		err := m.VerifyDirectory(context.Background(), func(pf PayloadFile, verify func(*os.File) (string, error)) error {
			f, err := os.Open(filepath.Join(rootDir, filepath.FromSlash(strings.Join(pf.Path, "/"))))
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = verify(f)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
