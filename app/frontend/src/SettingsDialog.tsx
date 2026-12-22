import { useEffect, useId, useLayoutEffect, useState, type ReactNode } from "react";
import { Clock, Download, Globe, Link2, Plus, SlidersHorizontal, Trash2, type LucideIcon } from "lucide-react";
import BrowserPairings from "./BrowserPairings";
import SiteSettings, { draftSite, siteSettingsErrors, siteValues, type SiteDraft } from "./SiteSettings";
import UpdateControls from "./UpdateControls";
import { Desktop, ProxyMode, Settings, SpeedRule, State, message } from "./api";
import { parseSpeed, speedText } from "./format";
import { useI18n } from "./i18n";
import { applyTheme, loadTheme, writeStorage, type Theme } from "./theme";
import { Field, Modal, Segmented, Switch } from "./ui";

type Props = {
  state: State;
  queuingUpdate: boolean;
  onDownloadUpdate: (version: string) => Promise<void>;
  onClose: () => void;
  onSaved: () => void;
};
type Tab = "general" | "downloads" | "schedule" | "network" | "browser";

const tabs: { id: Tab; icon: LucideIcon }[] = [
  { id: "general", icon: SlidersHorizontal },
  { id: "downloads", icon: Download },
  { id: "schedule", icon: Clock },
  { id: "network", icon: Globe },
  { id: "browser", icon: Link2 },
];

/** Row is one setting: a label (and hint) on the left, its control on the right. */
function Row({ label, hint, inputId, children }: { label: string; hint?: ReactNode; inputId?: string; children: ReactNode }) {
  return (
    <div className="set-row">
      <div className="set-text">
        {inputId ? <label className="set-label" htmlFor={inputId}>{label}</label> : <span className="set-label">{label}</span>}
        {hint && <span className="hint" id={inputId && `${inputId}-hint`}>{hint}</span>}
      </div>
      <div className="set-control">{children}</div>
    </div>
  );
}

export default function SettingsDialog({ state, queuingUpdate, onDownloadUpdate, onClose, onSaved }: Props) {
  const { t, setLang } = useI18n();
  const [tab, setTab] = useState<Tab>("general");
  const [stored, setStored] = useState<Settings | null>(null);
  const [s, setS] = useState<Settings | null>(null);
  const [limit, setLimit] = useState("");
  const [uploadLimit, setUploadLimit] = useState<string | null>(null);
  /** invalid is the speed field that stopped the last Save; a number is the index of a rule. */
  const [invalid, setInvalid] = useState<{ field: "limit" | "upload" | number } | null>(null);
  const id = useId();
  const [rules, setRules] = useState<{ from: string; to: string; limit: string }[]>([]);
  const [sites, setSites] = useState<SiteDraft[]>([]);
  const [siteValidation, setSiteValidation] = useState(0);
  const [autostart, setAutostart] = useState(state.autostart);
  const [theme, setTheme] = useState<Theme>(loadTheme);
  const [whenDone, setWhenDone] = useState("");
  const [initialWhenDone, setInitialWhenDone] = useState("");
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    Promise.all([Desktop.Settings(), Desktop.WhenDone()])
      .then(([loaded, action]) => {
        setStored(loaded);
        setS(loaded);
        setWhenDone(action);
        setInitialWhenDone(action);
        setLimit(speedText(loaded.speedLimit));
        setRules((loaded.schedule.speedRules ?? []).map((r) => ({ from: r.from, to: r.to, limit: speedText(r.limit) })));
        setSites((loaded.sites ?? []).map((site, id) => draftSite(id, site)));
      })
      .catch((err) => setError(message(err)));
  }, []);

  useLayoutEffect(() => {
    if (invalid) document.querySelector<HTMLElement>('.settings-pane [aria-invalid="true"]')?.focus();
  }, [invalid]);

  // The theme and the language preview at once, so closing without Save puts the stored ones back.
  function close() {
    applyTheme(loadTheme());
    if (stored) setLang(stored.desktop.language ?? "");
    onClose();
  }

  async function save() {
    if (!s || saving) return;
    setError("");
    if (siteSettingsErrors(sites, t).size > 0) {
      setSiteValidation((attempt) => attempt + 1);
      setTab("network");
      return;
    }
    const torrentUploadLimit = uploadLimit === null ? s.torrentUploadLimit : parseSpeed(uploadLimit);
    if (uploadLimit !== null && !torrentUploadLimit) {
      setInvalid({ field: "upload" });
      setTab("downloads");
      return;
    }
    const speedLimit = parseSpeed(limit);
    const speedRules = rules.map((r) => ({ from: r.from, to: r.to, limit: parseSpeed(r.limit) }));
    const badRule = speedRules.findIndex((r) => r.limit === null);
    if (speedLimit === null || badRule >= 0) {
      setError(t("common.speedError"));
      setInvalid({ field: badRule < 0 ? "limit" : badRule });
      setTab(badRule < 0 ? "downloads" : "schedule");
      return;
    }
    setSaving(true);
    try {
      const next = new Settings({
        ...s,
        speedLimit,
        torrentUploadLimit: torrentUploadLimit!,
        schedule: { ...s.schedule, speedRules: speedRules.map((r) => new SpeedRule(r as SpeedRule)) },
        sites: siteValues(sites),
      });
      const saved = await Desktop.SaveSettings(next);
      setStored(saved);
      if (whenDone !== initialWhenDone) await Desktop.SetWhenDone(whenDone);
      if (autostart !== state.autostart) await Desktop.SetAutostart(autostart);
      writeStorage("theme", theme);
      applyTheme(theme); // Escape during the request put the old one back
      setLang(saved.desktop.language ?? "");
      onSaved();
      onClose();
    } catch (err) {
      setError(message(err));
    } finally {
      setSaving(false);
    }
  }

  const footer = (
    <>
      {error && <p className="form-error grow" role="alert">{error}</p>}
      <button onClick={close}>{t("common.cancel")}</button>
      <button className="primary" disabled={!s || saving} onClick={save}>{t("common.save")}</button>
    </>
  );

  if (!s) {
    return (
      <Modal title={t("settings.title")} size="wide" onClose={close} footer={footer}>
        <p className="muted">{error ? "" : t("common.loading")}</p>
      </Modal>
    );
  }

  const set = (patch: Partial<Settings>) => setS(new Settings({ ...s, ...patch }));
  const desk = (patch: Partial<Settings["desktop"]>) => set({ desktop: { ...s.desktop, ...patch } });
  const num = (v: string) => (v === "" ? 0 : parseInt(v, 10));
  const windowed = !!s.schedule.start;
  const rule = (i: number, patch: Partial<(typeof rules)[number]>) => {
    setInvalid(null);
    setRules(rules.map((x, j) => (j === i ? { ...x, ...patch } : x)));
  };

  return (
    <Modal title={t("settings.title")} size="wide" onClose={close} footer={footer}>
      <div className="settings">
        <nav className="settings-nav" aria-label={t("settings.title")}>
          {tabs.map((x) => (
            <button key={x.id} className="nav-item" aria-current={tab === x.id || undefined} onClick={() => setTab(x.id)}>
              <x.icon size={16} />
              {t(`settings.${x.id}`)}
            </button>
          ))}
          <span className="settings-version">{t("settings.version", { version: state.version })}</span>
        </nav>

        <div className="settings-pane" key={tab}>
          {tab === "general" && (
            <>
              <Row inputId={`${id}-language`} label={t("settings.language")}>
                <select
                  id={`${id}-language`}
                  value={s.desktop.language ?? ""}
                  onChange={(e) => {
                    desk({ language: e.target.value });
                    setLang(e.target.value);
                  }}
                >
                  <option value="">{t("settings.languageSystem")}</option>
                  <option value="en">English</option>
                  <option value="zh-CN">简体中文</option>
                </select>
              </Row>
              <Row label={t("settings.theme")}>
                <Segmented
                  label={t("settings.theme")}
                  value={theme}
                  onChange={(value) => {
                    setTheme(value);
                    applyTheme(value);
                  }}
                  options={[
                    { value: "system", label: t("settings.themeSystem") },
                    { value: "light", label: t("settings.themeLight") },
                    { value: "dark", label: t("settings.themeDark") },
                  ]}
                />
              </Row>
              <Switch checked={autostart} onChange={setAutostart} label={t("settings.autostart")} />
              <Switch checked={s.desktop.notifications} onChange={(v) => desk({ notifications: v })} label={t("settings.notifications")} />
              <Switch checked={s.desktop.clipboardMonitor} onChange={(v) => desk({ clipboardMonitor: v })} label={t("settings.clipboard")} />
              <Switch checked={s.desktop.checkUpdates} onChange={(v) => desk({ checkUpdates: v })} label={t("settings.checkUpdates")} />
              <UpdateControls state={state} queuing={queuingUpdate} onDownload={onDownloadUpdate} />
            </>
          )}

          {tab === "downloads" && (
            <>
              <Row inputId={`${id}-concurrent`} label={t("settings.maxConcurrent")}>
                <input id={`${id}-concurrent`} type="number" min={1} max={64} value={s.maxConcurrent} onChange={(e) => set({ maxConcurrent: num(e.target.value) })} />
              </Row>
              <Row inputId={`${id}-connections`} label={t("settings.connections")} hint={t("settings.httpConnectionsHint")}>
                <input id={`${id}-connections`} name="connections" type="number" min={1} max={32} value={s.connections} aria-describedby={`${id}-connections-hint`} onChange={(e) => set({ connections: num(e.target.value) })} />
              </Row>
              <details className="more-settings">
                <summary>{t("settings.connectionLimits")}</summary>
                <Row inputId={`${id}-host-connections`} label={t("settings.hostConnections")} hint={t("settings.httpConnectionsHint")}>
                  <input id={`${id}-host-connections`} name="hostConnections" type="number" min={1} max={64} value={s.hostConnections} aria-describedby={`${id}-host-connections-hint`} onChange={(e) => set({ hostConnections: num(e.target.value) })} />
                </Row>
              </details>
              <Row inputId={`${id}-download`} label={t("settings.speedLimit")}>
                <input id={`${id}-download`} name="speedLimit" placeholder={t("settings.speedHint")} value={limit} aria-invalid={invalid?.field === "limit"} onChange={(e) => { setLimit(e.target.value); setInvalid(null); }} />
              </Row>
              <Row inputId={`${id}-upload`} label={t("settings.uploadLimit")} hint={
                invalid?.field === "upload" ? <span className="form-error">{t("settings.uploadLimitError")}</span> : t("settings.uploadLimitHint")
              }>
                <input
                  id={`${id}-upload`} name="torrentUploadLimit" spellCheck={false}
                  value={uploadLimit ?? speedText(s.torrentUploadLimit ?? 0)}
                  aria-describedby={`${id}-upload-hint`} aria-invalid={invalid?.field === "upload"}
                  onChange={(e) => { setUploadLimit(e.target.value); setInvalid(null); }}
                />
              </Row>
              <Switch checked={s.desktop.askDirectory} onChange={(v) => desk({ askDirectory: v })} label={t("settings.askDirectory")} />
              <Switch checked={s.desktop.openWhenDone} onChange={(v) => desk({ openWhenDone: v })} label={t("settings.openWhenDone")} />
              <Row inputId={`${id}-when-done`} label={t("settings.whenDone")} hint={t("settings.whenDoneHint")}>
                <select id={`${id}-when-done`} aria-describedby={`${id}-when-done-hint`} value={whenDone} onChange={(e) => setWhenDone(e.target.value)}>
                  <option value="">{t("whenDone.nothing")}</option>
                  <option value="sleep">{t("whenDone.sleep")}</option>
                  <option value="shutdown">{t("whenDone.shutdown")}</option>
                </select>
              </Row>
              <Field label={t("settings.ffmpeg")} hint={t("settings.ffmpegHint")}>
                <input className="mono" placeholder="/opt/homebrew/bin/ffmpeg" value={s.desktop.ffmpeg ?? ""} onChange={(e) => desk({ ffmpeg: e.target.value })} spellCheck={false} />
              </Field>
              {(s.extraRoots ?? []).length > 0 && (
                <Field label={t("settings.extraRoots")} plain>
                  <ul className="paths">
                    {(s.extraRoots ?? []).map((p) => <li key={p} className="path">{p}</li>)}
                  </ul>
                </Field>
              )}
            </>
          )}

          {tab === "schedule" && (
            <>
              <Switch
                checked={windowed}
                onChange={(v) => set({ schedule: { ...s.schedule, start: v ? "01:00" : "", stop: v ? "07:00" : "" } })}
                label={t("settings.window")}
                hint={t("settings.windowHint")}
              />
              {windowed && (
                <div className="rule">
                  <input type="time" aria-label={t("settings.startTime")} value={s.schedule.start ?? ""} onChange={(e) => set({ schedule: { ...s.schedule, start: e.target.value } })} />
                  <span className="muted">{t("settings.and")}</span>
                  <input type="time" aria-label={t("settings.endTime")} value={s.schedule.stop ?? ""} onChange={(e) => set({ schedule: { ...s.schedule, stop: e.target.value } })} />
                </div>
              )}
              <div className="section-head">
                <div>
                  <h3 className="set-label">{t("settings.rules")}</h3>
                  <p className="hint">{rules.length ? t("settings.rulesHint") : t("settings.rulesEmpty")}</p>
                </div>
                <button className="small" onClick={() => setRules([...rules, { from: "09:00", to: "18:00", limit: "1M" }])}>
                  <Plus size={14} />
                  {t("settings.addRule")}
                </button>
              </div>
              {rules.map((r, i) => (
                <div className="rule" key={i}>
                  <input type="time" aria-label={t("settings.startTime")} value={r.from} onChange={(e) => rule(i, { from: e.target.value })} />
                  <span className="muted">{t("settings.and")}</span>
                  <input type="time" aria-label={t("settings.endTime")} value={r.to} onChange={(e) => rule(i, { to: e.target.value })} />
                  <input className="grow" aria-label={t("add.speedLimit")} placeholder={t("settings.ruleLimit")} value={r.limit} aria-invalid={invalid?.field === i} onChange={(e) => rule(i, { limit: e.target.value })} />
                  <button className="icon ghost" title={t("common.remove")} aria-label={t("common.remove")} onClick={() => { setInvalid(null); setRules(rules.filter((_, j) => j !== i)); }}>
                    <Trash2 size={16} />
                  </button>
                </div>
              ))}
            </>
          )}

          {tab === "network" && (
            <>
              <Row inputId={`${id}-proxy`} label={t("settings.proxy")}>
                <select id={`${id}-proxy`} value={s.proxy.mode ?? ProxyMode.ModeSystem} onChange={(e) => set({ proxy: { ...s.proxy, mode: e.target.value as ProxyMode } })}>
                  <option value={ProxyMode.ModeSystem}>{t("settings.proxySystem")}</option>
                  <option value={ProxyMode.ModeNone}>{t("settings.proxyNone")}</option>
                  <option value={ProxyMode.ModeManual}>{t("settings.proxyManual")}</option>
                </select>
              </Row>
              {s.proxy.mode === ProxyMode.ModeManual && (
                <Field label={t("settings.proxyURL")}>
                  <input className="mono" placeholder="http://host:3128 · socks5://user:pass@host:1080" value={s.proxy.url ?? ""} onChange={(e) => set({ proxy: { ...s.proxy, url: e.target.value } })} spellCheck={false} />
                </Field>
              )}
              <SiteSettings sites={sites} onChange={setSites} focusInvalid={siteValidation}
                errors={siteValidation ? siteSettingsErrors(sites, t) : new Map()} />
            </>
          )}

          {tab === "browser" && (
            <>
              <Switch
                checked={s.extensions.autoConnect}
                onChange={(v) => set({ extensions: { ...s.extensions, autoConnect: v } })}
                label={t("settings.extensionAutoConnect")}
                hint={t("settings.extensionAutoConnectHint")}
              />
              <BrowserPairings />
            </>
          )}
        </div>
      </div>
    </Modal>
  );
}
