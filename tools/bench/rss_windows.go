package main

import (
	"fmt"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// watchRSS returns a function that reports the peak memory of cmd once it has
// exited. Windows keeps the counters for as long as a handle is open.
func watchRSS(cmd *exec.Cmd) (func() (int64, error), error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		return nil, fmt.Errorf("open the process to measure its memory: %w", err)
	}
	return func() (int64, error) {
		defer windows.CloseHandle(process)
		var counters struct { // PROCESS_MEMORY_COUNTERS
			size, pageFaults    uint32
			peakRSS, rss        uintptr
			quotas              [4]uintptr
			pagefile, peakUsage uintptr
		}
		counters.size = uint32(unsafe.Sizeof(counters))
		if ok, _, err := getProcessMemoryInfo.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size)); ok == 0 {
			return 0, fmt.Errorf("read the peak memory: %w", err)
		}
		return int64(counters.peakRSS), nil
	}, nil
}
