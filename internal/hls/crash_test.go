package hls

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/proptest"
)

// A crash runs no cleanup code: whatever the work directory holds at that
// instant is all a restarted service gets. This test copies the directory in
// the middle of a download, once a checkpoint is due, and resumes from the copy.
func TestCrashKeepsFinishedSegments(t *testing.T) {
	const segments, finished = 24, 20
	s := newServer(t)
	want := clearStream(s, segments)
	s.setHook(func(_ http.ResponseWriter, r *http.Request, _ int) bool {
		var i int
		if _, err := fmt.Sscanf(r.URL.Path, "/s%d.ts", &i); err == nil && i >= finished {
			<-r.Context().Done()
			return true
		}
		return false
	})
	dest, crashed := destPath(t), destPath(t)
	opts := fastOpts()
	opts.ResumeKey = "task"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- Download(ctx, s.URL+"/media.m3u8", dest, opts, nil) }()
	for deadline := time.Now().Add(5 * checkpointInterval); ; time.Sleep(20 * time.Millisecond) {
		if state, err := readWorkState(dest + ".hls"); err == nil && state.Segments == finished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no checkpoint covers the %d finished segments", finished)
		}
	}
	if err := os.CopyFS(crashed+".hls", os.DirFS(dest+".hls")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("first run: %v", err)
	}

	s.setHook(nil)
	if err := Download(context.Background(), s.URL+"/media.m3u8", crashed, opts, nil); err != nil {
		t.Fatal(err)
	}
	assertFile(t, crashed, want)
	for i := range finished {
		if n := s.count(fmt.Sprintf("/s%d.ts", i)); n != 1 {
			t.Fatalf("finished segment %d fetched %d times", i, n)
		}
	}
}

// Version 1.5.1 kept finished segments only as NNNNNN.seg files, next to an
// abandoned .assembly-* file. An upgrade must continue from them.
func TestResumesWorkOfVersion151(t *testing.T) {
	s := newServer(t)
	want := clearStream(s, 5)
	s.set("/s2.ts", nil)
	dest := destPath(t)
	opts := fastOpts()
	opts.Concurrency = 1
	if err := Download(context.Background(), s.URL+"/media.m3u8", dest, opts, nil); err == nil {
		t.Fatal("first run succeeded")
	}
	work := dest + ".hls"
	state, err := readWorkState(work)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, "assembly")); err != nil {
		t.Fatal(err)
	}
	state.Segments, state.Bytes = 0, 0
	if err := state.write(work); err != nil {
		t.Fatal(err)
	}
	clearStream(s, 5) // brings s2 back
	for _, i := range []int{0, 1, 3} {
		if err := os.WriteFile(segPath(work, i), payload(i, 3000+i*97), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, ".assembly-123"), []byte("abandoned"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := map[int]int{}
	for i := range 5 {
		before[i] = s.count(fmt.Sprintf("/s%d.ts", i))
	}
	if err := Download(context.Background(), s.URL+"/media.m3u8", dest, opts, nil); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dest, want)
	for i, wantFetches := range []int{0, 0, 1, 0, 1} {
		if n := s.count(fmt.Sprintf("/s%d.ts", i)) - before[i]; n != wantFetches {
			t.Errorf("segment %d fetched %d times after the upgrade, want %d", i, n, wantFetches)
		}
	}
}

// An encrypted segment larger than the memory cap survives a cut connection.
func TestLargeEncryptedSegmentRetries(t *testing.T) {
	s := newServer(t)
	key, plain := payload(9, 16), payload(1, 2*maxInMemorySegment+12345)
	body := encrypt(key, seqIV(0), plain)
	s.set("/k.key", key)
	s.set("/s0.ts", body)
	s.set("/media.m3u8", []byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"k.key\"\n#EXTINF:4,\ns0.ts\n#EXT-X-ENDLIST\n"))
	s.setHook(func(w http.ResponseWriter, r *http.Request, hit int) bool {
		if r.URL.Path != "/s0.ts" || hit > 1 {
			return false
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body[:len(body)-100])
		panic(http.ErrAbortHandler)
	})
	dest := destPath(t)
	if err := Download(context.Background(), s.URL+"/media.m3u8", dest, fastOpts(), nil); err != nil {
		t.Fatal(err)
	}
	assertFile(t, dest, plain)
	if n := s.count("/s0.ts"); n != 2 {
		t.Fatalf("segment requested %d times, want 2", n)
	}
}

// Whatever order segments finish in, and however often the download stops or
// crashes in between, the result is the segments in playlist order.
func TestPropHLS_AssemblyOrder(t *testing.T) {
	proptest.Check(t, "hls.assembly_order", 60, func(g *proptest.Gen) error {
		work := filepath.Join(t.TempDir(), "video.ts.hls")
		owner := workOwner("task")
		state, err := prepareWorkDir(work, "https://media.example/index.m3u8", owner, Options{}, nil)
		if err != nil {
			return err
		}
		segments := make([][]byte, g.IntRange(1, 20))
		for i := range segments {
			segments[i] = g.Bytes(0, 2000)
		}
		for {
			a, pending, have, err := openAssembly(work, state, len(segments))
			if err != nil {
				return err
			}
			var kept int64
			missing := map[int]bool{}
			for _, i := range pending {
				missing[i] = true
			}
			for i, data := range segments {
				if !missing[i] {
					kept += int64(len(data))
				}
			}
			if have != kept {
				return fmt.Errorf("resumed %d bytes, want %d", have, kept)
			}
			if err := a.advance(); err != nil {
				return err
			}
			for n := g.IntRange(1, len(segments)); n > 0 && len(pending) > 0; n-- {
				k := g.IntRange(0, len(pending)-1)
				i := pending[k]
				pending = append(pending[:k], pending[k+1:]...)
				seg := newSegment(work, i)
				if _, err := seg.Write(segments[i]); err != nil {
					return err
				}
				if g.IntRange(0, 3) == 0 {
					if err := seg.flush(); err != nil {
						return err
					}
				}
				if err := a.add(seg); err != nil {
					return err
				}
				if g.IntRange(0, 3) == 0 {
					if err := a.checkpoint(); err != nil {
						return err
					}
				}
			}
			if len(pending) == 0 && a.next == len(segments) {
				dest := filepath.Join(filepath.Dir(work), "video.ts")
				if err := a.commit(dest); err != nil {
					return err
				}
				got, err := os.ReadFile(dest)
				if err != nil {
					return err
				}
				if !bytes.Equal(got, bytes.Join(segments, nil)) {
					return errors.New("assembled stream differs")
				}
				return nil
			}
			if g.IntRange(0, 1) == 0 {
				a.park()
			} else { // a crash: nothing is saved, temporary files stay
				_ = a.f.Close()
				for _, seg := range a.ready {
					if seg.file != nil {
						_ = seg.file.Close()
					}
				}
			}
			if state, err = readWorkState(work); err != nil {
				return err
			}
		}
	})
}
