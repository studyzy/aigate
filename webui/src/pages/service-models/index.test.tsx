// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  ProviderModel,
  RouterStrategy,
  ServiceModel,
  ServiceModelTarget,
} from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { changeInput, pressEscape, selectOptionIn, selectOptionTexts } from "@/test/tdesign";

import { ServiceModelPage } from "./index";
import { defaultTiers } from "./tierConfig";

// 只替身网络边界：页面仍走真实的 useQuery / 抽屉 / i18n。
const SERVICE_MODEL: ServiceModel = {
  id: 5,
  name: "gpt-4o",
  name_key: "gpt-4o",
  display_name: "GPT-4o",
  description: "",
  enabled: true,
  mode: "chat",
  routing_strategy: "simple-shuffle",
  routing_strategy_args: "{}",
  context_window: 0,
  max_output_tokens: 0,
  supports_image: false,
  effort_levels: [],
  aliases: [],
  created_at: "",
  updated_at: "",
};

let SERVICE_MODELS: ServiceModel[] = [];

const UPSTREAM: ProviderModel = {
  id: 9,
  provider: "openai",
  model_id: "gpt-4o-2024",
  model_name: "GPT-4o snapshot",
  url: "https://api.openai.com/v1",
  credential_id: 1,
  protocol_types: ["openai-completions"],
  mode: "chat",
  billing_mode: "per_token",
  custom_http_headers: null,
  quota_day: 0,
  enabled: true,
  currency: "USD",
  enable_peak_pricing: false,
  use_upstream_cost: false,
  context_window: 0,
  max_output_tokens: 0,
  rpm_limit: 0,
  tpm_limit: 0,
  supports_image: false,
  effort_levels: [],
  current_price: null,
  created_at: "",
  updated_at: "",
};

// 策略按名字排序下发（cost-based 在前，simple-shuffle 不在首位）：
// 默认策略必须显式选中 simple-shuffle，而不是无脑取第一个。
const STRATEGIES: RouterStrategy[] = [
  {
    name: "cost-based",
    category: "simple",
    title: "Cost-based routing",
    description: "",
    fields: [],
  },
  {
    name: "decision",
    category: "auto",
    title: "Decision model routing",
    description: "",
    fields: [
      {
        key: "decision_model_id",
        type: "model",
        model_mode: "decisions",
        title: "Decision model",
        required: true,
      },
      { key: "tiers", type: "json", title: "Tiers", required: true },
      { key: "fallback_tier", type: "string", title: "Fallback tier", required: true },
      { key: "default_model_id", type: "model", model_mode: "chat", title: "Default model" },
    ],
  },
  {
    name: "keyword",
    category: "auto",
    title: "Keyword routing",
    description: "",
    fields: [{ key: "rules", type: "keyword_rules", title: "Keyword rules", required: true }],
    candidate_source: "derived",
  },
  {
    name: "llm",
    category: "auto",
    title: "LLM routing",
    description: "",
    fields: [
      { key: "llm_model_id", type: "model", model_mode: "chat", title: "LLM model", required: true },
      { key: "max_candidates", type: "int", title: "Max candidates", default: 8 },
      { key: "max_chars", type: "int", title: "Prompt budget (chars)", default: 8000 },
      { key: "timeout_ms", type: "int", title: "Routing timeout (ms)", default: 3000 },
      { key: "cooldown_seconds", type: "int", title: "Circuit cooldown (s)", default: 30 },
    ],
  },
  {
    name: "simple-shuffle",
    category: "simple",
    title: "Weighted shuffle",
    description: "",
    fields: [
      { key: "weights", type: "json", title: "Weights", default: {} },
      // 未知 json key 仍走文本域：保证通用 json 编辑能力不随 weights 可视化而丢失。
      { key: "preferences", type: "json", title: "Preferences", default: {} },
      { key: "default_weight", type: "int", title: "Default weight", default: 1, min: 1, max: 10000 },
    ],
  },
];

let TARGETS: ServiceModelTarget[] = [];
let UPSTREAMS: ProviderModel[] = [];
// TARGETS_PENDING 时 /targets 永不 resolve（模拟加载中）；TARGETS_ERROR 时 GET /targets 拒绝（模拟失败）。
let TARGETS_PENDING = false;
let TARGETS_ERROR = false;

// DECISION_UPSTREAM 是决策协议的上游行：决策模型下拉只列 decisions 模式的行，普通 #9 选不到。
const DECISION_UPSTREAM: ProviderModel = {
  ...UPSTREAM,
  id: 21,
  model_id: "decider",
  model_name: "Decision Judge",
  credential_id: 0,
  protocol_types: ["openai-decisions"],
  mode: "decisions",
};

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: { method?: string; body?: string }) => {
    const url = String(path).split("?")[0];
    if (url === "/admin/service-models" && !init?.method) {
      return Promise.resolve({ service_models: SERVICE_MODELS });
    }
    if (url === "/admin/service-models" && init?.method === "POST") {
      return Promise.resolve({ id: 77 });
    }
    if (url === "/admin/service-models/strategies") return Promise.resolve({ strategies: STRATEGIES });
    if (url === "/admin/provider-models") return Promise.resolve({ models: UPSTREAMS });
    if (url === "/admin/credentials") {
      return Promise.resolve({ credentials: [{ id: 1, name: "cred-one" }] });
    }
    const targetRoute = /^\/admin\/service-models\/(\d+)\/targets(?:\/(\d+))?$/.exec(url);
    if (targetRoute) {
      const serviceModelID = Number(targetRoute[1]);
      const targetID = targetRoute[2] ? Number(targetRoute[2]) : null;
      const method = init?.method ?? "GET";
      if (method === "GET") {
        if (TARGETS_ERROR) return Promise.reject(new Error("targets exploded"));
        if (TARGETS_PENDING) return new Promise(() => {});
        return Promise.resolve({
          targets: TARGETS.filter((target) => target.service_model_id === serviceModelID),
        });
      }
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
      if (method === "POST") {
        const created = {
          id: TARGETS.reduce((max, target) => Math.max(max, target.id), 0) + 1,
          service_model_id: serviceModelID,
          provider_model_id: Number(body.provider_model_id),
          priority: Number(body.priority ?? 0),
          enabled: body.enabled !== false,
          tier: typeof body.tier === "string" ? body.tier : "",
          auto_created: false,
          created_at: "",
          updated_at: "",
        };
        TARGETS = [...TARGETS, created];
        return Promise.resolve(created);
      }
      if (method === "PUT" && targetID !== null) {
        TARGETS = TARGETS.map((target) =>
          target.id === targetID
            ? {
                ...target,
                ...(body.tier !== undefined ? { tier: String(body.tier) } : {}),
                ...(body.priority !== undefined ? { priority: Number(body.priority) } : {}),
                ...(body.enabled !== undefined ? { enabled: Boolean(body.enabled) } : {}),
              }
            : target,
        );
        return Promise.resolve(TARGETS.find((target) => target.id === targetID));
      }
      if (method === "DELETE" && targetID !== null) {
        TARGETS = TARGETS.filter((target) => target.id !== targetID);
        return Promise.resolve({});
      }
    }
    return Promise.resolve({});
  }),
}));

/** callBodies 取所有命中 path/method 的请求体。 */
function callBodies(path: string, method: string): Record<string, unknown>[] {
  return vi
    .mocked(api)
    .mock.calls.filter(([p, init]) => String(p) === path && init?.method === method)
    .map(([, init]) => JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <ServiceModelPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** putCalls 返回对某条候选边的全部 PUT 请求体。 */
function putCalls(targetID: number): Record<string, unknown>[] {
  return callBodies("/admin/service-models/5/targets/" + targetID, "PUT");
}

// TDesign Input/Select 的 data-testid 落在页面外层容器 div 上，真实 input 在其内部。
function inputOf(el: HTMLElement): HTMLInputElement {
  return (el.matches("input, textarea") ? el : el.querySelector("input, textarea")) as HTMLInputElement;
}

// pickProvider 按候选上游标签末尾的 (#id) 选中 TDesign Select 选项。
async function pickProvider(scope: ReturnType<typeof within>, testId: string, value: string) {
  await selectOptionIn(scope.getByTestId(testId), new RegExp("\\(#" + value + "\\)$"));
}

// waitPanelsClosed 等 TDesign Select 下拉面板完全卸载，避免下一个 selectOptionTexts 读到上一个面板的选项。
async function waitPanelsClosed() {
  await waitFor(() => expect(document.querySelectorAll(".t-select-option").length).toBe(0));
}

/**
 * openNewDrawer 等策略目录就绪后再点新建。
 * 「New model service」在 strategies 加载完成前是禁用的（没有策略就配不出表单），
 * 直接 click 会在禁用态空点一下。
 * 自动 Tab 为空时页头按钮与空态入口按钮同名，按 testid 只取页头按钮。
 */
async function openNewDrawer(category: "simple" | "auto" = "simple") {
  fireEvent.click(await screen.findByTestId("service-model-tab-" + category));
  const button = await screen.findByTestId("service-model-new");
  await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
  fireEvent.click(button);
  return screen.findByRole("dialog", { name: "New model service" });
}

async function openRouting() {
  fireEvent.click(await screen.findByRole("button", { name: "Routing settings" }));
  return screen.findByRole("dialog", { name: /Routing settings/ });
}

/**
 * pickDecisionModel 选中决策模型下拉里的某个上游。
 * 下拉选项来自 /admin/provider-models 的异步查询，必须先等选项出现再 change。
 */
async function pickDecisionModel(scope: ReturnType<typeof within>, value: string) {
  await selectOptionIn(scope.getByTestId("strategy-field-decision_model_id"), new RegExp("^#" + value + " ·"));
}

describe("service model page", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    SERVICE_MODELS = [SERVICE_MODEL];
    UPSTREAMS = [UPSTREAM, DECISION_UPSTREAM];
    TARGETS_PENDING = false;
    TARGETS_ERROR = false;
    TARGETS = [
      {
        id: 21,
        service_model_id: 5,
        provider_model_id: 9,
        priority: 0,
        enabled: true,
        tier: "",
        auto_created: false,
        created_at: "",
        updated_at: "",
      },
    ];
    vi.mocked(api).mockClear();
  });

  it("offers routing settings, preview, edit and delete in that order", async () => {
    renderPage();
    await screen.findByText("GPT-4o");
    const buttons = screen
      .getAllByRole("button")
      .map((b) => b.textContent?.trim())
      .filter((name): name is string => !!name);
    const order = ["Routing settings", "Preview", "Edit", "Delete"].map((name) => buttons.indexOf(name));
    expect(order.every((idx) => idx >= 0)).toBe(true);
    expect([...order].sort((a, b) => a - b)).toEqual(order);
  });

  it("shows only basic info and capabilities in the edit drawer", async () => {
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit model service" });

    expect(within(dialog).getByTestId("service-model-name")).toBeTruthy();
    expect(within(dialog).getByTestId("service-model-display-name")).toBeTruthy();
    expect(within(dialog).getByTestId("service-model-capabilities")).toBeTruthy();
    expect(within(dialog).queryByTestId("service-model-strategy")).toBeNull();
    expect(within(dialog).queryByTestId("service-model-required-hint")).toBeNull();
    expect(within(dialog).queryByTestId(/^strategy-field-/)).toBeNull();
    expect(within(dialog).queryByTestId("new-target-add")).toBeNull();

    await changeInput(within(dialog).getByTestId("service-model-name"), "renamed");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));
    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as Record<string, unknown>;
      expect(body.name).toBe("renamed");
      // 编辑抽屉只管模型自身信息与能力：不能携带策略字段覆盖路由配置。
      expect(body).not.toHaveProperty("routing_strategy");
      expect(body).not.toHaveProperty("routing_strategy_args");
    });
  });

  it("submits comma-separated aliases when creating a model service", async () => {
    renderPage();
    const dialog = await openNewDrawer();
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-aliases");
    await changeInput(within(dialog).getByTestId("service-model-aliases"), "legacy, v1/x");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0];
      expect(body).toBeTruthy();
      expect(body?.aliases).toEqual(["legacy", "v1/x"]);
    });
  });

  it("prefills existing aliases in the edit drawer and PUTs the edited array", async () => {
    SERVICE_MODELS = [{ ...SERVICE_MODEL, aliases: ["legacy", "v1/x"] }];
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit model service" });

    const aliases = inputOf(within(dialog).getByTestId("service-model-aliases"));
    expect(aliases.value).toBe("legacy, v1/x");
    // 逗号与空格是草稿原文：解析时去空白、丢空项，顺序原样保留。
    await changeInput(aliases, " v2 , , legacy ");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      expect(puts[0].aliases).toEqual(["v2", "legacy"]);
    });
  });

  it("blocks saving until every required strategy field is filled", async () => {
    renderPage();
    // 简单 Tab 的下拉选不到 decision：自动 Tab 新建默认就是 decision。
    const dialog = await openNewDrawer("auto");

    await changeInput(within(dialog).getByTestId("service-model-name"), "gpt-4o-mini");
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;

    // 名字填了但 decision_model_id 仍是默认 0：Save 必须挡住（否则后端必然 400）。
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByTestId("service-model-required-hint").textContent).toContain("Decision model");

    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    await waitFor(() => expect(save.disabled).toBe(false));
    expect(within(dialog).queryByTestId("service-model-required-hint")).toBeNull();
  });

  it("accepts 128K shorthand for the declared capability limits", async () => {
    renderPage();
    const dialog = await openNewDrawer("auto");

    const context = inputOf(within(dialog).getByTestId("service-model-context-window"));
    // 受控输入保留用户键入的原文，简写才有机会敲完。
    await changeInput(context, "128K");
    expect(context.value).toBe("128K");
    await changeInput(within(dialog).getByTestId("service-model-max-output-tokens"), "8K");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc");
    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { context_window: number; max_output_tokens: number }
        | undefined;
      expect(body).toBeTruthy();
      expect(body?.context_window).toBe(128000);
      expect(body?.max_output_tokens).toBe(8000);
    });
  });

  it("rejects an invalid token value and keeps Save disabled", async () => {
    renderPage();
    const dialog = await openNewDrawer("auto");

    await changeInput(within(dialog).getByTestId("service-model-name"), "svc");
    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    await waitFor(() => expect(save.disabled).toBe(false));

    await changeInput(within(dialog).getByTestId("service-model-context-window"), "abc");
    expect(within(dialog).getByText(/Enter a non-negative integer/)).toBeTruthy();
    expect(save.disabled).toBe(true);
  });

  it("keeps each capability input's error until that field is fixed", async () => {
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", { name: "Edit model service" });
    const context = inputOf(within(dialog).getByTestId("service-model-context-window"));
    const output = inputOf(within(dialog).getByTestId("service-model-max-output-tokens"));
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    expect(save.disabled).toBe(false);

    await changeInput(context, "abc");
    expect(save.disabled).toBe(true);
    // 修好另一个字段不能把 contextWindow 的错误清掉，否则会带旧值静默保存。
    await changeInput(output, "4096");
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByText(/Enter a non-negative integer/)).toBeTruthy();

    await changeInput(context, "128000");
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(1));
    expect(callBodies("/admin/service-models/5", "PUT")[0]).toMatchObject({
      context_window: 128000,
      max_output_tokens: 4096,
    });
  });

  it("shows a retryable error when the strategy catalog fails, instead of empty tabs", async () => {
    const original = vi.mocked(api).getMockImplementation()!;
    vi.mocked(api).mockImplementation(((path: string, init?: RequestInit) => {
      if (path === "/admin/service-models/strategies") return Promise.reject(new Error("strategies down"));
      return original(path, init);
    }) as never);
    try {
      renderPage();
      expect((await screen.findByRole("alert")).textContent).toContain("strategies down");
      expect(screen.queryByRole("tablist")).toBeNull();
      expect(screen.queryByTestId("service-model-new")).toBeNull();

      vi.mocked(api).mockImplementation(original as never);
      fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      expect(await screen.findByTestId("service-model-tab-simple")).toBeTruthy();
    } finally {
      vi.mocked(api).mockImplementation(original as never);
    }
  });

  it("does not derive tabs from an empty strategy catalog", async () => {
    const original = vi.mocked(api).getMockImplementation()!;
    vi.mocked(api).mockImplementation(((path: string, init?: RequestInit) => {
      if (path === "/admin/service-models/strategies") return Promise.resolve({ strategies: [] });
      return original(path, init);
    }) as never);
    try {
      renderPage();
      expect((await screen.findByRole("alert")).textContent).toContain("Could not load data");
      expect(screen.queryByRole("tablist")).toBeNull();
    } finally {
      vi.mocked(api).mockImplementation(original as never);
    }
  });

  it("defaults a new model service to simple-shuffle and submits json fields as objects", async () => {
    renderPage();
    const dialog = await openNewDrawer();

    // 策略数组按名字排序，cost-based 在首位；默认必须仍是 simple-shuffle。
    const strategy = within(dialog).getByTestId("service-model-strategy");
    expect(inputOf(strategy).value).toBe("Weighted shuffle");
    // 新建下拉只列当前 Tab 的策略类：简单类只含 Weighted shuffle 与 Cost based。
    const simpleLabels = ["Weighted shuffle", "Cost based"];
    const optionTexts = await selectOptionTexts(strategy);
    expect(optionTexts.length).toBeGreaterThan(0);
    expect(optionTexts.every((label) => simpleLabels.includes(label))).toBe(true);

    // 未知 json key 回落到文本域：没有行编辑器的复合配置仍可手写 JSON。
    const preferences = within(dialog).getByTestId("strategy-field-preferences") as HTMLTextAreaElement;
    expect(preferences.tagName).toBe("TEXTAREA");
    expect(preferences.value).toBe("{}");

    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-shuffle");
    await changeInput(preferences, '{"12":3}');
    await changeInput(within(dialog).getByTestId("strategy-field-default_weight"), "2");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy: string; routing_strategy_args: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(body?.routing_strategy).toBe("simple-shuffle");
      expect(JSON.parse(body?.routing_strategy_args ?? "{}")).toMatchObject({
        preferences: { "12": 3 },
        default_weight: 2,
      });
    });
  });

  it("defaults classification_frequency to every_request and submits the picked frequency", async () => {
    renderPage();
    const dialog = await openNewDrawer();

    const frequency = within(dialog).getByTestId("service-model-classification-frequency");
    expect(inputOf(frequency).value).toBe("Every request");
    expect(await selectOptionTexts(frequency)).toEqual([
      "Every request",
      "Each new user message",
      "Once per session",
    ]);

    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-frequency");
    await selectOptionIn(frequency, "Once per session");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { classification_frequency?: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(body?.classification_frequency).toBe("per_session");
    });
  });

  it("keeps the saved classification_frequency in the routing drawer", async () => {
    // 路由设置抽屉回填并提交分类频率：用无必填字段的策略，避免 Save 被必填项挡住。
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: "{}",
        classification_frequency: "per_message",
      },
    ];
    renderPage();
    const dialog = await openRouting();

    const frequency = within(dialog).getByTestId("service-model-classification-frequency");
    expect(inputOf(frequency).value).toBe("Each new user message");

    await selectOptionIn(frequency, "Once per session");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      expect(puts[0].classification_frequency).toBe("per_session");
    });
  });

  it("serializes weight rows to a provider_model_id object", async () => {
    renderPage();
    const dialog = await openNewDrawer();
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-weights");

    // weights 是行编辑器：下拉选上游、权重写整数，不再手写 JSON。
    fireEvent.click(within(dialog).getByTestId("weights-add"));
    await within(dialog).findByTestId("weights-provider-0");
    await pickProvider(within(dialog), "weights-provider-0", "9");
    await changeInput(within(dialog).getByTestId("weights-value-0"), "3");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy_args: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(JSON.parse(body?.routing_strategy_args ?? "{}")).toMatchObject({ weights: { "9": 3 } });
      // 权重必须是数字而不是字符串，后端按整数解析。
      const weights = (JSON.parse(body?.routing_strategy_args ?? "{}") as { weights: Record<string, unknown> })
        .weights;
      expect(typeof weights["9"]).toBe("number");
    });
  });

  it("drops an empty weight row from the submitted object", async () => {
    renderPage();
    const dialog = await openNewDrawer();
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-weights-empty");
    // 只点新增、不选上游：这一行不能变成 "0": 0 这类脏数据。
    fireEvent.click(within(dialog).getByTestId("weights-add"));
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy_args: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(JSON.parse(body?.routing_strategy_args ?? "{}")).toMatchObject({ weights: {} });
    });
  });

  it("saves routing strategy and args from the routing drawer", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: '{"weights":{"12":3},"default_weight":2}',
      },
    ];
    renderPage();
    const dialog = await openRouting();

    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Decision model routing");
    // 本地化策略说明：按层级选池内最便宜模型，而非直接挑全局最便宜候选。
    expect(within(dialog).getByText(/uses the cheapest upstream model in that tier's pool/)).toBeTruthy();
    // decision_model_id 必填：缺它时 Save 必须挡住。
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByTestId("service-model-required-hint").textContent).toContain("Decision model");

    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    await waitFor(() => expect(save.disabled).toBe(false));
    fireEvent.click(save);

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy: string; routing_strategy_args: string };
      expect(body.routing_strategy).toBe("decision");
      expect(JSON.parse(body.routing_strategy_args)).toMatchObject({ decision_model_id: DECISION_UPSTREAM.id });
    });
  });

  it("parses saved weights into rows and PUTs them back as objects", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: '{"weights":{"12":3},"default_weight":2}',
      },
    ];
    renderPage();
    const dialog = await openRouting();

    // 已保存的 weights 回填成一行：上游 #12、权重 3。
    const provider = await within(dialog).findByTestId("weights-provider-0");
    expect(inputOf(provider).value).toBe("#12");
    // 上游清单里没有 #12（不存在或已删）时仍保留该行，保存不会悄悄丢权重。
    expect(await selectOptionTexts(provider)).toContain("#12");
    expect(inputOf(within(dialog).getByTestId("weights-value-0")).value).toBe("3");
    expect(inputOf(within(dialog).getByTestId("strategy-field-default_weight")).value).toBe("2");

    await changeInput(within(dialog).getByTestId("weights-value-0"), "5");
    // 再加一行：第二轮 change 在 rerender 之后重新取输入框。
    fireEvent.click(within(dialog).getByTestId("weights-add"));
    await waitFor(() => expect(within(dialog).getByTestId("weights-provider-1")).toBeTruthy());
    await pickProvider(within(dialog), "weights-provider-1", "9");
    await changeInput(within(dialog).getByTestId("weights-value-1"), "2");
    await changeInput(within(dialog).getByTestId("strategy-field-default_weight"), "3");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy: string; routing_strategy_args: string };
      expect(body.routing_strategy).toBe("simple-shuffle");
      // 未知 json key preferences 仍在 args 里；只校验 weights 与 default_weight。
      expect(JSON.parse(body.routing_strategy_args)).toMatchObject({
        weights: { "12": 5, "9": 2 },
        default_weight: 3,
      });
    });
  });

  it("removes a weight row and keeps the rest", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: '{"weights":{"12":3,"9":1},"default_weight":2}',
      },
    ];
    renderPage();
    const dialog = await openRouting();
    await within(dialog).findByTestId("weights-provider-0");

    // 行按 provider_model_id 升序回显：第 0 行是 #9，删它留 #12（删权重最小的那条）。
    expect(inputOf(within(dialog).getByTestId("weights-provider-0")).value).toBe(
      "GPT-4o snapshot · cred-one (#9)",
    );
    fireEvent.click(within(dialog).getByTestId("weights-remove-0"));
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy_args: string };
      expect(JSON.parse(body.routing_strategy_args)).toMatchObject({ weights: { "12": 3 } });
    });
  });

  it("creates a keyword-routed model service from the auto tab", async () => {
    // 本用例需要两个候选上游：在用例内补 #12 的 chat 行，不影响其它断言。
    UPSTREAMS = [
      UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini" },
    ];
    renderPage();
    const dialog = await openNewDrawer("auto");
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Keyword routing");
    expect(within(dialog).queryByTestId("new-target-add")).toBeNull();
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-keyword");

    // 第一行：英文逗号 + 中文逗号混合的关键字，两边都拆开。
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-0"), "refund，退款");
    const provider0 = await within(dialog).findByTestId("keyword-rule-provider-0");
    await selectOptionIn(provider0, /\(#9\)$/);

    // 第二行：关键字清单是异步查询，等选项出现再选 #12。
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    const provider1 = await within(dialog).findByTestId("keyword-rule-provider-1");
    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-1"), "code");
    await selectOptionIn(provider1, /\(#12\)$/);

    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy: string; routing_strategy_args: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(body?.routing_strategy).toBe("keyword");
      const args = JSON.parse(body?.routing_strategy_args ?? "{}") as { rules: unknown };
      expect(args.rules).toEqual([
        { keywords: ["refund", "退款"], provider_model_id: 9 },
        { keywords: ["code"], provider_model_id: 12 },
      ]);
    });
    expect(callBodies("/admin/service-models/77/targets", "POST")).toHaveLength(0);
  });

  it("hides candidate edge editors for a saved keyword route until the strategy changes", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args: '{"rules":[{"keywords":["refund"],"provider_model_id":9}]}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("keyword-rule-keywords-0");

    expect(within(dialog).queryByTestId("new-target-add")).toBeNull();
    expect(within(dialog).queryByTestId("new-target-provider")).toBeNull();
    expect(within(dialog).queryByTestId("target-provider-9")).toBeNull();
    expect(
      within(dialog).getByText(
        "Candidate upstreams are derived from the strategy config: ordered by each target's first appearance in the rules; the first rule's target is used as fallback.",
      ),
    ).toBeTruthy();

    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Weighted shuffle");
    expect(within(dialog).getByTestId("new-target-add")).toBeTruthy();
  });

  it("saves a keyword route without posting candidate edges", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args: '{"rules":[{"keywords":["refund"],"provider_model_id":9}]}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("keyword-rule-keywords-0");
    const targetsPath = "/admin/service-models/5/targets";
    const targetGets = () =>
      vi
        .mocked(api)
        .mock.calls.filter(([p, init]) => String(p) === targetsPath && !init?.method).length;
    await waitFor(() => expect(targetGets()).toBe(1));
    const before = targetGets();

    fireEvent.click(within(dialog).getByTestId("service-model-save"));
    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy: string; routing_strategy_args: string };
      expect(body.routing_strategy).toBe("keyword");
      expect(JSON.parse(body.routing_strategy_args)).toEqual({
        rules: [{ keywords: ["refund"], provider_model_id: 9 }],
      });
    });
    await waitFor(() => expect(targetGets()).toBeGreaterThan(before));
    expect(callBodies(targetsPath, "POST")).toHaveLength(0);
  });

  it("does not post drafted targets after switching a manual strategy to keyword", async () => {
    UPSTREAMS = [UPSTREAM, { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini" }];
    renderPage();
    const dialog = await openNewDrawer("auto");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-switch");

    // 先在手工策略（decision）下保留一条未保存的候选草稿。
    const draftProvider = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(draftProvider, /\(#9\)$/);
    fireEvent.click(within(dialog).getByTestId("new-target-add"));
    expect(within(dialog).getByTestId("new-target-row-0")).toBeTruthy();

    // 切换到派生策略后草稿不再展示，保存时也不得发出候选边的 POST/PUT。
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Keyword routing");
    expect(within(dialog).queryByTestId("new-target-row-0")).toBeNull();
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-0"), "refund");
    const ruleProvider = await within(dialog).findByTestId("keyword-rule-provider-0");
    await selectOptionIn(ruleProvider, /\(#9\)$/);
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      expect(callBodies("/admin/service-models", "POST")).toHaveLength(1);
    });
    expect(callBodies("/admin/service-models/77/targets", "POST")).toHaveLength(0);
    expect(callBodies("/admin/service-models/77/targets/0", "PUT")).toHaveLength(0);
  });

  it("blocks saving keyword routing until a valid rule exists", async () => {
    renderPage();
    const dialog = await openNewDrawer("auto");
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Keyword routing");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-keyword");

    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByTestId("service-model-required-hint").textContent).toContain("Keyword rules");

    // 只有关键字、没选上游：仍不能保存（后端一定会拒绝缺目标上游的规则）。
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-0"), "refund");
    expect(save.disabled).toBe(true);

    const provider = await within(dialog).findByTestId("keyword-rule-provider-0");
    await selectOptionIn(provider, /\(#9\)$/);
    await waitFor(() => expect(save.disabled).toBe(false));
  });

  it("parses saved keyword rules into rows and round-trips them", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args:
          '{"rules":[{"keywords":["refund","退款"],"provider_model_id":12},{"keywords":["code"],"provider_model_id":99}]}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();

    // 已保存的两条规则回填成两行：第一行关键字拼接、上游 #12（上游清单里没有也要能显示值）。
    const keywords0 = inputOf(await within(dialog).findByTestId("keyword-rule-keywords-0"));
    expect(keywords0.value).toContain("refund");
    expect(keywords0.value).toContain("退款");
    expect(inputOf(within(dialog).getByTestId("keyword-rule-provider-0")).value).toBe("#12");
    // 未知 ID #99 仍作为选项保留，否则回显会悄悄丢规则。
    const provider1 = await within(dialog).findByTestId("keyword-rule-provider-1");
    expect(await selectOptionTexts(provider1)).toContain("#99");
    // 合法规则不能被判缺失，路由设置里不该出现必填提示。
    expect(within(dialog).queryByTestId("service-model-required-hint")).toBeNull();

    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-1"), "code, billing");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy: string; routing_strategy_args: string };
      expect(body.routing_strategy).toBe("keyword");
      expect(JSON.parse(body.routing_strategy_args)).toEqual({
        rules: [
          { keywords: ["refund", "退款"], provider_model_id: 12 },
          { keywords: ["code", "billing"], provider_model_id: 99 },
        ],
      });
    });
  });

  it("drops a keyword rule row without a target upstream", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args:
          '{"rules":[{"keywords":["refund"],"provider_model_id":12},{"keywords":["code"],"provider_model_id":9}]}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("keyword-rule-keywords-0");

    // 删除第一行后只剩 #9 那条；没有目标上游的行不产出规则。
    fireEvent.click(within(dialog).getByTestId("keyword-rule-remove-0"));
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    await changeInput(within(dialog).getByTestId("keyword-rule-keywords-1"), "orphan");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const body = puts[0] as { routing_strategy_args: string };
      expect(JSON.parse(body.routing_strategy_args)).toEqual({
        rules: [{ keywords: ["code"], provider_model_id: 9 }],
      });
    });
  });

  it("localizes the keyword rules editor in Chinese", async () => {
    setLang("zh-CN");
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const button = await screen.findByTestId("service-model-new");
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(button);
    const dialog = await screen.findByRole("dialog", { name: "新建模型服务" });
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "关键字路由");

    expect(within(dialog).getByText("还没有关键字规则")).toBeTruthy();
    fireEvent.click(within(dialog).getByTestId("keyword-rule-add"));
    expect(within(dialog).getByLabelText("关键字（逗号分隔）")).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "新增规则" })).toBeTruthy();
  });

  it("renders the tier editor instead of the flat target table for decision services", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: defaultTiers(),
          fallback_tier: "medium",
          default_model_id: 0,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-card-simple");

    expect(within(dialog).queryByTestId("strategy-field-max_candidates")).toBeNull();
    expect(within(dialog).queryByTestId("new-target-provider")).toBeNull();
    expect(within(dialog).queryByTestId("target-provider-9")).toBeNull();
    expect(within(dialog).getByTestId("tier-target-21")).toBeTruthy();
  });

  it("blocks saving decision settings while any tier draft name is invalid", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: defaultTiers(),
          fallback_tier: "medium",
          default_model_id: 0,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-card-simple");

    fireEvent.click(within(dialog).getByTestId("tier-add"));
    await within(dialog).findByTestId("tier-card-t1");
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByTestId("service-model-tier-error").textContent).toContain(
      "Tier name is required",
    );

    await changeInput(within(dialog).getByTestId("tier-name-t1"), "medium");
    expect(save.disabled).toBe(true);
    expect(within(dialog).getByTestId("service-model-tier-error").textContent).toContain(
      "Tier names must be unique",
    );
    fireEvent.click(save);
    expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(0);

    await changeInput(within(dialog).getByTestId("tier-name-t1"), "HIGH");
    await waitFor(() => expect(save.disabled).toBe(false));
    fireEvent.click(save);
    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const args = JSON.parse(String(puts[0].routing_strategy_args)) as {
        tiers: { id: string; name: string }[];
      };
      expect(args.tiers.find((tier) => tier.id === "t1")?.name).toBe("HIGH");
    });
  });

  it("patches unassigned enabled targets to the resolved fallback tier before saving decision settings", async () => {
    UPSTREAMS = [
      UPSTREAM,
      DECISION_UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "gpt-4o mini" },
    ];
    TARGETS = [
      { ...TARGETS[0], id: 21, provider_model_id: 9, tier: "" },
      { ...TARGETS[0], id: 22, provider_model_id: 12, tier: "legacy" },
      { ...TARGETS[0], id: 23, provider_model_id: 10, tier: "", enabled: false },
    ];
    renderPage();
    const dialog = await openRouting();
    await within(dialog).findByTestId("target-provider-9");
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Decision model routing");
    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    await waitFor(() => expect(save.disabled).toBe(false));
    fireEvent.click(save);

    await waitFor(() => {
      expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(1);
    });
    expect(callBodies("/admin/service-models/5/targets/21", "PUT")).toEqual([{ tier: "medium" }]);
    expect(callBodies("/admin/service-models/5/targets/22", "PUT")).toEqual([{ tier: "medium" }]);
    expect(callBodies("/admin/service-models/5/targets/23", "PUT")).toHaveLength(0);
    const sequence = vi.mocked(api).mock.calls.map(([path, init]) => `${init?.method ?? "GET"} ${String(path)}`);
    const routePut = sequence.indexOf("PUT /admin/service-models/5");
    expect(sequence.indexOf("PUT /admin/service-models/5/targets/21")).toBeLessThan(routePut);
    expect(sequence.indexOf("PUT /admin/service-models/5/targets/22")).toBeLessThan(routePut);
  });

  it("rolls back migrated target tiers when saving the route definition fails", async () => {
    const mocked = vi.mocked(api);
    const original = mocked.getMockImplementation();
    mocked.mockImplementation(((path: string, init?: { method?: string; body?: string }) => {
      if (String(path) === "/admin/service-models/5" && init?.method === "PUT") {
        return Promise.reject(new Error("route definition exploded"));
      }
      return original?.(path, init);
    }) as never);
    try {
      SERVICE_MODELS = [
        {
          ...SERVICE_MODEL,
          routing_strategy: "decision",
          routing_strategy_args: JSON.stringify({
            decision_model_id: DECISION_UPSTREAM.id,
            tiers: defaultTiers(),
            fallback_tier: "medium",
            default_model_id: 0,
          }),
        },
      ];
      TARGETS = [{ ...TARGETS[0], id: 21, provider_model_id: 9, tier: "" }];
      renderPage();
      fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
      const dialog = await openRouting();
      await within(dialog).findByTestId("tier-unassigned");
      const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
      await waitFor(() => expect(save.disabled).toBe(false));

      fireEvent.click(save);

      await waitFor(() =>
        expect(within(dialog).getByText("route definition exploded")).toBeTruthy(),
      );
      expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(1);
      expect(putCalls(21)).toEqual([{ tier: "medium" }, { tier: "" }]);
      expect(TARGETS.find((target) => target.id === 21)?.tier).toBe("");
    } finally {
      mocked.mockImplementation(original as never);
    }
  });

  it("rolls back earlier target migrations when a later migration fails", async () => {
    const mocked = vi.mocked(api);
    const original = mocked.getMockImplementation();
    mocked.mockImplementation(((path: string, init?: { method?: string; body?: string }) => {
      if (String(path) === "/admin/service-models/5/targets/22" && init?.method === "PUT") {
        return Promise.reject(new Error("migration exploded"));
      }
      return original?.(path, init);
    }) as never);
    try {
      SERVICE_MODELS = [
        {
          ...SERVICE_MODEL,
          routing_strategy: "decision",
          routing_strategy_args: JSON.stringify({
            decision_model_id: DECISION_UPSTREAM.id,
            tiers: defaultTiers(),
            fallback_tier: "medium",
            default_model_id: 0,
          }),
        },
      ];
      TARGETS = [
        { ...TARGETS[0], id: 21, provider_model_id: 9, tier: "" },
        { ...TARGETS[0], id: 22, provider_model_id: 12, tier: "legacy" },
      ];
      renderPage();
      fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
      const dialog = await openRouting();
      await within(dialog).findByTestId("tier-unassigned");
      const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
      await waitFor(() => expect(save.disabled).toBe(false));

      fireEvent.click(save);

      await waitFor(() =>
        expect(within(dialog).getByText("migration exploded")).toBeTruthy(),
      );
      expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(0);
      expect(putCalls(21)).toEqual([{ tier: "medium" }, { tier: "" }]);
      expect(putCalls(22)).toEqual([{ tier: "medium" }]);
      expect(TARGETS.find((target) => target.id === 21)?.tier).toBe("");
      expect(TARGETS.find((target) => target.id === 22)?.tier).toBe("legacy");
    } finally {
      mocked.mockImplementation(original as never);
    }
  });

  it("clears the selected default model when its target is removed", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: defaultTiers(),
          fallback_tier: "medium",
          default_model_id: 9,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], id: 21, provider_model_id: 9, tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-target-21");
    await waitFor(() => {
      expect(inputOf(within(dialog).getByTestId("tier-default-model")).value).toBe(
        "GPT-4o snapshot · cred-one (#9)",
      );
    });

    fireEvent.click(within(dialog).getByTestId("tier-target-remove-21"));
    await waitFor(() => {
      expect(inputOf(within(dialog).getByTestId("tier-default-model")).value).toBe("Not set");
    });
    // DELETE 立即生效，清空的 default_model_id 必须同时 PUT 落库，不能只改抽屉本地表单。
    const put = callBodies("/admin/service-models/5", "PUT").at(-1);
    expect(put).toBeTruthy();
    expect(Object.keys(put ?? {})).toEqual(["routing_strategy_args"]);
    expect(JSON.parse(String(put?.routing_strategy_args)) as Record<string, unknown>).toMatchObject({
      default_model_id: 0,
      fallback_tier: "medium",
      tiers: defaultTiers(),
    });
  });

  it("normalizes bad saved tier config and keeps unknown target tier assignments visible", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: "not-an-array",
          fallback_tier: "",
          default_model_id: "oops",
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], tier: "legacy-tier" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();

    expect(await within(dialog).findByTestId("tier-card-simple")).toBeTruthy();
    expect(within(dialog).getByTestId("tier-card-medium")).toBeTruthy();
    expect(within(dialog).getByTestId("tier-card-complex")).toBeTruthy();
    await waitFor(() => {
      expect(inputOf(within(dialog).getByTestId("tier-fallback")).value).toBe("MEDIUM");
    });
    await waitFor(() => {
      expect(inputOf(within(dialog).getByTestId("tier-default-model")).value).toBe("Not set");
    });
    expect(within(dialog).getByTestId("tier-unassigned").textContent).toContain("#9");
  });

  it("submits tiers, fallback tier and default model when creating a decision service", async () => {
    renderPage();
    const dialog = await openNewDrawer("auto");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-decision");
    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    expect(within(dialog).queryByTestId("strategy-field-max_candidates")).toBeNull();
    expect(within(dialog).queryByTestId("strategy-field-tiers")).toBeNull();
    expect(within(dialog).queryByTestId("strategy-field-fallback_tier")).toBeNull();

    const providerSelect = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(providerSelect, /\(#9\)$/);
    fireEvent.click(within(dialog).getByTestId("new-target-add"));
    const tierSelect = await within(dialog).findByTestId("new-target-tier-0");
    expect(inputOf(tierSelect).value).toBe("MEDIUM");
    await selectOptionIn(tierSelect, "COMPLEX");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const posts = callBodies("/admin/service-models", "POST");
      expect(posts).toHaveLength(1);
      const args = JSON.parse(String(posts[0].routing_strategy_args)) as Record<string, unknown>;
      expect(args).toMatchObject({
        decision_model_id: DECISION_UPSTREAM.id,
        tiers: defaultTiers(),
        fallback_tier: "medium",
        default_model_id: 0,
      });
      expect(args).not.toHaveProperty("max_candidates");
    });
    await waitFor(() => {
      expect(callBodies("/admin/service-models/77/targets", "POST")).toEqual([
        { provider_model_id: 9, priority: 0, enabled: true, tier: "complex" },
      ]);
    });
  });

  it("edits tiers, fallback tier and default model and saves them in the routing drawer", async () => {
    UPSTREAMS = [
      UPSTREAM,
      DECISION_UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini" },
    ];
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: [
            { id: "simple", name: "SIMPLE", description: "Quick" },
            { id: "custom", name: "CUSTOM", description: "" },
          ],
          fallback_tier: "custom",
          default_model_id: 0,
        }),
      },
    ];
    TARGETS = [
      { ...TARGETS[0], id: 21, provider_model_id: 9, tier: "simple" },
      { ...TARGETS[0], id: 22, provider_model_id: 12, tier: "custom" },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-card-simple");

    fireEvent.click(within(dialog).getByTestId("tier-edit-simple"));
    await changeInput(within(dialog).getByTestId("tier-name-simple"), "LOW");
    await changeInput(within(dialog).getByTestId("tier-description-simple"), "  Easy  ");
    fireEvent.click(within(dialog).getByTestId("tier-add"));
    await changeInput(await within(dialog).findByTestId("tier-name-t1"), "HIGH");
    await changeInput(within(dialog).getByTestId("tier-description-t1"), "Hard");
    fireEvent.click(within(dialog).getByTestId("tier-remove-custom"));
    await waitFor(() =>
      expect(inputOf(within(dialog).getByTestId("tier-fallback")).value).toBe("LOW"),
    );
    // 删除层级只改草稿：目标 tier 不在保存前写入，仍显示为未分配。
    expect(callBodies("/admin/service-models/5/targets/22", "PUT")).toHaveLength(0);
    expect(within(dialog).getByTestId("tier-unassigned")).toBeTruthy();
    await selectOptionIn(within(dialog).getByTestId("tier-default-model"), /\(#12\)$/);
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      expect(puts[0].routing_strategy).toBe("decision");
      const args = JSON.parse(String(puts[0].routing_strategy_args)) as Record<string, unknown>;
      expect(args).toMatchObject({
        decision_model_id: DECISION_UPSTREAM.id,
        tiers: [
          { id: "simple", name: "LOW", description: "Easy" },
          { id: "t1", name: "HIGH", description: "Hard" },
        ],
        fallback_tier: "simple",
        default_model_id: 12,
      });
    });
    // 保存时目标 tier 迁移随层级定义一起提交，且先于路由定义 PUT。
    expect(callBodies("/admin/service-models/5/targets/22", "PUT")).toEqual([{ tier: "simple" }]);
    const sequence = vi.mocked(api).mock.calls.map(([path, init]) => `${init?.method ?? "GET"} ${String(path)}`);
    expect(sequence.indexOf("PUT /admin/service-models/5/targets/22")).toBeLessThan(
      sequence.indexOf("PUT /admin/service-models/5"),
    );
  });

  it("leaves removed-tier target tiers untouched when the routing drawer is cancelled", async () => {
    UPSTREAMS = [
      UPSTREAM,
      DECISION_UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini" },
    ];
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: [
            { id: "simple", name: "SIMPLE", description: "Quick" },
            { id: "custom", name: "CUSTOM", description: "" },
          ],
          fallback_tier: "custom",
          default_model_id: 0,
        }),
      },
    ];
    TARGETS = [
      { ...TARGETS[0], id: 21, provider_model_id: 9, tier: "simple" },
      { ...TARGETS[0], id: 22, provider_model_id: 12, tier: "custom" },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-card-simple");

    fireEvent.click(within(dialog).getByTestId("tier-restore-defaults"));
    await waitFor(() =>
      expect(inputOf(within(dialog).getByTestId("tier-fallback")).value).toBe("MEDIUM"),
    );
    expect(within(dialog).getByTestId("tier-card-complex")).toBeTruthy();
    expect(within(dialog).getByTestId("tier-unassigned")).toBeTruthy();

    await pressEscape();
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: /Routing settings/ })).toBeNull(),
    );
    expect(callBodies("/admin/service-models/5/targets/22", "PUT")).toHaveLength(0);
    expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(0);

    // 重新打开仍是原层级定义与目标 tier，没有留下未保存的迁移。
    const reopened = await openRouting();
    await within(reopened).findByTestId("tier-card-custom");
    expect(within(reopened).getByTestId("tier-target-22")).toBeTruthy();
    expect(inputOf(within(reopened).getByTestId("tier-fallback")).value).toBe("CUSTOM");
  });

  it("assigns, moves and removes tier targets through the target APIs", async () => {
    UPSTREAMS = [UPSTREAM, DECISION_UPSTREAM, { ...UPSTREAM, id: 10, model_name: "Local" }];
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: defaultTiers(),
          fallback_tier: "medium",
          default_model_id: 0,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], id: 21, provider_model_id: 9, tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    const addSelect = await within(dialog).findByTestId("tier-add-model-medium");
    await selectOptionIn(addSelect, /\(#10\)$/);
    await waitFor(() =>
      expect(callBodies("/admin/service-models/5/targets", "POST")).toEqual([
        { provider_model_id: 10, priority: 0, enabled: true, tier: "medium" },
      ]),
    );
    await within(dialog).findByTestId("tier-target-22");
    await selectOptionIn(within(dialog).getByTestId("tier-target-tier-21"), "COMPLEX");
    await waitFor(() =>
      expect(callBodies("/admin/service-models/5/targets/21", "PUT")).toEqual([{ tier: "complex" }]),
    );
    fireEvent.click(within(dialog).getByTestId("tier-target-remove-22"));
    await waitFor(() =>
      expect(
        vi
          .mocked(api)
          .mock.calls.some(
            ([path, init]) =>
              String(path) === "/admin/service-models/5/targets/22" && init?.method === "DELETE",
          ),
      ).toBe(true),
    );
  });

  it("shows tier names and the fallback model in the decision preview diagram", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: [
            { id: "simple", name: "SIMPLE", description: "" },
            { id: "medium", name: "MEDIUM", description: "" },
          ],
          fallback_tier: "medium",
          default_model_id: 9,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByTestId("service-model-preview-5"));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    await waitFor(() => expect(diagram.textContent).toContain("SIMPLE"));
    expect(diagram.textContent).toContain("Fallback tier");
    expect(diagram.textContent).toContain("MEDIUM");
    expect(diagram.textContent).toContain("Default model");
  });

  it("lists only decision-protocol rows in the decision model picker", async () => {
    UPSTREAMS = [
      UPSTREAM,
      {
        ...UPSTREAM,
        id: 21,
        model_id: "decider",
        model_name: "Decision Judge",
        credential_id: 0,
        protocol_types: ["openai-decisions"],
        mode: "decisions",
      },
      {
        ...UPSTREAM,
        id: 22,
        model_id: "sysone",
        model_name: "System One",
        credential_id: 1,
        protocol_types: ["systemone"],
        mode: "decisions",
      },
      { ...UPSTREAM, id: 23, model_id: "resp", model_name: "Responses", credential_id: 1, protocol_types: ["openai-responses"] },
    ];
    SERVICE_MODELS = [
      SERVICE_MODEL,
      {
        ...SERVICE_MODEL,
        id: 7,
        name: "decider-svc",
        name_key: "decider-svc",
        display_name: "Decision Service",
        mode: "decisions",
      },
      {
        ...SERVICE_MODEL,
        id: 8,
        name: "embed-svc",
        name_key: "embed-svc",
        display_name: "Embedding Service",
        mode: "embedding",
      },
    ];
    renderPage();
    const dialog = await openNewDrawer("auto");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-decision");

    const select = await within(dialog).findByTestId("strategy-field-decision_model_id");
    // 供应商行与服务模型行都只列 decisions 模式；普通 chat、embedding 与 responses 不出现。
    await selectOptionIn(select, /^#21 ·/);
    const optionTexts = await selectOptionTexts(select);
    expect(optionTexts).toEqual(expect.arrayContaining([
      "#21 · Decision Judge · No credential (local, no auth)",
      "#22 · System One · cred-one",
      "Decision Service · Service model (#7)",
    ]));
    expect(optionTexts).toHaveLength(4);
    expect(optionTexts.some((text) => text.includes("GPT-4o") || text.includes("Responses") || text.includes("Embedding"))).toBe(false);
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy: string; routing_strategy_args: string }
        | undefined;
      expect(body).toBeTruthy();
      expect(body?.routing_strategy).toBe("decision");
      expect(JSON.parse(body?.routing_strategy_args ?? "{}")).toMatchObject({ decision_model_id: 21 });
    });
  });

  it("lists only chat rows for the llm model picker", async () => {
    UPSTREAMS = [
      UPSTREAM,
      {
        ...UPSTREAM,
        id: 21,
        model_id: "decider",
        model_name: "Decision Judge",
        credential_id: 0,
        protocol_types: ["openai-decisions"],
        mode: "decisions",
      },
      {
        ...UPSTREAM,
        id: 22,
        model_id: "sysone",
        model_name: "System One",
        credential_id: 1,
        protocol_types: ["systemone"],
        mode: "decisions",
      },
    ];
    SERVICE_MODELS = [
      SERVICE_MODEL,
      {
        ...SERVICE_MODEL,
        id: 7,
        name: "decider-svc",
        name_key: "decider-svc",
        display_name: "Decision Service",
        mode: "decisions",
      },
    ];
    renderPage();
    const dialog = await openNewDrawer("auto");
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "LLM routing");
    await waitPanelsClosed();

    const select = await within(dialog).findByTestId("strategy-field-llm_model_id");
    // llm_model_id 的 model_mode 是 chat：供应商行与服务模型行都只列 chat 模式。
    const optionTexts = await selectOptionTexts(select);
    expect(optionTexts).toEqual([
      "Select an upstream model",
      "#9 · GPT-4o snapshot · cred-one",
      "GPT-4o · Service model (#5)",
    ]);
  });

  it("explains an empty decision model list and keeps Save blocked", async () => {
    SERVICE_MODELS = [];
    UPSTREAMS = [UPSTREAM];
    renderPage();
    const dialog = await openNewDrawer("auto");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-no-decision");

    expect(await within(dialog).findByTestId("model-select-empty")).toBeTruthy();
    const select = within(dialog).getByTestId("strategy-field-decision_model_id");
    expect(await selectOptionTexts(select)).toEqual(["Select an upstream model"]);
    expect((within(dialog).getByTestId("service-model-save") as HTMLButtonElement).disabled).toBe(true);
  });

  it("offers service models as decision judges but excludes the edited route itself", async () => {
    SERVICE_MODELS = [
      { ...SERVICE_MODEL, mode: "decisions" },
      {
        ...SERVICE_MODEL,
        id: 6,
        name: "other",
        name_key: "other",
        display_name: "Other",
        mode: "decisions",
      },
      {
        ...SERVICE_MODEL,
        id: 7,
        name: "chat-svc",
        name_key: "chat-svc",
        display_name: "Chat",
        mode: "chat",
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-routing-5"));
    const dialog = await screen.findByRole("dialog", { name: /Routing settings/ });
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Decision model routing");
    const select = await within(dialog).findByTestId("strategy-field-decision_model_id");
    await selectOptionIn(select, "Other · Service model (#6)");
    const optionTexts = await selectOptionTexts(select);
    expect(optionTexts).not.toContain("GPT-4o · Service model (#5)");
    expect(optionTexts.some((text) => text.includes("Chat"))).toBe(false);
  });

  it("drops retired decision fields from the saved routing config", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: JSON.stringify({
          decision_model_id: DECISION_UPSTREAM.id,
          tiers: defaultTiers(),
          fallback_tier: "medium",
          default_model_id: 0,
          max_candidates: 8,
          max_short_tokens: 200,
          max_context_tokens: 8000,
          short_circuit_enabled: true,
        }),
      },
    ];
    TARGETS = [{ ...TARGETS[0], tier: "simple" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const dialog = await openRouting();
    await within(dialog).findByTestId("tier-card-simple");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const puts = callBodies("/admin/service-models/5", "PUT");
      expect(puts).toHaveLength(1);
      const args = JSON.parse(String(puts[0].routing_strategy_args)) as Record<string, unknown>;
      expect(args).toEqual({
        decision_model_id: DECISION_UPSTREAM.id,
        tiers: defaultTiers(),
        fallback_tier: "medium",
        default_model_id: 0,
      });
    });
  });

  it("saves a service model as the llm routing judge", async () => {
    renderPage();
    const dialog = await openNewDrawer("auto");
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-llm");
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "LLM routing");
    const select = await within(dialog).findByTestId("strategy-field-llm_model_id");
    await selectOptionIn(select, "GPT-4o · Service model (#5)");
    fireEvent.click(within(dialog).getByTestId("service-model-save"));
    await waitFor(() => {
      const body = callBodies("/admin/service-models", "POST")[0] as
        | { routing_strategy: string; routing_strategy_args: string }
        | undefined;
      expect(body?.routing_strategy).toBe("llm");
      expect(JSON.parse(body?.routing_strategy_args ?? "{}")).toMatchObject({ llm_model_id: 5 });
    });
  });

  it("shows the credential name on upstream candidates and target rows", async () => {
    renderPage();
    const dialog = await openRouting();
    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, "GPT-4o snapshot · cred-one (#9)");
    await waitFor(() => {
      expect(within(dialog).getByTestId("target-provider-9").textContent).toContain(
        "GPT-4o snapshot · cred-one",
      );
    });
  });

  it("marks auto-created targets and creates targets without a weight", async () => {
    TARGETS = [{ ...TARGETS[0], id: 24, auto_created: true }];
    renderPage();
    const dialog = await openRouting();

    await waitFor(() => {
      expect(within(dialog).getByTestId("target-auto-24").textContent).toBe("Auto");
    });

    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, /\(#9\)$/);
    fireEvent.click(within(dialog).getByTestId("new-target-add"));

    await waitFor(() => {
      const calls = callBodies("/admin/service-models/5/targets", "POST");
      expect(calls).toHaveLength(1);
      expect(calls[0]).toEqual({ provider_model_id: 9, priority: 0, enabled: true });
      expect(calls[0]).not.toHaveProperty("weight");
    });
  });

  it("does not badge a manually created target", async () => {
    renderPage();
    const dialog = await openRouting();
    await within(dialog).findByTestId("target-provider-9");
    expect(within(dialog).queryByTestId("target-auto-21")).toBeNull();
  });

  it("labels an upstream without a credential as local/no-auth", async () => {
    UPSTREAMS = [{ ...UPSTREAM, id: 10, model_name: "Local model", credential_id: 0 }];
    TARGETS = [{ ...TARGETS[0], id: 22, provider_model_id: 10 }];
    renderPage();
    const dialog = await openRouting();
    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, "Local model · No credential (local, no auth) (#10)");
    await waitFor(() => {
      expect(within(dialog).getByTestId("target-provider-10").textContent).toContain(
        " · No credential (local, no auth)",
      );
    });
  });

  it("omits the credential suffix when the credential is unknown", async () => {
    UPSTREAMS = [{ ...UPSTREAM, id: 11, model_name: "Unknown cred model", credential_id: 99 }];
    TARGETS = [{ ...TARGETS[0], id: 23, provider_model_id: 11 }];
    renderPage();
    const dialog = await openRouting();
    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, "Unknown cred model (#11)");
    await waitFor(() => {
      const row = within(dialog).getByTestId("target-provider-11").textContent ?? "";
      expect(row).toContain("Unknown cred model");
      expect(row).not.toContain(" · ");
    });
  });

  it("hides scope controls on target rows and new-target form", async () => {
    renderPage();
    const dialog = await openRouting();
    await within(dialog).findByTestId("target-provider-9");
    expect(within(dialog).queryByTestId(/^target-scope-/)).toBeNull();
    expect(within(dialog).queryByTestId("new-target-scope")).toBeNull();
    expect(within(dialog).queryByTestId("new-target-scope-id")).toBeNull();
    expect(within(dialog).getByTestId("target-priority-21")).toBeTruthy();
    expect(within(dialog).getByTestId("new-target-priority")).toBeTruthy();
  });

  it("writes the priority only once when editing ends", async () => {
    renderPage();
    const dialog = await openRouting();
    const priority = inputOf(await within(dialog).findByTestId("target-priority-21"));

    // 逐键输入 "12" 不得产生两次 PUT。
    await changeInput(priority, "1");
    await changeInput(priority, "12");
    expect(putCalls(21)).toHaveLength(0);

    fireEvent.blur(priority);
    await waitFor(() => expect(putCalls(21)).toEqual([{ priority: 12 }]));
  });

  it("posts the service model first, then each candidate edge draft in order", async () => {
    renderPage();
    const dialog = await openNewDrawer();
    await changeInput(within(dialog).getByTestId("service-model-name"), "svc-edges");

    // 新建抽屉里的候选边上内存草稿：加两条，分别配优先级。
    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, /\(#9\)$/);
    await changeInput(within(dialog).getByTestId("new-target-priority"), "5");
    fireEvent.click(within(dialog).getByTestId("new-target-add"));
    expect(callBodies("/admin/service-models/77/targets", "POST")).toHaveLength(0);

    // 第一条草稿进入列表（testid 与路由抽屉里的行区分）。
    await waitFor(() => expect(within(dialog).getByTestId("new-target-row-0")).toBeTruthy());

    await selectOptionIn(select, /\(#9\)$/);
    await changeInput(within(dialog).getByTestId("new-target-priority"), "1");
    fireEvent.click(within(dialog).getByTestId("new-target-add"));
    await waitFor(() => expect(within(dialog).getByTestId("new-target-row-1")).toBeTruthy());

    fireEvent.click(within(dialog).getByTestId("service-model-save"));

    await waitFor(() => {
      const posted = callBodies("/admin/service-models", "POST");
      expect(posted).toHaveLength(1);
      const targets = callBodies("/admin/service-models/77/targets", "POST");
      expect(targets).toEqual([
        { provider_model_id: 9, priority: 5, enabled: true },
        { provider_model_id: 9, priority: 1, enabled: true },
      ]);
    });
    // 创建服务在前，逐条建边在后。
    const order = vi
      .mocked(api)
      .mock.calls.map(([p, init]) => `${init?.method ?? "GET"} ${String(p)}`)
      .filter((entry) => entry.endsWith("/admin/service-models") || entry.includes("/targets"));
    expect(order.indexOf("POST /admin/service-models")).toBeLessThan(
      order.indexOf("POST /admin/service-models/77/targets"),
    );
  });

  it("stops creating edge drafts when a target POST fails and keeps the drawer open", async () => {
    const mocked = vi.mocked(api);
    const original = mocked.getMockImplementation();
    let failing = true;
    mocked.mockImplementation(((path: string, init?: { method?: string; body?: string }) => {
      if (String(path) === "/admin/service-models/77/targets" && init?.method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as { priority: number };
        // 第二条边（priority 1）先失败：第一条（priority 5）已成功 POST，重试时不得再发。
        if (failing && body.priority === 1) return Promise.reject(new Error("target exploded"));
      }
      return original?.(path, init);
    }) as never);
    try {
      renderPage();
      const dialog = await openNewDrawer();
      await changeInput(within(dialog).getByTestId("service-model-name"), "svc-fail");
      const select = await within(dialog).findByTestId("new-target-provider");
      // 第一条：priority 5。第二条：priority 1。
      await selectOptionIn(select, /\(#9\)$/);
      await changeInput(within(dialog).getByTestId("new-target-priority"), "5");
      fireEvent.click(within(dialog).getByTestId("new-target-add"));
      await waitFor(() => expect(within(dialog).getByTestId("new-target-row-0")).toBeTruthy());
      await selectOptionIn(select, /\(#9\)$/);
      await changeInput(within(dialog).getByTestId("new-target-priority"), "1");
      fireEvent.click(within(dialog).getByTestId("new-target-add"));
      await waitFor(() => expect(within(dialog).getByTestId("new-target-row-1")).toBeTruthy());
      fireEvent.click(within(dialog).getByTestId("service-model-save"));

      await waitFor(() => expect(within(dialog).getByText("target exploded")).toBeTruthy());
      // 抽屉不关：用户可重试建边；服务本身已创建，后续保存不应再 POST 服务。
      expect(screen.getByRole("dialog", { name: "New model service" })).toBeTruthy();
      await waitFor(() => {
        expect(callBodies("/admin/service-models/77/targets", "POST")).toHaveLength(2);
      });

      // 修复后用户在抽屉里改了名字：第二次保存必须把改动 PUT 到已建好的服务上，
      // 并且只补发失败的那条边（已成功的第一条不重发）。
      failing = false;
      await changeInput(within(dialog).getByTestId("service-model-name"), "svc-fail-edited");
      fireEvent.click(within(dialog).getByTestId("service-model-save"));

      await waitFor(() => {
        const puts = callBodies("/admin/service-models/77", "PUT");
        expect(puts).toHaveLength(1);
        expect(puts[0]).toMatchObject({ name: "svc-fail-edited" });
      });
      await waitFor(() => {
        const posts = callBodies("/admin/service-models/77/targets", "POST");
        expect(posts).toHaveLength(3);
        expect(posts.filter((b) => b.priority === 5)).toHaveLength(1);
        expect(posts.filter((b) => b.priority === 1)).toHaveLength(2);
      });
      // 服务只 POST 一次；第二次保存用 PUT 带上改动，不再 POST 服务。
      expect(callBodies("/admin/service-models", "POST")).toHaveLength(1);
    } finally {
      mocked.mockImplementation(original as never);
    }
  });

  it("still creates an unsaved edge draft after an earlier draft is deleted before retry", async () => {
    const mocked = vi.mocked(api);
    const original = mocked.getMockImplementation();
    let failing = true;
    mocked.mockImplementation(((path: string, init?: { method?: string; body?: string }) => {
      if (String(path) === "/admin/service-models/77/targets" && init?.method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as { priority: number };
        if (failing && body.priority === 1) return Promise.reject(new Error("target exploded"));
      }
      return original?.(path, init);
    }) as never);
    try {
      renderPage();
      const dialog = await openNewDrawer();
      await changeInput(within(dialog).getByTestId("service-model-name"), "svc-delete");
      const select = await within(dialog).findByTestId("new-target-provider");
      // 草稿 A：priority 5（成功）。草稿 B：priority 1（失败）。
      await selectOptionIn(select, /\(#9\)$/);
      await changeInput(within(dialog).getByTestId("new-target-priority"), "5");
      fireEvent.click(within(dialog).getByTestId("new-target-add"));
      await waitFor(() => expect(within(dialog).getByTestId("new-target-row-0")).toBeTruthy());
      await selectOptionIn(select, /\(#9\)$/);
      await changeInput(within(dialog).getByTestId("new-target-priority"), "1");
      fireEvent.click(within(dialog).getByTestId("new-target-add"));
      await waitFor(() => expect(within(dialog).getByTestId("new-target-row-1")).toBeTruthy());
      fireEvent.click(within(dialog).getByTestId("service-model-save"));
      await waitFor(() => expect(within(dialog).getByText("target exploded")).toBeTruthy());
      expect(callBodies("/admin/service-models/77/targets", "POST")).toHaveLength(2);

      // 删掉已成功的草稿 A，剩余草稿 B 下标变成 0：重试仍须把 B 补发出去。
      fireEvent.click(within(dialog).getByTestId("new-target-remove-0"));
      await waitFor(() => expect(within(dialog).queryByTestId("new-target-row-1")).toBeNull());
      failing = false;
      fireEvent.click(within(dialog).getByTestId("service-model-save"));

      await waitFor(() => {
        const posts = callBodies("/admin/service-models/77/targets", "POST");
        expect(posts).toHaveLength(3);
        expect(posts.filter((b) => b.priority === 5)).toHaveLength(1);
        expect(posts.filter((b) => b.priority === 1)).toHaveLength(2);
      });
      await waitFor(() =>
        expect(screen.queryByRole("dialog", { name: "New model service" })).toBeNull(),
      );
    } finally {
      mocked.mockImplementation(original as never);
    }
  });

  it("shows the routing definition diagram as soon as the preview drawer opens", async () => {
    // 打开即显示 SVG 定义图：不再需要填密钥/消息或点击运行；两条候选边各画一张上游卡。
    UPSTREAMS = [
      UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini", credential_id: 1 },
    ];
    TARGETS = [TARGETS[0], { ...TARGETS[0], id: 22, provider_model_id: 12 }];
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });

    // 没有输入框、没有运行按钮。
    expect(within(dialog).queryByTestId("preview-key")).toBeNull();
    expect(within(dialog).queryByTestId("preview-message")).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Run preview" })).toBeNull();

    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    expect(diagram.tagName.toLowerCase()).toBe("svg");
    // 候选边异步加载：等两张上游卡出现。
    await waitFor(() => expect(within(diagram).getAllByTestId(/^preview-upstream-/)).toHaveLength(2));
    const cards = within(diagram).getAllByTestId(/^preview-upstream-/);
    expect(cards.map((c) => c.getAttribute("data-testid"))).toEqual(
      expect.arrayContaining(["preview-upstream-9", "preview-upstream-12"]),
    );
    for (const card of cards) {
      expect(card.getAttribute("class") ?? "").not.toMatch(/selected|ring-|active/);
      expect(card.getAttribute("aria-selected")).toBeNull();
    }
    const text = diagram.textContent ?? "";
    expect(text).toContain("#9");
    expect(text).toContain("#12");
    expect(text).toContain("GPT-4o snapshot");
    expect(text).toContain("cred-one");
    expect(within(dialog).queryByTestId("service-model-preview-result")).toBeNull();
  });

  it("centers a single upstream card and drops its connector straight to the router", async () => {
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-preview-5"));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    const card = await within(diagram).findByTestId("preview-upstream-9");
    const rect = card.querySelector("rect")!;
    const width = Number(diagram.getAttribute("width"));
    const cardCx = Number(rect.getAttribute("x")) + Number(rect.getAttribute("width")) / 2;
    expect(cardCx).toBe(width / 2);
    // 居中的单卡连线没有水平拐弯（带 Q 的曲线段会向一侧偏移）。
    const paths = card.querySelectorAll("path");
    expect(paths[paths.length - 1].getAttribute("d")).not.toContain("Q");
  });

  it("bends each upstream connector toward the central router line", async () => {
    UPSTREAMS = [
      UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini", credential_id: 1 },
    ];
    TARGETS = [TARGETS[0], { ...TARGETS[0], id: 22, provider_model_id: 12 }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-preview-5"));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    await waitFor(() => expect(within(diagram).getByTestId("preview-upstream-12")).toBeTruthy());
    const width = Number(diagram.getAttribute("width"));
    for (const id of [9, 12]) {
      const card = within(diagram).getByTestId("preview-upstream-" + id);
      const rect = card.querySelector("rect")!;
      const cx = Number(rect.getAttribute("x")) + Number(rect.getAttribute("width")) / 2;
      const paths = card.querySelectorAll("path");
      const d = paths[paths.length - 1].getAttribute("d") ?? "";
      const curve = /Q\s+[^ ]+\s+[^ ]+\s+([^ ]+)\s+[^ ]+\s+L\s+([^ ]+)/.exec(d);
      expect(curve).toBeTruthy();
      const bendX = Number(curve![1]);
      const endX = Number(curve![2]);
      expect(endX).toBe(width / 2);
      // 中心线左侧的卡片向右弯（bendX > cx），右侧的向左弯（bendX < cx）。
      expect(cx < width / 2 ? bendX > cx : bendX < cx).toBe(true);
    }
  });

  it("centers a single upstream card on the auto-routing tab too", async () => {
    // 非 shuffle 策略不画权重，但卡片行仍须居中。
    SERVICE_MODELS = [{ ...SERVICE_MODEL, routing_strategy: "decision" }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByTestId("service-model-preview-5"));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    const card = await within(diagram).findByTestId("preview-upstream-9");
    const rect = card.querySelector("rect")!;
    const cardCx = Number(rect.getAttribute("x")) + Number(rect.getAttribute("width")) / 2;
    expect(cardCx).toBe(Number(diagram.getAttribute("width")) / 2);
  });

  it("draws the strategy and downstream layers of the diagram", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: '{"weights":{"9":3,"12":1},"default_weight":2}',
      },
    ];
    UPSTREAMS = [UPSTREAM, { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini", credential_id: 1 }];
    TARGETS = [TARGETS[0], { ...TARGETS[0], id: 22, provider_model_id: 12 }];
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");

    await waitFor(() => expect(within(diagram).getByTestId("preview-upstream-9")).toBeTruthy());
    // 权重取 routing_strategy_args.weights，缺省用 default_weight。
    expect(within(diagram).getByTestId("preview-upstream-9").textContent).toContain("Weight: 3");
    expect(within(diagram).getByTestId("preview-upstream-12").textContent).toContain("Weight: 1");
    const strategy = within(diagram).getByTestId("preview-strategy");
    expect(strategy.textContent).toContain("Random Router");
    expect(strategy.textContent).toContain("Routing Weights");
    expect(strategy.textContent).toContain("3 : 1");
    // 下游盒：路由名主标题、展示名副标题、#id。
    const downstream = within(diagram).getByTestId("preview-downstream");
    expect(downstream.textContent).toContain("gpt-4o");
    expect(downstream.textContent).toContain("GPT-4o");
    expect(downstream.textContent).toContain("#5");
    // 三层有序：上游卡在策略卡之前、策略卡在下游卡之前。
    const order = Array.from(diagram.querySelectorAll("[data-testid]")).map((el) => el.getAttribute("data-testid"));
    expect(order.indexOf("preview-upstream-9")).toBeLessThan(order.indexOf("preview-strategy"));
    expect(order.indexOf("preview-strategy")).toBeLessThan(order.indexOf("preview-downstream"));
  });

  it("shows the display name for a candidate edge pointing at a downstream model row", async () => {
    // 候选边可以指向 down 行；provider-models 只返回 up 行，展示名要从服务模型列表取。
    SERVICE_MODELS = [
      SERVICE_MODEL,
      { ...SERVICE_MODEL, id: 20, name: "nested-down", name_key: "nested-down", display_name: "Nested Down" },
    ];
    TARGETS = [{ ...TARGETS[0], provider_model_id: 20 }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-preview-5"));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const card = await within(dialog).findByTestId("preview-upstream-20");
    expect(card.textContent).toContain("Nested Down");
  });

  it("falls back to default_weight and dedupes repeated candidate edges", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "simple-shuffle",
        routing_strategy_args: '{"weights":{"9":3},"default_weight":2}',
      },
    ];
    UPSTREAMS = [
      UPSTREAM,
      { ...UPSTREAM, id: 12, model_id: "gpt-4o-mini", model_name: "GPT-4o mini", credential_id: 1 },
    ];
    // 同一 provider_model_id 两条边 → 只画一张卡；12 未配置权重 → default_weight 2。
    TARGETS = [
      TARGETS[0],
      { ...TARGETS[0], id: 22 },
      { ...TARGETS[0], id: 23, provider_model_id: 12 },
    ];
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    await waitFor(() => expect(within(diagram).getByTestId("preview-upstream-12")).toBeTruthy());
    const cards = within(diagram).getAllByTestId(/^preview-upstream-/);
    expect(cards).toHaveLength(2);
    expect(within(diagram).getByTestId("preview-upstream-9").textContent).toContain("Weight: 3");
    expect(within(diagram).getByTestId("preview-upstream-12").textContent).toContain("Weight: 2");
    expect(within(diagram).getByTestId("preview-strategy").textContent).toContain("3 : 2");
  });

  it("renders non-shuffle strategies with their localized title and params", async () => {
    // 决策模型服务归自动 Tab，先切过去再预览。
    SERVICE_MODELS = [
      { ...SERVICE_MODEL, routing_strategy: "decision", routing_strategy_args: '{"decision_model_id":21}' },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const strategy = await within(dialog).findByTestId("preview-strategy");
    expect(strategy.textContent).toContain("Decision model routing");
    expect(strategy.textContent).not.toContain("Random Router");
    expect(strategy.textContent).not.toContain("Routing Weights");
  });

  it("shows llm and keyword strategy titles and params in the preview diagram", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "llm",
        routing_strategy_args: '{"llm_model_id":9,"max_candidates":4}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const strategy = await within(dialog).findByTestId("preview-strategy");
    expect(strategy.textContent).toContain("LLM routing");
    expect(strategy.textContent).toContain("LLM model");
  });

  it("shows keyword strategy title and params in the preview diagram", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args: '{"rules":[{"keywords":["python","代码"],"provider_model_id":9}]}',
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const strategy = await within(dialog).findByTestId("preview-strategy");
    expect(strategy.textContent).toContain("Keyword routing");
    expect(strategy.textContent).toContain("Keyword rules");
  });

  it("localizes the diagram labels in Chinese", async () => {
    setLang("zh-CN");
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "预览" }));
    const dialog = await screen.findByRole("dialog", { name: "路由预览" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    expect(within(diagram).getByText("上游模型（Upstream Models）")).toBeTruthy();
    expect(within(diagram).getByText("下游模型（Downstream Model）")).toBeTruthy();
    expect(within(diagram).getByText("Unified Model")).toBeTruthy();
  });

  it("shows a loading placeholder while candidate upstreams load", async () => {
    TARGETS_PENDING = true;
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    expect(within(diagram).getByTestId("preview-upstream-loading").textContent).toContain(
      "Loading candidate upstreams",
    );
    expect(within(diagram).queryByTestId("preview-upstream-9")).toBeNull();
  });

  it("surfaces a candidate upstream loading error", async () => {
    TARGETS_ERROR = true;
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    await waitFor(() =>
      expect(within(diagram).getByTestId("preview-upstream-error").textContent).toContain(
        "Failed to load candidate upstreams",
      ),
    );
    expect(within(diagram).queryByTestId("preview-upstream-9")).toBeNull();
  });

  it("shows an empty placeholder when there are no candidate upstreams", async () => {
    TARGETS = [];
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "Preview" }));
    const dialog = await screen.findByRole("dialog", { name: "Preview routing" });
    const diagram = await within(dialog).findByTestId("service-model-preview-diagram");
    expect(await within(diagram).findByTestId("preview-upstream-empty")).toBeTruthy();
  });

  it("localizes strategy names, descriptions and field labels in Chinese", async () => {
    setLang("zh-CN");
    renderPage();

    // 列表中的策略标签也走 i18n，而不是直接显示路由策略名。
    expect(await screen.findByText("加权随机")).toBeTruthy();

    expect(await screen.findByRole("tab", { name: /简单路由/ })).toBeTruthy();
    expect(screen.getByRole("tab", { name: /自动路由/ })).toBeTruthy();

    // 简单 Tab 新建默认加权随机并显示权重文案。
    const button = await screen.findByTestId("service-model-new");
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(button);
    const dialog = await screen.findByRole("dialog", { name: "新建模型服务" });

    const select = within(dialog).getByTestId("service-model-strategy");
    expect(inputOf(select).value).toBe("加权随机");
    expect(
      within(dialog).getByText("按本路由实例配置的权重随机选择候选（routing_strategy_args.weights）。"),
    ).toBeTruthy();
    expect(within(dialog).getByText("权重")).toBeTruthy();
    expect(within(dialog).getByText("默认权重")).toBeTruthy();

    // 简单 Tab 只含本类策略，选不到自动类的 decision。
    expect(await selectOptionTexts(select)).not.toContain("决策模型路由");
  });

  it("localizes the auto tab new model service drawer in Chinese", async () => {
    setLang("zh-CN");
    renderPage();
    // 等策略目录就绪：tab 文案含数量，加载中不渲染。
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const button = await screen.findByTestId("service-model-new");
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(button);
    const dialog = await screen.findByRole("dialog", { name: "新建模型服务" });

    const select = within(dialog).getByTestId("service-model-strategy");
    expect(inputOf(select).value).toBe("决策模型路由");
    expect(within(dialog).getByText("决策模型")).toBeTruthy();
    expect(
      within(dialog).getByText(
        "由决策模型按名称与说明选择层级，再取该层级模型池中最便宜的上游模型。所选层级未定义或池为空时回退到回退层级，判定调用失败时使用默认模型。",
      ),
    ).toBeTruthy();
    expect(within(dialog).getByTestId("service-model-required-hint").textContent).toContain("决策模型");
  });

  it("localizes llm and keyword strategies in the auto routing tab", async () => {
    setLang("zh-CN");
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    const button = await screen.findByTestId("service-model-new");
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(button);
    const dialog = await screen.findByRole("dialog", { name: "新建模型服务" });

    const select = within(dialog).getByTestId("service-model-strategy");
    const optionTexts = await selectOptionTexts(select);
    expect(optionTexts).toEqual(expect.arrayContaining(["大模型路由", "关键字路由"]));

    // llm：字段标题与说明走显式映射。
    await selectOptionIn(select, "大模型路由");
    expect(within(dialog).getByText("大模型")).toBeTruthy();
    expect(within(dialog).getByText("最大候选数")).toBeTruthy();
    expect(within(dialog).getByTestId("service-model-required-hint").textContent).toContain("大模型");

    // keyword：rules 走关键字规则编辑器，字段标题必须是本地化文案。
    await selectOptionIn(select, "关键字路由");
    expect(within(dialog).getByText("关键字规则")).toBeTruthy();
  });

  it("uses the routing settings title in Chinese", async () => {
    setLang("zh-CN");
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: "路由设置" }));
    const dialog = await screen.findByRole("dialog", { name: /路由设置 · gpt-4o/ });
    expect(within(dialog).getByTestId("service-model-strategy")).toBeTruthy();
  });

  it("shows only simple-routing models on the simple tab and auto-routing models on the auto tab", async () => {
    SERVICE_MODELS = [
      SERVICE_MODEL,
      {
        ...SERVICE_MODEL,
        id: 6,
        name: "auto-svc",
        name_key: "auto-svc",
        display_name: "Auto Service",
        routing_strategy: "decision",
        routing_strategy_args: '{"decision_model_id":21}',
      },
    ];
    renderPage();

    const simpleTab = await screen.findByTestId("service-model-tab-simple");
    const autoTab = await screen.findByTestId("service-model-tab-auto");
    expect(simpleTab.getAttribute("aria-selected")).toBe("true");
    expect(autoTab.getAttribute("aria-selected")).toBe("false");
    expect(await screen.findByText("GPT-4o")).toBeTruthy();
    expect(screen.queryByText("Auto Service")).toBeNull();
    expect(simpleTab.textContent).toContain("1");
    expect(autoTab.textContent).toContain("1");

    fireEvent.click(autoTab);
    expect(await screen.findByText("Auto Service")).toBeTruthy();
    expect(screen.queryByText("GPT-4o")).toBeNull();
    expect(screen.getByTestId("service-model-tab-auto").getAttribute("aria-selected")).toBe("true");
  });

  it("shows the tab-specific empty state and opens a drawer scoped to that tab", async () => {
    renderPage();
    await screen.findByTestId("service-model-tab-simple");
    fireEvent.click(screen.getByTestId("service-model-tab-auto"));

    expect(await screen.findByText("No auto-routing model services yet")).toBeTruthy();
    // 空态入口与页头按钮同名：按 testid 区分，空态入口可以直接点开抽屉。
    fireEvent.click(screen.getByTestId("service-model-empty-new"));
    await screen.findByRole("dialog", { name: "New model service" });

    const strategy = screen.getByTestId("service-model-strategy");
    expect(inputOf(strategy).value).toBe("Decision model routing");
    const optionTexts = await selectOptionTexts(strategy);
    expect(optionTexts.length).toBeGreaterThan(0);
    expect(
      optionTexts.every((label) =>
        ["Decision model routing", "Keyword routing", "LLM routing"].includes(label),
      ),
    ).toBe(true);
  });

  it("limits new model service strategies to the active tab", async () => {
    renderPage();
    const dialog = await openNewDrawer("simple");
    const simple = dialog.querySelector('[data-testid="service-model-strategy"]') as HTMLElement;
    const simpleOptions = await selectOptionTexts(simple);
    expect(inputOf(simple).value).toBe("Weighted shuffle");
    expect(simpleOptions.length).toBeGreaterThan(0);
    expect(simpleOptions.every((label) => ["Weighted shuffle", "Cost based"].includes(label))).toBe(true);

    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "New model service" })).toBeNull());

    const autoDialog = await openNewDrawer("auto");
    const auto = autoDialog.querySelector('[data-testid="service-model-strategy"]') as HTMLElement;
    const autoOptions = await selectOptionTexts(auto);
    expect(inputOf(auto).value).toBe("Decision model routing");
    expect(autoOptions.length).toBeGreaterThan(0);
    expect(
      autoOptions.every((label) =>
        ["Decision model routing", "Keyword routing", "LLM routing"].includes(label),
      ),
    ).toBe(true);
  });

  it("groups all strategies by category in the routing drawer", async () => {
    renderPage();
    const dialog = await openRouting();
    const select = await within(dialog).findByTestId("service-model-strategy");

    // 选项按 Simple routing → Auto routing 分组顺序排列。
    expect(await selectOptionTexts(select)).toEqual([
      "Cost based",
      "Weighted shuffle",
      "Decision model routing",
      "Keyword routing",
      "LLM routing",
    ]);
  });

  it("moves a model to the auto tab after switching strategy in the routing drawer", async () => {
    renderPage();
    const dialog = await openRouting();
    // 路由设置抽屉允许跨类切换：从简单模型的 simple-shuffle 切到自动类的 decision。
    await selectOptionIn(within(dialog).getByTestId("service-model-strategy"), "Decision model routing");
    await pickDecisionModel(within(dialog), String(DECISION_UPSTREAM.id));
    const save = within(dialog).getByTestId("service-model-save") as HTMLButtonElement;
    await waitFor(() => expect(save.disabled).toBe(false));

    // 保存前先模拟服务端已改成决策策略：PUT 返回后列表刷新即按新策略归类。
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "decision",
        routing_strategy_args: '{"decision_model_id":21}',
      },
    ];
    fireEvent.click(save);
    await waitFor(() => expect(callBodies("/admin/service-models/5", "PUT")).toHaveLength(1));
    await waitPanelsClosed();
    await pressEscape();
    await waitFor(() => expect(screen.queryByRole("dialog", { name: /Routing settings/ })).toBeNull());

    // 抽屉关闭后仍停在简单 Tab：改归自动类的行不在简单 Tab 里。
    expect(screen.getByTestId("service-model-tab-simple").getAttribute("aria-selected")).toBe("true");
    await waitFor(() => expect(screen.queryByText("GPT-4o")).toBeNull());
    expect(screen.getByText("No simple-routing model services yet")).toBeTruthy();

    fireEvent.click(screen.getByTestId("service-model-tab-auto"));
    expect(await screen.findByText("GPT-4o")).toBeTruthy();
  });

  it("shows the model type column immediately after the name column", async () => {
    SERVICE_MODELS = [{ ...SERVICE_MODEL, mode: "embedding" }];
    renderPage();
    await screen.findByText("GPT-4o");
    const headers = screen.getAllByRole("columnheader").map((h) => h.textContent?.trim());
    const nameIndex = headers.indexOf("Public name");
    expect(nameIndex).toBeGreaterThanOrEqual(0);
    expect(headers[nameIndex + 1]).toBe("Model type");
    expect(screen.getByTestId("service-model-mode-5").textContent).toBe("Embedding");
  });

  it("renders the passthrough mode label for custom API routes", async () => {
    SERVICE_MODELS = [{ ...SERVICE_MODEL, mode: "passthrough" }];
    renderPage();
    await screen.findByText("GPT-4o");
    expect(screen.getByTestId("service-model-mode-5").textContent).toBe("Passthrough");
  });

  it("keeps the model type and routing strategy headers and cells on one line", async () => {
    renderPage();
    await screen.findByText("GPT-4o");
    expect(screen.getByRole("columnheader", { name: "Model type" }).className).toContain("whitespace-nowrap");
    expect(screen.getByRole("columnheader", { name: "Routing strategy" }).className).toContain(
      "whitespace-nowrap",
    );
    expect(screen.getByTestId("service-model-mode-5").closest("td")?.className).toContain("whitespace-nowrap");
    expect(screen.getByText("Weighted shuffle").closest("td")?.className).toContain("whitespace-nowrap");
    expect(screen.getByTestId("service-model-delete-5").closest("td")?.className).toContain("whitespace-nowrap");
  });

  it("renders a dash and no fabricated mode when the API omits mode", async () => {
    SERVICE_MODELS = [{ ...SERVICE_MODEL, mode: undefined }];
    renderPage();
    await screen.findByText("GPT-4o");
    const modeCell = screen.getByTestId("service-model-mode-5");
    expect(modeCell.textContent).toBe("—");
    expect(within(modeCell).queryByText("Chat")).toBeNull();
    expect(within(modeCell).queryByText("Embedding")).toBeNull();
    expect(within(modeCell).queryByText("Decisions")).toBeNull();
  });
  it("offers service models as upstream and excludes the current route", async () => {
    SERVICE_MODELS = [
      SERVICE_MODEL,
      {
        ...SERVICE_MODEL,
        id: 8,
        name: "child-route",
        name_key: "child-route",
        display_name: "Child Route",
      },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-routing-5"));
    const dialog = await screen.findByRole("dialog", { name: /Routing settings/ });
    const select = await within(dialog).findByTestId("new-target-provider");
    await selectOptionIn(select, "Child Route · Service model (#8)");
    expect(await selectOptionTexts(select)).not.toContain("GPT-4o · Service model (#5)");
  });

  it("renders saved service-model targets with their display label", async () => {
    SERVICE_MODELS = [
      SERVICE_MODEL,
      {
        ...SERVICE_MODEL,
        id: 8,
        name: "child-route",
        name_key: "child-route",
        display_name: "Child Route",
      },
    ];
    TARGETS = [{ ...TARGETS[0], id: 22, provider_model_id: 8 }];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-routing-5"));
    const dialog = await screen.findByRole("dialog", { name: /Routing settings/ });
    await waitFor(() => {
      expect(within(dialog).getByTestId("target-provider-8").textContent).toContain(
        "Child Route · Service model (#8)",
      );
    });
  });

  it("excludes the current route from weight targets", async () => {
    SERVICE_MODELS = [
      { ...SERVICE_MODEL, routing_strategy: "simple-shuffle" },
      { ...SERVICE_MODEL, id: 8, name: "child-route", name_key: "child-route" },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-routing-5"));
    const dialog = await screen.findByRole("dialog", { name: /Routing settings/ });
    fireEvent.click(within(dialog).getByTestId("weights-add"));
    const select = await within(dialog).findByTestId("weights-provider-0");
    await selectOptionIn(select, /\(#8\)$/);
    expect((await selectOptionTexts(select)).some((text) => text.endsWith("(#5)"))).toBe(false);
  });

  it("offers service models as keyword-rule targets and excludes the current route", async () => {
    SERVICE_MODELS = [
      {
        ...SERVICE_MODEL,
        routing_strategy: "keyword",
        routing_strategy_args:
          '{"rules":[{"keywords":["alpha"],"provider_model_id":8}]}',
      },
      { ...SERVICE_MODEL, id: 8, name: "child-route", name_key: "child-route", display_name: "Child Route" },
    ];
    renderPage();
    fireEvent.click(await screen.findByTestId("service-model-tab-auto"));
    fireEvent.click(await screen.findByTestId("service-model-routing-5"));
    const dialog = await screen.findByRole("dialog", { name: /Routing settings/ });
    const select = await within(dialog).findByTestId("keyword-rule-provider-0");
    await selectOptionIn(select, "Child Route · Service model (#8)");
    expect((await selectOptionTexts(select)).some((text) => text.endsWith("(#5)"))).toBe(false);
  });

});
