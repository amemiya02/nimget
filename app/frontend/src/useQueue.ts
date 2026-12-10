import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Events } from "@wailsio/runtime";
import { Desktop, EventType, Item, Status, type Event as DownloadEvent } from "./api";
import { taskName } from "./format";

type Sample = { at: number; done: number; bps: number };

export type QueueFilter = "all" | "active" | "paused" | "completed" | "failed";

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
  buckets: Record<QueueFilter, Item[]>;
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
const emptyBuckets: Record<QueueFilter, Item[]> = { all: [], active: [], paused: [], completed: [], failed: [] };
const emptyStructure: QueueStructure = {
  ordered: [],
  buckets: emptyBuckets,
  byID: new Map(),
  counts: emptyCounts,
  runningIDs: [],
  queuedCount: 0,
};

function makeIndexed(item: Item): IndexedTask {
  const createdAtMs = Date.parse(item.createdAt);
  return {
    item,
    createdAtMs: Number.isNaN(createdAtMs) ? 0 : createdAtMs,
    nameLower: taskName(item).toLowerCase(),
    urlLower: item.url.toLowerCase(),
  };
}

// Consistent newest-first ordering across both initial sort and incremental
// inserts, including sub-millisecond ties (fixes millisecond tie inversion).
function compareIndexed(a: IndexedTask, b: IndexedTask): number {
  if (a.createdAtMs !== b.createdAtMs) return b.createdAtMs - a.createdAtMs;
  if (a.item.createdAt !== b.item.createdAt) return a.item.createdAt < b.item.createdAt ? 1 : -1;
  return a.item.id < b.item.id ? -1 : a.item.id > b.item.id ? 1 : 0;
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

type PendingOp = { kind: "upsert"; item: Item } | { kind: "delete"; id: string };

// Mutable indexed state backing Variant 5B (Coalesced Microtask Batching +
// indexByID + O(1) Status-Partitioned Filter Buckets).
class StructureIndex {
  ordered: IndexedTask[] = [];
  byID = new Map<string, Item>();
  indexByID = new Map<string, number>();

  reset(list: Iterable<Item>): QueueStructure {
    this.ordered = [];
    this.byID = new Map();
    this.indexByID = new Map();
    for (const item of list) {
      this.byID.set(item.id, item);
      this.ordered.push(makeIndexed(item));
    }
    this.ordered.sort(compareIndexed);
    for (let i = 0; i < this.ordered.length; i++) {
      this.indexByID.set(this.ordered[i].item.id, i);
    }
    return this.snapshot();
  }

  applyBatch(ops: PendingOp[]): QueueStructure | null {
    if (ops.length === 0) return null;
    let changed = false;
    let needsReindex = false;
    for (const op of ops) {
      if (op.kind === "delete") {
        const idx = this.indexByID.get(op.id);
        if (idx === undefined) continue;
        this.byID.delete(op.id);
        this.ordered.splice(idx, 1);
        this.indexByID.delete(op.id);
        needsReindex = true;
        changed = true;
        continue;
      }
      const item = op.item;
      const prev = this.byID.get(item.id);
      const entry = makeIndexed(item);
      this.byID.set(item.id, item);
      changed = true;
      const idx = this.indexByID.get(item.id);
      if (idx !== undefined && prev && prev.createdAt === item.createdAt && !needsReindex) {
        this.ordered[idx] = entry;
      } else {
        if (idx !== undefined) {
          const curIdx = needsReindex ? this.ordered.findIndex((e) => e.item.id === item.id) : idx;
          if (curIdx >= 0) this.ordered.splice(curIdx, 1);
        }
        let lo = 0;
        let hi = this.ordered.length;
        while (lo < hi) {
          const mid = (lo + hi) >>> 1;
          if (compareIndexed(this.ordered[mid], entry) <= 0) lo = mid + 1;
          else hi = mid;
        }
        this.ordered.splice(lo, 0, entry);
        needsReindex = true;
      }
    }
    if (!changed) return null;
    if (needsReindex) {
      this.indexByID.clear();
      for (let i = 0; i < this.ordered.length; i++) {
        this.indexByID.set(this.ordered[i].item.id, i);
      }
    }
    return this.snapshot();
  }

  private snapshot(): QueueStructure {
    const n = this.ordered.length;
    const all = new Array<Item>(n);
    const active: Item[] = [];
    const paused: Item[] = [];
    const completed: Item[] = [];
    const failed: Item[] = [];
    const runningIDs: string[] = [];
    let queuedCount = 0;

    for (let i = 0; i < n; i++) {
      const item = this.ordered[i].item;
      all[i] = item;
      switch (item.status) {
        case Status.StatusRunning:
          active.push(item);
          runningIDs.push(item.id);
          break;
        case Status.StatusQueued:
          active.push(item);
          queuedCount++;
          break;
        case Status.StatusPaused:
          paused.push(item);
          break;
        case Status.StatusCompleted:
          completed.push(item);
          break;
        case Status.StatusFailed:
          failed.push(item);
          break;
      }
    }
    return {
      ordered: this.ordered.slice(),
      buckets: { all, active, paused, completed, failed },
      byID: this.byID,
      counts: {
        all: n,
        active: active.length,
        paused: paused.length,
        completed: completed.length,
        failed: failed.length,
      },
      runningIDs,
      queuedCount,
    };
  }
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
      if (current.size === 0) {
        this.itemListeners.delete(id);
        this.rowSnapshots.delete(id);
      }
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
    if (this.itemListeners.has(item.id) || this.rowSnapshots.has(item.id)) {
      this.rowSnapshots.set(item.id, { item, bps });
    }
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

  const indexRef = useRef<StructureIndex | null>(null);
  if (!indexRef.current) indexRef.current = new StructureIndex();
  const index = indexRef.current;

  const [structure, setStructure] = useState<QueueStructure>(emptyStructure);
  const batchRef = useRef<{ ops: PendingOp[]; scheduled: boolean; disposed: boolean }>({
    ops: [],
    scheduled: false,
    disposed: false,
  });
  const queueSync = useRef({
    snapshotSequence: 0,
    eventSequence: 0,
    pending: new Set<symbol>(),
    changes: new Map<string, DownloadEvent>(),
  });

  const enqueueOp = useCallback((op: PendingOp) => {
    const batch = batchRef.current;
    batch.ops.push(op);
    if (!batch.scheduled) {
      batch.scheduled = true;
      queueMicrotask(() => {
        batch.scheduled = false;
        if (batch.disposed || batch.ops.length === 0) return;
        const ops = batch.ops;
        batch.ops = [];
        const next = index.applyBatch(ops);
        if (next) setStructure(next);
      });
    }
  }, [index]);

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
      batchRef.current.ops = [];
      store.resetFromMap(next);
      setStructure(index.reset(next.values()));
    } catch (err) {
      if (sync.pending.has(request)) onError(err);
    } finally {
      sync.pending.delete(request);
      if (!sync.pending.size) sync.changes.clear();
    }
  }, [index, onError, store]);

  useEffect(() => {
    batchRef.current.disposed = false;
    const offDownload = Events.On("download", (ev) => {
      const e = ev.data;
      const sequence = e.sequence ?? 0;
      const sync = queueSync.current;
      if (sequence <= sync.snapshotSequence || sequence <= sync.eventSequence) return;
      sync.eventSequence = sequence;
      const item = e.item;
      if (sync.pending.size) sync.changes.set(item.id, e);
      if (e.type === EventType.EventDeleted) {
        store.deleteLive(item.id);
        enqueueOp({ kind: "delete", id: item.id });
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
        } else if (last && now === last.at && item.completed >= last.done) {
          // Preserve previous smoothed rate when two events land on the same coarsened clock tick.
          bps = last.bps;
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

      enqueueOp({ kind: "upsert", item });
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
      batchRef.current.disposed = true;
      offDownload();
      offResync();
      window.clearInterval(timer);
    };
  }, [enqueueOp, reload, store]);

  return { store, structure, reload };
}
