// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { AgentIconsContext, AgentIconsProvider } from "@/lib/agentIcons";

import { MyUsagePage } from "./usage";

const usageData = vi.hoisted(() => ({
  summary: {
    group_by: "date",
    rows: [
      {
        date: "2026-12-24",
        prompt_tokens: 100,
        completion_tokens: 50,
        total_tokens: 150,
        prompt_cache_read_tokens: 0,
        prompt_cache_write_tokens: 0,
        request_count: 2,
        cost_vendor_nanos: "0",
        cost_platform_nanos: "1500000000",
      },
    ],
    total_cost_platform_nanos: "1500000000",
    platform_currency: "CNY",
  },
  logs: {
    logs: [
      {
        id: 9,
        api_key_id: 3,
        user_id: 1,
        group_id: 0,
        service_model_id: 1,
        service_model_name: "gpt-5-mini",
        agent: "codex",
        prompt_tokens: 100,
        completion_tokens: 50,
        total_tokens: 150,
        prompt_cache_read_tokens: 0,
        prompt_cache_write_tokens: 0,
        status_code: 200,
        latency: 120,
        currency: "CNY",
        cost_platform_nanos: "1500000000",
        created_at: "2026-12-24T08:00:00Z",
      },
      {
        id: 10,
        api_key_id: 3,
        user_id: 1,
        group_id: 0,
        service_model_id: 2,
        service_model_name: "",
        agent: "",
        prompt_tokens: 10,
        completion_tokens: 5,
        total_tokens: 15,
        prompt_cache_read_tokens: 0,
        prompt_cache_write_tokens: 0,
        status_code: 500,
        latency: 50,
        currency: "CNY",
        cost_platform_nanos: "500000000",
        created_at: "2026-12-25T08:00:00Z",
      },
    ],
    total: 1,
    page: 1,
    page_size: 20,
  },
  profiles: [] as Array<{ name: string; icon: string }>,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    const { pathname } = new URL(path, "http://localhost");
    if (pathname === "/api/user/usage/summary") return Promise.resolve(usageData.summary);
    if (pathname === "/api/user/usage/logs") return Promise.resolve(usageData.logs);
    if (pathname === "/api/user/agent-icons") return Promise.resolve({ profiles: usageData.profiles });
    return Promise.resolve({});
  }),
}));

function renderPage(
  projectId?: number,
  options?: { customIcons?: Record<string, string>; iconsProvider?: boolean },
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = <MyUsagePage projectId={projectId} />;
  return render(
    <QueryClientProvider client={client}>
      {options?.iconsProvider ? (
        <AgentIconsProvider>{page}</AgentIconsProvider>
      ) : options?.customIcons ? (
        <AgentIconsContext.Provider value={options.customIcons}>{page}</AgentIconsContext.Provider>
      ) : (
        page
      )}
    </QueryClientProvider>,
  );
}

describe("MyUsagePage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    usageData.profiles = [];
    vi.mocked(api).mockClear();
  });

  it("renders daily usage and request logs using only personal APIs", async () => {
    renderPage();

    expect(await screen.findByText("2026-12-24")).toBeTruthy();
    expect(await screen.findByText("gpt-5-mini")).toBeTruthy();
    expect(await screen.findByText("codex")).toBeTruthy();
    expect(await screen.findByText("Unrecognized agent")).toBeTruthy();
    expect(await screen.findByText("#2")).toBeTruthy();
    expect(screen.getByText("2")).toBeTruthy();
    expect(screen.queryByText(/openai/i)).toBeNull();
    expect(screen.queryByText(/provider/i)).toBeNull();

    const paths = vi.mocked(api).mock.calls.map(([path]) => String(path));
    expect(paths).toContain("/api/user/usage/summary?group_by=date");
    expect(paths).toContain("/api/user/usage/logs?page=1&page_size=20");
    for (const path of paths) {
      expect(path.startsWith("/api/user/")).toBe(true);
    }
  });

  it("adds project_id to usage requests when projectId is set", async () => {
    renderPage(7);

    expect(await screen.findByText("2026-12-24")).toBeTruthy();
    expect(await screen.findByText("gpt-5-mini")).toBeTruthy();
    expect(await screen.findByText("codex")).toBeTruthy();
    const paths = vi.mocked(api).mock.calls.map(([path]) => String(path));
    expect(paths).toContain("/api/user/usage/summary?group_by=date&project_id=7");
    expect(paths).toContain("/api/user/usage/logs?page=1&page_size=20&project_id=7");
  });

  it("renders agent icons on log agent cells and keeps unknown agent icon-free", async () => {
    renderPage(undefined, { customIcons: { codex: "builtin:pi" } });
    const codexCell = (await screen.findByText("codex")).closest("td") as HTMLElement;
    const unknownCell = (await screen.findByText("Unrecognized agent")).closest("td") as HTMLElement;

    expect(codexCell.querySelector('img[data-brand-icon="pi"]')).not.toBeNull();
    expect(unknownCell.querySelector("img[data-brand-icon]")).toBeNull();
  });

  it("loads custom icons through AgentIconsProvider for matching agent rows", async () => {
    usageData.profiles = [{ name: "openclaw", icon: "builtin:pi" }];
    const originalLogs = usageData.logs.logs;
    usageData.logs.logs = [
      { ...originalLogs[0], agent: "openclaw" },
      originalLogs[1],
    ];
    try {
      renderPage(undefined, { iconsProvider: true });
      const cell = (await screen.findByText("openclaw")).closest("td") as HTMLElement;
      await waitFor(() => expect(cell.querySelector('img[data-brand-icon="pi"]')).not.toBeNull());
      const unknownCell = (await screen.findByText("Unrecognized agent")).closest("td") as HTMLElement;
      expect(unknownCell.querySelector("img[data-brand-icon]")).toBeNull();
    } finally {
      usageData.logs.logs = originalLogs;
    }
  });
});
