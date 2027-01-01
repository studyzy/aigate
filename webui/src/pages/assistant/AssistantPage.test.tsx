const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});

const state = vi.hoisted(() => ({
  api: vi.fn(),
  downloadFile: vi.fn(),
}));

vi.mock("@/lib/api", () => ({
  api: state.api,
  downloadFile: state.downloadFile,
  UNAUTHORIZED_EVENT: "aigate:unauthorized",
}));

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLang } from "@/i18n";
import type {
  ApprovalCardData,
  AssistantConfig,
  AssistantRun,
  AssistantSession,
  AssistantSessionDetail,
  TimelineItem,
} from "@/lib/assistantApi";
import { UnauthorizedError } from "@/lib/errors";
import { changeInput, selectOptionIn } from "@/test/tdesign";

import { AssistantPage } from "./index";

function makeConfig(overrides: Partial<AssistantConfig> = {}): AssistantConfig {
  return {
    enabled: true,
    ready: true,
    service_model_id: 1,
    service_model_name: "chat-a",
    service_model_valid: true,
    reviewer_service_model_id: 0,
    reviewer_service_model_name: "chat-a",
    reviewer_service_model_valid: true,
    risk_threshold: 80,
    approval_timeout_seconds: 600,
    internal_key: {
      id: 3,
      name: "assistant-key",
      prefix: "sk-ag-abc",
      owner_id: 1,
      owner_username: "admin",
      owner_enabled: true,
      enabled: true,
      status: "ready",
      ready: true,
    },
    updated_by: 1,
    updated_by_username: "admin",
    updated_at: "2026-12-28T12:00:00Z",
    version: 1,
    ...overrides,
  };
}

function makeSession(id: string, overrides: Partial<AssistantSession> = {}): AssistantSession {
  return {
    id,
    title: "First conversation",
    mode: "manual",
    created_at: "2026-12-28T10:00:00Z",
    updated_at: "2026-12-28T10:00:00Z",
    ...overrides,
  };
}

function makeActiveRun(overrides: Partial<AssistantRun> = {}): AssistantRun {
  return {
    id: "run-1",
    session_id: "s1",
    mode_snapshot: "manual",
    status: "running",
    cancel_requested: false,
    started_at: "2026-12-28T10:00:00Z",
    last_event_seq: 0,
    ...overrides,
  };
}

function makeDetail(session: AssistantSession, overrides: Partial<AssistantSessionDetail> = {}): AssistantSessionDetail {
  return {
    session,
    messages: [],
    approvals: [],
    cards: [],
    timeline: [],
    ...overrides,
  };
}

function makeCard(overrides: Partial<ApprovalCardData> = {}): ApprovalCardData {
  return {
    approval_id: "appr-1",
    mode: "manual",
    operation: { id: "op-del", method: "DELETE", path: "/admin/users/{id}", label: "Delete user" },
    target: { resource_ids: { id: "42" } },
    changes: [],
    destructive: true,
    raw_arguments: { path: { id: 42 } },
    masked_field_count: 0,
    secret_fields: [],
    required_secret_fields: [],
    risk_level: "medium",
    risk_score: 50,
    risk_threshold: 80,
    expires_at: new Date(Date.now() + 3_600_000).toISOString(),
    timeout_seconds: 600,
    ...overrides,
  };
}

function timelineItem(overrides: Partial<TimelineItem> = {}): TimelineItem {
  return { id: "item-1", kind: "assistant_text", run_id: "run-1", ...overrides };
}

function sseFrame(payload: Record<string, unknown>, id?: number, type = String(payload.type)): string {
  const lines: string[] = [];
  if (id !== undefined) lines.push("id: " + id);
  lines.push("event: " + type);
  lines.push("data: " + JSON.stringify(payload));
  return lines.join("\n") + "\n\n";
}

function streamOf(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
}

interface StreamPlan {
  frames: string[];
  hold?: boolean;
  gate?: Promise<void>;
  finish?: boolean;
  push?: (frame: string) => void;
}

let configData: AssistantConfig;
let sessionsData: AssistantSession[];
let details: Record<string, AssistantSessionDetail>;
let streamQueue: StreamPlan[];
let failMessagesWith: Error | null;
let decisionGate: Promise<void> | null;
let cancelGate: Promise<void> | null;
let messagesGate: Promise<void> | null;
let persistUserMessageOnPost: boolean;
let nextSessionId: number;
let nextRunId: number;
let fetchMock: ReturnType<typeof vi.fn>;

function resetData() {
  configData = makeConfig();
  sessionsData = [makeSession("s1")];
  details = { s1: makeDetail(sessionsData[0]) };
  streamQueue = [];
  failMessagesWith = null;
  decisionGate = null;
  cancelGate = null;
  messagesGate = null;
  persistUserMessageOnPost = false;
  nextSessionId = 2;
  nextRunId = 1;
}

function clone<T>(value: T): T {
  return structuredClone(value);
}

beforeEach(() => {
  setLang("en");
  resetData();
  state.api.mockReset();
  state.downloadFile.mockReset();
  state.downloadFile.mockResolvedValue(undefined);
  state.api.mockImplementation(async (path: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
    if (path === "/admin/assistant/config") return clone(configData);
    if (path.startsWith("/admin/assistant/sessions?")) {
      const query = new URLSearchParams(path.split("?")[1] ?? "");
      const page = Number(query.get("page") ?? "1");
      const pageSize = Number(query.get("page_size") ?? "50");
      const start = (page - 1) * pageSize;
      return {
        sessions: clone(sessionsData.slice(start, start + pageSize)),
        total: sessionsData.length,
        page,
        page_size: pageSize,
      };
    }
    if (path === "/admin/assistant/sessions" && method === "POST") {
      const id = "s" + nextSessionId++;
      const session = makeSession(id, {
        title: typeof body?.title === "string" ? body.title : "",
        mode: typeof body?.mode === "string" ? (body.mode as AssistantSession["mode"]) : "manual",
        updated_at: new Date().toISOString(),
      });
      sessionsData.push(session);
      details[id] = makeDetail(session);
      return clone(session);
    }
    const sessionMatch = /^\/admin\/assistant\/sessions\/([^/]+)$/.exec(path);
    if (sessionMatch) {
      const id = sessionMatch[1];
      if (method === "GET") return clone(details[id]);
      if (method === "PUT") {
        if (!details[id]) throw new Error("not found");
        const session = { ...details[id].session };
        if (typeof body?.title === "string") session.title = body.title;
        if (typeof body?.mode === "string") session.mode = body.mode as AssistantSession["mode"];
        session.updated_at = new Date().toISOString();
        details[id] = { ...details[id], session };
        sessionsData = sessionsData.map((item) => (item.id === id ? session : item));
        return clone(session);
      }
      if (method === "DELETE") {
        delete details[id];
        sessionsData = sessionsData.filter((item) => item.id !== id);
        return { ok: true };
      }
    }
    if (/^\/admin\/assistant\/sessions\/[^/]+\/messages$/.test(path) && method === "POST") {
      if (messagesGate) await messagesGate;
      if (failMessagesWith) throw failMessagesWith;
      const id = path.split("/")[4];
      const runId = "run-" + nextRunId++;
      if (details[id]) {
        const content = typeof body?.content === "string" ? body.content : "";
        const messages =
          persistUserMessageOnPost && content
            ? [...details[id].messages, { role: "user", content }]
            : details[id].messages;
        const timeline =
          persistUserMessageOnPost && content
            ? [
                ...details[id].timeline,
                timelineItem({
                  id: "msg:" + (details[id].timeline.length + 1) + ":0:user",
                  kind: "user_message",
                  run_id: runId,
                  content,
                }),
              ]
            : details[id].timeline;
        details[id] = {
          ...details[id],
          messages,
          timeline,
          active_run: makeActiveRun({
            id: runId,
            session_id: id,
            mode_snapshot: details[id].session.mode,
            started_at: new Date().toISOString(),
            last_event_seq: 0,
          }),
        };
      }
      return { run_id: runId, mode: details[id]?.session.mode ?? "manual" };
    }
    if (/^\/admin\/assistant\/approvals\/[^/]+\/decision$/.test(path) && method === "POST") {
      if (decisionGate) await decisionGate;
      const id = path.split("/")[4];
      const now = new Date().toISOString();
      return {
        id,
        session_id: "s1",
        run_id: "run-1",
        tool_call_id: "tc-1",
        tool_name: "aigate_users",
        operation: "DELETE /admin/users/{id}",
        mode_snapshot: "manual",
        status: body?.approve ? "approved" : "denied",
        risk_score: 50,
        risk_level: "medium",
        reason: typeof body?.reason === "string" ? body.reason : "",
        decided_by: "admin:1",
        http_status: 0,
        created_at: now,
        decided_at: now,
        expires_at: new Date(Date.now() + 3_600_000).toISOString(),
      };
    }
    if (/^\/admin\/assistant\/sessions\/[^/]+\/cancel$/.test(path) && method === "POST") {
      if (cancelGate) await cancelGate;
      return { ok: true };
    }
    return {};
  });

  fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const match = /^\/admin\/assistant\/sessions\/([^/]+)\/stream/.exec(url);
    if (!match) {
      return { ok: false, status: 404, statusText: "Not Found", json: async () => ({}) } as Response;
    }
    const plan = streamQueue.shift();
    if (!plan) {
      return {
        ok: false,
        status: 409,
        statusText: "Conflict",
        json: async () => ({ error: { message: "assistant session has no active run" } }),
      } as Response;
    }
    if (plan.gate) await plan.gate;
    void init;
    if (plan.finish || plan.frames.some((frame) => frame.includes('"type":"done"'))) {
      const id = match[1];
      if (details[id]?.active_run) {
        details[id] = { ...details[id], active_run: undefined };
      }
    }
    if (plan.hold) {
      const encoder = new TextEncoder();
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          for (const frame of plan.frames) controller.enqueue(encoder.encode(frame));
          plan.push = (frame: string) => controller.enqueue(encoder.encode(frame));
        },
      });
      return {
        ok: true,
        status: 200,
        body: stream,
        json: async () => ({}),
      } as Response;
    }
    return {
      ok: true,
      status: 200,
      statusText: "OK",
      body: streamOf(plan.frames),
      json: async () => ({}),
    } as Response;
  });
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  setLang("en");
});

afterAll(() => {
  process.env.NODE_ENV = ORIGINAL_NODE_ENV;
});

function renderPage(props: { embedded?: boolean; compact?: boolean } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <AssistantPage {...props} />
    </QueryClientProvider>,
  );
}

function apiCall(path: string, method = "GET") {
  return state.api.mock.calls.find(
    ([calledPath, init]) => calledPath === path && ((init as RequestInit | undefined)?.method ?? "GET") === method,
  );
}

function sessionGetCount() {
  return state.api.mock.calls.filter(
    ([path, init]) =>
      path === "/admin/assistant/sessions/s1" && ((init as RequestInit | undefined)?.method ?? "GET") === "GET",
  ).length;
}

async function waitForTextarea() {
  return (await screen.findByPlaceholderText("Never paste keys or passwords")) as HTMLTextAreaElement;
}

function approvalModeInput(): HTMLInputElement {
  return screen.getByLabelText("Approval mode") as HTMLInputElement;
}

async function selectApprovalMode(mode: "Manual confirmation" | "Automatic review" | "Fully automatic") {
  await selectOptionIn(approvalModeInput(), mode);
}

async function waitForReadyPage() {
  await screen.findByText("chat-a (#1)");
  await waitFor(() => {
    expect(approvalModeInput().disabled).toBe(false);
  });
}

describe("AssistantPage", () => {
  it("shows the setup guide, empty state, sample questions and notes, and fills a sample draft", async () => {
    configData = makeConfig({
      enabled: false,
      ready: false,
      ready_reason: "assistant is disabled",
      service_model_id: 0,
      service_model_name: undefined,
      service_model_valid: false,
    });
    sessionsData = [];
    details = {};
    renderPage();
    expect(await screen.findByText("Set up the Admin Assistant")).toBeTruthy();
    expect(screen.getByText("Create or enable a model service in chat mode.")).toBeTruthy();
    expect(screen.getByText("Choose the assistant model and reviewer model in settings.")).toBeTruthy();
    expect(screen.getByText("Enable the assistant; a dedicated API key is created under your account.")).toBeTruthy();
    expect(screen.getByText("Start a conversation and confirm structured approvals.")).toBeTruthy();
    expect(await screen.findByText("No conversations yet")).toBeTruthy();
    expect(screen.getByText("What it can do")).toBeTruthy();
    expect(screen.getByText("Boundaries")).toBeTruthy();
    expect(screen.getByText("Data notes")).toBeTruthy();
    const sample = "List the model services that are currently disabled.";
    fireEvent.click(screen.getByRole("button", { name: sample }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions", "POST")).toBeTruthy());
    const textarea = await waitForTextarea();
    await waitFor(() => expect(textarea.value).toBe(sample));
    expect(screen.getByText("The assistant is disabled; enable it in settings first.")).toBeTruthy();
  });

  it("renders session mode badge with TDesign Tag", async () => {
    renderPage();
    await screen.findByText("First conversation");
    const row = screen.getByText("First conversation").closest("li")!;
    expect(row.querySelector(".t-tag")).toBeTruthy();
    expect(row.querySelector("button.t-button")).toBeTruthy();
  });

  it("creates, renames and deletes sessions", async () => {
    renderPage();
    expect(await screen.findByText("First conversation")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions", "POST")).toBeTruthy());
    expect(await screen.findByText("Untitled conversation")).toBeTruthy();

    const renameButtons = screen.getAllByRole("button", { name: "Rename" });
    fireEvent.click(renameButtons[0]);
    const input = screen.getByLabelText("Rename");
    await changeInput(input, "Renamed conversation");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s2", "PUT")).toBeTruthy());
    const putInit = apiCall("/admin/assistant/sessions/s2", "PUT")?.[1] as RequestInit;
    expect(JSON.parse(String(putInit.body))).toEqual({ title: "Renamed conversation" });
    expect(await screen.findByText("Renamed conversation")).toBeTruthy();

    const deleteButtons = screen.getAllByRole("button", { name: "Delete" });
    fireEvent.click(deleteButtons[0]);
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this conversation?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s2", "DELETE")).toBeTruthy());
  });

  it("deletes the last session back to the empty state", async () => {
    renderPage();
    expect(await screen.findByText("First conversation")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete this conversation?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1", "DELETE")).toBeTruthy());
    expect(await screen.findByText("No conversations yet")).toBeTruthy();
  });

  it("disables send while a run is active and shows the stop button", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    renderPage();
    expect(await screen.findByRole("button", { name: "Stop" })).toBeTruthy();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "hello");
    const send = screen.getByRole("button", { name: "Send" }) as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    await waitFor(() => expect(fetchMock.mock.calls.some(([url]) => String(url).includes("/stream"))).toBe(true));
    expect(screen.getAllByText(/Running/).length).toBeGreaterThan(0);
  });

  it("uses ChatSender for the composer", async () => {
    renderPage();
    await waitForReadyPage();
    expect(document.querySelector("[data-chat-sender]")).toBeTruthy();
  });

  it("sends on Enter in the composer", async () => {
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "hello enter");
    fireEvent.keyDown(textarea, { key: "Enter", code: "Enter" });
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy());
  });

  it("does not stop the active run on Enter and keeps the draft", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = { s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }) };
    renderPage();
    await screen.findByRole("button", { name: "Stop" });
    const textarea = await waitForTextarea();
    await changeInput(textarea, "keep draft");
    fireEvent.keyDown(textarea, { key: "Enter", code: "Enter" });
    expect(apiCall("/admin/assistant/sessions/s1/cancel", "POST")).toBeUndefined();
    expect(textarea.value).toBe("keep draft");
  });

  it("keeps drafts per session and clears the draft after a successful send", async () => {
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "draft one");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy());
    await waitFor(() => expect(textarea.value).toBe(""));
  });

  it("renders banners with TDesign Alert", async () => {
    renderPage();
    await waitForReadyPage();
    await selectApprovalMode("Fully automatic");
    const dialog = await screen.findByRole("alertdialog", { name: "Switch to fully automatic?" });
    await act(async () => {
      fireEvent.click(within(dialog).getByRole("button", { name: "Switch to fully automatic" }));
    });
    await waitFor(() => expect(document.querySelector(".t-alert")).toBeTruthy());
  });

  it("renders pending badge with TDesign Tag", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = { s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }) };
    const card = makeCard();
    streamQueue = [
      { frames: [sseFrame({ id: 1, type: "approval_required", run_id: "run-1", payload: card })], hold: true },
    ];
    renderPage();
    expect(await screen.findByTestId("pending-badge")).toBeTruthy();
    expect(document.querySelector('[data-testid="pending-badge"] .t-tag')).toBeTruthy();
  });

  it("does not block Enter on the approval mode select when the draft is empty", async () => {
    renderPage();
    await waitForReadyPage();
    expect(fireEvent.keyDown(approvalModeInput(), { key: "Enter", code: "Enter" })).toBe(true);
  });

  it("does not block Enter on the Stop button while a run is active", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = { s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }) };
    renderPage();
    const stop = await screen.findByRole("button", { name: "Stop" });
    expect(fireEvent.keyDown(stop, { key: "Enter", code: "Enter" })).toBe(true);
  });

  it("ignores IME composing Enter (keyCode 229) and Shift+Enter", async () => {
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "ime");
    fireEvent.keyDown(textarea, { key: "Enter", code: "Enter", keyCode: 229, which: 229 });
    fireEvent.keyDown(textarea, { key: "Enter", code: "Enter", shiftKey: true });
    expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeUndefined();
  });

  it("stops an active run while preserving the generated text and marking it stopped", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    streamQueue = [
      {
        frames: [sseFrame({ id: 1, type: "message_delta", run_id: "run-1", payload: { content: "partial answer" } })],
        hold: true,
      },
    ];
    renderPage();
    expect(await screen.findByText("partial answer")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/cancel", "POST")).toBeTruthy());
    expect(await screen.findByText("Stopped")).toBeTruthy();
    expect(screen.getByText("partial answer")).toBeTruthy();
  });

  it("confirms switching to full auto and shows persistent banners", async () => {
    renderPage();
    await waitForReadyPage();
    await selectApprovalMode("Fully automatic");
    const dialog = await screen.findByRole("alertdialog", { name: "Switch to fully automatic?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(apiCall("/admin/assistant/sessions/s1", "PUT")).toBeUndefined();

    await selectApprovalMode("Fully automatic");
    const confirmDialog = await screen.findByRole("alertdialog", { name: "Switch to fully automatic?" });
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "Switch to fully automatic" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1", "PUT")).toBeTruthy());
    const putInit = apiCall("/admin/assistant/sessions/s1", "PUT")?.[1] as RequestInit;
    expect(JSON.parse(String(putInit.body))).toEqual({ mode: "full_auto" });
    expect(await screen.findByText(/Fully automatic mode is on/)).toBeTruthy();

    await selectApprovalMode("Automatic review");
    await waitFor(() =>
      expect(
        state.api.mock.calls.filter(([, init]) => (init as RequestInit | undefined)?.method === "PUT").length,
      ).toBe(2),
    );
    expect(await screen.findByText(/Automatic review is on/)).toBeTruthy();
  });

  it("warns that a mode change during an active run takes effect on the next message", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    renderPage();
    expect(await screen.findByRole("button", { name: "Stop" })).toBeTruthy();
    await selectApprovalMode("Automatic review");
    const notice = await screen.findByText(/This reply still uses "Manual confirmation"; the change takes effect on the next message\./);
    expect(notice).toBeTruthy();
  });

  it("renders a one-time secret in memory, hides it on close, and shows the reissue hint after refresh", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    const historyCall = timelineItem({
      id: "tc:run-1:tc-history",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "tc-history",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      arguments: {},
      result: { token: "[REDACTED]", prefix: "sk-ag-" },
      status: "completed",
    });
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun(),
        timeline: [historyCall],
      }),
    };
    streamQueue = [
      {
        frames: [
          sseFrame({ type: "secret_once", run_id: "run-1", payload: { values: { token: "sk-ag-ONCESECRET" } } }),
          sseFrame({ id: 2, type: "done", run_id: "run-1", payload: { status: "completed" } }),
        ],
        finish: true,
      },
    ];
    renderPage();
    const card = await screen.findByTestId("secret-once-card");
    expect(card.textContent).toContain("sk-ag-ONCESECRET");
    fireEvent.click(within(card).getByRole("button", { name: "Close and hide" }));
    await waitFor(() => expect(screen.queryByTestId("secret-once-card")).toBeNull());
    expect(screen.queryByText(/The plaintext can no longer be shown/)).toBeNull();
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      expect(localStorage.getItem(key ?? "") ?? "").not.toContain("sk-ag-ONCESECRET");
    }

    cleanup();
    const session = makeSession("s1", { active_run_id: undefined });
    sessionsData = [session];
    details = {
      s1: makeDetail(session, {
        timeline: [
          timelineItem({
            id: "tc:run-1:tc-1",
            kind: "tool_call",
            run_id: "run-1",
            tool_call_id: "tc-1",
            tool_name: "aigate_keys",
            operation: "POST /admin/keys",
            arguments: {},
            result: { token: "[REDACTED]", prefix: "sk-ag-" },
            status: "completed",
          }),
        ],
      }),
    };
    renderPage();
    expect(await screen.findByText(/The plaintext can no longer be shown\. Reissue it if it was lost\./)).toBeTruthy();
    expect(screen.queryByTestId("secret-once-card")).toBeNull();
  });

  it("downloads files from file_ready cards using path + query and operation-derived filename", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    streamQueue = [
      {
        frames: [
          sseFrame({
            id: 1,
            type: "file_ready",
            run_id: "run-1",
            payload: { operation: "export_usage", method: "GET", path: "/admin/usage/export", query: "format=csv" },
          }),
        ],
        hold: true,
      },
    ];
    renderPage();
    const card = await screen.findByTestId("file-card");
    expect(card.textContent).toContain("export_usage.csv");
    fireEvent.click(within(card).getByRole("button", { name: "Download" }));
    await waitFor(() =>
      expect(state.downloadFile).toHaveBeenCalledWith("/admin/usage/export?format=csv", "export_usage.csv"),
    );
  });

  it("renders assistant Markdown safely without remote images or javascript links", async () => {
    details = {
      s1: makeDetail(sessionsData[0], {
        timeline: [
          timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "hello" }),
          timelineItem({
            id: "msg:2:0:text",
            kind: "assistant_text",
            run_id: "run-1",
            content:
              "![remote image](https://evil.example/pic.png)\n[ok](https://example.com/path)\n[bad](javascript:alert(1))\n<img src=\"x\" onerror=\"alert(1)\">",
          }),
        ],
      }),
    };
    const { container } = renderPage();
    expect(await screen.findByText("hello")).toBeTruthy();
    await waitFor(() => expect(container.querySelectorAll("a").length).toBeGreaterThanOrEqual(2));
    expect(container.querySelector("img")).toBeNull();
    const links = Array.from(container.querySelectorAll("a"));
    const hrefs = links.map((link) => link.getAttribute("href"));
    expect(hrefs).toContain("https://evil.example/pic.png");
    expect(hrefs).toContain("https://example.com/path");
    expect(hrefs).not.toContain("javascript:alert(1)");
    expect(hrefs.every((href) => href?.startsWith("https://"))).toBe(true);
    for (const link of links) {
      expect(link.getAttribute("target")).toBe("_blank");
      expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    }
    expect(container.querySelector("[onerror]")).toBeNull();
  });

  it("maps a 401 on send to a login message and preserves the draft", async () => {
    failMessagesWith = new UnauthorizedError();
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "keep me");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    const alert = await screen.findByText("Your session has expired; sign in again.");
    expect(alert).toBeTruthy();
    expect(textarea.value).toBe("keep me");
  });

  it("reconnects the SSE stream after a drop and shows the reconnecting state", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    let releaseGate!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseGate = resolve;
    });
    streamQueue = [
      {
        frames: [
          sseFrame({ id: 1, type: "message_delta", run_id: "run-1", payload: { content: "hel" } }),
        ],
      },
      {
        frames: [
          sseFrame({ id: 2, type: "message_delta", run_id: "run-1", payload: { content: "lo" } }),
        ],
        hold: true,
        gate,
      },
    ];
    renderPage();
    expect(await screen.findByText("Reconnecting… (attempt 1)", undefined, { timeout: 3000 })).toBeTruthy();
    releaseGate();
    await waitFor(() => expect(screen.getByText("hello")).toBeTruthy(), { timeout: 3000 });
    await waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThanOrEqual(2));
    const streamCalls = fetchMock.mock.calls.filter(([url]) => String(url).includes("/stream"));
    expect(String(streamCalls[0][0])).toBe("/admin/assistant/sessions/s1/stream?after=0");
    expect(String(streamCalls[1][0])).toBe("/admin/assistant/sessions/s1/stream?after=1");
    const secondInit = streamCalls[1][1] as RequestInit;
    expect((secondInit.headers as Record<string, string>)["Last-Event-ID"]).toBe("1");
  });

  it("shows pending approval badges and document title, then a decision clears them and focuses the composer", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    const card = makeCard();
    streamQueue = [
      {
        frames: [sseFrame({ id: 1, type: "approval_required", run_id: "run-1", payload: card })],
        hold: true,
      },
    ];
    renderPage();
    expect(await screen.findByTestId("pending-badge")).toBeTruthy();
    expect(await screen.findByTestId("approval-card-appr-1")).toBeTruthy();
    await waitFor(() => expect(document.title).toBe("(1) Admin Assistant · AIGate Console"));
    expect(screen.getAllByText("1 pending").length).toBeGreaterThan(0);
    act(() => setLang("zh-CN"));
    await waitFor(() => expect(document.title).toBe("(1) 管理助手 · AIGate 控制台"));
    act(() => setLang("en"));
    await waitFor(() => expect(document.title).toBe("(1) Admin Assistant · AIGate Console"));

    fireEvent.click(screen.getByRole("button", { name: "Approve and run" }));
    await waitFor(() => expect(apiCall("/admin/assistant/approvals/appr-1/decision", "POST")).toBeTruthy());
    const init = apiCall("/admin/assistant/approvals/appr-1/decision", "POST")?.[1] as RequestInit;
    expect(JSON.parse(String(init.body))).toEqual({ approve: true });
    await waitFor(() => expect(screen.queryByTestId("pending-badge")).toBeNull());
    await waitFor(() => expect(document.title).toBe("Admin Assistant · AIGate Console"));
    expect(await screen.findByText("Approved; waiting for execution")).toBeTruthy();
    const textarea = await waitForTextarea();
    await waitFor(() => expect(document.activeElement).toBe(textarea));
  });

  it("only treats redacted secrets as lost when the operation mutates or the token field is token-like", async () => {
    details = {
      s1: makeDetail(sessionsData[0], {
        timeline: [
          timelineItem({ id: "msg:1:0:text", kind: "assistant_text", run_id: "run-1", content: "Loaded profile." }),
          timelineItem({
            id: "tc:run-1:tc-read",
            kind: "tool_call",
            run_id: "run-1",
            tool_call_id: "tc-read",
            tool_name: "aigate_users",
            operation: "GET /admin/users/1",
            arguments: {},
            result: { password: "[REDACTED]" },
            status: "completed",
          }),
        ],
      }),
    };
    renderPage();
    expect(await screen.findAllByText("Loaded profile.")).toBeTruthy();
    expect(screen.queryByText(/The plaintext can no longer be shown/)).toBeNull();
    cleanup();

    details = {
      s1: makeDetail(sessionsData[0], {
        timeline: [
          timelineItem({ id: "msg:1:0:text", kind: "assistant_text", run_id: "run-1", content: "Updated mail settings." }),
          timelineItem({
            id: "tc:run-1:tc-write",
            kind: "tool_call",
            run_id: "run-1",
            tool_call_id: "tc-write",
            tool_name: "aigate_settings",
            operation: "PUT /admin/settings",
            arguments: {},
            result: { smtp_password: "[REDACTED]" },
            status: "completed",
          }),
        ],
      }),
    };
    renderPage();
    expect(await screen.findAllByText("Updated mail settings.")).toBeTruthy();
    expect(await screen.findByText(/The plaintext can no longer be shown/)).toBeTruthy();
  });

  it("uses the selection fallback when the Clipboard API is unavailable and reports real failures", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    streamQueue = [
      {
        frames: [
          sseFrame({ type: "secret_once", run_id: "run-1", payload: { values: { token: "sk-ag-COPYTEST" } } }),
        ],
        hold: true,
      },
    ];
    const originalExec = document.execCommand;
    const execMock = vi.fn(() => true);
    Object.defineProperty(document, "execCommand", { configurable: true, value: execMock });
    const clipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    try {
      renderPage();
      const card = await screen.findByTestId("secret-once-card");
      fireEvent.click(within(card).getByRole("button", { name: "Copy" }));
      await waitFor(() => expect(within(card).getByRole("button", { name: "Copied" })).toBeTruthy());
      expect(execMock).toHaveBeenCalled();
      execMock.mockReturnValue(false);
      fireEvent.click(within(card).getByRole("button", { name: "Copied" }));
      expect(await within(card).findByText("Copy failed; select the value and copy it manually.")).toBeTruthy();
      expect(within(card).getByRole("button", { name: "Copy" })).toBeTruthy();
      expect(screen.getByText("sk-ag-COPYTEST")).toBeTruthy();
    } finally {
      if (clipboardDescriptor) {
        Object.defineProperty(navigator, "clipboard", clipboardDescriptor);
      } else {
        delete (navigator as { clipboard?: unknown }).clipboard;
      }
      Object.defineProperty(document, "execCommand", { configurable: true, value: originalExec });
    }
  });

  it("does not leak secret copy errors across sessions or runs", async () => {
    const s1 = makeSession("s1", { title: "Alpha secret", active_run_id: "run-1" });
    const s2 = makeSession("s2", { title: "Beta secret", active_run_id: "run-2" });
    sessionsData = [s1, s2];
    details = {
      s1: makeDetail(s1, { active_run: makeActiveRun({ id: "run-1", session_id: "s1" }), timeline: [] }),
      s2: makeDetail(s2, { active_run: makeActiveRun({ id: "run-2", session_id: "s2" }), timeline: [] }),
    };
    streamQueue = [
      {
        frames: [sseFrame({ type: "secret_once", run_id: "run-1", payload: { values: { token: "[REDACTED]" } } })],
        hold: true,
      },
      {
        frames: [sseFrame({ type: "secret_once", run_id: "run-2", payload: { values: { token: "[REDACTED]" } } })],
        hold: true,
      },
    ];
    const originalExec = document.execCommand;
    Object.defineProperty(document, "execCommand", { configurable: true, value: vi.fn(() => false) });
    const clipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    try {
      renderPage();
      const firstCard = await screen.findByTestId("secret-once-card");
      expect(firstCard.textContent).toContain("[REDACTED]");
      fireEvent.click(within(firstCard).getByRole("button", { name: "Copy" }));
      expect(
        await within(firstCard).findByText("Copy failed; select the value and copy it manually."),
      ).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: /Beta secret/ }));
      await waitFor(() =>
        expect(screen.getByTestId("secret-once-card").textContent).toContain("[REDACTED]"),
      );
      const secondCard = screen.getByTestId("secret-once-card");
      expect(
        within(secondCard).queryByText("Copy failed; select the value and copy it manually."),
      ).toBeNull();
      expect(within(secondCard).getByRole("button", { name: "Copy" })).toBeTruthy();
    } finally {
      if (clipboardDescriptor) {
        Object.defineProperty(navigator, "clipboard", clipboardDescriptor);
      } else {
        delete (navigator as { clipboard?: unknown }).clipboard;
      }
      Object.defineProperty(document, "execCommand", { configurable: true, value: originalExec });
    }
  });

  it("keeps an executed SSE approval when the delayed decision response says approved", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    const card = makeCard();
    let releaseDecision!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseDecision = resolve;
    });
    decisionGate = gate;
    const plan: StreamPlan = {
      frames: [sseFrame({ id: 1, type: "approval_required", run_id: "run-1", payload: card })],
      hold: true,
    };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByTestId("approval-card-appr-1")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Approve and run" }));
    await waitFor(() => expect(apiCall("/admin/assistant/approvals/appr-1/decision", "POST")).toBeTruthy());
    plan.push?.(
      sseFrame({
        id: 2,
        type: "approval_resolved",
        run_id: "run-1",
        payload: {
          approval_id: "appr-1",
          status: "executed",
          outcome: "executed",
          decided_by: "admin:1",
          risk_score: 50,
          risk_level: "medium",
          risk_threshold: 80,
          reason: "",
          expires_at: card.expires_at,
          executed: true,
          http_status: 200,
          executed_at: new Date().toISOString(),
        },
      }),
    );
    await waitFor(() => expect(screen.getAllByText(/Executed/).length).toBeGreaterThan(0));
    await act(async () => {
      releaseDecision();
      await gate;
    });
    await waitFor(() => expect(screen.queryByText("Approved; waiting for execution")).toBeNull());
    expect(screen.getAllByText(/Executed/).length).toBeGreaterThan(0);
  });

  it("renders server-provided previews and pending counts for all loaded sessions", async () => {
    sessionsData = [
      makeSession("s1", { last_message_preview: "first preview", pending_approval_count: 0 }),
      makeSession("s2", { last_message_preview: "second preview", pending_approval_count: 2 }),
    ];
    details = { s1: makeDetail(sessionsData[0]), s2: makeDetail(sessionsData[1]) };
    renderPage();
    expect(await screen.findByText("first preview")).toBeTruthy();
    expect(await screen.findByText("second preview")).toBeTruthy();
    expect(screen.getAllByText("2 pending").length).toBeGreaterThan(0);
  });

  it("loads older sessions with Load more without dropping loaded sessions", async () => {
    sessionsData = Array.from({ length: 51 }, (_, index) =>
      makeSession("s" + (index + 1), {
        title: "Conversation " + (index + 1),
        updated_at: "2026-12-28T10:" + String(index).padStart(2, "0") + ":00Z",
      }),
    );
    details = { s1: makeDetail(sessionsData[0]) };
    renderPage();
    expect(await screen.findByText("Conversation 1")).toBeTruthy();
    expect(screen.queryByText("Conversation 51")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await waitFor(() =>
      expect(state.api.mock.calls.some(([path]) => String(path).includes("page=2"))).toBe(true),
    );
    expect(await screen.findByText("Conversation 51")).toBeTruthy();
    expect(screen.getByText("Conversation 1")).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Load more" })).toBeNull());
  });

  it("keeps stream deltas that arrive while cancellation is in flight", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], { active_run: makeActiveRun(), timeline: [] }),
    };
    let releaseCancel!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseCancel = resolve;
    });
    cancelGate = gate;
    const plan: StreamPlan = {
      frames: [sseFrame({ id: 1, type: "message_delta", run_id: "run-1", payload: { content: "first" } })],
      hold: true,
    };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("first")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/cancel", "POST")).toBeTruthy());
    plan.push?.(sseFrame({ id: 2, type: "message_delta", run_id: "run-1", payload: { content: " second" } }));
    await waitFor(() => expect(screen.getByText("first second")).toBeTruthy());
    await act(async () => {
      releaseCancel();
      await gate;
    });
    expect(await screen.findByText("Stopped")).toBeTruthy();
    expect(screen.getByText("first second")).toBeTruthy();
  });

  it("ignores a second synchronous send while the first request is in flight", async () => {
    streamQueue = [{ frames: [], hold: true }];
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "hello once");
    let releaseSend!: () => void;
    const gate = new Promise<void>((resolve) => {
      releaseSend = resolve;
    });
    messagesGate = gate;
    const send = screen.getByRole("button", { name: "Send" });
    act(() => {
      send.click();
      send.click();
    });
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy());
    expect(
      state.api.mock.calls.filter(([path]) => String(path) === "/admin/assistant/sessions/s1/messages").length,
    ).toBe(1);
    await act(async () => {
      releaseSend();
      await gate;
    });
  });

  it("removes the optimistic bubble once the backend persists the user message", async () => {
    persistUserMessageOnPost = true;
    streamQueue = [{ frames: [], hold: true }];
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "hello once");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy(),
    );
    await waitFor(() => {
      expect(within(screen.getByRole("log")).getAllByText("hello once")).toHaveLength(1);
    });
  });

  it("shows a direct new-conversation action in the compact floating window", async () => {
    renderPage({ embedded: true, compact: true });
    await waitForReadyPage();
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions", "POST")).toBeTruthy());
    expect(await screen.findByText(/Untitled conversation/)).toBeTruthy();
  });

  it("subscribesFromCursor: starts the stream after the detail cursor and ignores older frames", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun({ last_event_seq: 2 }),
        timeline: [
          timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "question" }),
          timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "old" }),
        ],
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("old")).toBeTruthy();
    await waitFor(() => {
      const call = fetchMock.mock.calls.find(([url]) => String(url).includes("/stream"));
      expect(String(call?.[0])).toBe("/admin/assistant/sessions/s1/stream?after=2");
    });
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(sseFrame({ id: 2, type: "message_delta", run_id: "run-1", payload: { content: "dup" } }));
    plan.push?.(sseFrame({ id: 3, type: "message_delta", run_id: "run-1", payload: { content: " new" } }));
    expect(await screen.findByText("old new")).toBeTruthy();
    expect(screen.queryByText("olddup new")).toBeNull();
  });

  it("appliesBroadcastOnlyEvent: applies an SSE event with id 0 and keeps it across detail refresh", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    const baseTimeline = [
      timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "question" }),
      timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "old" }),
    ];
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun({ last_event_seq: 2 }),
        timeline: baseTimeline,
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("old")).toBeTruthy();
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(sseFrame({ id: 0, type: "message_delta", run_id: "run-1", payload: { content: " broadcast" } }));
    expect(await screen.findByText("old broadcast")).toBeTruthy();

    // 无 id 的广播事件不随详情游标推进被裁剪。
    details.s1 = {
      ...details.s1,
      active_run: makeActiveRun({ last_event_seq: 3 }),
      timeline: baseTimeline,
    };
    const before = sessionGetCount();
    await selectApprovalMode("Automatic review");
    await waitFor(() => expect(sessionGetCount()).toBeGreaterThan(before));
    expect(await screen.findByText("old broadcast")).toBeTruthy();
  });

  it("rejectsDuplicateSeq: applies a repeated sequence once and keeps keyed secrets single", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun({ last_event_seq: 2 }),
        timeline: [
          timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "question" }),
          timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "start" }),
        ],
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("start")).toBeTruthy();
    await waitFor(() => expect(plan.push).toBeDefined());
    const delta = sseFrame({ id: 3, type: "message_delta", run_id: "run-1", payload: { content: "x" } });
    plan.push?.(delta);
    plan.push?.(delta);
    const secret = sseFrame({
      type: "secret_once",
      run_id: "run-1",
      payload: { tool_call_id: "call-1", values: { token: "sk-ag-ONCE" } },
    });
    plan.push?.(secret);
    plan.push?.(secret);
    plan.push?.(sseFrame({ id: 4, type: "message_delta", run_id: "run-1", payload: { content: "!" } }));
    expect(await screen.findByText("startx!")).toBeTruthy();
    expect(screen.queryByText("startxx!")).toBeNull();
    const cards = await screen.findAllByTestId("secret-once-card");
    expect(cards).toHaveLength(1);
    expect(cards[0].textContent).toContain("sk-ag-ONCE");
  });

  it("detailRefreshAdvancesCursor: drops applied overlay events and rejects replays after refresh", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun({ last_event_seq: 2 }),
        timeline: [
          timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "question" }),
          timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "old" }),
        ],
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("old")).toBeTruthy();
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(sseFrame({ id: 3, type: "message_delta", run_id: "run-1", payload: { content: "x" } }));
    expect(await screen.findByText("oldx")).toBeTruthy();

    const before = sessionGetCount();
    details.s1 = {
      ...details.s1,
      active_run: makeActiveRun({ last_event_seq: 3 }),
      timeline: [
        timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "question" }),
        timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "oldx" }),
      ],
    };
    await selectApprovalMode("Automatic review");
    await waitFor(() => expect(sessionGetCount()).toBeGreaterThan(before));
    await waitFor(() => expect(screen.getAllByText("oldx")).toHaveLength(1));

    plan.push?.(sseFrame({ id: 4, type: "message_delta", run_id: "run-1", payload: { content: "y" } }));
    expect(await screen.findByText("oldxy")).toBeTruthy();
    plan.push?.(sseFrame({ id: 3, type: "message_delta", run_id: "run-1", payload: { content: "dup" } }));
    plan.push?.(sseFrame({ id: 5, type: "message_delta", run_id: "run-1", payload: { content: "!" } }));
    expect(await screen.findByText("oldxy!")).toBeTruthy();
    expect(screen.queryByText("oldxydup!")).toBeNull();
  });

  it("fullAutoApprovalResolved: attaches an approval_resolved card to its tool call without approval_required", async () => {
    const session = makeSession("s1", { active_run_id: "run-1", mode: "full_auto" });
    sessionsData = [session];
    details = {
      s1: makeDetail(session, {
        active_run: makeActiveRun({ mode_snapshot: "full_auto" }),
        timeline: [],
      }),
    };
    const card = makeCard({
      approval_id: "appr-9",
      tool_call_id: "call-9",
      run_id: "run-1",
      mode: "full_auto",
      source: "full_auto",
      status: "executed",
      executed: true,
      http_status: 200,
      risk_score: 10,
      risk_level: "low",
      operation: { id: "op-key", method: "POST", path: "/admin/keys", label: "Create key" },
      target: {},
      destructive: false,
      raw_arguments: undefined,
    });
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(
      sseFrame({
        id: 1,
        type: "tool_call",
        run_id: "run-1",
        payload: {
          tool_call_id: "call-9",
          tool_name: "aigate_keys",
          operation: "POST /admin/keys",
          arguments: { name: "new-key" },
        },
      }),
    );
    plan.push?.(
      sseFrame({
        id: 2,
        type: "approval_resolved",
        run_id: "run-1",
        payload: {
          approval_id: "appr-9",
          status: "executed",
          outcome: "executed",
          decided_by: "full_auto",
          risk_score: 10,
          risk_level: "low",
          expires_at: card.expires_at,
          executed: true,
          http_status: 200,
          executed_at: new Date().toISOString(),
          card,
        },
      }),
    );
    const toolCall = await screen.findByTestId("tool-call-call-9");
    const approval = await within(toolCall).findByTestId("approval-card-appr-9");
    expect(approval.textContent).toContain("Executed");
  });

  it("multipleSecretsPerRunKeyedByToolCall: attaches secrets per tool call and closes only that key", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    const firstCall = timelineItem({
      id: "tc:run-1:call-1",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      arguments: { name: "one" },
      result: { token: "[REDACTED]", prefix: "sk-ag-" },
      status: "completed",
    });
    const secondCall = timelineItem({
      id: "tc:run-1:call-2",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-2",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      arguments: { name: "two" },
      result: { token: "[REDACTED]", prefix: "sk-ag-" },
      status: "completed",
    });
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun(),
        timeline: [firstCall, secondCall],
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByTestId("tool-call-call-1")).toBeTruthy();
    expect(await screen.findByTestId("tool-call-call-2")).toBeTruthy();
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(
      sseFrame({
        type: "secret_once",
        run_id: "run-1",
        payload: { tool_call_id: "call-1", values: { token: "sk-ag-ONE" } },
      }),
    );
    plan.push?.(
      sseFrame({
        type: "secret_once",
        run_id: "run-1",
        payload: { tool_call_id: "call-2", values: { token: "sk-ag-TWO" } },
      }),
    );
    const firstBlock = screen.getByTestId("tool-call-call-1");
    const secondBlock = screen.getByTestId("tool-call-call-2");
    expect((await within(firstBlock).findByTestId("secret-once-card")).textContent).toContain("sk-ag-ONE");
    expect((await within(secondBlock).findByTestId("secret-once-card")).textContent).toContain("sk-ag-TWO");
    const lostHint = /The plaintext can no longer be shown/;
    expect(within(firstBlock).queryByText(lostHint)).toBeNull();
    expect(within(secondBlock).queryByText(lostHint)).toBeNull();
    fireEvent.click(within(firstBlock).getByRole("button", { name: "Close and hide" }));
    await waitFor(() => expect(within(firstBlock).queryByTestId("secret-once-card")).toBeNull());
    expect(firstBlock.textContent).not.toContain("sk-ag-ONE");
    expect(within(firstBlock).queryByText(lostHint)).toBeNull();
    expect(within(secondBlock).getByTestId("secret-once-card").textContent).toContain("sk-ag-TWO");
    expect(within(secondBlock).queryByText(lostHint)).toBeNull();
  });

  it("stoppedOverlayKeepsPartialOnce: shows partial text before stopped once and clears the snapshot on next send", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    const call = timelineItem({
      id: "tc:run-1:call-1",
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "aigate_keys",
      operation: "POST /admin/keys",
      arguments: {},
      result: { ok: true },
      status: "completed",
    });
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun({ last_event_seq: 2 }),
        timeline: [
          timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "done" }),
          call,
        ],
      }),
    };
    const plan: StreamPlan = { frames: [], hold: true };
    streamQueue = [plan];
    renderPage();
    expect(await screen.findByText("done")).toBeTruthy();
    await waitFor(() => expect(plan.push).toBeDefined());
    plan.push?.(sseFrame({ id: 3, type: "message_delta", run_id: "run-1", payload: { content: "partial" } }));
    expect(await screen.findByText("partial")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/cancel", "POST")).toBeTruthy());
    expect((await screen.findByText("Stopped")).textContent).toContain("Stopped");

    const before = sessionGetCount();
    details.s1 = {
      ...details.s1,
      active_run: undefined,
      timeline: [
        timelineItem({ id: "msg:9:0:text", kind: "assistant_text", run_id: "run-1", content: "done" }),
        call,
        timelineItem({ id: "run:run-1:stopped", kind: "stopped", run_id: "run-1" }),
      ],
    };
    plan.push?.(sseFrame({ id: 4, type: "done", run_id: "run-1", payload: { status: "cancelled" } }));
    await waitFor(() => expect(sessionGetCount()).toBeGreaterThan(before));
    await waitFor(() => expect(screen.getAllByText("done")).toHaveLength(1));
    await waitFor(() => expect(screen.getAllByText("partial")).toHaveLength(1));
    const partial = screen.getByText("partial");
    const stopped = screen.getByText("Stopped");
    expect(partial.compareDocumentPosition(stopped) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    streamQueue.push({ frames: [], hold: true });
    const textarea = await waitForTextarea();
    await changeInput(textarea, "again");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy());
    await waitFor(() => expect(screen.queryByText("partial")).toBeNull());
  });

  it("optimisticBeforeActiveRunItems: places the optimistic bubble before active run items and clears it on refresh", async () => {
    sessionsData = [makeSession("s1")];
    details = {
      s1: makeDetail(sessionsData[0], {
        timeline: [
          timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "answer" }),
        ],
      }),
    };
    streamQueue = [{ frames: [], hold: true }];
    renderPage();
    await waitForReadyPage();
    const textarea = await waitForTextarea();
    await changeInput(textarea, "hi");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(apiCall("/admin/assistant/sessions/s1/messages", "POST")).toBeTruthy());
    const log = await screen.findByRole("log");
    const bubble = await within(log).findByText("hi");
    const answer = await within(log).findByText("answer");
    expect(bubble.compareDocumentPosition(answer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    const before = sessionGetCount();
    details.s1 = {
      ...details.s1,
      timeline: [
        timelineItem({ id: "msg:1:0:user", kind: "user_message", run_id: "run-1", content: "hi" }),
        timelineItem({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "answer" }),
      ],
    };
    await selectApprovalMode("Automatic review");
    await waitFor(() => expect(sessionGetCount()).toBeGreaterThan(before));
    await waitFor(() => expect(within(log).getAllByText("hi")).toHaveLength(1));
  });

  it("pendingFromTimeline: computes pending approvals only from timeline items and clears after deciding", async () => {
    sessionsData = [makeSession("s1", { active_run_id: "run-1" })];
    const card = makeCard({ approval_id: "appr-tl", tool_call_id: "call-1", run_id: "run-1" });
    details = {
      s1: makeDetail(sessionsData[0], {
        active_run: makeActiveRun(),
        approvals: [],
        cards: [],
        timeline: [
          timelineItem({
            id: "tc:run-1:call-1",
            kind: "tool_call",
            run_id: "run-1",
            tool_call_id: "call-1",
            tool_name: "aigate_users",
            operation: "DELETE /admin/users/{id}",
            arguments: {},
            status: "requested",
            approval: { card },
          }),
        ],
      }),
    };
    renderPage();
    expect(await screen.findByTestId("pending-badge")).toBeTruthy();
    expect(await screen.findByTestId("approval-card-appr-tl")).toBeTruthy();
    await waitFor(() => expect(document.title).toBe("(1) Admin Assistant · AIGate Console"));
    fireEvent.click(screen.getByRole("button", { name: "Approve and run" }));
    await waitFor(() => expect(apiCall("/admin/assistant/approvals/appr-tl/decision", "POST")).toBeTruthy());
    await waitFor(() => expect(screen.queryByTestId("pending-badge")).toBeNull());
    await waitFor(() => expect(document.title).toBe("Admin Assistant · AIGate Console"));
    expect(await screen.findByText("Approved; waiting for execution")).toBeTruthy();
  });
});
