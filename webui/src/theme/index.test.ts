import { beforeEach, describe, expect, it, vi } from "vitest";
import { getResolvedTheme, getThemePref, setTheme } from "./index";

function mockMatchMedia(matches: boolean) {
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches,
    media: q,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
}

describe("theme", () => {
  beforeEach(() => {
    localStorage.clear();
    document.documentElement.className = "";
    document.documentElement.style.colorScheme = "";
    mockMatchMedia(false);
  });

  it("defaults to system and resolves light without matchMedia", () => {
    expect(getThemePref()).toBe("system");
    expect(getResolvedTheme()).toBe("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
  });

  it("applies explicit dark and remembers it", () => {
    setTheme("dark");
    expect(getThemePref()).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(document.documentElement.style.colorScheme).toBe("dark");
    expect(localStorage.getItem("aigate.ui.theme")).toBe("dark");
    expect(getResolvedTheme()).toBe("dark");
  });

  it("resolves system from matchMedia", () => {
    mockMatchMedia(true);
    setTheme("system");
    expect(getResolvedTheme()).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("ignores unknown stored values", () => {
    localStorage.setItem("aigate.ui.theme", "neon");
    expect(getThemePref()).toBe("system");
  });
});

describe("theme fallbacks", () => {
  beforeEach(() => {
    localStorage.clear();
    document.documentElement.className = "";
    document.documentElement.style.colorScheme = "";
  });

  it("falls back to light when matchMedia is unavailable", () => {
    vi.stubGlobal("matchMedia", undefined);
    setTheme("system");
    expect(getResolvedTheme()).toBe("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
  });

  it("applies system changes live when preference is system", async () => {
    let listener: { fn: (() => void) | null } = { fn: null };
    let dark = false;
    vi.stubGlobal("matchMedia", (q: string) => ({
      get matches() {
        return dark;
      },
      media: q,
      addEventListener: (_: string, fn: () => void) => {
        listener.fn = fn;
      },
      removeEventListener: () => {},
    }));
    vi.resetModules();
    const fresh = await import("./index");
    fresh.setTheme("system");
    dark = true;
    listener.fn?.();
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });
});

describe("theme storage failures", () => {
  beforeEach(() => {
    vi.resetModules();
    document.documentElement.className = "";
    document.documentElement.style.colorScheme = "";
    mockMatchMedia(false);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it("loads with the system default when localStorage.getItem throws", async () => {
    vi.stubGlobal("localStorage", {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    });

    const fresh = await import("./index");
    expect(fresh.getThemePref()).toBe("system");
    expect(fresh.getResolvedTheme()).toBe("light");
    expect(() => fresh.setTheme("dark")).not.toThrow();
    expect(fresh.getThemePref()).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("keeps the in-memory preference when localStorage.setItem throws", async () => {
    const stored = "dark";
    let setItemCalls = 0;
    vi.stubGlobal("localStorage", {
      getItem: () => stored,
      setItem: () => {
        setItemCalls += 1;
        throw new Error("QuotaExceededError");
      },
    });

    const fresh = await import("./index");
    expect(fresh.getThemePref()).toBe("dark");
    expect(() => fresh.setTheme("light")).not.toThrow();
    expect(setItemCalls).toBe(1);
    expect(fresh.getThemePref()).toBe("light");
    expect(fresh.getResolvedTheme()).toBe("light");
    expect(document.documentElement.style.colorScheme).toBe("light");
  });
});
