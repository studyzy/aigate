const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import { afterAll, describe, expect, it } from "vitest";
import { fromNumberInputValue, fromNumberInputValueAsNumber, toNumberInputValue } from "./numberValue";

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});

describe("numberValue", () => {
  it("maps empty state to undefined and numbers to number", () => {
    expect(toNumberInputValue("")).toBeUndefined();
    expect(toNumberInputValue(null)).toBeUndefined();
    expect(toNumberInputValue(undefined)).toBeUndefined();
    expect(toNumberInputValue("42")).toBe(42);
    expect(toNumberInputValue(7)).toBe(7);
  });

  it("maps InputNumber callback values back to string state without clamping", () => {
    expect(fromNumberInputValue(undefined)).toBe("");
    expect(fromNumberInputValue(null)).toBe("");
    expect(fromNumberInputValue("")).toBe("");
    expect(fromNumberInputValue(0)).toBe("0");
    expect(fromNumberInputValue(150)).toBe("150");
    expect(fromNumberInputValue("120")).toBe("120");
  });

  it("provides explicit 0-on-empty conversion for legacy Number(e.target.value) fields", () => {
    expect(fromNumberInputValueAsNumber(undefined)).toBe(0);
    expect(fromNumberInputValueAsNumber("")).toBe(0);
    expect(fromNumberInputValueAsNumber(0)).toBe(0);
    expect(fromNumberInputValueAsNumber("120")).toBe(120);
  });
});
