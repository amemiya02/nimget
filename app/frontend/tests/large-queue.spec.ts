import { expect, test, type Page } from "@playwright/test";
import { mockDesktop } from "./desktop";

function task(index: number, status = "completed") {
  const id = "task-" + String(index).padStart(4, "0");
  const createdAt = new Date(Date.UTC(2026, 10, 16, 8) - index * 1000).toISOString();
  return {
    id, status,
    url: "https://example.test/source/" + id,
    destination: "C:\\Downloads\\" + id + ".zip",
    total: 1024, completed: status === "completed" ? 1024 : 0, priority: 0,
    createdAt, updatedAt: createdAt,
  };
}

async function emit(page: Page, events: { name: string; data?: unknown }[]) {
  await page.evaluate((events) => {
    const { _wails } = window as typeof window & { _wails: { dispatchWailsEvent(event: unknown): void } };
    for (const event of events) _wails.dispatchWailsEvent(event);
  }, events);
}

let eventSequence = 0;

function download(type: string, item: ReturnType<typeof task>, sequence = ++eventSequence) {
  return { name: "download", data: { type, item, sequence } };
}

test("opens later matches with the keyboard and operates checked tasks that have no row", async ({ page }) => {
  const running = task(1, "running");
  const older = task(51, "paused");
  const items = Array.from({ length: 105 }, (_, i) => i === 0 ? running : i === 50 ? older : task(i + 1));
  const actions: unknown[][] = [];
  await mockDesktop(page, {
    List: () => items,
    ApplyTaskAction: (action, ids) => {
      actions.push([action, ids]);
      running.status = "paused";
      return [{ id: running.id }];
    },
  });
  await page.goto("/");
  const row = (index: number) => page.getByRole("listitem").filter({ has: page.getByRole("checkbox", { name: "Select " + task(index).id + ".zip", exact: true }) });
  const select = (index: number) => page.getByRole("checkbox", { name: "Select " + task(index).id + ".zip", exact: true });
  const rows = page.getByRole("list", { name: "All downloads" }).getByRole("listitem");
  await expect(row(1)).toBeVisible();
  const selectAll = page.getByRole("checkbox", { name: "Select all matching tasks" });
  await selectAll.check();
  await expect(page.getByText("105 selected", { exact: true })).toBeVisible();
  await expect(row(105)).toHaveCount(0);
  await selectAll.uncheck();

  await select(1).press("Space");
  await row(1).focus();
  await page.keyboard.press("End");
  await expect(row(105)).toBeFocused();
  await page.keyboard.press("ArrowUp");
  await expect(row(104)).toBeFocused();
  await page.keyboard.press("Home");
  await expect(row(1)).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(row(51)).toBeFocused();
  await select(51).press("Space");
  await expect(page.getByText("2 selected", { exact: true })).toBeVisible();

  const detailsButton = page.getByRole("button", { name: "Details for task-0051.zip" });
  await detailsButton.press("Enter");
  const details = page.getByRole("dialog", { name: "Download details" });
  await expect(details).toContainText("task-0051.zip");
  await emit(page, [download("progress", { ...running, completed: 512 })]);
  await page.keyboard.press("Escape");
  await expect(detailsButton).toBeFocused();

  await expect(row(1)).toContainText("50%");
  await expect(select(1)).toBeChecked();
  await page.getByRole("button", { name: "Pause (1)" }).click();
  await expect(page.getByRole("region", { name: "Notifications" })).toContainText("1 paused");
  expect(actions).toEqual([["pause", [running.id]]]);
  await page.getByRole("checkbox", { name: "Select all matching tasks" }).check();
  await expect(page.getByText("105 selected", { exact: true })).toBeVisible();

  const search = page.getByRole("textbox", { name: "Search downloads" });
  await search.fill("SOURCE/TASK-0105");
  await expect(rows).toHaveCount(1);
  await expect(select(105)).not.toBeChecked();
  await expect(page.getByText("1 item", { exact: true })).toBeVisible();
  await expect(search).toBeFocused();
  await page.getByRole("button", { name: /^Completed/ }).click();
  await emit(page, [download("updated", { ...task(105), status: "failed" })]);
  await expect(page.getByText("0 items", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: /^Failed/ }).click();
  await expect(select(105)).toBeVisible();
});

test("retains task changes and removals that arrive while the queue resyncs", async ({ page }) => {
  const running = task(1, "running");
  const removed = task(2);
  const added = task(3, "paused");
  const previous = [running, removed];
  let finishRefresh!: () => void;
  let startedRefresh!: () => void;
  const refreshStarted = new Promise<void>((resolve) => { startedRefresh = resolve; });
  let holdList = false;

  await mockDesktop(page, {
    List: () => {
      if (!holdList) return previous;
      return new Promise((resolve) => {
        finishRefresh = () => resolve(previous);
        startedRefresh();
      });
    },
  });
  await page.goto("/");
  await expect(page.getByRole("checkbox", { name: "Select task-0002.zip" })).toBeVisible();
  holdList = true;
  await emit(page, [{ name: "resync" }]);
  await refreshStarted;
  await emit(page, [
    download("progress", { ...running, completed: 256 }),
    download("deleted", removed),
    download("updated", added),
    download("progress", { ...running, completed: 512 }),
  ]);
  const getRunning = () => page.getByRole("listitem").filter({ has: page.getByRole("checkbox", { name: "Select " + running.id + ".zip", exact: true }) });
  await expect(getRunning()).toContainText("50%");
  const response = page.waitForResponse((response) => response.url().endsWith("/wails/runtime"));
  finishRefresh();
  await (await response).finished();
  await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));

  await expect(page.getByRole("checkbox", { name: "Select task-0002.zip" })).toHaveCount(0);
  await expect(page.getByRole("checkbox", { name: "Select task-0003.zip" })).toBeVisible();
  await expect(getRunning()).toContainText("50%");
});

test("only the rows near the viewport exist, and each is where it would be if all did", async ({ page }) => {
  const statuses = ["running", "queued", "failed", "paused", "completed"];
  const items = Array.from({ length: 3000 }, (_, i) => task(i + 1, statuses[i < 40 ? 0 : i % 5]));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const rows = page.getByRole("main").getByRole("listitem");
  await expect(rows.first()).toBeVisible();
  const running = items.filter((item) => item.status === "running").length;
  const height = running * 60 + (items.length - running) * 44 + 5 * 28; // rows and group headers
  expect(await page.locator(".task-rows").evaluate((list) => list.getBoundingClientRect().height)).toBe(height);

  // The current row keeps its place and its focus wherever the user scrolls.
  await rows.nth(1).focus();
  for (const share of [0.31, 0.02, 0.77, 1, 0.5, 0]) {
    const seen = await page.locator(".list").evaluate((list, share) => new Promise<{ count: number; wrong: string[] }>((resolve) => {
      list.scrollTop = share * (list.scrollHeight - list.clientHeight);
      // The rows have to be there in the first frame that shows the new position.
      requestAnimationFrame(() => {
        const wrong: string[] = [];
        const { left, top, bottom } = list.getBoundingClientRect();
        for (let y = top + 70; y < bottom - 1; y += 20) {
          if (!document.elementFromPoint(left + 200, y)?.closest(".row, .group")) wrong.push(`nothing at ${y}`);
        }
        const shown = [...list.querySelectorAll(".row")];
        shown.forEach((row, i) => {
          const [here, before] = [row, shown[i - 1]].map((element) => Number(element?.getAttribute("aria-posinset") ?? 0));
          if (here <= before) wrong.push(`row ${here} after ${before}`);
          if (before === here - 1 && before && row.getBoundingClientRect().top < shown[i - 1].getBoundingClientRect().bottom) wrong.push(`row ${here} covers ${before}`);
        });
        resolve({ count: shown.length, wrong });
      });
    }), share);
    expect(seen.wrong).toEqual([]);
    expect(seen.count).toBeLessThan(60);
    await expect(page.locator("[aria-posinset='2']")).toBeFocused();
  }
  await page.locator(".list").evaluate((list) => { list.scrollTop = 40000; });
  await page.getByRole("button", { name: /^Completed/ }).click();
  await expect(page.locator(".list")).toHaveJSProperty("scrollTop", 0);
  await expect(rows.first()).toHaveAttribute("aria-posinset", "1");
  await expect(rows.first()).toBeInViewport({ ratio: 1 });
});

test("preserves keyboard focus when a dark Chinese queue loses its last row", async ({ page }) => {
  const items = Array.from({ length: 51 }, (_, i) => task(i + 1));
  await page.emulateMedia({ colorScheme: "dark" });
  await mockDesktop(page, {
    Settings: () => ({ desktop: { language: "zh-CN" } }),
    List: () => items,
  });
  await page.goto("/");
  await expect(page.getByText("51 项", { exact: true })).toHaveCSS("color", "rgb(152, 163, 181)");
  const last = page.getByRole("listitem").filter({ hasText: "task-0051.zip" });
  await page.getByRole("listitem").first().focus();
  await page.keyboard.press("End");
  await expect(last).toBeFocused();

  await emit(page, [download("deleted", items[50])]);
  await expect(last).toHaveCount(0);
  await expect(page.getByRole("listitem").last()).toBeFocused();
  await emit(page, items.slice(0, 50).map((item) => download("deleted", item)));
  await expect(page.getByRole("listitem")).toHaveCount(0);
  await expect(page.getByRole("textbox", { name: "搜索下载" })).toBeFocused();
});

test("keeps a row menu open when a task arrives and returns focus to the nearest row when its task goes away", async ({ page }) => {
  const items = Array.from({ length: 100 }, (_, i) => task(i + 1));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const button = page.getByRole("button", { name: "More actions for task-0100.zip" });
  await page.getByRole("listitem").first().focus();
  await page.keyboard.press("End");
  await button.press("Enter");
  const menu = page.getByRole("menu", { name: "More actions for task-0100.zip" });
  await expect(menu.getByRole("menuitem", { name: "Download details" })).toBeFocused();

  // The new row pushes the menu's row down.
  await emit(page, [download("updated", task(0))]);
  await expect(page.getByText("101 items", { exact: true })).toBeVisible();
  await expect(menu.getByRole("menuitem", { name: "Download details" })).toBeFocused();

  await emit(page, [download("deleted", items[99])]);
  await expect(button).toHaveCount(0);
  await expect(menu).toHaveCount(0);
  await expect(page.getByRole("listitem").filter({ hasText: "task-0099.zip" })).toBeFocused();
});

test("uses snapshot order and skips replay of events already covered by the snapshot", async ({ page }) => {
  const running = task(1, "running");
  const retained = task(2, "paused");
  const removed = task(3);
  const departed = task(4, "paused");
  const appended = task(5, "paused");
  const late = task(6, "paused");
  type Snapshot = { items: ReturnType<typeof task>[]; sequence: number };
  const initial: Snapshot = { items: [running, retained, removed], sequence: 10 };
  const replies: ((snapshot: Snapshot) => void)[] = [];
  let hold = false;
  const snapshot = () => hold ? new Promise<Snapshot>((resolve) => { replies.push(resolve); }) : Promise.resolve(initial);

  await mockDesktop(page, {
    List: async () => (await snapshot()).items,
    QueueSnapshot: snapshot,
  });
  await page.goto("/");
  const row = (index: number) => page.getByRole("listitem").filter({ has: page.getByRole("checkbox", { name: "Select " + task(index).id + ".zip", exact: true }) });
  await expect(row(3)).toBeVisible();
  hold = true;
  await emit(page, [{ name: "resync" }]);
  await expect.poll(() => replies.length).toBe(1);
  await emit(page, [{ name: "resync" }]);
  await expect.poll(() => replies.length).toBe(2);

  await emit(page, [
    download("progress", { ...running, completed: 256 }, 12),
    download("updated", departed, 15),
    download("updated", appended, 24),
    download("deleted", removed, 25),
  ]);
  await expect(row(1)).toContainText("25%");
  await expect(row(5)).toBeVisible();

  async function resolveRefresh(index: number, result: Snapshot) {
    const response = page.waitForResponse((response) => response.url().endsWith("/wails/runtime"));
    replies[index](result);
    await (await response).finished();
    await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
  }

  // The newer call reaches the manager first, but its response is delivered last.
  await resolveRefresh(0, { sequence: 22, items: [{ ...running, completed: 768 }, retained, removed] });
  await expect(row(1)).toContainText("75%");
  await expect(row(2)).toBeVisible();
  await expect(row(3)).toHaveCount(0);
  await expect(row(4)).toHaveCount(0);
  await expect(row(5)).toBeVisible();
  await resolveRefresh(1, { sequence: 20, items: [{ ...running, completed: 512 }, retained, departed, removed] });
  await expect(row(1)).toContainText("75%");
  await expect(row(2)).toBeVisible();
  await expect(row(3)).toHaveCount(0);
  await expect(row(4)).toHaveCount(0);
  await expect(row(5)).toBeVisible();
  await emit(page, [{ name: "resync" }]);
  await expect.poll(() => replies.length).toBe(3);
  await resolveRefresh(2, { sequence: 30, items: [{ ...running, completed: 768 }, retained, appended] });
  // The native event queue still contains an add for a task deleted before the snapshot.
  await emit(page, [download("updated", late, 27)]);
  await expect(row(6)).toHaveCount(0);
  await emit(page, [download("progress", { ...running, completed: 896 }, 31)]);
  await expect(row(1)).toContainText("87%");
});

test("returns focus to a download dialog's row, or to the nearest one when the row is gone", async ({ page }) => {
  const items = Array.from({ length: 100 }, (_, i) => task(i + 1));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const button = page.getByRole("button", { name: "Details for task-0100.zip" });
  await page.getByRole("listitem").first().focus();
  await page.keyboard.press("End");
  await button.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Download details" });
  await expect(dialog).toBeVisible();

  await emit(page, [download("updated", task(0))]);
  await expect(page.getByText("101 items", { exact: true })).toBeVisible();
  await expect(dialog).toContainText("task-0100.zip");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(button).toBeFocused();

  // A row that leaves the view while its dialog is open cannot take the focus back.
  await page.getByRole("button", { name: /^Completed/ }).click();
  await page.getByRole("button", { name: "Details for task-0001.zip" }).press("Enter");
  await emit(page, [download("updated", { ...task(1), status: "queued" })]);
  await expect(page.getByRole("checkbox", { name: "Select task-0001.zip", exact: true })).toHaveCount(0);
  await expect(dialog).toContainText("task-0001.zip");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("listitem").filter({ hasText: "task-0002.zip" })).toBeFocused();
});

test("shows its rows again after the list was empty while it was scrolled", async ({ page }) => {
  let items = Array.from({ length: 300 }, (_, i) => task(i + 1));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const row = (index: number) => page.getByRole("listitem").filter({ hasText: task(index).id });
  const list = page.locator(".list");
  const all = page.getByRole("button", { name: /^All/ });
  await expect(row(1)).toHaveAttribute("aria-setsize", "300");
  await expect(row(1)).toHaveAttribute("aria-posinset", "1");

  for (const empty of [
    () => page.getByRole("button", { name: /^Failed/ }).click(),
    () => page.getByRole("textbox", { name: "Search downloads" }).fill("nothing like this"),
    () => emit(page, items.map((item) => download("deleted", item))),
  ]) {
    await list.evaluate((element) => { element.scrollTop = 6000; });
    await expect(row(140)).toBeInViewport();
    await empty();
    await expect(list.getByRole("heading", { level: 2 })).toBeVisible();
    await expect(page.getByRole("list", { name: "All downloads" })).toHaveCount(0);
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    await page.getByRole("textbox", { name: "Search downloads" }).fill("");
    await all.click();
    if (!(await row(1).count())) await emit(page, items.map((item) => download("updated", item)));
    await expect(row(1)).toBeInViewport();
    await expect(row(8)).toBeInViewport();
  }
});
