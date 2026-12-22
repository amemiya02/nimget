import type { T } from "./i18n";
import { Failure, type Item, Phase, Recovery, SourceKind, Status } from "./api";

const units = ["B", "KiB", "MiB", "GiB", "TiB"];

/** bytes keeps three significant digits: 5.80 GiB, 48.0 MiB, 900 MiB. */
export function bytes(n: number): string {
  if (!(n >= 0)) return "?";
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return i === 0 ? `${n} B` : `${n.toFixed(n < 10 ? 2 : n < 100 ? 1 : 0)} ${units[i]}`;
}

/** progressText is "2.11 of 5.80 GiB": the unit appears once when both sides share it. */
export function progressText(item: Item, t: T): string {
  const done = bytes(item.completed);
  if (!(item.total > 0)) return item.completed > 0 ? done : "";
  const total = bytes(item.total);
  const unit = total.slice(total.indexOf(" "));
  return t("row.of", { done: done.endsWith(unit) ? done.slice(0, -unit.length) : done, total });
}

export function speed(bps: number): string {
  return bps > 0 ? `${bytes(Math.round(bps))}/s` : "";
}

export function eta(remaining: number, bps: number, t: T): string {
  if (!(bps > 0) || !(remaining > 0)) return "";
  let s = Math.round(remaining / bps);
  const h = Math.floor(s / 3600);
  s -= h * 3600;
  const m = Math.floor(s / 60);
  s -= m * 60;
  if (h > 99) return t("eta.long");
  return h > 0 ? t("eta.h", { h, m }) : m > 0 ? t("eta.m", { m, s }) : t("eta.s", { s });
}

export type FileKind = "video" | "audio" | "archive" | "image" | "document" | "program" | "file";

const kindByExt: Record<string, FileKind> = {
  mp4: "video", mkv: "video", mov: "video", avi: "video", webm: "video", m4v: "video", ts: "video", flv: "video", wmv: "video",
  mp3: "audio", flac: "audio", wav: "audio", aac: "audio", m4a: "audio", ogg: "audio", opus: "audio",
  zip: "archive", rar: "archive", "7z": "archive", tar: "archive", gz: "archive", tgz: "archive", bz2: "archive", xz: "archive", zst: "archive", iso: "archive",
  png: "image", jpg: "image", jpeg: "image", gif: "image", webp: "image", svg: "image", bmp: "image", heic: "image", avif: "image",
  pdf: "document", doc: "document", docx: "document", xls: "document", xlsx: "document", ppt: "document", pptx: "document", txt: "document", md: "document", epub: "document", csv: "document",
  exe: "program", msi: "program", dmg: "program", pkg: "program", deb: "program", rpm: "program", appimage: "program", apk: "program",
};

/** fileKind groups a file name by extension for its icon. */
export function fileKind(name: string): FileKind {
  const dot = name.lastIndexOf(".");
  if (dot < 0 || dot === name.length - 1) return "file";
  return kindByExt[name.slice(dot + 1).toLowerCase()] ?? "file";
}

/** baseName handles both / and \ separators. */
export function baseName(path: string): string {
  const i = Math.max(path.lastIndexOf("/"), path.lastIndexOf("\\"));
  return i >= 0 ? path.slice(i + 1) : path;
}

export function joinPath(dir: string, name: string): string {
  const sep = dir.includes("\\") && !dir.includes("/") ? "\\" : "/";
  return dir.endsWith(sep) ? dir + name : dir + sep + name;
}

/** parseSpeed reads "500K", "2M", "1.5 MB/s", or a byte count; "" is 0, and anything else null. */
export function parseSpeed(text: string): number | null {
  const trimmed = text.trim();
  if (!trimmed) return 0;
  const m = trimmed.toUpperCase().replace(/\/S$/, "").replace(/I?B$/, "").match(/^(\d+(?:\.\d+)?)\s*([KMG]?)$/);
  if (!m) return null;
  const shift = { "": 0, K: 10, M: 20, G: 30 }[m[2] as "" | "K" | "M" | "G"];
  const speed = Math.round(parseFloat(m[1]) * 2 ** shift);
  return Number.isSafeInteger(speed) ? speed : null;
}

/** parseOptionalConnections parses "" as 0 or an integer in [1, max], returning null on invalid input. */
export function parseOptionalConnections(text: string, max = 32): number | null {
  const trimmed = text.trim();
  if (!trimmed) return 0;
  if (!/^\d+$/.test(trimmed)) return null;
  const count = Number(trimmed);
  return count >= 1 && count <= max ? count : null;
}

export function canPause(item: Item): boolean {
  return item.status === Status.StatusQueued || item.status === Status.StatusRunning;
}

export function canResume(item: Item): boolean {
  return item.status === Status.StatusPaused;
}

/** awaitsRetry reports a download that lost its connection and starts again by itself. */
export function awaitsRetry(item: Item): boolean {
  return item.status === Status.StatusQueued && !!item.retryAt;
}

export function canRetry(item: Item): boolean {
  return (item.status === Status.StatusFailed || awaitsRetry(item)) && !item.duplicateOf;
}

/** canRefresh reports a stopped web download, which can go on with a fresh link. */
export function canRefresh(item: Item): boolean {
  return item.sourceKind !== SourceKind.SourceMagnet && (canRetry(item) || canResume(item));
}

/** canRestart reports a download that only the user may start over: its saved data goes. */
export function canRestart(item: Item): boolean {
  return canRefresh(item) && (item.recovery === Recovery.RecoveryRestartRequired || item.failure === Failure.FailureWebPage);
}

export function speedText(bps: number): string {
  if (!bps) return "";
  for (const [suffix, shift] of [["G", 30], ["M", 20], ["K", 10]] as const) {
    if (bps >= 2 ** shift && bps % 2 ** shift === 0) return `${bps / 2 ** shift}${suffix}`;
  }
  return String(bps);
}

export function looksLikeURL(text: string): boolean {
  return /^https?:\/\/\S+$/i.test(text.trim());
}

export function looksLikeMagnet(text: string): boolean {
  return /^magnet:/i.test(text.trim());
}

/** displayURL leaves out what can be secret: user info, the query, and magnet trackers. */
export function displayURL(text: string): string {
  try {
    const url = new URL(text);
    if (url.protocol === "magnet:") return `magnet:?xt=${url.searchParams.get("xt") ?? "…"}`;
    return `${url.origin}${url.pathname}${url.search && "?…"}`;
  } catch {
    return "";
  }
}

const dateFormats = {
  time: { hour: "2-digit", minute: "2-digit" },
  day: { month: "short", day: "numeric" },
  full: { dateStyle: "medium", timeStyle: "short" },
} as const;
const formatters = new Map<string, Intl.DateTimeFormat>();

/** dateText formats a service time. "short" is the time of day today, and the date otherwise. */
export function dateText(iso: string, style: "short" | "full", lang: string): string {
  const at = new Date(iso);
  if (Number.isNaN(at.getTime())) return "";
  const kind = style === "full" ? "full" : at.toDateString() === new Date().toDateString() ? "time" : "day";
  // Creating a formatter is slow enough to notice in a long list.
  let formatter = formatters.get(lang + kind);
  if (!formatter) formatters.set(lang + kind, formatter = new Intl.DateTimeFormat(lang, dateFormats[kind]));
  return formatter.format(at);
}

export function taskName(item: Item): string {
  return item.name || baseName(item.destination);
}

export function taskStatus(item: Item, t: T): string {
  switch (item.phase) {
    case Phase.PhaseMetadata: return t("status.retrievingMetadata");
    case Phase.PhaseWaitingPeers: return t("status.waitingPeers");
    case Phase.PhaseProxyBlocked: return t("status.proxyBlocked");
    default: return t(`status.${item.status}` as "status.queued");
  }
}

export function looksLikeCurl(text: string): boolean {
  return /^curl(\.exe)?\s/i.test(text.trim());
}
