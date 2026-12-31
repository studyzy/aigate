const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { pressEscape } from "@/test/tdesign";
import { Dialog } from "./Dialog";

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
