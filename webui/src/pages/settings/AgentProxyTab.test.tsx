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

import type { AgentProxyConfig, Settings } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api, downloadFile } from "@/lib/api";

import { AgentProxyTab } from "./AgentProxyTab";
import { SettingsPage } from "./index";

vi.mock("@/lib/api", () => ({ api: vi.fn(), downloadFile: vi.fn(() => Promise.resolve()) }));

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
  agent_ua_rules: [],
  agent_identify_rules: [],
  agent_workdir_rules: [],
  session_identify_rules: [],
  smtp_host: "",
  smtp_port: 587,
  smtp_username: "",
  smtp_password_set: false,
  smtp_from: "",
  smtp_security: "starttls",
  public_base_url: "",
  oidc_enabled: false,
  oidc_issuer_url: "",
  oidc_client_id: "",
  oidc_client_secret_set: false,
  oidc_display_name: "",
  cost_alert_enabled: true,
  cost_burn_threshold_percent: 92,
  cost_spike_multiplier: 2,
  cost_spike_min_amount: 1,
};

let storedConfig: AgentProxyConfig;
let putBodies: Array<Record<string, unknown>>;
let configGetCalls: number;

function renderTab() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <AgentProxyTab />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

describe("AgentProxyTab", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    storedConfig = {
      proxy_enabled: true,
      hosts: [
        { host: "api.anthropic.com", action: "inspect" },
        { host: "registry.npmjs.org", action: "tunnel" },
      ],
    };
    putBodies = [];
    configGetCalls = 0;
    vi.mocked(api).mockReset();
    vi.mocked(downloadFile).mockReset();
    vi.mocked(downloadFile).mockResolvedValue(undefined);
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/proxy/config" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { hosts: AgentProxyConfig["hosts"] };
        putBodies.push(body as unknown as Record<string, unknown>);
        storedConfig = { ...storedConfig, hosts: body.hosts };
        return Promise.resolve({ ...storedConfig, hosts: [...storedConfig.hosts] });
      }
      if (path === "/admin/proxy/config") {
        configGetCalls += 1;
        return Promise.resolve({ ...storedConfig, hosts: [...storedConfig.hosts] });
      }
      if (path === "/admin/settings") {
        return Promise.resolve({ ...baseSettings });
      }
      return Promise.resolve({ ...baseSettings });
    });
  });

  it("loads proxy config once, shows status and existing rules, and downloads the CA", async () => {
    renderTab();

    expect(await screen.findByTestId("agent-proxy-status")).toHaveTextContent("Enabled");
    expect(api).toHaveBeenCalledWith("/admin/proxy/config");
    const hosts = screen.getAllByTestId("agent-proxy-host") as HTMLInputElement[];
    expect(hosts.map((input) => input.value)).toEqual(["api.anthropic.com", "registry.npmjs.org"]);
    const actions = screen.getAllByTestId("agent-proxy-action") as HTMLSelectElement[];
    expect(actions.map((select) => select.value)).toEqual(["inspect", "tunnel"]);
    expect([...actions[0].options].map((option) => option.value)).toEqual(["inspect", "tunnel"]);

    fireEvent.click(screen.getByTestId("agent-proxy-download-ca"));
    await waitFor(() =>
      expect(downloadFile).toHaveBeenCalledWith("/admin/proxy/ca", "aigate-proxy-ca.pem"),
    );
  });

  it("edits, removes and adds rows, then saves hosts and refreshes the query", async () => {
    renderTab();
    await screen.findAllByTestId("agent-proxy-row");

    const actions = screen.getAllByTestId("agent-proxy-action") as HTMLSelectElement[];
    fireEvent.change(actions[0], { target: { value: "tunnel" } });
    fireEvent.click(screen.getAllByTestId("agent-proxy-remove")[1]);
    expect(screen.getAllByTestId("agent-proxy-row")).toHaveLength(1);
    fireEvent.click(screen.getByTestId("agent-proxy-add"));
    expect(screen.getAllByTestId("agent-proxy-row")).toHaveLength(2);
    const hostInputs = screen.getAllByTestId("agent-proxy-host") as HTMLInputElement[];
    fireEvent.change(hostInputs[1], { target: { value: "registry.npmjs.org" } });
    const newActions = screen.getAllByTestId("agent-proxy-action") as HTMLSelectElement[];
    fireEvent.change(newActions[1], { target: { value: "tunnel" } });

    fireEvent.click(screen.getByTestId("agent-proxy-save"));

    const expectedHosts = [
      { host: "api.anthropic.com", action: "tunnel" },
      { host: "registry.npmjs.org", action: "tunnel" },
    ];
    await waitFor(() =>
      expect(api).toHaveBeenCalledWith("/admin/proxy/config", {
        method: "PUT",
        body: JSON.stringify({ hosts: expectedHosts }),
      }),
    );
    expect(putBodies).toEqual([{ hosts: expectedHosts }]);
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
    await waitFor(() => expect(configGetCalls).toBeGreaterThanOrEqual(2));
  });

  it("keeps the draft and shows the error toast when saving fails", async () => {
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/proxy/config" && init?.method === "PUT") {
        return Promise.reject(new Error("invalid proxy host: IP literal is not allowed"));
      }
      if (path === "/admin/proxy/config") {
        return Promise.resolve({ ...storedConfig, hosts: [...storedConfig.hosts] });
      }
      return Promise.resolve({ ...baseSettings });
    });
    renderTab();
    await screen.findAllByTestId("agent-proxy-row");

    fireEvent.change(screen.getAllByTestId("agent-proxy-host")[0], { target: { value: "127.0.0.1" } });
    fireEvent.click(screen.getByTestId("agent-proxy-save"));

    expect(await screen.findByRole("alert")).toHaveTextContent("invalid proxy host: IP literal is not allowed");
    expect((screen.getAllByTestId("agent-proxy-host")[0] as HTMLInputElement).value).toBe("127.0.0.1");
  });

  it("disables the CA download button and reports disabled status when the proxy is disabled", async () => {
    storedConfig = { proxy_enabled: false, hosts: [] };
    renderTab();

    expect(await screen.findByTestId("agent-proxy-status")).toHaveTextContent("Disabled");
    expect(screen.getByTestId("agent-proxy-download-ca")).toBeDisabled();
    expect(screen.getByText("No hosts")).toBeTruthy();
  });

  it("shows the download failure through the toast", async () => {
    vi.mocked(downloadFile).mockRejectedValueOnce(new Error("proxy is not enabled"));
    renderTab();
    await screen.findByTestId("agent-proxy-status");

    fireEvent.click(screen.getByTestId("agent-proxy-download-ca"));

    expect(await screen.findByRole("alert")).toHaveTextContent("proxy is not enabled");
  });

  it("renders the tab panel from the settings page without the shared settings action bar", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <MemoryRouter
            initialEntries={["/settings?tab=agent-proxy"]}
            future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
          >
            <SettingsPage />
          </MemoryRouter>
        </ToastProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByTestId("agent-proxy-status")).toHaveTextContent("Enabled");
    expect(screen.getByRole("tab", { name: "Agent Proxy" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByTestId("settings-actions")).toBeNull();
  });
});
