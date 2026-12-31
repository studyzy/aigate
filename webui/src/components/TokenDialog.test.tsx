const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { TokenDialog } from "./TokenDialog";

describe("TokenDialog", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  afterEach(() => {
    cleanup();
    setLang("en");
  });

  it("does not report copied when the Clipboard API is unavailable and execCommand fails", async () => {
    const originalExec = document.execCommand;
    Object.defineProperty(document, "execCommand", { configurable: true, value: vi.fn(() => false) });
    const clipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    try {
      render(<TokenDialog token="sk-ag-dialog-secret" onClose={vi.fn()} />);
      const dialog = await screen.findByRole("dialog", { name: "Copy the key now" });
      fireEvent.click(within(dialog).getByRole("button", { name: "Copy" }));
      expect(within(dialog).getByRole("button", { name: "Copy" })).toBeInTheDocument();
      expect(within(dialog).queryByRole("button", { name: "Copied" })).toBeNull();
    } finally {
      if (clipboardDescriptor) {
        Object.defineProperty(navigator, "clipboard", clipboardDescriptor);
      } else {
        delete (navigator as { clipboard?: unknown }).clipboard;
      }
      Object.defineProperty(document, "execCommand", { configurable: true, value: originalExec });
    }
  });

  it("renders the one-time token in a titled dialog with copy and close actions and no close icon", async () => {
    const onClose = vi.fn();
    render(<TokenDialog token="sk-ag-dialog-secret" onClose={onClose} />);
    const dialog = await screen.findByRole("dialog", { name: "Copy the key now" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(within(dialog).getByText("Copy the key now")).toBeInTheDocument();
    expect(within(dialog).getByTestId("token-value")).toHaveTextContent("sk-ag-dialog-secret");
    expect(within(dialog).getByRole("button", { name: "Copy" })).toBeEnabled();
    const close = within(dialog).getByRole("button", { name: "Close" });
    expect(close).toBeEnabled();
    // closeBtn={false}：弹窗内不应有额外的 X 关闭按钮，只有底部两个操作按钮。
    expect(dialog.querySelector(".t-dialog__close")).toBeNull();
    expect(within(dialog).getAllByRole("button")).toHaveLength(2);
    fireEvent.click(close);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
