import { readFileSync } from "node:fs";
import { extname, join } from "node:path";
import { expect, test, type Page } from "@playwright/test";

const extension = join(import.meta.dirname, "../../../extension");
const contentTypes: Record<string, string> = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
const messages = (locale: string) => JSON.parse(readFileSync(join(extension, "_locales", locale, "messages.json"), "utf8"));

type Reply = { status: string; id?: string; code?: string } | null;

// Serves the real popup with a stubbed browser API. A null reply means NimGet is not running.
async function openPopup(page: Page, reply: Reply, { locale = "en", stored = {} } = {}) {
  await page.setViewportSize({ width: 336, height: 600 });
  await page.route("http://extension.test/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    return route.fulfill({ contentType: contentTypes[extname(path)], body: readFileSync(join(extension, path)) });
  });
  await page.route("http://127.0.0.1:51000/**", (route) => reply
    ? route.fulfill({ json: reply, headers: { "Access-Control-Allow-Origin": "*", "Access-Control-Allow-Headers": "*" } })
    : route.abort());
  await page.addInitScript(({ messages, locale, stored }) => {
    const local: Record<string, unknown> = { pairingCredential: "fixture", ...stored };
    Object.assign(globalThis, {
      stored: local,
      chrome: {
        i18n: {
          getMessage: (key: string, values: string | string[] = []) => key === "@@ui_locale" ? locale
            : (messages[key]?.message ?? `MISSING ${key}`).replace(/\$(\d)/g, (_: string, n: number) => [values].flat()[n - 1]),
        },
        storage: {
          local: {
            get: async (key: string | null) => {
              if (key === null) return { ...local };
              if (local[key] === "unreadable") throw new Error("storage");
              return { [key]: local[key] };
            },
            set: async (values: object) => { Object.assign(local, values); },
            setAccessLevel: async () => {},
          },
          onChanged: { addListener() {} },
        },
      },
    });
  }, { messages: messages(locale), locale, stored });
  await page.goto("http://extension.test/popup.html");
}

const states: [name: string, reply: Reply, status: string, actions: string[]][] = [
  ["connected", { status: "connected" }, "Connected", []],
  ["awaiting approval", { status: "awaiting-approval", id: "0123456789abcdef", code: "482913" }, "Awaiting approval", []],
  ["denied", { status: "denied" }, "Pairing denied", ["Request pairing"]],
  ["not reachable", null, "Disconnected", ["Open NimGet"]],
];
for (const [name, reply, status, actions] of states) {
  test(`the popup offers only what helps when ${name}`, async ({ page }) => {
    await openPopup(page, reply);
    await expect(page.getByText(status, { exact: true })).toBeVisible();
    await expect(page.getByRole("button")).toHaveText(actions);
    await expect(page.getByText("482913")).toBeVisible({ visible: name === "awaiting approval" });
  });
}

test("capture is switched in the popup and exclusions are saved separately", async ({ page }) => {
  await openPopup(page, { status: "connected" });
  const settings = () => page.evaluate(() => (globalThis as unknown as { stored: Record<string, unknown> }).stored.captureSettings);
  const capture = page.getByRole("switch", { name: "Send browser downloads to NimGet" });
  await expect(capture).toBeChecked();
  await capture.click();
  await expect.poll(settings).toEqual({ enabled: false, sites: [], types: [] });

  await page.getByText("Exclusions", { exact: true }).click();
  await page.getByLabel("Excluded websites").fill("https://example.com/");
  await page.getByRole("button", { name: "Save exclusions" }).click();
  expect(await settings()).toEqual({ enabled: false, sites: [], types: [] });

  await page.getByLabel("Excluded websites").fill("example.com");
  await page.getByLabel("Excluded file extensions").fill(".iso, tar.gz");
  await page.getByRole("button", { name: "Save exclusions" }).click();
  await expect(page.getByText("Exclusions saved.")).toBeVisible();
  await expect(page.getByText("Exclusions (3)")).toBeVisible();
  expect(await settings()).toEqual({ enabled: false, sites: ["example.com"], types: ["iso", "tar.gz"] });
});

for (const locale of ["en", "zh_CN"]) {
  test(`the popup has every text and fits in ${locale}`, async ({ page }) => {
    await openPopup(page, { status: "connected" }, {
      locale,
      stored: {
        manualHandoffResult: "handoffUnconfirmed",
        "manualHandoff:a": { createdAt: 0, feedback: "handoffStoreFailure", request: { handoffId: "a", url: "https://a-very-long-subdomain.of-some-content-delivery-network.example.net/file" } },
      },
    });
    await page.locator("summary").click();
    await expect(page.getByRole("listitem")).toHaveCount(1);
    await expect(page.locator("body")).not.toContainText("MISSING");
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(336);
  });
}

test("both languages have the same texts", () => {
  expect(Object.keys(messages("zh_CN"))).toEqual(Object.keys(messages("en")));
});

test("the popup says that it cannot read the capture settings", async ({ page }) => {
  await openPopup(page, { status: "connected" }, { stored: { captureSettings: "unreadable" } });
  await expect(page.getByText("The browser couldn’t read the capture settings.")).toBeVisible();
  await expect(page.locator("summary")).toHaveText("Exclusions");
});

test("contrast themes show the native capture switch", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active" });
  await openPopup(page, { status: "connected" });
  await expect(page.getByRole("switch")).toHaveCSS("appearance", "auto");
});
