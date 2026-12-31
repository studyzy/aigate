import { expect, test } from "@playwright/test";

import { chooseSelect, login } from "./helpers";

test("switches language and remembers it", async ({ page }) => {
  await login(page);
  await expect(page.getByRole("link", { name: "Overview" })).toBeVisible();

  await chooseSelect(page, { testId: "lang-switch" }, "简体中文");
  await expect(page.getByRole("link", { name: "总览" })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");

  await page.reload();
  await expect(page.getByRole("link", { name: "总览" })).toBeVisible();

  await chooseSelect(page, { testId: "lang-switch" }, "English");
  await expect(page.getByRole("link", { name: "Overview" })).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
});
