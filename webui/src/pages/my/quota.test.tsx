const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { MyQuotaPage } from "./quota";

const quotaState = vi.hoisted(() => ({
  usages: [] as Array<Record<string, unknown>>,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) =>
    Promise.resolve({
      user_id: new URL(path, "http://localhost").searchParams.get("project_id") === "7" ? 7 : 1,
      usages: quotaState.usages,
    }),
  ),
}));

function renderPage(projectId?: number) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MyQuotaPage projectId={projectId} />
    </QueryClientProvider>,
  );
}

describe("MyQuotaPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    quotaState.usages = [
      {
        rule_index: 0,
        mode: "day",
        limit: 1000,
        unit: "token",
        used: "250",
        active: true,
        period_start: 1766505600,
        period_end: 1766592000,
      },
    ];
  });

  it("shows quota usage returned by the signed-in user's endpoint", async () => {
    renderPage();

    expect(await screen.findByText("250 / 1,000")).toBeTruthy();
    expect(screen.getByText("Daily")).toBeTruthy();
    expect(vi.mocked(api).mock.calls.map(([path]) => String(path))).toContain("/api/user/quota");
  });

  it("shows an empty state when no periodic quota is configured", async () => {
    quotaState.usages = [];
    renderPage();

    expect(await screen.findByText("No periodic quota configured")).toBeTruthy();
  });

  it("adds project_id to the quota request when projectId is set", async () => {
    renderPage(7);

    expect(await screen.findByText("250 / 1,000")).toBeTruthy();
    expect(vi.mocked(api).mock.calls.map(([path]) => String(path))).toContain(
      "/api/user/quota?project_id=7",
    );
  });
});
