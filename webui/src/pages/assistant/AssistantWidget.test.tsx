// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

vi.mock("./index", () => ({
  AssistantPage: ({ embedded, compact }: { embedded?: boolean; compact?: boolean }) => (
    <div
      data-testid="assistant-workspace"
      data-embedded={String(embedded)}
      data-compact={String(compact)}
    />
  ),
}));

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it } from "vitest";

import { setLang, translate } from "@/i18n";

import { AssistantWidget } from "./AssistantWidget";

describe("AssistantWidget", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
    localStorage.clear();
    setLang("system");
  });

  it("opens from the bottom-right entry and preserves the workspace while minimized", async () => {
    setLang("en");
    render(<AssistantWidget />);

    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: translate("en", "assistant.widget.open") }),
    );

    const dialog = screen.getByRole("dialog", { name: translate("en", "nav.assistant") });
    expect(dialog.hasAttribute("hidden")).toBe(false);
    expect(document.activeElement).toBe(dialog);
    const workspace = await screen.findByTestId("assistant-workspace");
    expect(workspace.getAttribute("data-embedded")).toBe("true");
    expect(workspace.getAttribute("data-compact")).toBe("true");

    fireEvent.click(
      screen.getByRole("button", { name: translate("en", "assistant.widget.minimize") }),
    );
    expect(dialog.hasAttribute("hidden")).toBe(true);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByTestId("assistant-workspace")).toBe(workspace);
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: translate("en", "assistant.widget.open") }),
    );

    fireEvent.click(
      screen.getByRole("button", { name: translate("en", "assistant.widget.open") }),
    );
    expect(screen.getByTestId("assistant-workspace")).toBe(workspace);
    expect(screen.getByRole("dialog").hasAttribute("hidden")).toBe(false);
  });

  it("toggles full screen and exits on Escape", async () => {
    setLang("en");
    render(<AssistantWidget />);

    fireEvent.click(
      screen.getByRole("button", { name: translate("en", "assistant.widget.open") }),
    );
    await screen.findByTestId("assistant-workspace");
    fireEvent.click(
      screen.getByRole("button", { name: translate("en", "assistant.widget.fullscreen") }),
    );

    const dialog = screen.getByRole("dialog", { name: translate("en", "nav.assistant") });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(screen.getByTestId("assistant-workspace").getAttribute("data-compact")).toBe("false");
    expect(
      screen.getByRole("button", { name: translate("en", "assistant.widget.exitFullscreen") }),
    ).toBeTruthy();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(dialog.getAttribute("aria-modal")).toBeNull();
    expect(screen.getByTestId("assistant-workspace").getAttribute("data-compact")).toBe("true");
    expect(
      screen.getByRole("button", { name: translate("en", "assistant.widget.fullscreen") }),
    ).toBeTruthy();
  });
});
