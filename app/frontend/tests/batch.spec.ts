import { expect, test, type Page } from "@playwright/test";
import type { Request } from "../bindings/github.com/amemiya02/nimget/internal/download";
import { mockDesktop } from "./desktop";

const firstURL = "https://example.test/first.zip";
const badURL = "invalid URL";
const lastURL = "https://example.test/last.zip";
const reason = "Download URL must be an absolute HTTP or HTTPS URL";

/** addAll stands in for the host: it refuses badURL and records the links of each call. */
function addAll(calls: string[][], refuse = (url: string) => url === badURL ? reason : "") {
  return (input: unknown) => {
    const urls = (input as Request[]).map(({ url }) => url);
    calls.push(urls);
    return urls.map(refuse);
  };
}

async function submit(page: Page, urls: string[]) {
  await page.getByRole("button", { name: "New download" }).first().click();
  const dialog = page.getByRole("dialog", { name: "New download" });
  await dialog.getByRole("textbox", { name: /^Links/ }).fill(urls.join("\n"));
  await dialog.getByRole("button", { name: `Add ${urls.length} downloads` }).click();
  return dialog;
}

/** drop drops a link on the window. */
async function drop(page: Page, url: string) {
  const dataTransfer = await page.evaluateHandle((url) => {
    const transfer = new DataTransfer();
    transfer.setData("text/uri-list", url);
    return transfer;
  }, url);
  await page.locator(".shell").dispatchEvent("drop", { dataTransfer });
}

test("shows only the refused links of a batch, each with its reason", async ({ page }) => {
  const calls: string[][] = [];
  await mockDesktop(page, { AddAll: addAll(calls) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, badURL, lastURL]);

  await expect(dialog.getByRole("status")).toHaveText("Added 2. Not added: 1.");
  await expect(dialog.getByRole("status")).toBeFocused();
  const link = dialog.getByRole("textbox", { name: "Link 1" });
  await expect(link).toHaveValue(badURL);
  await expect(link).toHaveAccessibleDescription(reason);
  await expect(dialog.getByRole("textbox", { name: /^Link \d/ })).toHaveCount(1);
  await expect(dialog).not.toContainText(firstURL);
  expect(calls).toEqual([[firstURL, badURL, lastURL]]);
});

test("closes and says how many were added when none was refused", async ({ page }) => {
  await mockDesktop(page, { AddAll: addAll([]) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, lastURL, firstURL]); // the same link twice is deliberate
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Notifications" })).toContainText("Added 3 downloads");
});

test("reopens refused links and tries only those again", async ({ page }) => {
  const correctedURL = "https://example.test/corrected.zip";
  const calls: string[][] = [];
  let attempts = 0;
  await mockDesktop(page, {
    AddAll: addAll(calls, (url) => url === badURL ? reason : url === correctedURL && ++attempts === 1 ? "The disk is busy" : ""),
  });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, badURL]);
  await expect(dialog.getByRole("status")).toHaveText("Added 1. Not added: 1.");
  await dialog.getByRole("button", { name: "Close", exact: true }).last().click();
  await expect(dialog).toHaveCount(0);

  await page.getByRole("button", { name: "New download" }).first().click();
  await expect(dialog.getByRole("status")).toHaveText("Added 1. Not added: 1.");
  await dialog.getByRole("textbox", { name: "Link 1" }).fill(` ${correctedURL} `);
  await dialog.getByRole("button", { name: "Try these again" }).click();
  await expect(dialog.getByText("The disk is busy")).toBeVisible();
  await dialog.getByRole("button", { name: "Try these again" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Notifications" })).toContainText("Added 2 downloads");
  expect(calls).toEqual([[firstURL, badURL], [correctedURL], [correctedURL]]);
});

test("shows the progress of a long batch, which goes on while the dialog is closed", async ({ page }) => {
  let finish!: (refusals: string[]) => void;
  await mockDesktop(page, { AddAll: () => new Promise((resolve) => { finish = resolve; }) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, badURL, lastURL]);
  await expect(dialog.getByText("Adding 0 of 3…")).toBeVisible();
  await page.evaluate(() => (window as any)._wails.dispatchWailsEvent({ name: "batch", data: 2 }));
  await expect(dialog.getByRole("progressbar", { name: "Adding 2 of 3…" })).toHaveJSProperty("value", 2);
  await expect(dialog.getByRole("textbox", { name: /^Links/ })).not.toBeEditable();

  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  finish(["", reason, ""]);
  const notices = page.getByRole("region", { name: "Notifications" });
  await expect(notices).toContainText("Added 2. Not added: 1.");
  await notices.getByRole("button", { name: "Review" }).click();
  await expect(dialog.getByRole("textbox", { name: "Link 1" })).toHaveValue(badURL);
});

test("a wrong option is reported once and submits nothing", async ({ page }) => {
  const calls: string[][] = [];
  await mockDesktop(page, { AddAll: addAll(calls) });
  await page.goto("/");
  await page.getByRole("button", { name: "New download" }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("textbox", { name: /^Links/ }).fill([firstURL, lastURL].join("\n"));
  await dialog.getByRole("button", { name: "Options" }).click();
  await dialog.getByRole("textbox", { name: "Speed limit" }).fill("fast");
  await dialog.getByRole("button", { name: "Add 2 downloads" }).click();
  await expect(dialog.getByRole("alert")).toContainText("speed");
  expect(calls).toEqual([]);
});

test("adds every link of a pattern, and a single link on its own", async ({ page }) => {
  const calls: string[][] = [];
  const single: string[] = [];
  await mockDesktop(page, {
    ExpandBatch: () => [firstURL, badURL, firstURL],
    AddAll: addAll(calls),
    Add: (input) => {
      const { url } = input as Request;
      single.push(url);
      return { id: "task", url };
    },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "New download" }).first().click();
  const dialog = page.getByRole("dialog");
  const links = dialog.getByRole("textbox", { name: /^Links/ });
  await links.fill("https://example.test/{first,refused,first}.zip");
  await dialog.getByRole("button", { name: "Add 3 downloads" }).click();
  await expect(dialog.getByRole("status")).toHaveText("Added 2. Not added: 1.");

  await dialog.getByRole("button", { name: "Start new download" }).click();
  await expect(links).toBeEmpty();
  await links.fill(firstURL);
  await dialog.getByRole("button", { name: "Download", exact: true }).click();
  await expect(dialog).toHaveCount(0);
  expect(calls).toEqual([[firstURL, badURL, firstURL]]);
  expect(single).toEqual([firstURL]);
});

test("offers a dropped link as a new download while refused links are kept", async ({ page }) => {
  await mockDesktop(page, { AddAll: addAll([]) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, badURL]);
  await expect(dialog.getByRole("status")).toHaveText("Added 1. Not added: 1.");
  await dialog.getByRole("button", { name: "Close", exact: true }).last().click();

  await drop(page, lastURL);
  await expect(dialog.getByRole("status")).toHaveText("Added 1. Not added: 1.");
  await dialog.getByRole("button", { name: "Start new download with supplied link" }).click();
  await expect(dialog.getByRole("textbox", { name: /^Links/ })).toHaveValue(lastURL);
});

for (const [outcome, finishes] of [
  ["succeeds", (finish: (refusals: string[]) => void) => finish(["", ""])],
  ["fails", (_: unknown, fail: (err: Error) => void) => fail(new Error("The service stopped"))],
] as const) {
  test(`a link dropped during a batch is kept when the batch ${outcome}`, async ({ page }) => {
    let finish!: (refusals: string[]) => void;
    let fail!: (err: Error) => void;
    await mockDesktop(page, { AddAll: () => new Promise((resolve, reject) => { [finish, fail] = [resolve, reject]; }) });
    await page.goto("/");
    const dialog = await submit(page, [firstURL, lastURL]);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);

    await drop(page, "https://example.test/dropped.zip");
    await expect(dialog.getByText("Adding 0 of 2…")).toBeVisible();
    await expect(dialog.getByText("Your new link comes next.")).toBeVisible();
    finishes(finish, fail);
    if (outcome === "fails") {
      await expect(dialog.getByRole("alert")).toHaveText("The service stopped");
      await expect(dialog.getByRole("textbox", { name: /^Links/ })).toHaveValue([firstURL, lastURL].join("\n"));
      await dialog.getByRole("button", { name: "Start new download with supplied link" }).click();
    }
    await expect(dialog.getByRole("textbox", { name: /^Links/ })).toHaveValue("https://example.test/dropped.zip");
    await expect(dialog.getByRole("button", { name: "Download", exact: true })).toBeEnabled();
  });
}

test("a batch that failed while the dialog was closed can be sent again", async ({ page }) => {
  let fail!: (err: Error) => void;
  const calls: string[][] = [];
  await mockDesktop(page, {
    AddAll: (input) => {
      calls.push((input as Request[]).map(({ url }) => url));
      return calls.length === 1 ? new Promise((_, reject) => { fail = reject; }) : ["", ""];
    },
  });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, lastURL]);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  fail(new Error("The service stopped"));
  const notices = page.getByRole("region", { name: "Notifications" });
  await expect(notices.getByRole("alert")).toContainText("The service stopped");
  await notices.getByRole("button", { name: "Review" }).click();
  await expect(notices.getByRole("alert")).toHaveCount(0); // it has done its work
  await dialog.getByRole("button", { name: "Add 2 downloads" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("button", { name: "New download" }).first()).toBeFocused();
  await expect(notices).toContainText("Added 2 downloads");
  expect(calls).toEqual([[firstURL, lastURL], [firstURL, lastURL]]);
});

test("a report about refused links goes away once they were seen", async ({ page }) => {
  let finish!: (refusals: string[]) => void;
  await mockDesktop(page, { AddAll: () => new Promise((resolve) => { finish = resolve; }) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, badURL]);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  finish(["", reason]);
  const notices = page.getByRole("region", { name: "Notifications" });
  await expect(notices).toContainText("Added 1. Not added: 1.");
  await page.getByRole("button", { name: "New download" }).first().click(); // not through the report
  await expect(dialog.getByRole("textbox", { name: "Link 1" })).toHaveValue(badURL);
  await expect(notices).not.toContainText("Not added");
});

test("sends cURL headers only to the links of the same origin", async ({ page }) => {
  const headers = { Cookie: "fixture=bound" };
  const requests: Request[] = [];
  await mockDesktop(page, {
    ParseCurl: () => ({ url: firstURL, headers }),
    AddAll: (input) => {
      requests.push(...input as Request[]);
      return requests.map(() => "");
    },
  });
  await page.goto("/");
  await page.getByRole("button", { name: "New download" }).first().click();
  const dialog = page.getByRole("dialog", { name: "New download" });
  const links = dialog.getByRole("textbox", { name: /^Links/ });
  await links.fill(`curl '${firstURL}' -H 'Cookie: fixture=bound'`);
  await expect(links).toHaveValue(firstURL);
  await links.fill([firstURL, "https://other.test/a.zip", lastURL, "http://example.test/b.zip"].join("\n"));
  await dialog.getByRole("button", { name: "Add 4 downloads" }).click();
  await expect(dialog).toHaveCount(0);
  expect(requests.map((request) => request.headers ?? null)).toEqual([headers, null, headers, null]);
});

for (const [way, act] of [
  ["Ctrl+Enter", (page: Page) => page.keyboard.press("Control+Enter")],
  ["the button", (page: Page) => page.getByRole("button", { name: "Download", exact: true }).press("Enter")],
] as const) {
  test(`keeps the focus when a link sent with ${way} is refused`, async ({ page }) => {
    await mockDesktop(page, { Add: () => { throw new Error("The folder is read-only"); } });
    await page.goto("/");
    await page.getByRole("button", { name: "New download" }).first().click();
    const dialog = page.getByRole("dialog");
    await dialog.getByRole("textbox", { name: /^Links/ }).fill(firstURL);
    await act(page);
    await expect(dialog.getByRole("alert")).toHaveText("The folder is read-only");
    await expect(way === "the button"
      ? dialog.getByRole("button", { name: "Download", exact: true })
      : dialog.getByRole("textbox", { name: /^Links/ })).toBeFocused();
  });
}

test("a waiting link is offered when the batch ends behind a closed dialog", async ({ page }) => {
  const calls: ((refusals: string[]) => void)[] = [];
  await mockDesktop(page, { AddAll: () => new Promise((resolve) => { calls.push(resolve); }) });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, lastURL]);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await drop(page, "https://example.test/dropped.zip");
  await expect(dialog.getByText("Your new link comes next.")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await drop(page, "https://example.test/second.zip");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  calls[0](["", ""]);
  const notices = page.getByRole("region", { name: "Notifications" });
  await expect(notices).toContainText("Added 2 downloads");
  await expect(notices).toContainText("https://example.test/dropped.zip https://example.test/second.zip");
  await expect(dialog).toHaveCount(0); // it does not open by itself
  await notices.getByRole("button", { name: "Download" }).click();
  await expect(dialog.getByRole("textbox", { name: /^Links/ })).toHaveValue("https://example.test/dropped.zip\nhttps://example.test/second.zip");
  await dialog.getByRole("button", { name: "Add 2 downloads" }).click();
  await expect.poll(() => calls.length).toBe(2);
  calls[1](["", ""]);
  await expect(dialog).toHaveCount(0);
  await expect(notices.getByRole("button", { name: "Download" })).toHaveCount(0);
});

test("links that the service did not take stay until they are sent or given up", async ({ page }) => {
  await mockDesktop(page, { AddAll: () => { throw new Error("The service stopped"); } });
  await page.goto("/");
  const dialog = await submit(page, [firstURL, lastURL]);
  await expect(dialog.getByRole("alert")).toHaveText("The service stopped");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await page.getByRole("button", { name: "New download" }).first().click();
  const links = dialog.getByRole("textbox", { name: /^Links/ });
  await expect(links).toHaveValue([firstURL, lastURL].join("\n"));
  await dialog.getByRole("button", { name: "Start new download" }).click();
  await expect(links).toBeEmpty();
  await expect(links).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await page.getByRole("button", { name: "New download" }).first().click();
  await expect(links).toBeEmpty();
});

for (const when of ["before", "during"]) {
  test(`a link offered ${when} a batch is neither lost nor offered twice`, async ({ page }) => {
    const offered = "https://example.test/copied.zip";
    const added: string[] = [];
    let finish!: (refusals: string[]) => void;
    await mockDesktop(page, {
      AddAll: () => new Promise((resolve) => { finish = resolve; }),
      Add: (request) => { added.push((request as Request).url); return { id: "one" }; },
    });
    await page.goto("/");
    const copy = () => page.evaluate((data) => (window as any)._wails.dispatchWailsEvent({ name: "clipboard", data }), offered);
    const notices = page.getByRole("region", { name: "Notifications" });
    const take = notices.getByRole("button", { name: "Download" });
    if (when === "before") {
      await expect(page.getByRole("heading", { name: "No downloads yet" })).toBeVisible();
      await copy();
      await expect(take).toBeVisible();
    }
    const dialog = await submit(page, [firstURL, lastURL]);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    if (when === "before") {
      await take.click();
      await expect(dialog.getByText("Your new link comes next.")).toBeVisible();
      finish(["", ""]);
    } else {
      await copy();
      finish(["", ""]);
      await expect(notices).toContainText("Added 2 downloads");
      await take.click();
    }
    await expect(dialog.getByRole("textbox", { name: /^Links/ })).toHaveValue(offered);
    await dialog.getByRole("button", { name: "Download", exact: true }).click();
    await expect(dialog).toHaveCount(0);
    await expect(take).toHaveCount(0);
    expect(added).toEqual([offered]);
  });
}
