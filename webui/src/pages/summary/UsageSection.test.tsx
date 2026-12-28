// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到开发构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";

import { UsageSection, type UsageTab } from "./UsageSection";

const apiMock = vi.hoisted(() => ({
  call: vi.fn(() =>
    Promise.resolve({
      group_by: "date",
      rows: [],
      total_cost_platform_nanos: "0",
      platform_currency: "CNY",
    }),
  ),
}));

vi.mock("@/lib/api", () => ({ api: apiMock.call }));

function LocationProbe() {
  const { search } = useLocation();
  return <div data-testid="location">{search}</div>;
}

function renderUsage(tabs?: readonly UsageTab[], entry = "/") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const buildPath = vi.fn(
    (tab: UsageTab, start: string, end: string) =>
      `/api/user/usage/summary?group_by=${tab}&start=${start}&end=${end}`,
  );
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[entry]} future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <UsageSection queryKey={["summary-usage"]} buildPath={buildPath} fallbackCurrency="CNY" tabs={tabs} />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return buildPath;
}

function tabNames(): string[] {
  return screen.getAllByRole("tab").map((tab) => tab.textContent ?? "");
}

describe("UsageSection", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    apiMock.call.mockClear();
  });

  it("hides tabs not in tabs and falls back from ?tab=key", async () => {
    const buildPath = renderUsage(["model", "date"], "/?tab=key");

    expect(screen.queryByRole("tab", { name: "By key" })).toBeNull();
    expect(screen.getByRole("tab", { name: "By model" })).toHaveAttribute("aria-selected", "true");
    await waitFor(() => {
      expect(buildPath).toHaveBeenCalledWith("model", expect.any(String), expect.any(String));
    });
    expect(buildPath).not.toHaveBeenCalledWith("key", expect.anything(), expect.anything());
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("?tab=model"));
  });

  it("defaults to the three existing tabs", async () => {
    renderUsage();

    expect(tabNames()).toEqual(["By model", "By key", "By day"]);
    expect(screen.getByRole("tab", { name: "By model" })).toHaveAttribute("aria-selected", "true");
    await waitFor(() => expect(apiMock.call).toHaveBeenCalled());
    expect(screen.getByTestId("location").textContent).toBe("");
  });

  it("sanitizes an unknown tab without changing the default tab set", async () => {
    renderUsage(undefined, "/?tab=unknown");

    expect(tabNames()).toEqual(["By model", "By key", "By day"]);
    await waitFor(() => expect(screen.getByTestId("location").textContent).toBe("?tab=model"));
  });

  it("renders only tabs in the given order", async () => {
    renderUsage(["date", "model"]);

    expect(tabNames()).toEqual(["By day", "By model"]);
    expect(screen.getByRole("tab", { name: "By day" })).toHaveAttribute("aria-selected", "true");
    await waitFor(() => expect(apiMock.call).toHaveBeenCalled());
  });
});
