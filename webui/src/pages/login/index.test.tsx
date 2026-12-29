// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import { clearToken, getToken } from "@/lib/session";

import { LoginPage } from "./index";

function jsonResponse(body: unknown) {
  return { ok: true, status: 200, json: async () => body } as Response;
}

type LoginOptions = {
  providers?: unknown;
  initialEntries?: string[];
};

function renderLogin(role: string, options: LoginOptions = {}) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    if (String(input) === "/api/auth/providers") {
      return jsonResponse(options.providers ?? { oidc: { enabled: false, display_name: "" } });
    }
    if (String(input) === "/api/user/me") {
      return jsonResponse({ id: 1, username: "tester", role, group_id: 0, group_name: "" });
    }
    return jsonResponse({});
  });
  vi.stubGlobal("fetch", fetchMock);
  render(
    <MemoryRouter initialEntries={options.initialEntries ?? ["/login"]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/" element={<div>home page</div>} />
        <Route path="/groups" element={<div>groups page</div>} />
        <Route path="/my" element={<div>personal page</div>} />
      </Routes>
    </MemoryRouter>,
  );
  return { fetchMock };
}

function submitToken() {
  fireEvent.click(screen.getByRole("button", { name: "Sign in with admin token" }));
  fireEvent.change(screen.getByLabelText("Access token"), { target: { value: "test-token" } });
  fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
}

describe("LoginPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    clearToken();
    setLang("system");
  });

  it("validates the token through /api/user/me and lets an admin in", async () => {
    setLang("en");
    const { fetchMock } = renderLogin("admin");
    submitToken();

    expect(await screen.findByText("home page")).toBeTruthy();
    expect(getToken()).toBe("test-token");
    expect(fetchMock.mock.calls.some(([url]) => String(url) === "/api/user/me")).toBe(true);
  });

  it("signs in with a username or email identifier", async () => {
    setLang("en");
    let loginBody: Record<string, string> | undefined;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/api/auth/login") {
        loginBody = JSON.parse(String(init?.body)) as Record<string, string>;
        return jsonResponse({
          user: { id: 2, username: "alice", display_name: "Alice", email: "alice@example.com", role: "user" },
          csrf_token: "csrf-token",
        });
      }
      if (String(input) === "/api/user/me") {
        return jsonResponse({ id: 2, username: "alice", display_name: "Alice", email: "alice@example.com", role: "user", group_id: 0, group_name: "" });
      }
      if (String(input) === "/api/auth/providers") {
        return jsonResponse({ oidc: { enabled: false, display_name: "" } });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);
    render(
      <MemoryRouter initialEntries={["/login"]}>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="/my" element={<div>personal page</div>} />
        </Routes>
      </MemoryRouter>,
    );

    fireEvent.change(screen.getByLabelText("Username or email"), { target: { value: " alice " } });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "secret123" } });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));

    expect(await screen.findByText("personal page")).toBeTruthy();
    expect(loginBody).toEqual({ identifier: "alice", password: "secret123" });
  });

  it("lands a group_admin on the groups page", async () => {
    setLang("en");
    renderLogin("group_admin");
    submitToken();

    expect(await screen.findByText("groups page")).toBeTruthy();
    expect(getToken()).toBe("test-token");
  });

  it("sends a plain user to the personal workspace", async () => {
    setLang("en");
    renderLogin("user");
    submitToken();

    expect(await screen.findByText("personal page")).toBeTruthy();
    expect(getToken()).toBe("test-token");
  });

  it("lands a project_admin on the personal workspace", async () => {
    setLang("en");
    renderLogin("project_admin");
    submitToken();

    expect(await screen.findByText("personal page")).toBeTruthy();
    expect(getToken()).toBe("test-token");
  });

  it("shows the SSO entry when OIDC is enabled", async () => {
    setLang("en");
    renderLogin("user", { providers: { oidc: { enabled: true, display_name: "Corp SSO" } } });

    const link = await screen.findByTestId("login-oidc");
    expect(link.textContent).toBe("Sign in with Corp SSO");
    expect(link.getAttribute("href")).toBe("/api/auth/oidc/start");
  });

  it("hides the SSO entry when OIDC is disabled", async () => {
    setLang("en");
    const { fetchMock } = renderLogin("user", {
      providers: { oidc: { enabled: false, display_name: "Corp SSO" } },
    });

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([url]) => String(url) === "/api/auth/providers")).toBe(true),
    );
    expect(screen.queryByTestId("login-oidc")).toBeNull();
  });

  it("shows the SSO error message from the query string", async () => {
    setLang("en");
    renderLogin("user", { initialEntries: ["/login?sso_error=1"] });

    expect(
      await screen.findByText("SSO sign-in failed. Try again or contact your administrator."),
    ).toBeTruthy();
  });

  it("falls back to the default SSO label when no display name is set", async () => {
    setLang("en");
    renderLogin("user", { providers: { oidc: { enabled: true } } });

    const link = await screen.findByTestId("login-oidc");
    expect(link.textContent).toBe("Sign in with SSO");
  });

  it("keeps password login working when the provider lookup fails", async () => {
    setLang("en");
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (String(input) === "/api/auth/providers") throw new Error("network error");
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);
    render(
      <MemoryRouter initialEntries={["/login"]}>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
        </Routes>
      </MemoryRouter>,
    );

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([url]) => String(url) === "/api/auth/providers")).toBe(true),
    );
    expect(screen.queryByTestId("login-oidc")).toBeNull();
    expect(screen.getByRole("button", { name: "Sign in" })).toBeTruthy();
  });
});
