import { expect, type APIRequestContext, type Locator, type Page } from "@playwright/test";

export const ADMIN_TOKEN = "e2e-admin";

export async function login(page: Page) {
  await page.goto("/ui/login");
  await page.getByRole("button", { name: "Sign in with admin token", exact: true }).click();
  await page.getByLabel("Access token").fill(ADMIN_TOKEN);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
}

export async function loginAsUser(page: Page, email: string, password: string) {
  await page.goto("/ui/login");
  await page.getByLabel("Username or email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("heading", { name: "My dashboard" })).toBeVisible();
}

/**
 * openModelServices 进入模型服务页并切到自动路由 Tab。
 *
 * 页面默认停在简单路由 Tab，而 e2e 夹具（seed / createServiceModel）建的都是
 * decision 策略服务，归自动路由；不切 Tab 既看不到这些行，也点不到自动类策略的新建表单。
 */
export async function openModelServices(page: Page) {
  await page.getByRole("link", { name: "Model services" }).click();
  await expect(page.getByRole("heading", { name: "Model services" })).toBeVisible();
  await page.getByRole("tab", { name: /^Auto routing/ }).click();
  await expect(page.getByRole("tab", { name: /^Auto routing/ })).toHaveAttribute("aria-selected", "true");
}

/**
 * openAutoNewService 在自动路由 Tab 打开新建抽屉。
 *
 * 自动 Tab 为空时页头按钮与空态入口按钮同名（New model service），按 testid 只取页头按钮。
 * 新建按钮在策略目录加载完前是禁用的（没有策略就配不出表单），等按钮可用再点。
 */
export async function openAutoNewService(page: Page) {
  const button = page.getByTestId("service-model-new");
  await expect(button).toBeEnabled();
  await button.click();
  return page.getByRole("dialog", { name: "New model service" });
}

/** DECISION_TIERS 是 decision 策略的默认层级夹具，与前端默认值对齐。 */
export const DECISION_TIERS = [
  { id: "simple", name: "SIMPLE", description: "" },
  { id: "medium", name: "MEDIUM", description: "" },
  { id: "complex", name: "COMPLEX", description: "" },
];

/** decisionArgs 拼出 decision 策略的最小合法配置（含 tiers 与 fallback_tier）。 */
export function decisionArgs(decisionModelID: number): string {
  return JSON.stringify({
    decision_model_id: decisionModelID,
    tiers: DECISION_TIERS,
    fallback_tier: "medium",
    default_model_id: 0,
  });
}

/** createCredentialInDialog 在供应商抽屉里新建凭据并等待其自动勾选。 */
export async function createCredentialInDialog(page: Page, name: string) {
  await page.getByRole("button", { name: "New credential" }).click();
  const dialog = page.getByRole("dialog", { name: "New credential" });
  await dialog.getByLabel("Name").fill(name);
  await dialog.getByLabel("API key").fill("sk-mock");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(page.getByRole("checkbox", { name, exact: true })).toBeChecked();
}

/**
 * seed 用 API 准备基础资源，避免每个用例都走一遍 UI。
 *
 * 新的模型结构是两段式：上游 provider model（供应商 + 凭据 + 上游模型 ID）
 * 经一条候选边连到下游 service model（调用方看到的对外名）。
 * 密钥只绑定下游名，`/v1/models` 与请求体里用的都是这个对外名。
 */
export async function seed(request: APIRequestContext, suffix: string) {
  const headers = { Authorization: "Bearer " + ADMIN_TOKEN };
  const credential = await request.post("/admin/credentials", {
    headers,
    data: { name: "cred-" + suffix, description: "e2e", secrets: [{ key: "api_key", value: "sk-mock", location: "header" }] },
  });
  expect(credential.ok()).toBeTruthy();
  const credentialID = (await credential.json()).id as number;

  const model = await request.post("/admin/provider-models", {
    headers,
    data: {
      provider: "openai",
      model_id: "mock-model-" + suffix,
      model_name: "Mock " + suffix,
      url: "http://127.0.0.1:19090/v1",
      protocol_types: ["openai-completions"],
      credential_id: credentialID,
      enabled: true,
    },
  });
  expect(model.ok()).toBeTruthy();
  const modelID = (await model.json()).id as number;

  // 下游对外名：名字即调用方在 `model` 字段里填的值。
  const serviceName = "svc-" + suffix;
  const service = await request.post("/admin/service-models", {
    headers,
    data: {
      name: serviceName,
      display_name: "Mock " + suffix,
      routing_strategy: "decision",
      routing_strategy_args: decisionArgs(modelID),
      enabled: true,
    },
  });
  expect(service.ok()).toBeTruthy();
  const serviceModelID = (await service.json()).id as number;

  const target = await request.post("/admin/service-models/" + serviceModelID + "/targets", {
    headers,
    data: { provider_model_id: modelID, priority: 0, enabled: true, tier: "medium" },
  });
  expect(target.ok()).toBeTruthy();

  const user = await request.post("/admin/users", {
    headers,
    data: {
      username: "user-" + suffix,
      email: `user-${suffix}@example.com`,
      password: "e2e-password",
    },
  });
  expect(user.ok()).toBeTruthy();
  const userID = (await user.json()).id as number;

  const key = await request.post("/admin/keys", {
    headers,
    data: {
      name: "key-" + suffix,
      user_id: userID,
      max_tokens: 0,
      bindings: [{ service_model_id: serviceModelID }],
    },
  });
  expect(key.ok()).toBeTruthy();
  const keyBody = await key.json();
  return {
    /** 上游模型主键：价目、连通性、用量明细的计价维度。 */
    modelID,
    serviceModelID,
    modelName: "Mock " + suffix,
    /** 调用方在请求体 `model` 字段里填的下游对外名。 */
    modelKey: serviceName,
    /** 上游 model_id：用量明细的 `model` 列与实际转发目标。 */
    upstreamModelKey: "mock-model-" + suffix,
    token: keyBody.token as string,
  };
}
/** createCredential 建一条凭据并回 ID：上游模型只能经 credential_id 取密钥。 */
export async function createCredential(request: APIRequestContext, name: string): Promise<number> {
  const res = await request.post("/admin/credentials", {
    headers: { Authorization: "Bearer " + ADMIN_TOKEN },
    data: { name, description: "e2e", secrets: [{ key: "api_key", value: "sk-mock", location: "header" }] },
  });
  expect(res.ok()).toBeTruthy();
  return (await res.json()).id as number;
}

/**
 * createServiceModel 建一个下游对外名并连一条候选边到给定上游模型。
 * 策略固定用 decision：decisionArgs 会补齐必填的 decision_model_id、tiers 与 fallback_tier，
 * 最适合 e2e 造数据。
 */
export async function createServiceModel(
  request: APIRequestContext,
  input: { name: string; displayName?: string; providerModelID: number },
): Promise<number> {
  const headers = { Authorization: "Bearer " + ADMIN_TOKEN };
  const created = await request.post("/admin/service-models", {
    headers,
    data: {
      name: input.name,
      display_name: input.displayName ?? input.name,
      routing_strategy: "decision",
      routing_strategy_args: decisionArgs(input.providerModelID),
      enabled: true,
    },
  });
  expect(created.ok()).toBeTruthy();
  const serviceModelID = (await created.json()).id as number;

  const target = await request.post("/admin/service-models/" + serviceModelID + "/targets", {
    headers,
    data: { provider_model_id: input.providerModelID, priority: 0, enabled: true, tier: "medium" },
  });
  expect(target.ok()).toBeTruthy();
  return serviceModelID;
}

/** providerModelID 按上游 model_id 反查主键。 */
export async function providerModelID(request: APIRequestContext, modelKey: string): Promise<number> {
  const res = await request.get("/admin/provider-models", {
    headers: { Authorization: "Bearer " + ADMIN_TOKEN },
  });
  expect(res.ok()).toBeTruthy();
  const models = (await res.json()).models as { id: number; model_id: string }[];
  const found = models.find((m) => m.model_id === modelKey);
  expect(found).toBeTruthy();
  return found!.id;
}

/**
 * createDecisionModel 建一个决策协议的上游行并回 ID。
 *
 * 决策模型字段的下拉只列协议集合含决策协议（openai-decisions / systemone）的行，
 * 普通 chat 上游（openai-completions）选不中，所以 e2e 走 UI 选决策模型前必须先有这一行。
 */
export async function createDecisionModel(
  request: APIRequestContext,
  input: { modelKey: string; credentialID: number },
): Promise<number> {
  const res = await request.post("/admin/provider-models", {
    headers: { Authorization: "Bearer " + ADMIN_TOKEN },
    data: {
      provider: "openai",
      model_id: input.modelKey,
      model_name: "Decision " + input.modelKey,
      url: "http://127.0.0.1:19090/v1",
      protocol_types: ["openai-decisions"],
      credential_id: input.credentialID,
      enabled: true,
    },
  });
  expect(res.ok()).toBeTruthy();
  return (await res.json()).id as number;
}

/**
 * seedAssistantServiceModel 建一个管理助手用的 chat 服务模型（simple-shuffle 策略）。
 * 只建一条候选边，不依赖决策模型调用；mock 上游对带 tools 的流式请求返回脚本化工具调用。
 */
export async function seedAssistantServiceModel(
  request: APIRequestContext,
  suffix: string,
): Promise<{ serviceModelID: number; serviceModelName: string }> {
  const headers = { Authorization: "Bearer " + ADMIN_TOKEN };
  const credentialID = await createCredential(request, "cred-assistant-" + suffix);
  const model = await request.post("/admin/provider-models", {
    headers,
    data: {
      provider: "openai",
      model_id: "mock-model-assistant-" + suffix,
      model_name: "Assistant Mock " + suffix,
      url: "http://127.0.0.1:19090/v1",
      protocol_types: ["openai-completions"],
      credential_id: credentialID,
      enabled: true,
    },
  });
  expect(model.ok()).toBeTruthy();
  const providerModelID = (await model.json()).id as number;

  const serviceName = "svc-assistant-" + suffix;
  const service = await request.post("/admin/service-models", {
    headers,
    data: {
      name: serviceName,
      display_name: "Assistant Mock " + suffix,
      routing_strategy: "simple-shuffle",
      routing_strategy_args: "{}",
      enabled: true,
    },
  });
  expect(service.ok()).toBeTruthy();
  const serviceModelID = (await service.json()).id as number;

  const target = await request.post("/admin/service-models/" + serviceModelID + "/targets", {
    headers,
    data: { provider_model_id: providerModelID, priority: 0, enabled: true, tier: "medium" },
  });
  expect(target.ok()).toBeTruthy();
  return { serviceModelID, serviceModelName: serviceName };
}

/** enableAssistantViaAPI 保存助手配置并确认就绪（供不侧重 UI 配置流程的用例使用）。 */
export async function enableAssistantViaAPI(request: APIRequestContext, serviceModelID: number) {
  const res = await request.put("/admin/assistant/config", {
    headers: { Authorization: "Bearer " + ADMIN_TOKEN },
    data: {
      enabled: true,
      service_model_id: serviceModelID,
      reviewer_service_model_id: 0,
      risk_threshold: 80,
      approval_timeout_seconds: 600,
      rebuild_internal_key: false,
    },
  });
  expect(res.ok()).toBeTruthy();
  const config = await res.json();
  expect(config.enabled).toBe(true);
  expect(config.ready).toBe(true);
  return config;
}

/**
 * chooseSelect 驱动 TDesign Select：点击触发 input，在 document.body 可见下拉面板中按精确文本选选项。
 * 不用 locator.selectOption（TDesign 非原生 select），不限制在 dialog 内（下拉 portal 在 body 下）。
 */
export async function chooseSelect(
  page: Page,
  target: { label?: string | RegExp; testId?: string },
  option: string | RegExp,
  opts?: { multiple?: boolean },
): Promise<void> {
  let trigger: Locator;
  if (target.testId) {
    trigger = page.getByTestId(target.testId).locator("input").first();
  } else if (target.label) {
    const resolved = page.getByLabel(target.label).first();
    await expect(resolved).toBeVisible();
    const tag = await resolved.evaluate((el) => el.tagName.toLowerCase());
    trigger = tag === "input" || tag === "textarea" ? resolved : resolved.locator("input").first();
  } else {
    throw new Error("chooseSelect requires label or testId");
  }
  await expect(trigger).toBeEnabled();
  await trigger.click();

  const panels = page.locator(".t-popup.t-select__dropdown:visible");
  await expect(panels.last()).toBeVisible();
  const panel = panels.last();
  const items = panel.locator("li.t-select-option");
  const count = await items.count();
  const indexes: number[] = [];
  for (let i = 0; i < count; i++) {
    const txt = ((await items.nth(i).textContent()) ?? "").trim();
    const ok = typeof option === "string" ? txt === option : option.test(txt);
    if (ok) indexes.push(i);
  }
  if (indexes.length !== 1) {
    throw new Error(
      "Expected exactly 1 matching TDesign option for " + String(option) + ", got " + indexes.length,
    );
  }
  await items.nth(indexes[0]).click();

  if (!opts?.multiple) {
    await expect(panel).toBeHidden();
  }
}

/**
 * clickCheckbox 驱动 TDesign Checkbox：原生 input 被 1px 隐藏并由可见 label 承接点击，
 * 直接对 input 调 check() 会被可见装饰节点拦截；这里按可见 label 文本点击根 label 触发勾选。
 */
export async function clickCheckbox(scope: Page | Locator, label: string | RegExp): Promise<void> {
  const box = scope.locator("label.t-checkbox").filter({ hasText: label });
  await expect(box).toHaveCount(1);
  await box.click();
}

/**
 * fillDateTime 驱动 TDesign DatePicker（allowInput + needConfirm=false；手动输入必须 Enter 提交）。
 * 输入后 Enter；由调用方原有 URL/状态断言确认生效。TimePicker 请用 fillTime。
 */
export async function fillDateTime(
  scope: Page | Locator,
  label: string | RegExp,
  value: string,
): Promise<void> {
  const input = scope.getByLabel(label).first();
  await expect(input).toBeVisible();
  await input.fill(value);
  await input.press("Enter");
}

/**
 * fillTime 驱动 TDesign TimePicker：已核实 allowInput 仅 blur 后约 150ms 提交、Enter 不提交。
 * 需要面板确认的路径由调用方另行测试，不在此 helper 内。
 */
export async function fillTime(
  scope: Page | Locator,
  label: string | RegExp,
  value: string,
): Promise<void> {
  const input = scope.getByLabel(label).first();
  await expect(input).toBeVisible();
  await input.fill(value);
  await input.blur();
  await expect(input).toHaveValue(value, { timeout: 2000 });
}
