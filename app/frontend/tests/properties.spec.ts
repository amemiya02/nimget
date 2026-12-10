import { expect, test, type Page } from "@playwright/test";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { mockDesktop } from "./desktop";

// Property-based & historical-regression invariants for the desktop frontend:
//   - Assumption 5.5 + i18n parity: en/zh key + placeholder parity and single-pass interpolation
//   - Assumption 5.4: parseSpeed safe-integer ceiling & AddDialog connection bounds
//   - Assumption 5.2: focused row checkbox does not suppress Cmd/Ctrl+F or Cmd/Ctrl+N; magnet drop accepted
//   - Commit cc279b9 + Assumption 5.3: mid-confirmation Queued -> Completed transition excludes task
//   - Commit 7dc5314 + Assumption 5.1: out-of-order delayed snapshots cannot overwrite newer queue state

function makeGen(seed = 5150) {
  let s = seed >>> 0;
  const u32 = () => {
    s ^= s << 13;
    s ^= s >>> 17;
    s ^= s << 5;
    return s >>> 0;
  };
  return {
    int: (n: number) => u32() % n,
    bool: () => (u32() & 1) === 1,
    alpha: (n: number) => Array.from({ length: n }, () => "abcdefghijklmnopqrstuvwxyz0123456789"[u32() % 36]).join(""),
  };
}

function makeTask(id: string, status: string, extra: Record<string, unknown> = {}) {
  return {
    id,
    url: `https://example.test/${id}.zip`,
    destination: `C:\\Downloads\\${id}.zip`,
    status,
    completed: status === "completed" ? 1024 : 0,
    total: 1024,
    priority: 0,
    createdAt: "2026-11-16T08:00:00Z",
    updatedAt: "2026-11-16T08:00:00Z",
    ...extra,
  };
}

async function emit(page: Page, events: { name: string; data?: unknown }[]) {
  await page.evaluate((evs) => {
    const { _wails } = window as typeof window & { _wails: { dispatchWailsEvent(event: unknown): void } };
    for (const ev of evs) _wails.dispatchWailsEvent(ev);
  }, events);
}

test("property: i18n dictionaries preserve 100% key and placeholder parity across en and zh", () => {
  const here = path.dirname(fileURLToPath(import.meta.url));
  const src = fs.readFileSync(path.resolve(here, "../src/i18n.tsx"), "utf8").replace(/\r\n/g, "\n");
  const extractBlock = (name: string) => {
    const match = src.match(new RegExp(`const ${name}(?::\\s*[^=]+)?\\s*=\\s*\\{([\\s\\S]*?)\\n\\};`));
    expect(match, `dictionary ${name} found`).toBeTruthy();
    const entries = new Map<string, string>();
    const re = /^\s*"([^"]+)":\s*"((?:\\.|[^"\\])*)"\s*,?\s*$/gm;
    let m: RegExpExecArray | null;
    while ((m = re.exec(match![1])) !== null) entries.set(m[1], m[2]);
    return entries;
  };
  const en = extractBlock("en");
  const zh = extractBlock("zh");
  expect(en.size).toBeGreaterThan(150);
  expect([...en.keys()].sort()).toEqual([...zh.keys()].sort());
  for (const [key, enVal] of en) {
    const zhVal = zh.get(key)!;
    const vars = (v: string) => [...v.matchAll(/\{([a-zA-Z0-9_]+)\}/g)].map((m) => m[1]).sort();
    expect(vars(zhVal), `placeholder mismatch for i18n key "${key}"`).toEqual(vars(enVal));
  }
});

test("property: single-pass i18n interpolation resists placeholder injection (Assumption 5.5)", async ({ page }) => {
  // Craft a task whose filename literally contains another template token like "{count}" or "{file}".
  const evil = makeTask("inj", "paused", { destination: "C:\\Downloads\\report-{other}-{file}.zip" });
  await mockDesktop(page, { List: () => [evil] });
  await page.goto("/");
  await expect(page.getByRole("checkbox", { name: "Select report-{other}-{file}.zip", exact: true })).toBeVisible();
});

test("property: checkbox focus never blocks Cmd/Ctrl+F or Cmd/Ctrl+N and magnet drop opens add dialog (Assumption 5.2)", async ({ page }) => {
  await mockDesktop(page, { List: () => [makeTask("one", "queued")] });
  await page.goto("/");
  const cb = page.getByRole("checkbox", { name: "Select one.zip", exact: true });
  await cb.focus();
  await expect(cb).toBeFocused();
  const mod = process.platform === "darwin" ? "Meta" : "Control";
  await page.keyboard.press(`${mod}+f`);
  await expect(page.getByPlaceholder("Search downloads")).toBeFocused();

  await cb.focus();
  await page.keyboard.press(`${mod}+n`);
  await expect(page.getByRole("dialog", { name: "New download" })).toBeVisible();
  await page.keyboard.press("Escape");

  // Dropping a magnet link onto the window opens AddDialog prefilled with the magnet link.
  const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567";
  const dataTransfer = await page.evaluateHandle((link) => {
    const dt = new DataTransfer();
    dt.setData("text/plain", link);
    return dt;
  }, magnet);
  await page.locator(".shell").dispatchEvent("drop", { dataTransfer });
  const dialog = page.getByRole("dialog", { name: "New download" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("textbox").first()).toHaveValue(magnet);
});

test("property: Queued -> Completed transition mid-confirm excludes task from bulk removal (commit cc279b9 & Assumption 5.3)", async ({ page }) => {
  const g = makeGen(2799);
  for (let trial = 0; trial < 3; trial++) {
    const idA = `a-${g.alpha(4)}`;
    const idB = `b-${g.alpha(4)}`;
    const taskA = makeTask(idA, "queued");
    const taskB = makeTask(idB, "queued");
    const removed: string[] = [];
    await mockDesktop(page, {
      List: () => [taskA, taskB],
      ApplyTaskAction: (action, ids) => {
        expect(action).toBe("remove-records");
        removed.push(...(ids as string[]));
        return (ids as string[]).map((id) => ({ id }));
      },
    });
    await page.goto("/");
    await page.getByRole("checkbox", { name: `Select ${idA}.zip`, exact: true }).click();
    await page.getByRole("checkbox", { name: `Select ${idB}.zip`, exact: true }).click();
    await page.getByRole("button", { name: "Remove (2 of 2)" }).click();
    const confirm = page.getByRole("dialog", { name: "Remove selected downloads?" });
    await expect(confirm).toBeVisible();

    // Task A finishes while the confirmation modal is open!
    await emit(page, [{ name: "download", data: { type: "completed", item: { ...taskA, status: "completed", completed: 1024 }, sequence: 10 + trial } }]);
    await confirm.getByRole("button", { name: "Remove records only" }).click();
    expect(removed).toEqual([idB]);
  }
});

test("property: out-of-order queue snapshots never overwrite newer sequenced state (commit 7dc5314 & Assumption 5.1)", async ({ page }) => {
  const g = makeGen(7314);
  let releaseStale!: () => void;
  let calls = 0;
  const t1 = makeTask("alpha", "running", { completed: 100, total: 1000 });
  await mockDesktop(page, {
    QueueSnapshot: async () => {
      calls++;
      if (calls === 1) {
        return { items: [t1], sequence: 5 };
      }
      // Second snapshot is artificially stale (sequence 3) and delayed.
      await new Promise<void>((r) => { releaseStale = r; });
      return { items: [{ ...t1, status: "queued", completed: 0 }], sequence: 3 };
    },
  });
  await page.goto("/");
  await expect(page.getByRole("listitem").filter({ hasText: "alpha.zip" })).toContainText("10%");

  // Push a randomized ascending sequence of progress events up to sequence 12.
  const events = [];
  let pct = 100;
  for (let seq = 6; seq <= 12; seq++) {
    pct = Math.min(900, pct + 50 + g.int(80));
    events.push({ name: "download", data: { type: "progress", item: { ...t1, completed: pct }, sequence: seq } });
  }
  await emit(page, events);
  const wantPct = `${Math.floor((pct / 1000) * 100)}%`;
  await expect(page.getByRole("listitem").filter({ hasText: "alpha.zip" })).toContainText(wantPct);

  // Even if a stale event with sequence <= 12 arrives, UI must ignore it.
  await emit(page, [{ name: "download", data: { type: "progress", item: { ...t1, completed: 10 }, sequence: 4 } }]);
  await expect(page.getByRole("listitem").filter({ hasText: "alpha.zip" })).toContainText(wantPct);
  if (releaseStale) releaseStale();
});

test("property: AddDialog rejects unsafe connections and huge speed limits (Assumption 5.4)", async ({ page }) => {
  await mockDesktop(page, { List: () => [] });
  await page.goto("/");
  await page.getByRole("button", { name: "New download", exact: true }).first().click();
  const dialog = page.getByRole("dialog", { name: "New download" });
  await dialog.getByRole("textbox").first().fill("https://example.test/archive.zip");
  await dialog.getByRole("button", { name: "Options" }).click();
  await dialog.getByLabel("Connections").fill("99");
  await dialog.getByLabel("Speed limit").fill("99999999999999999999G");
  await dialog.getByRole("button", { name: "Download", exact: true }).click();
  await expect(dialog).toBeVisible();
  await expect(dialog.locator(".form-error")).toBeVisible();
});

test("property: queue density toggle switches cleanly between comfortable and compact rows", async ({ page }) => {
  await mockDesktop(page, {
    List: () => [makeTask("dense-1", "running", { completed: 512 }), makeTask("dense-2", "completed")],
    Settings: () => ({
      maxConcurrent: 4, connections: 8, hostConnections: 8, speedLimit: 0, torrentUploadLimit: 512 * 1024,
      schedule: { speedRules: [] }, proxy: { mode: "system" }, sites: [], extensions: { autoConnect: true },
      desktop: { language: "en", notifications: true, clipboardMonitor: false, checkUpdates: true, askDirectory: false, openWhenDone: false },
    }),
    WhenDone: () => "",
    SaveSettings: (s) => s,
  });
  await page.goto("/");
  const row = page.locator(".row").first();
  const comfortableHeight = (await row.boundingBox())!.height;
  expect(comfortableHeight).toBeGreaterThanOrEqual(52);

  await page.getByRole("button", { name: /Settings/i }).click();
  const dialog = page.getByRole("dialog", { name: "Settings" });
  await dialog.getByRole("radio", { name: "Compact" }).click();
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toBeHidden();
  await expect(page.locator("html")).toHaveAttribute("data-density", "compact");

  const compactHeight = (await row.boundingBox())!.height;
  expect(compactHeight).toBeLessThan(comfortableHeight);
  expect(compactHeight).toBeLessThanOrEqual(46);
});
