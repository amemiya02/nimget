//go:build unix

package main

import (
	"os/exec"
	"runtime"
	"syscall"
)

// watchRSS returns a function that reports the peak memory of cmd once it has
// exited.
func watchRSS(cmd *exec.Cmd) (func() (int64, error), error) {
	return func() (int64, error) {
		rss := int64(cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss)
		if runtime.GOOS == "linux" {
			rss *= 1024 // kilobytes on Linux, bytes on macOS
		}
		return rss, nil
	}, nil
}
