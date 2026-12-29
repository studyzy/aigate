// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterAll, afterEach, describe, expect, it } from "vitest";

import { setLang } from "@/i18n";

import { MessageList, type MessageListProps } from "./MessageList";

const baseProps: MessageListProps = {
  history: [],
  optimisticUser: null,
  live: null,
  approvals: [],
  files: [],
  onDecision: async () => {},
  onDownload: () => {},
  streaming: false,
};

function liveMessage(text: string) {
  return { runId: "run-1", text, toolCalls: [], streaming: true };
}

function renderList(text: string, extra: Partial<MessageListProps> = {}) {
  return (
    <MessageList
      {...baseProps}
      threadKey="s1"
      live={liveMessage(text)}
      streaming
      {...extra}
    />
  );
}

describe("MessageList", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
    setLang("system");
  });

  it("follows streaming output only while the user is near the bottom", () => {
    setLang("en");
    const { rerender } = render(renderList("a"));
    const log = screen.getByRole("log");
    let scrollHeight = 500;
    let scrollTop = 0;
    Object.defineProperty(log, "scrollHeight", {
      configurable: true,
      get: () => scrollHeight,
    });
    Object.defineProperty(log, "clientHeight", {
      configurable: true,
      get: () => 200,
    });
    Object.defineProperty(log, "scrollTop", {
      configurable: true,
      get: () => scrollTop,
      set: (value: number) => {
        scrollTop = value;
      },
    });

    rerender(renderList("a".repeat(20)));
    expect(scrollTop).toBe(500);

    scrollHeight = 600;
    scrollTop = 20;
    fireEvent.scroll(log);
    scrollHeight = 700;
    rerender(renderList("a".repeat(30)));
    expect(scrollTop).toBe(20);

    scrollTop = 490;
    fireEvent.scroll(log);
    scrollHeight = 800;
    rerender(renderList("a".repeat(40)));
    expect(scrollTop).toBe(800);
  });

  it("starts a newly selected conversation at the latest message", () => {
    setLang("en");
    const { rerender } = render(renderList("a"));
    const log = screen.getByRole("log");
    let scrollHeight = 500;
    let scrollTop = 0;
    Object.defineProperty(log, "scrollHeight", {
      configurable: true,
      get: () => scrollHeight,
    });
    Object.defineProperty(log, "clientHeight", {
      configurable: true,
      get: () => 200,
    });
    Object.defineProperty(log, "scrollTop", {
      configurable: true,
      get: () => scrollTop,
      set: (value: number) => {
        scrollTop = value;
      },
    });

    scrollTop = 20;
    fireEvent.scroll(log);
    scrollHeight = 900;
    rerender(renderList("a", { threadKey: "s2" }));
    expect(scrollTop).toBe(900);
  });

  it("offers a jump-to-latest control when the user scrolls up", () => {
    setLang("en");
    render(renderList("a"));
    const log = screen.getByRole("log");
    let scrollHeight = 600;
    let scrollTop = 0;
    Object.defineProperty(log, "scrollHeight", {
      configurable: true,
      get: () => scrollHeight,
    });
    Object.defineProperty(log, "clientHeight", {
      configurable: true,
      get: () => 200,
    });
    Object.defineProperty(log, "scrollTop", {
      configurable: true,
      get: () => scrollTop,
      set: (value: number) => {
        scrollTop = value;
      },
    });

    scrollTop = 20;
    fireEvent.scroll(log);
    const jump = screen.getByRole("button", { name: "Jump to latest" });
    fireEvent.click(jump);
    expect(scrollTop).toBe(600);
    expect(screen.queryByRole("button", { name: "Jump to latest" })).toBeNull();
  });

  it("offers sample prompts in an empty conversation", () => {
    setLang("en");
    const picked: string[] = [];
    render(
      <MessageList
        {...baseProps}
        threadKey="s1"
        samples={["Show disabled models"]}
        onPickSample={(text) => picked.push(text)}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Show disabled models" }));
    expect(picked).toEqual(["Show disabled models"]);
  });
});
