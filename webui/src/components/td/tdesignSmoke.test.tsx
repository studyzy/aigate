// TDesign 冒烟探测结论（任务 9/13 的 Select helper 与 guardEscape 原样采用）：
// 1) Select 的 Popup 默认 trigger 是 "click"，仅 fireEvent.mouseDown 不会开面板；最终触发序列为 mouseDown → click。
// 2) 打开后选项为 li.t-select-option；选中关闭时 popupProps={{ destroyOnClose: true }} 类型可用且会卸载全部 li.t-select-option。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it } from "vitest";
import { Button, Checkbox, DatePicker, Input, Message, Select, TimePicker } from "tdesign-react";

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});
afterEach(() => cleanup());

describe("TDesign integration smoke", () => {
  it("Button renders native button type=button and forwards aria-label/data-testid", () => {
    render(<Button aria-label="close-me" data-testid="btn-x">OK</Button>);
    const btn = screen.getByRole("button", { name: "close-me" });
    expect(btn.tagName).toBe("BUTTON");
    expect(btn).toHaveAttribute("type", "button");
    expect(screen.getByTestId("btn-x")).toBe(btn);
  });

  it("Button disabled stays a real button when tag=button (default renders div)", () => {
    render(<Button disabled tag="button" aria-label="save">Save</Button>);
    const btn = screen.getByRole("button", { name: "save" });
    expect(btn.tagName).toBe("BUTTON");
    expect(btn).toBeDisabled();
  });

  it("Input onChange passes string value first arg via native setter", () => {
    const seen: unknown[] = [];
    const { container } = render(<Input onChange={(v) => seen.push(v)} />);
    const input = container.querySelector("input")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setter.call(input, "hello");
    fireEvent.input(input, { bubbles: true });
    expect(seen).toContain("hello");
  });

  it("Input HTML attrs land on wrapper, not the inner input", () => {
    const extra = { "aria-label": "full-name", "data-testid": "name-field" } as any;
    const { container } = render(<Input {...extra} />);
    const inner = container.querySelector("input")!;
    const wrapper = container.querySelector("[data-testid='name-field']")!;
    expect(inner).not.toHaveAttribute("aria-label");
    expect(inner).not.toBe(wrapper);
    expect(container.querySelector("input[aria-label]")).toBeNull();
  });

  it("probes Select open events and dropdown DOM for helper implementation", async () => {
    const { container } = render(
      <Select popupProps={{ destroyOnClose: true }} options={[{ label: "Alpha", value: "a" }, { label: "Alphabet", value: "ab" }]} value="a" />,
    );
    const input = container.querySelector("input")!;
    expect(input.getAttribute("role")).not.toBe("combobox");
    fireEvent.mouseDown(input);
    fireEvent.click(input);
    await waitFor(() => {
      expect(document.querySelectorAll("li.t-select-option").length).toBeGreaterThanOrEqual(2);
    });
    const items = Array.from(document.querySelectorAll<HTMLElement>("li.t-select-option"));
    fireEvent.click(items.find((el) => el.textContent?.trim() === "Alpha")!);
    await waitFor(() => expect(input).toHaveValue("Alpha"));
    await waitFor(() => expect(document.querySelectorAll("li.t-select-option").length).toBe(0));
  });

  it("DatePicker with allowInput/needConfirm=false renders editable input and TimePicker accepts format HH:mm", () => {
    const { container } = render(
      <>
        <DatePicker mode="date" allowInput needConfirm={false} clearable format="YYYY-MM-DD" value="2026-12-31" />
        <TimePicker format="HH:mm" allowInput clearable value="09:30" />
      </>,
    );
    const inputs = Array.from(container.querySelectorAll("input"));
    expect(inputs.length).toBeGreaterThanOrEqual(2);
    expect(inputs[0]).toHaveValue("2026-12-31");
    expect(inputs[1]).toHaveValue("09:30");
  });

  it("TimePicker has no needConfirm prop (compile-time guard)", () => {
    // 编译约束：已核实 TimePicker 类型没有 needConfirm；若升级后新增该 prop，下面指令会变成 unused 而报错，提醒复核适配器。
    // @ts-expect-error TimePicker 不接受 needConfirm
    const probe = <TimePicker format="HH:mm" needConfirm={false} />;
    expect(probe).toBeTruthy();
  });

  it("Message root has no role/aria-live, so Toast wrapper must keep them", () => {
    render(
      <div role="status" aria-live="polite">
        <Message theme="success" content="saved" />
      </div>,
    );
    const status = screen.getByRole("status");
    expect(status).toHaveTextContent("saved");
    const msgRoot = status.querySelector(".t-message");
    expect(msgRoot).not.toBeNull();
    expect(msgRoot!.getAttribute("role")).toBeNull();
    expect(msgRoot!.getAttribute("aria-live")).toBeNull();
  });

  it("Checkbox renders real checkbox role and controlled checked state", () => {
    render(<Checkbox label="Enable item" checked={true} onChange={() => {}} />);
    expect(screen.getByRole("checkbox", { name: "Enable item" })).toBeChecked();
  });
});
