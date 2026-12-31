const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { useModalA11y } from "./useModalA11y";
import { acquireTdOverlay, hasOpenTdOverlay, useTdOverlayRegistration } from "@/components/td/overlayStack";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => cleanup());

function LegacyModal({ onClose }: { onClose: () => void }) {
  const ref = useModalA11y<HTMLDivElement>(true, onClose);
  return <div ref={ref} role="dialog" aria-label="legacy-modal" tabIndex={-1}>legacy</div>;
}

function OpenTdDialogMarker() {
  useTdOverlayRegistration(true);
  return <div data-testid="td-marker">td</div>;
}

describe("cross-stack Escape yielding", () => {
  it("legacy modal ignores Escape while a new TD overlay is open, and resumes after release", () => {
    const onClose = vi.fn();
    render(<LegacyModal onClose={onClose} />);
    expect(hasOpenTdOverlay()).toBe(false);

    const release = acquireTdOverlay();
    expect(hasOpenTdOverlay()).toBe(true);
    fireEvent.keyDown(screen.getByRole("dialog", { name: "legacy-modal" }), { key: "Escape" });
    expect(onClose).not.toHaveBeenCalled();
    release();
    expect(hasOpenTdOverlay()).toBe(false);

    fireEvent.keyDown(screen.getByRole("dialog", { name: "legacy-modal" }), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    const view = render(<OpenTdDialogMarker />);
    expect(hasOpenTdOverlay()).toBe(true);
    view.unmount();
    expect(hasOpenTdOverlay()).toBe(false);
  });
});
