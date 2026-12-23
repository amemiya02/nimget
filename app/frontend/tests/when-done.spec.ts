import { expect, test } from "@playwright/test";
import { mockDesktop } from "./desktop";

test("the window says that the computer will shut down, and takes it back with one click", async ({ page }) => {
  const calls: unknown[] = [];
  await mockDesktop(page, { SetWhenDone: (action) => { calls.push(action); } });
  await page.setViewportSize({ width: 820, height: 500 }); // the smallest window shows it too
  await page.goto("/");
  await page.getByRole("button", { name: "More", exact: true }).press("Enter");
  const menu = page.getByRole("menu", { name: "More" });
  const choices = menu.getByRole("group", { name: "When the queue finishes" }).getByRole("menuitemradio");
  await expect(choices).toHaveText(["Do nothing", "Sleep", "Shut down"]);
  expect((await menu.boundingBox())!.width).toBeLessThan(300); // as wide as its longest entry, not as all of them
  await expect(menu.getByRole("menuitemradio", { name: "Do nothing" })).toBeChecked();
  await menu.getByRole("menuitemradio", { name: "Shut down" }).click();
  const armed = page.getByRole("complementary").getByRole("status");
  await expect(armed).toHaveText("Shuts down when done");
  await expect(armed).toBeInViewport({ ratio: 1 });

  await page.getByRole("button", { name: "More", exact: true }).press("Enter");
  await expect(menu.getByRole("menuitemradio", { name: "Shut down" })).toBeChecked();
  await page.keyboard.press("Escape");
  await armed.getByRole("button", { name: "Cancel" }).click();
  await expect(armed).toHaveCount(0);
  await expect(page.getByRole("textbox", { name: "Search downloads" })).toBeFocused();
  expect(calls).toEqual(["shutdown", ""]);
});

test("shows an action that was chosen before the window opened", async ({ page }) => {
  await mockDesktop(page, { WhenDone: () => "sleep" });
  await page.goto("/");
  await expect(page.getByText("Sleeps when done")).toBeVisible();
});

test("a refused action is not shown as chosen", async ({ page }) => {
  await mockDesktop(page, { SetWhenDone: () => { throw new Error("NimGet may not shut down this computer"); } });
  await page.goto("/");
  await page.getByRole("button", { name: "More", exact: true }).press("Enter");
  await page.getByRole("menuitemradio", { name: "Shut down" }).click();
  await expect(page.getByRole("alert")).toContainText("may not shut down");
  await expect(page.getByText("Shuts down when done")).toHaveCount(0);
});
