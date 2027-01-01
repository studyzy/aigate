// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { setLang, translate } from "@/i18n";
import { AuthContext, type AuthUser } from "@/lib/auth";
import { clearToken, setToken } from "@/lib/session";

import { AppLayout } from "./AppLayout";

vi.mock("@/pages/assistant/AssistantWidget", () => ({
  AssistantWidget: () => <div data-testid="assistant-widget" />,
}));

function expectClasses(el: Element | null, classes: string[]) {
  expect(el).not.toBeNull();
  for (const name of classes) {
    expect(el?.classList.contains(name)).toBe(true);
  }
}

function mockFetch(role = "admin", unreadCount = 0) {
  return vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url === "/api/user/me") {
      return {
        ok: true,
        json: async () => ({
          id: 1,
          username: "tester",
          role,
          group_id: 0,
          group_name: "",
        }),
      };
    }
    if (url === "/api/user/notifications?status=unread&page_size=1") {
      return {
        ok: true,
        json: async () => ({
          notifications: [],
          total: 0,
          unread_count: unreadCount,
          page: 1,
          page_size: 1,
        }),
      };
    }
    return {
      ok: true,
      json: async () => ({
        version: "v0.1.0",
        commit: "[REDACTED]",
        build_time: "unknown",
        started_at: "unknown",
        go_version: "go1.27",
        dirty: false,
      }),
    };
  });
}

function renderLayout(role: AuthUser["role"] | null = "admin", initialPath = "/") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const auth: AuthUser | null = role
    ? { id: 1, username: "tester", email: "", role, group_id: 0, group_name: "" }
    : null;
  return {
    ...render(
      <QueryClientProvider client={client}>
        <AuthContext.Provider value={auth}>
        <MemoryRouter
          initialEntries={[initialPath]}
          future={{ v7_startTransition: true, v7_relativeSplatPath: true }}
        >
          <Routes>
            <Route element={<AppLayout />}>
              <Route index element={<div>content</div>} />
              <Route path="my/notifications" element={<div>notifications page</div>} />
              <Route path="assistant" element={<div>assistant page</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </AuthContext.Provider>
      </QueryClientProvider>,
    ),
    client,
  };
}

describe("AppLayout", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    localStorage.clear();
    clearToken();
    setLang("system");
    vi.unstubAllGlobals();
  });

  it("keeps all sidebar entries in one scrollable nav with the build badge outside it", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    await waitFor(() => {
      expect(container.querySelectorAll("aside nav a")).toHaveLength(24);
    });
    const nav = container.querySelector("aside nav");
    expectClasses(nav, ["min-h-0", "flex-1", "overflow-y-auto"]);
    expect(nav?.querySelectorAll("a")).toHaveLength(24);

    await waitFor(() => {
      expect(container.querySelector('[data-testid="build-info"]')).not.toBeNull();
    });
    const badge = container.querySelector('[data-testid="build-info"]');
    expect(badge).not.toBeNull();
    expect(nav?.contains(badge)).toBe(false);
    expectClasses(badge?.parentElement ?? null, ["shrink-0"]);
  });

  it("indents nav items relative to group labels and labels the nav landmark", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    await waitFor(() => {
      expect(container.querySelectorAll("aside nav a")).toHaveLength(24);
    });
    const nav = container.querySelector("aside nav");
    expect(nav).toHaveAttribute("aria-label", translate("en", "nav.menu"));
    const group = container.querySelector('aside nav [role="group"]');
    expect(group).toHaveAttribute("aria-label", translate("en", "nav.monitor"));
    const label = group?.querySelector("div") ?? null;
    expectClasses(label, ["px-2"]);
    const link = group?.querySelector("a") ?? null;
    expectClasses(link, ["pl-5", "pr-3"]);
  });

  it("uses tighter Chinese group label typography", async () => {
    setLang("zh-CN");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    await waitFor(() => {
      expect(container.querySelectorAll("aside nav a")).toHaveLength(24);
    });
    const label = container.querySelector('aside nav [role="group"] > div');
    expectClasses(label, ["text-xs", "tracking-normal"]);
  });

  it("keeps the collapsed icon rail scrollable without a footer", async () => {
    localStorage.setItem("aigate.ui.sidebar", "collapsed");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout();
    const aside = container.querySelector("aside");
    expectClasses(aside, ["w-14"]);
    const nav = aside?.querySelector("nav") ?? null;
    expectClasses(nav, ["min-h-0", "flex-1", "overflow-y-auto"]);
    expect(nav?.querySelectorAll("a")).toHaveLength(24);
    expect(container.querySelector('[data-testid="build-info"]')).toBeNull();
  });

  it("opens the mobile navigation drawer as a dialog and closes it from a nav link", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    renderLayout();
    const menu = await screen.findByRole("button", {
      name: translate("en", "nav.menu"),
    });
    expect(menu.tagName).toBe("BUTTON");
    expect(menu).toHaveAttribute("type", "button");
    expect(menu).toHaveAttribute("aria-expanded", "false");

    fireEvent.click(menu);
    const dialog = await screen.findByRole("dialog", {
      name: translate("en", "nav.menu"),
    });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(menu).toHaveAttribute("aria-expanded", "true");

    fireEvent.click(within(dialog).getByRole("link", { name: translate("en", "nav.dashboard") }));
    await waitFor(() => expect(menu).toHaveAttribute("aria-expanded", "false"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("shows the unread badge and opens the notifications page from the bell", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin", 3));

    renderLayout();
    const bell = await screen.findByRole("button", {
      name: translate("en", "notification.bell"),
    });
    await waitFor(() => {
      expect(within(bell).getByText("3")).toBeTruthy();
    });

    fireEvent.click(bell);
    expect(await screen.findByText("notifications page")).toBeTruthy();
  });

  it("caps the unread badge at 99+", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin", 150));

    renderLayout();
    const bell = await screen.findByRole("button", {
      name: translate("en", "notification.bell"),
    });
    await waitFor(() => {
      expect(within(bell).getByText("99+")).toBeTruthy();
    });
  });

  it("keeps the bell usable without a badge when nothing is unread", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin", 0));

    renderLayout();
    const bell = await screen.findByRole("button", {
      name: translate("en", "notification.bell"),
    });
    await waitFor(() => {
      expect(within(bell).queryByText("0")).toBeNull();
    });

    fireEvent.click(bell);
    expect(await screen.findByText("notifications page")).toBeTruthy();
  });

  it("clears cached account data when signing out", async () => {
    setLang("en");
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin", 5));

    const { client } = renderLayout();
    await waitFor(() => expect(client.getQueryData(["notifications-unread"])).toBeTruthy());
    client.setQueryData(["gateway-features"], { requestLogs: true });
    expect(client.getQueryCache().getAll().length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("button", { name: translate("en", "nav.logout") }));

    await waitFor(() => expect(client.getQueryCache().getAll()).toHaveLength(0));
  });

  it("renders no admin menu while the auth role is unresolved", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch());

    const { container } = renderLayout(null);
    await waitFor(() => expect(container.querySelector("aside nav")).not.toBeNull());
    expect(container.querySelectorAll("aside nav a")).toHaveLength(0);
  });

  it("shows the floating assistant entry to admins outside the standalone assistant page", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin"));

    renderLayout("admin");
    expect(await screen.findByTestId("assistant-widget")).toBeTruthy();
  });

  it("hides the floating assistant entry from group admins", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("group_admin"));

    const { container } = renderLayout("group_admin");
    await waitFor(() => expect(container.querySelector("aside nav")).not.toBeNull());
    expect(screen.queryByTestId("assistant-widget")).toBeNull();
  });

  it("hides the floating assistant entry on the standalone assistant page", async () => {
    setToken("test-token");
    vi.stubGlobal("fetch", mockFetch("admin"));

    renderLayout("admin", "/assistant");
    expect(await screen.findByText("assistant page")).toBeTruthy();
    expect(screen.queryByTestId("assistant-widget")).toBeNull();
  });
});
