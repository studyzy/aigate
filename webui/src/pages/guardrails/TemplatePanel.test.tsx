// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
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

import type { Guardrail, GuardrailTemplate } from "@/api/guardrails";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { selectOptionIn } from "@/test/tdesign";

import { TemplatePanel } from "./TemplatePanel";

const state = vi.hoisted(() => ({
  bindError: null as Error | null,
  toggleError: null as Error | null,
  guardrail: {
    id: 7,
    name: "pii",
    kind: "keyword",
    enabled: false,
    event_hooks: ["pre_call"],
    action: "block",
    action_effective: false,
    failure_mode: "fail_closed",
    stream_mode: "buffer",
    timeout_ms: 5000,
    config: {},
    bindings: [],
    runtime: { invalid: false, effective_stream_mode: "buffer" },
    created_at: "",
    updated_at: "",
  } as Guardrail,
  template: {
    id: "empty-params",
    title: "Empty parameters",
    description: "requires_parameters with an empty parameter list",
    complexity: "low",
    tags: [],
    definition_count: 1,
    requires_parameters: true,
    parameters: [],
    estimated_latency_ms: 5,
    available: true,
  } as GuardrailTemplate,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: RequestInit) => {
    const url = String(path).split("?")[0];
    if (url === "/admin/guardrails/templates") return Promise.resolve({ items: [state.template] });
    if (url === "/admin/guardrails/templates/empty-params/instantiate") {
      return Promise.resolve({ created: ["pii"], skipped: [], note: "created and disabled" });
    }
    if (url === "/admin/guardrails") return Promise.resolve({ items: [state.guardrail] });
    if (url === "/admin/guardrails/7" && init?.method === "PUT") {
      return state.toggleError
        ? Promise.reject(state.toggleError)
        : Promise.resolve({ ...state.guardrail, enabled: true });
    }
    if (url === "/admin/guardrails/7/bindings") {
      if (init?.method === "PUT") {
        return state.bindError
          ? Promise.reject(state.bindError)
          : Promise.resolve({ bindings: [{ scope: "site", target_id: 0, enabled: true }] });
      }
      return Promise.resolve({ bindings: [] });
    }
    if (url === "/admin/provider-models") {
      return Promise.resolve({ models: [{ id: 3, model_name: "judge", model_id: "judge", provider: "openai" }] });
    }
    return Promise.resolve({});
  }),
}));

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
          <TemplatePanel />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  );
}

function calls(method: string, path: string) {
  return vi.mocked(api).mock.calls.filter(([p, init]) => String(p).split("?")[0] === path && init?.method === method);
}

describe("TemplatePanel", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    state.bindError = null;
    state.toggleError = null;
    vi.mocked(api).mockClear();
  });

  it("renders the model selector independently of the parameter grid", async () => {
    renderPanel();
    await screen.findByTestId("template-empty-params");
    fireEvent.click(screen.getByRole("button", { name: "Select" }));

    expect(screen.queryByTestId("template-parameters")).toBeNull();
    expect(screen.getByLabelText("Chat model for llm_enrichment")).toBeTruthy();
    await selectOptionIn(screen.getByLabelText("Chat model for llm_enrichment") as HTMLElement, "judge");
    const instantiate = screen.getByRole("button", { name: "Instantiate" }) as HTMLButtonElement;
    expect(instantiate.disabled).toBe(false);
    fireEvent.click(instantiate);

    await waitFor(() =>
      expect(calls("POST", "/admin/guardrails/templates/empty-params/instantiate")).toHaveLength(1),
    );
    expect(JSON.parse(String(calls("POST", "/admin/guardrails/templates/empty-params/instantiate")[0][1]?.body))).toEqual({
      model_id: 3,
    });
  });

  it("surfaces a row-level error and retries only the failing step", async () => {
    renderPanel();
    await screen.findByTestId("template-empty-params");
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(screen.getByRole("button", { name: "Instantiate" }));
    const row = await screen.findByTestId("pending-pii");

    state.bindError = new Error("bind failed");
    fireEvent.click(within(row).getByRole("button", { name: "Review, enable and bind to site" }));

    expect(await within(row).findByTestId("pending-error-pii")).toHaveTextContent("bind failed");
    expect(within(row).getByRole("button", { name: "Retry" })).toBeTruthy();
    await waitFor(() => expect(calls("PUT", "/admin/guardrails/7")).toHaveLength(1));
    expect(calls("PUT", "/admin/guardrails/7/bindings")).toHaveLength(1);

    state.bindError = null;
    fireEvent.click(within(row).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(calls("PUT", "/admin/guardrails/7/bindings")).toHaveLength(2));
    expect(calls("PUT", "/admin/guardrails/7")).toHaveLength(1);
    expect(within(row).queryByTestId("pending-error-pii")).toBeNull();
  });

  it("records the toggle step when enabling fails", async () => {
    renderPanel();
    await screen.findByTestId("template-empty-params");
    fireEvent.click(screen.getByRole("button", { name: "Select" }));
    fireEvent.click(screen.getByRole("button", { name: "Instantiate" }));
    const row = await screen.findByTestId("pending-pii");

    state.toggleError = new Error("enable failed");
    fireEvent.click(within(row).getByRole("button", { name: "Review, enable and bind to site" }));

    expect(await within(row).findByTestId("pending-error-pii")).toHaveTextContent("enable failed");
    expect(calls("PUT", "/admin/guardrails/7/bindings")).toHaveLength(0);
  });
});
