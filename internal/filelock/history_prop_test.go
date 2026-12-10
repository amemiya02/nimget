package filelock

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting Assumption 2.5 (symlink rejection via O_NOFOLLOW and
// bounded retry termination instead of infinite busy-spin).

func TestPropFilelock_RejectsSymlinksAndTerminatesPromptly(t *testing.T) {
	// Guards Assumption 2.5.
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	root := t.TempDir()
	proptest.Check(t, "filelock.rejects_symlinks", 40, func(g *proptest.Gen) error {
		sub := filepath.Join(root, "fl-"+g.AlphaNum(6, 12))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return err
		}
		target := filepath.Join(sub, "victim.txt")
		dangling := g.Bool()
		if !dangling {
			if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
				return err
			}
		}
		link := filepath.Join(sub, "dest.lock")
		if err := os.Symlink(target, link); err != nil {
			return err
		}
		start := time.Now()
		release, err := Acquire(link)
		if err == nil {
			_ = release()
			return fmt.Errorf("Acquire succeeded on symlink (dangling=%v)", dangling)
		}
		if time.Since(start) > 2*time.Second {
			return fmt.Errorf("Acquire took too long on symlink: %v", time.Since(start))
		}
		// Victim file must not have been created (when dangling) or modified (when existing).
		if dangling {
			if _, statErr := os.Lstat(target); !os.IsNotExist(statErr) {
				return fmt.Errorf("dangling symlink target was created!")
			}
		} else {
			got, _ := os.ReadFile(target)
			if string(got) != "precious" {
				return fmt.Errorf("symlink target content altered: %q", string(got))
			}
		}
		return nil
	})
}
