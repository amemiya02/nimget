package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/amemiya02/nimget/internal/hls"
)

// errPlaylist reports that the probed resource is an HLS playlist.
var errPlaylist = errors.New("resource is an HLS playlist")

const supportedMediaSource = "Try a direct media file or an on-demand HLS link with the required tracks in one stream."

// hlsLimiter lets the HLS source read within the engine's limiters.
type hlsLimiter struct{ *Engine }

func (l hlsLimiter) Burst() int { return l.grant(bufferSize) }

func (l hlsLimiter) WaitN(ctx context.Context, n int) error {
	for n > 0 {
		granted, err := l.admit(ctx, n)
		if err != nil {
			return err
		}
		n -= granted
	}
	return nil
}

// downloadHLS fetches a playlist's segments into dest with the engine's
// client, headers, retries, and limiters. Resume works per segment.
func (e *Engine) downloadHLS(ctx context.Context, rawURL, dest string, onProgress func(Progress)) error {
	if e.sum != nil {
		return errors.New("checksums are not supported for HLS streams")
	}
	if e.cfg.Overwrite {
		if err := os.Remove(dest); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	opts := hls.Options{
		// The probe client negotiates HTTP/2, which suits many small requests.
		Client: e.cfg.ProbeClient, Headers: e.cfg.Headers, UserAgent: e.cfg.UserAgent,
		Concurrency: min(e.cfg.Connections, 8), MaxAttempts: e.cfg.MaxAttempts,
		BaseBackoff: e.cfg.BaseBackoff, MaxBackoff: e.cfg.MaxBackoff, StallTimeout: e.cfg.StallTimeout,
		Limiters: []hls.Limiter{hlsLimiter{e}}, RequireFresh: e.cfg.ValidateSource, ResumeKey: e.cfg.ResumeKey,
	}
	var progress func(hls.Progress)
	if onProgress != nil {
		progress = func(p hls.Progress) { onProgress(Progress{Completed: p.Completed, Total: p.Total}) }
	}
	err := hls.Download(ctx, rawURL, dest, opts, progress)
	switch {
	case errors.Is(err, hls.ErrLocked):
		return ErrLocked
	case errors.Is(err, hls.ErrDestinationExists):
		return ErrDestinationExists
	case errors.Is(err, hls.ErrLive), errors.Is(err, hls.ErrUnsupported):
		return fmt.Errorf("%w. %s", err, supportedMediaSource)
	}
	return err
}
