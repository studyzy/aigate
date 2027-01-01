const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useEffect, useState } from "react";
import { DatePicker, Select } from "tdesign-react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { pressEscape } from "@/test/tdesign";
import { useFullscreenEsc } from "@/components/useFullscreenEsc";
import { ToastProvider, useToast } from "@/components/ui/Toast";
import { ConfirmDialog } from "./ConfirmDialog";
import { Dialog } from "./Dialog";
import { Drawer } from "./Drawer";
import { hasOpenTdOverlay } from "./overlayStack";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => cleanup());

// 已核实 TDesign 动画后焦点落在 .t-dialog__ctx 或 .t-drawer 根，不在 role 卡片/自定义 panel 内。
async function waitFocusInOverlay(el: HTMLElement) {
  const root = el.closest<HTMLElement>(".t-dialog__ctx, .t-drawer") ?? el;
  await waitFor(() => expect(root.contains(document.activeElement)).toBe(true));
}

describe("Dialog adapter contract", () => {
  it("exposes role, aria-label, modal, testId on the dialog card and focuses inside", async () => {
    const { container } = render(
      <Dialog open title="Edit item" ariaLabel="Edit item" testId="edit-dialog" onClose={() => {}} footer={<button type="button">Save footer</button>}>
        <p>Body content</p>
      </Dialog>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Edit item" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(screen.getByTestId("edit-dialog")).toBe(dialog);
    await waitFocusInOverlay(dialog);
    expect(dialog).toContainElement(screen.getByRole("button", { name: "Save footer" }));
    expect(container.querySelector("label label")).toBeNull();
  });

  it("calls onClose once on Escape", async () => {
    const onClose = vi.fn();
    render(
      <Dialog open title="Notice" ariaLabel="Notice" closeOnOverlayClick={false} onClose={onClose} footer={null}>
        <p>Body</p>
      </Dialog>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Notice" });
    await waitFocusInOverlay(dialog);

    await pressEscape();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("supports role=alertdialog and custom footer buttons inside the role node", async () => {
    const onCancel = vi.fn();
    render(
      <Dialog
        open
        role="alertdialog"
        title="Confirm"
        ariaLabel="Confirm"
        onClose={onCancel}
        footer={<button type="button" onClick={onCancel}>Cancel custom</button>}
      >
        <p>Are you sure?</p>
      </Dialog>,
    );
    const dialog = await screen.findByRole("alertdialog", { name: "Confirm" });
    expect(dialog).toContainElement(screen.getByRole("button", { name: "Cancel custom" }));
  });
});

describe("ConfirmDialog and Drawer adapter contract", () => {
  it("ConfirmDialog fires onCancel once per close action and blocks confirm when busy", async () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    const { unmount } = render(
      <ConfirmDialog open title="Delete key" description="Cannot undo" danger busy onConfirm={onConfirm} onCancel={onCancel} />,
    );
    expect(screen.queryByRole("button", { name: /close/i })).toBeNull(); // 无 X
    const dlg = await screen.findByRole("alertdialog", { name: "Delete key" });
    await waitFocusInOverlay(dlg);

    const confirmBtn = screen.getByRole("button", { name: "Confirm" });
    expect(confirmBtn).toBeDisabled();
    expect(confirmBtn.tagName).toBe("BUTTON");
    expect(dlg).toContainElement(confirmBtn);

    await pressEscape();
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
    unmount();

    render(<ConfirmDialog open title="Rotate key" onConfirm={onConfirm} onCancel={onCancel} />);
    screen.getByRole("button", { name: "Cancel" }).click();
    expect(onCancel).toHaveBeenCalledTimes(2);
  });

  it("Drawer defaults to right role=dialog, stacks Escape with inner ConfirmDialog and restores trigger focus", async () => {
    function NestedHarness() {
      const [drawerOpen, setDrawerOpen] = useState(false);
      const [confirmOpen, setConfirmOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setDrawerOpen(true)}>Open drawer trigger</button>
          <Drawer
            open={drawerOpen}
            title="New model service"
            onClose={() => setDrawerOpen(false)}
            footer={<button type="button">Save drawer</button>}
          >
            <input aria-label="inner field" />
            <button type="button" onClick={() => setConfirmOpen(true)}>Open inner confirm</button>
          </Drawer>
          <ConfirmDialog
            open={confirmOpen}
            title="Confirm inner"
            onConfirm={() => setConfirmOpen(false)}
            onCancel={() => setConfirmOpen(false)}
          />
        </>
      );
    }

    render(<NestedHarness />);
    const trigger = screen.getByRole("button", { name: "Open drawer trigger" });
    trigger.focus(); // jsdom 的 click() 不会移动焦点；先聚焦才能验证 useRestoreFocus 归还
    trigger.click();
    const drawer = await screen.findByRole("dialog", { name: "New model service" });
    expect(drawer).toContainElement(screen.getByRole("button", { name: "Save drawer" }));
    await waitFocusInOverlay(drawer);
    // 打开时 TDesign 注入滚动锁 <style>（preventScrollThrough=true 生效）；关闭后约 150ms 移除
    await waitFor(() =>
      expect(/overflow-y\s*:\s*hidden/.test(Array.from(document.querySelectorAll("style")).map((s) => s.textContent ?? "").join(""))).toBe(true),
    );

    screen.getByRole("button", { name: "Open inner confirm" }).click();
    const innerDlg = await screen.findByRole("alertdialog", { name: "Confirm inner" });
    await waitFocusInOverlay(innerDlg);

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("alertdialog", { name: "Confirm inner" })).toBeNull(), { timeout: 3000 });
    expect(screen.getByRole("dialog", { name: "New model service" })).toBeInTheDocument();

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "New model service" })).toBeNull(), { timeout: 3000 });
    await waitFor(() => expect(document.activeElement).toBe(trigger));
    // TDesign 通过注入 <style> 文本锁滚动（不是写 body.style.overflow），关闭后约 150ms 移除；
    // 不能用 body.style.overflow 的恒真断言冒充验证。
    await waitFor(() =>
      expect(/overflow-y\s*:\s*hidden/.test(Array.from(document.querySelectorAll("style")).map((s) => s.textContent ?? "").join("\n"))).toBe(false),
    );
  });

  it("Drawer supports left mobile menu placement with headerVisible=false and padded=false", async () => {
    render(
      <Drawer open title="Mobile menu" placement="left" size="240px" headerVisible={false} padded={false} closeOnOverlayClick={true} onClose={() => {}}>
        <button type="button">Menu item</button>
      </Drawer>,
    );
    const menu = await screen.findByRole("dialog", { name: "Mobile menu" });
    expect(menu).toContainElement(screen.getByRole("button", { name: "Menu item" }));
  });

  it("Esc closes no Drawer while a DatePicker panel inside it is open", async () => {
    const onClose = vi.fn();
    render(
      <Drawer open title="Date drawer" onClose={onClose}>
        <label>
          <span>Start date</span>
          <DatePicker mode="date" allowInput needConfirm={false} clearable format="YYYY-MM-DD" value="2026-12-31" popupProps={{ destroyOnClose: true }} />
        </label>
      </Drawer>,
    );
    await screen.findByRole("dialog", { name: "Date drawer" });
    const input = screen.getByLabelText("Start date");
    // 真实交互：DatePicker 的弹层 trigger 是 mousedown（已核实 useSingle.js），打开后渲染 .t-date-picker__panel。
    fireEvent.mouseDown(input);
    await waitFor(() => expect(document.querySelector(".t-date-picker__panel")).not.toBeNull());
    fireEvent.keyDown(input, { key: "Escape", code: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "Date drawer" })).toBeInTheDocument();
  });

  it("Esc closes an open Select panel inside Drawer without closing Drawer", async () => {
    render(
      <Drawer open title="Filter drawer" onClose={() => {}}>
        <label>
          <span>Status</span>
          <Select popupProps={{ destroyOnClose: true }} options={[{ label: "Alpha", value: "a" }]} value="a" />
        </label>
      </Drawer>,
    );
    await screen.findByRole("dialog", { name: "Filter drawer" });
    const input = screen.getByLabelText("Status");
    fireEvent.mouseDown(input);
    fireEvent.click(input);
    await waitFor(() => expect(document.querySelectorAll("li.t-select-option").length).toBeGreaterThan(0));
    fireEvent.keyDown(input, { key: "Escape", code: "Escape" });
    await waitFor(() => expect(document.querySelectorAll("li.t-select-option").length).toBe(0));
    expect(screen.getByRole("dialog", { name: "Filter drawer" })).toBeInTheDocument();
  });
});

describe("Toast layer contract", () => {
  it("renders status/alert toasts above an open Dialog with a z-[6000] container", async () => {
    function ToastButtons() {
      const toast = useToast();
      return (
        <>
          <button type="button" onClick={() => toast("Saved inside dialog", "success")}>Trigger success toast</button>
          <button type="button" onClick={() => toast("Failed inside dialog", "error")}>Trigger error toast</button>
        </>
      );
    }
    const { container } = render(
      <ToastProvider>
        <Dialog open title="Toast dialog" ariaLabel="Toast dialog" onClose={() => {}}>
          <ToastButtons />
        </Dialog>
      </ToastProvider>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Toast dialog" });
    await waitFocusInOverlay(dialog);

    fireEvent.click(screen.getByRole("button", { name: "Trigger success toast" }));
    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent("Saved inside dialog");
    const layer = status.closest<HTMLElement>(".fixed");
    expect(layer).not.toBeNull();
    expect(layer!.classList.contains("z-[6000]")).toBe(true);
    const layerNodes = Array.from(container.querySelectorAll<HTMLElement>("div")).filter((el) => el.classList.contains("z-[6000]"));
    expect(layerNodes).toEqual([layer]);

    fireEvent.click(screen.getByRole("button", { name: "Trigger error toast" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Failed inside dialog");
    expect(alert.closest(".fixed")).toBe(layer);
    // 视觉由 TDesign Message 渲染（主题类），role/aria-live 由外层 wrapper 保留。
    expect(status.querySelector(".t-message.t-is-success")).not.toBeNull();
    expect(alert.querySelector(".t-message.t-is-error")).not.toBeNull();
    expect(layer).toHaveAttribute("aria-live", "polite");
  });

  it("auto-dismisses a toast after 4s via outer state while TDesign Message duration is disabled", async () => {
    vi.useFakeTimers();
    try {
      function Trigger() {
        const toast = useToast();
        return <button type="button" onClick={() => toast("Saved briefly", "success")}>Trigger</button>;
      }
      render(
        <ToastProvider>
          <Trigger />
        </ToastProvider>,
      );
      fireEvent.click(screen.getByRole("button", { name: "Trigger" }));
      const status = screen.getByRole("status");
      expect(status).toHaveTextContent("Saved briefly");
      expect(status.querySelector(".t-message.t-is-success")).not.toBeNull();

      act(() => {
        vi.advanceTimersByTime(3999);
      });
      expect(screen.getByRole("status")).toBeInTheDocument();
      act(() => {
        vi.advanceTimersByTime(1);
      });
      expect(screen.queryByRole("status")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("Drawer mask and unmount contract", () => {
  it("Drawer mask click closes only when closeOnOverlayClick is enabled", async () => {
    const onClose = vi.fn();
    const view = render(
      <Drawer open title="Mask drawer" onClose={onClose}>
        <p>mask body</p>
      </Drawer>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Mask drawer" });
    const mask = dialog.closest<HTMLElement>(".t-drawer")!.querySelector<HTMLElement>(".t-drawer__mask");
    expect(mask).not.toBeNull();
    fireEvent.click(mask!);
    expect(onClose).not.toHaveBeenCalled();
    view.unmount();

    const onCloseEnabled = vi.fn();
    render(
      <Drawer open title="Mask drawer enabled" closeOnOverlayClick={true} onClose={onCloseEnabled}>
        <p>mask body</p>
      </Drawer>,
    );
    const enabledDialog = await screen.findByRole("dialog", { name: "Mask drawer enabled" });
    const enabledMask = enabledDialog.closest<HTMLElement>(".t-drawer")!.querySelector<HTMLElement>(".t-drawer__mask");
    expect(enabledMask).not.toBeNull();
    fireEvent.click(enabledMask!);
    expect(onCloseEnabled).toHaveBeenCalledTimes(1);
  });

  it("Drawer unmounts on close (destroyOnClose) and resets inner form state on reopen", async () => {
    function StatefulField() {
      const [value, setValue] = useState("");
      return <input aria-label="draft field" value={value} onChange={(e) => setValue(e.target.value)} />;
    }
    function Harness() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>Open drawer</button>
          <Drawer open={open} title="Destroy drawer" onClose={() => setOpen(false)}>
            <StatefulField />
          </Drawer>
        </>
      );
    }
    render(<Harness />);
    const trigger = screen.getByRole("button", { name: "Open drawer" });
    trigger.focus();
    fireEvent.click(trigger);
    const drawer = await screen.findByRole("dialog", { name: "Destroy drawer" });
    await waitFocusInOverlay(drawer);
    const input = screen.getByLabelText("draft field");
    fireEvent.change(input, { target: { value: "typed draft" } });
    expect(input).toHaveValue("typed draft");

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Destroy drawer" })).toBeNull(), { timeout: 3000 });

    fireEvent.click(trigger);
    const reopened = await screen.findByRole("dialog", { name: "Destroy drawer" });
    await waitFocusInOverlay(reopened);
    expect(screen.getByLabelText("draft field")).toHaveValue("");
  });

  it("Drawer mounted with open=true focuses inside and closes on Escape", async () => {
    const onClose = vi.fn();
    render(
      <Drawer open title="Initially open" onClose={onClose}>
        <p>Body</p>
      </Drawer>,
    );
    const drawer = await screen.findByRole("dialog", { name: "Initially open" });
    await waitFocusInOverlay(drawer);
    await pressEscape();
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("Overlay keyboard and cross-stack contract", () => {
  it("ConfirmDialog busy ignores Enter and keeps Cancel clickable", async () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    render(<ConfirmDialog open title="Busy confirm" busy onConfirm={onConfirm} onCancel={onCancel} />);
    const dlg = await screen.findByRole("alertdialog", { name: "Busy confirm" });
    await waitFocusInOverlay(dlg);

    const active = (document.activeElement as HTMLElement | null) ?? document.body;
    fireEvent.keyDown(active, { key: "Enter", code: "Enter" });
    expect(onConfirm).not.toHaveBeenCalled();

    const cancel = screen.getByRole("button", { name: "Cancel" });
    expect(cancel).toBeEnabled();
    fireEvent.click(cancel);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("one Escape closes only the new Dialog while a legacy window-level modal stays open", async () => {
    const legacyOnClose = vi.fn();
    const dialogOnClose = vi.fn();
    // 旧窗口级弹层的让位行为：有打开态 TDesign 弹层时忽略 Escape（与旧 useModalA11y 契约一致）。
    function LegacyWindowModal() {
      useEffect(() => {
        const onKey = (e: KeyboardEvent) => {
          if (e.key !== "Escape" || hasOpenTdOverlay()) return;
          legacyOnClose();
        };
        window.addEventListener("keydown", onKey);
        return () => window.removeEventListener("keydown", onKey);
      }, []);
      return <div role="dialog" aria-label="legacy-modal" tabIndex={-1}>legacy</div>;
    }
    render(
      <>
        <LegacyWindowModal />
        <Dialog open title="New dialog" ariaLabel="New dialog" onClose={dialogOnClose}>
          <p>new body</p>
        </Dialog>
      </>,
    );
    const dialog = await screen.findByRole("dialog", { name: "New dialog" });
    await waitFocusInOverlay(dialog);

    await pressEscape();
    expect(dialogOnClose).toHaveBeenCalledTimes(1);
    expect(legacyOnClose).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "legacy-modal" })).toBeInTheDocument();
  });

  it("useFullscreenEsc yields Escape while a TDesign Dialog is open and exits fullscreen after it closes", async () => {
    const onExit = vi.fn();
    function Harness() {
      const [fullscreen, setFullscreen] = useState(false);
      const [dialogOpen, setDialogOpen] = useState(false);
      useFullscreenEsc(fullscreen, () => {
        onExit();
        setFullscreen(false);
      });
      return (
        <>
          <button type="button" onClick={() => setFullscreen(true)}>Enter fullscreen</button>
          <button type="button" onClick={() => setDialogOpen(true)}>Open dialog</button>
          {fullscreen ? <div data-testid="fullscreen-active">fullscreen</div> : null}
          <Dialog open={dialogOpen} title="Nested dialog" ariaLabel="Nested dialog" onClose={() => setDialogOpen(false)}>
            <p>dialog body</p>
          </Dialog>
        </>
      );
    }
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Enter fullscreen" }));
    fireEvent.click(screen.getByRole("button", { name: "Open dialog" }));
    const dialog = await screen.findByRole("dialog", { name: "Nested dialog" });
    await waitFocusInOverlay(dialog);

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Nested dialog" })).toBeNull(), { timeout: 3000 });
    expect(onExit).not.toHaveBeenCalled();
    expect(screen.getByTestId("fullscreen-active")).toBeInTheDocument();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(onExit).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId("fullscreen-active")).toBeNull();
  });

  it("window-level Escape fallback closes a Dialog when focus falls to document.body", async () => {
    const onClose = vi.fn();
    render(
      <Dialog open title="Fallback dialog" ariaLabel="Fallback dialog" onClose={onClose}>
        <p>fallback body</p>
      </Dialog>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Fallback dialog" });
    await waitFocusInOverlay(dialog);
    (document.activeElement as HTMLElement | null)?.blur();
    expect(document.activeElement).toBe(document.body);

    fireEvent.keyDown(document.body, { key: "Escape", code: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("window-level Escape fallback closes a Drawer when focus is on an element outside the overlay", async () => {
    const onClose = vi.fn();
    render(
      <>
        <button type="button">external trigger</button>
        <Drawer open title="Fallback drawer" onClose={onClose}>
          <p>drawer body</p>
        </Drawer>
      </>,
    );
    const drawer = await screen.findByRole("dialog", { name: "Fallback drawer" });
    await waitFocusInOverlay(drawer);
    const external = screen.getByRole("button", { name: "external trigger" });
    external.focus();
    expect(document.activeElement).toBe(external);

    fireEvent.keyDown(external, { key: "Escape", code: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("window-level fallback does not double-fire onClose when Escape is pressed inside an open Dialog", async () => {
    const onClose = vi.fn();
    render(
      <Dialog open title="Single fire" ariaLabel="Single fire" onClose={onClose}>
        <button type="button">inside</button>
      </Dialog>,
    );
    const dialog = await screen.findByRole("dialog", { name: "Single fire" });
    await waitFocusInOverlay(dialog);
    screen.getByRole("button", { name: "inside" }).focus();
    fireEvent.keyDown(screen.getByRole("button", { name: "inside" }), { key: "Escape", code: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("window-level fallback does not double-fire onCancel on ConfirmDialog when Escape is pressed inside", async () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    render(<ConfirmDialog open title="Single cancel" onConfirm={onConfirm} onCancel={onCancel} />);
    const dlg = await screen.findByRole("alertdialog", { name: "Single cancel" });
    await waitFocusInOverlay(dlg);
    await pressEscape();
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("Escape closes an open Drawer without exiting fullscreen", async () => {
    const onExit = vi.fn();
    function Harness() {
      const [fullscreen, setFullscreen] = useState(false);
      const [drawerOpen, setDrawerOpen] = useState(false);
      useFullscreenEsc(fullscreen, () => { onExit(); setFullscreen(false); });
      return (
        <>
          <button type="button" onClick={() => setFullscreen(true)}>Enter fullscreen</button>
          <button type="button" onClick={() => setDrawerOpen(true)}>Open settings drawer</button>
          {fullscreen ? <div data-testid="fullscreen-active">fullscreen</div> : null}
          <Drawer open={drawerOpen} title="Settings" onClose={() => setDrawerOpen(false)}>
            <p>settings body</p>
          </Drawer>
        </>
      );
    }
    render(<Harness />);
    fireEvent.click(screen.getByRole("button", { name: "Enter fullscreen" }));
    expect(screen.getByTestId("fullscreen-active")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Open settings drawer" }));
    const drawer = await screen.findByRole("dialog", { name: "Settings" });
    await waitFocusInOverlay(drawer);

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Settings" })).toBeNull(), { timeout: 3000 });
    expect(onExit).not.toHaveBeenCalled();
    expect(screen.getByTestId("fullscreen-active")).toBeInTheDocument();
  });
});
