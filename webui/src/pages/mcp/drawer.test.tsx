// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { MCPServer } from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { MCPServerDrawer } from "./drawer";

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/credentials") return Promise.resolve({ credentials: [] });
    return Promise.resolve({});
  }),
}));

function server(id: number, name: string): MCPServer {
  return {
    id,
    name,
    alias: "",
    prefix: name,
    description: "",
    transport: "http",
    url: "https://mcp.example.com/" + name,
    auth_mode: "none",
    credential_id: 0,
    custom_headers: {},
    tool_allowlist: ["a"],
    tool_denylist: [],
    timeout_seconds: 60,
    enabled: true,
    created_at: "",
    updated_at: "",
  } as MCPServer;
}

describe("MCPServerDrawer", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
  });

  it("resets form and drafts when the drawer is reused for another server", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = (srv: MCPServer | null) => (
      <QueryClientProvider client={client}>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <MCPServerDrawer server={srv} onClose={() => {}} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const { rerender } = render(view(server(1, "github")));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("github");
    expect((within(dialog).getByLabelText(/Tool allowlist/) as HTMLInputElement).value).toBe("a");

    // 编辑态下改动字段，再切到另一台服务器：旧值不能残留并被提交到新服务器。
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "stale-name" } });
    fireEvent.change(within(dialog).getByLabelText(/Tool allowlist/), { target: { value: "b" } });

    rerender(view(server(2, "jira")));
    await waitFor(() => {
      expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("jira");
    });
    expect((within(dialog).getByLabelText(/Tool allowlist/) as HTMLInputElement).value).toBe("a");
    expect((within(dialog).getByLabelText("URL") as HTMLInputElement).value).toBe("https://mcp.example.com/jira");

    rerender(view(null));
    await waitFor(() => {
      expect((within(screen.getByRole("dialog", { name: "New MCP server" })).getByLabelText("Name") as HTMLInputElement).value).toBe("");
    });
  });
});
