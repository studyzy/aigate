// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { Settings } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { SettingsPage } from "./index";

vi.mock("@/lib/api", () => ({ api: vi.fn() }));

const baseSettings: Settings = {
  default_token_quota_rules: "",
  global_token_quota_rules: "",
  global_quota_scope: "site",
  quota_unit: "token",
  global_rpm_limit: 10,
  global_tpm_limit: 20,
  global_max_parallel_requests: 3,
  user_key_limit: 5,
  platform_currency: "CNY",
};

let storedSettings: Settings;

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <SettingsPage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  );
}

describe("SettingsPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    storedSettings = { ...baseSettings };
    vi.mocked(api).mockReset();
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        storedSettings = JSON.parse(String(init.body)) as Settings;
      }
      return Promise.resolve({ ...storedSettings });
    });
  });

  it("keeps the save and cancel actions in a sticky footer below the fields", async () => {
    renderPage();
    const save = await screen.findByRole("button", { name: "Save" });
    const cancel = screen.getByRole("button", { name: "Cancel" });
    const actions = screen.getByTestId("settings-actions");

    expect(actions.className).toContain("sticky");
    expect(actions.className).toContain("bottom-0");
    expect(actions.contains(save)).toBe(true);
    expect(actions.contains(cancel)).toBe(true);
    expect(screen.getAllByRole("button", { name: "Save" })).toHaveLength(1);
    expect(save.closest("section")?.className).not.toContain("max-w-3xl");
  });

  it("saves edited settings through the existing PUT endpoint", async () => {
    renderPage();
    const currency = (await screen.findByTestId("settings-platform-currency")) as HTMLSelectElement;
    fireEvent.change(currency, { target: { value: "USD" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(vi.mocked(api)).toHaveBeenCalledWith("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ ...baseSettings, platform_currency: "USD" }),
      });
    });
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
  });

  it("saves a changed quota unit with the hint and keeps the GET fixture value", async () => {
    renderPage();
    const unit = (await screen.findByTestId("settings-quota-unit")) as HTMLSelectElement;
    expect(unit.value).toBe("token");
    expect(
      screen.getByText("All budget rules must use this unit; clear all budget rules before switching"),
    ).toBeTruthy();

    fireEvent.change(unit, { target: { value: "cost" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(vi.mocked(api)).toHaveBeenCalledWith("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ ...baseSettings, quota_unit: "cost" }),
      });
    });
  });

  it("discards unsaved edits when cancel is clicked", async () => {
    renderPage();
    const currency = (await screen.findByTestId("settings-platform-currency")) as HTMLSelectElement;
    fireEvent.change(currency, { target: { value: "USD" } });
    expect(currency.value).toBe("USD");

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => {
      expect((screen.getByTestId("settings-platform-currency") as HTMLSelectElement).value).toBe("CNY");
    });
    expect(vi.mocked(api)).not.toHaveBeenCalledWith(
      "/admin/settings",
      expect.objectContaining({ method: "PUT" }),
    );
  });
});
