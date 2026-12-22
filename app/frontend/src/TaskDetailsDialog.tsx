import { useId, useState, type FormEvent } from "react";
import { Desktop, Failure, Item, Patch, Phase, Recovery, SourceKind, Status, message } from "./api";
import { awaitsRetry, bytes, canRefresh, canRetry, dateText, displayURL, parseOptionalConnections, parseSpeed, progressText, speed, speedText, taskName, taskStatus } from "./format";
import { useI18n } from "./i18n";
import { failureTitle, retryReason, taskFailure } from "./taskFailure";
import { CopyButton, InputField, Modal, RetryCountdown } from "./ui";
import { useDownloadFiles } from "./useDownloadFiles";
import { useQueueRow, type QueueStore } from "./useQueue";

export default function TaskDetailsDialog({ queue, item: listed, onClose, onRecover }: {
  queue: QueueStore;
  item: Item;
  onClose: () => void;
  onRecover: () => void;
}) {
  const { item, bps } = useQueueRow(queue, listed);
  const missing = useDownloadFiles([item])(item);
  const { t, lang } = useI18n();
  const id = useId();
  const [priority, setPriority] = useState(item.priority);
  const [connections, setConnections] = useState(item.connections ? String(item.connections) : "");
  const [limit, setLimit] = useState(speedText(item.speedLimit ?? 0));
  const [directConsent, setDirectConsent] = useState<boolean>();
  const [changed, setChanged] = useState({ priority: false, connections: false, speedLimit: false });
  const [invalid, setInvalid] = useState<"connections" | "speedLimit" | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const failure = taskFailure(item);
  const waiting = awaitsRetry(item);
  const restartRequired = item.recovery === Recovery.RecoveryRestartRequired;
  const failed = item.status === Status.StatusFailed;
  const completed = item.status === Status.StatusCompleted;
  const magnet = item.sourceKind === SourceKind.SourceMagnet;
  const showDirectConsent = magnet && !completed && !item.duplicateOf;
  const consentChanged = showDirectConsent && directConsent !== undefined;

  const showError = (text: string, field: typeof invalid = null) => {
    setInvalid(field);
    setError(text);
  };

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const form = event.currentTarget;
    showError("");
    const patch = new Patch();
    if (changed.priority) patch.priority = priority;
    if (consentChanged) patch.directConnectionAllowed = directConsent;
    if (changed.connections) {
      const count = parseOptionalConnections(connections);
      if (count === null) {
        showError(t("details.connectionsError"), "connections");
        form.querySelector<HTMLInputElement>("[name=connections]")?.focus();
        return;
      }
      patch.connections = count;
    }
    if (changed.speedLimit) {
      const bps = parseSpeed(limit);
      if (bps === null) {
        showError(t("common.speedError"), "speedLimit");
        form.querySelector<HTMLInputElement>("[name=speedLimit]")?.focus();
        return;
      }
      patch.speedLimit = bps;
    }
    setBusy(true);
    try {
      await Desktop.Update(item.id, patch);
      onClose();
    } catch {
      showError(t("details.saveError"));
      setBusy(false);
    }
  };

  const retry = async () => {
    setBusy(true);
    showError("");
    try {
      await Desktop.Retry(item.id);
      onClose();
    } catch {
      showError(t("details.retryError"));
      setBusy(false);
    }
  };

  const optionField = (name: "connections" | "speedLimit", value: string, setValue: (value: string) => void) => ({
    id: `${id}-${name}`,
    name,
    value,
    disabled: busy,
    "aria-invalid": invalid === name,
    describedBy: invalid === name ? `${id}-help ${id}-error` : `${id}-help`,
    onChange: (event: React.ChangeEvent<HTMLInputElement>) => {
      setValue(event.target.value);
      setChanged({ ...changed, [name]: true });
      if (invalid === name) showError("");
    },
  });

  const source = displayURL(item.url);
  return (
    <Modal
      title={t("details.title")}
      onClose={() => !busy && onClose()}
      footer={
        <>
          <button type="button" disabled={busy} onClick={onClose}>{t("common.close")}</button>
          <button type="submit" className="primary" form={`${id}-form`} disabled={busy || !(consentChanged || Object.values(changed).some(Boolean))}>
            {t("common.save")}
          </button>
        </>
      }
    >
      <p className="filename" tabIndex={-1} data-initial-focus>{taskName(item)}</p>
      <dl className="facts">
        <dt>{t("details.status")}</dt>
        <dd>
          <div className="fact-status">
            <span>{taskStatus(item, t)}</span>
            {missing && <span className="warn-text">{missing.text}</span>}
            {(failed || restartRequired) && <span className="danger-text">{failureTitle(item, t)}</span>}
            {waiting && <RetryCountdown at={item.retryAt!} />}
            {waiting && retryReason(item, t) && <span>{retryReason(item, t)}</span>}
          </div>
          {(waiting ? failure : failed && !restartRequired) && <p className="muted">{t(`failure.help.${failure || "unknown"}`)}</p>}
          {!failed && !restartRequired && item.recovery === Recovery.RecoveryValidateSource && <p className="muted">{t("details.validating")}</p>}
          {(restartRequired || canRetry(item)) && (
            <div className="fact-actions">
              {(restartRequired || (canRefresh(item) && (failure === Failure.FailureAuthorization || failure === Failure.FailureWebPage))) &&
                <button type="button" className="small" disabled={busy} onClick={onRecover}>{t(restartRequired ? "row.recover" : "row.reauth")}</button>}
              {canRetry(item) && <button type="button" className="small" disabled={busy} onClick={() => void retry()}>{t(waiting ? "row.retryNow" : "row.retry")}</button>}
            </div>
          )}
        </dd>
        {source && (
          <>
            <dt>{t("details.source")}</dt>
            <dd className="fact-link">
              <span className="path">{source}</span>
              <CopyButton text={item.url} label={t("details.copySource")} />
            </dd>
          </>
        )}
        <dt>{t("details.destination")}</dt>
        <dd className="fact-link">
          <span className="path">{item.destination || item.directory}</span>
          {item.destination && !missing?.folderMissing && (
            <button type="button" className="small" onClick={() => Desktop.Reveal(item.id).catch((err) => showError(message(err)))}>{t("row.reveal")}</button>
          )}
        </dd>
        {item.total > 0 && <><dt>{t("details.size")}</dt><dd>{bytes(item.total)}</dd></>}
        {!completed && item.completed > 0 && (
          <>
            <dt>{t("details.progress")}</dt>
            <dd>{progressText(item, t)}{item.total > 0 && <span className="muted"> · {Math.floor((item.completed / item.total) * 100)}%</span>}</dd>
          </>
        )}
        {bps > 0 && <><dt>{t("details.speed")}</dt><dd>{speed(bps)}</dd></>}
        <dt>{t("details.added")}</dt>
        <dd>{dateText(item.createdAt, "full", lang)}</dd>
        {completed && <><dt>{t("details.finished")}</dt><dd>{dateText(item.updatedAt, "full", lang)}</dd></>}
      </dl>
      <form id={`${id}-form`} className="task-options" onSubmit={submit}>
        <div className="field-row">
          <div className="field">
            <label className="field-label" htmlFor={`${id}-priority`}>{t("add.priority")}</label>
            <select
              id={`${id}-priority`}
              name="priority"
              aria-describedby={`${id}-help`}
              value={priority}
              disabled={busy}
              onChange={(event) => {
                setPriority(Number(event.target.value));
                setChanged({ ...changed, priority: true });
              }}
            >
              <option value={1}>{t("priority.high")}</option>
              <option value={0}>{t("priority.normal")}</option>
              <option value={-1}>{t("priority.low")}</option>
            </select>
          </div>
          {!magnet && (
            <>
              <InputField {...optionField("connections", connections, setConnections)} label={t("add.connections")} inputMode="numeric" placeholder={t("add.default")} />
              <InputField {...optionField("speedLimit", limit, setLimit)} label={t("add.speedLimit")} placeholder={t("details.unlimited")} />
            </>
          )}
        </div>
        <p className="hint" id={`${id}-help`}>{t(magnet ? "details.priorityHint" : "details.optionsHint")}</p>
        {showDirectConsent && (
          <div className="field">
            <label className="check">
              <input
                name="directConnectionAllowed"
                type="checkbox"
                checked={directConsent ?? !!item.directConnectionAllowed}
                disabled={busy}
                aria-describedby={`${id}-direct-consent-hint`}
                onChange={(event) => setDirectConsent(event.target.checked)}
              />
              {t("details.directConsent")}
            </label>
            <span className="hint" id={`${id}-direct-consent-hint`}>
              {t(item.phase === Phase.PhaseProxyBlocked ? "details.directConsentBlocked" : "details.directConsentHint")}
            </span>
          </div>
        )}
        {error && <p className="form-error" id={`${id}-error`} role="alert">{error}</p>}
      </form>
    </Modal>
  );
}
