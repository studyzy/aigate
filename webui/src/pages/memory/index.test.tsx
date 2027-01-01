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

import type { ApiKey } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";
import { changeInput, selectOptionIn } from "@/test/tdesign";

import { MemoryPage } from "./index";

interface Deferred {
  promise: Promise<unknown>;
  resolve: (value: unknown) => void;
  reject: (reason?: unknown) => void;
}

interface BindingRow {
  id: number;
  api_key_id: number;
  memory_user_id: string;
  team_id: string;
  agent_id: string;
  task_id: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

// 列表与密钥数据按用例切换：失败次数为 1 表示首次请求 reject、后续请求成功。
// 可控 Promise 用于验证加载中/提交中/删除中的禁用状态；写接口会改写 bindings 模拟真实刷新。
const state = vi.hoisted(() => {
  function makeDeferred(): Deferred {
    let resolve!: (value: unknown) => void;
    let reject!: (reason?: unknown) => void;
    const promise = new Promise<unknown>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }
  return {
    bindings: [] as BindingRow[],
    keys: [] as ApiKey[],
    bindingsFailures: 0,
    keysFailures: 0,
    keysDeferred: null as Deferred | null,
    postDeferred: null as Deferred | null,
    deleteDeferred: null as Deferred | null,
    postError: null as string | null,
    deleteError: null as string | null,
    makeDeferred,
  };
});

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string, init?: { method?: string; body?: string }) => {
    const method = init?.method ?? "GET";
    if (path === "/admin/memory/bindings" && method === "GET") {
      if (state.bindingsFailures > 0) {
        state.bindingsFailures -= 1;
        return Promise.reject(new Error("bindings boom"));
      }
      return Promise.resolve({ items: state.bindings });
    }
    if (path === "/admin/keys" && method === "GET") {
      if (state.keysDeferred) {
        const deferred = state.keysDeferred;
        state.keysDeferred = null;
        return deferred.promise;
      }
      if (state.keysFailures > 0) {
        state.keysFailures -= 1;
        return Promise.reject(new Error("keys boom"));
      }
      return Promise.resolve({ keys: state.keys });
    }
    if (path === "/admin/memory/bindings" && method === "POST") {
      if (state.postError) return Promise.reject(new Error(state.postError));
      const input = JSON.parse(String(init?.body ?? "{}")) as Omit<
        BindingRow,
        "id" | "created_at" | "updated_at"
      >;
      const created: BindingRow = {
        id: Math.max(0, ...state.bindings.map((b) => b.id)) + 1,
        ...input,
        created_at: "2026-12-28T00:00:00Z",
        updated_at: "2026-12-28T00:00:00Z",
      };
      state.bindings = [...state.bindings, created];
      if (state.postDeferred) {
        const deferred = state.postDeferred;
        state.postDeferred = null;
        return deferred.promise;
      }
      return Promise.resolve(created);
    }
    if (path.startsWith("/admin/memory/bindings/") && method === "PUT") {
      const id = Number(path.split("/").pop());
      const patch = JSON.parse(String(init?.body ?? "{}")) as Partial<BindingRow>;
      state.bindings = state.bindings.map((b) =>
        b.id === id ? { ...b, ...patch, id, updated_at: "2026-12-28T00:00:00Z" } : b,
      );
      return Promise.resolve(state.bindings.find((b) => b.id === id));
    }
    if (path.startsWith("/admin/memory/bindings/") && method === "DELETE") {
      const id = Number(path.split("/").pop());
      state.bindings = state.bindings.filter((b) => b.id !== id);
      if (state.deleteError) return Promise.reject(new Error(state.deleteError));
      if (state.deleteDeferred) {
        const deferred = state.deleteDeferred;
        state.deleteDeferred = null;
        return deferred.promise;
      }
      return Promise.resolve({});
    }
    return Promise.resolve({});
  }),
}));

const bindingRows: BindingRow[] = [
  {
    id: 1,
    api_key_id: 7,
    memory_user_id: "alice",
    team_id: "team-a",
    agent_id: "agent-a",
    task_id: "task-a",
    enabled: true,
    created_at: "2026-12-27T00:00:00Z",
    updated_at: "2026-12-28T00:00:00Z",
  },
  {
    id: 2,
    api_key_id: 99,
    memory_user_id: "bob",
    team_id: "team-b",
    agent_id: "agent-b",
    task_id: "",
    enabled: false,
    created_at: "2026-12-27T00:00:00Z",
    updated_at: "2026-12-28T00:00:00Z",
  },
];

const keyRows = [{ id: 7, name: "router-key", proxy_token_prefix: "sk-ag-abcd" } as ApiKey];

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <MemoryPage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  );
}

async function rowOf(text: string): Promise<HTMLElement> {
  const row = (await screen.findByText(text)).closest("tr");
  expect(row).toBeTruthy();
  return row as HTMLElement;
}

function listCallCount(): number {
  return vi
    .mocked(api)
    .mock.calls.filter(([path, init]) => path === "/admin/memory/bindings" && (init?.method ?? "GET") === "GET")
    .length;
}

function postCalls() {
  return vi
    .mocked(api)
    .mock.calls.filter(([path, init]) => path === "/admin/memory/bindings" && init?.method === "POST");
}

function putCalls() {
  return vi
    .mocked(api)
    .mock.calls.filter(
      ([path, init]) => path.startsWith("/admin/memory/bindings/") && init?.method === "PUT",
    );
}

describe("MemoryPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    state.bindings = bindingRows.map((b) => ({ ...b }));
    state.keys = keyRows;
    state.bindingsFailures = 0;
    state.keysFailures = 0;
    state.keysDeferred = null;
    state.postDeferred = null;
    state.deleteDeferred = null;
    state.postError = null;
    state.deleteError = null;
    vi.mocked(api).mockClear();
  });

  it("renders binding rows with key labels, identity fields and enabled badges", async () => {
    renderPage();

    expect(screen.getByRole("heading", { name: "Memory library" })).toBeTruthy();
    expect(await screen.findByText("alice")).toBeTruthy();
    expect(screen.getByText("team-a")).toBeTruthy();
    expect(screen.getByText("agent-a")).toBeTruthy();
    expect(screen.getByText("task-a")).toBeTruthy();
    expect(await screen.findByText("router-key")).toBeTruthy();
    expect(screen.queryByTestId("memory-setup-guide")).toBeNull();

    const enabledRow = await rowOf("alice");
    expect(within(enabledRow).getByText("Enabled")).toBeTruthy();

    const disabledRow = await rowOf("#99");
    expect(within(disabledRow).getByText("—")).toBeTruthy();
    expect(within(disabledRow).getByText("Disabled")).toBeTruthy();
  });

  it("shows the setup guide when there are no bindings", async () => {
    state.bindings = [];
    renderPage();

    expect(await screen.findByText("No memory bindings yet")).toBeTruthy();
    expect(screen.queryAllByRole("row")).toHaveLength(0);
    expect(screen.queryByRole("table")).toBeNull();

    const guide = screen.getByTestId("memory-setup-guide");
    for (const title of [
      "Install and start MemoryCore",
      "Configure MemoryCore",
      "Connect AIGate to MemoryCore",
      "Prepare identities and an API key",
      "Create the first binding",
    ]) {
      expect(within(guide).getByRole("heading", { name: title })).toBeTruthy();
    }
    const repo = within(guide).getByRole("link", { name: "Open the TencentDB-Agent-Memory repository" });
    expect(repo.getAttribute("href")).toBe("https://github.com/TencentCloud/TencentDB-Agent-Memory");
    expect(repo.getAttribute("target")).toBe("_blank");
    expect(repo.getAttribute("rel")).toContain("noopener");
    expect(within(guide).getByText("TDAI_GATEWAY_API_KEY")).toBeTruthy();
    expect(within(guide).getByText(/credential_id: 7/)).toBeTruthy();
    expect(within(guide).getAllByText(/-config/).length).toBeGreaterThan(0);
    expect(within(guide).getByText(/type: core/)).toBeTruthy();
  });

  it("shows list error and retries on retry", async () => {
    state.bindingsFailures = 1;
    renderPage();

    expect(await screen.findByText("bindings boom")).toBeTruthy();
    expect(screen.queryByText("alice")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("alice")).toBeTruthy();
  });

  it("shows fallback labels when keys request fails", async () => {
    state.keysFailures = 1;
    renderPage();

    expect(await screen.findByText("alice")).toBeTruthy();
    expect(screen.getByText("#7")).toBeTruthy();
    expect(screen.queryByText("keys boom")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows fallback labels when keys list is empty", async () => {
    state.keys = [];
    renderPage();

    expect(await screen.findByText("alice")).toBeTruthy();
    expect(await screen.findByText("#7")).toBeTruthy();
    expect(screen.queryByText("router-key")).toBeNull();
  });

  it("creates a binding with a complete payload", async () => {
    state.bindings = [];
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    const apiKey = (await within(drawer).findByLabelText(/^API key/)) as HTMLElement;
    await selectOptionIn(apiKey, "router-key (#7)");
    await changeInput(within(drawer).getByLabelText(/^Memory user ID/) as HTMLElement, "alice");
    await changeInput(within(drawer).getByLabelText(/^Team ID/) as HTMLElement, "team-a");
    await changeInput(within(drawer).getByLabelText(/^Agent ID/) as HTMLElement, "agent-a");
    expect((within(drawer).getByLabelText(/^Task ID/) as HTMLInputElement).value).toBe("");
    const enabled = within(drawer).getByRole("checkbox", { name: "Enabled" }) as HTMLInputElement;
    expect(enabled.checked).toBe(true);
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = postCalls()[0];
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({
        api_key_id: 7,
        memory_user_id: "alice",
        team_id: "team-a",
        agent_id: "agent-a",
        task_id: "",
        enabled: true,
      });
    });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "New binding" })).toBeNull());
    expect(await screen.findByText("alice")).toBeTruthy();
  });

  it("blocks create when no API key is selected", async () => {
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    const apiKey = await within(drawer).findByLabelText(/^API key/);
    await selectOptionIn(apiKey as HTMLElement, "Select an API key");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    expect(await within(drawer).findByText("API key is required")).toBeTruthy();
    expect(postCalls()).toHaveLength(0);
    expect(screen.getByRole("dialog", { name: "New binding" })).toBeTruthy();
  });

  it("keeps the header button as the only new-binding entry when bindings is empty", async () => {
    state.bindings = [];
    renderPage();

    expect(await screen.findByText("No memory bindings yet")).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "New binding" })).toHaveLength(1);
  });

  it("shows loading and disables save while keys load", async () => {
    const gate = state.makeDeferred();
    state.keysDeferred = gate;
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    expect(within(drawer).getByRole("status")).toBeTruthy();
    expect((within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(drawer).queryByLabelText(/^API key/)).toBeNull();

    gate.resolve({ keys: keyRows });
    const apiKey = await within(drawer).findByLabelText(/^API key/);
    await selectOptionIn(apiKey as HTMLElement, "router-key (#7)");
    expect((within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("shows no-keys guidance and disables save when there are no API keys", async () => {
    state.keys = [];
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    expect(await within(drawer).findByText("No API keys available. Create an API key first.")).toBeTruthy();
    const save = within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.click(save);
    expect(postCalls()).toHaveLength(0);
  });

  it("shows keys loading error with retry and disables save until keys load", async () => {
    state.keysFailures = 1;
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    expect(await within(drawer).findByText("keys boom")).toBeTruthy();
    expect(within(drawer).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect((within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);

    fireEvent.click(within(drawer).getByRole("button", { name: "Retry" }));
    const apiKey = await within(drawer).findByLabelText(/^API key/);
    await selectOptionIn(apiKey as HTMLElement, "router-key (#7)");
    expect((within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("prefills and edits a binding without changing the key", async () => {
    renderPage();

    const row = await rowOf("alice");
    fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit binding" });
    const apiKey = (await within(drawer).findByLabelText(/^API key/)) as HTMLInputElement;
    expect(apiKey.value).toBe("router-key (#7)");
    expect((within(drawer).getByLabelText(/^Memory user ID/) as HTMLInputElement).value).toBe("alice");
    expect((within(drawer).getByLabelText(/^Team ID/) as HTMLInputElement).value).toBe("team-a");
    expect((within(drawer).getByLabelText(/^Agent ID/) as HTMLInputElement).value).toBe("agent-a");
    expect((within(drawer).getByLabelText(/^Task ID/) as HTMLInputElement).value).toBe("task-a");
    expect((within(drawer).getByRole("checkbox", { name: "Enabled" }) as HTMLInputElement).checked).toBe(
      true,
    );

    await changeInput(within(drawer).getByLabelText(/^Task ID/) as HTMLElement, "");
    fireEvent.click(within(drawer).getByRole("checkbox", { name: "Enabled" }));
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = putCalls()[0];
      expect(call).toBeTruthy();
      expect(call?.[0]).toBe("/admin/memory/bindings/1");
      const body = JSON.parse(String(call?.[1]?.body));
      expect(body).toEqual({
        memory_user_id: "alice",
        team_id: "team-a",
        agent_id: "agent-a",
        task_id: "",
        enabled: false,
      });
      expect(body).not.toHaveProperty("api_key_id");
    });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Edit binding" })).toBeNull());
    const updatedRow = await rowOf("alice");
    expect(within(updatedRow).getByText("Disabled")).toBeTruthy();
  });

  it("sends api_key_id when editing changes the key", async () => {
    state.keys = [...keyRows, { id: 8, name: "second-key", proxy_token_prefix: "sk-ag-efgh" } as ApiKey];
    renderPage();

    const row = await rowOf("alice");
    fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit binding" });
    const apiKey = (await within(drawer).findByLabelText(/^API key/)) as HTMLElement;
    await selectOptionIn(apiKey, "second-key (#8)");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = putCalls()[0];
      expect(call).toBeTruthy();
      expect(call?.[0]).toBe("/admin/memory/bindings/1");
      const body = JSON.parse(String(call?.[1]?.body));
      expect(body.api_key_id).toBe(8);
      expect(body).toMatchObject({
        memory_user_id: "alice",
        team_id: "team-a",
        agent_id: "agent-a",
        task_id: "task-a",
        enabled: true,
      });
    });
  });

  it("resets the form when the edit target changes", async () => {
    renderPage();

    const aliceRow = await rowOf("alice");
    fireEvent.click(within(aliceRow).getByRole("button", { name: "Edit" }));
    const firstDrawer = await screen.findByRole("dialog", { name: "Edit binding" });
    expect((await within(firstDrawer).findByLabelText(/^API key/) as HTMLInputElement).value).toBe(
      "router-key (#7)",
    );

    const bobRow = await rowOf("bob");
    fireEvent.click(within(bobRow).getByRole("button", { name: "Edit" }));

    const drawer = await screen.findByRole("dialog", { name: "Edit binding" });
    const apiKey = (await within(drawer).findByLabelText(/^API key/)) as HTMLInputElement;
    expect(apiKey.value).toBe("#99");
    expect((within(drawer).getByLabelText(/^Memory user ID/) as HTMLInputElement).value).toBe("bob");
    expect((within(drawer).getByLabelText(/^Team ID/) as HTMLInputElement).value).toBe("team-b");
    expect((within(drawer).getByLabelText(/^Agent ID/) as HTMLInputElement).value).toBe("agent-b");
    expect((within(drawer).getByLabelText(/^Task ID/) as HTMLInputElement).value).toBe("");
    expect((within(drawer).getByRole("checkbox", { name: "Enabled" }) as HTMLInputElement).checked).toBe(
      false,
    );

    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const calls = putCalls();
      expect(calls).toHaveLength(1);
      expect(calls[0]?.[0]).toBe("/admin/memory/bindings/2");
      expect(JSON.parse(String(calls[0]?.[1]?.body))).toEqual({
        memory_user_id: "bob",
        team_id: "team-b",
        agent_id: "agent-b",
        task_id: "",
        enabled: false,
      });
    });
  });

  it("retains the current api key option when keys lacks it", async () => {
    renderPage();

    const row = await rowOf("bob");
    fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit binding" });
    const apiKey = (await within(drawer).findByLabelText(/^API key/)) as HTMLInputElement;
    expect(apiKey.value).toBe("#99");
    await selectOptionIn(apiKey, "#99");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = putCalls()[0];
      expect(call).toBeTruthy();
      expect(call?.[0]).toBe("/admin/memory/bindings/2");
      const body = JSON.parse(String(call?.[1]?.body));
      expect(body).not.toHaveProperty("api_key_id");
      expect(body).toMatchObject({
        memory_user_id: "bob",
        team_id: "team-b",
        agent_id: "agent-b",
        task_id: "",
        enabled: false,
      });
    });
  });

  it("keeps the drawer open with raw values and a toast on save failure", async () => {
    state.postError = "team_id must not contain whitespace";
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    const apiKey = await within(drawer).findByLabelText(/^API key/);
    await selectOptionIn(apiKey as HTMLElement, "router-key (#7)");
    await changeInput(within(drawer).getByLabelText(/^Memory user ID/) as HTMLElement, "alice");
    await changeInput(within(drawer).getByLabelText(/^Team ID/) as HTMLElement, "bad team");
    await changeInput(within(drawer).getByLabelText(/^Agent ID/) as HTMLElement, "agent-a");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      const call = postCalls()[0];
      expect(call).toBeTruthy();
      expect(JSON.parse(String(call?.[1]?.body))).toMatchObject({
        api_key_id: 7,
        team_id: "bad team",
        memory_user_id: "alice",
        agent_id: "agent-a",
      });
    });
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("team_id must not contain whitespace");
    const stillOpen = screen.getByRole("dialog", { name: "New binding" });
    expect((within(stillOpen).getByLabelText(/^Team ID/) as HTMLInputElement).value).toBe("bad team");
    expect((within(stillOpen).getByLabelText(/^Memory user ID/) as HTMLInputElement).value).toBe("alice");
    expect((within(stillOpen).getByLabelText(/^API key/) as HTMLInputElement).value).toBe("router-key (#7)");
    expect(screen.getAllByRole("row")).toHaveLength(3);
    expect(screen.queryByText("bad team")).toBeNull();
  });

  it("keeps save disabled while the create request is pending", async () => {
    const gate = state.makeDeferred();
    state.postDeferred = gate;
    renderPage();

    fireEvent.click(screen.getByRole("button", { name: "New binding" }));
    const drawer = await screen.findByRole("dialog", { name: "New binding" });
    const apiKey = await within(drawer).findByLabelText(/^API key/);
    await selectOptionIn(apiKey as HTMLElement, "router-key (#7)");
    await changeInput(within(drawer).getByLabelText(/^Memory user ID/) as HTMLElement, "carol");
    await changeInput(within(drawer).getByLabelText(/^Team ID/) as HTMLElement, "team-c");
    await changeInput(within(drawer).getByLabelText(/^Agent ID/) as HTMLElement, "agent-c");
    const save = within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    fireEvent.click(save);

    await waitFor(() => expect(postCalls()).toHaveLength(1));
    await waitFor(() => expect(save.disabled).toBe(true));
    expect(screen.getByRole("dialog", { name: "New binding" })).toBeTruthy();

    gate.resolve({});
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "New binding" })).toBeNull());
    expect(await screen.findByText("carol")).toBeTruthy();
  });

  it("deletes a binding after confirmation", async () => {
    renderPage();

    const row = await rowOf("alice");
    fireEvent.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this memory binding?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => {
      expect(api).toHaveBeenCalledWith("/admin/memory/bindings/1", { method: "DELETE" });
    });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    await waitFor(() => expect(screen.queryByText("alice")).toBeNull());
  });

  it("closes the dialog and refreshes after a failed delete", async () => {
    renderPage();

    await rowOf("alice");
    const before = listCallCount();
    state.bindings = state.bindings.filter((b) => b.id !== 1);
    state.deleteError = "memory binding not found";
    const row = await rowOf("alice");
    fireEvent.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this memory binding?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("memory binding not found");
    await waitFor(() => expect(screen.queryByText("alice")).toBeNull());
    expect(listCallCount()).toBeGreaterThan(before);
  });

  it("disables delete confirmation while the request is pending", async () => {
    const gate = state.makeDeferred();
    state.deleteDeferred = gate;
    renderPage();

    const row = await rowOf("alice");
    fireEvent.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this memory binding?" });
    const confirm = within(dialog).getByRole("button", { name: "Delete" }) as HTMLButtonElement;
    fireEvent.click(confirm);

    await waitFor(() => expect(confirm.disabled).toBe(true));
    expect(screen.getByRole("alertdialog", { name: "Delete this memory binding?" })).toBeTruthy();

    gate.resolve({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  });
});
