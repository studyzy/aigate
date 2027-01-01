// @vitest-environment node
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const css = readFileSync(new URL("../../styles/globals.css", import.meta.url), "utf8");

describe("assistant chat theme tokens", () => {
  it("maps chat font size and bubble radius to AIGate tokens", () => {
    expect(css).toContain("--td-chat-font-size: 14px;");
    expect(css).toContain("--td-chat-item-content-radius: 16px;");
  });

  it("styles user and assistant bubbles with AIGate tokens", () => {
    expect(css).toMatch(
      /\.assistant-msg-user\s*\{[^}]*--td-chat-item-primary-bg:\s*rgb\(var\(--blue-600\)\);[^}]*--td-chat-item-user-text-color:\s*rgb\(var\(--c-on-accent\)\);/s,
    );
    expect(css).toMatch(
      /\.assistant-msg-assistant\s*\{[^}]*--td-chat-item-primary-bg:\s*rgb\(var\(--surface\)\);[^}]*--td-chat-item-content-base-border-color:\s*rgb\(var\(--border\)\);/s,
    );
  });

  it("overrides hardcoded light chat colors in dark mode", () => {
    expect(css).toMatch(/html:root\.dark\s*\{[^}]*--td-chat-item-system-color:/s);
    expect(css).toMatch(/html:root\.dark\s*\{[^}]*--td-chat-item-think-pending-border-bg-color:/s);
  });
});
