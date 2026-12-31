// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterAll, beforeEach, describe, expect, it } from "vitest";

import { setLang } from "@/i18n";
import { changeTime, selectOptionIn } from "@/test/tdesign";

import { parsePeakHours, PeakHoursEditor, serializePeakHours } from "./PeakHoursEditor";

const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

function Harness({ initial }: { initial: string }) {
  const [value, setValue] = useState(initial);
  return (
    <>
      <PeakHoursEditor value={value} onChange={setValue} />
      <pre data-testid="value">{value}</pre>
    </>
  );
}

function renderEditor(initial: string) {
  render(<Harness initial={initial} />);
}

function current(): { timezone: string; windows: Record<string, unknown>[] } {
  return JSON.parse(screen.getByTestId("value").textContent ?? "{}");
}

// TDesign Checkbox 的 data-testid 落在根 label 上，真实 input 在其内部。
function checkboxOf(testId: string): HTMLInputElement {
  const root = screen.getByTestId(testId);
  const input = root.matches('input[type="checkbox"]') ? root : root.querySelector('input[type="checkbox"]');
  if (!input) throw new Error("checkbox not found: " + testId);
  return input as HTMLInputElement;
}

describe("PeakHoursEditor", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  it("parses a workday window with checked workdays option and disabled weekday checkboxes", () => {
    const raw = '{"timezone":"UTC","windows":[{"workdays":true,"start":"09:00","end":"12:00"}]}';
    renderEditor(raw);

    expect(checkboxOf("peak-window-0-workdays")).toBeChecked();
    for (const day of WEEKDAYS) {
      const checkbox = screen.getByLabelText(day);
      expect(checkbox).toBeDisabled();
      expect(checkbox).not.toBeChecked();
    }
    expect(serializePeakHours(parsePeakHours(raw))).not.toContain('"days"');
  });

  it("defaults a new window to Monday-Friday and switches it to workdays", () => {
    renderEditor("{}");

    fireEvent.click(screen.getByRole("button", { name: "Add window" }));
    expect(current().windows).toEqual([
      { days: [1, 2, 3, 4, 5], start: "09:00", end: "12:00" },
    ]);
    for (const day of ["Mon", "Tue", "Wed", "Thu", "Fri"]) {
      expect(screen.getByLabelText(day)).toBeChecked();
    }
    expect(screen.getByLabelText("Sat")).not.toBeChecked();
    expect(screen.getByLabelText("Sun")).not.toBeChecked();

    fireEvent.click(checkboxOf("peak-window-0-workdays"));
    expect(checkboxOf("peak-window-0-workdays")).toBeChecked();
    for (const day of WEEKDAYS) {
      const checkbox = screen.getByLabelText(day);
      expect(checkbox).toBeDisabled();
      expect(checkbox).not.toBeChecked();
    }
    const value = screen.getByTestId("value").textContent ?? "";
    expect(value).toContain('"workdays":true');
    expect(value).not.toContain('"days"');
  });

  it("enables weekday selection after unchecking workdays and serializes selected days only", () => {
    renderEditor('{"timezone":"UTC","windows":[{"workdays":true,"start":"09:00","end":"12:00"}]}');

    fireEvent.click(checkboxOf("peak-window-0-workdays"));
    expect(checkboxOf("peak-window-0-workdays")).not.toBeChecked();
    for (const day of WEEKDAYS) {
      const checkbox = screen.getByLabelText(day);
      expect(checkbox).toBeEnabled();
      expect(checkbox).not.toBeChecked();
    }

    fireEvent.click(screen.getByLabelText("Mon"));
    fireEvent.click(screen.getByLabelText("Wed"));
    expect(current().windows).toEqual([
      { days: [1, 3], start: "09:00", end: "12:00" },
    ]);
    const value = screen.getByTestId("value").textContent ?? "";
    expect(value).not.toContain('"workdays"');
  });

  it("keeps timezone, start and end editable on a workday window", async () => {
    renderEditor('{"timezone":"UTC","windows":[{"workdays":true,"start":"09:00","end":"12:00"}]}');

    await selectOptionIn(screen.getByTestId("peak-timezone"), "Asia/Shanghai");
    await changeTime("Start", "08:30");
    await changeTime("End", "11:00");

    expect(current()).toEqual({
      timezone: "Asia/Shanghai",
      windows: [{ workdays: true, start: "08:30", end: "11:00" }],
    });
  });
});
