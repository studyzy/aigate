import { fireEvent, screen, waitFor } from "@testing-library/react";

// 集中封装所有 TDesign 控件的单测交互细节：页面测试只调这里的函数，
// 后续 TDesign 升级若 DOM 变化只需改这一个文件。

function openSelectTrigger(input: HTMLElement): void {
  // Task 2 实测：Select Popup 默认 trigger 是 click；仅 mouseDown 不打开，必须双事件。
  fireEvent.mouseDown(input);
  fireEvent.click(input);
}

function findOpenOptions(): HTMLElement[] {
  const panels = Array.from(document.querySelectorAll<HTMLElement>(".t-popup.t-select__dropdown"));
  const visiblePanels = panels.filter((p) => {
    let node: HTMLElement | null = p;
    while (node) {
      const s = window.getComputedStyle(node);
      if (s.display === "none" || s.visibility === "hidden" || node.getAttribute("aria-hidden") === "true") return false;
      node = node.parentElement;
    }
    return true;
  });
  const scopePanels = visiblePanels;
  const opts: HTMLElement[] = [];
  for (const panel of scopePanels) {
    opts.push(...Array.from(panel.querySelectorAll<HTMLElement>("li.t-select-option")));
  }
  return opts;
}

function matchOption(items: HTMLElement[], optionText: string | RegExp): HTMLElement {
  const matched = items.filter((el) => {
    const text = (el.textContent ?? "").trim();
    return typeof optionText === "string" ? text === optionText : optionText.test(text);
  });
  if (matched.length === 0) {
    const all = items.map((el) => (el.textContent ?? "").trim()).join(" | ");
    throw new Error("TDesign option not found: " + String(optionText) + ". Available: " + all);
  }
  if (matched.length > 1) {
    throw new Error("Ambiguous TDesign option (" + matched.length + " matches): " + String(optionText));
  }
  return matched[0];
}

function resolveInput(target: string | RegExp | HTMLElement): HTMLInputElement | HTMLTextAreaElement {
  let el: HTMLElement;
  if (typeof target === "string" || target instanceof RegExp) {
    el = screen.getByLabelText(target) as HTMLElement;
  } else {
    el = target;
  }
  if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) return el;
  const inner = el.querySelector("input, textarea") as HTMLInputElement | HTMLTextAreaElement | null;
  if (inner) return inner;
  throw new Error("Target did not resolve to an input/textarea element");
}

export async function selectOptionIn(
  container: HTMLElement,
  optionText: string | RegExp,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  const input = resolveInput(container);
  openSelectTrigger(input);
  let optionEl: HTMLElement | undefined;
  await waitFor(() => {
    optionEl = matchOption(findOpenOptions(), optionText);
  });
  fireEvent.click(optionEl!);
  return input;
}

export async function selectOptionByLabel(
  label: string | RegExp,
  optionText: string | RegExp,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  return selectOptionIn(resolveInput(label), optionText);
}

/**
 * selectOptionTexts 打开 Select 面板并读取全部选项文本，随后关闭面板。
 * 用于断言选项集合（存在/不存在），不触发选中。
 */
export async function selectOptionDisabled(container: HTMLElement, optionText: string | RegExp): Promise<boolean> {
  const input = resolveInput(container);
  openSelectTrigger(input);
  let disabled = false;
  await waitFor(() => {
    const option = matchOption(findOpenOptions(), optionText);
    disabled = option.classList.contains("t-is-disabled");
  });
  fireEvent.click(input);
  await waitFor(() => {
    if (findOpenOptions().length > 0) throw new Error("TDesign options did not close");
  });
  return disabled;
}

export async function selectOptionTexts(container: HTMLElement): Promise<string[]> {
  const input = resolveInput(container);
  openSelectTrigger(input);
  let texts: string[] = [];
  await waitFor(() => {
    const opts = findOpenOptions();
    if (opts.length === 0) throw new Error("No TDesign options visible");
    texts = opts.map((o) => (o.textContent ?? "").trim());
  });
  fireEvent.click(input);
  await waitFor(() => {
    if (findOpenOptions().length > 0) throw new Error("TDesign options did not close");
  });
  return texts;
}

export async function changeInput(
  target: string | RegExp | HTMLElement,
  value: string,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  const input = resolveInput(target);
  const setter = input instanceof HTMLInputElement
    ? Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set
    : Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  if (setter) {
    setter.call(input, value);
    fireEvent.input(input, { bubbles: true });
  } else {
    fireEvent.change(input, { target: { value } });
  }
  return input;
}

export async function changeInputByLabel(
  label: string | RegExp,
  value: string,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  return changeInput(label, value);
}

export async function changeDateTime(
  target: string | RegExp | HTMLElement,
  value: string,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  const input = resolveInput(target);
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  fireEvent.focus(input);
  setter.call(input, value);
  fireEvent.input(input, { bubbles: true });
  fireEvent.keyDown(input, { key: "Enter", code: "Enter", keyCode: 13, which: 13 });
  fireEvent.keyUp(input, { key: "Enter", code: "Enter", keyCode: 13, which: 13 });
  fireEvent.blur(input);
  await waitFor(() => {
    if (input.value !== value) {
      throw new Error("DateTime value not committed: expected " + value + " got " + input.value);
    }
  });
  return input;
}

export async function clickCheckbox(labelText: string | RegExp): Promise<void> {
  const boxes = Array.from(document.querySelectorAll<HTMLElement>(".t-checkbox")).filter((box) => {
    const t = (box.textContent ?? "").trim();
    return typeof labelText === "string" ? t === labelText || t.includes(labelText) : labelText.test(t);
  });
  if (boxes.length === 0) throw new Error("Checkbox not found: " + String(labelText));
  const box = boxes[0];
  const labelSpan = box.querySelector<HTMLElement>(".t-checkbox__label");
  fireEvent.click(labelSpan ?? box);
}

export async function changeTime(
  target: string | RegExp | HTMLElement,
  value: string,
): Promise<HTMLInputElement | HTMLTextAreaElement> {
  const input = resolveInput(target);
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  fireEvent.focus(input);
  if (setter) setter.call(input, value);
  fireEvent.input(input, { bubbles: true });
  fireEvent.blur(input);
  // 已核实 TimePicker allowInput 仅在 blur 后约 150ms 提交，Enter 不提交；
  // 先真实等待 >150ms，避免 input.value 早已被手动赋值导致 waitFor 立刻假成功。
  await new Promise((resolve) => setTimeout(resolve, 220));
  await waitFor(() => {
    if (input.value !== value) {
      throw new Error("Time value not committed: expected " + value + " got " + input.value);
    }
  });
  return input;
}

export async function pressEscape(): Promise<void> {
  // TDesign 弹层在动画结束后才把焦点移到 .t-dialog__ctx/.t-drawer 根；
  // 先等焦点离开 body，否则 keydown 落在 body 上弹层收不到。
  await waitFor(() => {
    if (!document.activeElement || document.activeElement === document.body) {
      throw new Error("Focus has not moved into overlay yet");
    }
  });
  const target = (document.activeElement as HTMLElement | null) ?? document.body;
  fireEvent.keyDown(target, { key: "Escape", code: "Escape" });
}
