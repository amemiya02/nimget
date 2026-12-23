import { expect, test } from "@playwright/test";
import { mockDesktop } from "./desktop";

test("checks completed files on load, on focus, and while browsing", async ({ page }) => {
  await page.clock.install();
  const completed = {
    id: "completed", status: "completed", destination: "/downloads/video.ts",
    url: "https://example.test/video.ts", completed: 1024, total: 1024,
    createdAt: "2026-11-18T01:00:00Z", updatedAt: "2026-11-18T01:00:00Z",
  };
  const queued = { ...completed, id: "queued", status: "queued", destination: "/downloads/next.ts", completed: 0 };
  let file: "missing" | "folder-missing" | "present" = "missing";
  const checks: unknown[] = [];
  let opens = 0;
  let reveals = 0;
  await mockDesktop(page, {
    CanConvert: () => true,
    List: () => [completed, queued],
    MissingDownloadFiles: (ids) => {
      checks.push(ids);
      return file === "present" ? {} : { completed: { destination: completed.destination, folderMissing: file === "folder-missing" } };
    },
    Open: () => { opens++; },
    Reveal: () => { reveals++; },
  });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "video.ts" });
  const open = row.getByRole("button", { name: "Open for video.ts" });
  const reveal = row.getByRole("button", { name: "Show in folder for video.ts" });
  await expect(row.getByText("File missing", { exact: true })).toBeVisible();
  expect(checks[0]).toEqual([completed.id]);
  await expect(row.getByText("Completed", { exact: true })).toBeVisible();
  await expect(open).toHaveCount(0);
  await expect(row.getByRole("button", { name: "Convert to MP4 for video.ts" })).toHaveCount(0);
  await row.press("Enter");
  await expect(page.getByRole("region", { name: "Notifications" }).getByRole("alert")).toHaveText("File missing");
  expect(opens).toBe(0);
  await reveal.click();
  await expect.poll(() => reveals).toBe(1);

  await row.getByRole("button", { name: "Details for video.ts" }).click();
  const details = page.getByRole("dialog", { name: "Download details" });
  await expect(details.getByText("File missing", { exact: true })).toBeVisible();
  file = "folder-missing";
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(details.getByText("Download folder missing", { exact: true })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(reveal).toHaveCount(0);

  file = "present";
  await page.clock.fastForward(5000);
  await expect(row.getByText("Download folder missing", { exact: true })).toHaveCount(0);
  await open.click();
  await expect.poll(() => opens).toBe(1);
});

test("scrolling asks for the files of the rows where it stops, not of all it passes", async ({ page }) => {
  const checks: string[][] = [];
  await mockDesktop(page, {
    List: () => Array.from({ length: 1000 }, (_, i) => ({
      id: `t${i}`, status: "completed", destination: `/downloads/${i}.zip`, url: `https://example.test/${i}.zip`,
      completed: 1024, total: 1024, createdAt: "2026-11-18T01:00:00Z", updatedAt: "2026-11-18T01:00:00Z",
    })),
    MissingDownloadFiles: (ids) => { checks.push(ids as string[]); return {}; },
  });
  await page.goto("/");
  await expect.poll(() => checks.length).toBe(1);
  await page.locator(".list").evaluate(async (list) => {
    for (let i = 0; i < 40; i++) {
      list.scrollTop += 300;
      await new Promise(requestAnimationFrame);
    }
  });
  const shown = await page.locator(".row").evaluateAll((rows) => rows.map((row) => row.id));
  await expect.poll(() => checks.at(-1)?.length).toBe(shown.length);
  expect(checks.length).toBeLessThan(5);
  expect(checks.at(-1)!.every((id, i) => shown[i].endsWith(id))).toBe(true);
});

test("finds a missing file on a slow disk while other downloads keep finishing", async ({ page }) => {
  const item = (i: number, at: string) => ({
    id: `task-${i}`, status: "completed", destination: `/downloads/file-${i}.zip`, url: `https://example.test/${i}`,
    total: 1, completed: 1, createdAt: at, updatedAt: at,
  });
  let checks = 0;
  await mockDesktop(page, {
    List: () => [item(0, "2099-11-18T01:00:00Z")],
    MissingDownloadFiles: async () => {
      await new Promise((resolve) => setTimeout(resolve, ++checks === 1 ? 1500 : 250));
      return { "task-0": { destination: "/downloads/file-0.zip", folderMissing: false } };
    },
  });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "file-0.zip" });
  await expect(row).toBeVisible();
  // Each one changes the rows on screen before the disk has answered.
  const timer = await page.evaluate((template) => {
    let i = 0;
    return window.setInterval(() => {
      const at = new Date(Date.UTC(2026, 11, 1) + ++i * 1000).toISOString();
      const item = { ...template, id: `task-${i}`, destination: `/downloads/file-${i}.zip`, createdAt: at, updatedAt: at };
      (window as any)._wails.dispatchWailsEvent({ name: "download", data: { type: "updated", item, sequence: i } });
    }, 100);
  }, item(1, ""));
  await expect(row.getByText("File missing", { exact: true })).toBeVisible();
  const answered = checks;
  await expect.poll(() => checks, { timeout: 8000 }).toBeGreaterThan(answered + 2);
  await page.evaluate((timer) => window.clearInterval(timer), timer);
});
