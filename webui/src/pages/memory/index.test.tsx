// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import type { ApiKey } from "@/api/types";
import { setLang } from "@/i18n";
import { api } from "@/lib/api";

import { MemoryPage } from "./index";

// 列表与密钥数据按用例切换：失败次数为 1 表示首次请求 reject、后续请求成功。
const state = vi.hoisted(() => ({
  bindings: [] as unknown[],
  keys: [] as unknown[],
  bindingsFailures: 0,
  keysFailures: 0,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/memory/bindings") {
      if (state.bindingsFailures > 0) {
        state.bindingsFailures -= 1;
        return Promise.reject(new Error("bindings boom"));
      }
      return Promise.resolve({ items: state.bindings });
    }
    if (path === "/admin/keys") {
      if (state.keysFailures > 0) {
        state.keysFailures -= 1;
        return Promise.reject(new Error("keys boom"));
      }
      return Promise.resolve({ keys: state.keys });
    }
    return Promise.resolve({});
  }),
}));

const bindingRows = [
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
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <MemoryPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function rowOf(text: string): Promise<HTMLElement> {
  const row = (await screen.findByText(text)).closest("tr");
  expect(row).toBeTruthy();
  return row as HTMLElement;
}

describe("MemoryPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    state.bindings = bindingRows;
    state.keys = keyRows;
    state.bindingsFailures = 0;
    state.keysFailures = 0;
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

    const enabledRow = await rowOf("alice");
    expect(within(enabledRow).getByText("Enabled")).toBeTruthy();

    const disabledRow = await rowOf("#99");
    expect(within(disabledRow).getByText("—")).toBeTruthy();
    expect(within(disabledRow).getByText("Disabled")).toBeTruthy();
  });

  it("shows empty state when there are no bindings", async () => {
    state.bindings = [];
    renderPage();

    expect(await screen.findByText("No memory bindings yet")).toBeTruthy();
    expect(screen.queryAllByRole("row")).toHaveLength(0);
    expect(screen.queryByRole("table")).toBeNull();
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
});