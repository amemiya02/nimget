import { Failure, Recovery, SourceKind, type Item } from "./api";
import type { T } from "./i18n";

export function taskFailure(item: Item): Failure | "magnet-duplicate" | "magnet-unknown" {
  if (item.sourceKind === SourceKind.SourceMagnet) {
    if (item.duplicateOf) return "magnet-duplicate";
    if (item.failure === Failure.FailureNetwork) return Failure.FailureMagnetPeersStalled;
    return item.failure || "magnet-unknown";
  }
  if (item.failure) return item.failure;

  // Older records only have a diagnostic. Match known messages without displaying it.
  const error = item.error ?? "";
  if (/\bHTTP (401|403)\b/i.test(error)) return Failure.FailureAuthorization;
  if (/not enough free disk space|no space left on device|not enough space on the disk/i.test(error)) return Failure.FailureDiskSpace;
  if (/permission denied|access is denied/i.test(error)) return Failure.FailureFilesystemPermission;
  if (/HTTP (request timed out|server name lookup failed|network connection failed)|connection stalled|unexpected EOF/i.test(error)) return Failure.FailureNetwork;
  if (/unsupported HLS feature|live HLS playlists are not supported/i.test(error)) return Failure.FailureUnsupportedMedia;
  return Failure.$zero;
}

function httpStatus(item: Item, t: T): string {
  const code = /\bHTTP (\d{3})\b/.exec(item.error ?? "")?.[1];
  return code ? t("row.httpStatus", { code }) : "";
}

/** failureTitle says in one line why a download stopped. */
export function failureTitle(item: Item, t: T): string {
  if (item.recovery === Recovery.RecoveryRestartRequired) return t("reauth.restartRequired");
  const failure = taskFailure(item);
  if (!failure) return httpStatus(item, t) || t("failure.title.unknown");
  // Nothing but the diagnostic says why such a magnet failed.
  if (failure === "magnet-unknown" && item.error) return item.error;
  return t(`failure.title.${failure}`);
}

/** retryReason says why a download waits for a retry. A busy server has no failure, only an HTTP status. */
export function retryReason(item: Item, t: T): string {
  return taskFailure(item) ? failureTitle(item, t) : httpStatus(item, t);
}
