// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { changeInput } from "@/test/tdesign";

import { BillingCalendarPage, parseImport } from "./calendar";

const state = vi.hoisted(() => ({ putError: null as Error | null }));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: RequestInit) => {
    if (path === "/admin/billing-calendar" && init?.method === "PUT") {
      return state.putError ? Promise.reject(state.putError) : Promise.resolve({});
    }
    if (String(path).startsWith("/admin/billing-calendar?")) {
      return Promise.resolve({ year: 2026, days: [] });
    }
    if (String(path).startsWith("/admin/billing-calendar/") && init?.method === "DELETE") {
      return Promise.resolve({});
    }
    return Promise.resolve({});
  }),
}));

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
          <BillingCalendarPage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  );
}

describe("parseImport", () => {
  it("accepts only own-property workday flags", () => {
    const parsed = parseImport(
      "2026-10-01,toString,note\n2026-10-02,constructor,note\n2026-10-03,__proto__,note\n2026-10-04,1,make-up day",
    );
    expect(parsed.errors).toEqual([1, 2, 3]);
    expect(parsed.days.map((day) => day.input)).toEqual([
      { date: "2026-10-04", is_workday: true, note: "make-up day" },
    ]);
  });

  it("keeps the documented flag spellings", () => {
    const parsed = parseImport("2026-10-01,0,holiday\n2026-10-02,yes,workday");
    expect(parsed.errors).toEqual([]);
    expect(parsed.days.map((day) => day.input.is_workday)).toEqual([false, true]);
  });
});

describe("BillingCalendarPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    state.putError = null;
    vi.mocked(api).mockClear();
  });

  it("keeps the import drawer open with a row-level error when the import is rejected", async () => {
    state.putError = new Error("backend rejected the calendar");
    renderPage();
    await screen.findByTestId("calendar-year");

    fireEvent.click(screen.getByRole("button", { name: "Bulk import" }));
    const drawer = await screen.findByRole("dialog", { name: "Bulk import" });
    await changeInput(within(drawer).getByTestId("calendar-import-text"), "2026-10-01,0,国庆");
    fireEvent.click(within(drawer).getByRole("button", { name: "Import" }));

    expect(await within(drawer).findByText("backend rejected the calendar")).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Bulk import" })).toBeTruthy();

    state.putError = null;
    fireEvent.click(within(drawer).getByRole("button", { name: "Import" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Bulk import" })).toBeNull());
  });

  it("reports a failed click-to-toggle without an unhandled rejection", async () => {
    state.putError = new Error("toggle failed");
    renderPage();
    const yearLabel = await screen.findByTestId("calendar-year");
    const day = await screen.findByTestId(`calendar-day-${yearLabel.textContent}-01-02`);

    fireEvent.click(day);
    expect(await screen.findByText("toggle failed")).toBeInTheDocument();
  });
});
