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

import type { AgentProfile, Settings } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { changeInput, clickCheckbox, selectOptionIn } from "@/test/tdesign";

import { AgentIdentificationTab } from "./AgentIdentificationTab";
import { SettingsPage } from "./index";
import { SessionIdentificationTab } from "./SessionIdentificationTab";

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
  agent_ua_rules: [],
  agent_identify_rules: [
    { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
  ],
  agent_workdir_rules: [],
  session_identify_rules: [],
  cost_alert_enabled: true,
  cost_burn_threshold_percent: 90,
  cost_spike_multiplier: 2,
  cost_spike_min_amount: 1,
};

const GENERAL_PAYLOAD_KEYS = [
  "global_quota_scope",
  "quota_unit",
  "default_token_quota_rules",
  "global_token_quota_rules",
  "platform_currency",
  "user_key_limit",
  "cost_alert_enabled",
  "cost_burn_threshold_percent",
  "cost_spike_multiplier",
  "cost_spike_min_amount",
].sort();

let storedSettings: Settings;
let putBodies: Array<Record<string, unknown>>;
let storedProfiles: AgentProfile[];
let profilePutBodies: AgentProfile[][];
let testEmailFailure: string | null = null;

function renderPage(initialUrl?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter
          initialEntries={initialUrl ? [initialUrl] : undefined}
          future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
        >
          <SettingsPage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  );
  return client;
}

function renderAgentTab() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <AgentIdentificationTab />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

function renderSessionTab() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <SessionIdentificationTab />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

function rowBrandIcon(index: number): string | null {
  const row = screen.getAllByTestId("agent-identify-rule-row")[index];
  return row?.querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon") ?? null;
}

async function openTab(name: string) {
  fireEvent.click(await screen.findByRole("tab", { name }));
}

// TDesign Input 的 data-testid 落在外层 wrapper 上，断言/取值需取内部真实 input。
function inputIn(root: HTMLElement): HTMLInputElement {
  const input = root.matches("input, textarea") ? root : root.querySelector("input, textarea");
  if (!input) throw new Error("input not found");
  return input as HTMLInputElement;
}

function inputOf(testId: string): HTMLInputElement {
  return inputIn(screen.getByTestId(testId));
}

// CheckboxField 的 testId 落在容器 div 上，真实 checkbox 在其内部。
function checkboxOf(testId: string): HTMLInputElement {
  const root = screen.getByTestId(testId);
  const input = root.matches('input[type="checkbox"]') ? root : root.querySelector('input[type="checkbox"]');
  if (!input) throw new Error("checkbox not found: " + testId);
  return input as HTMLInputElement;
}

describe("SettingsPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    storedSettings = {
      ...baseSettings,
      agent_identify_rules: [...baseSettings.agent_identify_rules],
    };
    putBodies = [];
    storedProfiles = [];
    profilePutBodies = [];
    testEmailFailure = null;
    vi.mocked(api).mockReset();
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Partial<Settings>;
        putBodies.push(body as Record<string, unknown>);
        const next: Settings = {
          ...storedSettings,
          ...body,
        };
        storedSettings = next;
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: storedProfiles });
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { profiles: AgentProfile[] };
        profilePutBodies.push(body.profiles);
        storedProfiles = body.profiles;
        return Promise.resolve({ profiles: body.profiles });
      }
      if (path === "/admin/settings/test-email" && init?.method === "POST") {
        if (testEmailFailure) return Promise.reject(new Error(testEmailFailure));
        return Promise.resolve({ ok: true });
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

  it("selects general by default and syncs tab switching to the URL", async () => {
    renderPage();
    const generalTab = await screen.findByRole("tab", { name: "General & Quota" });
    const agentTab = screen.getByRole("tab", { name: "Agent Identification" });

    expect(generalTab).toHaveAttribute("aria-selected", "true");
    expect(agentTab).toHaveAttribute("aria-selected", "false");
    expect(screen.queryByRole("tab", { name: "Email & Notifications" })).toBeNull();
    expect(screen.queryByRole("tab", { name: "Single Sign-On (OIDC)" })).toBeNull();
    expect(await screen.findByTestId("settings-platform-currency")).toBeTruthy();
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();

    await openTab("Agent Identification");
    expect(agentTab).toHaveAttribute("aria-selected", "true");
    expect(generalTab).toHaveAttribute("aria-selected", "false");
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(screen.queryByTestId("settings-platform-currency")).toBeNull();
  });

  it("opens agent identification directly from ?tab=agent-identification and falls back for unknown tab", async () => {
    renderPage("/settings?tab=agent-identification");
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Agent Identification" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByTestId("settings-actions")).toBeNull();

    renderPage("/settings?tab=unknown-tab");
    expect(await screen.findAllByTestId("settings-platform-currency")).not.toHaveLength(0);
    const generalTabs = screen.getAllByRole("tab", { name: "General & Quota" });
    expect(generalTabs[generalTabs.length - 1]).toHaveAttribute("aria-selected", "true");
  });

  it("opens session identification directly from ?tab=session-identification and switches to agent identification", async () => {
    renderPage("/settings?tab=session-identification");
    expect(await screen.findByTestId("agent-session-save")).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Session Identification" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(screen.queryByTestId("settings-actions")).toBeNull();
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();

    await openTab("Agent Identification");
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(screen.queryByTestId("agent-session-save")).toBeNull();
  });

  it("saves only general fields from the general tab", async () => {
    renderPage();
    await selectOptionIn(await screen.findByTestId("settings-platform-currency"), "USD");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(putBodies).toHaveLength(1));
    const sent = putBodies[0];
    expect(Object.keys(sent).sort()).toEqual(GENERAL_PAYLOAD_KEYS);
    expect(sent.platform_currency).toBe("USD");
    expect(sent).not.toHaveProperty("smtp_host");
    expect(sent).not.toHaveProperty("agent_ua_rules");
    expect(sent).not.toHaveProperty("agent_identify_rules");
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
  });

  it("saves a changed quota unit with the hint and keeps other general fields", async () => {
    renderPage();
    const unit = await screen.findByTestId("settings-quota-unit");
    // TDesign Select 的选中标签映射在 effect 中填充，首帧读到的是原始 value；等待标签渲染完成再断言。
    await waitFor(() => expect(inputOf("settings-quota-unit")).toHaveValue("Tokens"));
    expect(
      screen.getByText("All budget rules must use this unit; clear all budget rules before switching"),
    ).toBeTruthy();

    await selectOptionIn(unit, "Amount");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(Object.keys(putBodies[0]).sort()).toEqual(GENERAL_PAYLOAD_KEYS);
    expect(putBodies[0].quota_unit).toBe("cost");

    // 再切回 Tokens：验证 canonical 值 token 往返（TDesign Select 显示的是 label）。
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toBeEnabled());
    await selectOptionIn(screen.getByTestId("settings-quota-unit"), "Tokens");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(putBodies).toHaveLength(2));
    expect(Object.keys(putBodies[1]).sort()).toEqual(GENERAL_PAYLOAD_KEYS);
    expect(putBodies[1].quota_unit).toBe("token");
  });

  it("saves cost alert settings from the general tab subset", async () => {
    renderPage();
    await screen.findByTestId("settings-cost-alert-enabled");
    expect(checkboxOf("settings-cost-alert-enabled").checked).toBe(true);
    expect(inputOf("settings-cost-burn-threshold-percent").value).toBe("90");
    expect(inputOf("settings-cost-spike-multiplier").value).toBe("2");
    expect(inputOf("settings-cost-spike-min-amount").value).toBe("1");
    expect(screen.getByText("Cost alerts")).toBeTruthy();

    await clickCheckbox("Enable cost alerts");
    await changeInput(screen.getByTestId("settings-cost-burn-threshold-percent"), "80");
    await changeInput(screen.getByTestId("settings-cost-spike-multiplier"), "3.5");
    await changeInput(screen.getByTestId("settings-cost-spike-min-amount"), "500");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(putBodies[0]).toMatchObject({
      cost_alert_enabled: false,
      cost_burn_threshold_percent: 80,
      cost_spike_multiplier: 3.5,
      cost_spike_min_amount: 500,
    });
    expect(Object.keys(putBodies[0]).sort()).toEqual(GENERAL_PAYLOAD_KEYS);
  });

  it("sends a test email to the given address and reports success", async () => {
    renderPage();
    expect(await screen.findByRole("tab", { name: "General & Quota" })).toHaveAttribute("aria-selected", "true");
    const to = await screen.findByTestId("settings-test-email-to");
    expect(screen.getByTestId("settings-send-test-email")).toBeTruthy();
    await changeInput(to, "admin@example.com");
    fireEvent.click(screen.getByTestId("settings-send-test-email"));

    await waitFor(() => {
      expect(vi.mocked(api)).toHaveBeenCalledWith("/admin/settings/test-email", {
        method: "POST",
        body: JSON.stringify({ to: "admin@example.com" }),
      });
    });
    expect(await screen.findByRole("status")).toHaveTextContent("Test email sent");
  });

  it("reports a failed test email", async () => {
    testEmailFailure = "smtp is not configured";
    renderPage();
    const to = await screen.findByTestId("settings-test-email-to");
    await changeInput(to, "admin@example.com");
    fireEvent.click(screen.getByTestId("settings-send-test-email"));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Test email failed");
    expect(alert).toHaveTextContent("smtp is not configured");
  });

  it("keeps unsaved edits when the settings query refetches a fresh object", async () => {
    const client = renderPage();
    await selectOptionIn(await screen.findByTestId("settings-platform-currency"), "USD");
    expect(inputOf("settings-platform-currency")).toHaveValue("USD");

    client.setQueryData(["settings"], { ...storedSettings, platform_currency: "CNY" });
    await waitFor(() =>
      expect(inputOf("settings-platform-currency")).toHaveValue("USD"),
    );

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(inputOf("settings-platform-currency")).toHaveValue("CNY"),
    );
  });

  it("renders rules, inline icon controls, tester and samples on agent-identification without the global save bar", async () => {
    renderPage();
    await openTab("Agent Identification");

    expect(await screen.findByTestId("agent-identify-add")).toBeTruthy();
    expect(await screen.findAllByTestId("agent-identify-rule-row")).toHaveLength(1);
    expect(screen.getByTestId("agent-identify-save")).toBeTruthy();
    expect(screen.getByTestId("agent-identify-icon")).toBeTruthy();
    expect(screen.queryByTestId("agent-profile-add")).toBeNull();
    expect(screen.getByTestId("agent-identify-test-run")).toBeTruthy();
    expect(await screen.findByTestId("agent-ua-samples")).toBeTruthy();
    expect(screen.queryByTestId("settings-actions")).toBeNull();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(screen.getByRole("tab", { name: "Agent Identification" })).toHaveAttribute("aria-selected", "true");
  });

  it("saves rules and rule-derived profiles from the agent-identification tab and refreshes samples", async () => {
    renderPage("/settings?tab=agent-identification");
    const saveRules = await screen.findByTestId("agent-identify-save");
    await screen.findByTestId("agent-ua-samples-refresh");
    const sampleCalls = () =>
      vi.mocked(api).mock.calls.filter(([path]) => path === "/admin/settings/agent-ua-samples");
    await waitFor(() => expect(sampleCalls().length).toBe(1));

    fireEvent.click(screen.getByTestId("agent-identify-add"));
    const patterns = screen.getAllByTestId("agent-identify-pattern");
    await changeInput(patterns[patterns.length - 1], "^hermes");
    const names = screen.getAllByTestId("agent-identify-name");
    await changeInput(names[names.length - 1], "hermes");

    fireEvent.click(saveRules);

    await waitFor(() => expect(putBodies).toHaveLength(1));
    await waitFor(() => expect(profilePutBodies).toEqual([[]]));
    expect(Object.keys(putBodies[0])).toEqual(["agent_identify_rules"]);
    expect(putBodies[0].agent_identify_rules).toEqual([
      { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
      { source: "header", header: "User-Agent", pattern: "^hermes", name: "hermes" },
    ]);
    await waitFor(() => expect(sampleCalls().length).toBeGreaterThan(1));
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
    expect(putBodies).toHaveLength(1);
  });

  it("on agent-identification page with pending GET never shows an enabled rule save button, then renders editor after resolve", async () => {
    let resolveGet: ((s: Settings) => void) | undefined;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings") {
        return new Promise<Settings>((resolve) => {
          resolveGet = resolve;
        });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { profiles: AgentProfile[] };
        profilePutBodies.push(body.profiles);
        return Promise.resolve({ profiles: body.profiles });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderPage("/settings?tab=agent-identification");
    await waitFor(() => expect(resolveGet).toBeDefined());
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();
    expect(screen.queryByTestId("agent-workdir-save")).toBeNull();
    expect(screen.queryByTestId("agent-session-save")).toBeNull();
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
    expect(putBodies).toHaveLength(0);

    await act(async () => {
      resolveGet?.({ ...storedSettings });
    });
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(await screen.findByTestId("agent-workdir-save")).toBeTruthy();
    expect(screen.queryByTestId("agent-session-save")).toBeNull();
    expect(await screen.findAllByTestId("agent-identify-rule-row")).toHaveLength(1);
    expect(putBodies).toHaveLength(0);
  });

  it("renders workdir rules editor on agent-identification with suggested agents from identification rules", async () => {
    storedSettings.agent_workdir_rules = [{ agent: "codex", pattern: "<cwd>([^<]+)</cwd>" }];
    storedSettings.agent_identify_rules = [
      { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
    ];
    renderPage("/settings?tab=agent-identification");

    expect(await screen.findByTestId("agent-workdir-save")).toBeTruthy();
    expect(screen.getByText("Working Directory Rules")).toBeTruthy();
    expect(await screen.findAllByTestId("agent-workdir-row")).toHaveLength(1);

    expect(inputOf("agent-workdir-agent").value).toBe("codex");
    expect(inputOf("agent-workdir-pattern").value).toBe("<cwd>([^<]+)</cwd>");
    await changeInput(screen.getByTestId("agent-workdir-agent"), "");
    await waitFor(() => {
      const options = Array.from(document.querySelectorAll(".t-select__list .t-select-option")).map((el) =>
        (el.textContent ?? "").trim(),
      );
      expect(options).toEqual(["openclaw"]);
    });
    expect(screen.getByTestId("agent-workdir-add")).toBeTruthy();
  });

  it("saves only agent_workdir_rules from the workdir editor and refreshes the draft from the response", async () => {
    const serverRules = [
      { agent: "codex", pattern: "<cwd>([^<]+)</cwd>" },
      { agent: "kilo-code", pattern: "(?m)^Working directory: ([^\\n]+)" },
    ];
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings, agent_workdir_rules: serverRules });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderPage("/settings?tab=agent-identification");
    const save = await screen.findByTestId("agent-workdir-save");
    fireEvent.click(screen.getByTestId("agent-workdir-add"));
    await changeInput(screen.getByTestId("agent-workdir-agent"), "codex");
    await changeInput(screen.getByTestId("agent-workdir-pattern"), "<cwd>([^<]+)</cwd>");
    fireEvent.click(save);

    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(Object.keys(putBodies[0])).toEqual(["agent_workdir_rules"]);
    expect(putBodies[0].agent_workdir_rules).toEqual([
      { agent: "codex", pattern: "<cwd>([^<]+)</cwd>" },
    ]);
    await waitFor(() => expect(screen.getAllByTestId("agent-workdir-row")).toHaveLength(2));
    expect(inputIn(screen.getAllByTestId("agent-workdir-agent")[0]).value).toBe("codex");
    expect(inputIn(screen.getAllByTestId("agent-workdir-agent")[1]).value).toBe("kilo-code");
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
    expect(putBodies).toHaveLength(1);
  });

  it("keeps the workdir draft and reports the error when saving fails", async () => {
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        return Promise.reject(
          new Error("400 agent_workdir_rules[0].pattern must contain exactly one capture group"),
        );
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderPage("/settings?tab=agent-identification");
    const save = await screen.findByTestId("agent-workdir-save");
    fireEvent.click(screen.getByTestId("agent-workdir-add"));
    await changeInput(screen.getByTestId("agent-workdir-agent"), "codex");
    await changeInput(screen.getByTestId("agent-workdir-pattern"), "<cwd>");
    fireEvent.click(save);

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "agent_workdir_rules[0].pattern must contain exactly one capture group",
    );
    expect(screen.queryByText("Saved")).toBeNull();
    await waitFor(() => expect(screen.getAllByTestId("agent-workdir-row")).toHaveLength(1));
    expect(inputOf("agent-workdir-agent").value).toBe("codex");
    expect(inputOf("agent-workdir-pattern").value).toBe("<cwd>");
  });


  it("renders session rules editor with suggested agents and session/parent headers", async () => {
    storedSettings.session_identify_rules = [
      { agent: "opencode", header: "x-opencode-session-id", parent_header: "x-opencode-parent-session-id" },
      { parent_header: "x-parent-session-id" },
    ];
    storedSettings.agent_identify_rules = [
      { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
    ];
    renderPage("/settings?tab=session-identification");

    expect(await screen.findByTestId("agent-session-save")).toBeTruthy();
    expect(screen.getByText("Session Identification Rules")).toBeTruthy();
    expect(await screen.findAllByTestId("agent-session-row")).toHaveLength(2);

    expect(inputIn(screen.getAllByTestId("agent-session-agent")[0]).value).toBe("opencode");
    expect(inputIn(screen.getAllByTestId("agent-session-header")[0]).value).toBe("x-opencode-session-id");
    expect(inputIn(screen.getAllByTestId("agent-session-parent-header")[0]).value).toBe(
      "x-opencode-parent-session-id",
    );
    expect(inputIn(screen.getAllByTestId("agent-session-parent-header")[1]).value).toBe(
      "x-parent-session-id",
    );
    await changeInput(screen.getAllByTestId("agent-session-agent")[0], "");
    await waitFor(() => {
      const options = Array.from(document.querySelectorAll(".t-select__list .t-select-option")).map((el) =>
        (el.textContent ?? "").trim(),
      );
      expect(options).toEqual(["openclaw"]);
    });
  });

  it("saves only session_identify_rules, supports reordering and refreshes the draft from the response", async () => {
    const serverRules = [
      { parent_header: "x-parent-session-id" },
      { agent: "opencode", header: "x-opencode-session-id", parent_header: "x-opencode-parent-session-id" },
    ];
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings, session_identify_rules: serverRules });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderPage("/settings?tab=session-identification");
    const save = await screen.findByTestId("agent-session-save");
    fireEvent.click(screen.getByTestId("agent-session-add"));
    await changeInput(screen.getByTestId("agent-session-agent"), "opencode");
    await changeInput(screen.getByTestId("agent-session-header"), "x-opencode-session-id");
    await changeInput(screen.getByTestId("agent-session-parent-header"), "x-opencode-parent-session-id");
    fireEvent.click(screen.getByTestId("agent-session-add"));
    await changeInput(screen.getAllByTestId("agent-session-parent-header")[1], "x-parent-session-id");
    fireEvent.click(screen.getAllByTestId("agent-session-up")[1]);
    fireEvent.click(save);

    await waitFor(() => expect(putBodies).toHaveLength(1));
    expect(Object.keys(putBodies[0])).toEqual(["session_identify_rules"]);
    expect(putBodies[0].session_identify_rules).toEqual([
      { agent: "", header: "", parent_header: "x-parent-session-id" },
      { agent: "opencode", header: "x-opencode-session-id", parent_header: "x-opencode-parent-session-id" },
    ]);
    await waitFor(() => expect(screen.getAllByTestId("agent-session-row")).toHaveLength(2));
    expect(inputIn(screen.getAllByTestId("agent-session-parent-header")[0]).value).toBe(
      "x-parent-session-id",
    );
    expect(inputIn(screen.getAllByTestId("agent-session-header")[1])).toHaveValue("x-opencode-session-id");
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
    expect(putBodies).toHaveLength(1);
  });

  it("keeps the session draft and reports the error when saving fails", async () => {
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        return Promise.reject(
          new Error("400 session_identify_rules[0].header or .parent_header must be set"),
        );
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderPage("/settings?tab=session-identification");
    const save = await screen.findByTestId("agent-session-save");
    fireEvent.click(screen.getByTestId("agent-session-add"));
    await changeInput(screen.getByTestId("agent-session-agent"), "opencode");
    fireEvent.click(save);

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "session_identify_rules[0].header or .parent_header must be set",
    );
    expect(screen.queryByText("Saved")).toBeNull();
    await waitFor(() => expect(screen.getAllByTestId("agent-session-row")).toHaveLength(1));
    expect(inputOf("agent-session-agent").value).toBe("opencode");
  });

  it("AgentIdentificationTab gates rule editor while settings GET is pending and saves loaded rules (not []) after resolve", async () => {
    let resolveGet: ((s: Settings) => void) | undefined;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings") {
        return new Promise<Settings>((resolve) => {
          resolveGet = resolve;
        });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { profiles: AgentProfile[] };
        profilePutBodies.push(body.profiles);
        return Promise.resolve({ profiles: body.profiles });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderAgentTab();
    await waitFor(() => expect(resolveGet).toBeDefined());
    expect(await screen.findByRole("status")).toBeTruthy();
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();
    expect(screen.queryByTestId("agent-identify-add")).toBeNull();
    expect(screen.queryByTestId("agent-identify-icon")).toBeNull();
    expect(putBodies).toHaveLength(0);

    await act(async () => {
      resolveGet?.({ ...storedSettings });
    });
    const saveBtn = await screen.findByTestId("agent-identify-save");
    expect(await screen.findAllByTestId("agent-identify-rule-row")).toHaveLength(1);
    fireEvent.click(saveBtn);
    await waitFor(() => expect(putBodies).toHaveLength(1));
    await waitFor(() => expect(profilePutBodies).toEqual([[]]));
    expect(putBodies[0]).toEqual({
      agent_identify_rules: [{ source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" }],
    });
  });

  it("AgentIdentificationTab shows error without rule save button when GET rejects and recovers on retry", async () => {
    let getAttempts = 0;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings") {
        getAttempts += 1;
        if (getAttempts === 1) return Promise.reject(new Error("500 settings unavailable"));
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderAgentTab();
    expect(await screen.findByRole("alert")).toHaveTextContent("500 settings unavailable");
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();
    expect(screen.queryByTestId("agent-identify-add")).toBeNull();
    expect(putBodies).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(await screen.findAllByTestId("agent-identify-rule-row")).toHaveLength(1);
    expect(putBodies).toHaveLength(0);
  });

  it("SessionIdentificationTab shows error without rule save button when GET rejects and recovers on retry", async () => {
    storedSettings.session_identify_rules = [{ agent: "opencode", header: "x-opencode-session-id" }];
    let getAttempts = 0;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        putBodies.push(JSON.parse(String(init.body)));
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings") {
        getAttempts += 1;
        if (getAttempts === 1) return Promise.reject(new Error("500 settings unavailable"));
        return Promise.resolve({ ...storedSettings });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderSessionTab();
    expect(await screen.findByRole("alert")).toHaveTextContent("500 settings unavailable");
    expect(screen.queryByTestId("agent-session-save")).toBeNull();
    expect(putBodies).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByTestId("agent-session-save")).toBeTruthy();
    expect(await screen.findAllByTestId("agent-session-row")).toHaveLength(1);
    expect(putBodies).toHaveLength(0);
  });

  it("saves icon configured inline, shares it across duplicate names and drops orphan profiles", async () => {
    storedSettings.agent_identify_rules = [
      { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
      { source: "header", header: "User-Agent", pattern: "^openclaw2", name: "openclaw" },
    ];
    storedProfiles = [
      { name: "orphan", icon: "builtin:pi" },
      { name: "openclaw", icon: "builtin:pi" },
    ];
    renderPage("/settings?tab=agent-identification");

    await waitFor(() => expect(screen.getAllByTestId("agent-identify-rule-row")).toHaveLength(2));
    expect(rowBrandIcon(0)).toBe("pi");
    expect(rowBrandIcon(1)).toBe("pi");
    expect(screen.getAllByTestId("agent-identify-shared-icon-hint")).toHaveLength(2);

    fireEvent.click(screen.getAllByTestId("agent-identify-icon")[0]);
    fireEvent.click(screen.getByTestId("agent-identify-icon-option-codex"));
    fireEvent.click(screen.getByTestId("agent-identify-icon-done"));
    await waitFor(() => {
      expect(rowBrandIcon(0)).toBe("codex");
      expect(rowBrandIcon(1)).toBe("codex");
    });

    fireEvent.click(screen.getByTestId("agent-identify-save"));
    await waitFor(() => expect(putBodies).toHaveLength(1));
    await waitFor(() => expect(profilePutBodies).toHaveLength(1));
    expect(putBodies[0]).toEqual({
      agent_identify_rules: [
        { source: "header", header: "User-Agent", pattern: "^openclaw", name: "openclaw" },
        { source: "header", header: "User-Agent", pattern: "^openclaw2", name: "openclaw" },
      ],
    });
    expect(profilePutBodies[0]).toEqual([{ name: "openclaw", icon: "builtin:codex" }]);
    const calls = vi.mocked(api).mock.calls;
    const settingsPutIndex = calls.findIndex(([p, i]) => p === "/admin/settings" && i?.method === "PUT");
    const profilesPutIndex = calls.findIndex(
      ([p, i]) => p === "/admin/settings/agent-profiles" && i?.method === "PUT",
    );
    expect(settingsPutIndex).toBeGreaterThanOrEqual(0);
    expect(profilesPutIndex).toBeGreaterThan(settingsPutIndex);
  });

  it("gates save while agent-icons GET is pending and recovers after retry on failure", async () => {
    let rejectIcons: ((error: Error) => void) | undefined;
    let iconAttempts = 0;
    vi.mocked(api).mockImplementation((path: string) => {
      if (path === "/admin/settings") {
        return Promise.resolve({ ...storedSettings });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        iconAttempts += 1;
        if (iconAttempts === 1) {
          return new Promise((_, reject) => {
            rejectIcons = reject;
          });
        }
        return Promise.resolve({ profiles: [] });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderAgentTab();
    await waitFor(() => expect(rejectIcons).toBeDefined());
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();
    expect(putBodies).toHaveLength(0);
    expect(profilePutBodies).toHaveLength(0);

    await act(async () => {
      rejectIcons?.(new Error("500 icons unavailable"));
    });
    expect(await screen.findByRole("alert")).toHaveTextContent("500 icons unavailable");
    expect(screen.queryByTestId("agent-identify-save")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByTestId("agent-identify-save")).toBeTruthy();
    expect(putBodies).toHaveLength(0);
    expect(profilePutBodies).toHaveLength(0);
  });

  it("omits icons of rules without a name from the saved profiles", async () => {
    storedSettings.agent_identify_rules = [
      { source: "header", header: "User-Agent", pattern: "^(openclaw)", name: "openclaw" },
    ];
    storedProfiles = [{ name: "openclaw", icon: "builtin:pi" }];
    renderAgentTab();
    await screen.findAllByTestId("agent-identify-rule-row");

    await changeInput(screen.getByTestId("agent-identify-name"), "");
    expect(screen.queryByTestId("agent-identify-icon")).toBeNull();
    expect(screen.getByTestId("agent-identify-icon-placeholder")).toBeInTheDocument();

    fireEvent.click(screen.getByTestId("agent-identify-save"));
    await waitFor(() => expect(putBodies).toHaveLength(1));
    await waitFor(() => expect(profilePutBodies).toHaveLength(1));
    expect(putBodies[0].agent_identify_rules).toEqual([
      { source: "header", header: "User-Agent", pattern: "^(openclaw)" },
    ]);
    expect(profilePutBodies[0]).toEqual([]);
  });

  it("keeps draft and retries both PUTs when profiles PUT fails after rules PUT", async () => {
    let profileAttempts = 0;
    vi.mocked(api).mockImplementation((path: string, init?: RequestInit) => {
      if (path === "/admin/settings" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Partial<Settings>;
        putBodies.push(body as Record<string, unknown>);
        return Promise.resolve({ ...storedSettings, ...body });
      }
      if (path === "/admin/settings/agent-ua-samples") {
        return Promise.resolve({ samples: [], rule_count: 0, limit: 2000 });
      }
      if (path === "/api/user/agent-icons") {
        return Promise.resolve({ profiles: [] });
      }
      if (path === "/admin/settings/agent-profiles" && init?.method === "PUT") {
        profileAttempts += 1;
        if (profileAttempts === 1) return Promise.reject(new Error("profile save failed"));
        const body = JSON.parse(String(init.body)) as { profiles: AgentProfile[] };
        profilePutBodies.push(body.profiles);
        return Promise.resolve({ profiles: body.profiles });
      }
      return Promise.resolve({ ...storedSettings });
    });

    renderAgentTab();
    await screen.findAllByTestId("agent-identify-rule-row");
    fireEvent.click(screen.getByTestId("agent-identify-save"));

    expect(await screen.findByRole("alert")).toHaveTextContent("profile save failed");
    expect(screen.queryByText("Saved")).toBeNull();
    expect(screen.getAllByTestId("agent-identify-rule-row")).toHaveLength(1);
    await waitFor(() => expect(putBodies).toHaveLength(1));

    fireEvent.click(screen.getByTestId("agent-identify-save"));
    await waitFor(() => expect(putBodies).toHaveLength(2));
    await waitFor(() => expect(profilePutBodies).toHaveLength(1));
    expect(putBodies[1]).toHaveProperty("agent_identify_rules");
    expect(await screen.findByRole("status")).toHaveTextContent("Saved");
  });
});
