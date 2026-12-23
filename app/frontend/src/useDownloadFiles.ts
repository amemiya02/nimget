import { useCallback, useEffect, useRef, useState } from "react";
import { Desktop, Item, Status, type MissingDownloadFile } from "./api";
import { useI18n } from "./i18n";

const checkIntervalMs = 5000;
// Scrolling changes the scope many times a second. A check waits for a pause in that, but not forever.
const settleMs = 150;
const maxWaitMs = 1000;

type MissingMap = Partial<Record<string, MissingDownloadFile>>;

/** useDownloadFiles polls which completed downloads lost their file, and returns the warning for one. */
export function useDownloadFiles(items: Item[]) {
  const { t } = useI18n();
  const [missing, setMissing] = useState<MissingMap>({});
  // Progress events can replace the queue without changing which files to check.
  const scope = JSON.stringify(items.filter((item) => item.status === Status.StatusCompleted).map((item) => item.id));

  const latest = useRef(scope);
  latest.current = scope;
  const recheck = useRef(() => {});

  useEffect(() => {
    let disposed = false;
    let request: ReturnType<typeof Desktop.MissingDownloadFiles> | undefined;
    let timer = 0;
    let due = 0; // when a changed scope is checked at the latest

    const check = async () => {
      if (document.hidden || request) return;
      due = 0;
      const asked = latest.current;
      let result: MissingMap = {};
      try {
        if (asked !== "[]") result = await (request = Desktop.MissingDownloadFiles(JSON.parse(asked)));
        // The same answer keeps its identity, so that the rows do not render again.
        if (!disposed) setMissing((prev) => JSON.stringify(prev) === JSON.stringify(result) ? prev : result);
      } catch {
        // Keep the last result if the check fails and try again on the next refresh.
      } finally {
        request = undefined;
      }
      if (!disposed && latest.current !== asked) recheck.current();
    };
    // An answer still counts when other rows came meanwhile, or a slow disk would never get to give one.
    recheck.current = () => {
      due ||= performance.now() + maxWaitMs;
      window.clearTimeout(timer);
      timer = window.setTimeout(check, Math.min(settleMs, due - performance.now()));
    };

    const interval = window.setInterval(check, checkIntervalMs);
    window.addEventListener("focus", check);
    document.addEventListener("visibilitychange", check);
    return () => {
      disposed = true;
      request?.cancel();
      window.clearTimeout(timer);
      window.clearInterval(interval);
      window.removeEventListener("focus", check);
      document.removeEventListener("visibilitychange", check);
    };
  }, []);
  useEffect(() => recheck.current(), [scope]);

  return useCallback((item: Item) => {
    const file = missing[item.id];
    if (!file || item.status !== Status.StatusCompleted || file.destination !== item.destination) return;
    return { folderMissing: file.folderMissing, text: t(file.folderMissing ? "row.folderMissing" : "row.fileMissing") };
  }, [missing, t]);
}
