// Package diskspace gives downloads their room on the disk. Partial files are
// written out of order, and most file systems hand out their space only as it
// is written, so the running downloads keep account of what they still need.
package diskspace

import (
	"fmt"
	"math"
	"os"
	"sync"

	"github.com/amemiya02/nimget/internal/download"
)

// margin stays free for the rest of the system.
const margin = 64 << 20

// volume keeps the claims on one file system. Each has its own lock, because a
// network share may not answer, and that must not hold up the others.
type volume struct {
	mu     sync.Mutex
	claims map[*func() int64]struct{}
}

var (
	volumes sync.Map    // name -> *volume
	free    = freeSpace // tests replace it
)

// Claim reports download.ErrDiskSpace unless dir's volume has room for the
// bytes that left says a download still adds to it, beside those of the other
// claims. The claim counts against later ones until it is released.
func Claim(dir string, left func() int64) (release func(), err error) {
	stored, _ := volumes.LoadOrStore(volumeOf(dir), &volume{claims: make(map[*func() int64]struct{})})
	v := stored.(*volume)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.check(dir, left()); err != nil {
		return nil, err
	}
	v.claims[&left] = struct{}{}
	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		delete(v.claims, &left)
	}, nil
}

func (v *volume) check(dir string, need int64) error {
	if need <= 0 {
		return nil
	}
	if need > math.MaxInt64-margin {
		return fmt.Errorf("%w: size %d exceeds addressable free space", download.ErrDiskSpace, need)
	}
	var available int64
	// A file that gets its space between the two readings counts twice, so a
	// refusal needs a second look.
	for range 2 {
		var claimed int64
		for left := range v.claims {
			claimed += min(math.MaxInt64-claimed, max(0, (*left)()))
		}
		space, err := free(dir)
		if err != nil {
			return nil
		}
		if available = max(0, space-claimed); available >= need+margin {
			return nil
		}
	}
	return fmt.Errorf("%w: need %d bytes plus margin, %d available", download.ErrDiskSpace, need, available)
}

// Allocate gives a file that is still empty its size, and its space where the
// file system can.
func Allocate(f *os.File, size int64) error {
	if info, err := f.Stat(); err != nil || info.Size() != 0 {
		return err
	}
	return allocate(f, size)
}
