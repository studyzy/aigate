// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { MeContext } from "@/components/MeContext";
import { setLang, translate } from "@/i18n";
import { api } from "@/lib/api";
import { ApiError } from "@/lib/errors";
import { formatDate, formatDateTime } from "@/lib/format";

import { KeySummaryPage } from "./SummaryPage";

const ADMIN_ME = { id: 1, username: "admin", role: "admin" as const, group_id: 0, group_name: "" };

const FIX = vi.hoisted(() => {
  const key = {
    id: 7,
    name: "key-a",
    user_id: 42,
    group_id: 3,
    proxy_token_prefix: "sk-abc",
    max_tokens: 0,
    token_quota_rules: '[{"mode":"month","limit":500000}]',
    rpm_limit: 12,
    tpm_limit: 345,
    max_parallel_requests: 6,
    model_rpm_limit: {},
    model_tpm_limit: {},
    enabled: true,
    expires_at: "2026-12-31T00:00:00Z",
    expired_at: "2026-11-01T00:00:00Z",
    created_at: "2026-01-02T03:04:00Z",
    updated_at: "2026-01-03T00:00:00Z",
    bindings: [
      { service_model_id: 2, name: "e2e-chat", name_key: "", display_name: "", description: "", enabled: true,
        context_window: 0, max_output_tokens: 0, supports_image: false, effort_levels: "" },
      { service_model_id: 4, name: "e2e-vision", name_key: "", display_name: "", description: "", enabled: true,
        context_window: 0, max_output_tokens: 0, supports_image: false, effort_levels: "" },
    ],
    mcp_servers: [{ server_id: 1, allowed_tools: [] }],
    agents: [{ agent_id: 2 }],
    // 详情接口本不返回明文；页面即使收到也不得展示。
    token: "sk-ag-plain-secret-xyz",
  };
  const state: { error: unknown } = { error: null };
  return { key, state };
});

// 只替身网络边界：页面仍走真实的 useQuery / 配额区 / 消费区 / i18n。
vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: RequestInit) => {
    if (init?.method === "PUT") return Promise.resolve({});
    if (path === "/admin/keys/7") {
      return FIX.state.error ? Promise.reject(FIX.state.error) : Promise.resolve(FIX.key);
    }
    if (path === "/admin/keys") return Promise.resolve({ keys: [] });
    if (path === "/admin/users") {
      return Promise.resolve({ users: [{ id: 42, username: "alice", token_quota_rules: '[{"mode":"month","limit":900000}]', group_id: 3 }] });
    }
    if (path === "/admin/projects") return Promise.resolve({ projects: [] });
    if (path === "/admin/user-groups") {
      return Promise.resolve({ user_groups: [{ id: 3, name: "team-a", token_quota_rules: "" }] });
    }
    if (path === "/admin/settings") return Promise.resolve({ platform_currency: "USD", default_token_quota_rules: "[]" });
    if (path === "/admin/usage/budgets") return Promise.resolve({ global: [], groups: [], users: [], keys: [] });
    if (path.startsWith("/api/user/quota")) return Promise.resolve({ user_id: 42, usages: [] });
    if (path.startsWith("/admin/usage/summary")) {
      return Promise.resolve({ group_by: "date", rows: [], total_cost_platform_nanos: "0", platform_currency: "USD" });
    }
    if (path === "/admin/provider-models") return Promise.resolve({ models: [] });
    if (path === "/admin/service-models") return Promise.resolve({ service_models: [] });
    return Promise.resolve({});
  }),
}));

function LocationProbe() {
  const { pathname, search } = useLocation();
  return <div data-testid="location">{pathname + search}</div>;
}

function renderPage(
  role: "admin" | "group_admin" = "admin",
  entry = "/keys/7",
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
) {
  return {
    ...render(
      <QueryClientProvider client={client}>
        <MeContext.Provider value={{ ...ADMIN_ME, role }}>
          <MemoryRouter initialEntries={[entry]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
            <Routes>
              <Route path="keys/:keyId" element={<KeySummaryPage />} />
            </Routes>
            <LocationProbe />
          </MemoryRouter>
        </MeContext.Provider>
      </QueryClientProvider>,
    ),
    client,
  };
}

function paths(): string[] {
  return vi.mocked(api).mock.calls.map(([path]) => String(path));
}

function adminOnlyPaths(): string[] {
  return paths().filter(
    (path) =>
      path.startsWith("/admin/usage/budgets") ||
      path.startsWith("/api/user/quota") ||
      path.startsWith("/admin/usage/summary") ||
      path === "/admin/settings",
  );
}

function usagePaths(): string[] {
  return paths().filter((path) => path.startsWith("/admin/usage/summary"));
}

function keyDetailCalls(): number {
  return vi.mocked(api).mock.calls.filter(([path, init]) => path === "/admin/keys/7" && !init?.method).length;
}

describe("KeySummaryPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    FIX.state.error = null;
  });

  it("shows the identity area without the plain token", async () => {
    renderPage();

    expect(await screen.findByRole("heading", { name: "key-a" })).toBeTruthy();
    expect(screen.getByText("sk-abc…")).toBeTruthy();
    expect(screen.getByText("Enabled")).toBeTruthy();
    expect(await screen.findByText("User: alice")).toBeTruthy();
    expect(await screen.findByText("Group: team-a")).toBeTruthy();
    expect(screen.getByText("Created: " + formatDate(FIX.key.created_at))).toBeTruthy();
    expect(screen.getByText("Expires at: " + formatDateTime(FIX.key.expires_at))).toBeTruthy();
    expect(screen.getByText("Expired: " + formatDateTime(FIX.key.expired_at))).toBeTruthy();
    const stats = screen.getByTestId("key-identity-stats");
    expect(within(stats).getByText("RPM: 12")).toBeTruthy();
    expect(within(stats).getByText("TPM: 345")).toBeTruthy();
    expect(within(stats).getByText("Concurrency: 6")).toBeTruthy();
    expect(within(stats).getByText("Model bindings: 2")).toBeTruthy();
    expect(within(stats).getByText("MCP servers: 1")).toBeTruthy();
    expect(within(stats).getByText("Agents: 1")).toBeTruthy();
    expect(screen.queryByText(/sk-ag-plain-secret-xyz/)).toBeNull();
  });

  it("shows not-found for an invalid id and for a 404 without admin-only requests", async () => {
    const invalid = renderPage("admin", "/keys/abc");
    expect(await screen.findByRole("heading", { name: "Key not found" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /Back to keys/ }).getAttribute("href")).toBe("/keys");
    expect(paths()).toEqual([]);
    invalid.unmount();

    FIX.state.error = new ApiError("key missing", 404);
    renderPage();
    expect(await screen.findByRole("heading", { name: "Key not found" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /Back to keys/ }).getAttribute("href")).toBe("/keys");
    expect(paths()).toEqual(["/admin/keys/7"]);
    expect(adminOnlyPaths()).toEqual([]);
  });

  it("does not render a previous identity's cached key when the current identity gets a 404", async () => {
    FIX.state.error = new ApiError("key not found", 404);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["key", 7], { ...FIX.key, name: "stale-admin-key", proxy_token_prefix: "sk-stale" });
    renderPage("admin", "/keys/7", client);

    // 首帧就不能出现上一身份的密钥名、前缀与限流数字。
    expect(screen.queryByRole("heading", { name: "stale-admin-key" })).toBeNull();
    expect(screen.queryByText("sk-stale…")).toBeNull();
    expect(screen.queryByTestId("key-identity-stats")).toBeNull();
    expect(adminOnlyPaths()).toEqual([]);

    expect(await screen.findByRole("heading", { name: "Key not found" })).toBeTruthy();
    expect(screen.queryByText("sk-stale…")).toBeNull();
    expect(screen.queryByTestId("key-identity-stats")).toBeNull();
    expect(keyDetailCalls()).toBe(1);
    expect(client.getQueryData(["key", 7])).toBeUndefined();
    expect(adminOnlyPaths()).toEqual([]);
  });

  it("shows only the identity area and an admin-only hint to group admins", async () => {
    renderPage("group_admin");

    expect(await screen.findByRole("heading", { name: "key-a" })).toBeTruthy();
    expect(await screen.findByText("User: alice")).toBeTruthy();
    expect(await screen.findByText("Group: team-a")).toBeTruthy();
    expect(screen.getByText(translate("en", "key.summary.adminOnly"))).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Edit quota" })).toBeNull();
    expect(screen.queryByText(translate("en", "user.summary.consumption"))).toBeNull();
    expect(screen.queryByRole("tab")).toBeNull();
    expect(adminOnlyPaths()).toEqual([]);
    expect(paths()).not.toContain("/admin/provider-models");
    expect(paths()).not.toContain("/admin/service-models");
    expect(paths()).not.toContain("/admin/keys");
    expect(paths()).toContain("/admin/users");
    expect(paths()).toContain("/admin/projects");
    expect(paths()).toContain("/admin/user-groups");
  });

  it("uses the key owner and api key id for admin-only quota and usage queries", async () => {
    renderPage();

    await waitFor(() => expect(paths()).toContain("/api/user/quota?user_id=42"));
    expect(paths()).not.toContain("/api/user/quota?user_id=7");
    expect(paths()).toContain("/admin/settings");
    expect(usagePaths().length).toBeGreaterThan(0);
    for (const path of usagePaths()) {
      const params = new URLSearchParams(path.split("?")[1]);
      expect(params.get("api_key_id")).toBe("7");
      expect(params.get("group_by")).not.toBe("key");
    }
    expect(screen.queryByRole("tab", { name: "By key" })).toBeNull();
    expect(paths()).not.toContain("/admin/keys");

    // 配额抽屉失效的 ["key", 7] 必须命中本页详情查询并重取。
    expect(keyDetailCalls()).toBe(1);
    fireEvent.click(await screen.findByRole("button", { name: "Edit quota" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(keyDetailCalls()).toBe(2));
  });

  it("shows a retryable error for a 500 and keeps the URL range after retry", async () => {
    FIX.state.error = new ApiError("network error", 500);
    renderPage("admin", "/keys/7?start=2026-01-01&end=2026-01-07&tab=key");

    const alert = await screen.findByRole("alert");
    expect(within(alert).getByText("network error")).toBeTruthy();
    expect(usagePaths()).toEqual([]);

    FIX.state.error = null;
    fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(usagePaths().length).toBeGreaterThan(0));
    for (const path of usagePaths()) {
      const params = new URLSearchParams(path.split("?")[1]);
      expect(params.get("start")).toBe("2026-01-01");
      expect(params.get("end")).toBe("2026-01-07");
      expect(params.get("api_key_id")).toBe("7");
      expect(params.get("group_by")).not.toBe("key");
    }
    expect(screen.getByRole("tab", { name: "By model" }).getAttribute("aria-selected")).toBe("true");
    expect((screen.getByLabelText("Start date") as HTMLInputElement).value).toBe("2026-01-01");
    expect((screen.getByLabelText("End date") as HTMLInputElement).value).toBe("2026-01-07");
    await waitFor(() => expect(screen.getByTestId("location").textContent).not.toContain("tab=key"));
    const cleaned = new URLSearchParams(screen.getByTestId("location").textContent?.split("?")[1] ?? "");
    expect(cleaned.get("tab")).toBe("model");
    expect(cleaned.get("start")).toBe("2026-01-01");
    expect(cleaned.get("end")).toBe("2026-01-07");
  });
});
