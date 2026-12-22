package engine

import (
	"context"
	"io"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/transfer"
	"golang.org/x/time/rate"
)

// grantTime is how much of a limit one grant covers. It bounds how long a new
// limit takes to apply and how far progress jumps at a low one.
const grantTime = 100 * time.Millisecond

// limited reports whether any limiter currently caps the speed.
func (e *Engine) limited() bool {
	for _, l := range e.cfg.Limiters {
		if l.Limit() != rate.Inf {
			return true
		}
	}
	return false
}

// grant shrinks a read of n bytes to what the limiters should admit at once.
// Half a burst leaves the bucket room to fill while a connection oversleeps.
func (e *Engine) grant(n int) int {
	for _, l := range e.cfg.Limiters {
		if r := l.Limit(); r != rate.Inf {
			n = min(n, l.Burst()/2, int(float64(r)*grantTime.Seconds()))
		}
	}
	return max(n, 1)
}

// share divides the first limiter among the downloads of one Runner.
type share struct {
	turn     chan struct{} // held by the download that takes the next grant; a channel serves them in order
	waiting  atomic.Int64  // downloads that want a grant
	reserved atomic.Int64  // bytes for which they are waiting on a reservation
}

// await sleeps until l can afford a grant. The magnet client shares the first
// limiter and always reserves ahead. Then l owes more than the downloads
// reserved, and await returns at once so that they reserve ahead as well, or
// the magnets would get nearly everything.
func (e *Engine) await(ctx context.Context, l *rate.Limiter, grant func() int) error {
	for {
		limit, want, tokens := l.Limit(), float64(grant()), l.Tokens()
		if limit == rate.Inf || tokens >= want || -tokens > float64(e.cfg.share.reserved.Load()) {
			return nil
		}
		wait := time.Duration((want - tokens) / float64(limit) * float64(time.Second))
		if err := transfer.Sleep(ctx, min(wait, grantTime)); err != nil {
			return err
		}
	}
}

// reserve takes the next grant for a read of n bytes and returns how long to
// wait for it. Connections take turns to sleep until the limiters can afford
// the read, because SetLimit neither shortens the delay of a reservation
// already made nor forgives the debt it leaves.
func (e *Engine) reserve(ctx context.Context, n int) (int, time.Duration, error) {
	e.turn.Lock()
	defer e.turn.Unlock()
	grant := func() int { return e.grant(n) }
	// The download's own limit comes first, so that it does not hold up others.
	common, share := e.cfg.Limiters[0], e.cfg.share
	for _, l := range e.cfg.Limiters[1:] {
		if err := e.await(ctx, l, grant); err != nil {
			return 0, 0, err
		}
	}
	share.waiting.Add(1)
	defer share.waiting.Add(-1)
	select {
	case share.turn <- struct{}{}:
		defer func() { <-share.turn }()
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	}
	// Equal grants in turn are equal shares.
	grant = func() int {
		n := e.grant(n)
		if limit := common.Limit(); limit != rate.Inf {
			n = min(n, int(float64(limit)*grantTime.Seconds())/int(share.waiting.Load()))
		}
		return max(n, 1)
	}
	if err := e.await(ctx, common, grant); err != nil {
		return 0, 0, err
	}
	granted := grant()
	share.reserved.Add(int64(granted))
	var delay time.Duration
	for _, l := range e.cfg.Limiters {
		delay = max(delay, l.ReserveN(time.Now(), granted).Delay())
	}
	return granted, delay, nil
}

// admit blocks until every limiter allows a read and returns its size, at
// most n.
func (e *Engine) admit(ctx context.Context, n int) (int, error) {
	if !e.limited() {
		return n, nil
	}
	n, delay, err := e.reserve(ctx, n)
	if err != nil {
		return 0, err
	}
	defer e.cfg.share.reserved.Add(-int64(n))
	// ponytail: canceling here does not refund the grant, at most grantTime of
	// the limit per connection; Reservation.Cancel is the upgrade path.
	return n, transfer.Sleep(ctx, delay)
}

// limitedBody reads a response body within the limiters. The stall clock runs
// only during network reads, not while a limiter or the caller's disk is slow.
type limitedBody struct {
	engine  *Engine
	ctx     context.Context
	body    io.Reader
	stall   *transfer.StallTimer
	granted int
}

func (b *limitedBody) Read(p []byte) (n int, err error) {
	if b.granted == 0 || !b.engine.limited() {
		b.stall.Pause()
		if b.granted, err = b.engine.admit(b.ctx, len(p)); err != nil {
			return 0, err
		}
	}
	b.stall.Resume()
	n, err = b.body.Read(p[:min(len(p), b.granted)])
	b.stall.Pause()
	b.granted -= n
	return n, err
}
