package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/amemiya02/nimget/internal/proptest"
)

// Property tests converting Assumption 1.10 (RotatingFile nil-file safety and
// recovery after transient rotation errors).

func TestPropLogging_RotatingFileRecoversAfterFailedRotate(t *testing.T) {
	// Guards Assumption 1.10.
	root := t.TempDir()
	proptest.Check(t, "logging.rotating_file_recovers", 30, func(g *proptest.Gen) error {
		dir := filepath.Join(root, "r-"+g.AlphaNum(6, 12))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		logPath := filepath.Join(dir, "nimget.log")
		rf, err := OpenRotating(logPath, int64(g.IntRange(32, 128)), 1)
		if err != nil {
			return err
		}
		defer rf.Close()

		// Write an initial record smaller than maxBytes.
		if _, err := rf.Write([]byte("boot\n")); err != nil {
			return err
		}

		// Force os.Rename(logPath, logPath+".1") to fail by placing a non-empty directory at logPath+".1".
		// With keep == 1, rotate() skips shifting .1 -> .2 and renames logPath -> .1 directly.
		blocker := logPath + ".1"
		if err := os.MkdirAll(filepath.Join(blocker, "nested"), 0o755); err != nil {
			return err
		}
		big := make([]byte, 200)
		for i := range big {
			big[i] = 'x'
		}
		// This write triggers rotate() which fails, and MUST NOT leave rf in a panicking nil-file state.
		_, rotateErr := rf.Write(big)
		if rotateErr == nil {
			return fmt.Errorf("expected rotation error when .1 is a non-empty directory")
		}

		// Subsequent writes must never panic (even while blocker still exists or once cleared).
		_, _ = rf.Write([]byte("still-alive\n"))
		if err := os.RemoveAll(blocker); err != nil {
			return err
		}
		// Once blocker is gone, rotation and writes succeed cleanly.
		if _, err := rf.Write(big); err != nil {
			return fmt.Errorf("write after clearing blocker failed: %w", err)
		}
		if _, err := rf.Write([]byte("recovered\n")); err != nil {
			return fmt.Errorf("post-recovery write failed: %w", err)
		}
		return nil
	})
}
