package power

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestKeepAwakeReachesWindows(t *testing.T) {
	const systemExecutionState, systemRequired, displayRequired = 16, 1, 2
	read := func() (state uint32) {
		t.Helper()
		if status, _, _ := windows.NewLazySystemDLL("powrprof.dll").NewProc("CallNtPowerInformation").Call(
			systemExecutionState, 0, 0, uintptr(unsafe.Pointer(&state)), unsafe.Sizeof(state)); status != 0 {
			t.Fatalf("read the execution state: %#x", status)
		}
		return state
	}
	before := read() // other programs may hold requests of their own
	release, err := KeepAwake("NimGet test")
	if err != nil {
		t.Fatal(err)
	}
	during := read()
	release()
	after := read()
	if during&systemRequired == 0 {
		t.Errorf("Windows may still go to sleep: state %#x", during)
	}
	if before&systemRequired != 0 {
		t.Log("another program keeps this computer awake, so the release cannot be seen")
	} else if after&systemRequired != 0 {
		t.Error("the computer is kept awake after the release")
	}
	if during&displayRequired > before&displayRequired {
		t.Error("the display is kept on as well")
	}
}
