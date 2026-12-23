import { expect, test } from "@playwright/test";
import { mockDesktop } from "./desktop";

// A headless browser hides its scrollbars, so nothing could be pressed.
test.use({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } });

test("the scrollbar moves the list and leaves the cursor where it is", async ({ page }) => {
  const at = (i: number) => new Date(Date.UTC(2026, 10, 18) - i * 1000).toISOString();
  const items = Array.from({ length: 200 }, (_, i) => ({
    id: `task-${i}`, status: "completed", destination: `/downloads/file-${i}.zip`, url: `https://example.test/${i}`,
    total: 1, completed: 1, createdAt: at(i), updatedAt: at(i),
  }));
  await mockDesktop(page, { List: () => items });
  await page.goto("/");
  const row = page.getByRole("listitem").filter({ hasText: "file-2.zip" });
  await row.click();
  await expect(row).toBeFocused();

  const list = page.locator(".list");
  const box = (await list.boundingBox())!;
  const width = await list.evaluate((element) => element.clientWidth);
  test.skip(width >= box.width, "macOS lays its scrollbars over the list");
  await page.mouse.move(box.x + (width + box.width) / 2, box.y + 30);
  await page.mouse.down();
  await page.mouse.move(box.x + (width + box.width) / 2, box.y + 250, { steps: 5 });
  await page.mouse.up();
  expect(await list.evaluate((element) => element.scrollTop)).toBeGreaterThan(1000);
  await expect(row).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(page.getByRole("listitem").filter({ hasText: "file-3.zip" })).toBeFocused();
});
