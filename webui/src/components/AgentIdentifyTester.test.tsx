// 本环境 NODE_ENV=production 会加载 React 生产构建，@testing-library/react 的 act 不可用。
const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

import "@testing-library/jest-dom/vitest";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AgentIdentifyRule, AgentIdentifyTestResponse } from "@/api/types";
import { ToastProvider } from "@/components/ui/Toast";
import { setLang } from "@/i18n";
import { zhCN } from "@/i18n/zh-CN";
import { api } from "@/lib/api";
import { changeInput } from "@/test/tdesign";

import { AgentIdentifyTester } from "./AgentIdentifyTester";

vi.mock("@/lib/api", () => ({ api: vi.fn() }));

const draftRules: AgentIdentifyRule[] = [
  { source: "system_prompt", pattern: "^You are a personal assistant running inside OpenClaw", name: "openclaw" },
  { source: "header", header: "User-Agent", pattern: "^([^/;(\\s]+)" },
];

const matchedResponse: AgentIdentifyTestResponse = {
  matched: true,
  agent: "openclaw",
  matched_rule_index: 0,
  rule_count: 2,
  source: "system_prompt",
  header: "",
  pattern: "^You are a personal assistant running inside OpenClaw",
  icon: "builtin:pi",
};

function renderTester(rules: AgentIdentifyRule[] = draftRules) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <AgentIdentifyTester draftRules={rules} />
      </ToastProvider>
    </QueryClientProvider>,
  );
}

describe("AgentIdentifyTester", () => {
  afterAll(() => {
    process.env.NODE_ENV = ORIGINAL_NODE_ENV;
  });

  afterEach(() => {
    cleanup();
  });

  beforeEach(() => {
    setLang("zh-CN");
    vi.mocked(api).mockReset();
  });

  it("sends parsed headers, system_prompt and draftRules by default", async () => {
    vi.mocked(api).mockResolvedValueOnce(matchedResponse);
    renderTester();

    expect(screen.getByRole("checkbox", { name: zhCN["agentIdentify.useDraftRules"] })).toBeChecked();
    await changeInput(
      screen.getByTestId("agent-identify-test-headers"),
      "User-Agent: curl/8.0\nX-Target: http://example.com:8080/x",
    );
    await changeInput(
      screen.getByTestId("agent-identify-test-prompt"),
      "You are a personal assistant running inside OpenClaw v1",
    );
    fireEvent.click(screen.getByTestId("agent-identify-test-run"));

    expect(await screen.findByTestId("agent-identify-test-agent")).toHaveTextContent("openclaw");
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
    const [path, init] = vi.mocked(api).mock.calls[0];
    expect(path).toBe("/admin/settings/agent-identify-test");
    expect(init?.method).toBe("POST");
    expect(JSON.parse(String(init?.body))).toEqual({
      headers: { "User-Agent": "curl/8.0", "X-Target": "http://example.com:8080/x" },
      system_prompt: "You are a personal assistant running inside OpenClaw v1",
      rules: draftRules,
    });
  });

  it("omits rules key completely when useDraft switch is off", async () => {
    vi.mocked(api).mockResolvedValueOnce(matchedResponse);
    renderTester();

    const toggle = screen.getByRole("checkbox", { name: zhCN["agentIdentify.useDraftRules"] });
    fireEvent.click(toggle);
    expect(toggle).not.toBeChecked();
    await changeInput(screen.getByTestId("agent-identify-test-headers"), "User-Agent: x");
    fireEvent.click(screen.getByTestId("agent-identify-test-run"));

    await screen.findByTestId("agent-identify-test-agent");
    const body = JSON.parse(String(vi.mocked(api).mock.calls[0][1]?.body)) as Record<string, unknown>;
    expect("rules" in body).toBe(false);
    expect(body).toEqual({ headers: { "User-Agent": "x" }, system_prompt: "" });
  });

  it("renders matched result with icon, agent name, rule info and source label", async () => {
    vi.mocked(api)
      .mockResolvedValueOnce(matchedResponse)
      .mockResolvedValueOnce({
        ...matchedResponse,
        agent: "codex",
        matched_rule_index: 2,
        rule_count: 11,
        source: "header",
        header: "User-Agent",
        icon: "",
      });
    renderTester();

    fireEvent.click(screen.getByTestId("agent-identify-test-run"));

    expect(await screen.findByText(zhCN["agentIdentify.matched"])).toBeInTheDocument();
    expect(screen.getByTestId("agent-identify-test-agent")).toHaveTextContent("openclaw");
    const resultBox = screen.getByTestId("agent-identify-test-result");
    expect(resultBox.querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon")).toBe("pi");
    expect(screen.getByTestId("agent-identify-test-rule-info").textContent).toContain("命中第 1 条规则（共 2 条）");
    expect(screen.getByTestId("agent-identify-test-rule-info").textContent).toContain(zhCN["agentIdentify.promptSourceLabel"]);

    fireEvent.click(screen.getByTestId("agent-identify-test-run"));
    await screen.findByText("codex");
    expect(screen.getByTestId("agent-identify-test-rule-info").textContent).toContain("命中第 3 条规则（共 11 条）");
    expect(screen.getByTestId("agent-identify-test-rule-info").textContent).toContain(zhCN["agentIdentify.headerSourceLabel"]);
    expect(screen.getByTestId("agent-identify-test-result").querySelector("[data-brand-icon]")?.getAttribute("data-brand-icon")).toBe("codex");
  });

  it("renders not-matched message when result.matched is false", async () => {
    vi.mocked(api).mockResolvedValueOnce({
      ...matchedResponse,
      matched: false,
      agent: "",
      matched_rule_index: -1,
      source: "",
      pattern: "",
      icon: "",
    });
    renderTester();

    fireEvent.click(screen.getByTestId("agent-identify-test-run"));

    expect(await screen.findByTestId("agent-identify-test-not-matched")).toHaveTextContent(zhCN["agentIdentify.notMatched"]);
    expect(screen.queryByTestId("agent-identify-test-agent")).toBeNull();
    expect(screen.queryByTestId("agent-identify-test-error")).toBeNull();
  });

  it("shows 1-based line error without calling api when header input is malformed", async () => {
    renderTester();

    await changeInput(screen.getByTestId("agent-identify-test-headers"), "User-Agent: ok\n\nBadHeaderLine");
    fireEvent.click(screen.getByTestId("agent-identify-test-run"));

    expect(await screen.findByTestId("agent-identify-test-error")).toHaveTextContent(
      "第 3 行不是有效的 Key: Value 格式",
    );
    expect(vi.mocked(api)).not.toHaveBeenCalled();
  });

  it("shows api error message in error block and clears previous result on failure", async () => {
    vi.mocked(api)
      .mockResolvedValueOnce(matchedResponse)
      .mockRejectedValueOnce(new Error("rules[1].pattern is not a valid regular expression"));
    renderTester();

    fireEvent.click(screen.getByTestId("agent-identify-test-run"));
    await screen.findByTestId("agent-identify-test-agent");

    fireEvent.click(screen.getByTestId("agent-identify-test-run"));
    expect(await screen.findByTestId("agent-identify-test-error")).toHaveTextContent(
      "rules[1].pattern is not a valid regular expression",
    );
    expect(screen.queryByTestId("agent-identify-test-agent")).toBeNull();
  });
});
