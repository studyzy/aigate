// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { MCPServer } from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { MCPServerDrawer } from "./drawer";

// 挂起目录/测试请求，等抽屉切到另一台服务器后再放行，验证在途响应不会写回新表单。
const pending = vi.hoisted(() => ({
  catalog: [] as Array<
    (
      tools: { name: string; description: string; allowed: boolean; operations?: { name: string; allowed: boolean }[] }[],
    ) => void
  >,
  test: [] as Array<(result: Record<string, unknown>) => void>,
  failCatalog: false,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/credentials") return Promise.resolve({ credentials: [] });
    if (path.endsWith("/tools")) {
      if (pending.failCatalog) return Promise.reject(new Error("catalog failed"));
      return new Promise((resolve) => pending.catalog.push((tools) => resolve({ tools })));
    }
    if (path.endsWith("/test")) {
      return new Promise((resolve) => pending.test.push((result) => resolve(result)));
    }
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
    spec_path: "",
    base_url: "",
    source: "manual",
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

function builtinServer(id: number, name: string): MCPServer {
  return {
    ...server(id, name),
    transport: "openapi",
    spec_path: "builtin:aigate-openapi",
    base_url: "",
    source: "builtin",
    url: "",
    auth_mode: "none",
    custom_headers: {},
    tool_allowlist: [],
    tool_denylist: [],
  } as MCPServer;
}

function mountDrawer(initial: MCPServer | null) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (srv: MCPServer | null) => (
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <MCPServerDrawer server={srv} onClose={() => {}} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return { ...render(view(initial)), view };
}

describe("MCPServerDrawer", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    pending.catalog = [];
    pending.test = [];
    pending.failCatalog = false;
  });

  it("resets form and drafts when the drawer is reused for another server", async () => {
    const { rerender, view } = mountDrawer(server(1, "github"));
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

  it("discards an in-flight tool catalog after switching server", async () => {
    const { rerender, view } = mountDrawer(server(1, "github"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    const fetchButton = within(dialog).getByRole("button", { name: "Fetch tool catalog" });
    fireEvent.click(fetchButton);
    expect(pending.catalog).toHaveLength(1);
    expect(fetchButton.hasAttribute("disabled")).toBe(true);

    rerender(view(server(2, "jira")));
    await waitFor(() => expect((within(dialog).getByLabelText("Name") as HTMLInputElement).value).toBe("jira"));
    // 旧请求的加载态也必须被清掉。
    expect(fetchButton.hasAttribute("disabled")).toBe(false);

    await act(async () => {
      pending.catalog[0]([{ name: "tool-from-A", description: "", allowed: true }]);
    });
    expect(screen.queryByLabelText("tool-from-A allowlist")).toBeNull();
    // 「Allow all」用 catalog 写名单；A 的目录若残留就会被保存到 B。
    expect(within(dialog).queryByRole("button", { name: "Allow all" })).toBeNull();
    expect((within(dialog).getByLabelText(/Tool allowlist/) as HTMLInputElement).value).toBe("a");

    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      expect(
        vi.mocked(api).mock.calls.some(([path, init]) => path === "/admin/mcp/servers/2" && init?.method === "PUT"),
      ).toBe(true);
    });
    const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/mcp/servers/2" && init?.method === "PUT");
    const body = JSON.parse(String(call?.[1]?.body)) as { name: string; tool_allowlist: string[] };
    expect(body.name).toBe("jira");
    expect(body.tool_allowlist).toEqual(["a"]);
    expect(JSON.stringify(body)).not.toContain("tool-from-A");
  });

  it("discards an in-flight connection test after switching server", async () => {
    const { rerender, view } = mountDrawer(server(1, "github"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    const testButton = within(dialog).getByRole("button", { name: "Test connection" });
    fireEvent.click(testButton);
    expect(pending.test).toHaveLength(1);
    expect(testButton.hasAttribute("disabled")).toBe(true);

    rerender(view(server(2, "jira")));
    await act(async () => {
      pending.test[0]({
        ok: true,
        latency_ms: 12,
        tool_count: 1,
        server_name: "server-A",
        server_version: "1.0",
        tools_preview: [],
        error_kind: "",
        message: "",
      });
    });
    expect(within(dialog).queryByText(/Connected in/)).toBeNull();
    expect(within(dialog).queryByText(/server-A/)).toBeNull();
    expect(testButton.hasAttribute("disabled")).toBe(false);
  });

  it("auto-loads the method catalog for a built-in server and renders grouped checkboxes", async () => {
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    // 打开即请求方法清单，不需要点「拉取工具目录」。
    expect(vi.mocked(api).mock.calls.some(([path]) => path === "/admin/mcp/servers/9/tools")).toBe(true);
    expect(pending.catalog).toHaveLength(1);
    expect(within(dialog).getByText("Loading methods…")).toBeTruthy();
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);

    // 配置区只读：名称等字段不可编辑；凭据/自定义头/白名单文本/按钮均不渲染。
    for (const label of [/^Name/, /^Alias/, /^Description/, /^Transport/, /^URL/, /^Auth mode/, /^Timeout/]) {
      expect((within(dialog).getByLabelText(label) as HTMLInputElement).disabled).toBe(true);
    }
    expect(within(dialog).queryByLabelText("Credential")).toBeNull();
    expect(within(dialog).queryByText("Custom headers")).toBeNull();
    expect(within(dialog).queryByRole("textbox", { name: /^Tool allowlist/ })).toBeNull();
    expect(within(dialog).queryByRole("textbox", { name: /^Tool denylist/ })).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Fetch tool catalog" })).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Test connection" })).toBeNull();
    expect(within(dialog).getByText("Configuration (read-only)")).toBeTruthy();
    expect(within(dialog).getByText("Method allowlist")).toBeTruthy();

    await act(async () => {
      pending.catalog[0]([
        {
          name: "pets",
          description: "pet operations",
          allowed: true,
          operations: [
            { name: "list_pets", allowed: true },
            { name: "create_pet", allowed: false },
            { name: "delete_pet", allowed: true },
          ],
        },
      ]);
    });

    expect(await within(dialog).findByRole("checkbox", { name: "pets:list_pets" })).toBeTruthy();
    expect(within(dialog).getByText("pets")).toBeTruthy();
    expect((within(dialog).getByRole("checkbox", { name: "pets:list_pets" }) as HTMLInputElement).checked).toBe(true);
    expect((within(dialog).getByRole("checkbox", { name: "pets:create_pet" }) as HTMLInputElement).checked).toBe(false);
    expect((within(dialog).getByRole("checkbox", { name: "pets:delete_pet" }) as HTMLInputElement).checked).toBe(true);
    expect(within(dialog).getByText("2 / 3")).toBeTruthy();
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);

    fireEvent.click(within(dialog).getByRole("checkbox", { name: "pets:list_pets" }));
    expect(within(dialog).getByText("1 / 3")).toBeTruthy();
  });

  it("saves the checked built-in methods as a sorted allowlist subset and no denylist", async () => {
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    await act(async () => {
      pending.catalog[0]([
        {
          name: "pets",
          description: "",
          allowed: true,
          operations: [
            { name: "list_pets", allowed: true },
            { name: "create_pet", allowed: true },
          ],
        },
        {
          name: "invoices",
          description: "",
          allowed: true,
          operations: [
            { name: "list_invoices", allowed: true },
            { name: "pay_invoice", allowed: true },
          ],
        },
      ]);
    });
    await within(dialog).findByRole("checkbox", { name: "pets:list_pets" });
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "pets:create_pet" }));
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "invoices:pay_invoice" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/mcp/servers/9" && init?.method === "PUT");
      expect(call).toBeTruthy();
      const body = JSON.parse(String(call?.[1]?.body)) as Record<string, unknown>;
      expect(body).toEqual({ tool_allowlist: ["invoices:list_invoices", "pets:list_pets"], tool_denylist: [] });
      expect(Object.keys(body).sort()).toEqual(["tool_allowlist", "tool_denylist"]);
    });
  });

  it("sends empty allowlist and denylist when every built-in method is enabled", async () => {
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    await act(async () => {
      pending.catalog[0]([
        {
          name: "pets",
          description: "",
          allowed: true,
          operations: [
            { name: "list_pets", allowed: true },
            { name: "create_pet", allowed: true },
          ],
        },
      ]);
    });
    await within(dialog).findByRole("checkbox", { name: "pets:list_pets" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/mcp/servers/9" && init?.method === "PUT");
      const body = JSON.parse(String(call?.[1]?.body)) as Record<string, unknown>;
      expect(body).toEqual({ tool_allowlist: [], tool_denylist: [] });
    });
  });

  it("sends the :disabled sentinel when no built-in method is enabled", async () => {
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    await act(async () => {
      pending.catalog[0]([
        {
          name: "pets",
          description: "",
          allowed: true,
          operations: [
            { name: "list_pets", allowed: true },
            { name: "create_pet", allowed: true },
          ],
        },
      ]);
    });
    await within(dialog).findByRole("checkbox", { name: "pets:list_pets" });
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "pets:list_pets" }));
    fireEvent.click(within(dialog).getByRole("checkbox", { name: "pets:create_pet" }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi
        .mocked(api)
        .mock.calls.find(([path, init]) => path === "/admin/mcp/servers/9" && init?.method === "PUT");
      const body = JSON.parse(String(call?.[1]?.body)) as Record<string, unknown>;
      expect(body).toEqual({ tool_allowlist: [":disabled"], tool_denylist: [] });
    });
  });

  it("keeps saving disabled for a built-in server when the method catalog fails to load", async () => {
    pending.failCatalog = true;
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    expect(await within(dialog).findByText("catalog failed")).toBeTruthy();
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("retries a failed built-in method catalog load and keeps Save disabled until it resolves", async () => {
    pending.failCatalog = true;
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    expect(await within(dialog).findByText("catalog failed")).toBeTruthy();
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
    const toolsCalls = () =>
      vi.mocked(api).mock.calls.filter(([path]) => path === "/admin/mcp/servers/9/tools");
    expect(toolsCalls()).toHaveLength(1);

    pending.failCatalog = false;
    fireEvent.click(within(dialog).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(toolsCalls()).toHaveLength(2));
    expect(pending.catalog).toHaveLength(1);
    // 重试成功前 Save 仍禁用。
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);

    await act(async () => {
      pending.catalog[0]([
        { name: "pets", description: "", allowed: true, operations: [{ name: "list_pets", allowed: true }] },
      ]);
    });
    expect(await within(dialog).findByRole("checkbox", { name: "pets:list_pets" })).toBeTruthy();
    expect((within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("uses the Chinese built-in drawer labels", async () => {
    setLang("zh-CN");
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "编辑 MCP 服务器" });
    expect(within(dialog).getByText("配置（只读）")).toBeTruthy();
    expect(within(dialog).getByText("方法白名单")).toBeTruthy();
    expect(within(dialog).getByText("正在加载方法清单…")).toBeTruthy();
    await act(async () => {
      pending.catalog[0]([
        { name: "pets", description: "", allowed: true, operations: [{ name: "list_pets", allowed: true }] },
      ]);
    });
    expect(await within(dialog).findByRole("checkbox", { name: "pets:list_pets" })).toBeTruthy();
  });

  it("keeps saving disabled when a built-in method catalog resolves empty", async () => {
    mountDrawer(builtinServer(9, "aigate"));
    const dialog = await screen.findByRole("dialog", { name: "Edit MCP server" });
    await act(async () => {
      pending.catalog[0]([]);
    });
    expect(await within(dialog).findByText("No tools available")).toBeTruthy();
    expect(within(dialog).queryByRole("checkbox")).toBeNull();
    const save = within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.click(save);
    expect(
      vi.mocked(api).mock.calls.some(([path, init]) => path === "/admin/mcp/servers/9" && init?.method === "PUT"),
    ).toBe(false);
  });
});
