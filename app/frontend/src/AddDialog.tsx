import { useEffect, useId, useRef, useState } from "react";
import { Events } from "@wailsio/runtime";
import { ChevronRight, X } from "lucide-react";
import { Desktop, Request, message } from "./api";
import { baseName, joinPath, looksLikeCurl, looksLikeMagnet, looksLikeURL, parseOptionalConnections, parseSpeed } from "./format";
import { useI18n } from "./i18n";
import type { Notify } from "./Notices";
import { Field, InputField, Modal, Segmented } from "./ui";

export type AddPrefill = { text?: string };

/** Batch is a submitted list of links: how many were added, and which ones were refused and why. */
type Batch = { added: number; refused: { url: string; error: string }[] };

function originOf(url: string): string {
  try {
    const parsed = new URL(url);
    return parsed.protocol === "http:" || parsed.protocol === "https:" ? parsed.origin : "";
  } catch {
    return "";
  }
}

type Props = {
  prefill: AddPrefill | null;
  /** linkWaits is whether another link is to be added after this form is done. */
  linkWaits: boolean;
  defaultDirectory: string;
  notify: Notify;
  dismiss: (notice: number) => void;
  onClose: (keepDraft: boolean) => void;
  onReview: () => void;
  onStartNew: () => void;
};

/** AddDialog queues one download per URL line, or one from a cURL command. While it submits several links
 * and until all are added, closing it only hides it: prefill is null then. */
export default function AddDialog({ prefill, linkWaits, defaultDirectory, notify, dismiss, onClose, onReview, onStartNew }: Props) {
  const { t } = useI18n();
  const [text, setText] = useState(prefill?.text ?? "");
  const [headers, setHeaders] = useState<Record<string, string>>({});
  // Reuse imported headers only at their original HTTP security origin.
  const [headerOrigin, setHeaderOrigin] = useState("");
  const [directory, setDirectory] = useState("");
  const [fileName, setFileName] = useState("");
  const [priority, setPriority] = useState(0);
  const [connections, setConnections] = useState("");
  const [limit, setLimit] = useState("");
  const [checksum, setChecksum] = useState("");
  const [showOptions, setShowOptions] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const submitting = useRef(false);
  // What a submission needs to know when it ends, which can be long after its render.
  const latest = useRef({ hidden: false, linkWaits, onStartNew, onClose });
  latest.current = { hidden: prefill === null, linkWaits, onStartNew, onClose };
  const report = useRef(0); // the notice about a submission that ended while the dialog was hidden
  const problem = useRef<HTMLParagraphElement>(null);
  const [batch, setBatch] = useState<Batch | null>(null);
  /** unsent is whether the service took none of the submitted links, as far as it said. */
  const [unsent, setUnsent] = useState(false);
  const kept = batch !== null || unsent;
  /** progress counts the links that have an outcome while a batch is submitted. */
  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null);
  const resultId = useId();
  const resultStatus = useRef<HTMLParagraphElement>(null);
  const showResults = prefill !== null && batch !== null;

  useEffect(() => {
    if (showResults && !busy) resultStatus.current?.focus();
  }, [showResults, busy]);
  useEffect(() => {
    if (prefill) dismiss(report.current);
  }, [prefill, dismiss]);
  useEffect(() => Events.On("batch", ({ data }) => setProgress((old) => old && { ...old, done: data })), []);

  // A pasted cURL command becomes a URL plus its headers.
  const isCurl = looksLikeCurl(text);
  useEffect(() => {
    if (!isCurl) return;
    let current = true;
    Desktop.ParseCurl(text)
      .then((req) => {
        if (!current) return;
        setText(req.url);
        setHeaders((req.headers as Record<string, string>) ?? {});
        setHeaderOrigin(originOf(req.url));
        setError("");
      })
      .catch(() => current && setError(t("add.curlInvalid")));
    return () => {
      current = false;
    };
  }, [text, isCurl, t]);

  useEffect(() => {
    Desktop.Settings()
      .then((s) => {
        if (s.desktop.askDirectory) pick();
      })
      .catch(() => {});
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const lines = text.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  const pattern = !isCurl && lines.length === 1 && !looksLikeMagnet(lines[0]) && /\[[^\]]+-[^\]]+\]|\{[^}]*,[^}]*\}/.test(lines[0]) ? lines[0] : "";
  const [expansion, setExpansion] = useState<{ pattern: string; urls?: string[]; error?: string }>();
  useEffect(() => {
    setExpansion(undefined);
    if (!pattern) return;
    let current = true;
    Desktop.ExpandBatch(pattern)
      .then((list) => current && setExpansion({ pattern, urls: list ?? [] }))
      .catch((err) => current && setExpansion({ pattern, error: message(err) }));
    return () => {
      current = false;
    };
  }, [pattern]);
  const expanded = expansion?.pattern === pattern ? expansion.urls : undefined;
  const batchError = expansion?.pattern === pattern ? expansion.error : undefined;
  const urls = expanded ?? lines;
  const pendingURLs = batch?.refused.map((entry) => entry.url.trim()) ?? urls;
  const magnetsOnly = pendingURLs.length > 0 && pendingURLs.every(looksLikeMagnet);
  const isBatch = batch !== null || urls.length > 1;
  const valid = batch !== null
    ? pendingURLs.every(Boolean)
    : urls.length > 0 && !isCurl && (!pattern || !!expanded) && (isBatch || looksLikeURL(urls[0]) || looksLikeMagnet(urls[0]));

  function close() {
    if (submitting.current && !isBatch) return;
    onClose(submitting.current || kept);
  }

  async function pick() {
    try {
      const dir = await Desktop.PickDirectory();
      if (dir) setDirectory(dir);
    } catch (err) {
      setError(message(err));
    }
  }

  async function submit() {
    if (!valid || submitting.current) return;
    const conns = parseOptionalConnections(connections);
    const speedLimit = parseSpeed(limit);
    const folder = directory || defaultDirectory;
    const named = !isBatch && !magnetsOnly && !!fileName.trim();
    const mistake = magnetsOnly ? "" :
      conns === null ? t("details.connectionsError") :
      speedLimit === null ? t("common.speedError") :
      named && !folder ? t("add.folderNeeded") : ""; // the default one could not be read
    if (mistake) return showError(mistake);

    const requests = pendingURLs.map((url) => {
      if (looksLikeMagnet(url)) return new Request({ url, priority, directory: directory || undefined });
      const request = new Request({ url, priority, connections: conns!, speedLimit: speedLimit!, checksum: checksum.trim() });
      if (Object.keys(headers).length && headerOrigin && originOf(url) === headerOrigin) request.headers = headers;
      if (named) request.destination = joinPath(folder, fileName.trim());
      else if (directory) request.directory = directory;
      return request;
    });
    submitting.current = true;
    setBusy(true);
    setUnsent(false);
    setError("");
    try {
      if (isBatch) {
        setProgress({ done: 0, total: requests.length });
        const refusals = await Desktop.AddAll(requests);
        const refused = requests.flatMap(({ url }, i) => refusals[i] ? [{ url, error: refusals[i] }] : []);
        const added = (batch?.added ?? 0) + requests.length - refused.length;
        if (refused.length) {
          setBatch({ added, refused });
          reportIfHidden(results(added, refused.length));
          return;
        }
        notify({ kind: "ok", text: added === 1 ? t("import.added1") : t("import.added", { n: added }) });
      } else {
        await Desktop.Add(requests[0]);
      }
      const { hidden, linkWaits, onStartNew, onClose } = latest.current;
      if (linkWaits && !hidden) onStartNew();
      else onClose(false);
    } catch (err) {
      showError(message(err));
      setUnsent(isBatch);
      reportIfHidden(message(err));
    } finally {
      submitting.current = false;
      setBusy(false);
      setProgress(null);
    }
  }

  function reportIfHidden(text: string) {
    if (latest.current.hidden) report.current = notify({ kind: "error", text, action: { label: t("add.review"), opensDialog: true, run: onReview } });
  }

  function showError(text: string) {
    setError(text);
    requestAnimationFrame(() => problem.current?.scrollIntoView({ block: "nearest" })); // a small window may hide it
  }
  const results = (added: number, refused: number) => t("add.results", { added, refused });

  const headerCount = Object.keys(headers).length;
  const otherOrigins = headerCount > 0 && pendingURLs.some((url) => originOf(url) !== headerOrigin);
  const optionsSet = priority !== 0 || (!magnetsOnly && (!!connections || !!limit || !!checksum));
  if (!prefill) return null;

  return (
    <Modal
      title={t("add.title")}
      onClose={close}
      footer={
        <>
          {kept && !busy && (
            <button type="button" className="ghost" onClick={onStartNew}>
              {t(linkWaits ? "add.startNewWithLink" : "add.startNew")}
            </button>
          )}
          <button type="button" disabled={busy && !isBatch} onClick={close}>
            {kept || progress ? t("common.close") : t("common.cancel")}
          </button>
          <button type="button" className="primary" disabled={!valid} aria-disabled={busy || undefined} onClick={submit}>
            {batch ? t("add.retryRefused") : isBatch ? t("add.submitMany", { n: urls.length }) : t("add.submit")}
          </button>
        </>
      }
    >
      {progress && (
        <div className="batch-progress">
          <p id={`${resultId}-progress`}>{t("add.submitting", progress)}</p>
          <progress aria-labelledby={`${resultId}-progress`} max={progress.total} value={progress.done || undefined} />
          {linkWaits && <p className="muted">{t("add.linkWaits")}</p>}
        </div>
      )}
      {batch ? (
        <>
          <p role="status" tabIndex={-1} ref={resultStatus}>{!busy && results(batch.added, batch.refused.length)}</p>
          {batch.refused.map(({ url, error }, index) => (
            <InputField
              key={index}
              id={`${resultId}-${index}`}
              label={t("add.refusedLink", { n: index + 1 })}
              error={error}
              className="mono"
              value={url}
              readOnly={busy}
              spellCheck={false}
              onChange={(event) => {
                const { value } = event.target;
                setBatch((old) => old && { ...old, refused: old.refused.map((entry, i) => i === index ? { ...entry, url: value } : entry) });
              }}
            />
          ))}
        </>
      ) : (
        <Field label={t("add.urls")} hint={t("add.urlsHint")}>
          <textarea
            className="mono"
            rows={3}
            value={text}
            readOnly={busy}
            onChange={(e) => {
              setText(e.target.value);
              if (error) setError("");
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" && (e.metaKey || e.ctrlKey) && !e.nativeEvent.isComposing) {
                e.preventDefault();
                submit();
              }
            }}
            placeholder="https://example.com/file.zip"
            data-initial-focus
            spellCheck={false}
          />
        </Field>
      )}

      {!batch && batchError && <p className="form-error">{t("add.batchError", { error: batchError })}</p>}
      {!batch && expanded && expanded.length > 0 && (
        <p className="info">{t("add.batch", { n: expanded.length, first: baseName(expanded[0]), last: baseName(expanded[expanded.length - 1]) })}</p>
      )}
      {headerCount > 0 && !magnetsOnly && (
        <div className="info">
          <div className="grow" title={Object.keys(headers).join(", ")}>
            <p>{headerCount === 1 ? t("add.headers1", { origin: headerOrigin }) : t("add.headers", { n: headerCount, origin: headerOrigin })}</p>
            {otherOrigins && <p className="muted">{t("add.headersOther")}</p>}
          </div>
          <button className="icon ghost small" onClick={() => setHeaders({})} title={t("common.remove")} aria-label={t("common.remove")}>
            <X size={14} />
          </button>
        </div>
      )}

      <Field label={t("add.saveTo")} plain>
        <div className="folder-picker">
          <span className={`grow ellipsis ${directory ? "" : "muted"}`} title={directory || defaultDirectory}>
            {directory || (magnetsOnly || !defaultDirectory ? defaultDirectory : t("add.categoryFolder", { dir: defaultDirectory }))}
          </span>
          {directory && (
            <button className="small ghost" onClick={() => setDirectory("")}>
              {t("add.reset")}
            </button>
          )}
          <button className="small" onClick={pick}>
            {t("add.choose")}
          </button>
        </div>
      </Field>

      {!isBatch && !magnetsOnly && (
        <Field label={t("add.fileName")}>
          <input value={fileName} onChange={(e) => setFileName(e.target.value)} placeholder={t("add.fileNameHint")} spellCheck={false} />
        </Field>
      )}

      <button className="ghost small disclosure" aria-expanded={showOptions} onClick={() => setShowOptions(!showOptions)}>
        <ChevronRight size={14} />
        {t("add.options")}
        {optionsSet && !showOptions && <span className="dot" />}
      </button>
      {showOptions && (
        <>
          <Field label={t("add.priority")} plain>
            <Segmented
              label={t("add.priority")}
              value={priority}
              onChange={setPriority}
              options={[
                { value: -1, label: t("priority.low") },
                { value: 0, label: t("priority.normal") },
                { value: 1, label: t("priority.high") },
              ]}
            />
          </Field>
          {!magnetsOnly && (
            <>
              <div className="field-row">
                <Field label={t("add.connections")}>
                  <input type="number" min={1} max={32} placeholder={t("add.default")} value={connections} onChange={(e) => setConnections(e.target.value)} />
                </Field>
                <Field label={t("add.speedLimit")}>
                  <input placeholder={t("add.speedHint")} value={limit} onChange={(e) => setLimit(e.target.value)} />
                </Field>
              </div>
              <Field label={t("add.checksum")}>
                <input className="mono" placeholder="sha256:…" value={checksum} onChange={(e) => setChecksum(e.target.value)} spellCheck={false} />
              </Field>
            </>
          )}
        </>
      )}

      {error && <p className="form-error" role="alert" ref={problem}>{error}</p>}
    </Modal>
  );
}
