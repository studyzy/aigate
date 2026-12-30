// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang, translate } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

import { UsagePage } from "./index";

const rechartsProps = vi.hoisted(() => ({
  charts: [] as Array<Record<string, unknown>>,
  lines: [] as Array<Record<string, unknown>>,
  axes: [] as Array<Record<string, unknown>>,
  grids: [] as Array<Record<string, unknown>>,
  tooltips: [] as Array<Record<string, unknown>>,
  legends: [] as Array<Record<string, unknown>>,
}));

vi.mock("recharts", () => ({
  ResponsiveContainer: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  LineChart: (props: Record<string, unknown>) => {
    rechartsProps.charts.push(props);
    return <div>{props.children as ReactNode}</div>;
  },
  CartesianGrid: (props: Record<string, unknown>) => {
    rechartsProps.grids.push(props);
    return null;
  },
  Tooltip: (props: Record<string, unknown>) => {
    rechartsProps.tooltips.push(props);
    return null;
  },
  Legend: (props: Record<string, unknown>) => {
    rechartsProps.legends.push(props);
    return null;
  },
  XAxis: (props: Record<string, unknown>) => {
    rechartsProps.axes.push(props);
    return null;
  },
  YAxis: (props: Record<string, unknown>) => {
    rechartsProps.axes.push(props);
    return null;
  },
  Line: (props: Record<string, unknown>) => {
    rechartsProps.lines.push(props);
    return null;
  },
}));

const mockApi = vi.hoisted(() => {
  const calls: string[] = [];
  const state = {
    emptySessions: false,
    failSessionTurns: false,
    emptySessionTurns: false,
    pendingSessionTurns: false,
    failDate: false,
    pendingDate: false,
    dateRows: null as Array<Record<string, unknown>> | null,
  };
  const longSessionId = "conv-session-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
  const turnFixtures = [
    {
      key: "turn-header-1",
      source: "header",
      turn_id: "hdr-1",
      started_at: "2026-12-20T10:00:00Z",
      ended_at: "2026-12-20T10:00:05Z",
      duration_ms: 5000,
      api_key_id: 31,
      user_id: 41,
      group_id: 51,
      call_count: 2,
      success_count: 1,
      failure_count: 1,
      prompt_tokens: 30,
      completion_tokens: 5,
      total_tokens: 35,
      prompt_cache_read_tokens: 2,
      prompt_cache_write_tokens: 2,
      cost_platform_nanos: "0",
      calls: [
        {
          id: 1,
          created_at: "2026-12-20T10:00:01Z",
          api_key_id: 31,
          user_id: 41,
          group_id: 51,
          provider_model_id: 11,
          service_model_id: 21,
          model: "gpt-4o",
          provider: "openai",
          agent: "codex",
          endpoint: "/v1/chat/completions",
          status_code: 200,
          latency: 100,
          prompt_tokens: 20,
          completion_tokens: 5,
          total_tokens: 25,
          prompt_cache_read_tokens: 1,
          prompt_cache_write_tokens: 1,
          currency: "CNY",
          cost_vendor_nanos: "0",
          cost_platform_nanos: "0",
          usage_quantity: 3,
          count_toward_quota: true,
          request_id: "req-log-1",
        },
        {
          id: 2,
          created_at: "2026-12-20T10:00:02Z",
          api_key_id: 0,
          user_id: 0,
          group_id: 0,
          provider_model_id: 12,
          service_model_id: 21,
          model: "gpt-4o-mini",
          provider: "openai",
          agent: "codex",
          endpoint: "/v1/chat/completions",
          status_code: 500,
          latency: 50,
          prompt_tokens: 10,
          completion_tokens: 0,
          total_tokens: 10,
          prompt_cache_read_tokens: 1,
          prompt_cache_write_tokens: 1,
          currency: "CNY",
          cost_vendor_nanos: "0",
          cost_platform_nanos: "0",
          usage_quantity: 0,
          count_toward_quota: false,
          request_id: "",
        },
      ],
    },
    {
      key: "turn-inferred-2",
      source: "inferred",
      turn_id: "",
      started_at: "2026-12-20T11:00:00Z",
      ended_at: "2026-12-20T11:00:01Z",
      duration_ms: 1000,
      api_key_id: 31,
      user_id: 41,
      group_id: 51,
      call_count: 1,
      success_count: 1,
      failure_count: 0,
      prompt_tokens: 10,
      completion_tokens: 2,
      total_tokens: 12,
      prompt_cache_read_tokens: 0,
      prompt_cache_write_tokens: 0,
      cost_platform_nanos: "0",
      calls: [
        {
          id: 3,
          created_at: "2026-12-20T11:00:00Z",
          api_key_id: 31,
          user_id: 41,
          group_id: 51,
          provider_model_id: 12,
          service_model_id: 22,
          model: "claude-sonnet-4",
          provider: "anthropic",
          agent: "dsh",
          endpoint: "/v1/messages",
          status_code: 200,
          latency: 1000,
          prompt_tokens: 10,
          completion_tokens: 2,
          total_tokens: 12,
          prompt_cache_read_tokens: 0,
          prompt_cache_write_tokens: 0,
          currency: "CNY",
          cost_vendor_nanos: "0",
          cost_platform_nanos: "0",
          usage_quantity: 0,
          count_toward_quota: true,
          request_id: "req-log-2",
        },
      ],
    },
    {
      key: "r:99",
      source: "single",
      turn_id: "",
      started_at: "2026-12-20T12:00:00Z",
      ended_at: "2026-12-20T12:00:01Z",
      duration_ms: 500,
      api_key_id: 31,
      user_id: 41,
      group_id: 51,
      call_count: 1,
      success_count: 1,
      failure_count: 0,
      prompt_tokens: 5,
      completion_tokens: 1,
      total_tokens: 6,
      prompt_cache_read_tokens: 0,
      prompt_cache_write_tokens: 0,
      cost_platform_nanos: "0",
      calls: [
        {
          id: 4,
          created_at: "2026-12-20T12:00:00Z",
          api_key_id: 31,
          user_id: 41,
          group_id: 51,
          provider_model_id: 11,
          service_model_id: 21,
          model: "gpt-4o",
          provider: "openai",
          agent: "codex",
          endpoint: "/v1/chat/completions",
          status_code: 200,
          latency: 500,
          prompt_tokens: 5,
          completion_tokens: 1,
          total_tokens: 6,
          prompt_cache_read_tokens: 0,
          prompt_cache_write_tokens: 0,
          currency: "CNY",
          cost_vendor_nanos: "0",
          cost_platform_nanos: "0",
          usage_quantity: 0,
          count_toward_quota: true,
          request_id: "",
        },
      ],
    },
  ];
  const fn = vi.fn((path: string) => {
    calls.push(path);
    if (path === "/admin/provider-models") {
      return Promise.resolve({
        models: [
          { id: 11, provider: "openai", model_id: "gpt-4o", model_name: "Mock A", currency: "CNY" },
          { id: 12, provider: "anthropic", model_id: "claude-sonnet-4", model_name: "Mock B", currency: "CNY" },
        ],
      });
    }
    if (path === "/admin/service-models") {
      return Promise.resolve({
        service_models: [
          { id: 21, name: "svc-a", display_name: "Service A" },
          { id: 22, name: "svc-b", display_name: "Service B" },
        ],
      });
    }
    if (path === "/admin/keys") {
      return Promise.resolve({ keys: [{ id: 31, name: "key-a" }] });
    }
    if (path === "/admin/users") {
      return Promise.resolve({ users: [{ id: 41, username: "alice" }] });
    }
    if (path === "/admin/projects") {
      return Promise.resolve({ projects: [{ id: 42, name: "beta-project" }] });
    }
    if (path === "/admin/user-groups") {
      return Promise.resolve({ user_groups: [{ id: 51, name: "team-a" }] });
    }
    if (path.startsWith("/admin/usage/dashboard?")) {
      const params = new URL(path, "http://localhost").searchParams;
      const groupBy = params.get("group_by");
      const modelFilter = params.has("provider_model_id") || params.has("service_model_id");
      if (groupBy === "date") {
        if (modelFilter) {
          return Promise.resolve({
            group_by: "date",
            platform_currency: "CNY",
            row_count: 1,
            coverage_start: "2026-12-01",
            totals: { request_count: 4, success_count: 3, failure_count: 1, prompt_tokens: 500, prompt_cache_read_tokens: 100, total_tokens: 600, cost_platform_nanos: "2000000000" },
            rows: [
              { date: "2026-12-20", request_count: 4, success_count: 3, failure_count: 1, prompt_tokens: 500, prompt_cache_read_tokens: 100, prompt_cache_write_tokens: 20, completion_tokens: 80, total_tokens: 600, latency_sum_ms: 400, timed_requests: 4, cost_platform_nanos: "2000000000" },
            ],
          });
        }
        if (state.pendingDate) return new Promise<never>(() => {});
        if (state.failDate) return Promise.reject(new Error("date usage failed"));
        const rows = state.dateRows ?? [
          { date: "2026-12-20", request_count: 4, success_count: 3, failure_count: 1, prompt_tokens: 500, prompt_cache_read_tokens: 100, prompt_cache_write_tokens: 20, completion_tokens: 80, total_tokens: 600, latency_sum_ms: 400, timed_requests: 4, cost_platform_nanos: "2000000000" },
          { date: "2026-12-21", request_count: 6, success_count: 5, failure_count: 1, prompt_tokens: 500, prompt_cache_read_tokens: 150, prompt_cache_write_tokens: 10, completion_tokens: 100, total_tokens: 900, latency_sum_ms: 400, timed_requests: 6, cost_platform_nanos: "2000000000" },
        ];
        return Promise.resolve({
          group_by: "date",
          platform_currency: "CNY",
          row_count: rows.length,
          coverage_start: "2026-12-01",
          totals: { request_count: 10, success_count: 8, failure_count: 2, prompt_tokens: 1000, prompt_cache_read_tokens: 250, prompt_cache_write_tokens: 30, completion_tokens: 180, total_tokens: 1500, latency_sum_ms: 400, timed_requests: 10, cost_platform_nanos: "4000000000" },
          rows,
        });
      }
      if (groupBy === "model" && !modelFilter) {
        if (params.get("limit") === "5") {
          return Promise.resolve({
            group_by: "model",
            platform_currency: "CNY",
            row_count: 3,
            coverage_start: "2026-12-01",
            totals: { request_count: 5, success_count: 4, failure_count: 1, prompt_tokens: 400, prompt_cache_read_tokens: 100, total_tokens: 460, cost_platform_nanos: "2000000000" },
            rows: [
              { provider_model_id: 11, service_model_id: 21, request_count: 5, success_count: 4, failure_count: 1, total_tokens: 460, cost_platform_nanos: "2000000000" },
              { provider_model_id: 12, service_model_id: 21, request_count: 2, success_count: 1, failure_count: 1, total_tokens: 120, cost_platform_nanos: "100000000" },
              { provider_model_id: 99, service_model_id: 0, request_count: 1, total_tokens: 10, cost_platform_nanos: "0" },
            ],
          });
        }
        return Promise.resolve({
          group_by: "model",
          platform_currency: "CNY",
          row_count: 3,
          coverage_start: "2026-12-01",
          totals: { request_count: 5, success_count: 4, failure_count: 1, prompt_tokens: 400, prompt_cache_read_tokens: 100, total_tokens: 460, cost_platform_nanos: "2000000000" },
          rows: [
            { provider_model_id: 11, service_model_id: 21, request_count: 5, success_count: 4, failure_count: 1, prompt_tokens: 400, prompt_cache_read_tokens: 100, prompt_cache_write_tokens: 20, completion_tokens: 60, total_tokens: 460, latency_sum_ms: 500, timed_requests: 5, cost_platform_nanos: "2000000000" },
            { provider_model_id: 12, service_model_id: 22, request_count: 2, success_count: 1, failure_count: 1, prompt_tokens: 100, prompt_cache_read_tokens: 10, prompt_cache_write_tokens: 2, completion_tokens: 20, total_tokens: 120, latency_sum_ms: 200, timed_requests: 2, cost_platform_nanos: "100000000" },
          ],
        });
      }
      if (groupBy === "model") {
        return Promise.resolve({
          group_by: "model",
          platform_currency: "CNY",
          row_count: 1,
          coverage_start: "2026-12-01",
          totals: { request_count: 5, success_count: 4, failure_count: 1, prompt_tokens: 400, prompt_cache_read_tokens: 100, total_tokens: 460, cost_platform_nanos: "2000000000" },
          rows: [
            { provider_model_id: 11, service_model_id: 21, request_count: 5, success_count: 4, failure_count: 1, prompt_tokens: 400, prompt_cache_read_tokens: 100, prompt_cache_write_tokens: 20, completion_tokens: 60, total_tokens: 460, latency_sum_ms: 500, timed_requests: 5, cost_platform_nanos: "2000000000" },
          ],
        });
      }
      if (groupBy === "key") {
        return Promise.resolve({
          group_by: "key",
          platform_currency: "CNY",
          row_count: 2,
          coverage_start: "2026-12-01",
          totals: { request_count: 6, success_count: 5, failure_count: 1, prompt_tokens: 600, prompt_cache_read_tokens: 150, total_tokens: 800, cost_platform_nanos: "3000000000" },
          rows: [
            { api_key_id: 31, request_count: 6, success_count: 5, failure_count: 1, prompt_tokens: 600, prompt_cache_read_tokens: 150, prompt_cache_write_tokens: 10, completion_tokens: 100, total_tokens: 800, latency_sum_ms: 600, timed_requests: 6, cost_platform_nanos: "3000000000" },
          ],
        });
      }
      if (groupBy === "user") {
        return Promise.resolve({
          group_by: "user",
          platform_currency: "CNY",
          row_count: 2,
          coverage_start: "2026-12-01",
          totals: { request_count: 2, success_count: 2, failure_count: 0, prompt_tokens: 100, prompt_cache_read_tokens: 20, total_tokens: 120, cost_platform_nanos: "100000000" },
          rows: [
            { user_id: 41, request_count: 2, success_count: 2, failure_count: 0, prompt_tokens: 100, prompt_cache_read_tokens: 20, prompt_cache_write_tokens: 5, completion_tokens: 20, total_tokens: 120, latency_sum_ms: 200, timed_requests: 2, cost_platform_nanos: "100000000" },
            { user_id: 42, request_count: 1, success_count: 1, failure_count: 0, prompt_tokens: 50, prompt_cache_read_tokens: 10, prompt_cache_write_tokens: 0, completion_tokens: 10, total_tokens: 60, latency_sum_ms: 100, timed_requests: 1, cost_platform_nanos: "50000000" },
          ],
        });
      }
      if (groupBy === "group") {
        return Promise.resolve({
          group_by: "group",
          platform_currency: "CNY",
          row_count: 1,
          coverage_start: "2026-12-01",
          totals: { request_count: 1, success_count: 1, failure_count: 0, prompt_tokens: 50, prompt_cache_read_tokens: 10, total_tokens: 60, cost_platform_nanos: "50000000" },
          rows: [
            { group_id: 0, request_count: 1, success_count: 1, failure_count: 0, prompt_tokens: 50, prompt_cache_read_tokens: 10, prompt_cache_write_tokens: 2, completion_tokens: 10, total_tokens: 60, latency_sum_ms: 100, timed_requests: 1, cost_platform_nanos: "50000000" },
          ],
        });
      }
      if (groupBy === "agent") {
        return Promise.resolve({
          group_by: "agent",
          platform_currency: "CNY",
          row_count: 2,
          coverage_start: "2026-12-01",
          totals: { request_count: 4, success_count: 4, failure_count: 0, prompt_tokens: 40, total_tokens: 45, cost_platform_nanos: "90000000" },
          rows: [
            { agent: "dsh", request_count: 3, total_tokens: 35 },
            { agent: "codex", request_count: 1, total_tokens: 10 },
          ],
        });
      }
      if (groupBy === "endpoint") {
        return Promise.resolve({
          group_by: "endpoint",
          platform_currency: "CNY",
          row_count: 1,
          coverage_start: "2026-12-01",
          totals: { request_count: 3, success_count: 2, failure_count: 1, prompt_tokens: 300, prompt_cache_read_tokens: 50, total_tokens: 350, cost_platform_nanos: "500000000" },
          rows: [
            { endpoint: "/v1/chat/completions", request_count: 3, success_count: 2, failure_count: 1, prompt_tokens: 300, prompt_cache_read_tokens: 50, prompt_cache_write_tokens: 5, completion_tokens: 50, total_tokens: 350, latency_sum_ms: 300, timed_requests: 3, cost_platform_nanos: "500000000" },
          ],
        });
      }
      if (groupBy === "status_code") {
        return Promise.resolve({
          group_by: "status_code",
          platform_currency: "CNY",
          row_count: 3,
          coverage_start: "2026-12-01",
          totals: { request_count: 3 },
          rows: [
            { status_code: 500, endpoint: "/v1/chat/completions", date: "2026-12-20", request_count: 1 },
            { status_code: 500, endpoint: "/v1/chat/completions", date: "2026-12-21", request_count: 1 },
            { status_code: 502, endpoint: "/v1/chat/completions", date: "2026-12-21", request_count: 1 },
          ],
        });
      }
      return Promise.resolve({});
    }
    if (path.startsWith("/admin/usage/turns?")) {
      const params = new URL(path, "http://localhost").searchParams;
      const sessionKey = params.get("session_key");
      if (sessionKey) {
        if (state.failSessionTurns) {
          return Promise.reject(new Error("session turns failed"));
        }
        const page = Number(params.get("page") ?? "1");
        if (state.pendingSessionTurns) {
          return new Promise<never>(() => {});
        }
        if (state.emptySessionTurns) {
          return Promise.resolve({ turns: [], total: 0, page, page_size: 20, currency: "CNY" });
        }
        if (sessionKey === "session-key-1") {
          return Promise.resolve({
            turns: page === 2 ? [turnFixtures[2]] : turnFixtures.slice(0, 2),
            total: 21,
            page,
            page_size: 20,
            currency: "CNY",
          });
        }
        return Promise.resolve({
          turns: [turnFixtures[1]],
          total: 1,
          page,
          page_size: 20,
          currency: "CNY",
        });
      }
      return Promise.resolve({
        turns: turnFixtures,
        total: 3,
        page: 1,
        page_size: 20,
        currency: "CNY",
      });
    }
    if (path.startsWith("/admin/usage/sessions?")) {
      if (state.emptySessions) {
        return Promise.resolve({ sessions: [], total: 0, page: 1, page_size: 20, currency: "CNY" });
      }
      return Promise.resolve({
        sessions: [
          {
            key: "session-key-1",
            session_id: longSessionId,
            started_at: "2026-12-21T09:00:00Z",
            ended_at: "2026-12-21T10:05:00Z",
            api_key_id: 31,
            user_id: 41,
            group_id: 51,
            turn_count: 3,
            call_count: 5,
            success_count: 5,
            failure_count: 0,
            prompt_tokens: 1200,
            completion_tokens: 300,
            total_tokens: 1500,
            prompt_cache_read_tokens: 20,
            prompt_cache_write_tokens: 10,
            cost_platform_nanos: "2500000000",
            agents: ["codex"],
            models: [{ provider: "openai", model: "gpt-4o" }],
          },
          {
            key: "session-key-2",
            session_id: "conv-shared",
            started_at: "2026-12-20T08:00:00Z",
            ended_at: "2026-12-20T09:00:00Z",
            api_key_id: 31,
            user_id: 41,
            group_id: 51,
            turn_count: 2,
            call_count: 3,
            success_count: 2,
            failure_count: 1,
            prompt_tokens: 200,
            completion_tokens: 50,
            total_tokens: 250,
            prompt_cache_read_tokens: 5,
            prompt_cache_write_tokens: 0,
            cost_platform_nanos: "100000000",
            agents: ["dsh"],
            models: [
              { provider: "openai", model: "gpt-4o" },
              { provider: "anthropic", model: "claude-sonnet-4" },
            ],
          },
          {
            key: "session-key-3",
            session_id: "conv-shared",
            started_at: "2026-12-19T06:00:00Z",
            ended_at: "2026-12-19T07:00:00Z",
            api_key_id: 31,
            user_id: 41,
            group_id: 51,
            turn_count: 1,
            call_count: 1,
            success_count: 1,
            failure_count: 0,
            prompt_tokens: 10,
            completion_tokens: 5,
            total_tokens: 15,
            prompt_cache_read_tokens: 0,
            prompt_cache_write_tokens: 0,
            cost_platform_nanos: "0",
            agents: ["codex"],
            models: [{ provider: "anthropic", model: "claude-sonnet-4" }],
          },
        ],
        total: 3,
        page: 1,
        page_size: 20,
        currency: "CNY",
      });
    }
    return Promise.resolve({});
  });
  return { fn, calls, state, longSessionId };
});

vi.mock("@/lib/api", () => ({
  api: mockApi.fn,
  downloadFile: vi.fn(),
}));

function LocationProbe() {
  const location = useLocation();
  return <div data-testid="location">{location.search}</div>;
}

function renderPage(initial = "/usage") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initial]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <UsagePage />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("UsagePage dashboard", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    mockApi.calls.length = 0;
    mockApi.state.emptySessions = false;
    mockApi.state.failSessionTurns = false;
    mockApi.state.emptySessionTurns = false;
    mockApi.state.pendingSessionTurns = false;
    mockApi.state.failDate = false;
    mockApi.state.pendingDate = false;
    mockApi.state.dateRows = null;
    rechartsProps.charts.length = 0;
    rechartsProps.lines.length = 0;
    rechartsProps.axes.length = 0;
    rechartsProps.grids.length = 0;
    rechartsProps.tooltips.length = 0;
    rechartsProps.legends.length = 0;
  });

  it("renders overview by default and issues the three overview queries", async () => {
    const { container } = renderPage();

    await screen.findByTestId("usage-total-cost");
    await waitFor(() => {
      const dashboardCalls = mockApi.calls.filter((path) => path.startsWith("/admin/usage/dashboard?"));
      expect(dashboardCalls).toHaveLength(3);
    });
    const dashboardCalls = mockApi.calls.filter((path) => path.startsWith("/admin/usage/dashboard?"));
    expect(dashboardCalls.filter((path) => path.includes("group_by=date&limit=500"))).toHaveLength(1);
    expect(dashboardCalls.filter((path) => path.includes("group_by=model&sort=cost&order=desc&limit=5"))).toHaveLength(1);
    expect(dashboardCalls.filter((path) => path.includes("group_by=key&sort=cost&order=desc&limit=5"))).toHaveLength(1);

    expect(screen.getByTestId("usage-total-cost").textContent).toBe("¥4.00");
    expect(screen.getByRole("button", { name: /Service A · Mock A/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Service A · Mock B/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Model #99/ })).toBeTruthy();
    expect(screen.getByText("80%")).toBeTruthy();
    expect(screen.getByText("25%")).toBeTruthy();
    expect(screen.getByText("3")).toBeTruthy();
    expect(screen.getByText("2")).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="openai"]')).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="claude"]')).toBeTruthy();
  });

  it("maps legacy group_by=model to Models tab and normalizes the URL", async () => {
    renderPage("/usage?group_by=model");

    await waitFor(() => {
      expect(screen.getByTestId("location").textContent).toBe("?tab=models");
    });
    expect(screen.getByRole("tab", { name: "Models" }).getAttribute("aria-selected")).toBe("true");
    await waitFor(() => {
      expect(
        mockApi.calls.some(
          (path) => path.startsWith("/admin/usage/dashboard?") && path.includes("group_by=model") && path.includes("limit=50"),
        ),
      ).toBe(true);
    });
    expect(mockApi.calls.some((path) => path.includes("group_by=date&limit=500"))).toBe(false);
  });

  it("expands a model row and queries daily detail once with dimension filters", async () => {
    renderPage("/usage?tab=models");

    const row = (await screen.findByText("Service A")).closest("tr");
    expect(row).toBeTruthy();
    expect((row as HTMLElement).querySelector('[data-brand-icon="openai"]')).toBeTruthy();
    const expandButton = within(row as HTMLElement).getByRole("button", { name: "Expand" });
    expect(expandButton.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(expandButton);

    await waitFor(() => {
      expect(
        mockApi.calls.filter(
          (path) =>
            path.startsWith("/admin/usage/dashboard?") &&
            path.includes("group_by=date") &&
            path.includes("provider_model_id=11") &&
            path.includes("service_model_id=21"),
        ),
      ).toHaveLength(1);
    });
    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Collapse" }).getAttribute("aria-expanded")).toBe("true");
    });
  });

  it("triggers a server-side query with sort when a sortable header is clicked", async () => {
    renderPage("/usage?tab=models");

    await screen.findByText("Service A");
    const table = screen.getByRole("table");
    const requestsHeader = within(table).getByRole("button", { name: /Requests/ });
    fireEvent.click(requestsHeader);

    await waitFor(() => {
      expect(
        mockApi.calls.some(
          (path) => path.startsWith("/admin/usage/dashboard?") && path.includes("sort=requests") && path.includes("order=desc"),
        ),
      ).toBe(true);
    });
    expect(screen.getByTestId("location").textContent).toContain("sort=requests");
    await waitFor(() => {
      const header = screen.getByRole("button", { name: /Requests/ }).closest("th");
      expect(header?.getAttribute("aria-sort")).toBe("descending");
    });
  });

  it("requests /admin/usage/turns on the logs tab", async () => {
    renderPage("/usage?tab=logs");

    await waitFor(() => {
      expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(true);
    });
    expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/logs?"))).toBe(false);
    const turnsPath = mockApi.calls.find((path) => path.startsWith("/admin/usage/turns?")) ?? "";
    const params = new URLSearchParams(turnsPath.split("?")[1]);
    expect(params.get("page")).toBe("1");
    expect(params.get("page_size")).toBe("20");
    expect(params.get("start")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(params.get("end")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
  });

  it("renders one row per turn with source badges and aggregates", async () => {
    renderPage("/usage?tab=logs");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    expect(within(table).getByText("Header")).toBeTruthy();
    expect(within(table).getByText("Inferred")).toBeTruthy();
    expect(within(table).getByText("Single")).toBeTruthy();

    const firstRow = table.tBodies[0].rows[0] as HTMLElement;
    expect(within(firstRow).getByText("2")).toBeTruthy();
    expect(within(firstRow).getByText("2 models")).toBeTruthy();
    expect(within(firstRow).getByText("1 succeeded · 1 failed")).toBeTruthy();
    expect(within(firstRow).getByText("codex")).toBeTruthy();
    expect(firstRow.querySelector('[data-brand-icon="codex"]')).toBeTruthy();
  });

  it("expands a turn and links calls to request logs", async () => {
    renderPage("/usage?tab=logs");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    const firstRow = table.tBodies[0].rows[0] as HTMLElement;
    const expandButton = within(firstRow).getByRole("button", { name: "Expand" });
    expect(expandButton.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(expandButton);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: "Collapse" }).getAttribute("aria-expanded")).toBe("true");
    });
    expect(screen.getByText("Turn ID")).toBeTruthy();
    expect(screen.getByText("hdr-1")).toBeTruthy();
    const tables = screen.getAllByRole("table");
    expect(tables).toHaveLength(2);
    const callsTable = tables[1] as HTMLTableElement;
    expect(callsTable.tBodies[0].rows).toHaveLength(2);
    expect(within(callsTable).getByText("Internal")).toBeTruthy();
    expect(within(callsTable).getByText("gpt-4o-mini")).toBeTruthy();

    const links = within(callsTable).getAllByRole("link", { name: "View request log" });
    expect(links).toHaveLength(1);
    expect(links[0].getAttribute("href")).toContain("/request-logs?request_log_id=req-log-1");
    expect(links[0].getAttribute("target")).toBe("_blank");
  });

  it("shows the billed quantity column in expanded call rows", async () => {
    renderPage("/usage?tab=logs");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    await screen.findByText("Turn ID");

    const callsTable = screen.getAllByRole("table")[1] as HTMLTableElement;
    const headers = within(callsTable)
      .getAllByRole("columnheader")
      .map((cell) => cell.textContent?.trim());
    const quantityIndex = headers.indexOf(translate("en", "usage.usageQuantity"));
    expect(quantityIndex).toBeGreaterThanOrEqual(0);
    expect(callsTable.tBodies[0].rows).toHaveLength(2);
    expect(callsTable.tBodies[0].rows[0].cells[quantityIndex].textContent).toBe("3");
    expect(callsTable.tBodies[0].rows[1].cells[quantityIndex].textContent).toBe("0");
  });

  it("passes filters from URL to the turns query", async () => {
    renderPage("/usage?tab=logs&api_key_id=31&provider_model_id=11");

    await waitFor(() => {
      expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(true);
    });
    const turnsPath = mockApi.calls.find((path) => path.startsWith("/admin/usage/turns?")) ?? "";
    const params = new URLSearchParams(turnsPath.split("?")[1]);
    expect(params.get("api_key_id")).toBe("31");
    expect(params.get("provider_model_id")).toBe("11");
  });

  it("shows the agents tab and drills into a date series", async () => {
    renderPage("/usage?tab=agents");

    const row = (await screen.findByText("dsh")).closest("tr");
    expect(row).toBeTruthy();
    expect((row as HTMLElement).querySelector('[data-brand-icon="deepseek-harness"]')).toBeTruthy();
    const codexRow = screen.getByText("codex").closest("tr");
    expect((codexRow as HTMLElement).querySelector('[data-brand-icon="codex"]')).toBeTruthy();
    fireEvent.click(within(row as HTMLElement).getByRole("button", { name: "Expand" }));

    await waitFor(() => {
      expect(
        mockApi.calls.some((path) => {
          if (!path.startsWith("/admin/usage/dashboard?")) return false;
          const params = new URL(path, "http://localhost").searchParams;
          return params.get("group_by") === "date" && params.get("agent") === "dsh";
        }),
      ).toBe(true);
    });
  });

  it("selects the model from overview Top 5 via URL filters", async () => {
    renderPage();

    const modelButton = await screen.findByRole("button", { name: /Service A · Mock A/ });
    fireEvent.click(modelButton);

    await waitFor(() => {
      const search = screen.getByTestId("location").textContent ?? "";
      expect(search).toContain("tab=models");
      expect(search).toContain("provider_model_id=11");
      expect(search).toContain("service_model_id=21");
    });
    expect(screen.getByRole("tab", { name: "Models" }).getAttribute("aria-selected")).toBe("true");
  });

  it("aggregates status codes when expanding an endpoint row", async () => {
    renderPage("/usage?tab=endpoints");

    const row = (await screen.findByText("/v1/chat/completions")).closest("tr");
    expect(row).toBeTruthy();
    fireEvent.click(within(row as HTMLElement).getByRole("button", { name: "Expand" }));

    await waitFor(() => {
      const statusCall = mockApi.calls
        .filter((path) => path.startsWith("/admin/usage/dashboard?"))
        .map((path) => new URL(path, "http://localhost").searchParams)
        .find((params) => params.get("group_by") === "status_code");
      expect(statusCall?.get("endpoint")).toBe("/v1/chat/completions");
    });

    const statusList = await screen.findByRole("list", { name: "Status code breakdown" });
    const items = within(statusList).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0].textContent).toContain("500");
    expect(items[0].textContent).toContain("2");
    expect(items[1].textContent).toContain("502");
    expect(items[1].textContent).toContain("1");
  });

  it("labels project usage rows with the project name", async () => {
    renderPage("/usage?tab=users");

    expect(await screen.findByText("beta-project")).toBeTruthy();
    expect(await screen.findByText("alice")).toBeTruthy();
  });

  it("renders the sessions tab after turns and requests sessions endpoint with page params and filters", async () => {
    renderPage("/usage?tab=sessions&api_key_id=31&provider_model_id=11");

    await waitFor(() => {
      expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/sessions?"))).toBe(true);
    });
    const sessionsPath = mockApi.calls.find((path) => path.startsWith("/admin/usage/sessions?")) ?? "";
    const params = new URLSearchParams(sessionsPath.split("?")[1]);
    expect(params.get("page")).toBe("1");
    expect(params.get("page_size")).toBe("20");
    expect(params.get("start")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(params.get("end")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(params.get("api_key_id")).toBe("31");
    expect(params.get("provider_model_id")).toBe("11");
    expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(false);

    const tabs = screen.getAllByRole("tab").map((tab) => tab.textContent);
    expect(tabs.indexOf("Sessions")).toBeGreaterThan(tabs.indexOf("Turns"));
    expect(screen.getByRole("tab", { name: "Sessions" }).getAttribute("aria-selected")).toBe("true");
  });

  it("renders session summary rows with agents, models, status and truncated ids", async () => {
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    const rows = Array.from(table.tBodies[0].rows) as HTMLElement[];

    // 长会话 ID 视觉截断但保留全文 title。
    const longId = within(rows[0]).getByTitle(mockApi.longSessionId);
    expect(longId.textContent).toBe(mockApi.longSessionId);
    expect(longId.className).toContain("truncate");
    expect(longId.className).toContain("max-w-");

    expect(within(rows[0]).getByText(formatDateTime("2026-12-21T10:05:00Z"))).toBeTruthy();
    expect(within(rows[0]).getByText("codex")).toBeTruthy();
    expect(rows[0].querySelector('[data-brand-icon="codex"]')).toBeTruthy();
    expect(within(rows[0]).getByText("gpt-4o")).toBeTruthy();
    expect(rows[0].querySelector('[data-brand-icon="openai"]')).toBeTruthy();
    expect(within(rows[0]).getByText("5 succeeded")).toBeTruthy();
    expect(within(rows[0]).getByText("3")).toBeTruthy();
    expect(within(rows[0]).getByText("5")).toBeTruthy();
    expect(within(rows[0]).getByText("1,200")).toBeTruthy();
    expect(within(rows[0]).getByText("300")).toBeTruthy();
    expect(within(rows[0]).getByText("1,500")).toBeTruthy();
    expect(within(rows[0]).getByText("¥2.50")).toBeTruthy();

    // 失败会话显示成功/失败徽标，多模型沿用现有文案。
    expect(within(rows[1]).getByText("2 succeeded · 1 failed")).toBeTruthy();
    expect(within(rows[1]).getByText("2 models")).toBeTruthy();
    expect(within(rows[1]).getByText("¥0.10")).toBeTruthy();

    // 同一 session_id 不同会话键的各占一行，行 key 用 session.key 而非 session_id。
    expect(screen.getAllByText("conv-shared")).toHaveLength(2);
    expect(within(rows[2]).getByText("¥0.00")).toBeTruthy();
  });

  it("preserves filters across turns/sessions and resets page", async () => {
    renderPage("/usage?tab=logs&api_key_id=31&page=2");

    await waitFor(() => {
      expect(
        mockApi.calls.some(
          (path) =>
            path.startsWith("/admin/usage/turns?") && path.includes("api_key_id=31") && path.includes("page=2"),
        ),
      ).toBe(true);
    });

    fireEvent.click(screen.getByRole("tab", { name: "Sessions" }));
    await waitFor(() => {
      const search = screen.getByTestId("location").textContent ?? "";
      expect(search).toContain("tab=sessions");
      expect(search).toContain("api_key_id=31");
      expect(search).not.toContain("page=");
      expect(search).not.toContain("sort=");
      expect(search).not.toContain("order=");
    });
    await waitFor(() => {
      expect(
        mockApi.calls.some(
          (path) =>
            path.startsWith("/admin/usage/sessions?") &&
            path.includes("api_key_id=31") &&
            path.includes("page=1"),
        ),
      ).toBe(true);
    });

    fireEvent.click(screen.getByRole("tab", { name: "Turns" }));
    await waitFor(() => {
      const search = screen.getByTestId("location").textContent ?? "";
      expect(search).toContain("tab=logs");
      expect(search).toContain("api_key_id=31");
      expect(search).not.toContain("page=");
      expect(search).not.toContain("sort=");
      expect(search).not.toContain("order=");
    });

    fireEvent.click(screen.getByRole("tab", { name: "Sessions" }));
    const clearButton = await screen.findByRole("button", { name: "Clear filters" });
    fireEvent.click(clearButton);
    await waitFor(() => {
      const search = screen.getByTestId("location").textContent ?? "";
      expect(search).not.toContain("api_key_id=");
      expect(search).toContain("tab=sessions");
    });
  });

  it("renders sessions specific empty state", async () => {
    mockApi.state.emptySessions = true;
    renderPage("/usage?tab=sessions");

    expect(await screen.findByText("No sessions in this time range")).toBeTruthy();
    expect(screen.getByText(/Sessions only apply to new requests/)).toBeTruthy();
    expect(screen.queryByRole("table")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "View turns" }));
    await waitFor(() => {
      expect(screen.getByTestId("location").textContent).toContain("tab=logs");
    });
    await waitFor(() => {
      expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(true);
    });
  });

  it("expands a session and lazily loads its turns with session_key", async () => {
    renderPage(
      "/usage?tab=sessions&api_key_id=31&user_id=41&group_id=51&provider_model_id=11&service_model_id=21",
    );

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    // 不展开时不发轮次请求。
    expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(false);

    const firstRow = table.tBodies[0].rows[0] as HTMLElement;
    fireEvent.click(within(firstRow).getByRole("button", { name: "Expand" }));

    await waitFor(() => {
      expect(mockApi.calls.some((path) => path.startsWith("/admin/usage/turns?"))).toBe(true);
    });
    const turnsCalls = mockApi.calls.filter((path) => path.startsWith("/admin/usage/turns?"));
    expect(turnsCalls).toHaveLength(1);
    const params = new URL(turnsCalls[0], "http://localhost").searchParams;
    expect(params.get("session_key")).toBe("session-key-1");
    expect(params.get("page")).toBe("1");
    expect(params.get("page_size")).toBe("20");
    expect(params.get("start")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(params.get("end")).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    // 仅保留调用级模型筛选，省略会话级归属筛选。
    expect(params.get("provider_model_id")).toBe("11");
    expect(params.get("service_model_id")).toBe("21");
    expect(params.has("api_key_id")).toBe(false);
    expect(params.has("user_id")).toBe(false);
    expect(params.has("group_id")).toBe(false);
    await screen.findByTestId("session-expanded");
  });

  it("renders expanded turns and allows expanding calls", async () => {
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");

    await waitFor(() => {
      expect((within(expanded).getByRole("table") as HTMLTableElement).tBodies[0].rows).toHaveLength(2);
    });
    const turnsTable = within(expanded).getByRole("table") as HTMLTableElement;
    expect(within(turnsTable).getByRole("columnheader", { name: "Source" })).toBeTruthy();
    expect(within(turnsTable).getByRole("columnheader", { name: "Calls" })).toBeTruthy();
    expect(within(turnsTable).getByRole("columnheader", { name: "Model" })).toBeTruthy();
    expect(within(turnsTable).getByRole("columnheader", { name: "Status" })).toBeTruthy();
    expect(within(turnsTable).getByRole("columnheader", { name: "Cost (settlement)" })).toBeTruthy();

    const firstTurn = turnsTable.tBodies[0].rows[0] as HTMLElement;
    expect(within(firstTurn).getByText("Header")).toBeTruthy();
    expect(within(firstTurn).getByText("2 models")).toBeTruthy();
    expect(within(firstTurn).getByText("1 succeeded · 1 failed")).toBeTruthy();

    fireEvent.click(within(firstTurn).getByRole("button", { name: "Expand" }));
    await waitFor(() => {
      expect(within(expanded).getByText("Turn ID")).toBeTruthy();
    });
    expect(within(expanded).getByText("hdr-1")).toBeTruthy();
    const tables = within(expanded).getAllByRole("table");
    expect(tables).toHaveLength(2);
    const callsTable = tables[1] as HTMLTableElement;
    expect(callsTable.tBodies[0].rows).toHaveLength(2);
    expect(within(callsTable).getByText("Internal")).toBeTruthy();
    expect(within(callsTable).getByText("gpt-4o-mini")).toBeTruthy();
    const links = within(callsTable).getAllByRole("link", { name: "View request log" });
    expect(links).toHaveLength(1);
    expect(links[0].getAttribute("href")).toContain("/request-logs?request_log_id=req-log-1");
  });

  it("navigates turns inside an expanded session locally", async () => {
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");
    await waitFor(() => {
      expect(within(expanded).getByText(/21 · 1\/2/)).toBeTruthy();
    });

    fireEvent.click(within(expanded).getByRole("button", { name: "Next" }));
    await waitFor(() => {
      expect(
        mockApi.calls.some((path) => {
          if (!path.startsWith("/admin/usage/turns?")) return false;
          const params = new URL(path, "http://localhost").searchParams;
          return params.get("session_key") === "session-key-1" && params.get("page") === "2";
        }),
      ).toBe(true);
    });
    // 展开区翻页不写 URL 的会话列表 page。
    expect(screen.getByTestId("location").textContent).not.toContain("page=");
    await waitFor(() => {
      expect(within(expanded).getByText("Single")).toBeTruthy();
    });

    // 切到另一会话：同一时刻只展开一个会话，且轮次页码回到 1。
    const secondRow = screen.getAllByText("conv-shared")[0].closest("tr") as HTMLElement;
    fireEvent.click(within(secondRow).getByRole("button", { name: "Expand" }));
    await waitFor(() => {
      expect(screen.getAllByTestId("session-expanded")).toHaveLength(1);
    });
    await waitFor(() => {
      expect(
        mockApi.calls.some((path) => {
          if (!path.startsWith("/admin/usage/turns?")) return false;
          const params = new URL(path, "http://localhost").searchParams;
          return params.get("session_key") === "session-key-2" && params.get("page") === "1";
        }),
      ).toBe(true);
    });

    // 收起后重置：重新展开原会话时轮次页码回到 1。
    const expandedSecondRow = screen.getAllByText("conv-shared")[0].closest("tr") as HTMLElement;
    fireEvent.click(within(expandedSecondRow).getByRole("button", { name: "Collapse" }));
    await waitFor(() => {
      expect(screen.queryByTestId("session-expanded")).toBeNull();
    });
    const firstRow = screen.getByTitle(mockApi.longSessionId).closest("tr") as HTMLElement;
    fireEvent.click(within(firstRow).getByRole("button", { name: "Expand" }));
    const reExpanded = await screen.findByTestId("session-expanded");
    await waitFor(() => {
      expect(within(reExpanded).getByText(/21 · 1\/2/)).toBeTruthy();
    });
  });

  it("shows an error inside the expanded session turns and retries", async () => {
    mockApi.state.failSessionTurns = true;
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");
    const alert = await within(expanded).findByRole("alert");
    expect(alert.textContent).toContain("Could not load data");
    expect(alert.textContent).toContain("session turns failed");

    mockApi.state.failSessionTurns = false;
    fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => {
      const region = screen.getByTestId("session-expanded");
      expect(within(region).queryByRole("alert")).toBeNull();
      expect((within(region).getByRole("table") as HTMLTableElement).tBodies[0].rows).toHaveLength(2);
    });
  });

  it("shows the empty state when an expanded session has no turns", async () => {
    mockApi.state.emptySessionTurns = true;
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");
    await waitFor(() => {
      expect(within(expanded).getByText("No usage in this range")).toBeTruthy();
    });
    expect(within(expanded).queryByRole("table")).toBeNull();
    expect(within(expanded).queryByRole("button", { name: "Next" })).toBeNull();
  });

  it("shows a loading indicator while the expanded session turns are pending", async () => {
    mockApi.state.pendingSessionTurns = true;
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");
    const status = await within(expanded).findByRole("status");
    expect(status.textContent).toBe("Loading…");
    expect(within(expanded).queryByRole("table")).toBeNull();
    expect(within(expanded).queryByRole("alert")).toBeNull();
  });

  const lastChart = () => rechartsProps.charts[rechartsProps.charts.length - 1];
  const lastLine = () => rechartsProps.lines[rechartsProps.lines.length - 1];
  const lastAxis = () => rechartsProps.axes[rechartsProps.axes.length - 1];
  const lastTooltip = () => rechartsProps.tooltips[rechartsProps.tooltips.length - 1];
  const trendGroup = () => screen.getByRole("group", { name: "Daily trend" });
  const chartPoints = () => lastChart().data as Array<{ date: string; value: number | null; exact: string }>;

  it("renders one monotone themed line with a compact currency axis and exact tooltip value", async () => {
    renderPage();

    expect(await screen.findByTestId("usage-trend-chart")).toBeTruthy();
    const buttons = within(trendGroup()).getAllByRole("button");
    expect(buttons.map((button) => button.textContent)).toEqual([
      "Cost (settlement)",
      "Requests",
      "Accounted success rate",
      "Cache read ratio",
    ]);
    expect(buttons.map((button) => button.getAttribute("aria-pressed"))).toEqual([
      "true",
      "false",
      "false",
      "false",
    ]);

    expect(chartPoints()).toEqual([
      { date: "2026-12-20", value: 2, exact: "¥2.00" },
      { date: "2026-12-21", value: 2, exact: "¥2.00" },
    ]);
    expect(rechartsProps.lines).toHaveLength(1);
    const line = lastLine();
    expect(line.dataKey).toBe("value");
    expect(line.name).toBe("Cost (settlement)");
    expect(line.type).toBe("monotone");
    expect(line.strokeWidth).toBe(2.5);
    expect(line.dot).toBe(false);
    expect(line.activeDot).toEqual({ r: 4, strokeWidth: 0 });
    expect(String(line.stroke)).not.toContain("var(");
    expect((line.style as { stroke?: string }).stroke).toBe("rgb(var(--chart-requests))");

    const yAxis = lastAxis();
    expect(yAxis.tickLine).toBe(false);
    expect(yAxis.axisLine).toBe(false);
    expect((yAxis.tick as { style?: { fill?: string } }).style?.fill).toBe("rgb(var(--slate-500))");
    expect((yAxis.tickFormatter as (value: number) => string)(1234)).toBe("¥1.2K");

    const grid = rechartsProps.grids[rechartsProps.grids.length - 1];
    expect(grid.strokeDasharray).toBe("3 3");
    expect(grid.vertical).toBe(false);
    expect((grid.style as { stroke?: string }).stroke).toBe("rgb(var(--chart-grid))");

    expect(rechartsProps.legends.length).toBeGreaterThan(0);
    expect(lastTooltip().contentStyle).toEqual({
      backgroundColor: "rgb(var(--surface-overlay))",
      borderColor: "rgb(var(--border))",
      color: "rgb(var(--slate-700))",
    });
    expect(
      (lastTooltip().formatter as (...args: unknown[]) => string)(2, "Cost (settlement)", {
        payload: { exact: "¥2.00" },
      }),
    ).toBe("¥2.00");
    // 曲线下方不再渲染按日明细表。
    expect(screen.queryByRole("table")).toBeNull();
  });

  it("switches the four metrics, each with one line and its own axis format", async () => {
    renderPage();
    await screen.findByTestId("usage-trend-chart");

    const cases = [
      { label: "Requests", values: [4, 6], exacts: ["4", "6"], tick: 1234, tickText: "1.2K" },
      {
        label: "Accounted success rate",
        values: [75, (5 * 100) / 6],
        exacts: ["75%", "83.3%"],
        tick: 25,
        tickText: "25%",
      },
      { label: "Cache read ratio", values: [20, 30], exacts: ["20%", "30%"], tick: 25, tickText: "25%" },
      { label: "Cost (settlement)", values: [2, 2], exacts: ["¥2.00", "¥2.00"], tick: 1234, tickText: "¥1.2K" },
    ];
    for (const item of cases) {
      fireEvent.click(within(trendGroup()).getByRole("button", { name: item.label }));
      expect(within(trendGroup()).getByRole("button", { name: item.label }).getAttribute("aria-pressed")).toBe("true");
      expect(chartPoints().map((point) => point.value)).toEqual(item.values);
      expect(chartPoints().map((point) => point.exact)).toEqual(item.exacts);
      expect(lastLine().name).toBe(item.label);
      expect(lastLine().dataKey).toBe("value");
      expect((lastAxis().tickFormatter as (value: number) => string)(item.tick)).toBe(item.tickText);
      expect(
        (lastTooltip().formatter as (...args: unknown[]) => string)(item.values[0], item.label, {
          payload: { exact: item.exacts[0] },
        }),
      ).toBe(item.exacts[0]);
    }
    expect(rechartsProps.charts.length).toBe(cases.length + 1);
  });

  it("sorts daily rows by date ascending", async () => {
    mockApi.state.dateRows = [
      { date: "2026-12-22", request_count: 6, cost_platform_nanos: "1000000000", prompt_tokens: 100, prompt_cache_read_tokens: 30 },
      { date: "2026-12-20", request_count: 4, cost_platform_nanos: "2000000000", prompt_tokens: 100, prompt_cache_read_tokens: 20 },
    ];
    renderPage();

    await screen.findByTestId("usage-trend-chart");
    expect(chartPoints().map((point) => point.date)).toEqual(["2026-12-20", "2026-12-22"]);
    expect(chartPoints().map((point) => point.value)).toEqual([2, 1]);
  });

  it("shows a dot when only one day has data", async () => {
    mockApi.state.dateRows = [
      { date: "2026-12-20", request_count: 4, cost_platform_nanos: "2000000000", prompt_tokens: 500, prompt_cache_read_tokens: 100 },
    ];
    renderPage();

    await screen.findByTestId("usage-trend-chart");
    expect(chartPoints()).toHaveLength(1);
    expect(lastLine().dot).toEqual({ r: 3, strokeWidth: 0 });
  });

  it("leaves null ratios as gaps and keeps isolated points visible", async () => {
    mockApi.state.dateRows = [
      { date: "2026-12-20", request_count: 4, cost_platform_nanos: "2000000000", prompt_tokens: 500, prompt_cache_read_tokens: 100 },
      { date: "2026-12-21", request_count: 2, cost_platform_nanos: "0", prompt_tokens: 0, prompt_cache_read_tokens: 0 },
      { date: "2026-12-22", request_count: 6, cost_platform_nanos: "1000000000", prompt_tokens: 500, prompt_cache_read_tokens: 150 },
    ];
    renderPage();
    await screen.findByTestId("usage-trend-chart");

    fireEvent.click(within(trendGroup()).getByRole("button", { name: "Cache read ratio" }));
    expect(chartPoints().map((point) => point.value)).toEqual([20, null, 30]);
    expect(chartPoints().map((point) => point.exact)).toEqual(["20%", "—", "30%"]);
    expect(lastLine().connectNulls).toBeUndefined();
    expect(lastLine().dot).toEqual({ r: 3, strokeWidth: 0 });
  });

  it("keeps the loading state while daily rows are pending", async () => {
    mockApi.state.pendingDate = true;
    renderPage();

    const status = await screen.findByRole("status");
    expect(status.textContent).toBe("Loading…");
    expect(screen.queryByTestId("usage-trend-chart")).toBeNull();
  });

  it("keeps the error/retry state for the daily trend query", async () => {
    mockApi.state.failDate = true;
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Could not load data");
    expect(alert.textContent).toContain("date usage failed");
    expect(screen.queryByTestId("usage-trend-chart")).toBeNull();

    mockApi.state.failDate = false;
    fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByTestId("usage-trend-chart")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("keeps the existing empty copy when there are no daily rows", async () => {
    mockApi.state.dateRows = [];
    renderPage();

    expect(await screen.findByText("No usage in this range")).toBeTruthy();
    expect(screen.queryByTestId("usage-trend-chart")).toBeNull();
  });

  it("shows session ownership, full session id and times in the expanded area", async () => {
    renderPage("/usage?tab=sessions");

    const table = (await screen.findByRole("table")) as HTMLTableElement;
    await waitFor(() => {
      expect(table.tBodies[0].rows).toHaveLength(3);
    });
    fireEvent.click(within(table.tBodies[0].rows[0] as HTMLElement).getByRole("button", { name: "Expand" }));
    const expanded = await screen.findByTestId("session-expanded");

    expect(within(expanded).getByText("Session ID")).toBeTruthy();
    expect(within(expanded).getByText(mockApi.longSessionId)).toBeTruthy();
    expect(within(expanded).getByText("key-a (#31)")).toBeTruthy();
    expect(within(expanded).getByText("alice (#41)")).toBeTruthy();
    expect(within(expanded).getByText("team-a (#51)")).toBeTruthy();
    expect(within(expanded).getByText(formatDateTime("2026-12-21T09:00:00Z"))).toBeTruthy();
    expect(within(expanded).getByText(formatDateTime("2026-12-21T10:05:00Z"))).toBeTruthy();

    // 会话行固定单行高度样式，展开后仍沿用。
    const sessionRows = Array.from(table.tBodies[0].rows).filter((tr) => !tr.querySelector("td[colspan]"));
    expect(sessionRows).toHaveLength(3);
    sessionRows.forEach((row) => {
      Array.from(row.querySelectorAll("td")).forEach((cell) => {
        expect(cell.className).toContain("h-10");
        expect(cell.className).toContain("whitespace-nowrap");
      });
    });
  });
});
