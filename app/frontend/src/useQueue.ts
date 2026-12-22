import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { Events } from "@wailsio/runtime";
import { Desktop, EventType, Item, Status, message, type Event as DownloadEvent } from "./api";
import { taskName } from "./format";

export type QueueFilter = "all" | "active" | "paused" | "completed" | "failed";

const { StatusRunning: running, StatusQueued: queued, StatusFailed: failed, StatusPaused: paused, StatusCompleted: completed } = Status;

/** filterStatuses lists what each filter shows. "all" is also the display order of the groups. */
export const filterStatuses: Record<QueueFilter, Status[]> = {
  all: [running, queued, failed, paused, completed],
  active: [running, queued],
  paused: [paused],
  completed: [completed],
  failed: [failed],
};

/** Task is a queue item with its precomputed sort and search keys. */
type Task = { item: Item; rank: number; stamp: string; at: number; name: string; url: string };

/** QueueStructure changes when a task is added, removed or changes state, but not on progress. */
export type QueueStructure = {
  loaded: boolean;
  /** error explains why the queue has never loaded. */
  error?: string;
  tasks: Task[];
  counts: Record<QueueFilter, number>;
};

export type RowSnapshot = { item: Item; bps: number };
export type SpeedSnapshot = { bps: number; history: number[] };
type Sample = { at: number; done: number; bps: number };

const emptyStructure: QueueStructure = { loaded: false, tasks: [], counts: { all: 0, active: 0, paused: 0, completed: 0, failed: 0 } };

function makeTask(item: Item): Task {
  const stamp = item.status === completed ? item.updatedAt : item.createdAt;
  return {
    item,
    stamp,
    at: Date.parse(stamp) || 0,
    rank: filterStatuses.all.indexOf(item.status),
    name: taskName(item).toLowerCase(),
    url: item.url.toLowerCase(),
  };
}

/** compareTasks puts what runs or starts next first, and what stopped or finished last first. */
function compareTasks(a: Task, b: Task): number {
  if (a.rank !== b.rank) return a.rank - b.rank;
  const { status } = a.item;
  if (status === queued && a.item.priority !== b.item.priority) return b.item.priority - a.item.priority;
  // Service times are finer than a millisecond, so equal ones fall back to the text.
  const oldestFirst = a.at - b.at || (a.stamp < b.stamp ? -1 : a.stamp > b.stamp ? 1 : 0);
  return (status === running || status === queued ? oldestFirst : -oldestFirst) || (a.item.id < b.item.id ? -1 : 1);
}

/** onlyProgressed reports that an event changed nothing but the byte counts. */
function onlyProgressed(prev: Item | undefined, next: Item): boolean {
  if (!prev) return false;
  const keys = Object.keys(next) as (keyof Item)[];
  return keys.length === Object.keys(prev).length
    && keys.every((key) => key === "completed" || key === "total" || prev[key] === next[key]);
}

export class QueueStore {
  loaded = false;
  samples = new Map<string, Sample>();
  private items = new Map<string, Item>();
  /** tasks keeps the last display order, which makes the next sort nearly free. */
  private tasks: Task[] = [];
  private changed = new Map<string, Item | null>();
  private rows = new Map<string, RowSnapshot>();
  private rowListeners = new Map<string, Set<() => void>>();
  private speedListeners = new Set<() => void>();
  private speed: SpeedSnapshot = { bps: 0, history: Array(60).fill(0) };

  getItem(id: string): Item | undefined {
    return this.items.get(id);
  }

  getRate(id: string): number {
    return this.samples.get(id)?.bps ?? 0;
  }

  getRow(id: string, fallback: Item): RowSnapshot {
    let row = this.rows.get(id);
    if (!row) this.rows.set(id, row = { item: this.items.get(id) ?? fallback, bps: this.getRate(id) });
    return row;
  }

  subscribeRow(id: string, listener: () => void): () => void {
    const listeners = this.rowListeners.get(id) ?? new Set();
    this.rowListeners.set(id, listeners.add(listener));
    return () => {
      listeners.delete(listener);
      if (listeners.size === 0 && this.rowListeners.get(id) === listeners) {
        this.rowListeners.delete(id);
        this.rows.delete(id);
      }
    };
  }

  getSpeed = (): SpeedSnapshot => this.speed;

  subscribeSpeed = (listener: () => void): (() => void) => {
    this.speedListeners.add(listener);
    return () => this.speedListeners.delete(listener);
  };

  setSpeed(speed: SpeedSnapshot) {
    this.speed = speed;
    for (const listener of this.speedListeners) listener();
  }

  /** set shows an item in its row. A structural change also waits for the next structure(). */
  set(item: Item, bps: number, structural: boolean) {
    this.items.set(item.id, item);
    // A row that rendered but has not subscribed yet must not keep an old snapshot.
    if (this.rows.has(item.id)) this.rows.set(item.id, { item, bps });
    if (structural) this.changed.set(item.id, item);
    this.notifyRow(item.id);
  }

  delete(id: string) {
    this.items.delete(id);
    this.samples.delete(id);
    this.changed.set(id, null);
  }

  reset(items: Map<string, Item>) {
    this.loaded = true;
    this.items = items;
    this.changed.clear();
    this.tasks = [...items.values()].map(makeTask);
    for (const id of this.samples.keys()) if (items.get(id)?.status !== running) this.samples.delete(id);
    this.rows.clear();
    for (const id of this.rowListeners.keys()) this.notifyRow(id);
  }

  /** structure applies the waiting changes and returns the queue in display order. */
  structure(): QueueStructure {
    if (this.changed.size) {
      const kept = this.tasks.filter((task) => !this.changed.has(task.item.id));
      for (const item of this.changed.values()) if (item) kept.push(makeTask(item));
      this.tasks = kept;
      this.changed.clear();
    }
    const tasks = this.tasks = [...this.tasks].sort(compareTasks);
    const count = (filter: QueueFilter) => tasks.filter((task) => filterStatuses[filter].includes(task.item.status)).length;
    return {
      loaded: true,
      tasks,
      counts: { all: tasks.length, active: count("active"), paused: count("paused"), completed: count("completed"), failed: count("failed") },
    };
  }

  private notifyRow(id: string) {
    for (const listener of this.rowListeners.get(id) ?? []) listener();
  }
}

export function useQueueRow(store: QueueStore, item: Item): RowSnapshot {
  const { id } = item;
  const subscribe = useCallback((listener: () => void) => store.subscribeRow(id, listener), [store, id]);
  return useSyncExternalStore(subscribe, () => store.getRow(id, item));
}

export function useQueueSpeed(store: QueueStore): SpeedSnapshot {
  return useSyncExternalStore(store.subscribeSpeed, store.getSpeed);
}

/** Reconcile sequenced queue snapshots and events, including progress rates. */
export function useQueue(onError: (err: unknown) => void) {
  const [store] = useState(() => new QueueStore());
  const [structure, setStructure] = useState(emptyStructure);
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
      const { items, sequence } = await Desktop.QueueSnapshot();
      if (sequence < sync.snapshotSequence) return;
      const next = new Map((items ?? []).map((item) => [item.id, item]));
      // A delayed response can overlap events on either side of its snapshot.
      for (const [id, change] of sync.changes) {
        if ((change.sequence ?? 0) <= sequence) continue;
        if (change.type === EventType.EventDeleted) next.delete(id);
        else next.set(id, change.item);
      }
      sync.snapshotSequence = sequence;
      store.reset(next);
      setStructure(store.structure());
    } catch (err) {
      if (store.loaded) onError(err);
      else setStructure({ ...emptyStructure, error: message(err) });
    } finally {
      sync.pending.delete(request);
      if (!sync.pending.size) sync.changes.clear();
    }
  }, [onError, store]);

  useEffect(() => {
    let frame = 0;
    // A bulk action sends one event per task; one frame collects them.
    const publish = () => {
      frame ||= requestAnimationFrame(() => {
        frame = 0;
        if (store.loaded) setStructure(store.structure());
      });
    };
    const offDownload = Events.On("download", (ev) => {
      const e = ev.data;
      const sequence = e.sequence ?? 0;
      const sync = queueSync.current;
      if (sequence <= sync.snapshotSequence || sequence <= sync.eventSequence) return;
      sync.eventSequence = sequence;
      const item = e.item;
      if (sync.pending.size) sync.changes.set(item.id, e);
      if (e.type === EventType.EventDeleted) {
        store.delete(item.id);
        publish();
        return;
      }

      let bps = 0;
      if (item.status === running) {
        const at = performance.now();
        const last = store.samples.get(item.id);
        if (last && item.completed >= last.done) {
          bps = last.bps;
          // Two events in one clock tick keep the previous rate.
          if (at > last.at) {
            const instant = ((item.completed - last.done) * 1000) / (at - last.at);
            bps = last.bps ? last.bps * 0.7 + instant * 0.3 : instant;
          }
        }
        store.samples.set(item.id, { at, done: item.completed, bps });
      } else {
        store.samples.delete(item.id);
      }

      const structural = e.type !== EventType.EventProgress || !onlyProgressed(store.getItem(item.id), item);
      store.set(item, bps, structural);
      if (structural) publish();
    });
    const offResync = Events.On("resync", () => reload());
    void reload();
    const timer = window.setInterval(() => {
      const now = performance.now();
      let total = 0;
      for (const [id, sample] of store.samples) {
        if (now - sample.at <= 3000) {
          total += sample.bps;
        } else if (sample.bps !== 0) {
          store.samples.set(id, { ...sample, bps: 0 });
          const item = store.getItem(id);
          if (item) store.set(item, 0, false);
        }
      }
      const { bps, history } = store.getSpeed();
      if (total === 0 && bps === 0 && store.samples.size === 0 && history[history.length - 1] === 0) return;
      store.setSpeed({ bps: total, history: [...history.slice(1), total] });
    }, 1000);
    return () => {
      cancelAnimationFrame(frame);
      offDownload();
      offResync();
      window.clearInterval(timer);
    };
  }, [reload, store]);

  return { store, structure, reload };
}
