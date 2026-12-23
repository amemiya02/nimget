package testfixture

import (
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// RequireOrdinaryFile fails if the finished file at path is still sparse.
func RequireOrdinaryFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE != 0 {
		t.Errorf("finished file %s is still sparse", path)
	}
}
