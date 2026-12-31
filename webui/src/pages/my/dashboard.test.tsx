// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

const apiState = vi.hoisted(() => ({
  usages: [] as Array<Record<string, unknown>>,
  failPaths: [] as string[],
  summaryEmpty: false,
  agentRowsOverride: null as Array<Record<string, unknown>> | null,
  agentIconsProfiles: [] as Array<{ name: string; icon: string }>,
}));

const rechartsState = vi.hoisted(() => ({
  bars: [] as Array<Record<string, unknown>>,
  barCharts: [] as Array<{ data?: unknown }>,
}));

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { AgentIconsContext, AgentIconsProvider } from "@/lib/agentIcons";

import { MyDashboardPage } from "./dashboard";

vi.mock("@/lib/api", () => {
  const agentRows = () => [
    {
      agent: "codex",
      request_count: 1,
      prompt_tokens: 100,
      completion_tokens: 50,
      total_tokens: 150,
      cost_platform_nanos: "3000000000",
    },
    {
      agent: "",
      request_count: 3,
      prompt_tokens: 20,
      completion_tokens: 10,
      total_tokens: 30,
      cost_platform_nanos: "2000000000",
    },
    {
      agent: "claude",
      request_count: 5,
      prompt_tokens: 10,
      completion_tokens: 5,
      total_tokens: 15,
      cost_platform_nanos: "1000000000",
    },
  ];
  const keyRows = () => [
    {
      api_key_id: 7,
      request_count: 2,
      prompt_tokens: 10,
      completion_tokens: 5,
      total_tokens: 15,
      cost_platform_nanos: "1500000000",
    },
    {
      api_key_id: 99,
      request_count: 1,
      prompt_tokens: 4,
      completion_tokens: 2,
      total_tokens: 6,
      cost_platform_nanos: "500000000",
    },
  ];
  const modelRows = () => [
    {
      service_model_id: 1,
      service_model_name: "board-m1",
      request_count: 4,
      prompt_tokens: 40,
      completion_tokens: 20,
      total_tokens: 60,
      cost_platform_nanos: "4000000000",
    },
    {
      service_model_id: 42,
      service_model_name: "",
      request_count: 2,
      prompt_tokens: 20,
      completion_tokens: 10,
      total_tokens: 30,
      cost_platform_nanos: "2000000000",
    },
    {
      service_model_id: 0,
      service_model_name: "",
      request_count: 1,
      prompt_tokens: 10,
      completion_tokens: 5,
      total_tokens: 15,
      cost_platform_nanos: "1000000000",
    },
  ];
  const workDirRows = () => [
    {
      work_dir: "/data/workspace",
      request_count: 5,
      prompt_tokens: 100,
      completion_tokens: 50,
      total_tokens: 150,
      cost_platform_nanos: "1000000000",
    },
    {
      work_dir: "",
      request_count: 2,
      prompt_tokens: 50,
      completion_tokens: 25,
      total_tokens: 75,
      cost_platform_nanos: "2500000000",
    },
  ];
  const totals = (rows: Array<Record<string, unknown>>) => {
    let request_count = 0;
    let prompt_tokens = 0;
    let completion_tokens = 0;
    let total_tokens = 0;
    let cost = 0n;
    for (const row of rows) {
      request_count += Number(row.request_count);
      prompt_tokens += Number(row.prompt_tokens);
      completion_tokens += Number(row.completion_tokens);
      total_tokens += Number(row.total_tokens);
      cost += BigInt(String(row.cost_platform_nanos));
    }
    return {
      request_count,
      prompt_tokens,
      completion_tokens,
      total_tokens,
      cost_platform_nanos: cost.toString(),
    };
  };
  const dailyRows = (start: string, end: string) => {
    const rows: Array<Record<string, unknown>> = [];
    if (!start || !end) return rows;
    const endDate = new Date(end + "T00:00:00Z");
    for (
      let date = new Date(start + "T00:00:00Z"), index = 0;
      date.getTime() <= endDate.getTime();
      date = new Date(date.getTime() + 86_400_000), index += 1
    ) {
      rows.push({
        date: date.toISOString().slice(0, 10),
        prompt_tokens: (index + 1) * 60,
        completion_tokens: (index + 1) * 40,
        total_tokens: (index + 1) * 100,
        prompt_cache_read_tokens: 0,
        prompt_cache_write_tokens: 0,
        request_count: 1,
        cost_vendor_nanos: "0",
        cost_platform_nanos: "1000000000",
      });
    }
    return rows;
  };
  return {
    api: vi.fn((path: string) => {
      const url = new URL(path, "http://localhost");
      if (apiState.failPaths.includes(url.pathname)) {
        return Promise.reject(new Error("dashboard request failed"));
      }
      if (url.pathname === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: apiState.agentIconsProfiles });
      }
      if (url.pathname === "/api/user/usage/dashboard") {
        const groupBy = url.searchParams.get("group_by") ?? "";
        const rows =
          groupBy === "agent"
            ? (apiState.agentRowsOverride ?? agentRows())
            : groupBy === "key"
              ? keyRows()
              : groupBy === "work_dir"
                ? workDirRows()
                : modelRows();
        return Promise.resolve({
          group_by: groupBy,
          platform_currency: "USD",
          rows,
          totals: totals(rows),
        });
      }
      if (url.pathname === "/api/user/usage/summary") {
        const start = url.searchParams.get("start") ?? "";
        const end = url.searchParams.get("end") ?? "";
        return Promise.resolve({
          group_by: "date",
          rows: apiState.summaryEmpty ? [] : dailyRows(start, end),
          total_cost_platform_nanos: "0",
          platform_currency: "USD",
        });
      }
      if (url.pathname === "/api/user/usage/logs") {
        const page = Number(url.searchParams.get("page") ?? "1");
        const pageSize = Number(url.searchParams.get("page_size") ?? "25");
        return Promise.resolve({
          logs: [
            {
              id: page * 1000 + 1,
              api_key_id: 8,
              user_id: 1,
              group_id: 0,
              service_model_id: 1,
              service_model_name: "log-model",
              agent: "cursor",
              prompt_tokens: 100,
              completion_tokens: 50,
              total_tokens: 150,
              prompt_cache_read_tokens: 0,
              prompt_cache_write_tokens: 0,
              status_code: 200,
              latency: 120,
              currency: "USD",
              cost_platform_nanos: "1500000000",
              created_at: "2026-12-24T08:00:00Z",
            },
          ],
          total: 60,
          page,
          page_size: pageSize,
        });
      }
      if (url.pathname === "/api/user/quota") {
        return Promise.resolve({ user_id: 1, usages: apiState.usages });
      }
      if (url.pathname === "/api/user/keys") {
        return Promise.resolve({
          keys: [
            { id: 7, name: "laptop" },
            { id: 8, name: "ci" },
          ],
        });
      }
      return Promise.resolve({});
    }),
  };
});

vi.mock("recharts", () => ({
  ResponsiveContainer: ({ children }: { children?: ReactNode }) => <div>{children}</div>,
  BarChart: ({ children, data }: { children?: ReactNode; data?: unknown }) => {
    rechartsState.barCharts.push({ data });
    return <div>{children}</div>;
  },
  Bar: (props: Record<string, unknown>) => {
    rechartsState.bars.push(props);
    return null;
  },
  CartesianGrid: () => null,
  XAxis: () => null,
  YAxis: () => null,
  Tooltip: () => null,
}));

const DEFAULT_START = "2026-12-01";
const DEFAULT_END = "2026-12-25";

function dashboardPath(groupBy: string, start = DEFAULT_START, end = DEFAULT_END): string {
  return "/api/user/usage/dashboard?group_by=" + groupBy + "&start=" + start + "&end=" + end;
}

function summaryPath(start = DEFAULT_START, end = DEFAULT_END): string {
  return "/api/user/usage/summary?group_by=date&start=" + start + "&end=" + end;
}

function logsPath(
  page = 1,
  pageSize = 25,
  start = DEFAULT_START,
  end = DEFAULT_END,
): string {
  return (
    "/api/user/usage/logs?start=" +
    start +
    "&end=" +
    end +
    "&page=" +
    page +
    "&page_size=" +
    pageSize
  );
}

function apiPaths(): string[] {
  return vi.mocked(api).mock.calls.map(([path]) => String(path));
}

function countPath(path: string): number {
  return apiPaths().filter((item) => item === path).length;
}

function renderPage(options?: { customIcons?: Record<string, string>; iconsProvider?: boolean }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const page = <MyDashboardPage />;
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        {options?.iconsProvider ? (
          <AgentIconsProvider>{page}</AgentIconsProvider>
        ) : options?.customIcons ? (
          <AgentIconsContext.Provider value={options.customIcons}>{page}</AgentIconsContext.Provider>
        ) : (
          page
        )}
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function monthUsage(overrides: Record<string, unknown>) {
  return {
    rule_index: 0,
    mode: "month",
    limit: 5000,
    unit: "token",
    used: "0",
    active: true,
    period_start: null,
    period_end: null,
    ...overrides,
  };
}

describe("MyDashboardPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    apiState.usages = [];
    apiState.failPaths = [];
    apiState.summaryEmpty = false;
    apiState.agentRowsOverride = null;
    apiState.agentIconsProfiles = [];
    rechartsState.bars.length = 0;
    rechartsState.barCharts.length = 0;
    vi.mocked(api).mockClear();
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-25T12:00:00Z"));
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("requests the default month range and renders all dashboard sections", async () => {
    renderPage();

    expect(await screen.findByText("My dashboard")).toBeTruthy();
    expect(await screen.findByTestId("quota-card")).toBeTruthy();
    expect(await screen.findByTestId("activity-heatmap")).toBeTruthy();
    expect(await screen.findByText("Usage summary")).toBeTruthy();
    expect(await screen.findByText("Request details")).toBeTruthy();

    await waitFor(() => {
      const paths = apiPaths();
      expect(paths).toContain(dashboardPath("agent"));
      expect(paths).toContain(summaryPath());
      expect(paths).toContain(logsPath());
      expect(paths).toContain("/api/user/quota");
      expect(paths).toContain("/api/user/keys");
    });
  });

  it("shows the strictest active monthly quota with usage and percentage", async () => {
    apiState.usages = [
      monthUsage({ rule_index: 0, limit: 5000, used: "1000" }),
      monthUsage({ rule_index: 1, limit: 20000, used: "1000" }),
    ];
    renderPage();

    expect(await screen.findByText("Used 1,000 / 5,000")).toBeTruthy();
    expect(screen.getByText("Used 20%")).toBeTruthy();
    const link = screen.getByRole("link", { name: "View all quotas" });
    expect(link.getAttribute("href")).toBe("/my/quota");
  });

  it("formats cost quotas with the platform currency", async () => {
    apiState.usages = [monthUsage({ limit: 10, unit: "cost", used: "2500000000" })];
    renderPage();

    expect(await screen.findByText("Used $2.50 / $10.00")).toBeTruthy();
    expect(screen.getByText("Used 25%")).toBeTruthy();
    expect(screen.getByTestId("quota-rule-unit").textContent).toBe("Cost");
  });

  it("keeps quota amounts compact and clarifies sub-one-percent usage", async () => {
    apiState.usages = [monthUsage({ limit: 1400, unit: "cost", used: "1177815460" })];
    renderPage();

    expect(await screen.findByText("Used $1.1778 / $1,400.00")).toBeTruthy();
    expect(screen.getByText("Used <1%")).toBeTruthy();
    // 暗色主题的 slate 色阶是反相的，轨道不能再带 dark:bg-slate-800，否则会变成刺眼白条。
    const track = screen.getByTestId("quota-card").querySelector(".h-2.w-full");
    expect(track?.className).toContain("bg-slate-100");
    expect(track?.className).not.toContain("dark:bg-slate-800");
  });

  it("shows unlimited without a percentage when every active month rule is unlimited", async () => {
    apiState.usages = [monthUsage({ limit: -1, used: "1000" })];
    renderPage();

    expect(await screen.findByText("Used 1,000 / Unlimited")).toBeTruthy();
    expect(screen.queryByText(/Used \d+%/)).toBeNull();
  });

  it("shows the empty quota state when no active month rule exists", async () => {
    apiState.usages = [
      monthUsage({ active: false, limit: 5000 }),
      monthUsage({ mode: "day", limit: 100 }),
    ];
    renderPage();

    expect(await screen.findByText("No monthly quota set")).toBeTruthy();
    const link = screen.getByRole("link", { name: "View all quotas" });
    expect(link.getAttribute("href")).toBe("/my/quota");
  });

  it("renders summary dimensions and maps keys and service models", async () => {
    renderPage();
    await screen.findByText("codex");

    const summary = screen.getByTestId("summary-card");
    expect(within(summary).getByText("Unrecognized agent")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "By API key" }));
    await waitFor(() => expect(apiPaths()).toContain(dashboardPath("key")));
    await waitFor(() => expect(within(summary).getByText("laptop")).toBeTruthy());
    expect(within(summary).getByText("#99")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "By model" }));
    await waitFor(() => expect(apiPaths()).toContain(dashboardPath("service_model")));
    await waitFor(() => expect(within(summary).getByText("board-m1")).toBeTruthy());
    expect(within(summary).getByText("#42")).toBeTruthy();
    expect(within(summary).getByText("—")).toBeTruthy();
  });

  it("renders the work directory tab with unknown directory fallback, sorting and totals", async () => {
    renderPage();
    await screen.findByText("codex");

    fireEvent.click(screen.getByRole("button", { name: "Working directory usage" }));
    await waitFor(() => expect(apiPaths()).toContain(dashboardPath("work_dir")));

    const summary = screen.getByTestId("summary-card");
    expect(await within(summary).findByRole("columnheader", { name: "Working directory" })).toBeTruthy();
    expect(within(summary).getByText("/data/workspace")).toBeTruthy();
    expect(within(summary).getByText("Unknown working directory")).toBeTruthy();

    const bodyRows = () =>
      within(summary)
        .getAllByRole("row")
        .slice(1)
        .map((row) => row.textContent ?? "");
    await waitFor(() => expect(bodyRows()).toHaveLength(2));
    expect(bodyRows()[0]).toContain("Unknown working directory");
    expect(bodyRows()[1]).toContain("/data/workspace");

    fireEvent.click(within(summary).getByRole("button", { name: "Requests" }));
    await waitFor(() => expect(bodyRows()[0]).toContain("/data/workspace"));
    expect(bodyRows()[1]).toContain("Unknown working directory");

    fireEvent.click(within(summary).getByRole("button", { name: "Cost" }));
    await waitFor(() => expect(bodyRows()[0]).toContain("Unknown working directory"));
    expect(bodyRows()[1]).toContain("/data/workspace");

    const totalsList = summary.querySelector("dl") as HTMLElement;
    const totalText = (label: string) =>
      within(totalsList)
        .getByText(label)
        .closest("div")
        ?.querySelector("dd")?.textContent;
    expect(totalText("Input tokens")).toBe("150");
    expect(totalText("Output tokens")).toBe("75");
    expect(totalText("Total cost")).toBe("$3.50");
  });

  it("shares the daily query between the heatmap and the spend trend", async () => {
    renderPage();
    await screen.findByText("codex");
    fireEvent.click(screen.getByRole("button", { name: "By model" }));
    await waitFor(() => expect(apiPaths()).toContain(dashboardPath("service_model")));
    await screen.findByText("board-m1");

    const summaryCalls = countPath(summaryPath());
    const modelCalls = countPath(dashboardPath("service_model"));

    fireEvent.click(screen.getByRole("button", { name: "Spend trend" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Cost" })).toBeTruthy());

    expect(countPath(summaryPath())).toBe(summaryCalls);
    expect(countPath(dashboardPath("service_model"))).toBe(modelCalls);
    expect(screen.queryByRole("button", { name: "By model" })).toBeTruthy();
  });

  it("renders totals as stat cards and marks the sorted column for assistive tech", async () => {
    renderPage();
    await screen.findByText("codex");

    const summary = screen.getByTestId("summary-card");
    const cards = summary.querySelector("dl") as HTMLElement;
    const cardValue = (label: string) =>
      within(cards).getByText(label).closest("div")?.querySelector("dd")?.textContent;
    expect(cardValue("Requests")).toBe("9");
    expect(cardValue("Input tokens")).toBe("130");
    expect(cardValue("Total cost")).toBe("$6.00");

    const costHeader = within(summary).getByRole("columnheader", { name: /COST/i });
    expect(costHeader.getAttribute("aria-sort")).toBe("descending");
    expect(within(costHeader).getByRole("button", { name: "Cost" }).querySelector("svg")).toBeTruthy();
    expect(
      within(summary).getByRole("columnheader", { name: /REQUESTS/i }).getAttribute("aria-sort"),
    ).toBe("none");
  });

  it("sorts numeric summary columns by default and toggles direction", async () => {
    renderPage();
    await screen.findByText("codex");

    const summary = screen.getByTestId("summary-card");
    const bodyRows = () =>
      within(summary)
        .getAllByRole("row")
        .slice(1)
        .map((row) => row.textContent ?? "");

    await waitFor(() => expect(bodyRows()).toHaveLength(3));
    expect(bodyRows()[0]).toContain("codex");
    expect(bodyRows()[1]).toContain("Unrecognized agent");
    expect(bodyRows()[2]).toContain("claude");

    fireEvent.click(within(summary).getByRole("button", { name: "Requests" }));
    await waitFor(() => expect(bodyRows()[0]).toContain("claude"));
    expect(bodyRows()[2]).toContain("codex");

    fireEvent.click(within(summary).getByRole("button", { name: "Requests" }));
    await waitFor(() => expect(bodyRows()[0]).toContain("codex"));
    expect(bodyRows()[2]).toContain("claude");
  });

  it("renders the spend trend chart and switches between cost and tokens", async () => {
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Spend trend" }));

    await waitFor(() => expect(rechartsState.barCharts.length).toBeGreaterThan(0));
    expect(rechartsState.bars[rechartsState.bars.length - 1]?.dataKey).toBe("cost");

    const chartData = (rechartsState.barCharts[rechartsState.barCharts.length - 1]?.data ??
      []) as Array<{ date: string; cost: number; tokens: number }>;
    expect(chartData).toHaveLength(25);
    expect(chartData.find((point) => point.date === "2026-12-24")).toEqual({
      date: "2026-12-24",
      cost: 1,
      tokens: 2400,
    });

    fireEvent.click(screen.getByRole("button", { name: "Tokens" }));
    await waitFor(() =>
      expect(rechartsState.bars[rechartsState.bars.length - 1]?.dataKey).toBe("tokens"),
    );
  });

  it("shows the empty state for an empty spend trend", async () => {
    apiState.summaryEmpty = true;
    renderPage();
    fireEvent.click(screen.getByRole("button", { name: "Spend trend" }));

    expect(await screen.findByText("No data in this range")).toBeTruthy();
  });

  it("paginates request details and resets to page 1 when changing page size", async () => {
    renderPage();
    await screen.findByText("log-model");

    const logs = screen.getByTestId("logs-card");
    expect(within(logs).getByText("cursor")).toBeTruthy();
    expect(within(logs).getByText("ci")).toBeTruthy();
    expect(within(logs).getByText("200")).toBeTruthy();
    expect(within(logs).getByText("$1.50")).toBeTruthy();
    expect(within(logs).getByText("60 items")).toBeTruthy();
    expect(within(logs).getByText("Page 1 of 3")).toBeTruthy();

    const initialPageOneCalls = countPath(logsPath());
    fireEvent.click(within(logs).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(apiPaths()).toContain(logsPath(2)));
    await waitFor(() =>
      expect(within(logs).getByRole("button", { name: "Previous" })).toBeTruthy(),
    );

    fireEvent.click(within(logs).getByRole("button", { name: "Previous" }));
    await waitFor(() => expect(countPath(logsPath())).toBe(initialPageOneCalls + 1));

    await waitFor(() =>
      expect(within(logs).getByRole("button", { name: "Next" })).toBeTruthy(),
    );
    fireEvent.click(within(logs).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(countPath(logsPath(2))).toBeGreaterThanOrEqual(2));
    await waitFor(() =>
      expect(within(logs).getByRole("button", { name: "Previous" })).toBeTruthy(),
    );

    fireEvent.change(within(logs).getByLabelText("Rows per page"), {
      target: { value: "50" },
    });
    await waitFor(() => expect(apiPaths()).toContain(logsPath(1, 50)));
  });

  it("applies presets, validates custom ranges at 366 days, and resets pagination", async () => {
    const { container } = renderPage();
    await screen.findByText("codex");

    const logs = screen.getByTestId("logs-card");
    fireEvent.click(within(logs).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(apiPaths()).toContain(logsPath(2)));

    fireEvent.click(screen.getByRole("button", { name: "Last 30 days" }));
    await waitFor(() => {
      const paths = apiPaths();
      expect(paths).toContain(dashboardPath("agent", "2026-11-26", "2026-12-25"));
      expect(paths).toContain(logsPath(1, 25, "2026-11-26", "2026-12-25"));
    });
    await waitFor(() => expect(container.querySelectorAll("[data-date]")).toHaveLength(30));

    fireEvent.click(screen.getByRole("button", { name: "Custom" }));
    const startInput = screen.getByLabelText("Start date");
    const endInput = screen.getByLabelText("End date");
    fireEvent.change(startInput, { target: { value: "2026-01-01" } });
    fireEvent.change(endInput, { target: { value: "2027-01-02" } });

    const apply = screen.getByRole("button", { name: "Apply" }) as HTMLButtonElement;
    expect(apply.disabled).toBe(true);
    expect(
      await screen.findByText("Enter a valid date range of at most 366 days"),
    ).toBeTruthy();
    expect(apiPaths().filter((path) => path.includes("start=2026-01-01"))).toEqual([]);

    fireEvent.change(endInput, { target: { value: "2027-01-01" } });
    await waitFor(() => expect(apply.disabled).toBe(false));
    expect(screen.queryByText("Enter a valid date range of at most 366 days")).toBeNull();

    fireEvent.click(apply);
    await waitFor(() => {
      const paths = apiPaths();
      expect(paths).toContain(dashboardPath("agent", "2026-01-01", "2027-01-01"));
      expect(paths).toContain(summaryPath("2026-01-01", "2027-01-01"));
      expect(paths).toContain(logsPath(1, 25, "2026-01-01", "2027-01-01"));
    });
  });

  it("refreshes every dashboard query", async () => {
    renderPage();
    await screen.findByText("log-model");
    await screen.findByTestId("activity-heatmap");

    const baseline = {
      dashboard: countPath(dashboardPath("agent")),
      summary: countPath(summaryPath()),
      logs: countPath(logsPath()),
      quota: countPath("/api/user/quota"),
      keys: countPath("/api/user/keys"),
    };

    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => {
      expect(countPath(dashboardPath("agent"))).toBeGreaterThan(baseline.dashboard);
      expect(countPath(summaryPath())).toBeGreaterThan(baseline.summary);
      expect(countPath(logsPath())).toBeGreaterThan(baseline.logs);
      expect(countPath("/api/user/quota")).toBeGreaterThan(baseline.quota);
      expect(countPath("/api/user/keys")).toBeGreaterThan(baseline.keys);
    });
  });

  it("keeps other sections working when one query fails", async () => {
    apiState.failPaths = ["/api/user/usage/dashboard"];
    renderPage();

    const alerts = await screen.findAllByText("Could not load data");
    expect(alerts.length).toBe(1);
    const summary = screen.getByTestId("summary-card");
    expect(within(summary).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(await screen.findByTestId("activity-heatmap")).toBeTruthy();
    expect(await screen.findByText("log-model")).toBeTruthy();
  });

  it("renders static icons for known agents and no icon for unknown agent by default", async () => {
    renderPage();
    const summary = screen.getByTestId("summary-card");
    await within(summary).findByText("codex");

    const codexRow = within(summary).getByText("codex").closest("tr") as HTMLElement;
    const unknownRow = within(summary).getByText("Unrecognized agent").closest("tr") as HTMLElement;
    expect(codexRow.querySelector('img[data-brand-icon="codex"]')).not.toBeNull();
    expect(unknownRow.querySelector("img[data-brand-icon]")).toBeNull();

    const logs = screen.getByTestId("logs-card");
    const cursorCell = (await within(logs).findByText("cursor")).closest("td") as HTMLElement;
    expect(cursorCell.querySelector('img[data-brand-icon="cursor"]')).not.toBeNull();
  });

  it("renders custom icons from AgentIconsContext in summary and log agent columns", async () => {
    renderPage({ customIcons: { codex: "builtin:pi", cursor: "builtin:pi" } });
    const summary = screen.getByTestId("summary-card");
    await within(summary).findByText("codex");

    const codexRow = within(summary).getByText("codex").closest("tr") as HTMLElement;
    expect(codexRow.querySelector('img[data-brand-icon="pi"]')).not.toBeNull();

    const logs = screen.getByTestId("logs-card");
    const cursorCell = (await within(logs).findByText("cursor")).closest("td") as HTMLElement;
    expect(cursorCell.querySelector('img[data-brand-icon="pi"]')).not.toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "By API key" }));
    await within(summary).findByText("laptop");
    const keyRow = within(summary).getByText("laptop").closest("tr") as HTMLElement;
    expect(keyRow.querySelector("img[data-brand-icon]")).toBeNull();
  });

  it("renders custom icons fetched by AgentIconsProvider and omits icon for openclaw-empty agent", async () => {
    apiState.agentRowsOverride = [
      {
        agent: "openclaw",
        request_count: 2,
        prompt_tokens: 100,
        completion_tokens: 50,
        total_tokens: 150,
        cost_platform_nanos: "3000000000",
      },
      {
        agent: "",
        request_count: 3,
        prompt_tokens: 20,
        completion_tokens: 10,
        total_tokens: 30,
        cost_platform_nanos: "2000000000",
      },
    ];
    apiState.agentIconsProfiles = [
      { name: "openclaw", icon: "builtin:pi" },
      { name: "cursor", icon: "builtin:omp" },
    ];
    renderPage({ iconsProvider: true });

    const summary = screen.getByTestId("summary-card");
    const openclawCell = (await within(summary).findByText("openclaw")).closest("td") as HTMLElement;
    await waitFor(() => expect(openclawCell.querySelector('img[data-brand-icon="pi"]')).not.toBeNull());
    const unknownCell = within(summary).getByText("Unrecognized agent").closest("td") as HTMLElement;
    expect(unknownCell.querySelector("img[data-brand-icon]")).toBeNull();

    const logs = screen.getByTestId("logs-card");
    const cursorCell = (await within(logs).findByText("cursor")).closest("td") as HTMLElement;
    await waitFor(() => expect(cursorCell.querySelector('img[data-brand-icon="omp"]')).not.toBeNull());
  });

  it("still renders dashboard rows with fallback icons when agent-icons request fails", async () => {
    apiState.failPaths = ["/api/user/agent-icons"];
    apiState.agentRowsOverride = [
      {
        agent: "openclaw",
        request_count: 2,
        prompt_tokens: 100,
        completion_tokens: 50,
        total_tokens: 150,
        cost_platform_nanos: "3000000000",
      },
      {
        agent: "",
        request_count: 3,
        prompt_tokens: 20,
        completion_tokens: 10,
        total_tokens: 30,
        cost_platform_nanos: "2000000000",
      },
    ];
    renderPage({ iconsProvider: true });

    const summary = screen.getByTestId("summary-card");
    expect(await within(summary).findByText("openclaw")).toBeTruthy();
    expect(within(summary).getByText("Unrecognized agent")).toBeTruthy();
    await within(screen.getByTestId("logs-card")).findByText("log-model");
    expect(within(summary).getByText("Unrecognized agent").closest("td")?.querySelector("img[data-brand-icon]")).toBeNull();
  });
});
