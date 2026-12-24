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

import { UsersPage } from "./index";

const mockState = vi.hoisted(() => ({
  users: [] as Array<Record<string, unknown>>,
}));

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/users") {
      return Promise.resolve({ users: mockState.users });
    }
    if (path === "/admin/user-groups") {
      return Promise.resolve({ user_groups: [] });
    }
    return Promise.resolve({});
  }),
}));

describe("UsersPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
    mockState.users = [
      {
        id: 7,
        username: "alice",
        email: "alice@example.com",
        has_password: true,
        role: "user",
        group_id: 1,
        api_token_prefix: "sk-test",
        enabled: true,
        token_quota_rules: "",
        rpm_limit: 0,
        tpm_limit: 0,
        max_parallel_requests: 0,
        created_at: "",
        updated_at: "",
      },
      {
        id: 8,
        username: "bob",
        email: "bob@example.com",
        has_password: false,
        role: "admin",
        group_id: 0,
        api_token_prefix: "sk-admin",
        enabled: true,
        token_quota_rules: "",
        rpm_limit: 0,
        tpm_limit: 0,
        max_parallel_requests: 0,
        created_at: "",
        updated_at: "",
      },
      {
        id: 9,
        username: "carol",
        email: "",
        has_password: false,
        role: "admin",
        group_id: 0,
        api_token_prefix: "sk-off",
        enabled: false,
        token_quota_rules: "",
        rpm_limit: 0,
        tpm_limit: 0,
        max_parallel_requests: 0,
        created_at: "",
        updated_at: "",
      },
    ];
  });

  function renderPage() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <UsersPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  }

  it("links each username to its summary page", async () => {
    renderPage();

    const link = await screen.findByRole("link", { name: "alice" });
    expect(link.getAttribute("href")).toBe("/users/7");
  });

  it("disables delete for the last enabled admin only", async () => {
    renderPage();

    const bobRow = (await screen.findByRole("link", { name: "bob" })).closest("tr")!;
    const bobDelete = within(bobRow).getByRole("button", { name: "Delete" }) as HTMLButtonElement;
    expect(bobDelete.disabled).toBe(true);
    expect(bobDelete.getAttribute("title")).toBe(
      "This is the last enabled admin and cannot be deleted. Promote or enable another admin first.",
    );

    const carolRow = screen.getByRole("link", { name: "carol" }).closest("tr")!;
    expect((within(carolRow).getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);

    const aliceRow = screen.getByRole("link", { name: "alice" }).closest("tr")!;
    expect((within(aliceRow).getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("keeps delete enabled for every admin when several are enabled", async () => {
    mockState.users = mockState.users.map((u) => (u.username === "carol" ? { ...u, enabled: true } : u));
    renderPage();

    for (const name of ["bob", "carol"]) {
      const row = (await screen.findByRole("link", { name })).closest("tr")!;
      const button = within(row).getByRole("button", { name: "Delete" }) as HTMLButtonElement;
      expect(button.disabled).toBe(false);
      expect(button.getAttribute("title")).toBeNull();
    }
  });

  it("shows the login email and whether a password is set", async () => {
    renderPage();

    const aliceRow = (await screen.findByRole("link", { name: "alice" })).closest("tr")!;
    expect(within(aliceRow).getByText("alice@example.com")).toBeTruthy();
    expect(within(aliceRow).getByText("Set")).toBeTruthy();

    const bobRow = screen.getByRole("link", { name: "bob" }).closest("tr")!;
    expect(within(bobRow).getByText("bob@example.com")).toBeTruthy();
    expect(within(bobRow).getByText("Not set")).toBeTruthy();
  });

  it("requires an email and an 8-character password when creating a user", async () => {
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "New user" }));
    const drawer = await screen.findByRole("dialog", { name: "New user" });
    const save = within(drawer).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);

    fireEvent.change(within(drawer).getByLabelText("Username"), { target: { value: "dave" } });
    fireEvent.change(within(drawer).getByLabelText("Login email"), { target: { value: "dave@example.com" } });
    await waitFor(() => expect(save.disabled).toBe(true));
    fireEvent.change(within(drawer).getByLabelText(/^Password/), { target: { value: "short" } });
    await waitFor(() => expect(save.disabled).toBe(true));
    fireEvent.change(within(drawer).getByLabelText(/^Password/), { target: { value: "secret123" } });
    await waitFor(() => expect(save.disabled).toBe(false));
  });

  it("creates a user with email and password", async () => {
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "New user" }));
    const drawer = await screen.findByRole("dialog", { name: "New user" });
    fireEvent.change(within(drawer).getByLabelText("Username"), { target: { value: "dave" } });
    fireEvent.change(within(drawer).getByLabelText("Login email"), { target: { value: "dave@example.com" } });
    fireEvent.change(within(drawer).getByLabelText(/^Password/), { target: { value: "secret123" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(vi.mocked(api).mock.calls.some(([, init]) => init?.method === "POST")).toBe(true);
    });
    const call = vi.mocked(api).mock.calls.find(([, init]) => init?.method === "POST")!;
    const payload = JSON.parse(String(call[1]?.body)) as Record<string, unknown>;
    expect(payload.username).toBe("dave");
    expect(payload.email).toBe("dave@example.com");
    expect(payload.password).toBe("secret123");
  });

  it("does not send a password when editing a user without changing it", async () => {
    renderPage();

    const aliceRow = (await screen.findByRole("link", { name: "alice" })).closest("tr")!;
    fireEvent.click(within(aliceRow).getByRole("button", { name: "Edit" }));
    const drawer = await screen.findByRole("dialog", { name: "Edit user" });
    expect((within(drawer).getByLabelText("Login email") as HTMLInputElement).value).toBe("alice@example.com");
    fireEvent.click(within(drawer).getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(vi.mocked(api).mock.calls.some(([, init]) => init?.method === "PUT")).toBe(true);
    });
    const call = vi.mocked(api).mock.calls.find(([, init]) => init?.method === "PUT")!;
    const payload = JSON.parse(String(call[1]?.body)) as Record<string, unknown>;
    expect(payload.email).toBe("alice@example.com");
    expect(payload).not.toHaveProperty("password");
  });
});
