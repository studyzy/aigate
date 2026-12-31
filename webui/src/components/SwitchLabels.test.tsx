const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it } from "vitest";

import { setLang, translate } from "@/i18n";
import { setTheme } from "@/theme";
import { selectOptionByLabel } from "@/test/tdesign";

import { LangSwitch } from "./LangSwitch";
import { ThemeSwitch } from "./ThemeSwitch";

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});
afterEach(() => {
  cleanup();
  setLang("system");
  setTheme("system");
  localStorage.clear();
});

describe("header switches", () => {
  it("shows distinct visible labels and exactly two decorative icon wrappers", () => {
    const { container } = render(
      <>
        <LangSwitch />
        <ThemeSwitch />
      </>,
    );
    const decorativeIcons = container.querySelectorAll("[data-switch-icon]");
    expect(decorativeIcons).toHaveLength(2);
    decorativeIcons.forEach((el) => {
      expect(el.getAttribute("aria-hidden")).toBe("true");
      expect(el.querySelector("svg")).not.toBeNull();
    });

    const langControl = screen.getByLabelText("Language");
    const themeControl = screen.getByLabelText("Theme");
    expect(langControl).toBeInstanceOf(HTMLInputElement);
    expect(themeControl).toBeInstanceOf(HTMLInputElement);

    expect(langControl.closest("label")?.textContent).toContain("Language");
    expect(themeControl.closest("label")?.textContent).toContain("Theme");
    expect(screen.getByText("Language").classList.contains("sr-only")).toBe(true);
    expect(screen.getByText("Theme").classList.contains("sr-only")).toBe(true);
    // 窄屏必须仍有可访问名称（sr-only 文本不可用 display:none 隐藏）
    expect(screen.getByLabelText("Language")).toBe(langControl);
    expect(screen.getByLabelText("Theme")).toBe(themeControl);
  });

  it("keeps localized accessible names and changes language/theme through TDesign Select", async () => {
    render(
      <>
        <LangSwitch />
        <ThemeSwitch />
      </>,
    );

    const lang = screen.getByLabelText("Language") as HTMLInputElement;
    const theme = screen.getByLabelText("Theme") as HTMLInputElement;
    expect(lang).toHaveValue(translate("en", "lang.system"));
    expect(theme).toHaveValue(translate("en", "theme.system"));
    expect(lang).toBeEnabled();
    expect(theme).toBeEnabled();

    await selectOptionByLabel("Language", translate("en", "lang.zh-CN"));
    await waitFor(() => expect(localStorage.getItem("aigate.ui.lang")).toBe("zh-CN"));
    expect(screen.getByLabelText("语言")).toBe(lang);
    expect(screen.getByLabelText("主题")).toBe(theme);

    await selectOptionByLabel("主题", translate("zh-CN", "theme.dark"));
    await waitFor(() => expect(localStorage.getItem("aigate.ui.theme")).toBe("dark"));
    expect(document.documentElement).toHaveClass("dark");
  });
});
