import { expect, test } from "@playwright/test";

import { chooseSelect, login } from "./helpers";

function rgbSum(cssColor: string): number {
  const parts = cssColor.match(/\d+/g)?.slice(0, 3).map(Number) ?? [];
  return (parts[0] ?? 255) + (parts[1] ?? 255) + (parts[2] ?? 255);
}

test("TDesign controls use AIGate palette and dark overlays are dark without CSP violations", async ({ page }) => {
  const cspErrors: string[] = [];
  page.on("console", (msg) => {
    if (msg.type() === "error" && /Content Security Policy|Refused to/i.test(msg.text())) {
      cspErrors.push(msg.text());
    }
  });
  page.on("pageerror", (err) => {
    if (/Content Security Policy/i.test(err.message)) cspErrors.push(err.message);
  });

  await page.addInitScript(() => {
    localStorage.setItem("aigate.ui.theme", "dark");
    localStorage.setItem("aigate.ui.lang", "en");
  });
  await page.emulateMedia({ colorScheme: "dark" });
  await login(page);
  await expect(page.locator("html")).toHaveClass(/dark/);

  const brand = await page.evaluate(() => {
    // 直接读自定义属性得到的字符串格式不稳定（var() 是否展开、空格/逗号写法随浏览器而异）；
    // 挂一个临时元素把 var(--td-brand-color) 解析成真实背景色再读。
    const probe = document.createElement("div");
    probe.style.backgroundColor = "var(--td-brand-color)";
    document.body.appendChild(probe);
    const color = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return color;
  });
  // 暗色品牌色用 blue-600：blue-500(65,118,230) 对白字约 4.24:1 不达 4.5:1，blue-600(37,99,235) 约 5.17:1
  expect(brand).toBe("rgb(37, 99, 235)");

  await page.getByTestId("lang-switch").locator("input").first().click();
  const option = page.locator(".t-popup.t-select__dropdown:visible li.t-select-option").first();
  await expect(option).toBeVisible();
  const panelBg = await option.evaluate((el) => {
    const panel = el.closest(".t-popup.t-select__dropdown, .t-select__dropdown") ?? el.parentElement;
    return panel ? getComputedStyle(panel).backgroundColor : "rgb(255,255,255)";
  });
  expect(rgbSum(panelBg)).toBeLessThan(450);
  await page.keyboard.press("Escape");

  await page.goto("/ui/keys");
  const newBtn = page.getByRole("button", { name: "New key", exact: true }).first();
  await expect(newBtn).toBeVisible();
  await newBtn.click();
  const drawerDlg = page.getByRole("dialog").filter({ hasText: /.+/ }).last();
  await expect(drawerDlg).toBeVisible();
  const drawerBg = await drawerDlg.evaluate((el) => getComputedStyle(el).backgroundColor);
  expect(rgbSum(drawerBg)).toBeLessThan(450);
  await page.keyboard.press("Escape");

  expect(cspErrors).toEqual([]);
});

test("light/dark/system themes and zh-CN/en never overflow horizontally", async ({ page }) => {
  test.setTimeout(120_000);
  await page.emulateMedia({ colorScheme: "dark" });
  await login(page);
  const targets = [
    { path: "/ui/", heading: { en: "Overview", "zh-CN": "总览" } },
    { path: "/ui/keys", heading: { en: "Keys", "zh-CN": "密钥" } },
    { path: "/ui/settings", heading: { en: "Settings", "zh-CN": "设置" } },
  ];
  for (const theme of ["light", "dark", "system"] as const) {
    for (const lang of ["zh-CN", "en"] as const) {
      await page.evaluate(
        ({ theme, lang }) => {
          localStorage.setItem("aigate.ui.theme", theme);
          localStorage.setItem("aigate.ui.lang", lang);
        },
        { theme, lang },
      );
      for (const target of targets) {
        await page.goto(target.path);
        await expect(page.locator("html")).toHaveAttribute("lang", lang);
        if (theme === "light") {
          await expect(page.locator("html")).not.toHaveClass(/dark/);
        } else {
          await expect(page.locator("html")).toHaveClass(/dark/);
        }
        await expect(page.getByRole("heading", { name: target.heading[lang], level: 1 })).toBeVisible();
        for (const width of [390, 1280]) {
          await page.setViewportSize({ width, height: 800 });
          await page.waitForTimeout(100);
          const overflow = await page.evaluate(
            () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
          );
          expect(overflow, `${theme}/${lang} ${target.path} @${width}px`).toBeLessThanOrEqual(0);
        }
      }
    }
  }
});

test("clicking a Field label focuses its TDesign input", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem("aigate.ui.lang", "en");
  });
  await login(page);
  await page.goto("/ui/keys");
  await page.getByRole("button", { name: "New key", exact: true }).first().click();
  const drawer = page.getByRole("dialog", { name: "New key" });
  await expect(drawer).toBeVisible();
  await drawer.getByText("Name", { exact: true }).click();
  await expect(drawer.getByLabel("Name")).toBeFocused();
});

test("no nested label elements on migrated pages and overlays", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem("aigate.ui.lang", "en");
  });
  await login(page);
  for (const path of ["/ui/", "/ui/keys", "/ui/settings"]) {
    await page.goto(path);
    await expect(page.locator("h1")).toBeVisible();
    expect(await page.locator("label label").count(), path).toBe(0);
  }

  await page.goto("/ui/keys");
  await page.getByRole("button", { name: "New key", exact: true }).first().click();
  const drawer = page.getByRole("dialog", { name: "New key" });
  await expect(drawer).toBeVisible();
  expect(await page.locator("label label").count(), "keys drawer").toBe(0);
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();

  await page.goto("/ui/settings");
  await expect(page.getByRole("heading", { name: "Settings", level: 1 })).toBeVisible();
  const tabs = page.getByRole("tab");
  const tabCount = await tabs.count();
  expect(tabCount).toBeGreaterThan(0);
  for (let i = 0; i < tabCount; i++) {
    await tabs.nth(i).click();
    await expect(tabs.nth(i)).toHaveAttribute("aria-selected", "true");
    expect(await page.locator("label label").count(), `settings tab ${i}`).toBe(0);
  }
});

test("TDesign built-in texts follow the AIGate language", async ({ page }) => {
  await page.addInitScript(() => {
    localStorage.setItem("aigate.ui.lang", "en");
    localStorage.setItem("aigate.ui.theme", "light");
  });
  await login(page);
  await page.goto("/ui/keys");
  await page.getByRole("button", { name: "New key", exact: true }).first().click();
  let drawer = page.getByRole("dialog", { name: "New key" });
  await expect(drawer).toBeVisible();
  await expect(drawer.getByLabel("Name")).toHaveAttribute("placeholder", "please enter");
  await expect(drawer.getByPlaceholder("select date")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();

  await chooseSelect(page, { testId: "lang-switch" }, "简体中文");
  await expect(page.getByRole("heading", { name: "密钥", level: 1 })).toBeVisible();
  await page.getByRole("button", { name: "新建密钥", exact: true }).first().click();
  drawer = page.getByRole("dialog", { name: "新建密钥" });
  await expect(drawer).toBeVisible();
  await expect(drawer.getByLabel("名称")).toHaveAttribute("placeholder", "请输入");
  await expect(drawer.getByPlaceholder("请选择日期")).toBeVisible();
});
