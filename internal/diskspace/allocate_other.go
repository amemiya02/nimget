//go:build unix && !darwin && !linux

package diskspace

import "os"

func allocate(f *os.File, size int64) error { return f.Truncate(size) }
