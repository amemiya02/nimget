import { useCallback, useEffect, useState } from "react";
import { Desktop, Item, Status, type MissingDownloadFile } from "./api";

const checkIntervalMs = 5000;

type MissingMap = Partial<Record<string, MissingDownloadFile>>;

function sameMissingMap(a: MissingMap, b: MissingMap): boolean {
  const keysA = Object.keys(a);
  const keysB = Object.keys(b);
  if (keysA.length !== keysB.length) return false;
  for (const key of keysA) {
    const va = a[key];
    const vb = b[key];
    if (!va || !vb || va.destination !== vb.destination || va.folderMissing !== vb.folderMissing) {
      return false;
    }
  }
  return true;
}

export function useDownloadFiles(rows: Item[], details?: Item) {
  const [missing, setMissing] = useState<MissingMap>({});
  const ids = rows.filter((item) => item.status === Status.StatusCompleted).map((item) => item.id);
  if (details?.status === Status.StatusCompleted && !ids.includes(details.id)) ids.push(details.id);
  // Progress events can replace the queue without changing which files to check.
  const scope = JSON.stringify(ids);

  useEffect(() => {
    const taskIDs: string[] = JSON.parse(scope);
    if (!taskIDs.length) {
      setMissing((prev) => (Object.keys(prev).length === 0 ? prev : {}));
      return;
    }
    let disposed = false;
    let request: ReturnType<typeof Desktop.MissingDownloadFiles> | undefined;

    const refresh = async () => {
      if (document.hidden || request) return;
      request = Desktop.MissingDownloadFiles(taskIDs);
      try {
        const result = await request;
        if (!disposed) {
          setMissing((prev) => (sameMissingMap(prev, result) ? prev : result));
        }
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
    if (item.status === Status.StatusCompleted && file?.destination === item.destination) return file;
  }, [missing]);
}
