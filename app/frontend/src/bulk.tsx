import { useState } from "react";
import { Desktop, Item, Status, TaskAction, message } from "./api";
import { canPause, canResume, canRetry, taskName } from "./format";
import { useI18n } from "./i18n";
import type { Notify } from "./Notices";
import { Modal } from "./ui";
import type { QueueStore } from "./useQueue";

const { TaskActionPause, TaskActionResume, TaskActionRetry, TaskActionRemoveRecords, TaskActionRemoveFiles } = TaskAction;

const applies: Partial<Record<TaskAction, (item: Item) => boolean>> = {
  [TaskActionPause]: canPause,
  [TaskActionResume]: canResume,
  [TaskActionRetry]: canRetry,
};

/** eligible returns the tasks an action can change. Every task can be removed. */
export function eligible(items: Item[], action: TaskAction): Item[] {
  return items.filter(applies[action] ?? (() => true));
}

type Problem = { item: Item; status: "failed" | "cleanup" | "skipped" | "unknown"; reason?: string };
export type BulkReport = { error?: string; problems: Problem[] };
export type BulkActions = ReturnType<typeof useBulkActions>;

/** useBulkActions applies one action to many tasks and reports the result as a notice. */
export function useBulkActions(reload: () => Promise<void>, notify: Notify, showReport: (report: BulkReport) => void) {
  const { t, lang } = useI18n();
  const [busy, setBusy] = useState(false);

  const run = async (action: TaskAction, items: Item[], skipped: Item[] = []) => {
    if (busy || !items.length) return;
    setBusy(true);
    const problems: Problem[] = [];
    let error: string | undefined;
    let done = 0;
    try {
      const results = new Map((await Desktop.ApplyTaskAction(action, items.map((item) => item.id))).map((result) => [result.id, result]));
      for (const item of items) {
        const result = results.get(item.id);
        // The record is gone even when deleting its files failed.
        if (result && (!result.error || result.fileCleanupError)) done++;
        if (!result) problems.push({ item, status: "unknown" });
        else if (result.fileCleanupError) problems.push({ item, status: "cleanup", reason: t("bulk.cleanupReason", { error: result.fileCleanupError }) });
        else if (result.error) problems.push({ item, status: "failed", reason: result.error });
      }
    } catch (err) {
      error = message(err);
      problems.push(...items.map((item) => ({ item, status: "unknown" as const })));
    }
    problems.push(...skipped.map((item) => ({ item, status: "skipped" as const, reason: t("bulk.skippedReason") })));
    await reload();
    setBusy(false);

    const parts = done > 0 || !problems.length ? [t(`bulk.done.${action}` as "bulk.done.pause", { n: done })] : [];
    for (const status of ["failed", "cleanup", "skipped", "unknown"] as const) {
      const n = problems.filter((problem) => problem.status === status).length;
      if (n) parts.push(t(`bulk.count.${status}`, { n }));
    }
    notify({
      kind: problems.length ? "error" : "ok",
      text: parts.join(lang === "en" ? ", " : "，"),
      action: problems.length ? { label: t("bulk.details"), opensDialog: true, run: () => showReport({ error, problems }) } : undefined,
    });
  };
  return { busy, run };
}

export function BulkReportDialog({ report, onClose }: { report: BulkReport; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <Modal title={t("bulk.results")} onClose={onClose}>
      {report.error && <p className="danger-text selectable">{report.error}</p>}
      <ul className="problems">
        {report.problems.map(({ item, status, reason }) => (
          <li key={item.id}>
            <strong>{taskName(item)}</strong>
            <span className="danger-text">{t(`bulk.${status}`)}</span>
            {reason && <p className="selectable">{reason}</p>}
            <p className="path">{item.destination || item.directory}</p>
          </li>
        ))}
      </ul>
    </Modal>
  );
}

export function RemoveDialog({ items, queue, bulk, onClose }: { items: Item[]; queue: QueueStore; bulk: BulkActions; onClose: () => void }) {
  const { t } = useI18n();
  // A download that finished after the dialog opened is a file the user has not seen yet, so it stays.
  const removable = items.filter((item) => {
    const live = queue.getItem(item.id);
    return live && (item.status === Status.StatusCompleted || live.status !== Status.StatusCompleted);
  });
  const blocked = bulk.busy || !removable.length;
  const remove = (action: TaskAction) => {
    onClose();
    void bulk.run(action, removable, items.filter((item) => !removable.includes(item)));
  };
  return (
    <Modal
      title={t("bulk.confirm")}
      onClose={onClose}
      footer={
        <>
          <button data-initial-focus onClick={onClose}>{t("common.cancel")}</button>
          <button onClick={() => remove(TaskActionRemoveRecords)} disabled={blocked}>{t("bulk.records")}</button>
          <button className="danger" onClick={() => remove(TaskActionRemoveFiles)} disabled={blocked}>{t("bulk.files")}</button>
        </>
      }
    >
      <p>{t("bulk.confirmCount", { n: removable.length, total: items.length })}</p>
      {removable.length < items.length && <p>{t("bulk.confirmLeftOut")}</p>}
      {bulk.busy && <p role="status">{t("bulk.confirmBusy")}</p>}
      <p className="muted">{t("bulk.confirmHelp")}</p>
    </Modal>
  );
}
