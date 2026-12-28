import { render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

const media = vi.hoisted(() => ({
  dark: false,
  listener: null as null | (() => void),
}));

describe("useTheme", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    localStorage.clear();
    document.documentElement.className = "";
    media.dark = false;
    media.listener = null;
    vi.stubGlobal("matchMedia", (q: string) => ({
      get matches() {
        return media.dark;
      },
      media: q,
      addEventListener: (_: string, fn: () => void) => {
        media.listener = fn;
      },
      removeEventListener: () => {},
    }));
    vi.resetModules();
  });

  it("re-renders resolved consumers when the OS color scheme flips under system preference", async () => {
    const { useTheme } = await import("./index");
    function Probe() {
      const { pref, resolved } = useTheme();
      return <output data-testid="theme">{pref + ":" + resolved}</output>;
    }
    render(<Probe />);
    expect(screen.getByTestId("theme").textContent).toBe("system:light");
    expect(media.listener).not.toBeNull();

    // 系统配色翻转时 pref 仍是 system，快照里的 resolved/version 必须变化才会触发重渲染。
    media.dark = true;
    media.listener?.();
    await waitFor(() => expect(screen.getByTestId("theme").textContent).toBe("system:dark"));
    expect(document.documentElement.classList.contains("dark")).toBe(true);

    media.dark = false;
    media.listener?.();
    await waitFor(() => expect(screen.getByTestId("theme").textContent).toBe("system:light"));
  });
});
