package engine

import (
	"cmp"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// interval is a half-open byte range [Start, End).
type interval struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

func (i interval) size() int64 { return i.End - i.Start }

// segment is one connection's claim on [cursor, end). Only the owning worker
// advances cursor, and only after the bytes are written; the scheduler may
// lower end under scheduler.mu to hand the upper half to another connection.
type segment struct {
	cursor atomic.Int64
	end    atomic.Int64

	// Throughput sample for slow-connection replacement, reset per request.
	started atomic.Int64 // unix nanoseconds
	bytes   atomic.Int64
	abort   atomic.Pointer[func()]
}

func newSegment(start, end int64) *segment {
	s := &segment{}
	s.cursor.Store(start)
	s.end.Store(end)
	return s
}

func (s *segment) remaining() int64 {
	return max(0, s.end.Load()-s.cursor.Load())
}

// window returns the cursor and how many bytes, at most limit, the worker may
// write next.
func (s *segment) window(limit int64) (cursor, n int64) {
	c := s.cursor.Load()
	return c, min(limit, s.end.Load()-c)
}

// advance records n written bytes.
func (s *segment) advance(n int64) { s.cursor.Add(n) }

func (s *segment) resetSample(now time.Time) {
	s.started.Store(now.UnixNano())
	s.bytes.Store(0)
}

// scheduler hands out work. A write in flight is at most bufferSize bytes and
// a split always leaves at least minSplit bytes to the victim, so with
// bufferSize <= minSplit a steal can never cut through a write in progress.
type scheduler struct {
	mu       sync.Mutex
	released sync.Cond // signals that a segment left active
	pending  []interval
	active   map[*segment]struct{}
	minSplit int64
}

// newScheduler pre-splits the remaining intervals so that up to connections
// requests can start without stealing from each other.
func newScheduler(remaining []interval, minSplit int64, connections int) *scheduler {
	s := &scheduler{active: make(map[*segment]struct{}), minSplit: minSplit}
	s.released.L = &s.mu
	if len(remaining) == 1 {
		// Recursive halving leaves ranges twice as large as others when the
		// worker count is between powers of two. Start them all with equal
		// work so faster workers do not need to reconnect just to catch up.
		span := remaining[0]
		pieces := min(int64(connections), max(1, span.size()/minSplit))
		size, extra := span.size()/pieces, span.size()%pieces
		start := span.Start
		for i := range pieces {
			end := start + size
			if i < extra {
				end++
			}
			s.pending = append(s.pending, interval{start, end})
			start = end
		}
		return s
	}

	s.pending = slices.Clone(remaining)
	for len(s.pending) < connections {
		i := s.largestPending()
		if i < 0 || s.pending[i].size() < 2*minSplit {
			break
		}
		iv := s.pending[i]
		mid := iv.Start + iv.size()/2
		s.pending[i] = interval{iv.Start, mid}
		s.pending = append(s.pending, interval{mid, iv.End})
	}
	sortIntervals(s.pending)
	return s
}

func sortIntervals(intervals []interval) {
	slices.SortFunc(intervals, func(a, b interval) int { return cmp.Compare(a.Start, b.Start) })
}

func (s *scheduler) largestPending() int {
	best := -1
	for i, iv := range s.pending {
		if best < 0 || iv.size() > s.pending[best].size() {
			best = i
		}
	}
	return best
}

// next returns the next segment to fetch: the lowest pending interval, or else
// the upper half of the active segment with the most bytes left. It returns
// nil when there is nothing to hand out now; wait tells whether there will be.
func (s *scheduler) next() *segment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) > 0 {
		iv := s.pending[0]
		s.pending = s.pending[1:]
		seg := newSegment(iv.Start, iv.End)
		s.active[seg] = struct{}{}
		return seg
	}
	var victim *segment
	var most int64
	for seg := range s.active {
		if r := seg.remaining(); r > most {
			victim, most = seg, r
		}
	}
	if victim == nil {
		return nil
	}
	c, end := victim.cursor.Load(), victim.end.Load()
	if end-c < 2*s.minSplit {
		return nil
	}
	mid := c + (end-c)/2
	stolen := newSegment(mid, end)
	victim.end.Store(mid)
	s.active[stolen] = struct{}{}
	return stolen
}

// release returns a segment's unfinished bytes to the pending list.
func (s *scheduler) release(seg *segment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, seg)
	if c, e := seg.cursor.Load(), seg.end.Load(); c < e {
		s.pending = append(s.pending, interval{c, e})
		sortIntervals(s.pending)
	}
	s.released.Broadcast()
}

// wait blocks while other connections hold all the work, because a failed one
// gives its range back. It reports false once every byte is written.
func (s *scheduler) wait() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.pending) == 0 && len(s.active) > 0 {
		s.released.Wait()
	}
	return len(s.pending) > 0
}

// remaining lists every byte range not yet written, sorted by offset. Bytes a
// segment has written are excluded only after its cursor advanced, which
// happens after WriteAt returned.
func (s *scheduler) remaining() []interval {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.pending)
	for seg := range s.active {
		if c, e := seg.cursor.Load(), seg.end.Load(); c < e {
			out = append(out, interval{c, e})
		}
	}
	sortIntervals(out)
	return out
}

// segments returns the active segments for monitoring.
func (s *scheduler) segments() []*segment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.active))
}

func totalSize(intervals []interval) int64 {
	var n int64
	for _, iv := range intervals {
		n += iv.size()
	}
	return n
}
