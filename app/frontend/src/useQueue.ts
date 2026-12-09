import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Events } from "@wailsio/runtime";
import { Desktop, EventType, Item, Status, type Event as DownloadEvent } from "./api";
import { taskName } from "./format";

type Sample = { at: number; done: number; bps: number };

export type QueueCounts = {
  all: number;
  active: number;
  paused: number;
  completed: number;
  failed: number;
};

export type IndexedTask = {
  item: Item;
  createdAtMs: number;
  nameLower: string;
  urlLower: string;
};

export type QueueStructure = {
  ordered: IndexedTask[];
  orderedItems: Item[];
  byID: Map<string, Item>;
  counts: QueueCounts;
  runningIDs: string[];
  queuedCount: number;
};

export type RowSnapshot = {
  item: Item;
  bps: number;
};

export type SpeedSnapshot = {
  bps: number;
  history: number[];
  tick: number;
};

const emptyCounts: QueueCounts = { all: 0, active: 0, paused: 0, completed: 0, failed: 0 };
const emptyStructure: QueueStructure = { ordered: [], orderedItems: [], byID: new Map(), counts: emptyCounts, runningIDs: [], queuedCount: 0 };

function makeIndexed(item: Item): IndexedTask {
  return {
    item,
    createdAtMs: Date.parse(item.createdAt),
    nameLower: taskName(item).toLowerCase(),
    urlLower: item.url.toLowerCase(),
  };
}

function isProgressOnly(prev: Item | undefined, next: Item): boolean {
  if (!prev) return false;
  return (
    prev.status === next.status &&
    prev.createdAt === next.createdAt &&
    prev.updatedAt === next.updatedAt &&
    prev.name === next.name &&
    prev.destination === next.destination &&
    prev.url === next.url &&
    prev.phase === next.phase &&
    prev.error === next.error &&
    prev.failure === next.failure &&
    prev.recovery === next.recovery &&
    prev.duplicateOf === next.duplicateOf &&
    prev.priority === next.priority &&
    prev.sourceKind === next.sourceKind &&
    prev.directory === next.directory &&
    prev.directConnectionAllowed === next.directConnectionAllowed &&
    prev.connections === next.connections &&
    prev.speedLimit === next.speedLimit &&
    prev.checksum === next.checksum
  );
}

function buildStructure(list: Iterable<Item>): QueueStructure {
  const ordered: IndexedTask[] = [];
  const byID = new Map<string, Item>();
  const counts: QueueCounts = { all: 0, active: 0, paused: 0, completed: 0, failed: 0 };
  const runningIDs: string[] = [];
  let queuedCount = 0;

  for (const item of list) {
    ordered.push(makeIndexed(item));
    byID.set(item.id, item);
    counts.all++;
    switch (item.status) {
      case Status.StatusRunning:
        counts.active++;
        runningIDs.push(item.id);
        break;
      case Status.StatusQueued:
        counts.active++;
        queuedCount++;
        break;
      case Status.StatusPaused:
        counts.paused++;
        break;
      case Status.StatusCompleted:
        counts.completed++;
        break;
      case Status.StatusFailed:
        counts.failed++;
        break;
    }
  }
  ordered.sort((a, b) => b.createdAtMs - a.createdAtMs);
  const orderedItems = ordered.map((entry) => entry.item);
  return { ordered, orderedItems, byID, counts, runningIDs, queuedCount };
}

function applyCountDelta(counts: QueueCounts, status: Status, delta: number) {
  counts.all += delta;
  switch (status) {
    case Status.StatusRunning:
    case Status.StatusQueued:
      counts.active += delta;
      break;
    case Status.StatusPaused:
      counts.paused += delta;
      break;
    case Status.StatusCompleted:
      counts.completed += delta;
      break;
    case Status.StatusFailed:
      counts.failed += delta;
      break;
  }
}

function insertOrdered(ordered: IndexedTask[], entry: IndexedTask): IndexedTask[] {
  let lo = 0;
  let hi = ordered.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (ordered[mid].createdAtMs >= entry.createdAtMs) lo = mid + 1;
    else hi = mid;
  }
  const next = ordered.slice();
  next.splice(lo, 0, entry);
  return next;
}

function upsertStructure(prev: QueueStructure, oldItem: Item | undefined, item: Item): QueueStructure {
  const entry = makeIndexed(item);
  const counts: QueueCounts = { ...prev.counts };
  const byID = new Map(prev.byID);
  byID.set(item.id, item);
  let queuedCount = prev.queuedCount;
  let runningIDs = prev.runningIDs;

  if (oldItem) {
    if (oldItem.status !== item.status) {
      applyCountDelta(counts, oldItem.status, -1);
      applyCountDelta(counts, item.status, 1);
      if (oldItem.status === Status.StatusQueued) queuedCount--;
      if (item.status === Status.StatusQueued) queuedCount++;
      if (oldItem.status === Status.StatusRunning) runningIDs = runningIDs.filter((id) => id !== item.id);
      if (item.status === Status.StatusRunning) runningIDs = [...runningIDs, item.id];
    }
    const idx = prev.ordered.findIndex((e) => e.item.id === item.id);
    let ordered: IndexedTask[];
    if (idx >= 0 && prev.ordered[idx].createdAtMs === entry.createdAtMs) {
      ordered = prev.ordered.slice();
      ordered[idx] = entry;
      const orderedItems = prev.orderedItems.slice();
      orderedItems[idx] = item;
      return { ordered, orderedItems, byID, counts, runningIDs, queuedCount };
    }
    const without = idx >= 0 ? [...prev.ordered.slice(0, idx), ...prev.ordered.slice(idx + 1)] : prev.ordered;
    ordered = insertOrdered(without, entry);
    return { ordered, orderedItems: ordered.map((e) => e.item), byID, counts, runningIDs, queuedCount };
  }

  applyCountDelta(counts, item.status, 1);
  if (item.status === Status.StatusQueued) queuedCount++;
  if (item.status === Status.StatusRunning) runningIDs = [...runningIDs, item.id];
  const ordered = insertOrdered(prev.ordered, entry);
  return { ordered, orderedItems: ordered.map((e) => e.item), byID, counts, runningIDs, queuedCount };
}

function deleteFromStructure(prev: QueueStructure, id: string, oldItem: Item | undefined): QueueStructure {
  if (!oldItem) return prev;
  const idx = prev.ordered.findIndex((e) => e.item.id === id);
  if (idx < 0) return prev;
  const counts: QueueCounts = { ...prev.counts };
  applyCountDelta(counts, oldItem.status, -1);
  const byID = new Map(prev.byID);
  byID.delete(id);
  const queuedCount = prev.queuedCount - (oldItem.status === Status.StatusQueued ? 1 : 0);
  const runningIDs = oldItem.status === Status.StatusRunning ? prev.runningIDs.filter((r) => r !== id) : prev.runningIDs;
  const ordered = [...prev.ordered.slice(0, idx), ...prev.ordered.slice(idx + 1)];
  const orderedItems = [...prev.orderedItems.slice(0, idx), ...prev.orderedItems.slice(idx + 1)];
  return { ordered, orderedItems, byID, counts, runningIDs, queuedCount };
}

export class QueueStore {
  liveItems = new Map<string, Item>();
  samples = new Map<string, Sample>();
  private rowSnapshots = new Map<string, RowSnapshot>();
  private itemListeners = new Map<string, Set<() => void>>();
  private speedListeners = new Set<() => void>();
  private speedSnapshot: SpeedSnapshot = { bps: 0, history: Array(60).fill(0), tick: 0 };

  getItem(id: string): Item | undefined {
    return this.liveItems.get(id);
  }

  getRate(id: string): number {
    return this.samples.get(id)?.bps ?? 0;
  }

  getRowSnapshot(id: string, fallback: Item): RowSnapshot {
    const existing = this.rowSnapshots.get(id);
    if (existing) return existing;
    const item = this.liveItems.get(id) ?? fallback;
    const snap: RowSnapshot = { item, bps: this.samples.get(id)?.bps ?? 0 };
    this.rowSnapshots.set(id, snap);
    return snap;
  }

  subscribeItem = (id: string, listener: () => void): (() => void) => {
    let set = this.itemListeners.get(id);
    if (!set) {
      set = new Set();
      this.itemListeners.set(id, set);
    }
    set.add(listener);
    return () => {
      const current = this.itemListeners.get(id);
      if (!current) return;
      current.delete(listener);
      if (current.size === 0) this.itemListeners.delete(id);
    };
  };

  getSpeedSnapshot = (): SpeedSnapshot => this.speedSnapshot;

  subscribeSpeed = (listener: () => void): (() => void) => {
    this.speedListeners.add(listener);
    return () => {
      this.speedListeners.delete(listener);
    };
  };

  setLive(item: Item, bps: number) {
    this.liveItems.set(item.id, item);
    this.rowSnapshots.set(item.id, { item, bps });
  }

  deleteLive(id: string) {
    this.liveItems.delete(id);
    this.samples.delete(id);
    this.rowSnapshots.delete(id);
  }

  notifyItem(id: string) {
    const listeners = this.itemListeners.get(id);
    if (!listeners) return;
    for (const cb of listeners) cb();
  }

  notifySpeed(history?: number[], bps?: number) {
    const prev = this.speedSnapshot;
    const nextHistory = history ?? prev.history;
    const nextBps = bps ?? prev.bps;
    this.speedSnapshot = { bps: nextBps, history: nextHistory, tick: prev.tick + 1 };
    for (const cb of this.speedListeners) cb();
  }

  resetFromMap(next: Map<string, Item>) {
    this.liveItems = next;
    this.rowSnapshots.clear();
    for (const id of this.samples.keys()) {
      if (next.get(id)?.status !== Status.StatusRunning) this.samples.delete(id);
    }
    for (const [id, listeners] of this.itemListeners) {
      if (listeners.size === 0) continue;
      const item = next.get(id);
      if (item) this.rowSnapshots.set(id, { item, bps: this.samples.get(id)?.bps ?? 0 });
      for (const cb of listeners) cb();
    }
  }
}

export function useQueueRow(store: QueueStore, id: string, fallback: Item): RowSnapshot {
  const subscribe = useCallback((cb: () => void) => store.subscribeItem(id, cb), [store, id]);
  const getSnapshot = useCallback(() => store.getRowSnapshot(id, fallback), [store, id, fallback]);
  return useSyncExternalStore(subscribe, getSnapshot);
}

export function useQueueItem(store: QueueStore, id: string | null): Item | undefined {
  const subscribe = useCallback(
    (cb: () => void) => (id ? store.subscribeItem(id, cb) : () => {}),
    [store, id],
  );
  const getSnapshot = useCallback(() => (id ? store.getItem(id) : undefined), [store, id]);
  return useSyncExternalStore(subscribe, getSnapshot);
}

export function useQueueSpeed(store: QueueStore): SpeedSnapshot {
  return useSyncExternalStore(store.subscribeSpeed, store.getSpeedSnapshot);
}

/** Reconcile sequenced queue snapshots and events, including progress rates. */
export function useQueue(onError: (err: unknown) => void) {
  const storeRef = useRef<QueueStore | null>(null);
  if (!storeRef.current) storeRef.current = new QueueStore();
  const store = storeRef.current;

  const [structure, setStructure] = useState<QueueStructure>(emptyStructure);
  const queueSync = useRef({
    snapshotSequence: 0,
    eventSequence: 0,
    pending: new Set<symbol>(),
    changes: new Map<string, DownloadEvent>(),
  });

  const reload = useCallback(async () => {
    const sync = queueSync.current;
    const request = Symbol();
    sync.pending.add(request);
    try {
      const { items: list, sequence } = await Desktop.QueueSnapshot();
      if (!sync.pending.has(request) || sequence < sync.snapshotSequence) return;
      const next = new Map((list ?? []).map((item) => [item.id, item]));
      // A delayed response can overlap events on either side of its snapshot.
      for (const [id, change] of sync.changes) {
        if ((change.sequence ?? 0) <= sequence) continue;
        if (change.type === EventType.EventDeleted) next.delete(id);
        else next.set(id, change.item);
      }
      sync.snapshotSequence = sequence;
      store.resetFromMap(next);
      setStructure(buildStructure(next.values()));
    } catch (err) {
      if (sync.pending.has(request)) onError(err);
    } finally {
      sync.pending.delete(request);
      if (!sync.pending.size) sync.changes.clear();
    }
  }, [onError, store]);

  useEffect(() => {
    const offDownload = Events.On("download", (ev) => {
      const e = ev.data;
      const sequence = e.sequence ?? 0;
      const sync = queueSync.current;
      if (sequence <= sync.snapshotSequence || sequence <= sync.eventSequence) return;
      sync.eventSequence = sequence;
      const item = e.item;
      if (sync.pending.size) sync.changes.set(item.id, e);
      if (e.type === EventType.EventDeleted) {
        const oldItem = store.getItem(item.id);
        store.deleteLive(item.id);
        setStructure((prev) => deleteFromStructure(prev, item.id, oldItem));
        store.notifyItem(item.id);
        return;
      }

      const now = performance.now();
      const last = store.samples.get(item.id);
      let bps = 0;
      if (item.status === Status.StatusRunning) {
        if (last && now > last.at && item.completed >= last.done) {
          const instant = ((item.completed - last.done) * 1000) / (now - last.at);
          bps = last.bps ? last.bps * 0.7 + instant * 0.3 : instant;
          store.samples.set(item.id, { at: now, done: item.completed, bps });
        } else {
          store.samples.set(item.id, { at: now, done: item.completed, bps: 0 });
        }
      } else {
        store.samples.delete(item.id);
      }

      const oldItem = store.getItem(item.id);
      const progressOnly = e.type === EventType.EventProgress && isProgressOnly(oldItem, item);
      store.setLive(item, bps);

      if (progressOnly) {
        store.notifyItem(item.id);
        return;
      }

      setStructure((prev) => upsertStructure(prev, oldItem, item));
      store.notifyItem(item.id);
      if (item.status === Status.StatusRunning || oldItem?.status === Status.StatusRunning) {
        store.notifySpeed();
      }
    });
    const offResync = Events.On("resync", () => reload());
    void reload();
    const timer = window.setInterval(() => {
      const now = performance.now();
      let total = 0;
      for (const [id, s] of store.samples) {
        if (now - s.at > 3000) {
          if (s.bps !== 0) {
            store.samples.set(id, { ...s, bps: 0 });
            const item = store.getItem(id);
            if (item) {
              store.setLive(item, 0);
              store.notifyItem(id);
            }
          }
        } else {
          total += s.bps;
        }
      }
      const prev = store.getSpeedSnapshot();
      if (total === 0 && prev.bps === 0 && store.samples.size === 0 && prev.history[prev.history.length - 1] === 0) {
        return;
      }
      const nextHistory = [...prev.history.slice(-59), total];
      store.notifySpeed(nextHistory, total);
    }, 1000);
    return () => {
      queueSync.current.pending.clear();
      queueSync.current.changes.clear();
      offDownload();
      offResync();
      window.clearInterval(timer);
    };
  }, [reload, store]);

  return { store, structure, reload };
}
