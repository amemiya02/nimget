import { useCallback, useEffect, useState } from "react";
import { Desktop, Item, Status, type MissingDownloadFile } from "./api";
import { useI18n } from "./i18n";

const checkIntervalMs = 5000;

type MissingMap = Partial<Record<string, MissingDownloadFile>>;

/** useDownloadFiles polls which completed downloads lost their file, and returns the warning for one. */
export function useDownloadFiles(items: Item[]) {
  const { t } = useI18n();
  const [missing, setMissing] = useState<MissingMap>({});
  // Progress events can replace the queue without changing which files to check.
  const scope = JSON.stringify(items.filter((item) => item.status === Status.StatusCompleted).map((item) => item.id));

  useEffect(() => {
    const taskIDs: string[] = JSON.parse(scope);
    // The same answer keeps its identity, so that the rows do not render again.
    const update = (next: MissingMap) => setMissing((prev) => JSON.stringify(prev) === JSON.stringify(next) ? prev : next);
    if (!taskIDs.length) {
      update({});
      return;
    }
    let disposed = false;
    let request: ReturnType<typeof Desktop.MissingDownloadFiles> | undefined;

    const refresh = async () => {
      if (document.hidden || request) return;
      request = Desktop.MissingDownloadFiles(taskIDs);
      try {
        const result = await request;
        if (!disposed) update(result);
      } catch {
        // Keep the last result if the check fails and try again on the next refresh.
      } finally {
        request = undefined;
      }
    };

    void refresh();
    const timer = window.setInterval(refresh, checkIntervalMs);
    window.addEventListener("focus", refresh);
    document.addEventListener("visibilitychange", refresh);
    return () => {
      disposed = true;
      request?.cancel();
      window.clearInterval(timer);
      window.removeEventListener("focus", refresh);
      document.removeEventListener("visibilitychange", refresh);
    };
  }, [scope]);

  return useCallback((item: Item) => {
    const file = missing[item.id];
    if (!file || item.status !== Status.StatusCompleted || file.destination !== item.destination) return;
    return { folderMissing: file.folderMissing, text: t(file.folderMissing ? "row.folderMissing" : "row.fileMissing") };
  }, [missing, t]);
}
