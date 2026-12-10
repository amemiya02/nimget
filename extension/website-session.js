const draftPrefix = "websiteSessionDraft:";
const snapshotPrefix = "websiteSessionSnapshot:";
const draftLifetime = 15 * 60 * 1000;
const snapshotLifetime = 24 * 60 * 60;

export const websiteSessionPrompt = "website-session.html";

export function websiteSessionPermission(link) {
  const { protocol, hostname } = new URL(link);
  // Chromium checks permission against a cookie's host and its Secure flag,
  // without the download URL's port. HTTPS can use both kinds of cookies.
  const origins = [protocol + "//" + hostname + "/*"];
  if (protocol === "https:") origins.push("http://" + hostname + "/*");
  return { permissions: ["cookies"], origins };
}

// Call directly from an explicit permission button's click handler.
export function requestWebsiteSessionPermission(link) {
  return chrome.permissions.request(websiteSessionPermission(link));
}

// A read-only check also works outside a user gesture.
export function hasWebsiteSessionPermission(link) {
  return chrome.permissions.contains(websiteSessionPermission(link));
}

export async function createWebsiteSessionDraft(handoffId, info, tabId, scope) {
  const { origin } = new URL(info.linkUrl);
  const sameOrigin = (link) => {
    try {
      return new URL(link).origin === origin;
    } catch {
      return false;
    }
  };
  // Include only an origin referrer for same-origin navigation.
  const referer = sameOrigin(info.pageUrl) && (!info.frameUrl || sameOrigin(info.frameUrl)) ? origin + "/" : undefined;
  const draft = { url: info.linkUrl, referer, tabId, scope, createdAt: Date.now() };
  await chrome.storage.session.set({ [draftPrefix + handoffId]: draft });
}

async function readSessionEntry(prefix, handoffId, isFresh) {
  const key = prefix + handoffId;
  const { [key]: value } = await chrome.storage.session.get(key);
  if (value && isFresh(value)) return value;
  await chrome.storage.session.remove(key);
  return null;
}

export function readWebsiteSessionDraft(handoffId) {
  return readSessionEntry(draftPrefix, handoffId, (draft) => Date.now() - draft.createdAt < draftLifetime);
}

export function removeWebsiteSessionDraft(handoffId) {
  return chrome.storage.session.remove(draftPrefix + handoffId);
}

export async function readWebsiteSession({ url, referer, tabId }) {
  if (!await hasWebsiteSessionPermission(url)) return null;
  // A browser download has no tab. Without one, read the regular profile's
  // store; automatic capture never takes incognito downloads.
  let storeId;
  if (tabId !== undefined) {
    const stores = await chrome.cookies.getAllCookieStores();
    storeId = stores.find(({ tabIds }) => tabIds.includes(tabId))?.id;
    if (!storeId) return null;
  }
  const candidates = await chrome.cookies.getAll(storeId ? { url, storeId } : { url });
  const now = Math.floor(Date.now() / 1000);
  const secure = new URL(url).protocol === "https:";
  const cookies = [];
  let expiresAt = now + snapshotLifetime;
  for (const cookie of candidates) {
    if (cookie.partitionKey || (cookie.secure && !secure) || (cookie.sameSite === "strict" && !referer)) continue;
    if (cookie.expirationDate !== undefined && Math.floor(cookie.expirationDate) <= now) continue;
    if (!validCookie(cookie)) continue;
    cookies.push(`${cookie.name}=${cookie.value}`);
    if (cookie.expirationDate !== undefined) expiresAt = Math.min(expiresAt, Math.floor(cookie.expirationDate));
  }
  if (cookies.length === 0) return null;
  const cookieHeader = cookies.join("; ");
  // Match NimGet's 32 KiB handoff cookie limit so an oversized jar drops only the
  // session rather than causing the entire handoff request to be rejected.
  if (new TextEncoder().encode(cookieHeader).length > 32 * 1024) return null;
  return { cookie: cookieHeader, referer, userAgent: navigator.userAgent, expiresAt };
}

function validCookie({ name, value }) {
  // Browser storage can contain values that cannot safely form a Cookie
  // header. Keep valid quoted values and reject delimiters inside a value.
  const unquoted = value.startsWith('"') && value.endsWith('"') ? value.slice(1, -1) : value;
  return /^[!#$%&'*+.^_`|~0-9A-Za-z-]+$/.test(name) && /^[\x21\x23-\x2b\x2d-\x3a\x3c-\x5b\x5d-\x7e]*$/.test(unquoted);
}

export function saveWebsiteSessionSnapshot(handoffId, session) {
  return chrome.storage.session.set({ [snapshotPrefix + handoffId]: session });
}

export function readWebsiteSessionSnapshot(handoffId) {
  return readSessionEntry(snapshotPrefix, handoffId, (session) => session.expiresAt > Math.floor(Date.now() / 1000));
}

export function removeWebsiteSessionSnapshot(handoffId) {
  return chrome.storage.session.remove(snapshotPrefix + handoffId);
}
