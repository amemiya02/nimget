import { captureHandoffPrefix, captureResultKey, readCaptureSettings } from "./capture-settings.js";
import { deliverHandoff, recordHandoffResult, supportsHandoff } from "./handoff.js";
import { ensurePaired, pairedCredential, readCredential } from "./pairing.js";
import { readWebsiteSession } from "./website-session.js";
import { wakeDesktop } from "./wake.js";

// A download that began as a form POST cannot be replayed by URL alone.
const requestWindowMs = 30_000;
const maxTrackedRequests = 256;
const requests = new Map();

function observeRequest({ url, method, timeStamp }) {
  requests.delete(url);
  if (requests.size >= maxTrackedRequests) requests.delete(requests.keys().next().value);
  requests.set(url, { method, timeStamp });
}

function postedRecently(...urls) {
  const now = Date.now();
  return urls.some((url) => {
    const request = requests.get(url);
    return request !== undefined && request.method !== "GET" && now - request.timeStamp < requestWindowMs;
  });
}

chrome.webRequest?.onBeforeRequest.addListener(observeRequest, {
  urls: ["http://*/*", "https://*/*"],
  types: ["main_frame", "sub_frame"],
});

// Earlier versions kept unresolved automatic handoffs for manual retry.
// Capture now either hands off or leaves the download with the browser.
void (async () => {
  const keys = await chrome.storage.local.getKeys();
  const stale = keys.filter((key) => key.startsWith(captureHandoffPrefix));
  if (stale.length > 0) await chrome.storage.local.remove(stale);
})().catch(() => {});

export function excluded(item, settings) {
  const downloadLinks = [item.url, item.finalUrl].filter(supportsHandoff).map((link) => new URL(link));
  const allLinks = [...downloadLinks, ...[item.referrer].filter(supportsHandoff).map((link) => new URL(link))];
  if (allLinks.some(({ hostname }) => {
    const host = hostname.replace(/\.$/, "");
    return settings.sites.some((site) => host === site || host.endsWith("." + site));
  })) return true;
  // Check only the filename and download URLs for file types, never the referrer page path.
  const names = [item.filename, ...downloadLinks.map(({ pathname }) => pathname)].filter(Boolean);
  return names.some((name) => {
    let candidate = name;
    try { candidate = decodeURIComponent(name); } catch { /* Use the browser's filename as presented. */ }
    return settings.types.some((type) => candidate.toLowerCase().endsWith("." + type));
  });
}

function eligible(item) {
  return !item.incognito && !item.byExtensionId && item.state !== "complete" &&
    supportsHandoff(item.url) && supportsHandoff(item.finalUrl || item.url) &&
    !postedRecently(item.url, item.finalUrl);
}

// url is where the download started, finalUrl the response that served the
// file. A client redirect such as <meta http-equiv="refresh"> starts the
// chain at an HTML page, so replaying url fetches that page instead of the file.
function sourceUrl(item) {
  return item.finalUrl || item.url;
}

function sameOriginReferer(item) {
  try {
    const { origin } = new URL(sourceUrl(item));
    return item.referrer && new URL(item.referrer).origin === origin ? origin + "/" : undefined;
  } catch {
    return undefined;
  }
}

// Holding suggest() keeps Chromium from showing a Save As dialog or writing
// the file while NimGet decides. Every path ends by releasing or canceling.
function downloadNamed(item, suggest) {
  let released = false;
  const release = () => {
    if (released) return;
    released = true;
    try { suggest(); } catch { /* The download is already gone. */ }
  };
  void considerDownload(item, release).catch(async () => {
    release();
    await showResult("captureLocalFailure").catch(() => {});
  });
  return true;
}

async function considerDownload(item, release) {
  const settings = await readCaptureSettings();
  if (!settings.enabled || !eligible(item) || excluded(item, settings)) return release();
  const credential = await readCredential() ?? await pairForCapture();
  if (!credential) {
    release();
    return showResult("capturePairingRequired");
  }

  let websiteSession = null;
  try {
    websiteSession = await readWebsiteSession({ url: sourceUrl(item), referer: sameOriginReferer(item) });
  } catch {
    /* Hand off without cookies; public downloads need none. */
  }
  const request = { handoffId: crypto.randomUUID(), url: sourceUrl(item) };
  const body = websiteSession ? { ...request, websiteSession } : request;
  let outcome = await captureReceipt(body, credential);
  if (outcome.reason === "unreachable" && await wakeDesktop()) outcome = await captureReceipt(body, credential);
  if (outcome.reason === "pairing") {
    // The pairing may have been deleted in NimGet; a revoked one stays revoked.
    const paired = await pairedCredential();
    if (paired) outcome = await captureReceipt(body, paired);
  }
  if (outcome.status !== "accepted") {
    release();
    const feedback = {
      unreachable: "captureDesktopUnavailable",
      pairing: "capturePairingRequired",
      unsupported: "captureUnsupported",
      local: "captureLocalFailure",
    }[outcome.reason] ?? "captureRejected";
    return showResult(feedback);
  }

  try {
    await chrome.downloads.cancel(item.id);
    await chrome.downloads.erase({ id: item.id });
  } catch {
    release();
    return showResult("captureCancelFailed");
  }
  release();
  const memoryOnly = outcome.receipt.websiteSessionPersistence === "memory-only";
  await showResult(memoryOnly ? "captureAcceptedMemoryOnly" : "captureAccepted", "✓");
}

// The first captured download pairs the extension, starting NimGet if needed.
async function pairForCapture() {
  try {
    if ((await ensurePaired()).status === "connected") return readCredential();
  } catch (error) {
    if (error.code === "DESKTOP_UNREACHABLE" && await wakeDesktop()) return pairedCredential();
  }
  return null;
}

async function captureReceipt(request, credential) {
  const submission = await deliverHandoff(request, credential);
  if (submission.reason !== "unreachable") return submission;
  // The first reply may have been lost. Only a receipt can confirm it.
  const lookup = await deliverHandoff(request, credential, { lookupOnly: true });
  if (lookup.status === "accepted" || lookup.reason === "unreachable") return lookup;
  // A failed lookup cannot tell us whether replaying with a new pairing is safe.
  return { status: "unconfirmed", reason: "lookupFailed" };
}

if (chrome.downloads && !chrome.downloads.onDeterminingFilename.hasListener(downloadNamed)) {
  chrome.downloads.onDeterminingFilename.addListener(downloadNamed);
}

function showResult(result, badge = "!") {
  return recordHandoffResult(captureResultKey, result, badge);
}
