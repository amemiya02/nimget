import { expect, test } from "@playwright/test";
import { mockDesktop } from "./desktop";

test("refreshes an existing link and offers an explicit restart", async ({ page }) => {
  const id = "signed-task";
  const fresh = "https://example.test/file.bin?signature=fresh";
  const item = {
    id,
    url: "https://example.test/file.bin?signature=expired",
    destination: "C:\\Downloads\\file.bin",
    status: "failed",
    error: "probe: HTTP 403 Forbidden",
    recovery: "",
    completed: 512,
    total: 1024,
    priority: 0,
    createdAt: "2026-11-16T07:00:00Z",
    updatedAt: "2026-11-16T07:00:00Z",
  };
  const refreshes: unknown[][] = [];
  const restarts: unknown[][] = [];
  await mockDesktop(page, {
    List: () => [item],
    Reauthenticate: (...args) => {
      refreshes.push(args);
      item.url = fresh;
      item.recovery = "restart-required";
      return null;
    },
    Restart: (...args) => {
      restarts.push(args);
      return null;
    },
  });

  await page.goto("/");
  const rowName = page.getByText("file.bin", { exact: true });
  await rowName.click({ button: "right" });
  await page.getByRole("menuitem", { name: "Refresh download link" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: "Fresh URL or cURL command" }).fill(fresh);
  await dialog.getByRole("button", { name: "Use fresh link" }).click();
  await expect(dialog).toHaveCount(0);
  expect(refreshes).toEqual([[id, fresh]]);

  await page.reload();
  await expect(page.getByText("The file at this link does not match the saved data.")).toBeVisible();
  await rowName.click({ button: "right" });
  await expect(page.getByRole("menuitem", { name: "Retry", exact: true })).toBeVisible(); // it keeps the saved data
  await page.getByRole("menuitem", { name: "Recover download" }).click();
  await expect(dialog.getByText(/discards the partial download/)).toBeVisible();
  expect(restarts).toEqual([]);
  await dialog.getByRole("button", { name: "Restart from beginning" }).click();
  await expect(dialog).toHaveCount(0);
  expect(restarts).toEqual([[id]]);
});

test("a web page can be what the user wants", async ({ page }) => {
  const item = {
    id: "page", url: "https://example.test/articles/42", destination: "/downloads/42", status: "queued",
    failure: "web-page", retryAt: new Date(Date.now() + 3_600_000).toISOString(),
    completed: 512, total: 1024, priority: 0, createdAt: "2026-11-16T07:00:00Z", updatedAt: "2026-11-16T07:00:00Z",
  };
  const restarts: unknown[][] = [];
  await mockDesktop(page, { List: () => [item], Restart: (...args) => { restarts.push(args); } });
  await page.goto("/");
  await page.getByRole("listitem").click({ button: "right" });
  await page.getByRole("menuitem", { name: "Refresh download link" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText("If that page is what you want")).toBeVisible();
  await dialog.getByRole("button", { name: "Restart from beginning" }).click();
  await expect(dialog).toHaveCount(0);
  expect(restarts).toEqual([["page"]]);
});

test("explains a web page in place of the file and takes a fresh link while it waits", async ({ page }) => {
  const item = {
    id: "portal", url: "https://example.test/film.mkv?token=old", destination: "/downloads/film.mkv", status: "queued",
    failure: "web-page", error: "the server sent a web page instead of the file", retryAt: new Date(Date.now() + 3_600_000).toISOString(),
    completed: 512, total: 1024, priority: 0, createdAt: "2026-11-16T07:00:00Z", updatedAt: "2026-11-16T07:00:00Z",
  };
  const refreshes: unknown[][] = [];
  await mockDesktop(page, { List: () => [item], Reauthenticate: (...args) => { refreshes.push(args); } });
  await page.goto("/");
  const row = page.getByRole("listitem");
  await expect(row).toContainText(/Retrying in .*Got a web page instead of the file/);
  await row.getByRole("button", { name: "Details for film.mkv" }).press("Enter");
  const details = page.getByRole("dialog", { name: "Download details" });
  await expect(details.getByText(/asks you to sign in/)).toBeVisible();
  await expect(details.getByRole("button", { name: "Retry now" })).toBeVisible();
  await details.getByRole("button", { name: "Refresh download link" }).click();
  const dialog = page.getByRole("dialog", { name: "Recover download" });
  await dialog.getByRole("textbox").fill("https://example.test/film.mkv?token=new");
  await dialog.getByRole("button", { name: "Use fresh link" }).click();
  await expect.poll(() => refreshes).toEqual([["portal", "https://example.test/film.mkv?token=new"]]);
});

test("says so when the wait for a retry ends while the dialog is open", async ({ page }) => {
  const item = {
    id: "wait", url: "https://example.test/film.mkv", destination: "/downloads/film.mkv", status: "queued", failure: "network",
    retryAt: new Date(Date.now() + 3_600_000).toISOString(), completed: 512, total: 1024, priority: 0,
    createdAt: "2026-11-16T07:00:00Z", updatedAt: "2026-11-16T07:00:00Z",
  };
  await mockDesktop(page, { List: () => [item], Reauthenticate: () => { throw new Error("the service is busy"); } });
  await page.goto("/");
  await page.getByRole("listitem").click({ button: "right" });
  await page.getByRole("menuitem", { name: "Refresh download link" }).click();
  const dialog = page.getByRole("dialog", { name: "Recover download" });
  await dialog.getByRole("textbox").fill("https://example.test/film.mkv?token=new");
  await dialog.getByRole("button", { name: "Use fresh link" }).click();
  await expect(dialog.getByRole("status")).toHaveText("the service is busy"); // an older error gives way to the news
  await page.evaluate((item) => (window as any)._wails.dispatchWailsEvent({ name: "download", data: { type: "updated", item, sequence: 1 } }), { ...item, status: "running", retryAt: undefined });
  await expect(dialog.getByRole("status")).toHaveText("This download is active again. To use another link, pause it first.");
  await expect(dialog.getByRole("button", { name: "Use fresh link" })).toBeDisabled();
  await expect(dialog.getByRole("textbox")).toHaveValue("https://example.test/film.mkv?token=new");
  await page.evaluate((item) => (window as any)._wails.dispatchWailsEvent({ name: "download", data: { type: "updated", item, sequence: 2 } }), { ...item, status: "completed", completed: 1024, retryAt: undefined, failure: "" });
  await expect(dialog.getByRole("status")).toHaveText("This download has finished.");
});
