import { useLayoutEffect, useRef, useState } from "react";
import { Browser } from "@wailsio/runtime";
import { Desktop, type State } from "./api";
import { useI18n } from "./i18n";

type Release = State["update"];
type Check = { status: "idle" | "checking" | "failed" } | { status: "checked"; release: Release };

export function ReleaseActions({ release, busy, onDownload }: { release: NonNullable<Release>; busy: boolean; onDownload: () => void }) {
  const { t } = useI18n();
  return (
    <div className="release-actions">
      <button type="button" className="small" onClick={() => Browser.OpenURL(release.url)}>{t("banner.releaseNotes")}</button>
      {release.package && (
        <button type="button" className="primary small" disabled={busy} onClick={onDownload}>
          {t(busy ? "update.queuing" : "update.download")}
        </button>
      )}
    </div>
  );
}

/** UpdateControls is the update check in the settings. */
export default function UpdateControls({ state, queuing, onDownload }: {
  state: State;
  queuing: boolean;
  onDownload: (version: string) => Promise<void>;
}) {
  const { t } = useI18n();
  const checkButton = useRef<HTMLButtonElement>(null);
  const [check, setCheck] = useState<Check>({ status: "idle" });
  const [queued, setQueued] = useState(false);
  const [downloadFailed, setDownloadFailed] = useState(false);
  useLayoutEffect(() => {
    if (queued && document.activeElement === document.body) checkButton.current?.focus(); // the download button went away
  }, [queued]);
  const checking = check.status === "checking";
  const release = check.status === "checked" ? check.release : state.update;

  async function checkNow() {
    if (checking) return;
    setQueued(false);
    setDownloadFailed(false);
    setCheck({ status: "checking" });
    try {
      const { update } = await Desktop.CheckForUpdate();
      setCheck({ status: "checked", release: update });
    } catch {
      setCheck({ status: "failed" });
    }
  }

  async function download(version: string) {
    setDownloadFailed(false);
    try {
      await onDownload(version);
      setQueued(true);
    } catch {
      setDownloadFailed(true);
    }
  }

  return (
    <>
      <div className="set-row">
        <div className="set-text">
          <span className="set-label">{t("update.title")}</span>
          {checking && <span className="hint">{t("update.checking")}</span>}
          <span className="hint" role="status">
            {checking ? "" :
              queued ? t("update.queued") :
              release ? t("banner.update", { version: release.version }) :
              check.status === "checked" ? t("update.current") :
              !state.canCheckUpdates ? t("update.releaseBuilds") : ""}
          </span>
          {check.status === "failed" && <span className="form-error" role="alert">{t("update.checkFailed")}</span>}
          {downloadFailed && <span className="form-error" role="alert">{t("update.downloadFailed")}</span>}
        </div>
        <button ref={checkButton} type="button" disabled={!state.canCheckUpdates} aria-disabled={checking || undefined} onClick={() => void checkNow()}>
          {t("update.checkNow")}
        </button>
      </div>
      {release && !checking && !queued && (
        <div className="settings-release">
          {!release.package && <p className="hint">{t("update.noPackage")}</p>}
          <ReleaseActions release={release} busy={queuing} onDownload={() => void download(release.version)} />
        </div>
      )}
    </>
  );
}
