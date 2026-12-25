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
  global_rpm_limit: 10,
  global_tpm_limit: 20,
  global_max_parallel_requests: 3,
  user_key_limit: 5,
  platform_currency: "CNY",
  agent_ua_rules: [],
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

  it("saves user-agent rules in order", async () => {
    renderPage();
    fireEvent.click(await screen.findByTestId("agent-ua-add"));
    fireEvent.click(screen.getByTestId("agent-ua-add"));
    const patterns = screen.getAllByTestId("agent-ua-pattern");
    const names = screen.getAllByTestId("agent-ua-name");
    fireEvent.change(patterns[0], { target: { value: "^a" } });
    fireEvent.change(patterns[1], { target: { value: "^b" } });
    fireEvent.change(names[1], { target: { value: "bee" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(vi.mocked(api)).toHaveBeenCalledWith("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({
          ...baseSettings,
          agent_ua_rules: [{ pattern: "^a" }, { pattern: "^b", name: "bee" }],
        }),
      });
    });
  });

  it("discards added user-agent rules when cancel is clicked", async () => {
    renderPage();
    fireEvent.click(await screen.findByTestId("agent-ua-add"));
    expect(screen.getAllByTestId("agent-ua-rule-row")).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await waitFor(() => {
      expect(screen.queryAllByTestId("agent-ua-rule-row")).toHaveLength(0);
    });
    expect(vi.mocked(api)).not.toHaveBeenCalledWith(
      "/admin/settings",
      expect.objectContaining({ method: "PUT" }),
    );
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
