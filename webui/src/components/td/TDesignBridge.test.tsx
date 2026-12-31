const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, render } from "@testing-library/react";
import { Select } from "tdesign-react";
import { afterAll, afterEach, describe, expect, it } from "vitest";
import { setLang } from "@/i18n";
import { TDesignBridge } from "./TDesignBridge";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => {
  cleanup();
  setLang("system");
  localStorage.clear();
});

describe("TDesignBridge", () => {
  it("switches TDesign locale globalConfig with AIGate resolved language", () => {
    setLang("zh-CN");
    const zh = render(
      <TDesignBridge>
        <Select options={[]} />
      </TDesignBridge>,
    );
    const zhPlaceholder = zh.container.querySelector("input")!.getAttribute("placeholder") ?? "";
    zh.unmount();

    setLang("en");
    const en = render(
      <TDesignBridge>
        <Select options={[]} />
      </TDesignBridge>,
    );
    const enPlaceholder = en.container.querySelector("input")!.getAttribute("placeholder") ?? "";

    expect(zhPlaceholder.length).toBeGreaterThan(0);
    expect(enPlaceholder.length).toBeGreaterThan(0);
    expect(zhPlaceholder).not.toBe(enPlaceholder);
  });
});
