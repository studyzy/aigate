// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { RequestLogRow } from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { RequestLogsPage } from "./index";

const apiState = vi.hoisted(() => ({
  logs: [] as RequestLogRow[],
}));

// 只替身网络边界：页面仍走真实的 useQuery / useSearchParams / i18n。
vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path.startsWith("/admin/keys")) return Promise.resolve({ keys: [] });
    if (path === "/admin/settings") return Promise.resolve({ platform_currency: "CNY" });
    if (path === "/admin/provider-models") {
      return Promise.resolve({
        models: [{ id: 42, model_id: "gpt-4", model_name: "GPT-4" }],
      });
    }
    return Promise.resolve({
      logs: apiState.logs,
      total: apiState.logs.length,
      page: 1,
      page_size: 20,
    });
  }),
}));

function logRow(overrides: Partial<RequestLogRow> = {}): RequestLogRow {
  return {
    id: "row-1",
    created_at: "2026-12-22T10:00:00Z",
    method: "POST",
    path: "/v1/chat/completions",
    model: "gpt-4",
    api_key_hash: "hash",
    username: "alice",
    key_name: "default",
    prompt_tokens: 10,
    completion_tokens: 5,
    prompt_cache_read_tokens: 0,
    cost_platform_nanos: "0",
    provider: "openai",
    ttft_ms: 5,
    status_code: 200,
    latency_ms: 20,
    stream: true,
    error: "",
    truncated: false,
    provider_model_id: 0,
    ...overrides,
  };
}

function renderPage(initialEntries: string[] = ["/request-logs"]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter
        initialEntries={initialEntries}
        future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
      >
        <RequestLogsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("RequestLogsPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    apiState.logs = [];
  });

  it("renders and requests the first page of logs", async () => {
    renderPage();

    expect(screen.getByRole("heading", { name: "LLM request logs" })).toBeTruthy();
    await waitFor(() => {
      expect(api).toHaveBeenCalledWith(expect.stringContaining("page=1&page_size=20"));
    });
  });

  it("writes a changed filter into the URL and resets page to 1", async () => {
    renderPage(["/request-logs?page=3"]);

    fireEvent.change(screen.getByLabelText("Model"), { target: { value: "gpt-4" } });

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith(expect.stringContaining("model=gpt-4&page=1"));
    });
  });

  it("converts a datetime-local bound to RFC3339 for the list API", async () => {
    renderPage();

    fireEvent.change(screen.getByLabelText("Start"), { target: { value: "2026-11-25T10:30" } });

    await waitFor(() => {
      const listUrls = vi
        .mocked(api)
        .mock.calls.map(([path]) => String(path))
        .filter((path) => path.startsWith("/admin/request-logs?"));
      expect(
        listUrls.some((path) =>
          /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/.test(new URLSearchParams(path.split("?")[1]).get("start") ?? ""),
        ),
      ).toBe(true);
    });
  });

  it("defaults the initial range to the last 7 days when the URL has no start/end", async () => {
    renderPage();

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith(expect.stringContaining("page=1&page_size=20"));
    });

    const listUrl = vi
      .mocked(api)
      .mock.calls.map(([path]) => String(path))
      .filter((path) => path.startsWith("/admin/request-logs?"))
      .at(-1);
    const params = new URLSearchParams((listUrl ?? "").split("?")[1] ?? "");
    const start = params.get("start") ?? "";
    const end = params.get("end") ?? "";
    // 默认值必须经 timeBound 变成 RFC3339（带秒），不是裸 datetime-local。
    expect(start).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/);
    expect(end).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/);
    const delta = Date.parse(end) - Date.parse(start);
    expect(Math.abs(delta - 7 * 86400000)).toBeLessThan(2 * 3600000);
  });

  it("filters request logs by upstream model id and resets the page", async () => {
    renderPage(["/request-logs?page=3"]);

    fireEvent.change(screen.getByLabelText("Upstream model ID"), { target: { value: "42" } });

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith(expect.stringContaining("provider_model_id=42&page=1"));
    });
  });

  it("shows the resolved upstream model name and a dash when there is none", async () => {
    apiState.logs = [
      logRow({ id: "row-1", provider_model_id: 42 }),
      logRow({ id: "row-2", provider_model_id: 0 }),
    ];
    renderPage();

    expect(await screen.findByText("GPT-4 (#42)")).toBeTruthy();
    expect(screen.getByText("—")).toBeTruthy();
  });

  it("renders a dash when the upstream model id field is absent", async () => {
    const row = logRow({ id: "row-missing" });
    delete (row as Partial<RequestLogRow>).provider_model_id;
    apiState.logs = [row];
    renderPage();

    expect(await screen.findByText("—")).toBeTruthy();
    expect(screen.queryByText(/#undefined/)).toBeNull();
  });
});
