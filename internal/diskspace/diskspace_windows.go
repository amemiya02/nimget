package diskspace

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// In a plain file NTFS first writes zeros up to the offset of a write past the
// last valid byte, and every other write waits for that. A sparse file needs
// none, but takes its space in steps of 64 KiB, which is a waste for small
// files. A file system without sparse files, such as exFAT, gives a plain file
// its space at once.
func allocate(f *os.File, size int64) error {
	if size >= 1<<20 {
		setSparse(f, 1)
	}
	return f.Truncate(size)
}

// Seal makes a complete file an ordinary one again, because Windows does not
// mount a sparse disk image. Nothing else needs it, so a failure is no error.
func Seal(f *os.File) { setSparse(f, 0) }

func setSparse(f *os.File, on byte) {
	var n uint32
	_ = windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, &on, 1, nil, 0, &n, nil)
}

// Missing returns how many of the size bytes of f have no space on the disk yet.
func Missing(f *os.File, size int64) int64 {
	var info struct {
		Allocated, End    int64
		Links             uint32
		Deleted, IsFolder bool
	}
	if err := windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return size
	}
	return max(0, size-info.Allocated)
}

func freeSpace(dir string) (int64, error) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(path, &available, &total, &free); err != nil {
		return 0, err
	}
	return int64(available), nil
}

// volumeOf names the volume that holds dir by its serial number, because one
// volume can have several letters, shares and folders. GetVolumePathName tells
// only the path, and takes milliseconds in a deep folder. A cloned disk has the
// serial number of its original, so the two share their claims.
func volumeOf(dir string) string {
	if serial := volumeSerial(dir); serial != 0 {
		return strconv.FormatUint(uint64(serial), 16)
	}
	return strings.ToLower(filepath.VolumeName(dir))
}

func volumeSerial(dir string) uint32 {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	// Asking for no access also opens a folder that the user may not list.
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(path, 0, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return 0
	}
	return info.VolumeSerialNumber
}
