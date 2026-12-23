package diskspace

import (
	"os"

	"golang.org/x/sys/unix"
)

func allocate(f *os.File, size int64) error {
	_ = unix.Fallocate(int(f.Fd()), 0, 0, size)
	return f.Truncate(size)
}
