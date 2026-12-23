package testfixture

import (
	"math"
	"testing"

	"github.com/amemiya02/nimget/internal/diskspace"
)

// FillDisk makes the volume of dir look full to downloads until the returned
// function runs.
func FillDisk(t *testing.T, dir string) (free func()) {
	t.Helper()
	var left int64
	release, err := diskspace.Claim(dir, func() int64 { return left })
	if err != nil {
		t.Fatal(err)
	}
	left = math.MaxInt64 / 2
	t.Cleanup(release)
	return release
}
