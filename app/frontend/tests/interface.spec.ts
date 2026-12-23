import { expect, test, type Page } from "@playwright/test";
import { mockDesktop } from "./desktop";

const mod = process.platform === "darwin" ? "Meta" : "Control";

function task(id: string, status: string, extra: Record<string, unknown> = {}) {
  return {
    id, status,
    url: `https://example.test/${id}.zip`,
    destination: `/downloads/${id}.zip`,
    completed: status === "completed" ? 1024 : 0,
    total: 1024, priority: 0,
    createdAt: "2026-11-16T08:00:00Z", updatedAt: "2026-11-16T08:00:00Z",
    ...extra,
  };
}

async function emit(page: Page, name: string, data: unknown) {
  await page.evaluate(([name, data]) => {
    const { _wails } = window as typeof window & { _wails: { dispatchWailsEvent(event: unknown): void } };
    _wails.dispatchWailsEvent({ name, data });
  }, [name, data] as const);
}

test("does not call a loading queue empty", async ({ page }) => {
  let finish!: () => void;
  const loading = new Promise<void>((resolve) => { finish = resolve; });
  await mockDesktop(page, { QueueSnapshot: () => loading.then(() => ({ items: [], sequence: 0 })) });
  await page.goto("/");
  await expect(page.locator("[aria-busy=true]").getByRole("status")).toHaveText("Loading…");
  await expect(page.getByText("No downloads yet")).toHaveCount(0);
  await expect(page.getByText("0 items", { exact: true })).toHaveCount(0);
  await expect(page.getByText("No active downloads")).toHaveCount(0);
  finish();
  await expect(page.getByText("No downloads yet")).toBeVisible();
  await expect(page.getByText("0 items", { exact: true })).toBeVisible();
  await expect(page.locator("[aria-busy=true]")).toHaveCount(0);
});

test("explains a service that did not start and copies its error", async ({ page }) => {
  const error = "listen tcp 127.0.0.1:9245: bind: address already in use";
  let copied: unknown;
  await mockDesktop(page, {
    State: () => ({ version: "test", defaultDirectory: "/downloads", autostart: false, error }),
    QueueSnapshot: () => { throw new Error("the download service is not running"); },
    SetClipboard: (text) => { copied = text; },
  });
  await page.goto("/");
  const problem = page.getByRole("main").getByRole("alert");
  await expect(problem.getByRole("heading", { name: "The download service is not running" })).toBeVisible();
  await expect(problem).toContainText(error);
  await expect(page.getByText("No downloads yet")).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Notifications" })).toHaveText("");
  await expect(page.getByRole("button", { name: "New download" })).toBeDisabled();
  await expect(page.getByRole("textbox", { name: "Search downloads" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Resume all" })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Pause all" })).toBeDisabled();
  await problem.getByRole("button", { name: "Copy error message" }).press("Enter");
  await expect(problem.getByRole("button", { name: "Copied" })).toBeFocused();
  expect(copied).toBe(error);
});

test("groups the queue by status in the order the user needs it", async ({ page }) => {
  const at = (minute: number) => `2026-11-16T08:${String(minute).padStart(2, "0")}:00Z`;
  const running = task("running-old", "running", { createdAt: at(2) });
  await mockDesktop(page, {
    List: () => [
      task("done-first", "completed", { createdAt: at(9), updatedAt: at(10) }),
      task("paused-old", "paused", { createdAt: at(1) }),
      task("queued-new", "queued", { createdAt: at(8) }),
      task("failed-old", "failed", { createdAt: at(3) }),
      task("running-new", "running", { createdAt: at(7) }),
      task("done-last", "completed", { createdAt: at(1), updatedAt: at(30) }),
      task("queued-high", "queued", { createdAt: at(9), priority: 1 }),
      task("paused-new", "paused", { createdAt: at(6) }),
      task("queued-old", "queued", { createdAt: at(4) }),
      task("failed-new", "failed", { createdAt: at(5) }),
      running,
    ],
  });
  await page.goto("/");
  const main = page.getByRole("main");
  const names = main.locator(".name");
  const order = [
    "running-old", "running-new", "queued-high", "queued-old", "queued-new", "failed-new", "failed-old",
    "paused-new", "paused-old", "done-last", "done-first",
  ].map((id) => `${id}.zip`);
  await expect(names).toHaveText(order);
  await expect(main.getByRole("heading", { level: 2 })).toHaveText(["Downloading 2", "Queued 3", "Failed 2", "Paused 2", "Completed 2"]);

  await emit(page, "download", { type: "progress", item: { ...running, completed: 512 }, sequence: 1 });
  await expect(main.getByRole("listitem").first()).toContainText("50%");
  await expect(names).toHaveText(order);
  await emit(page, "download", { type: "updated", item: { ...running, status: "completed", updatedAt: at(40) }, sequence: 2 });
  await expect(names.nth(8)).toHaveText("running-old.zip");

  await page.getByRole("button", { name: /^Paused/ }).click();
  await expect(names).toHaveText(["paused-new.zip", "paused-old.zip"]);
  await expect(main.getByRole("heading", { level: 2 })).toHaveCount(0);
});

test("fits the smallest window", async ({ page }) => {
  await page.setViewportSize({ width: 820, height: 500 });
  await mockDesktop(page, {
    List: () => [task("a-long-unbroken-name-".repeat(12), "running", { completed: 512 }), ...Array.from({ length: 20 }, (_, i) => task(`task-${i}`, "failed"))],
  });
  await page.goto("/");
  const row = page.getByRole("main").getByRole("listitem").first();
  await expect(row).toBeVisible();
  const add = (await page.getByRole("button", { name: "New download" }).boundingBox())!;
  expect(add.height).toBeGreaterThanOrEqual(32);
  await expect(page.getByRole("button", { name: "Settings" })).toBeInViewport({ ratio: 1 });
  await expect(row.getByRole("button", { name: /^Pause for/ })).toBeInViewport({ ratio: 1 });
  await expect(row.getByRole("button", { name: /^More actions for/ })).toBeInViewport({ ratio: 1 });
  expect((await row.boundingBox())!.height).toBe(60);
  const still = page.getByRole("main").getByRole("listitem").nth(1);
  expect((await still.boundingBox())!.height).toBe(44);
  expect((await still.locator(".row-check").boundingBox())!.height).toBeGreaterThanOrEqual(43); // the row's line takes one
  expect(await page.locator(".list").evaluate((list) => list.scrollWidth - list.clientWidth)).toBe(0);

  // The bulk actions replace the column labels in place.
  const top = (await row.boundingBox())!.y;
  await page.getByRole("checkbox", { name: "Select all matching tasks" }).check();
  await expect(page.getByRole("button", { name: "Clear", exact: true })).toBeInViewport({ ratio: 1 });
  expect((await row.boundingBox())!.y).toBe(top);
});

test("counts down to an automatic retry and retries at once on request", async ({ page }) => {
  await page.clock.install({ time: "2026-11-16T08:00:00Z" });
  const retried: unknown[] = [];
  await mockDesktop(page, {
    List: () => [
      task("lost", "queued", { failure: "network", error: "HTTP network connection failed", retryAt: "2026-11-16T08:00:42Z", completed: 256 }),
      task("busy", "queued", { error: "download: HTTP 503", retryAt: "2026-11-16T08:02:00Z" }),
    ],
    Retry: (id) => { retried.push(id); },
  });
  await page.goto("/");
  const lost = page.getByRole("listitem").filter({ hasText: "lost.zip" });
  await expect(lost).toContainText(/Retrying in 4\d s/);
  await expect(lost).toContainText("Connection failed");
  await expect(lost).toContainText("25%");
  const busy = page.getByRole("listitem").filter({ hasText: "busy.zip" });
  await expect(busy).toContainText("The server returned HTTP 503");
  await page.clock.runFor(20_000);
  await expect(lost).toContainText(/Retrying in [12]\d s/);
  await page.clock.runFor(30_000);
  // After that time the download can still wait for a slot or for the queue window.
  await expect(lost).toContainText("Queued");
  await expect(lost).not.toContainText("Retrying");

  await busy.hover();
  await expect(busy.getByRole("button", { name: "Pause for busy.zip" })).toBeVisible();
  await busy.getByRole("button", { name: "Retry now for busy.zip" }).click();
  await expect.poll(() => retried).toEqual(["busy"]);
  await lost.getByRole("button", { name: "Details for lost.zip" }).press("Enter");
  await page.getByRole("dialog", { name: "Download details" }).getByRole("button", { name: "Retry now" }).press("Enter");
  await expect.poll(() => retried).toEqual(["busy", "lost"]);
});

test("operates the header menu by keyboard", async ({ page }) => {
  await mockDesktop(page);
  await page.goto("/");
  const more = page.getByRole("button", { name: "More", exact: true });
  await more.press("Enter");
  const menu = page.getByRole("menu", { name: "More" });
  const items = menu.getByRole("menuitem").or(menu.getByRole("menuitemradio"));
  await expect(more).toHaveAttribute("aria-expanded", "true");
  await expect(items.first()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(items.nth(1)).toBeFocused();
  await page.keyboard.press("End");
  await expect(items.last()).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(items.first()).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(items.last()).toBeFocused();
  await page.keyboard.press("Home");
  await expect(items.first()).toBeFocused();
  await page.keyboard.press("b");
  await expect(menu.getByRole("menuitem", { name: /^Back up/ })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(more).toBeFocused();

  await more.press("Enter");
  await page.keyboard.press("Tab");
  await expect(menu).toHaveCount(0);
  await more.press("Enter");
  await page.keyboard.press("b");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", { name: "Back up queue with source URLs?" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(more).toBeFocused();
});

test("copies a source link without showing its query or offering it as a download", async ({ page }) => {
  const url = "https://example.test/private.zip?token=secret";
  const copied: unknown[] = [];
  await mockDesktop(page, {
    List: () => [task("private", "paused", { url })],
    SetClipboard: (text) => { copied.push(text); },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "Details for private.zip" }).press("Enter");
  const details = page.getByRole("dialog", { name: "Download details" });
  await expect(details).toContainText("https://example.test/private.zip?…");
  await expect(details).not.toContainText("secret");
  await details.getByRole("button", { name: "Copy source link" }).press("Enter");
  await expect(details.getByRole("button", { name: "Copied" })).toBeVisible();
  expect(copied).toEqual([url]);
  await page.keyboard.press("Escape");

  const notices = page.getByRole("region", { name: "Notifications" });
  await emit(page, "clipboard", url);
  await emit(page, "clipboard", "https://example.test/other.zip");
  await expect(notices).toContainText("https://example.test/other.zip");
  await expect(notices).not.toContainText("private.zip");
});

test("previews the theme and the language and puts them back on Cancel", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  const settings = { desktop: { language: "en" }, schedule: {} };
  await mockDesktop(page, { Settings: () => settings, SaveSettings: (next) => next });
  await page.goto("/");
  const html = page.locator("html");
  await expect(html).toHaveAttribute("data-resolved-theme", "light");
  await page.getByRole("button", { name: "Settings" }).press("Enter");
  await page.getByRole("dialog", { name: "Settings" }).getByRole("radio", { name: "Dark" }).check();
  await expect(html).toHaveAttribute("data-resolved-theme", "dark");
  await page.getByLabel("Language").selectOption("zh-CN");
  await page.getByRole("dialog", { name: "设置" }).getByRole("button", { name: "取消" }).press("Enter");
  await expect(html).toHaveAttribute("data-resolved-theme", "light");
  await expect(html).toHaveAttribute("lang", "en");
  expect(await page.evaluate(() => localStorage.getItem("theme"))).toBeNull();

  await page.getByRole("button", { name: "Settings" }).press("Enter");
  const dialog = page.getByRole("dialog", { name: "Settings" });
  await dialog.getByRole("radio", { name: "Dark" }).check();
  await dialog.getByRole("button", { name: "Save" }).press("Enter");
  await expect(dialog).toHaveCount(0);
  await expect(html).toHaveAttribute("data-resolved-theme", "dark");
  expect(await page.evaluate(() => localStorage.getItem("theme"))).toBe("dark");
});

test("selects ranges and everything by keyboard", async ({ page }) => {
  await mockDesktop(page, { List: () => ["a", "b", "c", "d", "e"].map((id) => task(id, "queued")) });
  await page.goto("/");
  await expect(page.getByRole("listitem")).toHaveCount(5);
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("listitem").first()).toBeFocused();
  await page.keyboard.press("Shift+ArrowDown");
  await page.keyboard.press("Shift+ArrowDown");
  await expect(page.getByText("3 selected", { exact: true })).toBeVisible();
  await page.keyboard.press("Shift+ArrowUp");
  await expect(page.getByText("2 selected", { exact: true })).toBeVisible();
  await page.keyboard.press(`${mod}+a`);
  await expect(page.getByText("5 selected", { exact: true })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("checkbox", { checked: true })).toHaveCount(0);
  await expect(page.getByRole("listitem").nth(1)).toBeFocused();
});

test("starts a new range after Escape and a click", async ({ page }) => {
  await mockDesktop(page, { List: () => ["a", "b", "c", "d", "e", "f"].map((id) => task(id, "queued")) });
  await page.goto("/");
  const rows = page.getByRole("listitem");
  await rows.nth(0).locator(".name").click();
  await page.keyboard.press("Shift+ArrowDown");
  await page.keyboard.press("Escape");
  await rows.nth(4).locator(".name").click();
  await page.keyboard.press("Shift+ArrowDown");
  await expect(page.getByText("2 selected", { exact: true })).toBeVisible();
  // Without Escape, a click ends the range too.
  await rows.nth(1).locator(".name").click();
  await page.keyboard.press("Shift+ArrowDown");
  await expect(page.getByText("2 selected", { exact: true })).toBeVisible();
  await expect(rows.nth(1).getByRole("checkbox")).toBeChecked();
  await expect(rows.nth(2).getByRole("checkbox")).toBeChecked();
});

test("removes ticked downloads with the Delete key", async ({ page }) => {
  await mockDesktop(page, { List: () => ["a", "b"].map((id) => task(id, "queued")) });
  await page.goto("/");
  await page.getByRole("checkbox", { name: "Select b.zip" }).click();
  await page.keyboard.press("Delete");
  await expect(page.getByRole("dialog", { name: "Remove selected downloads?" })).toContainText("1 of 1");
});

test("asks again before it deletes a file that finished while the dialog was open", async ({ page }) => {
  const calls: unknown[][] = [];
  const running = task("a", "running", { completed: 1000 });
  await mockDesktop(page, { List: () => [running], Delete: (...args) => { calls.push(args); } });
  await page.goto("/");
  await page.getByRole("listitem").focus();
  await page.keyboard.press("Delete");
  const dialog = page.getByRole("dialog", { name: "Delete this download?" });
  await dialog.getByRole("checkbox", { name: "Also delete the partial data" }).check();
  await emit(page, "download", { type: "updated", item: { ...running, status: "completed", completed: 1024 }, sequence: 1 });
  await expect(dialog.getByRole("checkbox", { name: "Also delete the file" })).not.toBeChecked();
  await dialog.getByRole("button", { name: "Delete", exact: true }).click();
  await expect.poll(() => calls).toEqual([["a", false]]);
});

test("keeps the cursor in place when the user pauses one download after another", async ({ page }) => {
  const items = Array.from({ length: 3000 }, (_, i) => task(`t${String(i).padStart(4, "0")}`, "queued", { createdAt: new Date(1.79e12 + i * 1000).toISOString() }));
  const paused: unknown[] = [];
  let sequence = 0;
  const update = (item: object) => emit(page, "download", { type: "updated", item, sequence: ++sequence });
  await mockDesktop(page, { List: () => items, Pause: (id) => { paused.push(id); } });
  await page.goto("/");
  const row = (name: string) => page.getByRole("listitem").filter({ hasText: name });
  await expect(row("t0000.zip")).toBeVisible();
  for (let i = 0; i < 3; i++) await page.keyboard.press("ArrowDown");
  await expect(row("t0002.zip")).toBeFocused();

  await page.keyboard.press("Space");
  await expect.poll(() => paused).toEqual(["t0002"]);
  await update({ ...items[2], status: "paused" });
  await expect(row("t0003.zip")).toBeFocused();
  await row("t0003.zip").getByRole("button", { name: /^Pause for/ }).press("Enter");
  await expect.poll(() => paused).toEqual(["t0002", "t0003"]);
  await update({ ...items[3], status: "paused" });
  await expect(row("t0004.zip")).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(row("t0005.zip")).toBeFocused();

  // A download that finishes by itself does not take the cursor thousands of rows away.
  await update({ ...items[5], status: "completed" });
  await expect(row("t0006.zip")).toBeFocused();
});

test("the cursor takes the next row of a short list after a pause", async ({ page }) => {
  const items = ["a", "b", "c"].map((id) => task(id, "queued"));
  const paused: unknown[] = [];
  await mockDesktop(page, { List: () => items, Pause: (id) => { paused.push(id); } });
  await page.goto("/");
  await expect(page.getByRole("listitem")).toHaveCount(3);
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Space");
  await emit(page, "download", { type: "updated", item: { ...items[0], status: "paused" }, sequence: 1 });
  await expect(page.getByRole("listitem").filter({ hasText: "b.zip" })).toBeFocused();
  await page.keyboard.press("Space");
  await expect.poll(() => paused).toEqual(["a", "b"]); // the row with the focus, not the one just paused
});

for (const [view, status, action, key] of [["Active", "queued", "Pause", "Space"], ["Paused", "paused", "Resume", "Space"], ["Failed", "failed", "Retry", "button"]] as const) {
  test(`the cursor takes the next row when the user's action empties a place in ${view}`, async ({ page }) => {
    const items = ["a", "b", "c", "d"].map((id) => task(id, status));
    const calls: unknown[] = [];
    await mockDesktop(page, { List: () => items, [action]: (id) => { calls.push(id); } });
    await page.goto("/");
    await page.getByRole("button", { name: new RegExp(`^${view}`) }).click();
    const rows = page.getByRole("listitem");
    await expect(rows).toHaveCount(4);
    await rows.nth(1).focus();
    if (key === "Space") await page.keyboard.press("Space");
    else await rows.nth(1).getByRole("button", { name: /^Retry for/ }).press("Enter");
    await expect.poll(() => calls.length).toBe(1);
    const nextName = await rows.nth(2).locator(".name").innerText();
    const moved = { active: "paused", paused: "queued", failed: "queued" }[view.toLowerCase()];
    await emit(page, "download", { type: "updated", item: { ...items.find(({ id }) => id === calls[0]), status: moved }, sequence: 1 });
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(1)).toBeFocused();
    await expect(rows.nth(1)).toContainText(nextName);
    await page.keyboard.press("ArrowDown");
    await expect(rows.nth(2)).toBeFocused();
  });
}

test("pausing everything keeps the cursor and the list in place", async ({ page }) => {
  const items = Array.from({ length: 3000 }, (_, i) => task(`t${String(i).padStart(4, "0")}`, "queued", { createdAt: new Date(1.79e12 + i * 1000).toISOString() }));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  await expect(page.getByRole("listitem").first()).toBeVisible();
  for (let i = 0; i < 3; i++) await page.keyboard.press("ArrowDown");
  await page.evaluate((items) => items.forEach((item, i) => (window as any)._wails.dispatchWailsEvent({
    name: "download", data: { type: "updated", item: { ...item, status: "paused" }, sequence: i + 1 },
  })), items);
  await expect(page.getByRole("heading", { name: "Paused 3000" })).toBeVisible();
  await expect(page.getByRole("listitem").nth(2)).toBeFocused();
  expect(await page.locator(".list").evaluate((list) => list.scrollTop)).toBe(0);
});

test("a range never takes in rows that the user did not choose", async ({ page }) => {
  const items = Array.from({ length: 12 }, (_, i) => task(`r${String(i).padStart(2, "0")}`, "running", { createdAt: new Date(1.79e12 + i * 1000).toISOString() }));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const checked = () => page.locator("li.row:has(.row-check input:checked) .name").allTextContents();
  const rows = page.getByRole("listitem");
  await rows.nth(0).locator(".name").click();
  await page.keyboard.press("Shift+ArrowDown");
  await page.keyboard.press("Shift+ArrowDown");
  const [first, , third, fourth] = await page.locator(".name").allTextContents();
  await emit(page, "download", { type: "updated", item: { ...items.find(({ id }) => first.startsWith(id)), status: "completed", completed: 1024 }, sequence: 1 });
  await expect(page.getByRole("heading", { name: "Completed 1" })).toBeVisible();
  await page.keyboard.press("Shift+ArrowDown");
  expect((await checked()).length).toBe(4);
  expect(await checked()).toEqual(expect.arrayContaining([first, third, fourth]));

  await rows.filter({ hasText: fourth }).locator(".name").click(); // a click starts a new range
  await page.keyboard.press("Shift+ArrowDown");
  expect((await checked()).length).toBe(2);

  // A row that leaves the middle of the range stays selected.
  await page.keyboard.press("Shift+ArrowDown");
  const [, middle] = await checked();
  await emit(page, "download", { type: "updated", item: { ...items.find(({ id }) => middle.startsWith(id)), status: "completed", completed: 1024 }, sequence: 2 });
  await expect(page.getByRole("heading", { name: "Completed 2" })).toBeVisible();
  await page.keyboard.press("Shift+ArrowDown");
  expect((await checked()).length).toBe(4);
  expect(await checked()).toContain(middle);
});

test("the list stays where the user is reading when the current row leaves it", async ({ page }) => {
  const items = Array.from({ length: 80 }, (_, i) => task(`t${String(i).padStart(2, "0")}`, "running"));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  await page.getByRole("button", { name: /^Active/ }).click();
  const current = page.getByRole("listitem").nth(2);
  await current.locator(".name").click();
  const id = (await current.getAttribute("id"))!.replace("task-row-", "");
  const list = page.locator(".list");
  await list.evaluate((element) => { element.scrollTop = 2400; });
  await emit(page, "download", { type: "updated", item: { ...items.find((item) => item.id === id), status: "completed", completed: 1024 }, sequence: 1 });
  await expect(page.getByText("79 items", { exact: true })).toBeVisible();
  expect(await list.evaluate((element) => element.scrollTop)).toBeGreaterThan(2300);
  await expect(page.locator("[aria-posinset='3']")).toBeFocused();
  await page.keyboard.press("ArrowDown"); // the keyboard goes on from the cursor and shows it
  await expect(page.locator("[aria-posinset='4']")).toBeInViewport();
});

test("holding Space pauses only one download", async ({ page }) => {
  const items = ["a", "b", "c"].map((id) => task(id, "queued"));
  const calls: unknown[] = [];
  await mockDesktop(page, { List: () => items, Pause: async (id) => {
    calls.push(id);
    await emit(page, "download", { type: "updated", item: { ...items.find((item) => item.id === id), status: "paused" }, sequence: calls.length });
  } });
  await page.goto("/");
  await page.getByRole("listitem").first().focus();
  await page.keyboard.down("Space");
  await expect(page.getByRole("heading", { name: "Paused 1" })).toBeVisible();
  for (let i = 0; i < 5; i++) await page.keyboard.down("Space");
  await page.keyboard.up("Space");
  await expect(page.getByRole("listitem").first()).toBeFocused();
  expect(calls).toHaveLength(1);
});

test("deleting a download gives the focus to the nearest row", async ({ page }) => {
  const items = ["a", "b", "c"].map((id) => task(id, "queued"));
  await mockDesktop(page, { List: () => items, Delete: async (id) => { await emit(page, "download", { type: "deleted", item: items.find((item) => item.id === id), sequence: 1 }); } });
  await page.goto("/");
  await page.getByRole("listitem").nth(1).focus();
  const next = await page.getByRole("listitem").nth(2).locator(".name").textContent();
  await page.keyboard.press("Delete");
  await page.getByRole("dialog").getByRole("button", { name: "Delete", exact: true }).press("Enter");
  await expect(page.getByRole("listitem")).toHaveCount(2);
  await expect(page.getByRole("listitem").nth(1)).toBeFocused();
  await expect(page.getByRole("listitem").nth(1)).toContainText(next!);
});

test("an arrow key at the end of the list does not take the focus later", async ({ page }) => {
  const items = ["a", "b"].map((id) => task(id, "running"));
  let paused = 0;
  await mockDesktop(page, { List: () => items, Pause: () => { paused++; } });
  await page.goto("/");
  await expect(page.getByRole("listitem")).toHaveCount(2);
  await page.keyboard.press("Home");
  await page.keyboard.press("ArrowUp"); // the first row is already current
  const search = page.getByRole("textbox", { name: "Search downloads" });
  await search.click();
  await page.keyboard.type("a zip", { delay: 20 });
  await expect(search).toHaveValue("a zip");
  await expect(search).toBeFocused();
  expect(paused).toBe(0);
});

test("resuming row after row keeps the next one in view", async ({ page }) => {
  const items = Array.from({ length: 44 }, (_, i) => task(`t${String(i).padStart(2, "0")}`, i < 4 ? "running" : "paused"));
  let sequence = 0;
  await mockDesktop(page, { List: () => items, Resume: async (id) => {
    await emit(page, "download", { type: "updated", item: { ...items.find((item) => item.id === id), status: "running" }, sequence: ++sequence });
  } });
  await page.goto("/");
  await page.locator(".list").evaluate((element) => { element.scrollTop = 600; });
  const last = await page.locator("li.row").evaluateAll((rows) => {
    const { bottom } = document.querySelector(".list")!.getBoundingClientRect();
    return rows.findLastIndex((row) => row.getBoundingClientRect().bottom <= bottom);
  });
  await page.locator("li.row").nth(last).focus();
  for (let done = 1; done <= 4; done++) {
    await page.keyboard.press("Space");
    await expect.poll(() => sequence).toBe(done);
    await expect(page.locator(".row:focus")).toContainText("Paused");
    await expect(page.locator(".row:focus")).toBeInViewport({ ratio: 0.95 });
  }
});

test("a range goes on when its last row leaves the view", async ({ page }) => {
  const items = Array.from({ length: 8 }, (_, i) => task(`r${i}`, "running"));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  await page.getByRole("button", { name: /^Active/ }).click();
  const names = await page.locator("li.row .name").allTextContents();
  await page.getByRole("listitem").first().locator(".name").click();
  for (let i = 0; i < 3; i++) await page.keyboard.press("Shift+ArrowDown");
  await emit(page, "download", { type: "updated", item: { ...items.find(({ id }) => names[3].startsWith(id)), status: "completed", completed: 1024 }, sequence: 1 });
  await expect(page.getByRole("listitem")).toHaveCount(7);
  await page.keyboard.press("Shift+ArrowDown");
  const checked = await page.locator("li.row:has(.row-check input:checked) .name").allTextContents();
  expect(checked).toEqual([0, 1, 2, 4, 5].map((i) => names[i]));
});

test("asks for a folder when the default one is unknown", async ({ page }) => {
  let added = 0;
  await page.setViewportSize({ width: 820, height: 500 });
  await mockDesktop(page, { State: () => ({ version: "test", defaultDirectory: "", autostart: false }), Add: () => { added++; } });
  await page.goto("/");
  await page.getByRole("button", { name: "New download" }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox").first().fill("https://example.test/film.mkv");
  await expect(dialog.getByText("Category folder in")).toHaveCount(0);
  await dialog.getByLabel("File name").fill("movie.mkv");
  await dialog.locator("button.primary").click();
  const refusal = dialog.getByText("Choose a folder for this file name.");
  await expect(refusal).toBeInViewport({ ratio: 1 });
  await dialog.getByText("Options", { exact: true }).click();
  await dialog.locator(".modal-body").evaluate((element) => { element.scrollTop = 0; });
  await expect(refusal).not.toBeInViewport();
  await dialog.locator("button.primary").click();
  await expect(refusal).toBeInViewport({ ratio: 1 });
  expect(added).toBe(0);
});

test("a pause that failed does not hold the cursor back later", async ({ page }) => {
  const items = ["a", "b", "c"].map((id) => task(id, "running"));
  await mockDesktop(page, { List: () => items, Pause: () => { throw new Error("the service is busy"); } });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "b.zip" });
  await row.focus();
  await page.keyboard.press("Space");
  await expect(page.getByRole("alert")).toBeVisible();
  await row.focus();
  await emit(page, "download", { type: "updated", item: { ...items[1], status: "completed", completed: 1024 }, sequence: 1 });
  await expect(page.getByRole("heading", { name: "Completed 1" })).toBeVisible(); // the order follows the text of the row
  await expect(row).toBeFocused();
});

test("a pause holds the cursor back only once", async ({ page }) => {
  const items = ["a", "b", "c"].map((id) => task(id, "running"));
  await mockDesktop(page, { List: () => items, Pause: () => null });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "b.zip" });
  await row.focus();
  await page.keyboard.press("Space");
  const other = page.getByRole("listitem").filter({ hasText: "c.zip" });
  await other.focus(); // before the answer arrives
  await emit(page, "download", { type: "updated", item: { ...items[1], status: "paused" }, sequence: 1 });
  await expect(page.getByRole("heading", { name: "Paused 1" })).toBeVisible();
  await expect(other).toBeFocused();
  await emit(page, "download", { type: "updated", item: items[1], sequence: 2 }); // resumed on the command line
  await expect(page.getByRole("heading", { name: "Downloading 3" })).toBeVisible();
  await row.focus();
  await emit(page, "download", { type: "updated", item: { ...items[1], status: "completed", completed: 1024 }, sequence: 3 });
  await expect(page.getByRole("heading", { name: "Completed 1" })).toBeVisible();
  await expect(row).toBeFocused();
});

test("a pause that failed does not undo the next one", async ({ page }) => {
  const items = ["a", "b", "c", "d"].map((id) => task(id, "running"));
  let fail = () => {};
  let calls = 0;
  await mockDesktop(page, { List: () => items, Pause: () => ++calls === 1 ? new Promise((_, reject) => { fail = () => reject(new Error("the service is busy")); }) : null });
  await page.goto("/");
  const rows = page.getByRole("listitem");
  await rows.first().focus();
  await page.keyboard.press("Space");
  await page.keyboard.press("ArrowDown");
  const second = (await rows.nth(1).getAttribute("id"))!.replace("task-row-", "");
  await page.keyboard.press("Space");
  await expect.poll(() => calls).toBe(2);
  fail();
  await expect(page.getByRole("alert")).toBeVisible();
  await emit(page, "download", { type: "updated", item: { ...items.find((item) => item.id === second), status: "paused" }, sequence: 1 });
  await expect(page.getByRole("heading", { name: "Paused 1" })).toBeVisible();
  await expect(rows.nth(1)).toBeFocused();
  await expect(rows.nth(1)).not.toHaveAttribute("id", `task-row-${second}`);
});

test("the cursor follows a download that changes by itself", async ({ page }) => {
  const running = task("run", "running");
  await mockDesktop(page, { List: () => [running, task("next", "queued")] });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "run.zip" });
  await expect(row).toBeVisible();
  await page.keyboard.press("ArrowDown");
  await expect(row).toBeFocused();
  await emit(page, "download", { type: "updated", item: { ...running, status: "completed" }, sequence: 1 });
  await expect(page.getByRole("heading", { name: "Completed 1" })).toBeVisible();
  await expect(row).toBeFocused();
});

test("keeps the focus on a row action that changes its meaning", async ({ page }) => {
  const queued = task("only", "queued");
  await mockDesktop(page, { List: () => [queued], Pause: () => null });
  await page.goto("/");
  await page.getByRole("button", { name: "Pause for only.zip" }).press("Enter");
  await emit(page, "download", { type: "updated", item: { ...queued, status: "paused" }, sequence: 1 });
  await expect(page.getByRole("button", { name: "Resume for only.zip" })).toBeFocused();
});

for (const [name, start] of [
  ["delete", async (page) => {
    await page.getByRole("listitem").focus();
    await page.keyboard.press("Delete");
    await page.getByRole("dialog").getByRole("button", { name: "Delete", exact: true }).click();
  }],
  ["settings", async (page) => {
    await page.getByRole("button", { name: "Settings" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Save" }).click();
  }],
  ["link refresh", async (page) => {
    await page.getByRole("listitem").click({ button: "right" });
    await page.getByRole("menuitem", { name: "Refresh download link" }).click();
    await page.getByRole("dialog").getByRole("textbox").fill("https://example.test/fresh.zip");
    await page.getByRole("dialog").getByRole("button", { name: "Use fresh link" }).click();
  }],
] as [string, (page: Page) => Promise<void>][]) {
  test(`a slow ${name} does not close the dialog opened after it`, async ({ page }) => {
    let finish!: () => void;
    let done = false;
    const slow = new Promise<void>((resolve) => { finish = resolve; });
    const wait = async (value?: unknown) => { await slow; done = true; return value; };
    await mockDesktop(page, {
      List: () => [task("a", "paused")],
      Settings: () => ({ desktop: { language: "en" }, schedule: {} }),
      Delete: () => wait(), SaveSettings: (next) => wait(next), Reauthenticate: () => wait(),
    });
    await page.goto("/");
    await start(page);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await page.keyboard.press(`${mod}+n`);
    const add = page.getByRole("dialog", { name: "New download" });
    await add.getByRole("textbox").first().fill("https://example.test/typed.zip");
    finish();
    await expect.poll(() => done).toBe(true);
    await page.waitForTimeout(200);
    await expect(add.getByRole("textbox").first()).toHaveValue("https://example.test/typed.zip");
  });
}

test("asks about an older queue file after the open dialog closes", async ({ page }) => {
  let finish!: () => void;
  const picked = new Promise<void>((resolve) => { finish = resolve; });
  const answers: unknown[][] = [];
  await mockDesktop(page, {
    ImportQueue: async () => { await picked; return { added: 0, legacyId: "old-1" }; },
    FinishLegacyImport: (...args) => { answers.push(args); return { added: 1 }; },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "More", exact: true }).click();
  await page.getByRole("menuitem", { name: /^Import/ }).click();
  await page.keyboard.press(`${mod}+n`);
  const add = page.getByRole("dialog", { name: "New download" });
  await add.getByRole("textbox").first().fill("https://example.test/typed.zip");
  finish();
  await page.waitForTimeout(200);
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await expect(add).toBeVisible();
  await page.keyboard.press("Escape");
  await page.getByRole("dialog").locator("button.primary").click();
  await expect.poll(() => answers).toEqual([["old-1", true]]);
  await expect(page.getByText("Added 1 download", { exact: true })).toBeVisible();
});

test("does not accept a removal while another bulk action runs", async ({ page }) => {
  let finish!: () => void;
  const slow = new Promise<void>((resolve) => { finish = resolve; });
  const calls: unknown[] = [];
  await mockDesktop(page, {
    List: () => ["a", "b"].map((id) => task(id, "running")),
    ApplyTaskAction: async (action, ids) => {
      calls.push(action);
      if (action === "pause") await slow;
      return (ids as string[]).map((id) => ({ id }));
    },
  });
  await page.goto("/");
  await expect(page.getByRole("listitem")).toHaveCount(2);
  await page.keyboard.press(`${mod}+a`);
  await page.getByRole("button", { name: "Pause", exact: true }).click();
  await page.getByRole("listitem").first().focus();
  await page.keyboard.press("Delete");
  const dialog = page.getByRole("dialog", { name: "Remove selected downloads?" });
  await expect(dialog.getByRole("status")).toHaveText("Another action is still running. Wait for it to finish.");
  await expect(dialog.getByRole("button", { name: "Remove records only" })).toBeDisabled();
  await expect(dialog.getByRole("button", { name: "Remove records and delete files" })).toBeDisabled();
  finish();
  await dialog.getByRole("button", { name: "Remove records only" }).click();
  await expect.poll(() => calls).toEqual(["pause", "remove-records"]);
});

test("keeps a copied link on offer beside errors until it is dismissed", async ({ page }) => {
  await page.clock.install();
  let n = 0;
  await mockDesktop(page, { List: () => [task("a", "running")], PauseAll: () => { throw new Error(`problem ${++n}`); } });
  await page.goto("/");
  const notices = page.getByRole("region", { name: "Notifications" });
  await expect(page.getByRole("listitem")).toHaveCount(1);
  await emit(page, "clipboard", "https://example.test/new.iso");
  for (let i = 1; i <= 3; i++) {
    await page.getByRole("button", { name: "Pause all" }).click();
    await expect(notices.getByRole("alert")).toHaveCount(i);
  }
  await page.clock.runFor(60_000);
  await expect(notices).toContainText("https://example.test/new.iso");
  await page.getByRole("button", { name: "Pause all" }).click();
  await expect(notices).toContainText("problem 4");
  await expect(notices).not.toContainText("problem 1");
  await expect(notices).toContainText("https://example.test/new.iso");
  await notices.getByRole("button", { name: "Dismiss" }).first().click();
  await expect(notices).not.toContainText("new.iso");
});

test("long errors stay inside a small window and leave the header free", async ({ page }) => {
  await page.setViewportSize({ width: 820, height: 500 });
  let n = 0;
  await mockDesktop(page, { List: () => [task("a", "running")], PauseAll: () => { throw new Error(`problem ${++n} ${"with a long explanation ".repeat(30)}`); } });
  await page.goto("/");
  const alerts = page.getByRole("alert");
  for (let i = 1; i <= 3; i++) {
    await page.getByRole("button", { name: "Pause all" }).click();
    await expect(alerts).toHaveCount(i);
  }
  await expect(alerts.last()).toBeInViewport({ ratio: 1 });
  await alerts.first().getByRole("button", { name: "Dismiss" }).click();
  await expect(alerts).toHaveCount(2);
});

test("keeps both reports when two removals leave files behind", async ({ page }) => {
  let items = [task("one", "completed"), task("two", "completed")];
  await mockDesktop(page, {
    List: () => items,
    ApplyTaskAction: (_, ids) => {
      items = items.filter((item) => !(ids as string[]).includes(item.id));
      return (ids as string[]).map((id) => ({ id, error: "x", fileCleanupError: `cannot delete ${id}` }));
    },
  });
  await page.goto("/");
  for (const id of ["one", "two"]) {
    await page.getByRole("checkbox", { name: `Select ${id}.zip` }).check();
    await page.getByRole("button", { name: "Remove", exact: true }).click();
    await page.getByRole("button", { name: "Remove records and delete files" }).click();
    await expect(page.getByRole("checkbox", { name: `Select ${id}.zip` })).toHaveCount(0);
  }
  await expect(page.getByRole("alert")).toHaveCount(2);
  await page.getByRole("alert").first().getByRole("button", { name: "Details" }).click();
  await expect(page.getByRole("dialog")).toContainText("cannot delete one");
});

test("says why a download failed when it has no known category", async ({ page }) => {
  await mockDesktop(page, {
    List: () => [
      task("gone", "failed", { error: "download: HTTP 404 Not Found" }),
      task("torrent", "failed", { sourceKind: "magnet", error: "the torrent has no usable files" }),
    ],
  });
  await page.goto("/");
  await expect(page.getByRole("listitem").filter({ hasText: "gone.zip" })).toContainText("The server returned HTTP 404");
  await expect(page.getByRole("listitem").filter({ hasText: "torrent.zip" })).toContainText("the torrent has no usable files");
  await page.getByRole("button", { name: "Details for torrent.zip" }).press("Enter");
  await expect(page.getByRole("dialog")).toContainText("the torrent has no usable files");
});

test("shows the whole reason of a failure, or offers it as a tooltip", async ({ page }) => {
  const item = (id: string, failure: string) => ({
    id, status: "failed", failure, destination: `/downloads/${id}.zip`, url: `https://example.test/${id}`,
    total: 5e9, completed: 0, createdAt: "2026-11-18T01:00:00Z", updatedAt: "2026-11-18T01:00:00Z",
  });
  await mockDesktop(page, { List: () => [item("magnet", "magnet-publication"), item("page", "web-page")] });
  await page.goto("/");
  for (const reason of ["Could not publish the verified magnet output", "Got a web page instead of the file"]) {
    const note = page.getByTitle(reason);
    await expect(note).toContainText(reason);
    for (const width of [1280, 1000]) {
      await page.setViewportSize({ width, height: 700 });
      expect(await note.evaluate((element) => element.scrollWidth <= element.clientWidth), `${reason} at ${width}`).toBe(true);
    }
  }
});

test("opens New download when the desktop state cannot be read", async ({ page }) => {
  await mockDesktop(page, { State: () => { throw new Error("no state"); } });
  await page.goto("/");
  await expect(page.getByRole("alert")).toContainText("no state");
  await page.keyboard.press(`${mod}+n`);
  await expect(page.getByRole("dialog", { name: "New download" })).toBeVisible();
});

test("a dropped file or link does not replace the app", async ({ page }) => {
  await mockDesktop(page);
  await page.goto("/");
  await expect(page.getByText("No downloads yet")).toBeVisible();
  const handled = (selector: string, file: boolean) => page.locator(selector).evaluate((element, file) => {
    const dataTransfer = new DataTransfer();
    if (file) dataTransfer.items.add(new File(["x"], "movie.torrent"));
    else dataTransfer.setData("text/uri-list", "mailto:someone@example.test"); // nothing to download
    return !element.dispatchEvent(new DragEvent("drop", { bubbles: true, cancelable: true, dataTransfer }));
  }, file);
  expect(await handled(".list", true)).toBe(true);
  expect(await handled(".search input", true)).toBe(true);
  expect(await handled(".list", false)).toBe(true);
  expect(await handled(".search input", false)).toBe(false); // text for the field
});

test("explains an invalid speed in the interface language", async ({ page }) => {
  let saved = 0;
  await mockDesktop(page, {
    Settings: () => ({ desktop: { language: "zh-CN" }, schedule: {}, speedLimit: 0, torrentUploadLimit: 1024 }),
    SaveSettings: (next) => { saved++; return next; },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "设置" }).click();
  const dialog = page.getByRole("dialog", { name: "设置" });
  await dialog.getByRole("button", { name: "下载", exact: true }).click();
  await dialog.getByLabel("总下载限速").fill("fast");
  await dialog.getByRole("button", { name: "保存" }).click();
  await expect(dialog.getByRole("alert")).toContainText("请输入限速");
  expect(saved).toBe(0);
});

test("contrast themes keep native checkboxes, visible progress and the current view", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active" });
  await mockDesktop(page, {
    List: () => [task("a", "running", { completed: 512 })],
    Settings: () => ({ desktop: {}, schedule: {}, proxy: {}, sites: [] }),
  });
  await page.goto("/");
  const checkbox = page.getByRole("checkbox", { name: "Select a.zip" });
  await expect(checkbox).toHaveCSS("appearance", "auto");
  expect(await checkbox.evaluate((element) => getComputedStyle(element, "::before").content)).toBe("none");
  // The bar is a framed track in the page colour, so the filled part stands out from it.
  const [track, frame, fill, page_] = await page.getByRole("progressbar").evaluate((element) => {
    const probe = document.body.appendChild(document.createElement("i"));
    probe.style.cssText = `forced-color-adjust: none; color: ${getComputedStyle(element).getPropertyValue("--fill")}`;
    const { backgroundColor, outlineColor, outlineStyle } = getComputedStyle(element);
    return [backgroundColor, outlineStyle === "solid" ? outlineColor : "none", getComputedStyle(probe).color, getComputedStyle(document.querySelector(".main")!).backgroundColor];
  });
  expect(track).toBe(page_);
  expect([track, "none"]).not.toContain(frame);
  expect(fill).not.toBe(track);
  const [current, other] = await page.locator(".nav-item").evaluateAll((all) => all.slice(0, 2).map((element) => getComputedStyle(element).backgroundColor));
  expect(current).not.toBe(other);

  // The focus outline is drawn inside the marked item, so it needs the colour of its text.
  await page.keyboard.press("ControlOrMeta+,");
  const dialog = page.getByRole("dialog", { name: "Settings" });
  await dialog.getByRole("radio", { checked: true }).focus();
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowLeft");
  for (const marked of [dialog.getByRole("radio", { checked: true }), dialog.locator(".nav-item[aria-current]")]) {
    await marked.focus();
    const [outline, text, offset] = await marked.evaluate((element) => [getComputedStyle(element).outlineColor, getComputedStyle(element.closest("label") ?? element).color, getComputedStyle(element).outlineOffset]);
    expect(parseInt(offset)).toBeLessThan(-2); // inside the item: at its edge the ring would look like the page
    expect(outline).toBe(text);
  }
});

test("names the speed rule that is wrong", async ({ page }) => {
  await mockDesktop(page, {
    Settings: () => ({ desktop: {}, schedule: { speedRules: [{ from: "08:00", to: "12:00", limit: 1 << 20 }, { from: "13:00", to: "18:00", limit: 1 << 20 }] }, proxy: {}, sites: [] }),
    SaveSettings: () => { throw new Error("must not save"); },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "Settings" }).click();
  const dialog = page.getByRole("dialog", { name: "Settings" });
  await dialog.getByRole("button", { name: "Schedule" }).click();
  await dialog.getByRole("textbox", { name: "Speed limit" }).nth(1).fill("fast");
  await dialog.getByRole("button", { name: "Network" }).click();
  await dialog.getByRole("button", { name: "Save" }).click();
  const limits = dialog.getByRole("textbox", { name: "Speed limit" });
  await expect(limits.nth(1)).toBeFocused();
  await expect(limits.nth(1)).toHaveAttribute("aria-invalid", "true");
  await expect(limits.nth(0)).toHaveAttribute("aria-invalid", "false");
  await expect(dialog.getByRole("alert")).toContainText("speed");
});

test("the clipboard offer hides the query of the link", async ({ page }) => {
  await mockDesktop(page);
  await page.goto("/");
  await emit(page, "clipboard", "https://example.test/film.mkv?token=planted-secret");
  const offer = page.getByRole("region", { name: "Notifications" });
  await expect(offer).toContainText("https://example.test/film.mkv?…");
  await expect(offer).not.toContainText("planted-secret");
});
