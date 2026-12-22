import { useId, useState, type FormEvent } from "react";
import type { AddPrefill } from "./AddDialog";
import { Desktop, Item, Recovery, Status, message } from "./api";
import type { BulkReport } from "./bulk";
import { canPause, canRefresh, canRestart, taskName } from "./format";
import { useI18n } from "./i18n";
import { Modal } from "./ui";

/** Dialog is the one dialog the user has open. A task dialog closes when its task is gone. */
export type Dialog =
  | { kind: "add"; prefill: AddPrefill }
  | { kind: "settings" | "backup" }
  | { kind: "details" | "delete" | "reauth"; id: string }
  | { kind: "remove"; items: Item[] }
  | { kind: "report"; report: BulkReport };

export function DeleteDialog({ item, onClose, onError }: { item: Item; onClose: () => void; onError: (e: unknown) => void }) {
  const { t } = useI18n();
  // The download can finish while the dialog is open. Consent to delete the partial data is not
  // consent to delete the finished file.
  const label = item.status === Status.StatusCompleted ? "delete.file" : "delete.partial";
  const [agreed, setAgreed] = useState("");
  const files = agreed === label;
  const [busy, setBusy] = useState(false);
  const confirm = async () => {
    setBusy(true);
    try {
      await Desktop.Delete(item.id, files); // stops a running transfer first
    } catch (err) {
      onError(err);
    }
    onClose();
  };
  return (
    <Modal
      size="small"
      title={t("delete.title")}
      onClose={onClose}
      footer={
        <>
          <button onClick={onClose} data-initial-focus>{t("common.cancel")}</button>
          <button className="danger" disabled={busy} onClick={confirm}>{t("delete.confirm")}</button>
        </>
      }
    >
      <p className="filename">{taskName(item)}</p>
      <label className="check">
        <input type="checkbox" checked={files} onChange={(e) => setAgreed(e.target.checked ? label : "")} />
        {t(label)}
      </label>
    </Modal>
  );
}

export function ReauthDialog({ item, onClose }: { item: Item; onClose: () => void }) {
  const { t } = useI18n();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const id = useId();
  const restartable = canRestart(item);
  const over = canRefresh(item) ? "" : t(canPause(item) ? "reauth.active" : "reauth.completed"); // while the dialog was open

  const run = async (action: () => Promise<void>) => {
    setBusy(true);
    setError("");
    try {
      await action();
      onClose();
    } catch (err) {
      setError(message(err));
      setBusy(false);
    }
  };

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    void run(() => Desktop.Reauthenticate(item.id, text));
  };

  return (
    <Modal
      title={t("reauth.title")}
      onClose={onClose}
      footer={
        <>
          <button type="button" onClick={onClose}>{t("common.cancel")}</button>
          {restartable && (
            <button type="button" className="danger" disabled={busy} onClick={() => void run(() => Desktop.Restart(item.id))}>
              {t("reauth.restart")}
            </button>
          )}
          <button type="submit" form={id + "-form"} className="primary" disabled={busy || !!over}>{t("reauth.submit")}</button>
        </>
      }
    >
      {restartable && <p>{t(item.recovery === Recovery.RecoveryRestartRequired ? "reauth.restartBody" : "reauth.restartPage")}</p>}
      <p id={id + "-help"} className="muted">{t("reauth.body", { name: taskName(item) })}</p>
      <form id={id + "-form"} method="post" onSubmit={submit}>
        <label className="field" htmlFor={id}>
          <span className="field-label">{t("reauth.source")}</span>
          <textarea
            id={id}
            name="source"
            className="mono"
            rows={5}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              setError("");
            }}
            aria-describedby={id + "-help"}
            data-initial-focus
            required
            spellCheck={false}
            autoCorrect="off"
            autoCapitalize="none"
          />
        </label>
        <p className="form-error" role="status">{(!busy && over) || error}</p>
      </form>
    </Modal>
  );
}

export function CountdownDialog({ action, left, onCancel }: { action: string; left: number; onCancel: () => void }) {
  const { t } = useI18n();
  return (
    <Modal
      size="small"
      title={t("countdown.title")}
      onClose={onCancel}
      footer={<button className="primary" onClick={onCancel} data-initial-focus>{t("common.cancel")}</button>}
    >
      <p>{t(action === "shutdown" ? "countdown.shutdown" : "countdown.sleep", { n: left })}</p>
    </Modal>
  );
}
