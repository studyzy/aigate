const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { useTdOverlayRegistration } from "./td/overlayStack";
import { useFullscreenEsc } from "./useFullscreenEsc";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => {
  cleanup();
  document.body.style.overflow = "";
});

function Harness() {
  const [active, setActive] = useState(false);
  useFullscreenEsc(active, () => setActive(false));
  return <button type="button" onClick={() => setActive(true)}>enter-fs</button>;
}

function FakeTdOverlay({ open }: { open: boolean }) {
  useTdOverlayRegistration(open);
  return null;
}

describe("useFullscreenEsc", () => {
  it("yields Escape to an open TDesign overlay without exiting fullscreen", () => {
    const onExit = vi.fn();
    function Probe() {
      const [active, setActive] = useState(false);
      useFullscreenEsc(active, () => { onExit(); setActive(false); });
      return <button type="button" onClick={() => setActive(true)}>enter-probe</button>;
    }
    render(<><Probe /><FakeTdOverlay open={true} /></>);
    fireEvent.click(screen.getByRole("button", { name: "enter-probe" }));
    fireEvent.keyDown(window, { key: "Escape" });
    expect(onExit).not.toHaveBeenCalled();
  });

  it("locks body overflow while active, exits on window Escape, and restores focus", () => {
    document.body.style.overflow = "auto";
    render(<Harness />);
    const btn = screen.getByRole("button", { name: "enter-fs" });
    btn.focus();
    fireEvent.click(btn);
    expect(document.body.style.overflow).toBe("hidden");

    fireEvent.keyDown(window, { key: "Escape" });
    expect(document.body.style.overflow).toBe("auto");
    expect(document.activeElement).toBe(btn);
  });
});
