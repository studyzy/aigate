const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { Checkbox, DatePicker, Input, Select, TimePicker } from "tdesign-react";
import { afterAll, afterEach, describe, expect, it } from "vitest";
import {
  changeDateTime,
  changeInput,
  changeTime,
  clickCheckbox,
  pressEscape,
  selectOptionByLabel,
} from "./tdesign";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => cleanup());

describe("test tdesign helpers", () => {
  it("selectOptionByLabel picks exact option text without matching sibling substring", async () => {
    function H() {
      const [v, setV] = useState("a");
      return (
        <label>
          <span>Model kind</span>
          <Select
            value={v}
            popupProps={{ destroyOnClose: true }}
            options={[
              { value: "a", label: "Alpha" },
              { value: "ab", label: "Alphabet" },
            ]}
            onChange={(val) => setV(String(val))}
          />
        </label>
      );
    }
    render(<H />);
    const input = await selectOptionByLabel("Model kind", "Alpha");
    await waitFor(() => expect(document.querySelector(".t-popup.t-select__dropdown")).toBeNull());
    expect(input).toHaveValue("Alpha");
    await selectOptionByLabel("Model kind", "Alphabet");
    await waitFor(() => expect(document.querySelector(".t-popup.t-select__dropdown")).toBeNull());
    expect(input).toHaveValue("Alphabet");
  });

  it("changeInput works with label, testId container and element targets", async () => {
    function H() {
      const [a, setA] = useState("");
      const [b, setB] = useState("");
      return (
        <>
          <label><span>First name</span><Input value={a} onChange={(v) => setA(v)} /></label>
          <div data-testid="second-wrap"><Input value={b} onChange={(v) => setB(v)} /></div>
        </>
      );
    }
    render(<H />);
    await changeInput("First name", "Alice");
    expect(screen.getByLabelText("First name")).toHaveValue("Alice");
    await changeInput(screen.getByTestId("second-wrap"), "Bob");
    expect(screen.getByTestId("second-wrap").querySelector("input")).toHaveValue("Bob");
  });

  it("changeDateTime enters YYYY-MM-DD into DatePicker", async () => {
    function H() {
      const [v, setV] = useState("2026-01-01");
      return (
        <><label><span>Start date</span><DatePicker mode="date" allowInput needConfirm={false} clearable format="YYYY-MM-DD" value={v} onChange={(val) => setV(String(val ?? ""))} /></label><output data-testid="date-state">{v}</output></>
      );
    }
    render(<H />);
    const input = await changeDateTime("Start date", "2026-12-31");
    expect(input).toHaveValue("2026-12-31");
    // 断言 state 回调确实提交（不只 DOM input 被手动赋值）
    await waitFor(() => expect(screen.getByTestId("date-state")).toHaveTextContent("2026-12-31"));
  });

  it("changeTime enters HH:mm into TimePicker and waits for blur commit", async () => {
    function H() {
      const [v, setV] = useState("09:00");
      return (
        <><label><span>Start time</span><TimePicker format="HH:mm" allowInput clearable value={v} onChange={(val) => setV(String(val ?? ""))} /></label><output data-testid="time-state">{v}</output></>
      );
    }
    render(<H />);
    const input = await changeTime("Start time", "09:30");
    expect(input).toHaveValue("09:30");
    await waitFor(() => expect(screen.getByTestId("time-state")).toHaveTextContent("09:30"));
  });

  it("clickCheckbox toggles real TDesign Checkbox", async () => {
    function H() {
      const [checked, setChecked] = useState(false);
      return <Checkbox label="Agree terms" checked={checked} onChange={(v) => setChecked(v)} />;
    }
    render(<H />);
    await clickCheckbox("Agree terms");
    await waitFor(() => expect(screen.getByRole("checkbox", { name: "Agree terms" })).toBeChecked());
  });

  it("pressEscape dispatches keydown on active element after focus settles", async () => {
    render(<input aria-label="focus-me" />);
    screen.getByLabelText("focus-me").focus();
    await expect(pressEscape()).resolves.toBeUndefined();
  });
});
