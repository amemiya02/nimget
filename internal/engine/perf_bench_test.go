package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func benchData(size int) []byte {
	data := make([]byte, size)
	r := rand.New(rand.NewPCG(42, 99))
	for i := 0; i+8 <= size; i += 8 {
		v := r.Uint64()
		data[i] = byte(v)
		data[i+1] = byte(v >> 8)
		data[i+2] = byte(v >> 16)
		data[i+3] = byte(v >> 24)
		data[i+4] = byte(v >> 32)
		data[i+5] = byte(v >> 40)
		data[i+6] = byte(v >> 48)
		data[i+7] = byte(v >> 56)
	}
	return data
}

func BenchmarkEngineRanged64MiB(b *testing.B) {
	const size = 64 << 20
	data := benchData(size)
	srv := &fileServer{data: data, etag: `"bench-64m"`}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	e, err := New(Config{Connections: 8})
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	b.SetBytes(size)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("ranged-%d.bin", i))
		if err := e.Download(context.Background(), ts.URL+"/file.bin", dest, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}

func BenchmarkEngineSmall256KiB(b *testing.B) {
	const size = 256 << 10
	data := benchData(size)
	srv := &fileServer{data: data, etag: `"bench-256k"`}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	e, err := New(Config{Connections: 8})
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	b.SetBytes(size)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("small-%d.bin", i))
		if err := e.Download(context.Background(), ts.URL+"/small.bin", dest, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}

func BenchmarkEngineSingle16MiB(b *testing.B) {
	const size = 16 << 20
	data := benchData(size)
	srv := &fileServer{data: data, etag: `"bench-single"`, noRanges: true}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	e, err := New(Config{Connections: 1})
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	b.SetBytes(size)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("single-%d.bin", i))
		if err := e.Download(context.Background(), ts.URL+"/single.bin", dest, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}

func BenchmarkEngineChecksum64MiB(b *testing.B) {
	const size = 64 << 20
	data := benchData(size)
	sum := sha256.Sum256(data)
	cs, err := parseChecksum("sha256:" + hex.EncodeToString(sum[:]))
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	path := filepath.Join(dir, "file.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(size)
	b.ResetTimer()
	for range b.N {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		if err := cs.verify(f); err != nil {
			f.Close()
			b.Fatal(err)
		}
		f.Close()
	}
}

func BenchmarkEngineSingleWithNoValidator(b *testing.B) {
	const size = 1 << 20
	data := benchData(size)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		_, _ = w.Write(data)
	}))
	defer ts.Close()
	_ = bytes.NewReader(data)
	e, err := New(Config{Connections: 8})
	if err != nil {
		b.Fatal(err)
	}
	dir := b.TempDir()
	b.SetBytes(size)
	b.ResetTimer()
	for i := range b.N {
		dest := filepath.Join(dir, fmt.Sprintf("noval-%d.bin", i))
		if err := e.Download(context.Background(), ts.URL+"/f.bin", dest, nil); err != nil {
			b.Fatal(err)
		}
		_ = os.Remove(dest)
	}
}
