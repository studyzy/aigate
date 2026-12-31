// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { AgentProxyConfig, Settings } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api, downloadFile, fetchAuthenticatedFile } from "@/lib/api";
import { ApiError } from "@/lib/errors";
import { changeInput, selectOptionIn } from "@/test/tdesign";

import { AgentProxyTab } from "./AgentProxyTab";
import { SettingsPage } from "./index";

vi.mock("@/lib/api", () => ({
  api: vi.fn(),
  downloadFile: vi.fn(() => Promise.resolve()),
  fetchAuthenticatedFile: vi.fn(),
}));

// 固定测试 PEM：base64 解码后为 140 字节 DER 内容（覆盖多块摘要与换行空白剥离）。
const CA_DER_TEXT = "aigate-proxy-test-certificate-body-".repeat(4);
const CA_BASE64 = btoa(CA_DER_TEXT);
const CA_PEM = [
  "-----BEGIN CERTIFICATE-----",
  CA_BASE64.slice(0, 24),
  CA_BASE64.slice(24),
  "-----END CERTIFICATE-----",
  "",
].join("\n");

const CA_FINGERPRINT =
  "0E:BD:3C:03:AA:B4:FF:DE:E1:C6:D8:F9:E6:CB:79:65:C0:05:5E:64:14:72:5C:16:E2:09:5A:59:6D:E7:8A:C5";

function textResponse(body: string): Response {
  return { ok: true, status: 200, statusText: "OK", text: async () => body } as Response;
}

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

// TDesign Input 的 data-testid 落在外层容器，断言/取值需取内部真实 input。
function inputOf(root: HTMLElement): HTMLInputElement {
  const input = root.matches("input, textarea") ? root : root.querySelector("input, textarea");
  if (!input) throw new Error("input not found");
  return input as HTMLInputElement;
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
    vi.mocked(fetchAuthenticatedFile).mockReset();
    vi.mocked(fetchAuthenticatedFile).mockResolvedValue(textResponse(CA_PEM));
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
    const hosts = screen.getAllByTestId("agent-proxy-host").map(inputOf);
    expect(hosts.map((input) => input.value)).toEqual(["api.anthropic.com", "registry.npmjs.org"]);
    // TDesign Select 的选中标签映射在 effect 中填充，首帧读到的是原始 value；等待标签渲染完成再断言。
    await waitFor(() =>
      expect(screen.getAllByTestId("agent-proxy-action").map(inputOf).map((input) => input.value)).toEqual([
        "Inspect",
        "Tunnel",
      ]),
    );
    // TDesign Select 的选项在弹层中，按标签选择验证 inspect/tunnel 两个选项均可用。
    await selectOptionIn(screen.getAllByTestId("agent-proxy-action")[0], "Tunnel");
    await selectOptionIn(screen.getAllByTestId("agent-proxy-action")[0], "Inspect");

    fireEvent.click(screen.getByTestId("agent-proxy-download-ca"));
    await waitFor(() =>
      expect(downloadFile).toHaveBeenCalledWith("/admin/proxy/ca", "aigate-proxy-ca.pem"),
    );
  });

  it("saves the loaded proxy actions with their canonical values without editing", async () => {
    renderTab();
    await screen.findAllByTestId("agent-proxy-row");

    fireEvent.click(screen.getByTestId("agent-proxy-save"));

    const expectedHosts = [
      { host: "api.anthropic.com", action: "inspect" },
      { host: "registry.npmjs.org", action: "tunnel" },
    ];
    await waitFor(() =>
      expect(api).toHaveBeenCalledWith("/admin/proxy/config", {
        method: "PUT",
        body: JSON.stringify({ hosts: expectedHosts }),
      }),
    );
    expect(putBodies).toEqual([{ hosts: expectedHosts }]);
  });

  it("shows the CA SHA-256 fingerprint computed from the downloaded PEM", async () => {
    renderTab();

    expect(await screen.findByTestId("agent-proxy-ca-fingerprint")).toHaveTextContent(CA_FINGERPRINT);
    expect(screen.getByText("CA SHA-256 fingerprint")).toBeTruthy();
    expect(fetchAuthenticatedFile).toHaveBeenCalledWith("/admin/proxy/ca");
  });

  it("edits, removes and adds rows, then saves hosts and refreshes the query", async () => {
    renderTab();
    await screen.findAllByTestId("agent-proxy-row");

    await selectOptionIn(screen.getAllByTestId("agent-proxy-action")[0], "Tunnel");
    fireEvent.click(screen.getAllByRole("button", { name: "Delete" })[1]);
    expect(screen.getAllByTestId("agent-proxy-row")).toHaveLength(1);
    fireEvent.click(screen.getByTestId("agent-proxy-add"));
    expect(screen.getAllByTestId("agent-proxy-row")).toHaveLength(2);
    await changeInput(screen.getAllByTestId("agent-proxy-host")[1], "registry.npmjs.org");
    await selectOptionIn(screen.getAllByTestId("agent-proxy-action")[1], "Tunnel");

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

    await changeInput(screen.getAllByTestId("agent-proxy-host")[0], "127.0.0.1");
    fireEvent.click(screen.getByTestId("agent-proxy-save"));

    expect(await screen.findByRole("alert")).toHaveTextContent("invalid proxy host: IP literal is not allowed");
    expect(inputOf(screen.getAllByTestId("agent-proxy-host")[0]).value).toBe("127.0.0.1");
  });

  it("keeps the save button as a disabled button while saving", async () => {
    let resolvePut: ((value: AgentProxyConfig) => void) | undefined;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/proxy/config" && init?.method === "PUT") {
        return new Promise<AgentProxyConfig>((resolve) => {
          resolvePut = resolve;
        });
      }
      if (path === "/admin/proxy/config") {
        return Promise.resolve({ ...storedConfig, hosts: [...storedConfig.hosts] });
      }
      return Promise.resolve({ ...baseSettings });
    });
    renderTab();
    await screen.findAllByTestId("agent-proxy-row");

    fireEvent.click(screen.getByTestId("agent-proxy-save"));
    await waitFor(() => expect(resolvePut).toBeDefined());

    const save = screen.getByTestId("agent-proxy-save");
    expect(save.tagName).toBe("BUTTON");
    expect(save).toBeDisabled();

    await act(async () => {
      resolvePut?.({ ...storedConfig, hosts: [...storedConfig.hosts] });
    });
    await waitFor(() => expect(screen.getByTestId("agent-proxy-save")).toBeEnabled());
  });

  it("disables the CA download button and reports disabled status when the proxy is disabled", async () => {
    storedConfig = { proxy_enabled: false, hosts: [] };
    renderTab();

    expect(await screen.findByTestId("agent-proxy-status")).toHaveTextContent("Disabled");
    const download = screen.getByTestId("agent-proxy-download-ca");
    expect(download.tagName).toBe("BUTTON");
    expect(download).toBeDisabled();
    expect(screen.getByText("No hosts")).toBeTruthy();
    expect(fetchAuthenticatedFile).not.toHaveBeenCalled();
    expect(screen.queryByTestId("agent-proxy-ca-fingerprint")).toBeNull();
  });

  it("shows the CA fingerprint as unavailable when the CA endpoint returns 409", async () => {
    vi.mocked(fetchAuthenticatedFile).mockRejectedValueOnce(new ApiError("Conflict", 409));
    renderTab();

    expect(await screen.findByTestId("agent-proxy-status")).toHaveTextContent("Enabled");
    expect(await screen.findByTestId("agent-proxy-ca-unavailable")).toHaveTextContent(
      "CA certificate unavailable",
    );
    expect(screen.queryByTestId("agent-proxy-ca-fingerprint")).toBeNull();
    expect(screen.getAllByTestId("agent-proxy-row")).toHaveLength(2);
  });

  it("shows the CA fingerprint as unavailable when the CA endpoint returns an empty body", async () => {
    vi.mocked(fetchAuthenticatedFile).mockResolvedValueOnce(textResponse(""));
    renderTab();

    expect(await screen.findByTestId("agent-proxy-ca-unavailable")).toHaveTextContent(
      "CA certificate unavailable",
    );
    expect(screen.queryByTestId("agent-proxy-ca-fingerprint")).toBeNull();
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
