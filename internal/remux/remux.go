// Package remux converts a finished MPEG-TS download to MP4 with the user's
// own ffmpeg (DESIGN.md 3.10). ffmpeg is never bundled; it runs as a child
// process so its failures stay isolated.
package remux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/amemiya02/nimget/internal/transfer"
)

// ErrNoFFmpeg reports that no ffmpeg executable was found.
var ErrNoFFmpeg = errors.New("ffmpeg was not found; install it or set its path in Settings")

// Find returns the ffmpeg to use: the configured path, else ffmpeg on PATH.
func Find(configured string) (string, error) {
	if configured != "" {
		if fi, err := os.Stat(configured); err != nil || fi.IsDir() {
			return "", fmt.Errorf("%w (%s)", ErrNoFFmpeg, configured)
		}
		return configured, nil
	}
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ErrNoFFmpeg
	}
	return path, nil
}

// Output is the MP4 path for a .ts input.
func Output(input string) string {
	return strings.TrimSuffix(input, filepath.Ext(input)) + ".mp4"
}

// ToMP4 copies the streams of input into a new MP4 without re-encoding. It
// never overwrites an existing file.
func ToMP4(ctx context.Context, ffmpeg, input string) (string, error) {
	source, err := os.Stat(input)
	if err != nil {
		return "", err
	}
	out := Output(input)
	if _, err := os.Lstat(out); err == nil {
		return "", fmt.Errorf("%s already exists", out)
	}
	// Written under a unique sibling temp file so concurrent runs and
	// pre-existing symlinks or files cannot be overwritten.
	tmpFile, err := os.CreateTemp(filepath.Dir(out), ".nimget-remux-*.mp4")
	if err != nil {
		return "", fmt.Errorf("create remux temp file: %w", err)
	}
	tmp := tmpFile.Name()
	_ = tmpFile.Close()
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-i", input, "-c", "copy", "-movflags", "+faststart", tmp)
	if msg, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(msg)))
	}
	// CreateTemp made the file private to this user.
	if err := os.Chmod(tmp, source.Mode().Perm()); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("set permissions of %s: %w", out, err)
	}
	errExists := fmt.Errorf("%s already exists", out)
	if err := transfer.Place(tmp, out, false, errExists); err != nil {
		_ = os.Remove(tmp)
		if errors.Is(err, errExists) {
			return "", err
		}
		return "", fmt.Errorf("place %s: %w", out, err)
	}
	return out, nil
}
