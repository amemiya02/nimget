package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/amemiya02/nimget/internal/download"
	"github.com/amemiya02/nimget/internal/netproxy"
)

// ApplyTaskAction applies an action once per distinct ID, in input order.
// Each operation uses the same state and filesystem checks as a single task.
// A task failure does not undo successful operations or interrupt the rest.
func (m *Manager) ApplyTaskAction(ctx context.Context, action download.TaskAction, ids []string) ([]download.TaskActionResult, error) {
	switch action {
	case download.TaskActionPause, download.TaskActionResume, download.TaskActionRetry,
		download.TaskActionRemoveRecords, download.TaskActionRemoveFiles:
	default:
		return nil, fmt.Errorf("unsupported download task action %q", action)
	}

	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}

	// Fast batched SQLite transaction path for multi-item Pause/Resume/Retry/RemoveRecords.
	if len(unique) > 1 && action != download.TaskActionRemoveFiles {
		if batch, ok := m.repo.(batchActionStore); ok {
			if vs, ok := m.repo.(versionedQueueStore); ok {
				return m.applyTaskActionBatched(ctx, action, unique, batch, vs)
			}
		}
	}

	var apply func(context.Context, string) error
	switch action {
	case download.TaskActionPause:
		apply = m.Pause
	case download.TaskActionResume:
		apply = m.Resume
	case download.TaskActionRetry:
		apply = m.Retry
	case download.TaskActionRemoveRecords, download.TaskActionRemoveFiles:
		apply = func(ctx context.Context, id string) error {
			return m.Delete(ctx, id, action == download.TaskActionRemoveFiles)
		}
	}

	results := make([]download.TaskActionResult, 0, len(unique))
	for _, id := range unique {
		result := download.TaskActionResult{ID: id}
		if err := apply(ctx, id); err != nil {
			result.Error = err.Error()
			var cleanup *fileCleanupError
			if errors.As(err, &cleanup) {
				result.FileCleanupError = cleanup.cause.Error()
			}
		}
		results = append(results, result)
	}
	return results, nil
}

func (m *Manager) applyTaskActionBatched(
	ctx context.Context,
	action download.TaskAction,
	ids []string,
	batch batchActionStore,
	vs versionedQueueStore,
) ([]download.TaskActionResult, error) {
	results := make([]download.TaskActionResult, len(ids))
	for i, id := range ids {
		results[i].ID = id
	}

	m.mu.Lock()
	snap, err := m.queue.snapshot(ctx, vs)
	if err != nil {
		m.mu.Unlock()
		for i := range results {
			results[i].Error = err.Error()
		}
		return results, nil
	}

	now := m.opts.Now().UTC()
	var proxyChecked, proxyActive bool
	needProxy := func() bool {
		if !proxyChecked {
			proxyActive = netproxy.Effective(m.Settings().Proxy)
			proxyChecked = true
		}
		return proxyActive
	}

	if action == download.TaskActionRemoveRecords {
		var toDelete []string
		var deletedItems []download.Item
		var delIndices []int
		for i, id := range ids {
			idx, ok := snap.pos[id]
			if !ok {
				results[i].Error = fmt.Errorf("%w: %s", download.ErrNotFound, id).Error()
				continue
			}
			if _, active := m.active[id]; active {
				results[i].Error = ErrActive.Error()
				continue
			}
			toDelete = append(toDelete, id)
			deletedItems = append(deletedItems, snap.items[idx])
			delIndices = append(delIndices, i)
		}
		if len(toDelete) > 0 {
			if err := batch.DeleteMany(ctx, toDelete); err != nil {
				m.mu.Unlock()
				// Fall back per-ID so a single failure doesn't interrupt the rest.
				for _, idx := range delIndices {
					if derr := m.Delete(ctx, ids[idx], false); derr != nil {
						results[idx].Error = derr.Error()
					}
				}
				return results, nil
			}
			m.noteDeletedBatchLocked(toDelete)
			for _, item := range deletedItems {
				delete(m.retryAt, item.ID)
				m.publish(download.EventDeleted, item)
				m.log.Info("download deleted", "id", item.ID, "removeFiles", false)
			}
		}
		m.mu.Unlock()
		return results, nil
	}

	var toUpdate []download.Item
	var updateIndices []int
	var checkpoints []<-chan struct{}
	var jobsToCancel []*job

	for i, id := range ids {
		idx, ok := snap.pos[id]
		if !ok {
			results[i].Error = fmt.Errorf("%w: %s", download.ErrNotFound, id).Error()
			continue
		}
		item := snap.items[idx]
		m.applyLiveItemLocked(&item)
		var vErr error
		switch action {
		case download.TaskActionPause:
			if item.Status != download.StatusQueued && item.Status != download.StatusRunning {
				vErr = fmt.Errorf("%w: cannot pause a %s download", ErrInvalidTransition, item.Status)
			} else {
				if j := m.active[id]; j != nil {
					jobsToCancel = append(jobsToCancel, j)
					if j.checkpointDone != nil {
						checkpoints = append(checkpoints, j.checkpointDone)
					}
				}
				item.Status = download.StatusPaused
				item.Phase = ""
				item.Error, item.Failure = "", ""
			}
		case download.TaskActionResume, download.TaskActionRetry:
			from := download.StatusPaused
			if action == download.TaskActionRetry {
				from = download.StatusFailed
			}
			switch {
			case item.DuplicateOf != "":
				vErr = fmt.Errorf("%w: %s", ErrInvalidTransition, item.Error)
			case item.Status != from:
				vErr = fmt.Errorf("%w: expected a %s download, got %s", ErrInvalidTransition, from, item.Status)
			case item.Recovery == download.RecoveryRestartRequired:
				vErr = download.ErrRestartRequired
			case m.active[id] != nil:
				vErr = ErrActive
			default:
				item.Status = download.StatusQueued
				if item.SourceKind == download.SourceMagnet {
					item.Phase = queuedMagnetPhase(item, needProxy())
				} else {
					item.Phase = ""
				}
				item.Error, item.Failure = "", ""
			}
		}
		if vErr != nil {
			results[i].Error = vErr.Error()
			continue
		}
		item.UpdatedAt = now
		toUpdate = append(toUpdate, item)
		updateIndices = append(updateIndices, i)
	}

	if len(toUpdate) > 0 {
		if err := batch.UpdateMany(ctx, toUpdate); err != nil {
			m.mu.Unlock()
			// Fall back to per-ID mutations so partial failures stay isolated.
			for _, idx := range updateIndices {
				var perErr error
				switch action {
				case download.TaskActionPause:
					perErr = m.Pause(ctx, ids[idx])
				case download.TaskActionResume:
					perErr = m.Resume(ctx, ids[idx])
				case download.TaskActionRetry:
					perErr = m.Retry(ctx, ids[idx])
				}
				if perErr != nil {
					results[idx].Error = perErr.Error()
				}
			}
			return results, nil
		}
		m.noteItemsBatchLocked(toUpdate)
		for _, j := range jobsToCancel {
			j.item.Status = download.StatusPaused
			j.cancel()
		}
		for _, item := range toUpdate {
			m.publish(download.EventUpdated, item)
		}
	}
	m.mu.Unlock()

	if action == download.TaskActionResume || action == download.TaskActionRetry {
		if len(toUpdate) > 0 {
			m.signal()
		}
	}
	if len(checkpoints) > 0 {
		_ = waitForCheckpoints(ctx, checkpoints...)
	}
	return results, nil
}
