package hls

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newBenchHLSServer(b *testing.B, segments int, segSize int, encrypted bool) *httptest.Server {
	b.Helper()
	files := make(map[string][]byte, segments+2)
	key := []byte("0123456789abcdef")
	var pl strings.Builder
	pl.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n")
	if encrypted {
		files["/key.bin"] = key
		pl.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"/key.bin\"\n")
	}
	for i := range segments {
		raw := payload(i+1, segSize)
		if encrypted {
			iv := make([]byte, 16)
			iv[15] = byte(i)
			iv[14] = byte(i >> 8)
			raw = encrypt(key, iv, raw)
		}
		name := fmt.Sprintf("/seg-%04d.ts", i)
		files[name] = raw
		fmt.Fprintf(&pl, "#EXTINF:4.0,\n%s\n", name)
	}
	pl.WriteString("#EXT-X-ENDLIST\n")
	files["/index.m3u8"] = []byte(pl.String())

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	b.Cleanup(ts.Close)
	return ts
}

func BenchmarkHLSDownloadPlain64Segs(b *testing.B) {
	const segments = 64
	const segSize = 256 << 10
	ts := newBenchHLSServer(b, segments, segSize, false)
	dir := b.TempDir()
	b.SetBytes(segments * segSize)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("plain-%d.ts", i))
		if err := Download(context.Background(), ts.URL+"/index.m3u8", dest, Options{Concurrency: 8}, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}

func BenchmarkHLSDownloadEncrypted64Segs(b *testing.B) {
	const segments = 64
	const segSize = 256 << 10
	ts := newBenchHLSServer(b, segments, segSize, true)
	dir := b.TempDir()
	b.SetBytes(segments * segSize)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("enc-%d.ts", i))
		if err := Download(context.Background(), ts.URL+"/index.m3u8", dest, Options{Concurrency: 8}, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}
