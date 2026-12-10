import assert from "node:assert/strict";
import test from "node:test";

// Deterministic xorshift32 PRNG for reproducible property-based tests.
function makeGen(seed = 0x9e3779b9) {
  let state = seed >>> 0;
  const nextU32 = () => {
    state ^= state << 13;
    state ^= state >>> 17;
    state ^= state << 5;
    return state >>> 0;
  };
  const int = (n) => nextU32() % n;
  const bool = () => (nextU32() & 1) === 1;
  const oneOf = (arr) => arr[int(arr.length)];
  const alpha = (min, max) => {
    const chars = "abcdefghijklmnopqrstuvwxyz0123456789";
    const len = min + int(max - min + 1);
    let out = "";
    for (let i = 0; i < len; i++) out += chars[int(chars.length)];
    return out;
  };
  const host = () => `${alpha(3, 8)}.${oneOf(["example", "cdn", "downloads", "media"])}.${oneOf(["test", "org", "net"])}`;
  return { int, bool, oneOf, alpha, host };
}

function installChromeMock(overrides = {}) {
  const storage = {};
  globalThis.chrome = {
    storage: {
      local: {
        get: async (k) => ({ [k]: storage[k] }),
        getKeys: async () => Object.keys(storage),
        setAccessLevel: async () => {},
        set: async (entries) => { Object.assign(storage, entries); },
        remove: async (keys) => { for (const k of [keys].flat()) delete storage[k]; },
      },
    },
    permissions: { contains: async () => true },
    cookies: { getAll: async () => [] },
    action: {
      setBadgeBackgroundColor: async () => {},
      setBadgeText: async () => {},
      setTitle: async () => {},
    },
    i18n: { getMessage: (k) => k },
    tabs: { query: async () => [], update: async () => {} },
    downloads: {
      onDeterminingFilename: { addListener: () => {}, hasListener: () => false },
      cancel: async () => {},
      erase: async () => {},
    },
    webRequest: { onBeforeRequest: { addListener: () => {} } },
    ...overrides,
  };
  return storage;
}

test("property: excluded() never uses referrer pathname for file types (Assumption 4.5)", async (t) => {
  installChromeMock();
  t.after(() => { delete globalThis.chrome; });
  const { excluded } = await import("../../extension/capture.js?prop-excluded");
  const g = makeGen(4501);
  const exts = ["pdf", "zip", "dmg", "exe", "iso", "mp4", "tar", "png"];

  for (let trial = 0; trial < 250; trial++) {
    const blockedType = g.oneOf(exts);
    const otherType = g.oneOf(exts.filter((e) => e !== blockedType));
    const dlHost = g.host();
    const refHost = g.host();
    const file = `${g.alpha(4, 10)}.${otherType}`;
    const refPage = `https://${refHost}/viewer/${g.alpha(4, 10)}.${blockedType}`;
    const dlUrl = `https://${dlHost}/files/${file}`;
    const finalUrl = g.bool() ? dlUrl : "";

    const settings = { enabled: true, sites: [], types: [blockedType] };

    // Referrer path ending with blockedType MUST NOT exclude an unrelated download.
    assert.equal(
      excluded({ url: dlUrl, finalUrl, referrer: refPage, filename: file }, settings),
      false,
      `trial ${trial}: referrer pathname .${blockedType} falsely excluded ${file}`,
    );

    // Matching filename or download URL extension MUST exclude (including percent-encoded names).
    const encoded = g.bool() ? encodeURIComponent(`${g.alpha(3, 6)} 1.${blockedType}`) : `${g.alpha(3, 6)}.${blockedType}`;
    assert.equal(
      excluded({ url: dlUrl, finalUrl, referrer: refPage, filename: encoded }, settings),
      true,
      `trial ${trial}: matching filename ${encoded} was not excluded`,
    );

    // Malformed percent-encoding in filename must never throw.
    assert.doesNotThrow(() =>
      excluded({ url: dlUrl, finalUrl, referrer: refPage, filename: `bad%ZZ.${otherType}` }, settings),
    );

    // Site exclusion MUST match exact host or subdomain on download URL or referrer.
    const siteRoot = g.host();
    const subHost = g.bool() ? siteRoot : `${g.alpha(2, 5)}.${siteRoot}`;
    const siteSettings = { enabled: true, sites: [siteRoot], types: [] };
    assert.equal(
      excluded({ url: dlUrl, finalUrl, referrer: `https://${subHost}/page`, filename: file }, siteSettings),
      true,
      `trial ${trial}: excluded referrer site ${subHost} (rule ${siteRoot}) was not excluded`,
    );
    // Unrelated host sharing suffix without dot boundary ("evil" + siteRoot) MUST NOT match!
    const lookalike = `evil${siteRoot}`;
    assert.equal(
      excluded({ url: `https://${lookalike}/${file}`, finalUrl: "", referrer: `https://${lookalike}/`, filename: file }, siteSettings),
      false,
      `trial ${trial}: lookalike host ${lookalike} falsely matched site rule ${siteRoot}`,
    );
  }
});

test("property: deliverHandoff requires non-empty durable taskId and classifies failures (commit 3764213)", async (t) => {
  installChromeMock();
  t.after(() => { delete globalThis.chrome; });
  const { deliverHandoff, supportsHandoff } = await import("../../extension/handoff.js?prop-handoff");
  const g = makeGen(3764);

  // 1. supportsHandoff accepts only credential-free http/https URLs.
  for (let trial = 0; trial < 150; trial++) {
    const h = g.host();
    const p = `/${g.alpha(3, 10)}.bin`;
    assert.equal(supportsHandoff(`https://${h}${p}`), true);
    assert.equal(supportsHandoff(`http://${h}${p}`), true);
    assert.equal(supportsHandoff(`https://user:pass@${h}${p}`), false);
    assert.equal(supportsHandoff(`https://user@${h}${p}`), false);
    assert.equal(supportsHandoff(`ftp://${h}${p}`), false);
    assert.equal(supportsHandoff(`magnet:?xt=urn:btih:${g.alpha(40, 40)}`), false);
    assert.equal(supportsHandoff(`blob:https://${h}/${g.alpha(8, 8)}`), false);
  }

  // 2. Empty or whitespace-only taskId MUST be treated as unconfirmed, never accepted.
  const badPayloads = [{}, { taskId: "" }, { taskId: "   " }, { taskId: 12345 }, { taskId: null }];
  for (const payload of badPayloads) {
    const mockFetch = t.mock.method(globalThis, "fetch", async () => Response.json(payload, { status: 201 }));
    const res = await deliverHandoff({ handoffId: "h1", url: "https://example.test/a.bin" }, "cred");
    mockFetch.mock.restore();
    assert.equal(res.status, "unconfirmed", `payload ${JSON.stringify(payload)} should be unconfirmed`);
  }

  // 3. Non-empty trimmed taskId is accepted.
  for (let trial = 0; trial < 30; trial++) {
    const id = `task-${g.alpha(6, 12)}`;
    const mockFetch = t.mock.method(globalThis, "fetch", async () => Response.json({ taskId: id }, { status: 201 }));
    const res = await deliverHandoff({ handoffId: `h-${trial}`, url: `https://${g.host()}/f.zip` }, "cred");
    mockFetch.mock.restore();
    assert.equal(res.status, "accepted");
    assert.equal(res.receipt.taskId, id);
  }
});

test("property: readWebsiteSession drops oversized jars > 32 KiB and filters unsafe cookies (Assumption 4.7)", async (t) => {
  let mockCookies = [];
  installChromeMock({
    cookies: { getAll: async () => mockCookies },
  });
  t.after(() => { delete globalThis.chrome; });
  const { readWebsiteSession } = await import("../../extension/website-session.js?prop-session");
  const g = makeGen(4701);
  const future = Math.floor(Date.now() / 1000) + 3600;
  const past = Math.floor(Date.now() / 1000) - 60;

  for (let trial = 0; trial < 60; trial++) {
    const h = g.host();
    const isHttps = g.bool();
    const url = `${isHttps ? "https" : "http"}://${h}/dl.bin`;
    const referer = g.bool() ? `${isHttps ? "https" : "http"}://${h}/` : undefined;

    // Oversized jar (> 32 KiB) MUST return null rather than producing a rejected handoff.
    const bigVal = "v".repeat(4000);
    mockCookies = Array.from({ length: 10 }, (_, i) => ({
      name: `c${i}`, value: bigVal, expirationDate: future, secure: false, sameSite: "lax",
    }));
    assert.equal(await readWebsiteSession({ url, referer }), null, `trial ${trial}: oversized cookie jar was not dropped`);

    // Mixed valid and unsafe cookies: only eligible ones survive.
    mockCookies = [
      { name: "ok", value: g.alpha(6, 12), expirationDate: future, secure: false, sameSite: "lax" },
      { name: "expired", value: "x", expirationDate: past, secure: false, sameSite: "lax" },
      { name: "part", value: "x", expirationDate: future, partitionKey: { topLevelSite: "https://a.test" } },
      { name: "sec", value: "s", expirationDate: future, secure: true, sameSite: "lax" },
      { name: "strict", value: "t", expirationDate: future, secure: false, sameSite: "strict" },
      { name: "bad;name", value: "v", expirationDate: future, secure: false, sameSite: "lax" },
      { name: "badval", value: "a;b", expirationDate: future, secure: false, sameSite: "lax" },
    ];
    const session = await readWebsiteSession({ url, referer });
    assert.ok(session, `trial ${trial}: valid cookie should produce session`);
    assert.ok(session.cookie.includes("ok="));
    assert.ok(!session.cookie.includes("expired="));
    assert.ok(!session.cookie.includes("part="));
    assert.ok(!session.cookie.includes("bad;name"));
    assert.ok(!session.cookie.includes("badval="));
    assert.equal(session.cookie.includes("sec=s"), isHttps);
    assert.equal(session.cookie.includes("strict=t"), Boolean(referer));
  }
});

test("property: concurrent wakeDesktop() calls coalesce to a single wake attempt (Assumption 4.8)", async (t) => {
  const updates = [];
  let pingCalls = 0;
  installChromeMock({
    tabs: {
      query: async () => [{ id: 42, url: "https://example.test/" }],
      update: async (id, props) => { updates.push({ id, props }); },
    },
  });
  const mockFetch = t.mock.method(globalThis, "fetch", async () => {
    pingCalls++;
    await new Promise((r) => setTimeout(r, 10));
    return Response.json({ ok: true }, { status: 200 });
  });
  t.after(() => {
    mockFetch.mock.restore();
    delete globalThis.chrome;
  });

  const { wakeDesktop } = await import("../../extension/wake.js?prop-wake");
  const results = await Promise.all(Array.from({ length: 12 }, () => wakeDesktop()));
  assert.ok(results.every((r) => r === true), "all coalesced callers observe wake success");
  assert.equal(updates.length, 1, "exactly one tab navigation should occur across 12 concurrent wakes");
  assert.ok(pingCalls >= 1 && pingCalls <= 2, `expected coalesced ping polling, got ${pingCalls}`);
});
