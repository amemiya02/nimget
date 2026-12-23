package manager

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/amemiya02/nimget/internal/download"
)

// task is the manager's copy of one stored download. The manager is the only
// writer of download rows, so it answers reads from memory and stores every
// change before applying it here.
type task struct {
	// item is the stored row without sealed values or magnet metadata, which
	// stay in the repository.
	item download.Item
	// job is the runner, from its start until its result is recorded. A paused
	// task keeps it while the transfer saves its state.
	job *job
	// failures counts lost connections since the download last got further than
	// ever, which was to byte best. A source that cannot resume starts over each
	// time, so any received byte would not do.
	failures int
	best     int64
	// untouched names the staged files of a magnet while they are known to hold
	// nothing. The next attempt need not hash them. Only the runner uses it.
	untouched string
}

// view returns the item with live progress.
func (t *task) view() download.Item {
	item := t.item
	if t.job != nil {
		item.Completed, item.Total = t.job.progress()
	}
	return item
}

// renewRetries grants the full number of automatic retries again.
func (t *task) renewRetries() { t.failures, t.best = 0, 0 }

// retryLater queues a failed download again, unless its automatic retries are used up.
func (t *task) retryLater(item *download.Item, now time.Time) {
	if t.failures >= maxRetries {
		return
	}
	item.Status, item.RetryAt = download.StatusQueued, now.Add(min(firstRetryDelay<<t.failures, maxRetryDelay))
	t.failures++
}

// load fills the queue from the repository.
func (m *Manager) load(ctx context.Context) error {
	items, err := m.repo.List(ctx)
	if err != nil {
		return err
	}
	f := new(folders)
	for _, item := range items {
		m.reserved.set(item.ID, item.Destination, f)
		m.apply(item)
	}
	return nil
}

// apply replaces the in-memory copy of a stored item. The caller holds m.mu.
func (m *Manager) apply(item download.Item) {
	item = withoutSecrets(item)
	t := m.tasks[item.ID]
	if t == nil {
		t = &task{}
		m.tasks[item.ID] = t
		at, _ := slices.BinarySearchFunc(m.order, item, func(t *task, item download.Item) int {
			return cmp.Or(t.item.CreatedAt.Compare(item.CreatedAt), cmp.Compare(t.item.ID, item.ID))
		})
		m.order = slices.Insert(m.order, at, t)
	}
	stopped := item.Status != t.item.Status && item.Status != download.StatusRunning && item.Status != download.StatusCompleted
	t.item = item
	// A magnet reserves its name before it is stored.
	if item.Destination != "" {
		m.reserved.set(item.ID, item.Destination, new(folders))
	}
	if j := t.job; j != nil {
		if stopped {
			j.cancel()
		}
		if j.limiter != nil {
			j.limiter.SetLimit(limitOf(item.SpeedLimit))
		}
	}
}

// commit applies a stored item and announces it. The caller holds m.mu.
func (m *Manager) commit(item download.Item, completed bool) {
	m.apply(item)
	m.publish(download.Event{Type: download.EventUpdated, Item: m.tasks[item.ID].item, TaskCompleted: completed})
}

// update stores items in one transaction and commits them. The caller holds m.mu.
func (m *Manager) update(ctx context.Context, items ...download.Item) error {
	if len(items) == 0 {
		return nil
	}
	if err := m.repo.Update(ctx, items...); err != nil {
		return err
	}
	for _, item := range items {
		m.commit(item, false)
	}
	return nil
}

// change edits the named tasks and stores the accepted edits in one
// transaction. errs[i] says why ids[i] was left as it was. The caller holds m.mu.
func (m *Manager) change(ctx context.Context, ids []string, edit func(*download.Item) error) []error {
	errs := make([]error, len(ids))
	now := m.opts.Now().UTC()
	var items []download.Item
	var edited []int
	for i, id := range ids {
		t := m.tasks[id]
		if t == nil {
			errs[i] = notFound(id)
			continue
		}
		item := t.view()
		if errs[i] = edit(&item); errs[i] != nil {
			continue
		}
		item.UpdatedAt = now
		items, edited = append(items, item), append(edited, i)
	}
	if err := m.update(ctx, items...); err != nil {
		for _, i := range edited {
			errs[i] = err
		}
	}
	return errs
}

func notFound(id string) error { return fmt.Errorf("%w: %s", download.ErrNotFound, id) }

func withoutSecrets(item download.Item) download.Item {
	item.Headers, item.WebsiteSession = nil, nil
	if item.Magnet != nil && (item.Magnet.Trackers != nil || item.Magnet.Metadata != nil) {
		source := *item.Magnet
		source.Trackers, source.Metadata = nil, nil
		item.Magnet = &source
	}
	return item
}

// Get returns a download with live progress. Its request headers and other
// sealed values are left out.
func (m *Manager) Get(_ context.Context, id string) (download.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[id]
	if t == nil {
		return download.Item{}, notFound(id)
	}
	return t.view(), nil
}

// List returns every download with live progress, oldest first.
func (m *Manager) List(context.Context) ([]download.Item, error) {
	items, _ := m.ListSnapshot()
	return items, nil
}

// ListSnapshot returns a list and its position in the same sequence as
// published events. Consumers can discard delayed events covered by the list.
func (m *Manager) ListSnapshot() ([]download.Item, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]download.Item, len(m.order))
	for i, t := range m.order {
		items[i] = t.view()
	}
	m.sequence++
	return items, m.sequence
}

// GetMany returns the downloads that exist among ids.
func (m *Manager) GetMany(ids []string) []download.Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	items := make([]download.Item, 0, len(ids))
	for _, id := range ids {
		if t := m.tasks[id]; t != nil {
			items = append(items, t.view())
		}
	}
	return items
}

// HasPending reports whether any download is queued or running.
func (m *Manager) HasPending() bool {
	return len(m.withStatus(download.StatusQueued, download.StatusRunning)) > 0
}

// withStatus returns the IDs of downloads in any of the given states.
func (m *Manager) withStatus(statuses ...download.Status) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for _, t := range m.order {
		if slices.Contains(statuses, t.item.Status) {
			ids = append(ids, t.item.ID)
		}
	}
	return ids
}

// The caller holds m.mu, so snapshots and events share one order.
func (m *Manager) publish(event download.Event) {
	m.sequence++
	event.Sequence = m.sequence
	m.opts.Publish(event)
}
