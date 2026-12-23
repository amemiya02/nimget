package diskspace

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// needSparseFiles skips a test on a volume, such as exFAT, that has none.
func needSparseFiles(t *testing.T, dir string) {
	t.Helper()
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	if err != nil {
		t.Fatal(err)
	}
	const supportsSparseFiles = 0x40
	var flags uint32
	if err := windows.GetVolumeInformation(root, nil, 0, nil, nil, &flags, nil, 0); err != nil || flags&supportsSparseFiles == 0 {
		t.Skipf("no sparse files here: %v", err)
	}
}

func sparse(t *testing.T, f *os.File) bool {
	t.Helper()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	return info.FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE != 0
}

// The first write near the end of a plain file makes NTFS write zeros up to
// it, about 1.5 s for 4 GiB on an SSD, while every other connection waits.
func TestWriteNearTheEndFillsNothing(t *testing.T) {
	dir := t.TempDir()
	needSparseFiles(t, dir)
	f, err := os.Create(filepath.Join(dir, "file.part"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 64 << 20
	if err := Allocate(f, size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{1}, size-1); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if got := Missing(f, size); got < size-1<<20 {
		t.Fatalf("one byte at the end took %d bytes of disk", size-got)
	}
}

// Downloads that reach one volume by different names must share its claims.
func TestVolumeIsKnownByEveryName(t *testing.T) {
	dir := t.TempDir()
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	if err != nil {
		t.Fatal(err)
	}
	var serial uint32
	if err := windows.GetVolumeInformation(root, nil, 0, &serial, nil, nil, nil, 0); err != nil || serial == 0 {
		t.Skipf("no serial number here: %v", err)
	}
	want := strconv.FormatUint(uint64(serial), 16)
	for _, name := range []string{dir, `\\?\` + dir, strings.ToUpper(dir)} {
		if got := volumeOf(name); got != want {
			t.Errorf("volumeOf(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestSealMakesAFullFileOrdinary(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "image.iso"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 1 << 20
	if err := Allocate(f, size); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, size), 0); err != nil { // zeros take space too
		t.Fatal(err)
	}
	Seal(f)
	if sparse(t, f) {
		t.Fatal("a finished file is still sparse; Windows refuses to mount such a disk image")
	}
	if got := Missing(f, size); got != 0 {
		t.Fatalf("missing = %d", got)
	}
}
