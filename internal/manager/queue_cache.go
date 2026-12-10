package manager

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/amemiya02/nimget/internal/download"
)

type versionedQueueStore interface {
	QueueVersion() uint64
	ListPublic(context.Context) ([]download.Item, error)
}

type batchActionStore interface {
	UpdateMany(context.Context, []download.Item) error
	DeleteMany(context.Context, []string) error
}

type queueSnapshot struct {
	version  uint64
	items    []download.Item
	pos      map[string]int
	byStatus map[download.Status][]download.Item
}

// queueCache implements Variant 1C (Hybrid Mutable Indexed Cache + Lazy Atomic
// Snapshot). Writes update the mutable index in O(1) and clear the cached
// snapshot; reads materialize the immutable snapshot lazily and serve
// subsequent reads (List, ListByStatus, GetMany, HasPending) lock-free via an
// atomic pointer verified against the store's monotonic QueueVersion.
type queueCache struct {
	mu       sync.Mutex
	loaded   bool
	version  uint64
	items    []download.Item
	pos      map[string]int
	byStatus map[download.Status][]string
	snap     atomic.Pointer[queueSnapshot]
}

func newQueueCache() *queueCache {
	return &queueCache{
		pos:      make(map[string]int),
		byStatus: make(map[download.Status][]string, 5),
	}
}

func compareQueueItems(a, b download.Item) int {
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func stripItemSecrets(item download.Item) download.Item {
	item.Headers = nil
	item.WebsiteSession = nil
	if item.Magnet != nil {
		cp := *item.Magnet
		cp.Trackers = nil
		cp.Metadata = nil
		item.Magnet = &cp
	}
	return item
}

func (c *queueCache) loadFromLocked(items []download.Item, ver uint64) {
	slices.SortFunc(items, compareQueueItems)
	c.items = items
	clear(c.pos)
	clear(c.byStatus)
	for i, it := range c.items {
		c.pos[it.ID] = i
		c.byStatus[it.Status] = append(c.byStatus[it.Status], it.ID)
	}
	c.version = ver
	c.loaded = true
}

func (c *queueCache) ensureLoadedLocked(ctx context.Context, vs versionedQueueStore) error {
	v := vs.QueueVersion()
	if c.loaded && c.version == v {
		return nil
	}
	items, err := vs.ListPublic(ctx)
	if err != nil {
		return err
	}
	c.loadFromLocked(items, v)
	return nil
}

func (c *queueCache) snapshot(ctx context.Context, vs versionedQueueStore) (*queueSnapshot, error) {
	v := vs.QueueVersion()
	if s := c.snap.Load(); s != nil && s.version == v {
		return s, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v = vs.QueueVersion()
	if s := c.snap.Load(); s != nil && s.version == v {
		return s, nil
	}
	if err := c.ensureLoadedLocked(ctx, vs); err != nil {
		return nil, err
	}
	posCopy := make(map[string]int, len(c.pos))
	for k, idx := range c.pos {
		posCopy[k] = idx
	}
	stMap := make(map[download.Status][]download.Item, len(c.byStatus))
	for st, ids := range c.byStatus {
		if len(ids) == 0 {
			continue
		}
		bucket := make([]download.Item, 0, len(ids))
		for _, id := range ids {
			if idx, ok := c.pos[id]; ok {
				bucket = append(bucket, c.items[idx])
			}
		}
		// Keep status buckets ordered by (CreatedAt, ID) to match SQL ORDER BY.
		slices.SortFunc(bucket, compareQueueItems)
		stMap[st] = bucket
	}
	s := &queueSnapshot{
		version:  c.version,
		items:    slices.Clone(c.items),
		pos:      posCopy,
		byStatus: stMap,
	}
	c.snap.Store(s)
	return s, nil
}

func (c *queueCache) byStatusItems(ctx context.Context, vs versionedQueueStore, st download.Status) ([]download.Item, error) {
	v := vs.QueueVersion()
	if s := c.snap.Load(); s != nil && s.version == v {
		if len(s.byStatus[st]) == 0 {
			return nil, nil
		}
		return slices.Clone(s.byStatus[st]), nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureLoadedLocked(ctx, vs); err != nil {
		return nil, err
	}
	ids := c.byStatus[st]
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]download.Item, 0, len(ids))
	for _, id := range ids {
		if idx, ok := c.pos[id]; ok {
			out = append(out, c.items[idx])
		}
	}
	slices.SortFunc(out, compareQueueItems)
	return out, nil
}

func (c *queueCache) hasPending(ctx context.Context, vs versionedQueueStore) (bool, error) {
	v := vs.QueueVersion()
	if s := c.snap.Load(); s != nil && s.version == v {
		return len(s.byStatus[download.StatusQueued]) > 0 || len(s.byStatus[download.StatusRunning]) > 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ensureLoadedLocked(ctx, vs); err != nil {
		return false, err
	}
	return len(c.byStatus[download.StatusQueued]) > 0 || len(c.byStatus[download.StatusRunning]) > 0, nil
}

func (c *queueCache) getMany(ctx context.Context, vs versionedQueueStore, ids []string) ([]download.Item, error) {
	s, err := c.snapshot(ctx, vs)
	if err != nil {
		return nil, err
	}
	out := make([]download.Item, 0, len(ids))
	for _, id := range ids {
		if idx, ok := s.pos[id]; ok {
			out = append(out, s.items[idx])
		}
	}
	return out, nil
}

func (c *queueCache) upsert(item download.Item, newVer uint64) {
	item = stripItemSecrets(item)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap.Store(nil)
	if !c.loaded || newVer != c.version+1 {
		c.loaded = false
		return
	}
	c.upsertOneLocked(item)
	c.version = newVer
}

func (c *queueCache) upsertBatch(items []download.Item, newVer uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap.Store(nil)
	if !c.loaded || newVer != c.version+1 {
		c.loaded = false
		return
	}
	for _, item := range items {
		c.upsertOneLocked(stripItemSecrets(item))
	}
	c.version = newVer
}

func (c *queueCache) upsertOneLocked(item download.Item) {
	if idx, ok := c.pos[item.ID]; ok {
		oldStatus := c.items[idx].Status
		c.items[idx] = item
		if oldStatus != item.Status {
			c.removeStatusIDLocked(oldStatus, item.ID)
			c.byStatus[item.Status] = append(c.byStatus[item.Status], item.ID)
		}
		return
	}
	if len(c.items) == 0 || compareQueueItems(c.items[len(c.items)-1], item) <= 0 {
		c.pos[item.ID] = len(c.items)
		c.items = append(c.items, item)
	} else {
		at, _ := slices.BinarySearchFunc(c.items, item, compareQueueItems)
		c.items = slices.Insert(c.items, at, item)
		for i := at; i < len(c.items); i++ {
			c.pos[c.items[i].ID] = i
		}
	}
	c.byStatus[item.Status] = append(c.byStatus[item.Status], item.ID)
}

func (c *queueCache) delete(id string, newVer uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap.Store(nil)
	if !c.loaded || newVer != c.version+1 {
		c.loaded = false
		return
	}
	c.deleteOneLocked(id)
	c.version = newVer
}

func (c *queueCache) deleteBatch(ids []string, newVer uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap.Store(nil)
	if !c.loaded || newVer != c.version+1 {
		c.loaded = false
		return
	}
	for _, id := range ids {
		c.deleteOneLocked(id)
	}
	c.version = newVer
}

func (c *queueCache) deleteOneLocked(id string) {
	idx, ok := c.pos[id]
	if !ok {
		return
	}
	oldStatus := c.items[idx].Status
	c.removeStatusIDLocked(oldStatus, id)
	delete(c.pos, id)
	c.items = append(c.items[:idx], c.items[idx+1:]...)
	for i := idx; i < len(c.items); i++ {
		c.pos[c.items[i].ID] = i
	}
}

func (c *queueCache) removeStatusIDLocked(st download.Status, id string) {
	ids := c.byStatus[st]
	for i, x := range ids {
		if x == id {
			c.byStatus[st] = append(ids[:i], ids[i+1:]...)
			return
		}
	}
}

func (c *queueCache) invalidate() {
	c.mu.Lock()
	c.loaded = false
	c.snap.Store(nil)
	c.mu.Unlock()
}
