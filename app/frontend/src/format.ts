import type { T } from "./i18n";
import { Phase, Recovery, Status, type Item } from "./api";

const units = ["B", "KiB", "MiB", "GiB", "TiB"];

export function bytes(n: number): string {
  if (!(n >= 0)) return "?";
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return i === 0 ? `${n} B` : `${n.toFixed(n < 10 ? 2 : 1)} ${units[i]}`;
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

/** parseSpeed reads "500K", "2M", "1.5 MB/s", or a byte count; "" is 0. */
export function parseSpeed(text: string): number {
  const trimmed = text.trim();
  if (!trimmed) return 0;
  const m = trimmed.toUpperCase().replace(/\/S$/, "").replace(/I?B$/, "").match(/^(\d+(?:\.\d+)?)\s*([KMG]?)$/);
  if (!m) throw new Error(`Invalid speed "${text}"; use for example 500K or 2M`);
  const shift = { "": 0, K: 10, M: 20, G: 30 }[m[2] as "" | "K" | "M" | "G"];
  const speed = Math.round(parseFloat(m[1]) * 2 ** shift);
  if (!Number.isSafeInteger(speed)) throw new RangeError(`Speed "${text}" is too large`);
  return speed;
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
  return item.status === Status.StatusPaused && item.recovery !== Recovery.RecoveryRestartRequired;
}

export function canRetry(item: Item): boolean {
  return item.status === Status.StatusFailed && !item.duplicateOf && item.recovery !== Recovery.RecoveryRestartRequired;
}

export function canRemove(item: Item): boolean {
  return item.status !== Status.StatusRunning;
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
