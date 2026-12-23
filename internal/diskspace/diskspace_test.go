package diskspace

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/proptest"
)

func fakeFree(t *testing.T, bytes int64) {
	t.Helper()
	real := free
	free = func(string) (int64, error) { return bytes, nil }
	t.Cleanup(func() { free = real })
}

func fixed(n int64) func() int64 { return func() int64 { return n } }

func TestClaimLeavesRoomForOtherDownloads(t *testing.T) {
	fakeFree(t, 10<<30)
	dir := t.TempDir()
	left := int64(6 << 30)
	releaseFirst, err := Claim(dir, func() int64 { return left })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(dir, fixed(6<<30)); !errors.Is(err, download.ErrDiskSpace) {
		t.Fatalf("second claim = %v; both files cannot fit", err)
	}
	// The first download has written most of its bytes; they are no longer free space either way.
	left = 1 << 30
	releaseSecond, err := Claim(dir, fixed(6<<30))
	if err != nil {
		t.Fatalf("claim after progress: %v", err)
	}
	releaseSecond()
	left = 9 << 30
	releaseFirst()
	releaseFirst() // releasing twice is harmless
	releaseThird, err := Claim(dir, fixed(9<<30))
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	releaseThird()
}

func TestClaimAllowsUnknownFreeSpace(t *testing.T) {
	real := free
	free = func(string) (int64, error) { return 0, errors.New("unknown") }
	t.Cleanup(func() { free = real })
	release, err := Claim(t.TempDir(), fixed(1<<40))
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestPropClaimNeverPromisesMoreThanIsFree(t *testing.T) {
	proptest.Check(t, "diskspace.claims", 200, func(g *proptest.Gen) error {
		space := g.Int64Range(0, 1<<40)
		real := free
		free = func(string) (int64, error) { return space, nil }
		defer func() { free = real }()
		dir := os.TempDir()
		var promised int64
		for range g.IntRange(1, 12) {
			need := g.Int64Range(0, 1<<38)
			release, err := Claim(dir, fixed(need))
			fits := need == 0 || promised+need+margin <= space
			if (err == nil) != fits {
				return fmt.Errorf("need %d with %d promised of %d: err=%v", need, promised, space, err)
			}
			if err != nil {
				continue
			}
			defer release()
			promised += need
		}
		return nil
	})
}

func TestPropClaimRejectsSizesThatOverflow(t *testing.T) {
	proptest.Check(t, "diskspace.overflow", 100, func(g *proptest.Gen) error {
		size := math.MaxInt64 - g.Int64Range(0, margin-1)
		if _, err := Claim(os.TempDir(), fixed(size)); !errors.Is(err, download.ErrDiskSpace) {
			return fmt.Errorf("size %d passed: %v", size, err)
		}
		return nil
	})
}

func TestAllocateSizesTheFile(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "file.part"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 8 << 20
	if err := Allocate(f, size); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat(); err != nil || info.Size() != size {
		t.Fatalf("size = %v, %v; want %d", info.Size(), err, size)
	}
}

func TestMissingShrinksAsAFileIsWritten(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "file.part"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 8 << 20
	if got := Missing(f, size); got != size {
		t.Fatalf("missing in an empty file = %d; want %d", got, size)
	}
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i%251 + 1)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := Missing(f, size); got > size/16 {
		t.Fatalf("missing in a full file = %d", got)
	}
}

func TestDownloadThatNeedsNoMoreSpaceRunsOnAFullDisk(t *testing.T) {
	fakeFree(t, 0)
	release, err := Claim(t.TempDir(), fixed(0))
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// A file that gets its space while another download looks is neither free space
// nor still to come. Counting it as both refuses a download that fits.
func TestClaimLooksTwiceBeforeItRefuses(t *testing.T) {
	real := free
	t.Cleanup(func() { free = real })
	dir := t.TempDir()
	space, left := int64(15<<30), int64(10<<30)
	free = func(string) (int64, error) { return space, nil }
	release, err := Claim(dir, func() int64 { return left })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	free = func(string) (int64, error) {
		space, left = space-left, 0 // the first download allocates its file just now
		return space, nil
	}
	second, err := Claim(dir, fixed(4<<30))
	if err != nil {
		t.Fatal(err)
	}
	second()
}

// A network share that stops answering must not hold up downloads elsewhere.
func TestSilentVolumeHoldsUpNoOther(t *testing.T) {
	fakeFree(t, 1<<40)
	asked, answer := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		if release, err := Claim(`Q:\nowhere\share`, func() int64 { close(asked); <-answer; return 1 }); err == nil {
			release()
		}
	}()
	<-asked
	other := make(chan error)
	go func() {
		release, err := Claim(os.TempDir(), fixed(1))
		if err == nil {
			release()
		}
		other <- err
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a claim waits for another volume")
	}
	close(answer)
	<-done
}
