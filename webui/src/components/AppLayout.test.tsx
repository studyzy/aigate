// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { clearToken, setToken } from "@/lib/session";

import { AppLayout } from "./AppLayout";

function expectClasses(el: Element | null, classes: string[]) {
  expect(el).not.toBeNull();
  for (const name of classes) {
    expect(el?.classList.contains(name)).toBe(true);
  }
}

function mockFetch(role = "admin") {
  return vi.fn(async (input: RequestInfo | URL) => {
    if (String(input) === "/api/user/me") {
      return {
        ok: true,
        json: async () => ({
          id: 1,
          username: "tester",
          role,
          group_id: 0,
          group_name: "",
        }),
      };
    }
    return {
      ok: true,
      json: async () => ({
        version: "v0.1.0",
        commit: "[REDACTED]",
        build_time: "unknown",
        started_at: "unknown",
        go_version: "go1.27",
        dirty: false,
      }),
    };
  });
}

function renderLayout() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter
        initialEntries={["/"]}
        future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
      >
        <Routes>
          <Route element={<AppLayout />}>
            <Route index element={<div>content</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("AppLayout", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    localStorage.clear();
    clearToken();
    vi.unstubAllGlobals();
  });

  it("keeps all sidebar entries in one scrollable nav with the build badge outside it", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    await waitFor(() => {
      expect(container.querySelectorAll("aside nav a")).toHaveLength(21);
    });
    const nav = container.querySelector("aside nav");
    expectClasses(nav, ["min-h-0", "flex-1", "overflow-y-auto"]);
    expect(nav?.querySelectorAll("a")).toHaveLength(21);

    await waitFor(() => {
      expect(container.querySelector('[data-testid="build-info"]')).not.toBeNull();
    });
    const badge = container.querySelector('[data-testid="build-info"]');
    expect(badge).not.toBeNull();
    expect(nav?.contains(badge)).toBe(false);
    expectClasses(badge?.parentElement ?? null, ["shrink-0"]);
  });

  it("keeps the collapsed icon rail scrollable without a footer", async () => {
    localStorage.setItem("aigate.ui.sidebar", "collapsed");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    const aside = container.querySelector("aside");
    expectClasses(aside, ["w-14"]);
    const nav = aside?.querySelector("nav") ?? null;
    expectClasses(nav, ["min-h-0", "flex-1", "overflow-y-auto"]);
    expect(nav?.querySelectorAll("a")).toHaveLength(21);
    expect(container.querySelector('[data-testid="build-info"]')).toBeNull();
  });
});
