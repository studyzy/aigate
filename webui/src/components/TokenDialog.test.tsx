const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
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

  it("does not report copied when the Clipboard API is unavailable and execCommand fails", () => {
    const originalExec = document.execCommand;
    Object.defineProperty(document, "execCommand", { configurable: true, value: vi.fn(() => false) });
    const clipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    try {
      render(<TokenDialog token="sk-ag-dialog-secret" onClose={vi.fn()} />);
      fireEvent.click(screen.getByRole("button", { name: "Copy" }));
      expect(screen.getByRole("button", { name: "Copy" })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Copied" })).toBeNull();
    } finally {
      if (clipboardDescriptor) {
        Object.defineProperty(navigator, "clipboard", clipboardDescriptor);
      } else {
        delete (navigator as { clipboard?: unknown }).clipboard;
      }
      Object.defineProperty(document, "execCommand", { configurable: true, value: originalExec });
    }
  });
});
