// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

// jsdom 的 AbortSignal 与 Node undici 的 Request 校验不兼容，测试里剥掉 signal。
vi.hoisted(() => {
  const NativeRequest = globalThis.Request;
  globalThis.Request = class extends NativeRequest {
    constructor(input: RequestInfo | URL, init?: RequestInit) {
      super(input, init?.signal ? { ...init, signal: undefined } : init);
    }
  } as typeof Request;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router-dom";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { clearToken, setToken } from "@/lib/session";

const requestLogsEnabled = vi.hoisted(() => ({ value: false }));

vi.mock("@/lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/api")>();
  return {
    ...actual,
    loadGatewayFeatures: async () => ({ requestLogs: requestLogsEnabled.value }),
  };
});

import { routes } from "./router";

function jsonResponse(body: unknown) {
  return { ok: true, status: 200, json: async () => body } as Response;
}

async function renderAt(path: string, features: boolean) {
  requestLogsEnabled.value = features;
  window.history.replaceState(null, "", "/ui/");
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.startsWith("/admin/request-logs")) {
      return jsonResponse({ logs: [], total: 0, page: 1, page_size: 20 });
    }
    if (url === "/admin/keys") return jsonResponse({ keys: [] });
    if (url === "/admin/settings") return jsonResponse({ platform_currency: "CNY" });
    if (url === "/admin/provider-models") return jsonResponse({ models: [] });
    return jsonResponse({});
  });
  vi.stubGlobal("fetch", fetchMock);
  const router = createMemoryRouter(routes, {
    initialEntries: [path],
    future: { v7_relativeSplatPath: true },
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return fetchMock;
}

describe("request logs feature gate", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    clearToken();
    setLang("system");
  });

  it("shows a disabled notice and never calls the admin endpoint when the feature is off", async () => {
    setLang("en");
    setToken("test-token");
    const fetchMock = await renderAt("/request-logs", false);

    expect(await screen.findByText("Request logs are not enabled")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "LLM request logs" })).toBeNull();
    expect(screen.queryByText("Not Found")).toBeNull();
    expect(fetchMock.mock.calls.some(([url]) => String(url).startsWith("/admin/request-logs"))).toBe(
      false,
    );
  });

  it("renders the request logs page and menu entry when the feature is on", async () => {
    setLang("en");
    setToken("test-token");
    const fetchMock = await renderAt("/request-logs", true);

    expect(await screen.findByRole("heading", { name: "LLM request logs" })).toBeTruthy();
    expect(screen.getByRole("link", { name: "LLM request logs" })).toBeTruthy();
    await waitFor(() => {
      expect(
        fetchMock.mock.calls.some(([url]) => String(url).startsWith("/admin/request-logs?")),
      ).toBe(true);
    });
  });
});
