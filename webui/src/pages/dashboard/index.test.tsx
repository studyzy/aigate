const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { DashboardPage } from "./index";

vi.mock("recharts", () => ({
  ResponsiveContainer: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  LineChart: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  CartesianGrid: () => null,
  Tooltip: () => null,
  Legend: () => null,
  XAxis: () => null,
  YAxis: () => null,
  Line: () => null,
}));

const row = (overrides: Record<string, unknown>) => ({
  prompt_tokens: 0,
  completion_tokens: 0,
  total_tokens: 0,
  prompt_cache_read_tokens: 0,
  prompt_cache_write_tokens: 0,
  request_count: 1,
  cost_vendor_nanos: "0",
  cost_platform_nanos: "0",
  ...overrides,
});

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path.startsWith("/admin/usage/summary?group_by=date")) {
      return Promise.resolve({
        group_by: "date",
        platform_currency: "CNY",
        total_cost_platform_nanos: "2230681230",
        rows: [row({ date: "2026-12-21", request_count: 10, total_tokens: 1000 })],
      });
    }
    if (path.startsWith("/admin/usage/summary?group_by=model")) {
      return Promise.resolve({
        rows: [
          row({ provider_model_id: 11, service_model_id: 21, total_tokens: 500 }),
          row({ provider_model_id: 12, service_model_id: 21, total_tokens: 300 }),
          row({ provider_model_id: 13, service_model_id: 22, total_tokens: 200 }),
          row({ provider_model_id: 99, service_model_id: 0, total_tokens: 100 }),
        ],
      });
    }
    if (path.startsWith("/admin/usage/summary?group_by=user")) {
      return Promise.resolve({
        rows: [
          row({ user_id: 41, total_tokens: 800 }),
          row({ user_id: 99, total_tokens: 100 }),
          row({ user_id: 55, total_tokens: 950 }),
        ],
      });
    }
    if (path === "/admin/provider-models") {
      return Promise.resolve({
        models: [
          { id: 11, provider: "openai", model_id: "gpt-4o", model_name: "Mock A", currency: "CNY" },
          { id: 12, provider: "anthropic", model_id: "claude-sonnet-4", model_name: "Mock A", currency: "CNY" },
          { id: 13, provider: "deepseek", model_id: "deepseek-chat", model_name: "Mock B", currency: "CNY" },
        ],
      });
    }
    if (path.startsWith("/admin/usage/dashboard?") && path.includes("group_by=agent")) {
      return Promise.resolve({
        rows: [
          row({ agent: "codex", total_tokens: 420 }),
          row({ agent: "codebuddy-code", total_tokens: 120 }),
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
      return Promise.resolve({ keys: [{ id: 1, name: "key-a" }] });
    }
    if (path === "/admin/users") {
      return Promise.resolve({ users: [{ id: 41, username: "admin" }] });
    }
    if (path === "/admin/projects") {
      return Promise.resolve({ projects: [{ id: 55, name: "Gamma" }] });
    }
    return Promise.resolve({});
  }),
}));

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <DashboardPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("DashboardPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
  });

  it("formats spend compactly and disambiguates duplicate model names", async () => {
    const { container } = renderPage();

    expect((await screen.findByTestId("dashboard-cost")).textContent).toBe("¥2.2307");
    expect(screen.getByText("Service A (#11:21)")).toBeTruthy();
    expect(screen.getByText("Service A (#12:21)")).toBeTruthy();
    expect(screen.getByText("Service B")).toBeTruthy();
    expect(screen.getByText("Model #99")).toBeTruthy();
    expect(screen.getByText("User #99")).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="openai"]')).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="claude"]')).toBeTruthy();
  });

  it("shows top agents with their brand icons", async () => {
    const { container } = renderPage();

    expect(await screen.findByText("Top agents")).toBeTruthy();
    expect(screen.getByText("codex")).toBeTruthy();
    expect(screen.getByText("codebuddy-code")).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="codex"]')).toBeTruthy();
    expect(container.querySelector('[data-brand-icon="codebuddy"]')).toBeTruthy();
  });

  it("adds a projects KPI and top projects card while keeping projects out of top users", async () => {
    renderPage();

    expect((await screen.findByTestId("dashboard-cost")).textContent).toBe("¥2.2307");
    expect(screen.getByText("Projects")).toBeTruthy();
    expect(screen.getByText("Top projects")).toBeTruthy();
    expect(screen.getByText("Gamma")).toBeTruthy();

    const topUsers = screen.getByText("Top users").closest("div") as HTMLElement;
    expect(within(topUsers).queryByText("Gamma")).toBeNull();
    expect(within(topUsers).getByText("admin")).toBeTruthy();
    expect(within(topUsers).getByText("User #99")).toBeTruthy();
  });
});
