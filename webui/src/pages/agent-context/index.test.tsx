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

import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { changeInput, selectOptionIn } from "@/test/tdesign";

import { AgentContextPage } from "./index";

const policyRows = [
  {
    id: 1,
    agent: "",
    enabled: true,
    config: { prompt: { system: { mode: "keep" }, user_message_suffix: "Be concise." } },
    created_at: "2026-12-24T00:00:00Z",
    updated_at: "2026-12-24T00:00:00Z",
  },
  {
    id: 2,
    agent: "weather",
    enabled: false,
    config: { prompt: { system: { mode: "append", text: "Always answer weather." } } },
    created_at: "2026-12-24T00:00:00Z",
    updated_at: "2026-12-24T00:00:00Z",
  },
  {
    id: 3,
    agent: "filters",
    enabled: true,
    config: {
      prompt: { system: { mode: "keep" } },
      tools: { disabled: ["exec", "docsearch"] },
      mcp: { disabled_servers: ["workchart", "billing"] },
      skills: { disabled: ["alpha", "beta"] },
    },
    created_at: "2026-12-24T00:00:00Z",
    updated_at: "2026-12-24T00:00:00Z",
  },
];

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/agent-context/policies") return Promise.resolve({ items: policyRows });
    return Promise.resolve({});
  }),
}));

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <AgentContextPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function rowOf(text: string): Promise<HTMLElement> {
  const row = (await screen.findByText(text)).closest("tr");
  expect(row).toBeTruthy();
  return row as HTMLElement;
}

describe("AgentContextPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
  });

  it("renders global and agent rows and shows the global default label for an empty agent", async () => {
    renderPage();

    expect(screen.getByRole("heading", { name: "Context management" })).toBeTruthy();
    expect(await screen.findByText("Global default")).toBeTruthy();
    expect(screen.getByText("weather")).toBeTruthy();

    const globalRow = await rowOf("Global default");
    expect(within(globalRow).getByText("Keep")).toBeTruthy();
    expect(within(globalRow).getByText("Be concise.")).toBeTruthy();
    expect(within(globalRow).getByText("Enabled")).toBeTruthy();

    const agentRow = await rowOf("weather");
    expect(within(agentRow).getByText("Append")).toBeTruthy();
    expect(within(agentRow).getByText("Always answer weather.")).toBeTruthy();
    expect(within(agentRow).getByText("Disabled")).toBeTruthy();
  });

  it("creates a policy with an empty agent and config.prompt", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New policy" }));
    const drawer = await screen.findByRole("dialog", { name: "New policy" });
    await selectOptionIn(within(drawer).getByLabelText("System prompt mode") as HTMLElement, "Append");
    await changeInput(within(drawer).getByLabelText(/^System prompt text/) as HTMLElement, "You are helpful.");
    await changeInput(within(drawer).getByLabelText("User message suffix") as HTMLElement, "Thanks.");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies" && init?.method === "POST");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        agent: "",
        enabled: true,
        config: {
          prompt: {
            system: { mode: "append", text: "You are helpful." },
            user_message_suffix: "Thanks.",
          },
        },
      });
    });
  });

  it("warns when replace/clear affects the Agent's own prompt and explains disable has no fallback", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New policy" }));
    const drawer = await screen.findByRole("dialog", { name: "New policy" });
    expect(
      within(drawer).getByText(
        "A disabled Agent-specific policy does no rewriting for that Agent and does NOT fall back to the global default policy.",
      ),
    ).toBeTruthy();

    const mode = within(drawer).getByLabelText("System prompt mode") as HTMLElement;
    await selectOptionIn(mode, "Replace");
    expect(
      within(drawer).getByText("Replace overrides the Agent's own system prompt with the text below."),
    ).toBeTruthy();
    expect(within(drawer).queryByText("Clear removes the Agent's own system prompt.")).toBeNull();

    await selectOptionIn(mode, "Clear");
    expect(within(drawer).getByText("Clear removes the Agent's own system prompt.")).toBeTruthy();
    expect(
      within(drawer).queryByText("Replace overrides the Agent's own system prompt with the text below."),
    ).toBeNull();

    await selectOptionIn(mode, "Keep");
    expect(within(drawer).queryByText(/own system prompt/)).toBeNull();
  });

  it("submits the system prompt and suffix verbatim without trimming", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New policy" }));
    const drawer = await screen.findByRole("dialog", { name: "New policy" });
    await selectOptionIn(within(drawer).getByLabelText("System prompt mode") as HTMLElement, "Append");
    await changeInput(within(drawer).getByLabelText(/^System prompt text/) as HTMLElement, "  Keep leading and trailing spaces.  ");
    await changeInput(within(drawer).getByLabelText("User message suffix") as HTMLElement, "  suffix tail  ");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies" && init?.method === "POST");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        agent: "",
        enabled: true,
        config: {
          prompt: {
            system: { mode: "append", text: "  Keep leading and trailing spaces.  " },
            user_message_suffix: "  suffix tail  ",
          },
        },
      });
    });
  });

  it("edits a policy with PUT", async () => {
    renderPage();

    const agentRow = await rowOf("weather");
    fireEvent.click(within(agentRow).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit policy" });
    const agentInput = within(drawer).getByLabelText(/^Agent/) as HTMLInputElement;
    expect(agentInput.value).toBe("weather");
    await changeInput(within(drawer).getByLabelText(/^System prompt text/) as HTMLElement, "Updated prompt.");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies/2" && init?.method === "PUT");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toMatchObject({
        agent: "weather",
        enabled: false,
        config: { prompt: { system: { mode: "append", text: "Updated prompt." } } },
      });
    });
  });

  it("keeps multi-line system prompt text when saving a policy", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New policy" }));
    const drawer = await screen.findByRole("dialog", { name: "New policy" });
    await selectOptionIn(within(drawer).getByLabelText("System prompt mode") as HTMLElement, "Append");
    const prompt = within(drawer).getByLabelText(/^System prompt text/) as HTMLTextAreaElement;
    expect(prompt.tagName).toBe("TEXTAREA");
    await changeInput(prompt, "First line.\nSecond line.\nThird line.");
    expect(prompt.value).toBe("First line.\nSecond line.\nThird line.");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies" && init?.method === "POST");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body)).config.prompt.system.text).toBe(
        "First line.\nSecond line.\nThird line.",
      );
    });
  });

  it("hydrates disabled tool, MCP server and skill lists into textareas", async () => {
    renderPage();

    const filtersRow = await rowOf("filters");
    fireEvent.click(within(filtersRow).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit policy" });

    expect((within(drawer).getByLabelText("Disabled tools") as HTMLTextAreaElement).value).toBe(
      "exec\ndocsearch",
    );
    expect((within(drawer).getByLabelText("Disabled MCP servers") as HTMLTextAreaElement).value).toBe(
      "workchart\nbilling",
    );
    expect((within(drawer).getByLabelText("Disabled skills") as HTMLTextAreaElement).value).toBe(
      "alpha\nbeta",
    );
  });

  it("creates a policy with trimmed, empty-line-free disabled lists", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New policy" }));
    const drawer = await screen.findByRole("dialog", { name: "New policy" });
    await changeInput(within(drawer).getByLabelText("Disabled tools") as HTMLElement, "exec\n\n  docsearch  \n");
    await changeInput(within(drawer).getByLabelText("Disabled MCP servers") as HTMLElement, "workchart\n");
    await changeInput(within(drawer).getByLabelText("Disabled skills") as HTMLElement, "\n alpha \n\n beta ");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies" && init?.method === "POST");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        agent: "",
        enabled: true,
        config: {
          prompt: { system: { mode: "keep" } },
          tools: { disabled: ["exec", "docsearch"] },
          mcp: { disabled_servers: ["workchart"] },
          skills: { disabled: ["alpha", "beta"] },
        },
      });
    });
  });

  it("omits empty disabled lists when a policy is saved after clearing them", async () => {
    renderPage();

    const filtersRow = await rowOf("filters");
    fireEvent.click(within(filtersRow).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit policy" });
    await changeInput(within(drawer).getByLabelText("Disabled tools") as HTMLElement, "");
    await changeInput(within(drawer).getByLabelText("Disabled MCP servers") as HTMLElement, " \n ");
    await changeInput(within(drawer).getByLabelText("Disabled skills") as HTMLElement, "");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/agent-context/policies/3" && init?.method === "PUT");
      expect(call).toBeTruthy();
      const body = JSON.parse(String(call?.[1]?.body));
      expect(body.config).toEqual({ prompt: { system: { mode: "keep" } } });
    });
  });

  it("deletes a policy with DELETE", async () => {
    renderPage();

    const globalRow = await rowOf("Global default");
    fireEvent.click(within(globalRow).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this agent context policy?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/agent-context/policies/1", { method: "DELETE" });
    });
  });
});
