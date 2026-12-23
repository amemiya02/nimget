package power

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
)

// KeepAwake holds off idle sleep, but not the display's, until release is
// called or this process ends.
func KeepAwake(string) (release func(), err error) {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start caffeinate: %w", err)
	}
	return func() {
		_ = cmd.Process.Kill()
		go cmd.Wait() //nolint:errcheck // it was killed
	}, nil
}
