package power

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	powerCreateRequest = kernel32.NewProc("PowerCreateRequest")
	powerSetRequest    = kernel32.NewProc("PowerSetRequest")
)

// KeepAwake holds off idle sleep, but not the display's, until release is
// called. "powercfg /requests" shows reason to the user.
func KeepAwake(reason string) (release func(), err error) {
	text, err := windows.UTF16PtrFromString(reason)
	if err != nil {
		return nil, err
	}
	const simpleString, systemRequired = 1, 1 // type 0 is the display
	context := struct {
		Version, Flags uint32
		Reason         *uint16
		_              [2]uintptr // the union's larger member
	}{Flags: simpleString, Reason: text}
	request, _, err := powerCreateRequest.Call(uintptr(unsafe.Pointer(&context)))
	if windows.Handle(request) == windows.InvalidHandle {
		return nil, fmt.Errorf("create power request: %w", err)
	}
	// Closing the request also clears it.
	release = func() { _ = windows.CloseHandle(windows.Handle(request)) }
	if ok, _, err := powerSetRequest.Call(request, systemRequired); ok == 0 {
		release()
		return nil, fmt.Errorf("set power request: %w", err)
	}
	return release, nil
}
