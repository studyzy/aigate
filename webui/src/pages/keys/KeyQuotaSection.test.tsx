// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { ApiKey } from "@/api/types";
import { setLang, translate } from "@/i18n";
import { api } from "@/lib/api";
import { selectOptionDisabled, selectOptionIn } from "@/test/tdesign";

import { KeyQuotaSection } from "./KeyQuotaSection";

const FIX = vi.hoisted(() => {
  const keyUsage = {
    rule_index: 0,
    mode: "month",
    limit: 500000,
    unit: "token",
    used: "123000",
    active: true,
    period_start: null,
    period_end: null,
  };
  const ownerUsage = { ...keyUsage, limit: 900000, used: "400000" };
  const budgets = {
    global: [],
    groups: [],
    users: [{ user_id: 42, usages: [ownerUsage] }],
    keys: [
      { api_key_id: 7, usages: [keyUsage] },
      { api_key_id: 99, usages: [{ ...ownerUsage, used: "888888" }] },
    ],
  };
  const defaultUsers = {
    users: [{ id: 42, username: "alice", token_quota_rules: '[{"mode":"month","limit":900000}]', group_id: 3 }],
  };
  const settings = { platform_currency: "USD", default_token_quota_rules: "[]" };
  const groups = { user_groups: [{ id: 3, name: "g", token_quota_rules: "" }] };
  const state: { users: unknown; projects: unknown; groups: unknown; ownerUsages: unknown } = {
    users: defaultUsers,
    projects: { projects: [] },
    groups,
    ownerUsages: [ownerUsage],
  };
  const apiKey = {
    id: 7,
    name: "key-a",
    user_id: 42,
    group_id: 3,
    proxy_token_prefix: "sk-abc",
    max_tokens: 0,
    token_quota_rules: '[{"mode":"month","limit":500000}]',
    rpm_limit: 0,
    tpm_limit: 0,
    max_parallel_requests: 0,
    model_rpm_limit: {},
    model_tpm_limit: {},
    enabled: true,
    expires_at: null,
    expired_at: null,
    created_at: "",
    updated_at: "",
    bindings: [],
  };
  return { keyUsage, ownerUsage, budgets, defaultUsers, settings, groups, state, apiKey };
});

// 只替身网络边界：组件仍走真实的 useQuery / QuotaDrawer / i18n。
vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: RequestInit) => {
    if (init?.method === "PUT") return Promise.resolve({});
    if (path === "/admin/usage/budgets") return Promise.resolve(FIX.budgets);
    if (path === "/api/user/quota?user_id=42") return Promise.resolve({ user_id: 42, usages: FIX.state.ownerUsages });
    if (path === "/admin/users") return Promise.resolve(FIX.state.users);
    if (path === "/admin/projects") return Promise.resolve(FIX.state.projects);
    if (path === "/admin/user-groups") return Promise.resolve(FIX.state.groups);
    if (path === "/admin/settings") return Promise.resolve(FIX.settings);
    return Promise.resolve({});
  }),
}));

function renderSection(overrides: Partial<ApiKey> = {}, ownerName = "alice", withProbes = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const keyProbe = vi.fn().mockResolvedValue(FIX.apiKey);
  const keysProbe = vi.fn().mockResolvedValue({ keys: [] });

  // 活动观察者让失效后的重取可被观测，而不是只断言 invalidateQueries 被调过。
  function Probes() {
    useQuery({ queryKey: ["key", 7], queryFn: keyProbe });
    useQuery({ queryKey: ["keys"], queryFn: keysProbe });
    return null;
  }

  const view = render(
    <QueryClientProvider client={client}>
      {withProbes ? <Probes /> : null}
      <KeyQuotaSection apiKey={{ ...FIX.apiKey, ...overrides } as ApiKey} ownerName={ownerName} />
    </QueryClientProvider>,
  );
  return { ...view, keyProbe, keysProbe };
}

function putCall() {
  return vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/keys/7" && init?.method === "PUT");
}

function budgetCalls() {
  return vi.mocked(api).mock.calls.filter(([path]) => path === "/admin/usage/budgets").length;
}

describe("KeyQuotaSection", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    FIX.state.users = FIX.defaultUsers;
    FIX.state.projects = { projects: [] };
    FIX.state.groups = FIX.groups;
    FIX.state.ownerUsages = [FIX.ownerUsage];
  });

  it("shows key rules as the main quota and owner usage as a side hint", async () => {
    renderSection();

    expect(await screen.findByText(/123,000 \/ 500,000/)).toBeTruthy();
    expect(screen.getByText(/Key rules/)).toBeTruthy();
    expect(screen.getByText("Owner (alice) quota remaining")).toBeTruthy();
    expect(screen.getByText(/400,000 \/ 900,000/)).toBeTruthy();
    expect(screen.getByText(translate("en", "key.summary.ownerUsageHint"))).toBeTruthy();
    expect(screen.queryByText(/888,888/)).toBeNull();
  });

  it("falls back to owner rules when the key has no rules", async () => {
    renderSection({ token_quota_rules: "" });

    expect(await screen.findByText(/400,000 \/ 900,000/)).toBeTruthy();
    expect(screen.getByText(/Personal rules/)).toBeTruthy();
    expect(screen.getByText(translate("en", "key.summary.noKeyRules"))).toBeTruthy();
    expect(screen.queryByText("Owner (alice) quota remaining")).toBeNull();
    expect(screen.queryByText(/123,000 \/ 500,000/)).toBeNull();
  });

  it("marks an explicitly unlimited key and still shows the inherited owner rules", async () => {
    renderSection({ token_quota_rules: "[]" });

    expect(await screen.findByText(translate("en", "key.summary.explicitUnlimited"))).toBeTruthy();
    expect(screen.getByText(/400,000 \/ 900,000/)).toBeTruthy();
    expect(screen.getByText(/Personal rules/)).toBeTruthy();
    expect(screen.queryByText(translate("en", "key.summary.noKeyRules"))).toBeNull();
  });

  it("treats invalid key rules as unconfigured without leaking them into the drawer", async () => {
    renderSection({ token_quota_rules: "not-json" });

    expect(await screen.findByText(translate("en", "key.summary.noKeyRules"))).toBeTruthy();
    expect(screen.getByText(/400,000 \/ 900,000/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Edit quota" }));
    expect((await screen.findByLabelText("Policy") as HTMLInputElement).value).toBe("Inherit default");
    expect(screen.queryByRole("alert")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(putCall()).toBeTruthy());
    expect(JSON.parse(String(putCall()?.[1]?.body))).toEqual({
      token_quota_rules: "",
      rpm_limit: 0,
      tpm_limit: 0,
      max_parallel_requests: 0,
    });
  });

  it("reads owner rules from projects when the owner is a project", async () => {
    FIX.state.users = { users: [] };
    FIX.state.projects = {
      projects: [{ id: 42, name: "proj-a", token_quota_rules: '[{"mode":"month","limit":900000}]', group_id: 3 }],
    };

    const fallback = renderSection({ token_quota_rules: "" }, "proj-a");
    expect(await screen.findByText(/Personal rules/)).toBeTruthy();
    expect(screen.getByText(/400,000 \/ 900,000/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Edit quota" }));
    await selectOptionIn(await screen.findByLabelText("Policy") as HTMLElement, "Custom rules");
    expect((screen.getByLabelText(/^Limit/) as HTMLInputElement).value).toBe("900000");
    fallback.unmount();

    renderSection({}, "proj-a");
    expect(await screen.findByText("Owner (proj-a) quota remaining")).toBeTruthy();
  });

  it("uses the owner's current group rules after the owner changed groups", async () => {
    // 密钥的 group_id 仍是旧组 3；/api/user/quota 按所有者当前组 9 解析规则链。
    FIX.state.users = { users: [{ id: 42, username: "alice", token_quota_rules: "", group_id: 9 }] };
    FIX.state.groups = {
      user_groups: [
        { id: 3, name: "old-group", token_quota_rules: '[{"mode":"month","limit":111111}]' },
        { id: 9, name: "new-group", token_quota_rules: '[{"mode":"month","limit":700000,"soft_limit":600000}]' },
      ],
    };
    FIX.state.ownerUsages = [{ ...FIX.ownerUsage, limit: 700000, used: "300000" }];

    renderSection({ token_quota_rules: "" });

    expect(await screen.findByText(/300,000 \/ 700,000/)).toBeTruthy();
    expect(screen.getByText(/Group default/)).toBeTruthy();
    expect(screen.queryByText(/Site default/)).toBeNull();
    expect(screen.queryByText(/111,111/)).toBeNull();
    // RuleUsageList 的软阈值必须来自当前组规则，且抽屉「继承→自定义」预填同一组规则。
    expect(screen.getByText(/Soft limit:/)).toBeTruthy();
    expect(screen.getByText(/600,000/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Edit quota" }));
    await selectOptionIn(await screen.findByLabelText("Policy") as HTMLElement, "Custom rules");
    expect((screen.getByLabelText(/^Limit/) as HTMLInputElement).value).toBe("700000");
  });

  it("saves only the four quota fields and refetches the affected queries", async () => {
    const { keyProbe, keysProbe } = renderSection({ token_quota_rules: "" }, "alice", true);
    expect(await screen.findByRole("button", { name: "Edit quota" })).toBeTruthy();
    expect(budgetCalls()).toBe(1);

    fireEvent.click(screen.getByRole("button", { name: "Edit quota" }));
    await selectOptionIn(await screen.findByLabelText("Policy") as HTMLElement, "Custom rules");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(putCall()).toBeTruthy());
    expect(JSON.parse(String(putCall()?.[1]?.body))).toEqual({
      token_quota_rules: '[{"mode":"month","limit":900000}]',
      rpm_limit: 0,
      tpm_limit: 0,
      max_parallel_requests: 0,
    });
    await waitFor(() => expect(keyProbe).toHaveBeenCalledTimes(2));
    expect(keysProbe).toHaveBeenCalledTimes(2);
    expect(budgetCalls()).toBe(2);
  });

  it("disables custom rules when the owner row cannot be found", async () => {
    FIX.state.users = { users: [] };
    FIX.state.projects = { projects: [] };
    renderSection();

    expect(await screen.findByText(/123,000 \/ 500,000/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Edit quota" }));

    expect(await screen.findByText(translate("en", "user.summary.inheritedUnavailable"))).toBeTruthy();
    expect(await selectOptionDisabled(screen.getByLabelText("Policy") as HTMLElement, "Custom rules")).toBe(true);
  });
});
