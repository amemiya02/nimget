import type { Ref } from "react";
import { ArrowDownToLine, CircleAlert, CircleCheck, Layers, Moon, Pause, Plus, Power, Settings, X, type LucideIcon } from "lucide-react";
import { eta, speed } from "./format";
import { useI18n } from "./i18n";
import { Status } from "./api";
import { isMac } from "./theme";
import { useFocusFallback } from "./ui";
import { useQueueSpeed, type QueueFilter, type QueueStore, type QueueStructure } from "./useQueue";

const filters: { id: QueueFilter; icon: LucideIcon }[] = [
  { id: "all", icon: Layers },
  { id: "active", icon: ArrowDownToLine },
  { id: "paused", icon: Pause },
  { id: "completed", icon: CircleCheck },
  { id: "failed", icon: CircleAlert },
];

export default function Sidebar({ queue, structure, filter, onFilter, disabled, onAdd, addButton, whenDone, onCancelWhenDone, onSettings }: {
  queue: QueueStore;
  structure: QueueStructure;
  filter: QueueFilter;
  onFilter: (filter: QueueFilter) => void;
  disabled: boolean;
  onAdd: () => void;
  addButton: Ref<HTMLButtonElement>;
  whenDone: string;
  onCancelWhenDone: () => void;
  onSettings: () => void;
}) {
  const { t } = useI18n();
  const command = isMac ? "⌘" : "Ctrl+";
  return (
    <aside className="sidebar">
      <div className="brand drag">
        <img src="/nimget.png" alt="" />
        NimGet
      </div>
      <button ref={addButton} className="primary" disabled={disabled} onClick={onAdd} title={`${t("app.newDownload")} (${command}N)`}>
        <Plus size={16} />
        {t("app.newDownload")}
      </button>
      <nav className="nav">
        {filters.map(({ id, icon: Icon }) => (
          <button key={id} className="nav-item" aria-current={filter === id || undefined} onClick={() => onFilter(id)}>
            <Icon size={16} />
            <span className="grow">{t(`nav.${id}`)}</span>
            {structure.counts[id] > 0 && <span className={`count ${id}`}>{structure.counts[id]}</span>}
          </button>
        ))}
      </nav>
      {structure.loaded && <Speed queue={queue} structure={structure} />}
      {whenDone && <Armed action={whenDone} onCancel={onCancelWhenDone} />}
      <button className="nav-item" onClick={onSettings} title={`${t("nav.settings")} (${command},)`}>
        <Settings size={16} />
        {t("nav.settings")}
      </button>
    </aside>
  );
}

/** Armed says what the computer does when the queue finishes, and takes it back. */
function Armed({ action, onCancel }: { action: string; onCancel: () => void }) {
  const { t } = useI18n();
  const { ref } = useFocusFallback<HTMLDivElement>();
  const Icon = action === "sleep" ? Moon : Power;
  return (
    <div ref={ref} className="when-done" role="status">
      <Icon size={14} aria-hidden="true" />
      <span className="grow">{t(`whenDone.armed.${action}` as "whenDone.armed.sleep")}</span>
      <button className="icon ghost small" aria-label={t("common.cancel")} title={t("common.cancel")} onClick={onCancel}><X size={14} /></button>
    </div>
  );
}

/** Speed is the total download speed. A low window hides all but the figure and the time left. */
function Speed({ queue, structure }: { queue: QueueStore; structure: QueueStructure }) {
  const { t } = useI18n();
  const { bps, history } = useQueueSpeed(queue);
  // Running tasks come first in display order.
  const running = structure.tasks.slice(0, structure.counts.active).filter((task) => task.item.status === Status.StatusRunning);
  const queued = structure.counts.active - running.length;
  if (!running.length) {
    return (
      <div className="speed">
        <strong>{t("speed.idle")}</strong>
        <span className="hint">{queued > 0 ? t("speed.queued", { n: queued }) : t("speed.none")}</span>
      </div>
    );
  }
  // Everything is done when the slowest download is; that needs every size and rate.
  const seconds = Math.max(...running.map(({ item: { id } }) => {
    const item = queue.getItem(id);
    return item && item.total > 0 ? (item.total - item.completed) / queue.getRate(id) : Infinity;
  }));
  const left = Number.isFinite(seconds) && eta(seconds, 1, t);
  const [value, unit] = speed(bps).split(" ");
  return (
    <div className="speed">
      <span className="speed-tasks">
        {t("speed.downloading", { n: running.length })}
        {queued > 0 && <span>{t("speed.queued", { n: queued })}</span>}
      </span>
      {bps > 0 ? <strong className="speed-value">{value} <small>{unit}</small></strong> : <strong>{t("speed.connecting")}</strong>}
      {history.some((v) => v > 0) && <Sparkline values={history} />}
      {left && <span className="hint">{t("row.left", { t: left })}</span>}
    </div>
  );
}

/** Sparkline draws the total speed over the last minute, with now at the right edge. */
function Sparkline({ values }: { values: number[] }) {
  const start = Math.max(0, values.findIndex((v) => v > 0) - 1); // nothing ran before this
  const peak = Math.max(...values);
  const span = Math.max(20, values.length - 1 - start); // seconds; a fresh start is not a spike at the edge
  const x = (i: number) => 100 - ((values.length - 1 - i) / span) * 100;
  const line = values.slice(start).map((v, i) => `${x(start + i)},${31 - (v / peak) * 30}`).join(" ");
  return (
    <svg className="sparkline" viewBox="0 0 100 32" preserveAspectRatio="none" aria-hidden="true">
      <polygon points={`${x(start)},32 ${line} 100,32`} />
      <polyline points={line} />
    </svg>
  );
}
