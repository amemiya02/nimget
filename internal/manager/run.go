package manager

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
	"github.com/amemiya02/nimget/internal/settings"
	"golang.org/x/time/rate"
)

const (
	// busyRetryDelay is how long a download whose destination is locked by
	// another process waits before the scheduler tries it again.
	busyRetryDelay = 5 * time.Second
	// A download that loses its connection returns to the queue and is tried
	// again after 10s, 20s, 40s and so on, at most maxRetryDelay apart. After
	// maxRetries attempts that got no further, a little over an hour, it fails.
	firstRetryDelay = 10 * time.Second
	maxRetryDelay   = 10 * time.Minute
	maxRetries      = 12
	// limiterBurst bounds one limiter wait; the engine reads in slices no
	// larger than this while a limit is in force.
	limiterBurst = 256 << 10
)

// job is a started runner. The engine reports progress into the atomics
// without taking the manager lock, so a slow store write never stalls it.
type job struct {
	cancel context.CancelFunc
	// done closes once the runner has stopped and its result is recorded.
	done             chan struct{}
	completed, total atomic.Int64
	// host and conns are this job's share of the per-host connection cap.
	host    string
	conns   int
	limiter *rate.Limiter // nil for magnets
	// local marks work that only moves finished files. It takes no download
	// slot and ignores the schedule and the proxy.
	local bool
	// session is whether the run used a website session.
	session bool
	// url is the source of a web download, and accepted whether the engine has
	// taken it for the file and reported progress.
	url      string
	accepted atomic.Bool
}

func (j *job) progress() (completed, total int64) {
	return j.completed.Load(), j.total.Load()
}

// claim makes j the task's only runner. The caller holds m.mu.
func (m *Manager) claim(t *task, j *job) {
	j.done = make(chan struct{})
	j.completed.Store(t.item.Completed)
	j.total.Store(t.item.Total)
	t.job = j
	m.active[t.item.ID] = t
	if m.maySleep == nil {
		var err error
		if m.maySleep, err = m.opts.KeepAwake("NimGet is downloading"); err != nil {
			m.log.Warn("the computer may go to sleep while downloading", "err", err)
		}
	}
}

// release ends the task's job. The caller holds m.mu.
func (m *Manager) release(t *task) {
	t.job.cancel()
	close(t.job.done)
	t.job = nil
	delete(m.active, t.item.ID)
	if len(m.active) == 0 && m.maySleep != nil {
		m.maySleep()
		m.maySleep = nil
	}
}

// waitStopped returns once every job has recorded its result.
func waitStopped(ctx context.Context, jobs ...*job) error {
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Run schedules downloads until ctx is canceled, then cancels every runner and
// waits for them to record their final state before returning.
func (m *Manager) Run(ctx context.Context) {
	m.requeueOrphans(ctx)
	ticker := time.NewTicker(m.opts.FlushInterval)
	defer ticker.Stop()
	m.signal()
	for {
		select {
		case <-ctx.Done():
			m.stopAll()
			m.wg.Wait()
			return
		case <-ticker.C:
			m.flush(ctx)
			m.requeueOrphans(ctx)
			m.mu.Lock()
			m.applySchedule(m.opts.Now())
			m.mu.Unlock()
			m.schedule(ctx)
		case <-m.progressWake:
			m.publishProgress()
		case <-m.wake:
			m.schedule(ctx)
		}
	}
}

func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) stopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closing = true
	for _, t := range m.active {
		t.job.cancel()
	}
}

// requeueOrphans requeues downloads marked running that have no runner: a
// crashed process left them behind, or storing their result failed.
func (m *Manager) requeueOrphans(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, proxied := m.opts.Now().UTC(), m.proxied()
	for _, t := range m.order {
		if t.job != nil || t.item.Status != download.StatusRunning {
			continue
		}
		item := t.item
		item.Status, item.UpdatedAt = download.StatusQueued, now
		item.Phase = queuedMagnetPhase(item, proxied)
		if err := m.update(ctx, item); err != nil {
			m.log.Error("requeue interrupted download", "id", item.ID, "err", err)
			continue
		}
		m.log.Info("requeued interrupted download", "id", item.ID)
	}
}

// applySchedule sets the global speed limit in force at now and stops running
// downloads that may no longer use the network; they return to the queue. It
// returns the magnets stopped because of the proxy. The caller holds m.mu.
func (m *Manager) applySchedule(now time.Time) []*job {
	s := m.Settings()
	m.global.SetLimit(limitOf(s.SpeedLimitAt(now)))
	open, proxied := s.QueueOpen(now), m.proxied()
	var blocked []*job
	for id, t := range m.active {
		if t.job.local || t.item.Status != download.StatusRunning {
			continue
		}
		if magnetProxyBlocked(t.item, proxied) {
			t.job.cancel()
			blocked = append(blocked, t.job)
		} else if !open {
			m.log.Info("queue window closed; stopping download", "id", id)
			t.job.cancel()
		}
	}
	return blocked
}

// proxied reports whether a proxy is in effect, looking it up at most once.
func (m *Manager) proxied() func() bool {
	return sync.OnceValue(func() bool { return netproxy.Effective(m.Settings().Proxy) })
}

// schedule starts queued downloads, highest priority first and then in the
// order they were added, while the queue window is open, capacity remains,
// and their host has connections to spare.
func (m *Manager) schedule(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, now, proxied := m.Settings(), m.opts.Now(), m.proxied()
	var queued []*task
	for _, t := range m.order {
		// A task resumed while its last run is still stopping waits for it.
		if t.item.Status != download.StatusQueued || t.job != nil {
			continue
		}
		if hasMagnetPublication(t.item) {
			if err := m.startPublication(ctx, t); err != nil {
				m.log.Error("recover magnet publication", "id", t.item.ID, "err", err)
			}
			continue
		}
		if phase := queuedMagnetPhase(t.item, proxied); phase != t.item.Phase {
			item := t.item
			item.Phase, item.UpdatedAt = phase, now.UTC()
			if err := m.update(ctx, item); err != nil {
				m.log.Error("record magnet proxy phase", "id", item.ID, "err", err)
				continue
			}
		}
		if t.item.Phase != download.PhaseProxyBlocked && !now.Before(t.item.RetryAt) {
			queued = append(queued, t)
		}
	}
	if !s.QueueOpen(now) {
		return
	}
	slices.SortStableFunc(queued, func(a, b *task) int { return b.item.Priority - a.item.Priority })
	running := 0
	for _, t := range m.active {
		if !t.job.local {
			running++
		}
	}
	for _, t := range queued {
		if running >= s.MaxConcurrent {
			return
		}
		start := m.start
		if t.item.SourceKind == download.SourceMagnet {
			start = m.startMagnet
		}
		if err := start(ctx, t, s, now); err != nil {
			// Retried on the next tick rather than in a hot loop.
			m.log.Error("start download", "id", t.item.ID, "err", err)
			return
		}
		if t.job != nil {
			running++
		}
	}
}

// start launches a queued web download if its host has connections to spare.
// The caller holds m.mu.
func (m *Manager) start(ctx context.Context, t *task, s settings.Settings, now time.Time) error {
	// Four downloads at eight connections each must not become 32 sockets
	// against one server: each takes what is left of its host's cap.
	host := hostOf(t.item.URL)
	free := s.HostConnectionsFor(host)
	for _, other := range m.active {
		if other.job.host == host {
			free -= other.job.conns
		}
	}
	conns := min(s.ConnectionsFor(host, t.item.Connections), free)
	if conns < 1 {
		return nil
	}
	item := t.item
	item.UpdatedAt = now.UTC()
	clearFailure(&item)
	sealed, err := m.repo.Get(ctx, t.item.ID)
	if err != nil {
		// Its headers cannot be read now. It must not hold up the downloads behind it.
		m.log.Error("read queued download", "id", item.ID, "err", err)
		item.Status, item.Error = download.StatusFailed, "read the stored request: "+err.Error()
		failures := t.failures
		t.retryLater(&item, now)
		err := m.update(ctx, item)
		if err != nil {
			t.failures = failures // nothing was stored, so the next tick tries again
		}
		return err
	}
	session := sealed.WebsiteSession
	if sealed.WebsiteSessionUnavailable || (session != nil && !session.Usable(now)) {
		item.Status = download.StatusFailed
		item.Failure = download.FailureAuthorization
		item.Error = "The website session is no longer available. " + websiteSessionRecovery
		return m.update(ctx, item)
	}
	// Re-check confinement: a symlinked ancestor may have changed since Add.
	if _, err := m.confine(new(folders), item.Destination); err != nil {
		item.Status, item.Error, item.Failure = download.StatusFailed, err.Error(), classifyFailure(err)
		return m.update(ctx, item)
	}
	item.Status = download.StatusRunning
	if err := m.update(ctx, item); err != nil {
		return err
	}
	headers := m.headers(host, sealed.Headers)
	if session != nil {
		session.Apply(headers)
	}
	ctx, cancel := context.WithCancel(ctx)
	j := &job{
		cancel: cancel, host: host, conns: conns, session: session != nil, url: item.URL,
		limiter: rate.NewLimiter(limitOf(item.SpeedLimit), limiterBurst),
	}
	m.claim(t, j)
	m.log.Info("download started", "id", item.ID, "connections", conns)
	spec := download.Spec{
		URL: item.URL, Destination: item.Destination, Connections: conns,
		Headers: headers, Checksum: item.Checksum,
		ResumeKey: item.ID, ValidateSource: item.Recovery == download.RecoveryValidateSource,
		Limiters: []*rate.Limiter{m.global, j.limiter}, KnownSize: item.Total,
	}
	m.wg.Go(func() {
		err := m.runner.Download(ctx, spec, func(p download.Progress) { m.report(j, p) })
		m.finish(t, err, ctx.Err() != nil)
	})
	return nil
}

func (m *Manager) report(j *job, p download.Progress) {
	j.completed.Store(p.Completed)
	j.total.Store(p.Total)
	j.accepted.Store(true)
	select {
	case m.progressWake <- struct{}{}:
	default:
	}
}

// finish records how a run ended and frees its slot.
func (m *Manager) finish(t *task, runErr error, canceled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.signal()
	j, item := t.job, t.view()
	m.release(t)
	if item.DuplicateOf != "" || (item.SourceKind == download.SourceMagnet && item.Status == download.StatusCompleted) {
		return // Alias reconciliation or publication already recorded the result.
	}
	now := m.opts.Now().UTC()
	item.UpdatedAt, item.Phase = now, ""
	if j.accepted.Load() && item.URL == j.url && item.Recovery == download.RecoveryValidateSource {
		item.Recovery = "" // the saved bytes are proven, or came from this source
	}
	switch {
	case runErr == nil:
		// Checked first: a Pause that raced the final rename must not hide a
		// finished file, which a later Resume would reject as already existing.
		item.Status, item.Recovery = download.StatusCompleted, ""
		clearFailure(&item)
		if item.Total > 0 {
			item.Completed = item.Total
		} else {
			item.Total = item.Completed
		}
	case item.Status != download.StatusRunning:
		// Paused or resumed while stopping: keep that, record the final bytes.
	case errors.Is(runErr, download.ErrDestinationBusy):
		item.Status, item.RetryAt = download.StatusQueued, now.Add(busyRetryDelay)
	case canceled:
		// Service shutdown or a closing queue window: resume later.
		item.Status = download.StatusQueued
	default:
		item.Status = download.StatusFailed
		item.Error, item.Failure = taskDiagnostic(runErr), classifyFailure(runErr)
		if j.session && item.Failure == download.FailureAuthorization {
			item.Error += ". The website session may have expired. " + websiteSessionRecovery
		}
		if errors.Is(runErr, download.ErrRestartRequired) {
			item.Recovery = download.RecoveryRestartRequired
		}
		if item.Completed > t.best {
			t.failures, t.best = 0, item.Completed
		}
		if item.SourceKind != download.SourceMagnet && transient(runErr) {
			t.retryLater(&item, now)
		}
	}
	item.Phase = queuedMagnetPhase(item, m.proxied())
	// A result belongs to the run, so it is stored even during shutdown.
	if err := m.repo.Update(context.Background(), item); err != nil {
		// The task stays "running"; requeueOrphans recovers it on the next tick.
		m.log.Error("record finished download", "id", item.ID, "status", item.Status, "err", err)
		return
	}
	m.commit(item, item.Status == download.StatusCompleted)
	m.log.Info("download stopped", "id", item.ID, "status", item.Status, "completed", item.Completed, "total", item.Total, "failure", item.Failure)
}

func clearFailure(item *download.Item) {
	item.Error, item.Failure, item.RetryAt = "", "", time.Time{}
}

// publishProgress coalesces engine progress reports into one event per
// running download whose byte counts changed.
func (m *Manager) publishProgress() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.active {
		item := t.view()
		if item.Status != download.StatusRunning || (item.Completed == t.item.Completed && item.Total == t.item.Total) {
			continue
		}
		t.item = item
		m.publish(download.Event{Type: download.EventProgress, Item: item})
	}
}

// flush stores the live progress of running downloads.
func (m *Manager) flush(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, t := range m.active {
		if t.item.Status != download.StatusRunning {
			continue
		}
		completed, total := t.job.progress()
		if err := m.repo.UpdateProgress(ctx, id, completed, total); err != nil {
			m.log.Error("flush download progress", "id", id, "err", err)
		}
	}
}
