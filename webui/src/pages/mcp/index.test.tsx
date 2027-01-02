// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
// 默认列表不含内置行：既有用例的提示文案与编辑按钮下标保持稳定；内置用例再临时插入。
const fixture = vi.hoisted(() => ({ includeBuiltin: false }));

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { MeContext } from "@/components/MeContext";
import { changeInput, clickCheckbox, selectOptionIn } from "@/test/tdesign";

import { MCPPage } from "./index";
import { KeysPage } from "@/pages/keys";

// 只替身网络边界：页面仍走真实的 useQuery / useQueries / 抽屉 / i18n。
vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/mcp/servers") {
      return Promise.resolve({
        mcp_servers: [
          {
            id: 1,
            name: "github",
            alias: "gh",
            prefix: "gh",
            description: "upstream",
            transport: "http",
            url: "https://mcp.example.com/mcp",
            auth_mode: "credential",
            credential_id: 7,
            custom_headers: {},
            tool_allowlist: [],
            tool_denylist: [],
            timeout_seconds: 60,
            enabled: true,
            created_at: "2026-12-14T00:00:00Z",
            updated_at: "2026-12-14T00:00:00Z",
          },
          {
            id: 2,
            name: "local",
            alias: "",
            prefix: "local",
            description: "",
            transport: "sse",
            url: "http://127.0.0.1:9000/sse",
            auth_mode: "none",
            credential_id: 0,
            custom_headers: {},
            tool_allowlist: [],
            tool_denylist: [],
            timeout_seconds: 30,
            enabled: false,
            created_at: "2026-12-14T00:00:00Z",
            updated_at: "2026-12-14T00:00:00Z",
          },
          {
            id: 3,
            name: "docs",
            alias: "",
            prefix: "docs",
            description: "generated from a spec",
            transport: "openapi",
            url: "",
            spec_path: "/code/specs/docs.yaml",
            base_url: "https://api.example.com/v1",
            source: "manifest",
            auth_mode: "none",
            credential_id: 0,
            custom_headers: {},
            tool_allowlist: [],
            tool_denylist: [],
            timeout_seconds: 60,
            enabled: false,
            created_at: "2026-12-14T00:00:00Z",
            updated_at: "2026-12-14T00:00:00Z",
          },
          {
            id: 4,
            name: "billing",
            alias: "",
            prefix: "billing",
            description: "generated from another spec",
            transport: "openapi",
            url: "",
            spec_path: "/code/specs/billing.yaml",
            base_url: "https://billing.example.com/v2",
            source: "sync",
            auth_mode: "none",
            credential_id: 0,
            custom_headers: {},
            tool_allowlist: [],
            tool_denylist: [],
            timeout_seconds: 60,
            enabled: false,
            created_at: "2026-12-14T00:00:00Z",
            updated_at: "2026-12-14T00:00:00Z",
          },
          ...(fixture.includeBuiltin
            ? [
                {
                  id: 5,
                  name: "aigate",
                  alias: "",
                  prefix: "aigate",
                  description: "built-in server",
                  transport: "openapi",
                  url: "",
                  spec_path: "builtin:aigate-openapi",
                  base_url: "",
                  source: "builtin",
                  auth_mode: "none",
                  credential_id: 0,
                  custom_headers: {},
                  tool_allowlist: [],
                  tool_denylist: [],
                  timeout_seconds: 60,
                  enabled: true,
                  created_at: "2026-12-14T00:00:00Z",
                  updated_at: "2026-12-14T00:00:00Z",
                },
              ]
            : []),
        ],
      });
    }
    if (path === "/admin/mcp/servers/1/tools") {
      return Promise.resolve({
        tools: [
          { name: "create_issue", description: "create issue", allowed: true },
          { name: "delete_repo", description: "delete repo", allowed: false },
          { name: "list_repos", description: "list repos", allowed: true },
        ],
      });
    }
    if (path === "/admin/mcp/servers/2/tools") {
      return Promise.resolve({ tools: [{ name: "ping", description: "", allowed: true }] });
    }
    if (path === "/admin/mcp/servers/3/tools") {
      return Promise.resolve({
        tools: [
          {
            name: "pets",
            description: "grouped pet operations",
            allowed: true,
            operations: [
              { name: "list_pets", allowed: true },
              { name: "create_pet", allowed: false },
            ],
          },
        ],
        skipped_operations: 1,
      });
    }
    if (path === "/admin/mcp/servers/4/tools") {
      return Promise.resolve({
        tools: [
          {
            name: "invoices",
            description: "grouped invoice operations",
            allowed: true,
            operations: [{ name: "list_invoices", allowed: true }],
          },
        ],
        skipped_operations: 2,
      });
    }
    if (path === "/admin/mcp/servers/5/tools") {
      return Promise.resolve({
        tools: [
          {
            name: "pets",
            description: "built-in pet operations",
            allowed: true,
            operations: [
              { name: "list_pets", allowed: true },
              { name: "create_pet", allowed: false },
            ],
          },
        ],
      });
    }
    if (path === "/admin/credentials") {
      return Promise.resolve({ credentials: [{ id: 7, name: "vault", secrets: [] }] });
    }
    if (path === "/admin/mcp/servers/test" || path.endsWith("/test")) {
      return Promise.resolve({
        ok: true,
        latency_ms: 12,
        server_name: "mcp-example",
        server_version: "1.0",
        tool_count: 2,
        tools_preview: [{ name: "create_issue", description: "" }],
        error_kind: "",
        message: "",
      });
    }
    if (path === "/admin/keys") {
      return Promise.resolve({
        keys: [
          {
            id: 3,
            name: "my-key",
            user_id: 1,
            group_id: 0,
            proxy_token_prefix: "sk-abc",
            max_tokens: 0,
            token_quota_rules: "",
            enabled: true,
            expires_at: null,
            expired_at: null,
            bindings: [],
            mcp_servers: [{ server_id: 1, name: "github", prefix: "gh", allowed_tools: ["list_repos"] }],
          },
        ],
      });
    }
    return Promise.resolve({});
  }),
}));

const catalogPaths = [
  "/admin/mcp/servers/1/tools",
  "/admin/mcp/servers/2/tools",
  "/admin/mcp/servers/3/tools",
  "/admin/mcp/servers/4/tools",
];

function renderPage(Component: () => JSX.Element) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MeContext.Provider value={{ id: 1, username: "admin", role: "admin", group_id: 0, group_name: "" }}>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <Component />
        </MemoryRouter>
      </MeContext.Provider>
    </QueryClientProvider>,
  );
}

describe("MCPPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
    fixture.includeBuiltin = false;
  });

  it("renders name, alias, transport, URL and tool count for every server", async () => {
    renderPage(MCPPage);

    expect(screen.getByRole("heading", { name: "MCP servers" })).toBeTruthy();
    expect(await screen.findByText("github")).toBeTruthy();
    expect(screen.getByText("gh")).toBeTruthy();
    expect(screen.getByText("http")).toBeTruthy();
    expect(screen.getByText("https://mcp.example.com/mcp")).toBeTruthy();
    expect(screen.getByText("local")).toBeTruthy();
    expect(screen.getByText("sse")).toBeTruthy();
    // 工具数来自完整目录（列表响应没有 tool_count 字段；含被服务器级名单过滤掉的项）。
    await waitFor(() => {
      expect(screen.getByTestId("mcp-tools-1").textContent).toBe("3");
      expect(screen.getByTestId("mcp-tools-2").textContent).toBe("1");
    });
    expect(catalogPaths.every((path) => vi.mocked(api).mock.calls.some(([called]) => called === path))).toBe(true);
  });

  it("links each MCP server name to its summary page", async () => {
    renderPage(MCPPage);
    const link = await screen.findByRole("link", { name: "github" });
    expect(link.getAttribute("href")).toBe("/mcp/1");
  });

  it("renders spec_path and base_url read-only", async () => {
    renderPage(MCPPage);

    expect(await screen.findByText("/code/specs/docs.yaml")).toBeTruthy();
    expect(screen.getByText("https://api.example.com/v1")).toBeTruthy();
    expect(screen.getByText("manifest")).toBeTruthy();
    expect(screen.getByText("Spec path")).toBeTruthy();
    expect(screen.getByText("Base URL")).toBeTruthy();
    expect(screen.getByText("Source")).toBeTruthy();
    // 首期只读展示：真实打开抽屉后仍无这两个录入控件，清单同步是唯一注册入口。
    fireEvent.click(screen.getByRole("button", { name: "New MCP server" }));
    const drawer = await screen.findByRole("dialog", { name: "New MCP server" });
    expect(within(drawer).queryByLabelText("Spec path")).toBeNull();
    expect(within(drawer).queryByLabelText("Base URL")).toBeNull();
    await changeInput(within(drawer).getByLabelText("Name") as HTMLElement, "draft");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/mcp/servers" && init?.method === "POST");
      expect(call).toBeTruthy();
      const body = JSON.parse(String(call?.[1]?.body)) as Record<string, unknown>;
      expect(body).not.toHaveProperty("spec_path");
      expect(body).not.toHaveProperty("base_url");
      expect(body).not.toHaveProperty("source");
    });
    expect(screen.getByText("OpenAPI servers are registered by manifest sync; these fields are read-only.")).toBeTruthy();
    const preview = await screen.findByTestId("mcp-group-tools-preview");
    expect(within(preview).getByText("docs / pets")).toBeTruthy();
    expect(within(preview).getByText("list_pets")).toBeTruthy();
    expect(within(preview).getByText("create_pet")).toBeTruthy();
    expect(within(preview).getByText("Skipped operations: 1")).toBeTruthy();
  });

  it("labels skipped operations per server and distinguishes allowed from blocked operations", async () => {
    renderPage(MCPPage);

    const preview = await screen.findByTestId("mcp-group-tools-preview");
    expect(within(preview).getByText("docs / pets")).toBeTruthy();
    expect(within(preview).getByText("billing / invoices")).toBeTruthy();
    // 跳过数按服务器分别标注，不再跨服务器求和成一个数。
    expect(within(preview).getByText("Skipped operations: 1")).toBeTruthy();
    expect(within(preview).getByText("Skipped operations: 2")).toBeTruthy();
    expect(within(preview).queryByText("Skipped operations: 3")).toBeNull();
    expect(within(preview).getByTestId("mcp-skipped-3").textContent).toContain("docs");
    expect(within(preview).getByTestId("mcp-skipped-4").textContent).toContain("billing");
    // allowed 决定色调：放行的 operation 为绿色，名单裁剪掉的为默认灰色。
    const allowed = within(preview).getByText("list_pets").closest(".t-tag");
    const blocked = within(preview).getByText("create_pet").closest(".t-tag");
    expect(allowed?.className).toContain("t-tag--success");
    expect(blocked?.className).not.toContain("t-tag--success");
    expect(blocked?.className).toContain("t-tag--default");
    expect(blocked?.className).not.toBe(allowed?.className);
  });

  it("does not submit spec_path/base_url when editing an OpenAPI server", async () => {
    renderPage(MCPPage);

    // 第三台是 openapi 型；编辑抽屉同样没有这两个录入控件。
    fireEvent.click((await screen.findAllByRole("button", { name: "Edit" }))[2]);
    const drawer = await screen.findByRole("dialog", { name: "Edit MCP server" });
    expect(within(drawer).queryByLabelText("Spec path")).toBeNull();
    expect(within(drawer).queryByLabelText("Base URL")).toBeNull();
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/mcp/servers/3" && init?.method === "PUT");
      expect(call).toBeTruthy();
      const body = JSON.parse(String(call?.[1]?.body)) as Record<string, unknown>;
      expect(body).not.toHaveProperty("spec_path");
      expect(body).not.toHaveProperty("base_url");
      expect(body).not.toHaveProperty("source");
    });
  });

  it("shows the downstream MCP endpoint URL agents should connect to", async () => {
    renderPage(MCPPage);

    expect(await screen.findByText("Agent MCP URL")).toBeTruthy();
    const endpoint = screen.getByTestId("mcp-client-url");
    expect(endpoint.textContent).toBe(`${window.location.origin}/mcp`);
  });

  it("toggles the enabled state with a PUT", async () => {
    renderPage(MCPPage);

    fireEvent.click(await screen.findByRole("button", { name: "Disable" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/mcp/servers/1", {
        method: "PUT",
        body: JSON.stringify({ enabled: false }),
      });
    });
  });

  it("asks for confirmation before deleting a server", async () => {
    renderPage(MCPPage);

    fireEvent.click((await screen.findAllByRole("button", { name: "Delete" }))[0]);
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this MCP server?" });
    expect(within(dialog).getByText("github")).toBeTruthy();
    expect(vi.mocked(api).mock.calls.some(([path, init]) => path === "/admin/mcp/servers/1" && init?.method === "DELETE")).toBe(false);

    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/mcp/servers/1", { method: "DELETE" });
    });
  });

  it("labels built-in servers with the localized source and replaces the list hint", async () => {
    fixture.includeBuiltin = true;
    renderPage(MCPPage);

    const link = await screen.findByRole("link", { name: "aigate" });
    const row = link.closest("tr") as HTMLElement;
    expect(within(row).getByText("Built-in")).toBeTruthy();
    expect(within(row).queryByText("builtin")).toBeNull();
    // 普通行来源保持原样，且清单同步提示被内置提示取代。
    expect(within(screen.getByRole("link", { name: "docs" }).closest("tr") as HTMLElement).getByText("manifest")).toBeTruthy();
    expect(
      screen.getByText(
        "Built-in servers are registered by the system and cannot be deleted; adjust their method allowlist in the edit drawer.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText("OpenAPI servers are registered by manifest sync; these fields are read-only.")).toBeNull();
  });

  it("hides testing and disables deletion for built-in servers", async () => {
    fixture.includeBuiltin = true;
    renderPage(MCPPage);

    const row = (await screen.findByRole("link", { name: "aigate" })).closest("tr") as HTMLElement;
    expect(within(row).queryByRole("button", { name: "Test connection" })).toBeNull();
    const remove = within(row).getByRole("button", { name: "Delete" }) as HTMLButtonElement;
    expect(remove.disabled).toBe(true);
    expect(remove.getAttribute("title")).toBe("Built-in servers cannot be deleted");

    fireEvent.click(remove);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(
      vi.mocked(api).mock.calls.some(([path, init]) => path === "/admin/mcp/servers/5" && init?.method === "DELETE"),
    ).toBe(false);

    // 普通行仍可测试与删除。
    const normalRow = screen.getByRole("link", { name: "github" }).closest("tr") as HTMLElement;
    expect(within(normalRow).getByRole("button", { name: "Test connection" })).toBeTruthy();
    expect((within(normalRow).getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("uses the Chinese built-in source label and deletion tooltip", async () => {
    fixture.includeBuiltin = true;
    setLang("zh-CN");
    renderPage(MCPPage);

    const row = (await screen.findByRole("link", { name: "aigate" })).closest("tr") as HTMLElement;
    expect(within(row).getByText("内置")).toBeTruthy();
    expect(within(row).getByRole("button", { name: "删除" }).getAttribute("title")).toBe("内置服务器不可删除");
    expect(screen.getByText("内置服务器由系统注册，不可删除；可在编辑抽屉中调整方法白名单。")).toBeTruthy();
  });

  it("tests an unsaved form through /admin/mcp/servers/test", async () => {
    renderPage(MCPPage);

    fireEvent.click(screen.getByRole("button", { name: "New MCP server" }));
    const drawer = await screen.findByRole("dialog", { name: "New MCP server" });
    await changeInput(screen.getByLabelText("Name") as HTMLElement, "draft");
    await changeInput(screen.getByLabelText("URL") as HTMLElement, "https://draft.example.com/mcp");
    fireEvent.click(within(drawer).getByRole("button", { name: "Test connection" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/mcp/servers/test", {
        method: "POST",
        body: expect.stringContaining('"name":"draft"'),
      });
    });
    expect(await screen.findByText(/Connected in 12 ms/)).toBeTruthy();
  });

  it("submits auth_mode bearer with a credential from the vault", async () => {
    renderPage(MCPPage);

    fireEvent.click(screen.getByRole("button", { name: "New MCP server" }));
    const drawer = await screen.findByRole("dialog", { name: "New MCP server" });
    await changeInput(within(drawer).getByLabelText("Name") as HTMLElement, "github");
    await changeInput(within(drawer).getByLabelText("URL") as HTMLElement, "https://api.githubcopilot.com/mcp/");
    await selectOptionIn(within(drawer).getByLabelText("Auth mode") as HTMLElement, "Bearer token");
    const credential = await within(drawer).findByLabelText("Credential");
    await selectOptionIn(credential as HTMLElement, "vault");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/mcp/servers" && init?.method === "POST");
      const body = JSON.parse(String(call?.[1]?.body)) as { auth_mode: string; credential_id: number };
      expect(body.auth_mode).toBe("bearer");
      expect(body.credential_id).toBe(7);
    });
  });

  it("tests a saved server through /admin/mcp/servers/{id}/test", async () => {
    renderPage(MCPPage);

    fireEvent.click((await screen.findAllByRole("button", { name: "Edit" }))[0]);
    const drawer = await screen.findByRole("dialog", { name: "Edit MCP server" });
    fireEvent.click(within(drawer).getByRole("button", { name: "Test connection" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/mcp/servers/1/test", { method: "POST" });
    });
  });

  it("shows the full upstream catalog even when the saved allowlist hides tools", async () => {
    renderPage(MCPPage);

    fireEvent.click((await screen.findAllByRole("button", { name: "Edit" }))[0]);
    const drawer = await screen.findByRole("dialog", { name: "Edit MCP server" });
    fireEvent.click(within(drawer).getByRole("button", { name: "Fetch tool catalog" }));

    expect(await within(drawer).findByLabelText("delete_repo allowlist")).toBeTruthy();
    expect(within(drawer).getByLabelText("create_issue allowlist")).toBeTruthy();
    expect(within(drawer).getByLabelText("list_repos allowlist")).toBeTruthy();
  });

  it("fills either list for every fetched tool with one click", async () => {
    renderPage(MCPPage);

    fireEvent.click((await screen.findAllByRole("button", { name: "Edit" }))[0]);
    const drawer = await screen.findByRole("dialog", { name: "Edit MCP server" });
    fireEvent.click(within(drawer).getByRole("button", { name: "Fetch tool catalog" }));
    await within(drawer).findByLabelText("delete_repo allowlist");
    const allowlist = within(drawer).getByRole("textbox", { name: /^Tool allowlist/ }) as HTMLInputElement;
    const denylist = within(drawer).getByRole("textbox", { name: /^Tool denylist/ }) as HTMLInputElement;

    fireEvent.click(within(drawer).getByRole("button", { name: "Allow all" }));
    expect(allowlist.value).toBe("create_issue, delete_repo, list_repos");
    expect(denylist.value).toBe("");

    fireEvent.click(within(drawer).getByRole("button", { name: "Deny all" }));
    expect(allowlist.value).toBe("");
    expect(denylist.value).toBe("create_issue, delete_repo, list_repos");

    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));
    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(
        ([path, init]) => path === "/admin/mcp/servers/1" && init?.method === "PUT",
      );
      const body = JSON.parse(String(call?.[1]?.body)) as { tool_allowlist: string[]; tool_denylist: string[] };
      expect(body.tool_allowlist).toEqual([]);
      expect(body.tool_denylist).toEqual(["create_issue", "delete_repo", "list_repos"]);
    });
  });

  it("keeps a typed comma and trailing space while entering two tool names by hand", async () => {
    renderPage(MCPPage);

    fireEvent.click(screen.getByRole("button", { name: "New MCP server" }));
    const drawer = await screen.findByRole("dialog", { name: "New MCP server" });
    const allowlist = within(drawer).getByLabelText(/^Tool allowlist/) as HTMLInputElement;
    const denylist = within(drawer).getByLabelText(/^Tool denylist/) as HTMLInputElement;
    // 逐字键入：逗号与尾随空格必须留在受控输入里，否则第二个工具名会粘到第一个上。
    for (const [input, text] of [[allowlist, "foo, bar"], [denylist, "baz, qux"]] as [HTMLInputElement, string][]) {
      let typed = "";
      for (const ch of text) {
        typed += ch;
        await changeInput(input, typed);
        expect(input.value).toBe(typed);
      }
    }
    await changeInput(within(drawer).getByLabelText("Name") as HTMLElement, "draft");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/mcp/servers" && init?.method === "POST");
      const body = JSON.parse(String(call?.[1]?.body)) as { tool_allowlist: string[]; tool_denylist: string[] };
      expect(body.tool_allowlist).toEqual(["foo", "bar"]);
      expect(body.tool_denylist).toEqual(["baz", "qux"]);
    });
  });
});

describe("KeysPage MCP grants", () => {
  beforeEach(() => {
    setLang("en");
    vi.mocked(api).mockClear();
  });

  it("loads granted servers with their tools and submits a full replacement on save", async () => {
    renderPage(KeysPage);

    fireEvent.click((await screen.findAllByRole("button", { name: "Edit" }))[0]);
    const drawer = await screen.findByRole("dialog", { name: "Edit key" });
    expect(within(drawer).getByText("MCP servers")).toBeTruthy();
    expect(await within(drawer).findByLabelText("create_issue")).toBeTruthy();
    // 既有授权里的工具默认勾选；被服务器级黑名单过滤的工具不出现。
    expect((within(drawer).getByLabelText("list_repos") as HTMLInputElement).checked).toBe(true);
    expect(within(drawer).queryByLabelText("delete_repo")).toBeNull();

    await clickCheckbox("create_issue");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/keys/3" && init?.method === "PUT");
      const body = JSON.parse(String(call?.[1]?.body)) as { mcp_servers: { server_id: number; allowed_tools: string[] }[] };
      expect(body.mcp_servers).toEqual([{ server_id: 1, allowed_tools: ["list_repos", "create_issue"] }]);
    });
  });

  it("does not send mcp_servers when creating a key", async () => {
    renderPage(KeysPage);

    fireEvent.click(await screen.findByRole("button", { name: "New key" }));
    const drawer = await screen.findByRole("dialog", { name: "New key" });
    await changeInput(within(drawer).getByLabelText("Name") as HTMLElement, "fresh");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = vi.mocked(api).mock.calls.find(([path, init]) => path === "/admin/keys" && init?.method === "POST");
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).not.toHaveProperty("mcp_servers");
    });
  });
});
