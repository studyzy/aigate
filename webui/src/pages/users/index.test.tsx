const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";

import { UsersPage } from "./index";

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/users") {
      return Promise.resolve({
        users: [
          {
            id: 7,
            username: "alice",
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
        ],
      });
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
  });

  it("links each username to its summary page", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
          <UsersPage />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const link = await screen.findByRole("link", { name: "alice" });
    expect(link.getAttribute("href")).toBe("/users/7");
  });
});
