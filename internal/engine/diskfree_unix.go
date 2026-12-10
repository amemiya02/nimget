//go:build unix

package engine

import (
	"math"

	"golang.org/x/sys/unix"
)

// freeSpace returns the bytes available to this user on dir's file system.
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
