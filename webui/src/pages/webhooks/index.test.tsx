// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterAll, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";

import { WebhooksPage } from "./index";

vi.mock("@/lib/api", () => ({
  api: vi.fn((path: string) => {
    if (path === "/admin/webhooks") return Promise.resolve({ webhooks: [] });
    return Promise.resolve({});
  }),
}));

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <WebhooksPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("WebhooksPage", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  it("keeps the header button as the only new-webhook entry in the empty state", async () => {
    renderPage();

    expect(await screen.findByText("No webhooks yet")).toBeTruthy();
    const buttons = screen.getAllByRole("button", { name: "New webhook" });
    expect(buttons).toHaveLength(1);

    fireEvent.click(buttons[0]);
    expect(await screen.findByRole("dialog", { name: "New webhook" })).toBeTruthy();
  });
});
