import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { Events } from "@wailsio/runtime";
import { Ellipsis, FolderInput, FolderOutput, KeyRound, Moon, Pause, Play, Power, Search, X } from "lucide-react";
import AddDialog from "./AddDialog";
import { Desktop, State } from "./api";
import { BulkReportDialog, RemoveDialog, useBulkActions } from "./bulk";
import { CountdownDialog, DeleteDialog, ReauthDialog, type Dialog } from "./dialogs";
import { displayURL, looksLikeCurl, looksLikeMagnet, looksLikeURL } from "./format";
import { I18n, resolveLang, translator, useI18n } from "./i18n";
import Notices, { useNotices } from "./Notices";
import SettingsDialog from "./SettingsDialog";
import Sidebar from "./Sidebar";
import TaskDetailsDialog from "./TaskDetailsDialog";
import TaskList, { EmptyList, ServiceDown } from "./TaskList";
import { isMac, readStorage, writeStorage } from "./theme";
import { ConfirmModal, Menu, focusSearch, takeOwnCopy, useWindowKeys, type MenuAnchor } from "./ui";
import { ReleaseActions } from "./UpdateControls";
import { filterStatuses, useQueue, type QueueFilter } from "./useQueue";

/** App owns the interface language and renders the window. */
export default function App() {
  const [langSetting, setLangSetting] = useState<string>();
  const lang = resolveLang(langSetting);
  const i18n = useMemo(() => ({ lang, t: translator(lang), setLang: setLangSetting }), [lang]);
  useEffect(() => {
    Desktop.Settings()
      .then((s) => setLangSetting(s.desktop.language ?? ""))
      .catch(() => setLangSetting(""));
  }, []);
  useEffect(() => {
    document.documentElement.lang = lang;
    Desktop.SetLocale(lang).catch(() => {});
  }, [lang]);
  return (
    <I18n.Provider value={i18n}>
      <Shell />
    </I18n.Provider>
  );
}

function droppedText(data: DataTransfer): string {
  const text = data.getData("text/uri-list") || data.getData("text/plain");
  const first = text.split(/\r?\n/).find((line) => line && !line.startsWith("#")) ?? "";
  return looksLikeCurl(text) ? text : looksLikeURL(first) || looksLikeMagnet(first) ? first : "";
}

function Shell() {
  const { t } = useI18n();
  const [state, setState] = useState<State | null>(null);
  const [filter, setFilter] = useState<QueueFilter>("all");
  const [query, setQuery] = useState("");
  const [dialog, setDialog] = useState<Dialog | null>(null);
  // The question about an older queue file waits until no other dialog is open.
  const [legacyImport, setLegacyImport] = useState("");
  // The end-of-queue countdown can open over another dialog.
  const [countdown, setCountdown] = useState<{ action: string; left: number } | null>(null);
  // A batch keeps its form while the dialog is closed, until all its links are added.
  const [retainAddDraft, setRetainAddDraft] = useState(false);
  /** waitingLink came while such a batch was there. More than one are lines. */
  const [waitingLink, setWaitingLink] = useState("");
  const [addFormKey, setAddFormKey] = useState(0);
  const [menu, setMenu] = useState<MenuAnchor | null>(null);
  const [queuingUpdate, setQueuingUpdate] = useState(false);
  const [dismissedUpdate, setDismissedUpdate] = useState(() => readStorage("dismissedUpdate"));
  const [canConvert, setCanConvert] = useState(false);
  /** whenDone is what the computer does, once, when the queue finishes: nothing, "sleep" or "shutdown". */
  const [whenDone, setWhenDone] = useState("");
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const menuID = useId();
  const addButton = useRef<HTMLButtonElement>(null);
  // A request can finish after its dialog was closed. It must not close the dialog that is open by then.
  const closeDialog = () => setDialog((open) => open === dialog ? null : open);
  const closeMenu = useCallback(() => setMenu(null), []);

  const { notices, notify, dismiss, fail } = useNotices();
  const { store: queue, structure, reload } = useQueue(fail);
  const bulk = useBulkActions(reload, notify, (report) => setDialog({ kind: "report", report }));

  const down = state?.error || structure.error;
  const modalOpen = !!(dialog || legacyImport || countdown);
  const task = dialog && "id" in dialog ? queue.getItem(dialog.id) : undefined;
  if (dialog && "id" in dialog && !task) setDialog(null);

  const openAdd = useCallback((text?: string) => {
    if (down) return;
    if (retainAddDraft && text) setWaitingLink((old) => old && old !== text ? `${old}\n${text}` : text);
    setDialog({ kind: "add", prefill: { text } });
  }, [down, retainAddDraft]);
  const latestOpenAdd = useRef(openAdd); // a notice can be older than what it opens
  latestOpenAdd.current = openAdd;
  /** openFromNotice opens the dialog from a notice that then goes away, so a button that stays gets the focus back. */
  const openFromNotice = useCallback((text?: string) => {
    addButton.current?.focus({ preventScroll: true });
    latestOpenAdd.current(text);
  }, []);
  const ok = (text: string) => notify({ kind: "ok", text });

  useEffect(() => {
    const load = () => Desktop.State().then(setState).catch((err) => {
      fail(err);
      setState((old) => old ?? new State()); // the dialogs work without the version and the default folder
    });
    load();
    Desktop.CanConvert().then(setCanConvert).catch(() => {});
    Desktop.WhenDone().then(setWhenDone).catch(() => {});
    const offs = [
      Events.On("stopped", load),
      Events.On("update", load),
      Events.On("queue-done", (ev) => setCountdown({ action: ev.data, left: 30 })),
    ];
    return () => offs.forEach((off) => off());
  }, [fail]);

  const offerLink = useCallback((text: string) => {
    notify({
      kind: "offer",
      text: t("clip.title"),
      detail: looksLikeCurl(text) ? t("clip.curl") : text.split("\n").map(displayURL).join(" "),
      action: { label: t("clip.download"), opensDialog: true, run: () => openFromNotice(text) },
    });
  }, [notify, openFromNotice, t]);
  useEffect(() => Events.On("clipboard", ({ data }) => {
    if (!takeOwnCopy(data)) offerLink(data);
  }), [offerLink]);

  // The macOS menu bar's Settings… and New Download… items.
  useEffect(() => Events.On("menu", ({ data }) => {
    if (modalOpen) return;
    if (data === "settings") setDialog({ kind: "settings" });
    else openAdd();
  }), [modalOpen, openAdd]);

  // The completion action runs when the countdown reaches zero unless cancelled.
  useEffect(() => {
    if (!countdown) return;
    if (countdown.left <= 0) {
      setCountdown(null);
      Desktop.PerformWhenDone(countdown.action).catch(fail).then(Desktop.WhenDone).then(setWhenDone).catch(() => {});
      return;
    }
    const timer = window.setTimeout(() => setCountdown({ ...countdown, left: countdown.left - 1 }), 1000);
    return () => window.clearTimeout(timer);
  }, [countdown, fail]);

  useWindowKeys((event) => {
    if (!(isMac ? event.metaKey : event.ctrlKey)) return;
    const action = {
      n: () => openAdd(),
      ",": () => setDialog({ kind: "settings" }),
      f: focusSearch,
    }[event.key.toLowerCase()];
    if (!action) return;
    event.preventDefault();
    action();
  });

  const reportImport = (res: Awaited<ReturnType<typeof Desktop.ImportQueue>>) => {
    if (res.problem === "summary" || res.problem === "invalid" || res.problem === "unreadable" || res.problem === "expired") {
      fail(t(`import.${res.problem}`));
    } else if (res.failed?.length) {
      const failed = res.failed.map((n) => t("import.entry", { n })).join("\n");
      fail(t("toast.imported", { n: res.added, failed }));
    } else if (res.added > 0) {
      ok(res.added === 1 ? t("import.added1") : t("import.added", { n: res.added }));
    }
  };

  const importQueue = async () => {
    try {
      const res = await Desktop.ImportQueue();
      if (res.legacyId) setLegacyImport(res.legacyId);
      else reportImport(res);
    } catch (err) {
      fail(err);
    }
  };

  const finishLegacyImport = (confirm: boolean) => {
    setLegacyImport("");
    Desktop.FinishLegacyImport(legacyImport, confirm).then(reportImport).catch(fail);
  };

  const chooseWhenDone = (action: string) => {
    Desktop.SetWhenDone(action).then(() => setWhenDone(action)).catch(fail);
  };

  const exportQueue = (save: () => Promise<string>) => {
    save().then((path) => path && ok(t("toast.exported"))).catch(fail);
  };

  const downloadUpdate = async (version: string) => {
    setQueuingUpdate(true);
    try {
      await Desktop.DownloadUpdate(version);
      ok(t("update.queued"));
      void reload();
    } finally {
      setQueuingUpdate(false);
    }
  };

  const q = query.trim().toLowerCase();
  const rows = useMemo(() => {
    const shown = filterStatuses[filter];
    return structure.tasks
      .filter((entry) => shown.includes(entry.item.status) && (!q || entry.name.includes(q) || entry.url.includes(q)))
      .map((entry) => entry.item);
  }, [structure, filter, q]);
  const title = t(`nav.${filter}`);
  const release = state?.update;
  const releaseKey = release?.package ? `${release.version}:${release.package.digest}` : release?.version;
  const blocked = !state || !!down;

  return (
    <div
      className="shell"
      onDragEnter={(e) => {
        if (modalOpen || down || !e.dataTransfer.types.some((ty) => ty === "text/uri-list" || ty === "text/plain")) return;
        dragDepth.current++;
        setDragging(true);
      }}
      onDragLeave={() => {
        dragDepth.current = Math.max(0, dragDepth.current - 1);
        if (!dragDepth.current) setDragging(false);
      }}
      onDragOver={(e) => e.preventDefault()}
      onDrop={(e) => {
        dragDepth.current = 0;
        setDragging(false);
        // The WebView would open a dropped link in place of the app. The Wails runtime cancels dropped files.
        if (!(e.target as Element).closest("input, textarea")) e.preventDefault();
        const text = droppedText(e.dataTransfer);
        if (text && !modalOpen) {
          e.preventDefault();
          openAdd(text);
        }
      }}
    >
      <Sidebar
        queue={queue}
        structure={structure}
        filter={filter}
        onFilter={setFilter}
        disabled={!!down}
        onAdd={() => openAdd()}
        addButton={addButton}
        whenDone={whenDone}
        onCancelWhenDone={() => chooseWhenDone("")}
        onSettings={() => setDialog({ kind: "settings" })}
      />

      <main className="main">
        <header className="topbar drag">
          <h1>{title}</h1>
          {structure.loaded && !down && (
            <span className="subtitle">{rows.length === 1 ? t("header.count1") : t("header.count", { n: rows.length })}</span>
          )}
          <div className="grow" />
          <div className="search">
            <Search size={14} aria-hidden="true" />
            <input
              value={query}
              disabled={!!down}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => e.key === "Escape" && e.currentTarget.blur()}
              placeholder={t("header.search")}
              aria-label={t("header.search")}
              title={isMac ? "⌘F" : "Ctrl+F"}
              spellCheck={false}
            />
            {query && (
              <button
                className="icon ghost small"
                onClick={() => {
                  setQuery("");
                  focusSearch();
                }}
                aria-label={t("search.clear")}
                title={t("search.clear")}
              >
                <X size={14} />
              </button>
            )}
          </div>
          <button className="icon" title={t("header.resumeAll")} aria-label={t("header.resumeAll")} disabled={blocked || !structure.counts.paused} onClick={() => Desktop.ResumeAll().catch(fail)}>
            <Play size={16} />
          </button>
          <button className="icon" title={t("header.pauseAll")} aria-label={t("header.pauseAll")} disabled={blocked || !structure.counts.active} onClick={() => Desktop.PauseAll().catch(fail)}>
            <Pause size={16} />
          </button>
          <button
            className="icon"
            title={t("header.more")}
            aria-label={t("header.more")}
            aria-haspopup="menu"
            aria-expanded={!!menu}
            aria-controls={menu ? menuID : undefined}
            onClick={(e) => setMenu(menu ? null : { trigger: e.currentTarget })}
          >
            <Ellipsis size={16} />
          </button>
        </header>

        {release && releaseKey !== dismissedUpdate && (
          <div className="banner">
            <div className="grow" role="status">
              <span>{t("banner.update", { version: release.version })}</span>
              {!release.package && <span className="hint">{t("update.noPackage")}</span>}
            </div>
            <ReleaseActions
              release={release}
              busy={queuingUpdate}
              onDownload={() => void downloadUpdate(release.version).catch(() => fail(t("update.downloadFailed")))}
            />
            <button
              className="icon ghost small"
              title={t("common.dismiss")}
              aria-label={t("common.dismiss")}
              onClick={() => {
                setDismissedUpdate(releaseKey!);
                writeStorage("dismissedUpdate", releaseKey!);
                focusSearch();
              }}
            >
              <X size={14} />
            </button>
          </div>
        )}

        {down ? <ServiceDown error={down} /> : (
          <TaskList
            queue={queue}
            loaded={structure.loaded}
            rows={rows}
            view={`${filter} ${q}`}
            title={title}
            grouped={filterStatuses[filter].length > 1}
            empty={<EmptyList total={structure.tasks.length} query={query} onAdd={() => openAdd()} onClearSearch={() => {
              setQuery("");
              focusSearch();
            }} />}
            canConvert={canConvert}
            bulk={bulk}
            notify={notify}
            fail={fail}
            openDialog={setDialog}
          />
        )}
      </main>

      {menu && (
        <Menu
          id={menuID}
          label={t("header.more")}
          anchor={menu}
          entries={[
            { icon: FolderInput, label: t("header.import"), onSelect: () => void importQueue() },
            { icon: FolderOutput, label: t("header.export"), onSelect: () => exportQueue(Desktop.ExportQueue) },
            { icon: KeyRound, label: t("header.backup"), onSelect: () => setDialog({ kind: "backup" }) },
            {
              title: t("whenDone.title"),
              choices: [
                { icon: X, label: t("whenDone.nothing"), checked: !whenDone, onSelect: () => chooseWhenDone("") },
                { icon: Moon, label: t("whenDone.sleep"), checked: whenDone === "sleep", onSelect: () => chooseWhenDone("sleep") },
                { icon: Power, label: t("whenDone.shutdown"), checked: whenDone === "shutdown", onSelect: () => chooseWhenDone("shutdown") },
              ],
            },
          ]}
          onClose={closeMenu}
        />
      )}
      {dragging && (
        <div className="dropzone">
          <strong>{t("drop.title")}</strong>
          <span className="muted">{t("drop.body")}</span>
        </div>
      )}
      <Notices notices={notices} paused={modalOpen} onDismiss={dismiss} />

      {(dialog?.kind === "add" || retainAddDraft) && state && (
        <AddDialog
          key={addFormKey}
          prefill={dialog?.kind === "add" ? dialog.prefill : null}
          linkWaits={!!waitingLink}
          defaultDirectory={state.defaultDirectory}
          notify={notify}
          dismiss={dismiss}
          onClose={(keepDraft) => {
            setRetainAddDraft(keepDraft);
            setDialog((open) => open?.kind === "add" ? null : open);
            if (keepDraft || !waitingLink) return;
            setWaitingLink("");
            offerLink(waitingLink);
          }}
          onReview={() => openFromNotice()}
          onStartNew={() => {
            setDialog({ kind: "add", prefill: { text: waitingLink || undefined } });
            setWaitingLink("");
            setRetainAddDraft(false);
            setAddFormKey((key) => key + 1);
          }}
        />
      )}
      {legacyImport && !dialog && (
        <ConfirmModal
          title={t("import.legacyTitle")}
          body={t("import.legacyWarning")}
          confirmLabel={t("import.confirmLegacy")}
          onCancel={() => finishLegacyImport(false)}
          onConfirm={() => finishLegacyImport(true)}
        />
      )}
      {dialog?.kind === "backup" && (
        <ConfirmModal
          title={t("backup.title")}
          body={t("backup.warning")}
          confirmLabel={t("backup.save")}
          onCancel={closeDialog}
          onConfirm={() => {
            closeDialog();
            exportQueue(Desktop.BackupQueue);
          }}
        />
      )}
      {dialog?.kind === "settings" && state && (
        <SettingsDialog
          state={state}
          queuingUpdate={queuingUpdate}
          onDownloadUpdate={downloadUpdate}
          onClose={closeDialog}
          onSaved={() => {
            Desktop.State().then(setState).catch(fail);
            Desktop.CanConvert().then(setCanConvert).catch(() => {});
          }}
        />
      )}
      {dialog?.kind === "remove" && <RemoveDialog items={dialog.items} queue={queue} bulk={bulk} onClose={closeDialog} />}
      {dialog?.kind === "report" && <BulkReportDialog report={dialog.report} onClose={closeDialog} />}
      {task && dialog?.kind === "delete" && <DeleteDialog item={task} onClose={closeDialog} onError={fail} />}
      {task && dialog?.kind === "reauth" && <ReauthDialog item={task} onClose={closeDialog} />}
      {task && dialog?.kind === "details" && (
        <TaskDetailsDialog
          key={task.id}
          queue={queue}
          item={task}
          onClose={closeDialog}
          onRecover={() => setDialog({ kind: "reauth", id: task.id })}
        />
      )}
      {countdown && (
        <CountdownDialog
          action={countdown.action}
          left={countdown.left}
          onCancel={() => {
            setCountdown(null);
            chooseWhenDone("");
          }}
        />
      )}
    </div>
  );
}
