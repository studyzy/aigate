// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
// vi.hoisted 先把 React 切到 development 构建；用例结束后还原。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import type { ApprovalCardData, TimelineItem } from "@/lib/assistantApi";

import { TimelineList, type TimelineListProps } from "./TimelineList";

function makeCard(overrides: Partial<ApprovalCardData> = {}): ApprovalCardData {
  return {
    approval_id: "appr-1",
    mode: "manual",
    operation: { id: "op-1", label: "Create key", method: "POST", path: "/admin/keys" },
    target: {},
    changes: [],
    destructive: false,
    secret_fields: [],
    required_secret_fields: [],
    risk_level: "low",
    risk_score: 10,
    risk_threshold: 80,
    expires_at: new Date(Date.now() + 60_000).toISOString(),
    timeout_seconds: 600,
    ...overrides,
  };
}

function user(text: string): TimelineItem {
  return { id: "user-" + text, kind: "user_message", content: text };
}

function assistantText(text: string, overrides: Partial<TimelineItem> = {}): TimelineItem {
  return { id: "text-1", kind: "assistant_text", run_id: "run-1", content: text, ...overrides };
}

const baseProps: TimelineListProps = {
  items: [],
  optimisticUser: null,
  secrets: [],
  dismissedSecretKeys: new Set<string>(),
  onCloseSecret: () => {},
  onDecision: async () => {},
  onDownload: () => {},
  running: false,
  streaming: false,
};

function renderList(items: TimelineItem[], extra: Partial<TimelineListProps> = {}) {
  return <TimelineList {...baseProps} threadKey="s1" items={items} streaming {...extra} />;
}

function stubScrollMetrics(log: HTMLElement) {
  const state = { scrollHeight: 500, scrollTop: 0, clientHeight: 200 };
  Object.defineProperty(log, "scrollHeight", {
    configurable: true,
    get: () => state.scrollHeight,
  });
  Object.defineProperty(log, "clientHeight", {
    configurable: true,
    get: () => state.clientHeight,
  });
  Object.defineProperty(log, "scrollTop", {
    configurable: true,
    get: () => state.scrollTop,
    set: (value: number) => {
      state.scrollTop = value;
    },
  });
  return state;
}

class FakeResizeObserver {
  static instances: FakeResizeObserver[] = [];
  private readonly callback: () => void;
  constructor(callback: ResizeObserverCallback) {
    this.callback = () => callback([], this as unknown as ResizeObserver);
    FakeResizeObserver.instances.push(this);
  }
  observe() {}
  unobserve() {}
  disconnect() {}
  trigger() {
    this.callback();
  }
}

describe("TimelineList", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  beforeEach(() => {
    setLang("en");
  });

  afterEach(() => {
    cleanup();
    setLang("en");
  });

  it("renders items in order inside the single log container with inline tool-call cards", () => {
    render(
      renderList([
        user("hello"),
        assistantText("**answer**"),
        {
          id: "tc-1",
          kind: "tool_call",
          run_id: "run-1",
          tool_call_id: "call-1",
          tool_name: "aigate_keys",
          operation: "POST /admin/keys",
          arguments: { name: "demo" },
          result: { token: "[REDACTED]" },
          status: "completed",
          approval: { card: makeCard() },
          files: [
            {
              operation: "export_usage",
              method: "GET",
              path: "/admin/usage/export",
              query: "format=csv",
            },
          ],
        },
        { id: "err-1", kind: "error", run_id: "run-1", code: "rate_limited" },
        { id: "stop-1", kind: "stopped", run_id: "run-1" },
      ]),
    );
    const log = screen.getByRole("log");
    expect(log.getAttribute("aria-live")).toBe("polite");
    expect(log.getAttribute("aria-busy")).toBe("true");

    const hello = within(log).getByText("hello");
    const answer = within(log).getByText("answer");
    const toolCall = within(log).getByTestId("tool-call-call-1");
    const approval = within(log).getByTestId("approval-card-appr-1");
    const fileCard = within(log).getByTestId("file-card");
    const errorText = within(log).getByText("Rate limited");
    const stopped = within(log).getByText("Stopped");

    expect(toolCall.contains(approval)).toBe(true);
    expect(toolCall.contains(fileCard)).toBe(true);
    expect(approval.compareDocumentPosition(fileCard) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    const ordered = [hello, answer, toolCall, errorText, stopped];
    for (let i = 0; i < ordered.length - 1; i += 1) {
      expect(
        ordered[i].compareDocumentPosition(ordered[i + 1]) & Node.DOCUMENT_POSITION_FOLLOWING,
        "expected element " + i + " before element " + (i + 1),
      ).toBeTruthy();
    }

    const fileCards = Array.from(document.querySelectorAll('[data-testid="file-card"]'));
    expect(fileCards).toHaveLength(1);
    expect(fileCards.every((el) => log.contains(el))).toBe(true);
    expect(document.querySelectorAll('[data-testid="secret-once-card"]')).toHaveLength(0);
  });

  it("renders user and assistant bubbles through ChatMessage with markdown via AssistantMarkdown", () => {
    render(renderList([user("hello"), assistantText("**answer**")]));
    const userBubble = document.querySelector('[data-chat-message="user"]');
    expect(userBubble?.textContent).toContain("hello");
    const assistantBubble = document.querySelector('[data-chat-message="assistant"]');
    expect(assistantBubble?.innerHTML).toContain("<strong>answer</strong>");
    expect(document.querySelector(".assistant-msg-user")).toBeTruthy();
    expect(document.querySelector(".assistant-msg-assistant")).toBeTruthy();
  });

  it("passes bubble content via message and assistant markdown via a custom slot", () => {
    render(renderList([user("hello"), assistantText("**answer**")]));
    const userBubble = document.querySelector('[data-chat-message="user"]');
    const assistantBubble = document.querySelector('[data-chat-message="assistant"]');
    expect(userBubble?.getAttribute("role")).toBeNull();
    expect(userBubble?.getAttribute("id")).toBeNull();
    expect(assistantBubble?.getAttribute("role")).toBeNull();
    expect(assistantBubble?.getAttribute("id")).toBeNull();
    expect(assistantBubble?.getAttribute("data-content-types")).toBe("custom");
    expect(assistantBubble?.querySelector('[slot="custom-0"]')?.innerHTML).toContain("<strong>answer</strong>");
  });

  it("keeps existing bubble DOM nodes stable when a new item is appended", () => {
    const first = assistantText("first");
    const { rerender } = render(renderList([first]));
    const node = screen.getByText("first");
    rerender(renderList([first, assistantText("second", { id: "text-2" })]));
    expect(screen.getByText("first")).toBe(node);
  });

  it("renders tool status with TDesign Tag and secret card with TDesign Alert", () => {
    render(
      renderList(
        [
          {
            id: "tc-1",
            kind: "tool_call",
            run_id: "run-1",
            tool_call_id: "call-1",
            tool_name: "aigate_keys",
            operation: "POST /admin/keys",
            arguments: {},
            result: { ok: true },
            status: "completed",
          },
        ],
        {
          secrets: [
            { key: "run-1:call-1", runId: "run-1", toolCallId: "call-1", values: { token: "sk-ag-SECRET" } },
          ],
        },
      ),
    );
    const toolCall = screen.getByTestId("tool-call-call-1");
    expect(within(toolCall).getByText("Completed")).toBeTruthy();
    expect(document.querySelector(".t-tag")).toBeTruthy();
    expect(document.querySelector('[data-testid="secret-once-card"] .t-alert')).toBeTruthy();
  });

  it("renders error item with TDesign Alert", () => {
    render(renderList([{ id: "err-1", kind: "error", run_id: "run-1", code: "rate_limited" }]));
    expect(document.querySelector(".t-alert")).toBeTruthy();
  });

  it("follows streaming output only while the user is near the bottom", () => {
    const { rerender } = render(renderList([assistantText("a")]));
    const log = screen.getByRole("log");
    const metrics = stubScrollMetrics(log);

    rerender(renderList([assistantText("a".repeat(20))]));
    expect(metrics.scrollTop).toBe(500);

    metrics.scrollHeight = 600;
    metrics.scrollTop = 20;
    fireEvent.scroll(log);
    metrics.scrollHeight = 700;
    rerender(renderList([assistantText("a".repeat(30))]));
    expect(metrics.scrollTop).toBe(20);

    metrics.scrollTop = 490;
    fireEvent.scroll(log);
    metrics.scrollHeight = 800;
    rerender(renderList([assistantText("a".repeat(40))]));
    expect(metrics.scrollTop).toBe(800);
  });

  it("starts a newly selected conversation at the latest message", () => {
    const { rerender } = render(renderList([assistantText("a")]));
    const log = screen.getByRole("log");
    const metrics = stubScrollMetrics(log);

    metrics.scrollTop = 20;
    fireEvent.scroll(log);
    metrics.scrollHeight = 900;
    rerender(renderList([assistantText("a")], { threadKey: "s2" }));
    expect(metrics.scrollTop).toBe(900);
  });

  it("offers a jump-to-latest control when the user scrolls up", () => {
    render(renderList([assistantText("a")]));
    const log = screen.getByRole("log");
    const metrics = stubScrollMetrics(log);

    metrics.scrollTop = 20;
    fireEvent.scroll(log);
    const jump = screen.getByRole("button", { name: "Jump to latest" });
    fireEvent.click(jump);
    expect(metrics.scrollTop).toBe(500);
    expect(screen.queryByRole("button", { name: "Jump to latest" })).toBeNull();
  });

  it("scrolls to the bottom again when ResizeObserver reports a taller container", () => {
    const original = globalThis.ResizeObserver;
    globalThis.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
    try {
      render(renderList([assistantText("a")]));
      const log = screen.getByRole("log");
      const metrics = stubScrollMetrics(log);
      expect(FakeResizeObserver.instances.length).toBeGreaterThan(0);

      metrics.scrollHeight = 720;
      for (const observer of FakeResizeObserver.instances) observer.trigger();
      expect(metrics.scrollTop).toBe(720);

      metrics.scrollTop = 10;
      fireEvent.scroll(log);
      metrics.scrollHeight = 900;
      for (const observer of FakeResizeObserver.instances) observer.trigger();
      expect(metrics.scrollTop).toBe(10);
    } finally {
      globalThis.ResizeObserver = original;
      FakeResizeObserver.instances = [];
    }
  });

  it("places the optimistic user bubble before the optimistic run items", () => {
    render(renderList([assistantText("answer", { run_id: "run-1" })], { optimisticUser: "hi", optimisticRunId: "run-1" }));
    const log = screen.getByRole("log");
    const hi = within(log).getByText("hi");
    const answer = within(log).getByText("answer");
    expect(hi.compareDocumentPosition(answer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("renders one-time secrets inside their tool-call block and can close them", () => {
    const onCloseSecret = vi.fn();
    const item: TimelineItem = {
      id: "tc-1",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      result: { token: "[REDACTED]", prefix: "sk-ag-" },
      status: "completed",
    };
    render(
      renderList([item], {
        secrets: [
          { key: "run-1:call-1", runId: "run-1", toolCallId: "call-1", values: { token: "sk-ag-ONCESECRET" } },
        ],
        onCloseSecret,
      }),
    );
    const toolCall = screen.getByTestId("tool-call-call-1");
    const card = within(toolCall).getByTestId("secret-once-card");
    expect(card.textContent).toContain("sk-ag-ONCESECRET");
    expect(within(toolCall).queryByText(/The plaintext can no longer be shown/)).toBeNull();
    fireEvent.click(within(card).getByRole("button", { name: "Close and hide" }));
    expect(onCloseSecret).toHaveBeenCalledWith("run-1:call-1");
    cleanup();

    render(
      renderList([item], {
        secrets: [{ key: "run-1:", runId: "run-1", values: { token: "sk-ag-LEGACY" } }],
      }),
    );
    expect(within(screen.getByTestId("tool-call-call-1")).getByTestId("secret-once-card").textContent).toContain(
      "sk-ag-LEGACY",
    );
  });

  it("suppresses the lost-secret hint after closing a secret that has no toolCallId", () => {
    const onCloseSecret = vi.fn();
    const item: TimelineItem = {
      id: "tc-1",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      result: { token: "[REDACTED]", prefix: "sk-ag-" },
      status: "completed",
    };
    const legacySecret = { key: "run-1:", runId: "run-1", values: { token: "sk-ag-LEGACY" } };
    const lostHint = "The plaintext can no longer be shown. Reissue it if it was lost.";
    const { rerender } = render(renderList([item], { secrets: [legacySecret], onCloseSecret }));
    const card = within(screen.getByTestId("tool-call-call-1")).getByTestId("secret-once-card");
    expect(card.textContent).toContain("sk-ag-LEGACY");
    fireEvent.click(within(card).getByRole("button", { name: "Close and hide" }));
    expect(onCloseSecret).toHaveBeenCalledWith("run-1:");

    rerender(renderList([item], { secrets: [legacySecret], dismissedSecretKeys: new Set(["run-1:"]) }));
    expect(screen.queryByTestId("secret-once-card")).toBeNull();
    expect(screen.queryByText(lostHint)).toBeNull();

    rerender(renderList([item], { secrets: [], dismissedSecretKeys: new Set(["run-1:"]) }));
    expect(screen.queryByText(lostHint)).toBeNull();
  });

  it("shows the lost-secret hint only when no secret card is present and the key is not dismissed", () => {
    const item: TimelineItem = {
      id: "tc-1",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "aigate_keys",
      operation: "PUT /admin/settings",
      result: { smtp_password: "[REDACTED]" },
      status: "completed",
    };
    render(renderList([item], { secrets: [], dismissedSecretKeys: new Set() }));
    const toolCall = screen.getByTestId("tool-call-call-1");
    expect(
      within(toolCall).getByText("The plaintext can no longer be shown. Reissue it if it was lost."),
    ).toBeTruthy();
    cleanup();

    render(renderList([item], { secrets: [], dismissedSecretKeys: new Set(["run-1:call-1"]) }));
    expect(screen.queryByText("The plaintext can no longer be shown. Reissue it if it was lost.")).toBeNull();
    cleanup();

    render(
      renderList(
        [
          { ...item, id: "tc-1", tool_call_id: "call-1" },
          { ...item, id: "tc-2", tool_call_id: "call-2" },
        ],
        {
          secrets: [
            { key: "run-1:call-2", runId: "run-1", toolCallId: "call-2", values: { token: "sk-ag-ONCE" } },
          ],
          dismissedSecretKeys: new Set(["run-1:call-1"]),
        },
      ),
    );
    const first = screen.getByTestId("tool-call-call-1");
    expect(within(first).queryByTestId("secret-once-card")).toBeNull();
    expect(within(first).queryByText("The plaintext can no longer be shown. Reissue it if it was lost.")).toBeNull();
    const second = screen.getByTestId("tool-call-call-2");
    expect(within(second).getByTestId("secret-once-card").textContent).toContain("sk-ag-ONCE");
    expect(within(second).queryByText("The plaintext can no longer be shown. Reissue it if it was lost.")).toBeNull();
  });

  it("renders error codes with retry and running/reconnecting/stopped indicators", () => {
    const onRetryLast = vi.fn();
    render(
      renderList([{ id: "err-1", kind: "error", run_id: "run-1", code: "rate_limited" }], { onRetryLast }),
    );
    expect(screen.getByText("Rate limited")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry last message" }));
    expect(onRetryLast).toHaveBeenCalledTimes(1);
    cleanup();

    const { rerender } = render(renderList([user("hello")], { running: true }));
    expect(screen.getByText("Running")).toBeTruthy();
    rerender(renderList([user("hello")], { running: true, reconnectAttempt: 2 }));
    expect(screen.getByText(/Reconnecting.*attempt 2/)).toBeTruthy();
    expect(screen.queryByText("Running")).toBeNull();
    cleanup();

    render(renderList([user("hello")], { stopped: true }));
    expect(screen.getByText("Stopped")).toBeTruthy();
    cleanup();

    render(renderList([user("hello"), { id: "stop-1", kind: "stopped", run_id: "run-1" }], { stopped: true }));
    expect(screen.getAllByText("Stopped")).toHaveLength(1);
  });

  it("offers sample prompts in an empty conversation and hides the empty state while running", () => {
    const picked: string[] = [];
    render(
      renderList([], {
        samples: ["Show disabled models"],
        onPickSample: (text) => picked.push(text),
      }),
    );
    expect(screen.getByText("No messages yet")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Show disabled models" }));
    expect(picked).toEqual(["Show disabled models"]);
    cleanup();

    render(renderList([], { running: true }));
    expect(screen.queryByText("No messages yet")).toBeNull();
    expect(screen.getByText("Running")).toBeTruthy();
  });
});