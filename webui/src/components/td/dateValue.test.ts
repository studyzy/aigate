const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { afterAll, describe, expect, it } from "vitest";
import { fromPickerValue, toPickerText } from "./dateValue";

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});

describe("dateValue", () => {
  it("normalizes datetime-local between state T-format and display space-format without seconds", () => {
    expect(fromPickerValue("datetime-local", "2026-12-31 14:30:59")).toBe("2026-12-31T14:30");
    expect(fromPickerValue("datetime-local", "2028-02-29T08:05")).toBe("2028-02-29T08:05");
    expect(toPickerText("datetime-local", "2026-12-31T14:30")).toBe("2026-12-31 14:30");
    expect(toPickerText("datetime-local", "2026-12-31 14:30:45")).toBe("2026-12-31 14:30");
  });

  it("keeps date, month and time exact wire formats", () => {
    expect(fromPickerValue("date", "2026-12-31 23:59:59")).toBe("2026-12-31");
    expect(toPickerText("date", "2026-12-31T01:02")).toBe("2026-12-31");
    expect(fromPickerValue("month", "2026-12-15")).toBe("2026-12");
    expect(toPickerText("month", "2026-12")).toBe("2026-12");
    expect(fromPickerValue("time", "09:05:00")).toBe("09:05");
    expect(toPickerText("time", "09:05")).toBe("09:05");
  });

  it("handles Date instances using local getters without timezone shift", () => {
    const d = new Date(2026, 11, 31, 14, 30, 45);
    expect(fromPickerValue("datetime-local", d)).toBe("2026-12-31T14:30");
    expect(fromPickerValue("date", d)).toBe("2026-12-31");
    expect(fromPickerValue("time", d)).toBe("14:30");
    expect(fromPickerValue("month", d)).toBe("2026-12");
  });

  it("returns empty string on empty values and never throws on partial invalid input", () => {
    for (const kind of ["date", "datetime-local", "time", "month"] as const) {
      expect(fromPickerValue(kind, "")).toBe("");
      expect(fromPickerValue(kind, undefined)).toBe("");
      expect(fromPickerValue(kind, null)).toBe("");
      expect(fromPickerValue(kind, [])).toBe(""); // TDesign 多选清空值统一归一
      expect(fromPickerValue(kind, "not-a-date")).toBe("");
      expect(toPickerText(kind, "")).toBe("");
      expect(toPickerText(kind, undefined)).toBe("");
      expect(toPickerText(kind, null)).toBe("");
    }
  });
});
