package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/settings"
)

// ApplyTaskAction applies an action once per distinct ID, in input order. A
// download that rejects the action does not hold up the others.
func (m *Manager) ApplyTaskAction(ctx context.Context, action download.TaskAction, ids []string) ([]download.TaskActionResult, error) {
	seen := make(map[string]bool, len(ids))
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		duplicate := seen[id]
		seen[id] = true
		return duplicate
	})
	var errs []error
	switch action {
	case download.TaskActionPause:
		errs = m.pause(ctx, ids)
	case download.TaskActionResume:
		errs = m.requeue(ctx, ids, download.StatusPaused)
	case download.TaskActionRetry:
		errs = m.requeue(ctx, ids, download.StatusFailed)
	case download.TaskActionRemoveRecords, download.TaskActionRemoveFiles:
		errs = m.remove(ctx, ids, action == download.TaskActionRemoveFiles)
	default:
		return nil, fmt.Errorf("unsupported download task action %q", action)
	}
	results := make([]download.TaskActionResult, len(ids))
	for i, id := range ids {
		results[i].ID = id
		if errs[i] == nil {
			continue
		}
		results[i].Error = errs[i].Error()
		var cleanup *fileCleanupError
		if errors.As(errs[i], &cleanup) {
			results[i].FileCleanupError = cleanup.cause.Error()
		}
	}
	return results, nil
}

// PauseAll pauses every queued or running download.
func (m *Manager) PauseAll(ctx context.Context) error {
	return errors.Join(m.pause(ctx, m.withStatus(download.StatusQueued, download.StatusRunning))...)
}

// ResumeAll requeues every paused download.
func (m *Manager) ResumeAll(ctx context.Context) error {
	return errors.Join(m.requeue(ctx, m.withStatus(download.StatusPaused), download.StatusPaused)...)
}

func (m *Manager) Pause(ctx context.Context, id string) error {
	return m.pause(ctx, []string{id})[0]
}

func (m *Manager) Resume(ctx context.Context, id string) error {
	return m.requeue(ctx, []string{id}, download.StatusPaused)[0]
}

// Retry queues a failed download, or skips the wait before an automatic retry.
func (m *Manager) Retry(ctx context.Context, id string) error {
	return m.requeue(ctx, []string{id}, download.StatusFailed)[0]
}

// Delete removes a download, stopping it first if it runs. With removeFiles it
// also discards partial state and, for completed downloads only, the
// destination; a failed download's destination may be a pre-existing user file
// and is never touched.
func (m *Manager) Delete(ctx context.Context, id string, removeFiles bool) error {
	return m.remove(ctx, []string{id}, removeFiles)[0]
}

func pauseItem(item *download.Item) error {
	if item.Status != download.StatusQueued && item.Status != download.StatusRunning {
		return fmt.Errorf("%w: cannot pause a %s download", download.ErrInvalidTransition, item.Status)
	}
	item.Status, item.Phase = download.StatusPaused, ""
	clearFailure(item)
	return nil
}

func (m *Manager) pause(ctx context.Context, ids []string) []error {
	m.mu.Lock()
	errs := m.change(ctx, ids, pauseItem)
	// A paused magnet has left the swarm and saved its pieces when this returns.
	stopping := make(map[int]*job)
	for i, id := range ids {
		if t := m.tasks[id]; errs[i] == nil && t.job != nil && t.item.SourceKind == download.SourceMagnet {
			stopping[i] = t.job
		}
	}
	m.mu.Unlock()
	for i, j := range stopping {
		errs[i] = waitStopped(ctx, j)
	}
	return errs
}

func fillErrors(errs []error, err error) {
	for i := range errs {
		if errs[i] == nil {
			errs[i] = err
		}
	}
}

func (m *Manager) requeue(ctx context.Context, ids []string, from download.Status) []error {
	proxied := m.proxied()
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.signal()
	return m.change(ctx, ids, func(item *download.Item) error {
		if item.DuplicateOf != "" {
			return fmt.Errorf("%w: %s", download.ErrInvalidTransition, item.Error)
		}
		waiting := from == download.StatusFailed && item.Status == download.StatusQueued && !item.RetryAt.IsZero()
		if item.Status != from && !waiting {
			return fmt.Errorf("%w: expected a %s download, got %s", download.ErrInvalidTransition, from, item.Status)
		}
		if item.Recovery == download.RecoveryRestartRequired {
			// The source may be right again. The saved bytes stay if it is not.
			item.Recovery = download.RecoveryValidateSource
		}
		item.Status = download.StatusQueued
		item.Phase = queuedMagnetPhase(*item, proxied)
		clearFailure(item)
		if !waiting {
			m.tasks[item.ID].renewRetries()
		}
		return nil
	})
}

// Restart discards partial data only when the source cannot safely continue it
// or returns a web page, which may be what the user wants. It keeps the task's
// source and destination.
func (m *Manager) Restart(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.signal()
	return m.change(ctx, []string{id}, func(item *download.Item) error {
		// A running download has no failure.
		if item.Failure != download.FailureWebPage && (item.Status != download.StatusFailed || item.Recovery != download.RecoveryRestartRequired) {
			return fmt.Errorf("%w: this download does not require a restart", download.ErrInvalidTransition)
		}
		if _, err := confine(m.allowedRoots(), item.Destination); err != nil {
			return err
		}
		if err := m.discardPartial(*item); err != nil {
			return err
		}
		item.Completed, item.Total = 0, 0
		item.Status, item.Recovery = download.StatusQueued, ""
		clearFailure(item)
		m.tasks[id].renewRetries()
		return nil
	})[0]
}

// Update changes download options or queues a stopped download with a
// refreshed source. A new speed limit applies to active downloads at once.
func (m *Manager) Update(ctx context.Context, id string, p download.Patch) error {
	invalid := func(err error) error { return fmt.Errorf("%w: %w", download.ErrInvalidDownload, err) }
	if err := validateOptions(deref(p.Priority), deref(p.Connections), deref(p.SpeedLimit)); err != nil {
		return invalid(err)
	}
	for name, value := range deref(p.Headers) {
		if err := settings.ValidateHeader(name, value); err != nil {
			return invalid(err)
		}
	}
	rawURL := strings.TrimSpace(deref(p.URL))
	if p.URL != nil {
		if err := validateURL(rawURL); err != nil {
			return invalid(err)
		}
	}
	proxied := m.proxied()
	edit := func(item *download.Item) error {
		if item.SourceKind == download.SourceMagnet {
			if p.URL != nil || p.Headers != nil || p.Connections != nil || p.SpeedLimit != nil {
				return invalid(errors.New("only priority and direct-connection consent can be changed on a magnet download"))
			}
		} else if p.DirectConnectionAllowed != nil {
			return invalid(errors.New("direct-connection consent applies only to magnet downloads"))
		}
		if p.URL != nil {
			if item.Status != download.StatusFailed && item.Status != download.StatusPaused && item.RetryAt.IsZero() {
				return fmt.Errorf("%w: cannot refresh the source of a %s download", download.ErrInvalidTransition, item.Status)
			}
			item.URL, item.Status, item.Recovery = rawURL, download.StatusQueued, download.RecoveryValidateSource
			clearFailure(item)
		}
		set(&item.Priority, p.Priority)
		set(&item.Connections, p.Connections)
		set(&item.SpeedLimit, p.SpeedLimit)
		set(&item.DirectConnectionAllowed, p.DirectConnectionAllowed)
		item.Phase = queuedMagnetPhase(*item, proxied)
		return nil
	}

	m.mu.Lock()
	var err error
	if p.URL != nil || p.Headers != nil {
		err = m.changeSource(ctx, id, deref(p.Headers), edit)
	} else {
		err = m.change(ctx, []string{id}, edit)[0]
	}
	var revoked []*job
	if t := m.tasks[id]; err == nil && t.job != nil && !t.job.local && magnetProxyBlocked(t.item, proxied) {
		t.job.cancel()
		revoked = append(revoked, t.job)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.signal()
	return waitStopped(ctx, revoked...)
}

// changeSource is change for one download whose request headers are replaced;
// a new source without headers clears the old ones. The caller holds m.mu.
func (m *Manager) changeSource(ctx context.Context, id string, headers map[string]string, edit func(*download.Item) error) error {
	t := m.tasks[id]
	if t == nil {
		return notFound(id)
	}
	item := t.view()
	if err := edit(&item); err != nil {
		return err
	}
	item.Headers, item.UpdatedAt = headers, m.opts.Now().UTC()
	if err := m.repo.UpdateWithHeaders(ctx, item); err != nil {
		return err
	}
	m.commit(item, false)
	t.renewRetries()
	return nil
}

func deref[T any](p *T) (v T) {
	set(&v, p)
	return v
}

func set[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

// remove deletes the rows of the named downloads and then, with files, what
// they own on disk. The idle ones go first, in one transaction, so that a
// transfer that is slow to stop does not hold them up.
func (m *Manager) remove(ctx context.Context, ids []string, files bool) []error {
	errs := make([]error, len(ids))
	items := make([]download.Item, len(ids))
	var gone []int
	drop := func(at ...int) {
		doomed := make([]string, len(at))
		for k, i := range at {
			doomed[k] = ids[i]
		}
		err := m.repo.Delete(ctx, doomed...)
		for _, i := range at {
			if errs[i] = err; err != nil {
				continue
			}
			gone, items[i] = append(gone, i), m.tasks[ids[i]].item
			delete(m.tasks, ids[i])
			// With files, the destination stays reserved until they are gone.
			if !files {
				m.reserved.remove(ids[i])
			}
			m.publish(download.Event{Type: download.EventDeleted, Item: items[i]})
			m.log.Info("download deleted", "id", ids[i], "removeFiles", files)
		}
		m.order = slices.DeleteFunc(m.order, func(t *task) bool { return m.tasks[t.item.ID] != t })
	}

	m.mu.Lock()
	if files {
		if m.closing {
			m.mu.Unlock()
			fillErrors(errs, errors.New("NimGet is shutting down"))
			return errs
		}
		m.wg.Add(1) // Run waits for the files as well.
		defer m.wg.Done()
	}
	var idle, busy []int
	var running []string
	for i, id := range ids {
		switch t := m.tasks[id]; {
		case t == nil:
			errs[i] = notFound(id)
		case t.job != nil:
			busy, running = append(busy, i), append(running, id)
		case files && hasMagnetPublication(t.item):
			busy = append(busy, i)
		default:
			idle = append(idle, i)
		}
	}
	if len(idle) > 0 {
		drop(idle...)
	}
	m.change(ctx, running, pauseItem) // They stop together; settle reports what fails.
	for _, i := range busy {
		if errs[i] = m.settle(ctx, ids[i], files); errs[i] == nil {
			drop(i)
		}
	}
	m.mu.Unlock()
	if !files {
		return errs
	}
	for _, i := range gone {
		// The row is gone, so finish even if the caller stops waiting.
		errs[i] = m.removeFiles(context.WithoutCancel(ctx), items[i])
		m.mu.Lock()
		m.reserved.remove(ids[i])
		m.mu.Unlock()
	}
	return errs
}

// settle returns once a download has no job and, if its files are to go, no
// unfinished move, so that it is clear what belongs to it. If the caller gives
// up first, the download stays paused. The caller holds m.mu, which settle
// releases while it waits.
func (m *Manager) settle(ctx context.Context, id string, files bool) error {
	for {
		t := m.tasks[id]
		switch {
		case t == nil:
			return notFound(id)
		case t.job != nil:
			j := t.job
			if t.item.Status == download.StatusQueued || t.item.Status == download.StatusRunning {
				// Paused, or the scheduler would start it again.
				if err := m.change(ctx, []string{id}, pauseItem)[0]; err != nil {
					return err
				}
			}
			m.mu.Unlock()
			err := waitStopped(ctx, j)
			m.mu.Lock()
			if err != nil {
				return err
			}
		case files && hasMagnetPublication(t.item):
			// The verified output may sit at either name; finish the move to
			// learn what belongs to the task.
			ctx, cancel := context.WithCancel(ctx)
			m.claim(t, &job{cancel: cancel, local: true})
			m.mu.Unlock()
			err := m.recoverPublication(ctx, t)
			m.mu.Lock()
			m.release(t)
			if err != nil {
				return fmt.Errorf("%w: %w", download.ErrInvalidTransition, err)
			}
		default:
			return nil
		}
	}
}

func (m *Manager) removeFiles(ctx context.Context, item download.Item) error {
	if item.SourceKind == download.SourceMagnet {
		return m.removeMagnetFiles(ctx, item)
	}
	// Re-check confinement: a symlinked ancestor may have changed since Add.
	if _, err := confine(m.allowedRoots(), item.Destination); err != nil {
		return &fileCleanupError{context: "download deleted, but its files were kept", cause: err}
	}
	err := m.discardPartial(item)
	if item.Status == download.StatusCompleted {
		if removeErr := os.Remove(item.Destination); !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}
	if err != nil {
		return &fileCleanupError{context: "download deleted, but removing its files failed", cause: err}
	}
	return nil
}

func (m *Manager) discardPartial(item download.Item) error {
	return m.runner.Discard(download.Spec{URL: item.URL, Destination: item.Destination, ResumeKey: item.ID})
}

// fileCleanupError occurs after the download record has been removed.
type fileCleanupError struct {
	context string
	cause   error
}

func (e *fileCleanupError) Error() string { return e.context + ": " + e.cause.Error() }
func (e *fileCleanupError) Unwrap() error { return e.cause }
