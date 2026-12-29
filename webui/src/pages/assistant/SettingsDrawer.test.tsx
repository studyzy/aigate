const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

const state = vi.hoisted(() => ({
  api: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: state.api,
  downloadFile: vi.fn(),
  UNAUTHORIZED_EVENT: "aigate:unauthorized",
}));

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ApiKey, ServiceModel } from "@/api/types";
import { setLang } from "@/i18n";
import type { AssistantConfig, AssistantConfigInput } from "@/lib/assistantApi";
import { ApiError } from "@/lib/errors";

import { SettingsDrawer } from "./SettingsDrawer";

function model(
  id: number,
  name: string,
  mode: ServiceModel["mode"],
  enabled = true,
  reviewerCompatible = mode === "chat",
): ServiceModel {
  return {
    id,
    kind: "down",
    protocol_type: "",
    mode,
    reviewer_compatible: reviewerCompatible,
    name,
    name_key: name,
    display_name: name,
    description: "",
    enabled,
    aliases: [],
    routing_strategy: "priority",
    routing_strategy_args: "",
    classification_frequency: "every_request",
    context_window: 0,
    max_output_tokens: 0,
    supports_image: false,
    effort_levels: [],
    created_at: "",
    updated_at: "",
  };
}

function binding(service_model_id: number, name: string) {
  return {
    service_model_id,
    name,
    name_key: name,
    display_name: name,
    description: "",
    enabled: true,
    context_window: 0,
    max_output_tokens: 0,
    supports_image: false,
    effort_levels: "",
  };
}

function makeKey(overrides: Partial<ApiKey> = {}): ApiKey {
  return {
    id: 3,
    name: "assistant-key",
    user_id: 1,
    group_id: 0,
    proxy_token_prefix: "sk-ag-abc",
    max_tokens: 1000,
    token_quota_rules: "",
    rpm_limit: 10,
    tpm_limit: 20,
    max_parallel_requests: 2,
    model_rpm_limit: {},
    model_tpm_limit: {},
    enabled: true,
    expires_at: "2027-01-01T00:00:00Z",
    expired_at: null,
    created_at: "",
    updated_at: "",
    bindings: [binding(1, "chat-a")],
    ...overrides,
  };
}

function makeConfig(overrides: Partial<AssistantConfig> = {}): AssistantConfig {
  return {
    enabled: true,
    ready: true,
    service_model_id: 1,
    service_model_name: "chat-a",
    service_model_valid: true,
    reviewer_service_model_id: 0,
    reviewer_service_model_name: "chat-a",
    reviewer_service_model_valid: true,
    risk_threshold: 80,
    approval_timeout_seconds: 600,
    internal_key: {
      id: 3,
      name: "assistant-key",
      prefix: "sk-ag-abc",
      owner_id: 1,
      owner_username: "admin",
      owner_enabled: true,
      enabled: true,
      expires_at: "2027-01-01T00:00:00Z",
      status: "ready",
      ready: true,
    },
    updated_by: 1,
    updated_by_username: "admin",
    updated_at: "2026-12-28T12:00:00Z",
    version: 1,
    ...overrides,
  };
}

let configData: AssistantConfig;
let keyData: ApiKey;
let modelsData: ServiceModel[];
let putConfigBodies: AssistantConfigInput[];
let putKeyCalls: Array<{ path: string; body: Record<string, unknown> }>;
let failConfigPut: Error | null;
let failModelsQuery: boolean;
let failKeyQuery: boolean;

beforeEach(() => {
  setLang("en");
  configData = makeConfig();
  keyData = makeKey();
  modelsData = [
    model(1, "chat-a", "chat"),
    model(2, "chat-b", "chat"),
    model(3, "embed-a", "embedding"),
    model(4, "chat-disabled", "chat", false),
    model(5, "chat-incompat", "chat", true, false),
  ];
  putConfigBodies = [];
  putKeyCalls = [];
  failConfigPut = null;
  failModelsQuery = false;
  failKeyQuery = false;
  state.api.mockReset();
  state.api.mockImplementation(async (path: string, init?: RequestInit) => {
    if (path === "/admin/assistant/config") {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as AssistantConfigInput;
        putConfigBodies.push(body);
        if (failConfigPut) throw failConfigPut;
        configData = {
          ...configData,
          ...body,
          version: configData.version + 1,
          ...(body.rebuild_internal_key
            ? {
                ready: true,
                internal_key: { ...configData.internal_key, prefix: "sk-ag-new", ready: true, ready_reason: undefined, status: "ready" },
              }
            : {}),
        };
        return configData;
      }
      return configData;
    }
    if (path === "/admin/service-models") {
      if (failModelsQuery) throw new ApiError("models unavailable", 500);
      return { service_models: modelsData };
    }
    if (path === `/admin/keys/${keyData.id}`) {
      if (failKeyQuery) throw new ApiError("key unavailable", 500);
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        putKeyCalls.push({ path, body });
        keyData = { ...keyData, ...(body as Partial<ApiKey>) };
        return keyData;
      }
      return keyData;
    }
    return {};
  });
});

afterEach(() => {
  cleanup();
  setLang("en");
});

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});

function renderDrawer() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <SettingsDrawer open onClose={vi.fn()} />
    </QueryClientProvider>,
  );
}

async function openSettings() {
  const dialog = await screen.findByRole("dialog", { name: "Assistant settings" });
  await waitFor(() => expect(screen.getByRole("combobox", { name: "Assistant model" })).toBeTruthy());
  return dialog;
}

function reviewerGroupModels() {
  modelsData = [
    model(1, "chat-a", "chat", true, true),
    model(2, "chat-incompat", "chat", true, false),
    model(3, "chat-disabled", "chat", false, true),
    model(6, "decision-a", "decisions", true),
    model(7, "decision-disabled", "decisions", false),
  ];
}

function optionTexts(parent: HTMLSelectElement | HTMLOptGroupElement): string[] {
  return Array.from(parent.querySelectorAll("option")).map((option) => option.textContent ?? "");
}

describe("SettingsDrawer", () => {
  it("lists only enabled chat models and warns about using the same reviewer model", async () => {
    renderDrawer();
    await openSettings();
    const assistant = screen.getByRole("combobox", { name: "Assistant model" }) as HTMLSelectElement;
    const assistantOptions = Array.from(assistant.options).map((option) => option.textContent ?? "");
    expect(assistantOptions).toContain("chat-a (#1)");
    expect(assistantOptions).toContain("chat-b (#2)");
    expect(assistantOptions).toContain("chat-incompat (#5)");
    expect(assistantOptions.some((text) => text.includes("embed-a"))).toBe(false);
    expect(assistantOptions.some((text) => text.includes("chat-disabled"))).toBe(false);
    const reviewer = screen.getByRole("combobox", { name: "Reviewer model" }) as HTMLSelectElement;
    const reviewerOptions = Array.from(reviewer.options).map((option) => option.textContent ?? "");
    expect(reviewerOptions.some((text) => text.includes("Same as assistant model"))).toBe(true);
    expect(reviewerOptions).toContain("chat-a (#1)");
    expect(reviewerOptions).toContain("chat-b (#2)");
    expect(reviewerOptions.some((text) => text.includes("embed-a"))).toBe(false);
    expect(reviewerOptions.some((text) => text.includes("chat-incompat"))).toBe(false);
    expect(
      screen.getAllByText(/Not recommended: review and execution use the same model/).length,
    ).toBeGreaterThan(0);
    expect(screen.getByText(/OpenAI Chat Completions protocol/)).toBeTruthy();
  });

  it("shows not-ready reasons and the four-step configuration guide", async () => {
    configData = makeConfig({
      ready: false,
      ready_reason: "internal key binding missing",
      service_model_valid: false,
      service_model_problem: "service model is disabled",
      reviewer_service_model_valid: false,
      reviewer_service_model_problem: "reviewer service model must use the OpenAI Chat Completions protocol",
      internal_key: {
        ...makeConfig().internal_key,
        status: "not_ready",
        ready: false,
        ready_reason: "internal key binding missing",
      },
    });
    renderDrawer();
    await openSettings();
    expect(screen.getByText("Not ready: internal key binding missing")).toBeTruthy();
    expect(screen.getByText(/service model is disabled/)).toBeTruthy();
    expect(screen.getByText(/reviewer service model must use the OpenAI Chat Completions protocol/)).toBeTruthy();
    expect(screen.getByText("Configuration guide")).toBeTruthy();
    expect(screen.getByText("Create or enable a chat model service.")).toBeTruthy();
    expect(
      screen.getByText("Select the assistant and reviewer models above; the reviewer can be an LLM or a decision model."),
    ).toBeTruthy();
    expect(screen.getByText(/Turn on the assistant and save/)).toBeTruthy();
    expect(screen.getByText(/Repair the key bindings or regenerate the key/)).toBeTruthy();
    expect(screen.getByText("Reason: internal key binding missing")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Fix bindings" })).toBeTruthy();
  });

  it("edits the dedicated key with PUT /admin/keys/{id}", async () => {
    keyData = makeKey({ token: "sk-ag-secret-plaintext" });
    renderDrawer();
    await openSettings();
    await waitFor(() => expect(screen.getByText(/RPM 10/)).toBeTruthy());
    expect(screen.queryByText(/sk-ag-secret-plaintext/)).toBeNull();
    expect(document.body.textContent ?? "").not.toContain("sk-ag-secret-plaintext");
    expect(screen.getByText("sk-ag-abc")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Edit key" }));
    const edit = await screen.findByRole("dialog", { name: "Edit dedicated key" });
    fireEvent.change(within(edit).getByLabelText("Name"), { target: { value: "renamed-key" } });
    fireEvent.change(within(edit).getByLabelText("RPM"), { target: { value: "25" } });
    fireEvent.click(within(edit).getByRole("checkbox", { name: "Key enabled" }));
    fireEvent.click(within(edit).getByRole("button", { name: "Save key" }));
    await waitFor(() => expect(putKeyCalls).toHaveLength(1));
    const call = putKeyCalls[0];
    expect(call.path).toBe("/admin/keys/3");
    expect(call.body).toMatchObject({
      name: "renamed-key",
      enabled: false,
      rpm_limit: 25,
      tpm_limit: 20,
      max_parallel_requests: 2,
      max_tokens: 1000,
      bindings: [{ service_model_id: 1 }],
    });
    expect(await screen.findByText("Key attributes saved.")).toBeTruthy();
    expect(document.body.textContent ?? "").not.toContain("sk-ag-secret-plaintext");
  });

  it("regenerates the key by saving the config with rebuild_internal_key", async () => {
    renderDrawer();
    await openSettings();
    fireEvent.click(screen.getByRole("button", { name: "Regenerate key" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Regenerate the dedicated key?" });
    expect(dialog.textContent).toContain("old key becomes invalid immediately");
    expect(dialog.textContent).toContain("plaintext is not shown here");
    fireEvent.click(within(dialog).getByRole("button", { name: "Regenerate" }));
    await waitFor(() => expect(putConfigBodies).toHaveLength(1));
    expect(putConfigBodies[0]).toEqual({
      enabled: true,
      service_model_id: 1,
      reviewer_service_model_id: 0,
      risk_threshold: 80,
      approval_timeout_seconds: 600,
      rebuild_internal_key: true,
    });
    expect(await screen.findByText("The dedicated key was regenerated under the acting administrator.")).toBeTruthy();
  });

  it("repairs key bindings by saving the current configuration", async () => {
    configData = makeConfig({
      ready: false,
      ready_reason: "internal key binding missing",
      internal_key: {
        ...makeConfig().internal_key,
        ready: false,
        status: "not_ready",
        ready_reason: "internal key binding missing",
      },
    });
    renderDrawer();
    await openSettings();
    fireEvent.click(screen.getByRole("button", { name: "Fix bindings" }));
    await waitFor(() => expect(putConfigBodies).toHaveLength(1));
    expect(putConfigBodies[0]).toEqual({
      enabled: true,
      service_model_id: 1,
      reviewer_service_model_id: 0,
      risk_threshold: 80,
      approval_timeout_seconds: 600,
      rebuild_internal_key: false,
    });
    expect(await screen.findByText("Selections were saved and missing model bindings were repaired.")).toBeTruthy();
  });

  it("saves enable, threshold and timeout settings with the quota hint", async () => {
    configData = makeConfig({ enabled: false, ready: false, ready_reason: "assistant is disabled" });
    renderDrawer();
    await openSettings();
    expect(screen.getByText(/On first enable, a dedicated API key is created under the acting administrator/)).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "Enable assistant" }));
    fireEvent.change(screen.getByLabelText("Risk threshold"), { target: { value: "90" } });
    fireEvent.change(screen.getByLabelText("Approval timeout (seconds)"), { target: { value: "900" } });
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(putConfigBodies).toHaveLength(1));
    expect(putConfigBodies[0]).toEqual({
      enabled: true,
      service_model_id: 1,
      reviewer_service_model_id: 0,
      risk_threshold: 90,
      approval_timeout_seconds: 900,
      rebuild_internal_key: false,
    });
    expect(await screen.findByText(/Settings saved\. Usage is counted against the key owner's quota/)).toBeTruthy();
  });

  it("maps unsupported reviewer protocol errors returned on save", async () => {
    failConfigPut = new ApiError(
      "invalid assistant configuration: reviewer service model must use the OpenAI Chat Completions protocol",
      400,
    );
    renderDrawer();
    await openSettings();
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(
      "The selected reviewer model does not support the OpenAI Chat Completions protocol.",
    );
  });

  it("warns when the assistant model itself cannot be reused as the reviewer", async () => {
    configData = makeConfig({ service_model_id: 5, service_model_name: "chat-incompat" });
    renderDrawer();
    await openSettings();
    expect(
      screen.getByText("The assistant model does not support the reviewer protocol; choose a separate reviewer model."),
    ).toBeTruthy();
  });

  it("never offers Fix bindings for disabled or expired keys", async () => {
    configData = makeConfig({
      ready: false,
      ready_reason: "internal key is disabled",
      internal_key: {
        ...makeConfig().internal_key,
        status: "disabled",
        ready: false,
        ready_reason: "internal key is disabled",
      },
    });
    renderDrawer();
    await openSettings();
    expect(screen.queryByRole("button", { name: "Fix bindings" })).toBeNull();
    cleanup();

    configData = makeConfig({
      ready: false,
      ready_reason: "internal key is expired",
      internal_key: {
        ...makeConfig().internal_key,
        status: "expired",
        ready: false,
        ready_reason: "internal key is expired",
      },
    });
    renderDrawer();
    await openSettings();
    expect(screen.queryByRole("button", { name: "Fix bindings" })).toBeNull();
  });

  it("shows inline field errors and focuses the first invalid field on save", async () => {
    renderDrawer();
    await openSettings();
    fireEvent.change(screen.getByRole("combobox", { name: "Assistant model" }), { target: { value: "0" } });
    fireEvent.change(screen.getByLabelText("Risk threshold"), { target: { value: "150" } });
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(putConfigBodies).toHaveLength(0);
    expect(await screen.findByText("Select an assistant model.")).toBeTruthy();
    expect(screen.getByText("Enter a whole number from 0 to 100.")).toBeTruthy();
    expect(screen.getByText("Check the highlighted fields.")).toBeTruthy();
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Assistant model" })),
    );
  });

  it("shows model and key load failures with retry actions", async () => {
    failModelsQuery = true;
    failKeyQuery = true;
    renderDrawer();
    await openSettings();
    const modelsAlert = (await screen.findByText("Could not load model services.")).parentElement as HTMLElement;
    const keyAlert = (await screen.findByText("Could not load the dedicated key.")).parentElement as HTMLElement;
    failModelsQuery = false;
    failKeyQuery = false;
    fireEvent.click(within(modelsAlert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.getAllByRole("option", { name: "chat-a (#1)" }).length).toBeGreaterThan(0));
    fireEvent.click(within(keyAlert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/RPM 10/)).toBeTruthy();
  });

  it("groups reviewer options into compatible LLMs and enabled decision models", async () => {
    reviewerGroupModels();
    renderDrawer();
    await openSettings();
    const reviewer = screen.getByRole("combobox", { name: "Reviewer model" }) as HTMLSelectElement;
    const groups = Array.from(reviewer.querySelectorAll("optgroup"));
    expect(groups.map((group) => group.getAttribute("label"))).toEqual(["LLM", "Decision models"]);
    expect(optionTexts(groups[0])).toEqual(["chat-a (#1)"]);
    expect(optionTexts(groups[1])).toEqual(["decision-a (#6)"]);
    const grouped = new Set(groups.flatMap((group) => Array.from(group.querySelectorAll("option"))));
    const ungrouped = Array.from(reviewer.options).filter((option) => !grouped.has(option));
    expect(ungrouped.map((option) => option.value)).toEqual(["0"]);
    expect(ungrouped[0].textContent).toContain("Same as assistant model");
    expect(reviewer.value).toBe("0");
    expect(screen.getAllByText(/Not recommended: review and execution use the same model/).length).toBeGreaterThan(0);
    expect(screen.getByText(/decision-mode service models/)).toBeTruthy();
  });

  it("saves a selected decision model as the reviewer service model id", async () => {
    reviewerGroupModels();
    renderDrawer();
    await openSettings();
    const reviewer = screen.getByRole("combobox", { name: "Reviewer model" }) as HTMLSelectElement;
    fireEvent.change(reviewer, { target: { value: "6" } });
    expect(reviewer.value).toBe("6");
    fireEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(putConfigBodies).toHaveLength(1));
    expect(putConfigBodies[0].reviewer_service_model_id).toBe(6);
    expect(putConfigBodies[0].service_model_id).toBe(1);
  });

  it("keeps the disabled placeholder and problem display for an out-of-list reviewer", async () => {
    reviewerGroupModels();
    configData = makeConfig({
      reviewer_service_model_id: 99,
      reviewer_service_model_name: "ghost-reviewer",
      reviewer_service_model_valid: false,
      reviewer_service_model_problem: "reviewer service model is disabled",
    });
    renderDrawer();
    await openSettings();
    const reviewer = screen.getByRole("combobox", { name: "Reviewer model" }) as HTMLSelectElement;
    expect(reviewer.value).toBe("99");
    const placeholder = Array.from(reviewer.options).find((option) => option.value === "99");
    expect(placeholder?.disabled).toBe(true);
    expect(placeholder?.textContent).toContain("ghost-reviewer (Not ready)");
    expect(screen.getByText("Reviewer model: reviewer service model is disabled")).toBeTruthy();
  });

  it("still warns when reviewer id 0 reuses an incompatible assistant model", async () => {
    reviewerGroupModels();
    configData = makeConfig({ service_model_id: 2, service_model_name: "chat-incompat" });
    renderDrawer();
    await openSettings();
    const reviewer = screen.getByRole("combobox", { name: "Reviewer model" }) as HTMLSelectElement;
    expect(reviewer.value).toBe("0");
    expect(Array.from(reviewer.options).some((option) => option.value === "0")).toBe(true);
    expect(
      screen.getByText("The assistant model does not support the reviewer protocol; choose a separate reviewer model."),
    ).toBeTruthy();
  });
});
