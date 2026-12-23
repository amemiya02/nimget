//go:build unix

package diskspace

import (
	"math"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// Seal finishes a complete file.
func Seal(*os.File) {}

// Missing returns how many of the size bytes of f have no space on the disk yet.
func Missing(f *os.File, size int64) int64 {
	info, err := f.Stat()
	if err != nil {
		return size
	}
	return max(0, size-info.Sys().(*syscall.Stat_t).Blocks*512)
}

func freeSpace(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	bavail := uint64(st.Bavail) //nolint:unconvert // field types vary by platform
	bsize := uint64(st.Bsize)   //nolint:unconvert // field types vary by platform
	if bsize == 0 || bavail == 0 {
		return 0, nil
	}
	if bavail > uint64(math.MaxInt64)/bsize {
		return math.MaxInt64, nil
	}
	return int64(bavail * bsize), nil
}

// volumeOf names the file system that holds dir.
func volumeOf(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	return strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Dev), 16) //nolint:unconvert // field type varies by platform
}
