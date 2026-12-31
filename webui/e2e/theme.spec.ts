import { expect, test } from "@playwright/test";

import { chooseSelect, login } from "./helpers";

test("switches theme to dark, persists it, and applies before first paint", async ({ page }) => {
  await login(page);
  await chooseSelect(page, { testId: "theme-switch" }, "Dark");
  await expect(page.locator("html")).toHaveClass(/dark/);
  const bg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  expect(bg).toBe("rgb(21, 21, 23)");

  await page.reload();
  await expect(page.locator("html")).toHaveClass(/dark/);

  // 显式暗色优先于系统亮色：首屏（React 挂载前）也应已生效。
  await page.addInitScript(() => localStorage.setItem("aigate.ui.theme", "dark"));
  await page.emulateMedia({ colorScheme: "light" });
  await page.goto("/ui/");
  await expect(page.locator("html")).toHaveClass(/dark/);
});

test("system theme follows prefers-color-scheme", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await login(page);
  const select = page.getByLabel("Theme");
  await expect(select).toHaveValue("System");
  await expect(page.locator("html")).toHaveClass(/dark/);

  await page.emulateMedia({ colorScheme: "light" });
  await expect(page.locator("html")).not.toHaveClass(/dark/);
});

test("dark primary button keeps text contrast on hover", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await login(page);
  await page.goto("/ui/providers");
  const btn = page.getByRole("button", { name: "New provider" }).first();
  await expect(btn).toBeVisible();
  await btn.hover();
  const colors = await btn.evaluate((el) => {
    const cs = getComputedStyle(el);
    return { bg: cs.backgroundColor, fg: cs.color };
  });
  const [bg, fg] = [colors.bg, colors.fg].map((c) => c.match(/\d+/g)!.slice(0, 3).map(Number));
  const lum = (c: number[]) => {
    const f = (v: number) => (v /= 255) <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]);
  };
  const ratio = (Math.max(lum(bg), lum(fg)) + 0.05) / (Math.min(lum(bg), lum(fg)) + 0.05);
  expect(ratio).toBeGreaterThanOrEqual(4.5);
});

test("keyboard focus shows a visible ring on inputs", async ({ page }) => {
  await login(page);
  await page.keyboard.press("Tab");
  const focused = page.locator(":focus-visible");
  await expect(focused).toBeVisible();
  const outline = await focused.evaluate((el) => {
    const cs = getComputedStyle(el);
    return { style: cs.outlineStyle, width: cs.outlineWidth, shadow: cs.boxShadow };
  });
  const visible = (outline.style !== "none" && parseFloat(outline.width) > 0) || outline.shadow !== "none";
  expect(visible).toBe(true);
});

test("dark selected tab count keeps text contrast", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await login(page);
  await page.goto("/ui/service-models");
  const count = page.getByRole("tab").first().locator("span").first();
  await expect(count).toBeVisible();
  const colors = await count.evaluate((el) => {
    const cs = getComputedStyle(el);
    return { fg: cs.color, bg: getComputedStyle(el.closest("button")!).backgroundColor };
  });
  const [bg, fg] = [colors.bg, colors.fg].map((c) => c.match(/\d+/g)!.slice(0, 3).map(Number));
  const lum = (c: number[]) => {
    const f = (v: number) => (v /= 255) <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]);
  };
  const ratio = (Math.max(lum(bg), lum(fg)) + 0.05) / (Math.min(lum(bg), lum(fg)) + 0.05);
  expect(ratio).toBeGreaterThanOrEqual(4.5);
});

test("header switches fit without overflowing at narrow and wide viewports", async ({ page }) => {
  await login(page);
  for (const width of [390, 1280]) {
    await page.setViewportSize({ width, height: 800 });
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    for (const id of ["lang-switch", "theme-switch"]) {
      const wrapper = page.getByTestId(id);
      const box = await wrapper.boundingBox();
      const select = wrapper.locator(".t-select__wrap").first();
      const sbox = await select.boundingBox();
      expect(box).not.toBeNull();
      expect(sbox).not.toBeNull();
      expect(sbox!.x + sbox!.width).toBeLessThanOrEqual(box!.x + box!.width + 0.5);
      const clipped = await select.locator("input").first().evaluate((el) => el.scrollWidth > el.clientWidth + 1);
      expect(clipped).toBe(false);
    }
  }
});
