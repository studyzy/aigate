// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";

const parsers = vi.hoisted(() => ({
  formatResponseJson: vi.fn((body: string) => body),
  extractResponseText: vi.fn((_body: string) => null as string | null),
}));

vi.mock("@/lib/responseText", () => parsers);

const BODY = '{"choices":[{"message":{"content":"hello"}}]}';
const detail = {
  id: "row-memo",
  created_at: "2026-12-22T10:00:00Z",
  method: "POST",
  path: "/v1/chat/completions",
  model: "gpt-4",
  api_key_hash: "hash",
  username: "alice",
  key_name: "default",
  agent: "",
  prompt_tokens: 10,
  completion_tokens: 5,
  prompt_cache_read_tokens: 0,
  cost_platform_nanos: "0",
  provider: "openai",
  ttft_ms: 5,
  status_code: 200,
  latency_ms: 20,
  stream: false,
  error: "",
  truncated: false,
  provider_model_id: 0,
  request_body: "{}",
  request_headers: "",
  response_headers: "",
  response_body: BODY,
};

const apiState = vi.hoisted(() => ({ refetches: 0 }));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path.startsWith("/admin/request-logs/")) {
      apiState.refetches += 1;
      return Promise.resolve({ ...detail, response_body: String(BODY) });
    }
    if (path === "/admin/settings") return Promise.resolve({ platform_currency: "CNY" });
    if (path === "/admin/keys") return Promise.resolve({ keys: [] });
    if (path === "/admin/provider-models") return Promise.resolve({ models: [] });
    return Promise.resolve({ logs: [detail], total: 1, page: 1, page_size: 20 });
  }),
}));

import { RequestLogsPage } from "./index";

describe("RequestLogsPage response parsing", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    parsers.formatResponseJson.mockClear();
    parsers.extractResponseText.mockClear();
    apiState.refetches = 0;
  });

  it("parses a body once and reuses the result across tab switches and detail refetches", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/request-logs?request_log_id=row-memo"]}>
          <RequestLogsPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await screen.findByText("Request");
    await waitFor(() => expect(parsers.formatResponseJson).toHaveBeenCalledTimes(1));
    expect(parsers.extractResponseText).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("tab", { name: "Raw" }));
    fireEvent.click(screen.getByRole("tab", { name: "Markdown" }));
    fireEvent.click(screen.getByRole("tab", { name: "JSON" }));
    fireEvent.click(screen.getAllByRole("button", { name: "Headers" })[1]);
    expect(parsers.formatResponseJson).toHaveBeenCalledTimes(1);
    expect(parsers.extractResponseText).toHaveBeenCalledTimes(1);

    // 5 秒轮询拿到内容相同的新详情对象，不能重复跑 JSON.parse。
    const before = apiState.refetches;
    await client.invalidateQueries({ queryKey: ["request-log-detail"] });
    await waitFor(() => expect(apiState.refetches).toBeGreaterThan(before));
    expect(parsers.formatResponseJson).toHaveBeenCalledTimes(1);
    expect(parsers.extractResponseText).toHaveBeenCalledTimes(1);
  });
});
