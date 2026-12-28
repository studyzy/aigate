// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先于所有 import 执行，把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";

import { ErrorBoundary } from "./ErrorBoundary";

function Route({ explode }: { explode: boolean }): ReactNode {
  if (explode) throw new Error("chunk load failed");
  return <div>working route</div>;
}

describe("ErrorBoundary", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    setLang("system");
    vi.restoreAllMocks();
  });

  it("keeps the fallback for the same route but resets on navigation", () => {
    setLang("en");
    vi.spyOn(console, "error").mockImplementation(() => {});

    const view = render(
      <ErrorBoundary resetKey="/broken">
        <Route explode />
      </ErrorBoundary>,
    );
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(screen.queryByText("working route")).toBeNull();

    view.rerender(
      <ErrorBoundary resetKey="/broken">
        <Route explode={false} />
      </ErrorBoundary>,
    );
    expect(screen.getByRole("alert")).toBeTruthy();

    view.rerender(
      <ErrorBoundary resetKey="/working">
        <Route explode={false} />
      </ErrorBoundary>,
    );
    expect(screen.getByText("working route")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
