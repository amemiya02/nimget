// Package transfer provides shared HTTP retry, stall-timeout, buffer pooling,
// and atomic file-placement primitives used across download engines.
package transfer

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/httporigin"
)

// MaxRetryAfter bounds how long a server's Retry-After can park a request.
const MaxRetryAfter = 5 * time.Minute

// AttemptError classifies one failed HTTP attempt.
type AttemptError struct {
	Err        error
	Retryable  bool
	RetryAfter string
}

func (e *AttemptError) Error() string { return e.Err.Error() }
func (e *AttemptError) Unwrap() error { return e.Err }

func Fatal(err error) *AttemptError     { return &AttemptError{Err: err} }
func Retryable(err error) *AttemptError { return &AttemptError{Err: err, Retryable: true} }

// RetryableStatus reports whether an HTTP status code warrants a retry.
func RetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// StatusError turns an unexpected HTTP response into a classified AttemptError.
func StatusError(what string, resp *http.Response) *AttemptError {
	msg := fmt.Sprintf("%s: HTTP %d", what, resp.StatusCode)
	if reason := http.StatusText(resp.StatusCode); reason != "" {
		msg += " " + reason
	}
	return &AttemptError{
		Err:        &httporigin.StatusError{Code: resp.StatusCode, Diagnostic: msg},
		Retryable:  RetryableStatus(resp.StatusCode),
		RetryAfter: resp.Header.Get("Retry-After"),
	}
}

// SleepBeforeRetry honours Retry-After up to MaxRetryAfter, otherwise waits an
// exponential backoff with full jitter, capped at maxBackoff.
func SleepBeforeRetry(ctx context.Context, attempt int, retryAfter string, base, maxBackoff time.Duration) error {
	delay := ParseRetryAfter(retryAfter, time.Now())
	if delay >= 0 {
		delay = min(delay, MaxRetryAfter)
	} else {
		ceiling := base
		for i := 0; i < attempt && ceiling < maxBackoff; i++ {
			ceiling *= 2
		}
		delay = FullJitter(min(ceiling, maxBackoff))
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ParseRetryAfter parses an HTTP Retry-After delta-seconds or HTTP-date value,
// returning -1 when absent or invalid.
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return -1
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		const maxSeconds = int64((1<<63 - 1) / int64(time.Second))
		if seconds > maxSeconds {
			return time.Duration(1<<63 - 1)
		}
		return time.Duration(seconds) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		if t.Before(now) {
			return 0
		}
		return t.Sub(now)
	}
	return -1
}

// FullJitter returns a cryptographically uniform duration in [0, ceiling].
func FullJitter(ceiling time.Duration) time.Duration {
	if ceiling <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return ceiling / 2
	}
	return time.Duration(binary.LittleEndian.Uint64(b[:]) % uint64(ceiling+1))
}

// StallTimer fires when a request receives nothing for its timeout. It starts
// only once the transport hands over a connection, so waiting for a pooled
// connection slot never counts, and callers pause it around disk writes and
// rate-limiter waits using lock-free atomics instead of resetting runtime
// timers on every read.
type StallTimer struct {
	timeout time.Duration
	epoch   time.Time
	fire    func()

	// since holds monotonic nanoseconds since epoch when waiting on the network,
	// or -1 when paused/unarmed.
	since atomic.Int64

	mu     sync.Mutex
	timer  *time.Timer
	closed bool
}

func NewStallTimer(timeout time.Duration, fire func()) *StallTimer {
	s := &StallTimer{
		timeout: timeout,
		epoch:   time.Now(),
		fire:    fire,
	}
	s.since.Store(-1)
	return s
}

func (s *StallTimer) Arm() {
	s.since.Store(int64(time.Since(s.epoch)))
	s.mu.Lock()
	if !s.closed {
		if s.timer == nil {
			s.timer = time.AfterFunc(s.timeout, s.onTick)
		} else {
			s.timer.Reset(s.timeout)
		}
	}
	s.mu.Unlock()
}

func (s *StallTimer) onTick() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	since := s.since.Load()
	if since < 0 {
		s.timer.Reset(s.timeout)
		s.mu.Unlock()
		return
	}
	elapsed := time.Since(s.epoch) - time.Duration(since)
	if elapsed >= s.timeout {
		s.closed = true
		s.mu.Unlock()
		s.fire()
		return
	}
	s.timer.Reset(s.timeout - elapsed)
	s.mu.Unlock()
}

// Pause suspends stall accounting while blocked on local I/O or rate limits.
func (s *StallTimer) Pause() { s.since.Store(-1) }

// Resume restarts stall accounting from now without touching the timer heap.
func (s *StallTimer) Resume() { s.since.Store(int64(time.Since(s.epoch))) }

// Stop permanently cancels the stall timer.
func (s *StallTimer) Stop() {
	s.since.Store(-1)
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
}

// Trace arms the timer when the request gets its connection.
func (s *StallTimer) Trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { s.Arm() },
	})
}
