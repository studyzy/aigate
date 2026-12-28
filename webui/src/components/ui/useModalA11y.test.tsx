// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { fireEvent, render, screen } from "@testing-library/react";
import { useState, type ReactNode } from "react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { useModalA11y } from "./useModalA11y";

function Modal({
  label,
  onClose,
  children,
}: {
  label: string;
  onClose: () => void;
  children?: ReactNode;
}) {
  const ref = useModalA11y<HTMLDivElement>(true, onClose);
  return (
    <div ref={ref} role="dialog" aria-label={label} tabIndex={-1}>
      {children}
    </div>
  );
}

function NestedModals() {
  const [parentOpen, setParentOpen] = useState(true);
  const [childOpen, setChildOpen] = useState(false);
  return parentOpen ? (
    <Modal label="parent" onClose={() => setParentOpen(false)}>
      {childOpen ? (
        <Modal label="child" onClose={() => setChildOpen(false)} />
      ) : (
        <button type="button" onClick={() => setChildOpen(true)}>open child</button>
      )}
    </Modal>
  ) : null;
}

function ParentClosesFirst() {
  const [parentOpen, setParentOpen] = useState(true);
  return parentOpen ? (
    <div>
      <button type="button" onClick={() => setParentOpen(false)}>close parent</button>
      <Modal label="parent" onClose={() => {}}>
        <Modal label="child" onClose={() => {}} />
      </Modal>
    </div>
  ) : null;
}

function ControlledModal({ open }: { open: boolean }) {
  const ref = useModalA11y<HTMLDivElement>(open, () => {});
  return open ? <div ref={ref} role="dialog" aria-label="controlled" tabIndex={-1} /> : null;
}

function RemovedTrigger() {
  const [showTrigger, setShowTrigger] = useState(true);
  const [open, setOpen] = useState(false);
  return (
    <div>
      {showTrigger ? (
        <button type="button" onClick={() => setOpen(true)}>open</button>
      ) : null}
      {showTrigger && open ? (
        <button type="button" onClick={() => setShowTrigger(false)}>remove trigger</button>
      ) : null}
      {open ? <button type="button" onClick={() => setOpen(false)}>close</button> : null}
      <ControlledModal open={open} />
    </div>
  );
}

describe("useModalA11y", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    document.body.style.overflow = "";
    vi.restoreAllMocks();
  });

  it("closes only the top-most modal on Escape", () => {
    render(<NestedModals />);
    expect(screen.getByRole("dialog", { name: "parent" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "open child" }));
    expect(screen.getByRole("dialog", { name: "child" })).toBeTruthy();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "child" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "parent" })).toBeTruthy();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "parent" })).toBeNull();
  });

  it("restores the original overflow once when nested modals close in parent-first order", () => {
    document.body.style.overflow = "auto";
    render(<ParentClosesFirst />);
    expect(document.body.style.overflow).toBe("hidden");

    fireEvent.click(screen.getByRole("button", { name: "close parent" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.style.overflow).toBe("auto");
  });

  it("keeps the scroll lock while another modal is still open", () => {
    render(<NestedModals />);
    fireEvent.click(screen.getByRole("button", { name: "open child" }));
    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "parent" })).toBeTruthy();
    expect(document.body.style.overflow).toBe("hidden");

    fireEvent.keyDown(window, { key: "Escape" });
    expect(document.body.style.overflow).toBe("");
  });

  it("does not restore focus to a trigger that was unmounted", () => {
    const focusSpy = vi.spyOn(HTMLElement.prototype, "focus");
    render(<RemovedTrigger />);
    const trigger = screen.getByRole("button", { name: "open" });
    trigger.focus();
    fireEvent.click(trigger);
    expect(screen.getByRole("dialog", { name: "controlled" })).toBeTruthy();
    focusSpy.mockClear();
    fireEvent.click(screen.getByRole("button", { name: "remove trigger" }));

    fireEvent.click(screen.getByRole("button", { name: "close" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(focusSpy).not.toHaveBeenCalled();
  });
});
