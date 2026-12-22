import { memo, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  CircleAlert, Ellipsis, File as FileIcon, FileArchive, FileImage, FileMusic, FilePlay, FileText, Film, FolderOpen, Info, KeyRound,
  Package, Pause, Play, Plus, RotateCw, SquareArrowOutUpRight, Trash2, type LucideIcon,
} from "lucide-react";
import { Desktop, Item, Recovery, Status, TaskAction } from "./api";
import { eligible, type BulkActions } from "./bulk";
import type { Dialog } from "./dialogs";
import { awaitsRetry, baseName, bytes, canPause, canRefresh, canResume, canRetry, dateText, eta, fileKind, progressText, speed, taskName, taskStatus, type FileKind } from "./format";
import { useI18n, type T } from "./i18n";
import type { Notify } from "./Notices";
import { failureTitle, retryReason } from "./taskFailure";
import { isMac } from "./theme";
import { CopyButton, Menu, RetryCountdown, useFocusFallback, useWindowKeys, type MenuAnchor, type MenuEntry } from "./ui";
import { useDownloadFiles } from "./useDownloadFiles";
import { useQueueRow, type QueueStore } from "./useQueue";

const { StatusRunning, StatusQueued, StatusPaused, StatusCompleted, StatusFailed } = Status;

const kindIcon: Record<FileKind, LucideIcon> = {
  video: FilePlay,
  audio: FileMusic,
  archive: FileArchive,
  image: FileImage,
  document: FileText,
  program: Package,
  file: FileIcon,
};

const bulkActions = [
  { action: TaskAction.TaskActionPause, label: "row.pause", icon: Pause },
  { action: TaskAction.TaskActionResume, label: "row.resume", icon: Play },
  { action: TaskAction.TaskActionRetry, label: "row.retry", icon: RotateCw },
  { action: TaskAction.TaskActionRemoveRecords, label: "common.remove", icon: Trash2 },
] as const;

const rowHeight = 48;
// ponytail: mounted rows only grow, and End mounts them all: 0.2 s for 2,000 tasks, 1.2 s for 10,000. Mount a window of rows if queues get that long.
const step = 100;
const none: ReadonlySet<string> = new Set();

/** neighbor is the row that takes the cursor from the one at index: the nearest that kept its place, first
 * below and then above, or else the one now at that index. */
function neighbor(before: Item[], index: number, rows: Item[], mounted: number): string | null {
  const place = new Map(rows.map(({ id }, i) => [id, i]));
  const kept = [...before.slice(index + 1), ...before.slice(0, index).reverse()].find(({ id, status }) => {
    const i = place.get(id) ?? mounted;
    return i < mounted && rows[i].status === status;
  });
  return (kept ?? rows[Math.min(index, rows.length - 1)])?.id ?? null;
}
const rowID = (id: string) => `task-row-${id}`;

type Props = {
  queue: QueueStore;
  loaded: boolean;
  rows: Item[];
  /** view names the filter and the search. A new view starts at the top with nothing selected. */
  view: string;
  title: string;
  grouped: boolean;
  empty: ReactNode;
  canConvert: boolean;
  bulk: BulkActions;
  notify: Notify;
  fail: (err: unknown) => void;
  openDialog: (dialog: Dialog) => void;
};

export default function TaskList({ queue, loaded, rows, view, title, grouped, empty, canConvert, bulk, notify, fail, openDialog }: Props) {
  const { t } = useI18n();
  const [mounted, setMounted] = useState(step);
  const [current, setCurrent] = useState<string | null>(null);
  const [checked, setChecked] = useState(none);
  const [menu, setMenu] = useState<{ id: string; anchor: MenuAnchor } | null>(null);
  const [converting, setConverting] = useState<string | null>(null);
  const [shownView, setShownView] = useState(view);
  const selected = useMemo(() => checked.size ? rows.filter((item) => checked.has(item.id)) : [], [rows, checked]);
  if (view !== shownView) {
    setShownView(view);
    setMounted(step);
    setCurrent(null);
    setChecked(none);
  } else if (selected.length !== checked.size) {
    // A task that leaves the view leaves the selection for good.
    setChecked(new Set(selected.map((item) => item.id)));
  }

  const list = useRef<HTMLDivElement>(null);
  const sentinel = useRef<HTMLDivElement>(null);
  const selectAll = useRef<HTMLInputElement>(null);
  /** range is the last Shift selection: its ends, the rows between them, and what was checked before it. */
  const range = useRef({ from: "", to: "", taken: "", base: none });
  const rowToFocus = useRef<{ id: string; preventScroll: boolean } | null>(null);
  const changedHere = useRef<string | null>(null); // the row that the user has just paused, resumed or retried
  const menuID = useId();
  const { ref: bulkBar } = useFocusFallback<HTMLDivElement>();

  const currentIndex = current ? rows.findIndex((item) => item.id === current) : -1;
  // Arriving tasks can push the current row down; it stays mounted and keeps the focus, unless it is far away.
  const near = currentIndex < mounted + step;
  const limit = near ? Math.max(mounted, currentIndex + 1) : mounted;
  const shown = useMemo(() => rows.slice(0, limit), [rows, limit]);
  const more = rows.length > limit;
  const missingFile = useDownloadFiles(shown);
  const menuItem = menu && shown.find((item) => item.id === menu.id);
  if (menu && !menuItem) setMenu(null);

  useLayoutEffect(() => {
    if (list.current) list.current.scrollTop = 0;
  }, [view]);
  const lastRows = useRef(rows);
  useLayoutEffect(() => {
    const before = lastRows.current;
    lastRows.current = rows;
    const marked = changedHere.current;
    const statusIn = (items: Item[]) => items.find((item) => item.id === marked)?.status;
    if (marked && statusIn(rows) !== statusIn(before)) changedHere.current = null;
    const index = current ? before.findIndex((item) => item.id === current) : -1;
    if (index < 0) return;
    // The cursor follows its row, but not one that the user moved to another group: it stays, so several
    // rows can be handled in turn. It also stays when the row left the view or is now far away.
    const changed = marked === current && rows[currentIndex]?.status !== before[index].status;
    if (currentIndex >= 0 && near && !changed) return;
    const next = neighbor(before, index, rows, mounted);
    if (next === current) return;
    const row = document.getElementById(rowID(current!));
    if (row ? row.contains(document.activeElement) : document.activeElement === document.body) {
      rowToFocus.current = next === null ? null : { id: next, preventScroll: !changed }; // the user may be reading elsewhere
    }
    if (range.current.to === current) range.current.to = next ?? "";
    setCurrent(next);
  }, [rows]);
  useLayoutEffect(() => {
    if (!rowToFocus.current) return;
    const { id, preventScroll } = rowToFocus.current;
    document.getElementById(rowID(id))?.focus({ preventScroll });
    rowToFocus.current = null;
  });
  useLayoutEffect(() => {
    if (selectAll.current) selectAll.current.indeterminate = selected.length > 0 && selected.length < rows.length;
  });
  useEffect(() => {
    if (!more) return;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry.isIntersecting) setMounted(limit + step);
    }, { root: list.current, rootMargin: "600px" });
    observer.observe(sentinel.current!);
    return () => observer.disconnect();
  }, [more, limit]);

  const run = useCallback((action: () => Promise<unknown>) => () => {
    action().catch(fail);
  }, [fail]);
  const change = useCallback((item: Item, action: (id: string) => Promise<unknown>) => () => {
    changedHere.current = item.id;
    action(item.id).catch((err) => {
      if (changedHere.current === item.id) changedHere.current = null;
      fail(err);
    });
  }, [fail]);

  const actions = useCallback((item: Item): MenuEntry[] => {
    const { id, status } = item;
    const entries: MenuEntry[] = [];
    const missing = missingFile(item);
    if (canRetry(item)) entries.push({ icon: RotateCw, label: t(awaitsRetry(item) ? "row.retryNow" : "row.retry"), onSelect: change(item, Desktop.Retry) });
    if (canPause(item)) entries.push({ icon: Pause, label: t("row.pause"), onSelect: change(item, Desktop.Pause) });
    if (canResume(item)) entries.push({ icon: Play, label: t("row.resume"), onSelect: change(item, Desktop.Resume) });
    if (canRefresh(item)) {
      entries.push({
        icon: KeyRound,
        label: t(item.recovery === Recovery.RecoveryRestartRequired ? "row.recover" : "row.reauth"),
        onSelect: () => openDialog({ kind: "reauth", id }),
      });
    }
    if (status === StatusCompleted && !missing) {
      entries.push({ icon: SquareArrowOutUpRight, label: t("row.open"), onSelect: run(() => Desktop.Open(id)) });
      if (canConvert && /\.ts$/i.test(item.destination) && converting !== id) {
        entries.push({
          icon: Film,
          label: t("row.convert"),
          onSelect: () => {
            setConverting(id);
            Desktop.ConvertToMP4(id)
              .then((out) => notify({ kind: "ok", text: t("toast.saved", { name: baseName(out) }) }))
              .catch(fail)
              .finally(() => setConverting(null));
          },
        });
      }
    }
    if (item.destination && !missing?.folderMissing) entries.push({ icon: FolderOpen, label: t("row.reveal"), onSelect: run(() => Desktop.Reveal(id)) });
    entries.push({ icon: Trash2, label: t("row.delete"), onSelect: () => openDialog({ kind: "delete", id }), danger: true });
    return entries;
  }, [canConvert, change, converting, fail, missingFile, notify, openDialog, run, t]);

  const openTask = useCallback((item: Item) => {
    const missing = missingFile(item);
    if (missing) fail(missing.text);
    else run(() => item.status === StatusCompleted ? Desktop.Open(item.id) : Desktop.Reveal(item.id))();
  }, [fail, missingFile, run]);
  const openDetails = useCallback((id: string) => openDialog({ kind: "details", id }), [openDialog]);
  const openMenu = useCallback((id: string, anchor: MenuAnchor) => {
    setMenu((open) => open?.anchor.trigger === anchor.trigger && anchor.x === undefined ? null : { id, anchor });
  }, []);
  const closeMenu = useCallback(() => setMenu(null), []);
  const check = useCallback((id: string, on: boolean) => setChecked((previous) => {
    const next = new Set(previous);
    if (on) next.add(id);
    else next.delete(id);
    return next;
  }), []);
  const checkAll = () => setChecked(new Set(rows.map((item) => item.id)));
  const applyBulk = (action: TaskAction) => {
    if (action === TaskAction.TaskActionRemoveRecords) openDialog({ kind: "remove", items: selected });
    else void bulk.run(action, eligible(selected, action));
  };

  const between = (a: string, b: string) => {
    const [from, to] = [a, b].map((id) => rows.findIndex((item) => item.id === id)).sort((x, y) => x - y);
    return from < 0 ? [] : rows.slice(from, to + 1);
  };
  const moveTo = (target: number, extend: boolean) => {
    const index = Math.max(0, Math.min(rows.length - 1, target));
    const { id } = rows[index];
    if (extend) {
      // Only the row where a range ended can continue it. Escape, a click and a plain arrow key start a new one.
      const here = (rows[currentIndex] ?? rows[index]).id;
      const key = (items: Item[]) => items.map((item) => item.id + item.status).join();
      let { from, base } = range.current;
      if (!selected.length || range.current.to !== here) [from, base] = [here, none];
      // Once rows moved into or out of it, the range would add rows that the user never chose, or drop chosen ones.
      else if (key(between(from, here)) !== range.current.taken) [from, base] = [here, checked];
      const taken = between(from, id);
      setChecked(new Set([...base, ...taken.map((item) => item.id)]));
      range.current = { from, to: id, taken: key(taken), base };
    }
    if (index >= limit) setMounted(Math.ceil((index + 1) / step) * step);
    setCurrent(id);
    const row = document.getElementById(rowID(id));
    if (row) row.focus();
    else rowToFocus.current = { id, preventScroll: false }; // once it is mounted
  };

  useWindowKeys((event, target) => {
    if (!rows.length) return;
    const command = isMac ? event.metaKey : event.ctrlKey;
    if (command && event.key.toLowerCase() === "a") {
      event.preventDefault();
      checkAll();
      return;
    }
    if (event.key === "Escape" && selected.length) {
      event.preventDefault();
      setChecked(none);
      return;
    }
    const remove = event.key === "Delete" || (isMac && event.key === "Backspace" && event.metaKey);
    // A focused control keeps its native keys. A checkbox has no use for Delete.
    if (target?.closest("button, a, summary, input") && !(remove && target.matches(".row-check input"))) return;
    const page = Math.max(1, Math.floor((list.current?.clientHeight ?? 0) / rowHeight) - 2);
    const next = command ? undefined : {
      ArrowDown: currentIndex + 1,
      ArrowUp: currentIndex - 1,
      Home: 0,
      End: rows.length - 1,
      PageDown: currentIndex + page,
      PageUp: currentIndex - page,
    }[event.key];
    if (next !== undefined) {
      event.preventDefault();
      moveTo(next, event.shiftKey);
      return;
    }
    if (selected.length) {
      if (remove) applyBulk(TaskAction.TaskActionRemoveRecords);
      return;
    }
    const item = rows[currentIndex];
    if (!item) return;
    if (event.key === " ") {
      event.preventDefault();
      if (event.repeat) return; // the cursor may already be on the next row
      if (canResume(item)) change(item, Desktop.Resume)();
      else if (canPause(item)) change(item, Desktop.Pause)();
    } else if (remove) {
      openDialog({ kind: "delete", id: item.id });
    } else if (event.key === "Enter") {
      openTask(item);
    }
  });

  if (!loaded) return <Skeleton />;
  if (!rows.length) return <div className="list">{empty}</div>;

  const groupSizes: Record<string, number> = {};
  if (grouped) for (const { status } of rows) groupSizes[status] = (groupSizes[status] ?? 0) + 1;
  const children: ReactNode[] = [];
  let group = "";
  for (const item of shown) {
    if (grouped && item.status !== group) {
      group = item.status;
      children.push(
        <li key={`group ${group}`} className="group" role="presentation">
          <h2>{t(`status.${item.status}` as "status.queued")} <span>{groupSizes[group]}</span></h2>
        </li>,
      );
    }
    children.push(
      <Row
        key={item.id}
        queue={queue}
        item={item}
        warning={missingFile(item)?.text}
        current={current === item.id && !selected.length}
        checked={checked.has(item.id)}
        converting={converting === item.id}
        actions={actions}
        menuID={menuItem === item ? menuID : undefined}
        onCheck={check}
        onCurrent={setCurrent}
        onDetails={openDetails}
        onOpen={openTask}
        onMenu={openMenu}
      />,
    );
  }

  return (
    <div
      ref={list}
      className="list"
      onMouseDown={(event) => {
        range.current.to = "";
        if (event.target === event.currentTarget) setCurrent(null);
      }}
    >
      <div className={`list-head ${selected.length ? "selecting" : ""}`}>
        <label className="row-check">
          <input
            type="checkbox"
            ref={selectAll}
            checked={selected.length === rows.length}
            aria-label={t(more ? "bulk.selectMatching" : "bulk.selectAll")}
            onChange={(event) => event.target.checked ? checkAll() : setChecked(none)}
          />
        </label>
        <span className="picked" role="status">
          {bulk.busy ? t("bulk.working") : selected.length > 0 && t("bulk.selected", { n: selected.length })}
        </span>
        {selected.length > 0 ? (
          <div ref={bulkBar} className="bulk-bar" role="group" aria-label={t("bulk.group")}>
            {bulkActions.map(({ action, label, icon: Icon }) => {
              const count = eligible(selected, action).length;
              const disabled = bulk.busy || count === 0;
              return (
                <button key={action} className="small ghost" aria-disabled={disabled || undefined} onClick={() => !disabled && applyBulk(action)}>
                  <Icon size={14} aria-hidden="true" />
                  {count === selected.length ? t(label) : t("bulk.actionCount", { action: t(label), n: count })}
                </button>
              );
            })}
            <button
              className="small ghost"
              onClick={() => {
                selectAll.current?.focus();
                setChecked(none);
              }}
            >
              {t("bulk.clear")}
            </button>
          </div>
        ) : (
          <>
            <span aria-hidden="true">{t("col.file")}</span>
            <span aria-hidden="true">{t("col.progress")}</span>
            <span className="wide num" aria-hidden="true">{t("col.speed")}</span>
            <span className="wide num" aria-hidden="true">{t("col.time")}</span>
            <span className="wide num" aria-hidden="true">{t("col.size")}</span>
          </>
        )}
      </div>
      <ul className="task-rows" role="list" aria-label={title}>{children}</ul>
      {more && <div ref={sentinel} />}
      {menu && menuItem && (
        <Menu
          id={menuID}
          label={t("row.actionsFor", { name: taskName(menuItem) })}
          anchor={menu.anchor}
          entries={[{ icon: Info, label: t("details.title"), onSelect: () => openDetails(menuItem.id) }, ...actions(menuItem)]}
          onClose={closeMenu}
        />
      )}
    </div>
  );
}

const Row = memo(function Row({ queue, item: listed, warning, current, checked, converting, actions, menuID, onCheck, onCurrent, onDetails, onOpen, onMenu }: {
  queue: QueueStore;
  item: Item;
  warning?: string;
  current: boolean;
  checked: boolean;
  converting: boolean;
  actions: (item: Item) => MenuEntry[];
  menuID?: string;
  onCheck: (id: string, on: boolean) => void;
  onCurrent: (id: string) => void;
  onDetails: (id: string) => void;
  onOpen: (item: Item) => void;
  onMenu: (id: string, anchor: MenuAnchor) => void;
}) {
  const { item, bps } = useQueueRow(queue, listed);
  const { t, lang } = useI18n();
  const { ref } = useFocusFallback<HTMLLIElement>();
  const { id, status } = item;
  const name = taskName(item);
  const nameID = `${rowID(id)}-name`;
  const Icon = kindIcon[fileKind(name)];
  const running = status === StatusRunning;
  const known = item.total > 0;
  const percent = known ? Math.min(100, (item.completed / item.total) * 100) : undefined;
  const showBar = running || (known && (status === StatusPaused || (status !== StatusCompleted && item.completed > 0)));
  const time = timeText(item, bps, t, lang);
  // Progress changes the live item, not the listed one, and the actions do not depend on it.
  const quick = useMemo(() => actions(listed).filter((entry) => !entry.danger).slice(0, 2), [actions, listed]);
  return (
    <li
      ref={ref}
      id={rowID(id)}
      className={`row ${current || checked ? "on" : ""}`}
      aria-current={current || undefined}
      tabIndex={-1}
      onFocus={() => onCurrent(id)}
      onMouseDown={(event) => {
        if (!(event.target as Element).closest("button, label")) event.currentTarget.focus({ preventScroll: true });
      }}
      onDoubleClick={(event) => {
        if (!(event.target as Element).closest("button, label")) onOpen(item);
      }}
      onContextMenu={(event) => {
        event.preventDefault();
        onMenu(id, { trigger: event.currentTarget, x: event.clientX, y: event.clientY });
      }}
    >
      <label className="row-check">
        <input type="checkbox" checked={checked} aria-label={t("bulk.selectTask", { name })} onChange={(event) => onCheck(id, event.target.checked)} />
      </label>
      <div className="row-file">
        <Icon size={16} strokeWidth={1.75} aria-hidden="true" />
        <div className="row-text">
          <div className="row-title">
            <span className="name" id={nameID} title={name}>{name}</span>
            {!!item.priority && <span className="priority">{t(item.priority > 0 ? "row.priorityHigh" : "row.priorityLow")}</span>}
          </div>
          <Note item={item} bps={bps} time={time} warning={warning} converting={converting} />
        </div>
      </div>
      <div className="row-progress">
        {showBar && <progress className={running ? "running" : ""} aria-labelledby={nameID} max={100} value={percent} />}
        {showBar && known && <span className="num">{Math.floor(percent!)}%</span>}
      </div>
      <span className="wide num">{running && speed(bps)}</span>
      <span className="wide num quiet">{time}</span>
      <span className="wide num quiet">{known && bytes(item.total)}</span>
      <div className="row-actions">
        {quick.map((entry, i) => (
          <button key={i} className={`icon ghost ${i ? "wide" : ""}`} title={entry.label} aria-label={t("row.actionFor", { action: entry.label, name })} onClick={entry.onSelect}>
            <entry.icon size={16} />
          </button>
        ))}
        <button className="icon ghost wide" title={t("details.title")} aria-label={t("details.for", { name })} onClick={() => onDetails(id)}>
          <Info size={16} />
        </button>
        <button
          className="icon ghost"
          title={t("header.more")}
          aria-label={t("row.actionsFor", { name })}
          aria-haspopup="menu"
          aria-expanded={!!menuID}
          aria-controls={menuID}
          onClick={(event) => onMenu(id, { trigger: event.currentTarget })}
        >
          <Ellipsis size={16} />
        </button>
      </div>
    </li>
  );
});

/** Note is the line under a file name. It states the status once in words, then the facts. A
 * narrow list has no columns for speed, time and size, so the line carries them there. */
function Note({ item, bps, time, warning, converting }: { item: Item; bps: number; time: string; warning?: string; converting: boolean }) {
  const { t } = useI18n();
  const { status } = item;
  if (status === StatusFailed) {
    return (
      <div className="note danger-text">
        <CircleAlert size={12} aria-hidden="true" />
        <span className="sr-only">{taskStatus(item, t)}</span>
        <span>{failureTitle(item, t)}</span>
      </div>
    );
  }
  if (awaitsRetry(item)) {
    const reason = retryReason(item, t);
    return (
      <div className="note">
        <RetryCountdown at={item.retryAt!}><span>{taskStatus(item, t)}</span></RetryCountdown>
        {reason && <span>{reason}</span>}
      </div>
    );
  }
  const done = status === StatusCompleted;
  const amount = status === StatusQueued && !item.completed ? item.total > 0 && bytes(item.total) : progressText(item, t);
  return (
    <div className="note">
      <span>{converting ? t("row.converting") : taskStatus(item, t)}</span>
      {warning && <span className="warn-text">{warning}</span>}
      {done ? item.total > 0 && <span className="narrow">{bytes(item.total)}</span> : amount && <span>{amount}</span>}
      {bps > 0 && <span className="narrow">{speed(bps)}</span>}
      {time && <span className="narrow">{time}</span>}
    </div>
  );
}

/** timeText is the time left while a download runs, and when it finished afterwards. */
function timeText(item: Item, bps: number, t: T, lang: string): string {
  if (item.status === StatusCompleted) return dateText(item.updatedAt, "short", lang);
  if (item.status !== StatusRunning || !(item.total > 0)) return "";
  const left = eta(item.total - item.completed, bps, t);
  return left && t("row.left", { t: left });
}

function Skeleton() {
  const { t } = useI18n();
  return (
    <div className="list" aria-busy="true">
      <span className="sr-only" role="status">{t("common.loading")}</span>
      <div className="skeleton" aria-hidden="true">
        {Array.from({ length: 6 }, (_, i) => <div key={i} className="row"><span /><span /><span /></div>)}
      </div>
    </div>
  );
}

export function EmptyList({ total, query, onAdd, onClearSearch }: { total: number; query: string; onAdd: () => void; onClearSearch: () => void }) {
  const { t } = useI18n();
  if (query.trim() && total > 0) {
    return (
      <div className="empty">
        <h2>{t("empty.search", { q: query })}</h2>
        <button onClick={onClearSearch}>{t("search.clear")}</button>
      </div>
    );
  }
  if (total > 0) return <div className="empty"><h2>{t("empty.filtered")}</h2></div>;
  return (
    <div className="empty">
      <h2>{t("empty.title")}</h2>
      <p>{t("empty.body")}</p>
      <button className="primary" onClick={onAdd}>
        <Plus size={16} />
        {t("app.newDownload")}
      </button>
    </div>
  );
}

/** ServiceDown replaces the list when there is no service that could know the queue. */
export function ServiceDown({ error }: { error: string }) {
  const { t } = useI18n();
  return (
    <div className="list">
      <div className="empty" role="alert">
        <h2>{t("service.title")}</h2>
        <p>{t("service.body")}</p>
        <div className="service-error">
          <span className="selectable">{error}</span>
          <CopyButton text={error} label={t("service.copy")} />
        </div>
      </div>
    </div>
  );
}
