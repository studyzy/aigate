import { describe, expect, it } from "vitest";

import type {
  ApprovalCardData,
  ApprovalView,
  AssistantEvent,
  FileReadyPayload,
  TimelineItem,
} from "./assistantApi";
import {
  applyApprovalResolution,
  applyAssistantEvent,
  applyAssistantEvents,
  applyStoppedOverlay,
  buildStoppedSnapshot,
  filenameForReady,
  shouldApplyTimelineEvent,
  timelineEventSeq,
} from "./assistantTimeline";

function makeCard(overrides: Partial<ApprovalCardData> = {}): ApprovalCardData {
  return {
    approval_id: "appr-1",
    mode: "manual",
    operation: { id: "export_usage", method: "GET", path: "/admin/usage/export", label: "export usage" },
    target: {},
    changes: [],
    destructive: false,
    risk_score: 20,
    expires_at: "2026-12-31T10:00:00Z",
    timeout_seconds: 600,
    ...overrides,
  };
}

function makeApproval(overrides: Partial<ApprovalView> = {}): ApprovalView {
  return {
    id: "appr-1",
    session_id: "sess-1",
    run_id: "run-1",
    tool_call_id: "call-1",
    tool_name: "export",
    operation: "export_usage",
    status: "pending",
    mode_snapshot: "manual",
    risk_score: 20,
    risk_level: "low",
    reason: "",
    decided_by: "",
    http_status: 0,
    created_at: "2026-12-31T09:00:00Z",
    expires_at: "2026-12-31T10:00:00Z",
    ...overrides,
  };
}

function evt(id: number | undefined, runId: string | undefined, type: string, payload: unknown): AssistantEvent {
  const event: AssistantEvent = { type, payload: (payload ?? {}) as Record<string, unknown> };
  if (id !== undefined) event.id = id;
  if (runId !== undefined) event.run_id = runId;
  return event;
}

describe("assistantTimeline", () => {
  it("appendAssistantTextSegments", () => {
    let items: TimelineItem[] = [];
    items = applyAssistantEvent(items, evt(1, "run-1", "message_delta", { content: "a" }));
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "a" });

    items = applyAssistantEvent(items, evt(2, "run-1", "message_delta", { content: "b" }));
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ id: "run:run-1:text:1", content: "ab" });

    items = applyAssistantEvent(
      items,
      evt(3, "run-1", "tool_call", {
        tool_call_id: "call-1",
        tool_name: "export",
        operation: "export_usage",
        arguments: { format: "csv" },
      }),
    );
    expect(items).toHaveLength(2);
    expect(items.find((item) => item.id === "tc:run-1:call-1")).toMatchObject({
      kind: "tool_call",
      run_id: "run-1",
      tool_call_id: "call-1",
      tool_name: "export",
      operation: "export_usage",
      arguments: { format: "csv" },
      status: "requested",
    });

    items = applyAssistantEvent(
      items,
      evt(4, "run-1", "tool_result", { tool_call_id: "call-1", status: "error", error: "boom", result: { ok: false } }),
    );
    expect(items).toHaveLength(2);
    expect(items.find((item) => item.id === "tc:run-1:call-1")).toMatchObject({
      status: "error",
      error: "boom",
      result: { ok: false },
    });

    items = applyAssistantEvent(items, evt(5, "run-1", "message_delta", { content: "c" }));
    expect(items.map((item) => item.id)).toEqual(["run:run-1:text:1", "tc:run-1:call-1", "run:run-1:text:2"]);
    expect(items[0]).toMatchObject({ id: "run:run-1:text:1", content: "ab" });
    expect(items[2]).toMatchObject({ kind: "assistant_text", run_id: "run-1", content: "c" });
  });

  it("attributeAnchorsPerRun", () => {
    const base: TimelineItem[] = [
      { id: "tc:run-a:call-x", kind: "tool_call", run_id: "run-a", tool_call_id: "call-x", status: "requested" },
      { id: "tc:run-b:call-x", kind: "tool_call", run_id: "run-b", tool_call_id: "call-x", status: "requested" },
    ];
    const card = makeCard({ approval_id: "appr-a", run_id: "run-a", tool_call_id: "call-x" });

    let items = applyAssistantEvent(base, evt(1, "run-a", "approval_required", card));
    expect(items).toHaveLength(2);
    expect(items[0].approval?.card.approval_id).toBe("appr-a");
    expect(items[1].approval).toBeUndefined();

    items = applyAssistantEvent(items, evt(2, "run-a", "approval_required", card));
    expect(items).toHaveLength(2);
    expect(items[0].approval?.card.approval_id).toBe("appr-a");
    expect(items[0].approval?.card.tool_call_id).toBe("call-x");
    expect(items[1].approval).toBeUndefined();

    const ready: FileReadyPayload = {
      operation: "export_usage",
      method: "GET",
      path: "/admin/usage/export",
      query: "format=csv",
      tool_call_id: "call-x",
    };
    items = applyAssistantEvent(items, evt(3, "run-a", "file_ready", ready));
    items = applyAssistantEvent(items, evt(4, "run-a", "file_ready", { ...ready }));
    items = applyAssistantEvent(items, evt(5, "run-a", "file_ready", { ...ready, query: "format=json" }));
    expect(items).toHaveLength(2);
    expect(items[0].files?.map((file) => file.query)).toEqual(["format=csv", "format=json"]);
    expect(items[1].files).toBeUndefined();
  });

  it("approvalResolvedIsMonotonic", () => {
    const approvedCard = makeCard({
      approval_id: "appr-1",
      run_id: "run-1",
      tool_call_id: "call-1",
      status: "approved",
      decided_by: "admin",
      decided_at: "2026-12-31T09:30:00Z",
    });
    const items: TimelineItem[] = [
      {
        id: "tc:run-1:call-1",
        kind: "tool_call",
        run_id: "run-1",
        tool_call_id: "call-1",
        status: "requested",
        approval: {
          card: approvedCard,
          approval: makeApproval({
            id: "appr-1",
            tool_call_id: "call-1",
            status: "approved",
            decided_by: "admin",
            decided_at: "2026-12-31T09:30:00Z",
          }),
        },
      },
    ];

    const executed = applyAssistantEvent(
      items,
      evt(5, "run-1", "approval_resolved", {
        approval_id: "appr-1",
        status: "executed",
        executed: true,
        http_status: 200,
        executed_at: "2026-12-31T09:31:00Z",
        decided_by: "admin",
        risk_score: 20,
        expires_at: "2026-12-31T10:00:00Z",
      }),
    );
    expect(executed).toHaveLength(1);
    expect(executed[0].approval?.card.status).toBe("executed");
    expect(executed[0].approval?.approval?.status).toBe("executed");
    expect(executed[0].approval?.approval?.http_status).toBe(200);
    expect(executed[0].approval?.card.http_status).toBe(200);
    expect(executed[0].approval?.card.executed_at).toBe("2026-12-31T09:31:00Z");
    expect(executed[0].approval?.approval?.decided_by).toBe("admin");
    expect(executed[0].approval?.approval?.decided_at).toBe("2026-12-31T09:30:00Z");

    // 迟到的 approved 不回退终态，也不丢失已到达的执行信息。
    const late = applyAssistantEvent(
      executed,
      evt(6, "run-1", "approval_resolved", {
        approval_id: "appr-1",
        status: "approved",
        decided_by: "admin",
        risk_score: 20,
        expires_at: "2026-12-31T10:00:00Z",
      }),
    );
    expect(late).toHaveLength(1);
    expect(late[0].approval?.card.status).toBe("executed");
    expect(late[0].approval?.approval?.status).toBe("executed");
    expect(late[0].approval?.approval?.http_status).toBe(200);

    // full_auto：无 approval_required，带 card 的 approval_resolved 直接挂到工具调用。
    const fullAutoItems: TimelineItem[] = [
      { id: "tc:run-1:call-9", kind: "tool_call", run_id: "run-1", tool_call_id: "call-9", status: "requested" },
    ];
    const fullAutoCard = makeCard({
      approval_id: "appr-9",
      run_id: "run-1",
      tool_call_id: "call-9",
      mode: "full_auto",
      status: "approved",
      decided_by: "full_auto",
      executed: true,
      http_status: 200,
    });
    const fullAuto = applyAssistantEvent(
      fullAutoItems,
      evt(7, "run-1", "approval_resolved", {
        approval_id: "appr-9",
        status: "executed",
        outcome: "approved",
        decided_by: "full_auto",
        risk_score: 20,
        expires_at: "2026-12-31T10:00:00Z",
        executed: true,
        http_status: 200,
        card: fullAutoCard,
      }),
    );
    expect(fullAuto).toHaveLength(1);
    expect(fullAuto[0].id).toBe("tc:run-1:call-9");
    expect(fullAuto[0].approval?.card.approval_id).toBe("appr-9");
    expect(fullAuto[0].approval?.approval?.status).toBe("executed");
    expect(fullAuto[0].approval?.card.status).toBe("executed");

    // 无 card 且无匹配条目时 items 保持不变。
    const untouched = applyApprovalResolution(fullAutoItems, {
      approval_id: "appr-missing",
      status: "approved",
      risk_score: 20,
      expires_at: "2026-12-31T10:00:00Z",
    });
    expect(untouched).toEqual(fullAutoItems);
  });

  it("cursorFilter", () => {
    expect(shouldApplyTimelineEvent(evt(5, "run-1", "message_delta", { content: "x" }), 2, 2)).toBe(true);
    expect(shouldApplyTimelineEvent(evt(2, "run-1", "message_delta", { content: "x" }), 2, 2)).toBe(false);
    expect(shouldApplyTimelineEvent(evt(3, "run-1", "message_delta", { content: "x" }), 2, 4)).toBe(false);
    expect(shouldApplyTimelineEvent(evt(4, "run-1", "message_delta", { content: "x" }), 2, 4)).toBe(false);
    expect(shouldApplyTimelineEvent(evt(5, "run-1", "message_delta", { content: "x" }), 2, 4)).toBe(true);
    expect(shouldApplyTimelineEvent(evt(undefined, "run-1", "error", { code: "x", message: "y" }), 2, 4)).toBe(true);
    expect(shouldApplyTimelineEvent(evt(0, "run-1", "message_delta", { content: "x" }), 2, 4)).toBe(true);
    expect(timelineEventSeq(evt(0, "run-1", "message_delta", { content: "x" }))).toBeUndefined();
    expect(timelineEventSeq(evt(5, "run-1", "message_delta", { content: "x" }))).toBe(5);
  });

  it("stoppedOverlay", () => {
    const snapshot: TimelineItem[] = [
      { id: "run:r:text:1", kind: "assistant_text", run_id: "r", content: "a" },
      { id: "run:r:text:2", kind: "assistant_text", run_id: "r", content: "partial" },
      { id: "tc:r:call-1", kind: "tool_call", run_id: "r", tool_call_id: "call-1", status: "completed" },
      { id: "tc:r:call-2", kind: "tool_call", run_id: "r", tool_call_id: "call-2", status: "requested" },
    ];
    const canonical: TimelineItem[] = [
      { id: "msg:1:0:text", kind: "assistant_text", run_id: "r", content: "a" },
      { id: "tc:r:call-1", kind: "tool_call", run_id: "r", tool_call_id: "call-1", status: "completed" },
      { id: "run:r:stopped", kind: "stopped", run_id: "r" },
    ];

    const overlaid = applyStoppedOverlay(canonical, "r", snapshot);
    expect(overlaid.map((item) => item.id)).toEqual([
      "msg:1:0:text",
      "tc:r:call-1",
      "run:r:text:2",
      "tc:r:call-2",
      "run:r:stopped",
    ]);
    expect(overlaid.filter((item) => item.kind === "assistant_text").map((item) => item.content)).toEqual([
      "a",
      "partial",
    ]);
    expect(overlaid.filter((item) => item.kind === "tool_call" && item.tool_call_id === "call-1")).toHaveLength(1);

    const mixed: TimelineItem[] = [
      ...snapshot,
      { id: "run:r:error", kind: "error", run_id: "r", code: "runner_error", message: "x" },
      { id: "run:r:stopped", kind: "stopped", run_id: "r" },
      { id: "tc:other:call-1", kind: "tool_call", run_id: "other", tool_call_id: "call-1", status: "requested" },
    ];
    expect(buildStoppedSnapshot(mixed, "r")).toEqual(snapshot);
    expect(applyStoppedOverlay(canonical, "r", [])).toEqual(canonical);
  });

  it("errorAndOrphanEvents", () => {
    let items: TimelineItem[] = [
      { id: "run:run-1:text:1", kind: "assistant_text", run_id: "run-1", content: "hi" },
    ];
    items = applyAssistantEvent(items, evt(1, "run-1", "error", { code: "runner_error", message: "boom" }));
    expect(items.map((item) => item.id)).toEqual(["run:run-1:text:1", "run:run-1:error"]);
    expect(items[1]).toMatchObject({ kind: "error", run_id: "run-1", code: "runner_error", message: "boom" });

    items = applyAssistantEvent(
      items,
      evt(7, "run-1", "tool_result", { tool_call_id: "call-orphan", status: "completed", result: { ok: true } }),
    );
    expect(items).toHaveLength(3);
    expect(items[2]).toMatchObject({
      id: "tr:run-1:7",
      kind: "tool_result",
      run_id: "run-1",
      tool_call_id: "call-orphan",
      status: "completed",
    });

    items = applyAssistantEvent(
      items,
      evt(7, "run-1", "tool_result", { tool_call_id: "call-orphan", status: "error", error: "boom", result: { ok: false } }),
    );
    expect(items).toHaveLength(3);
    expect(items[2]).toMatchObject({ id: "tr:run-1:7", status: "error", error: "boom" });

    const before = items;
    items = applyAssistantEvent(items, evt(8, "run-1", "done", { status: "completed" }));
    expect(items).toHaveLength(before.length);
    expect(items).toEqual(before);
  });

  it("applyAssistantEventsAndFilenameForReady", () => {
    const items = applyAssistantEvents([], [
      evt(1, "run-1", "message_delta", { content: "a" }),
      evt(2, "run-1", "message_delta", { content: "b" }),
    ]);
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ id: "run:run-1:text:1", content: "ab" });

    expect(
      filenameForReady({
        operation: "export_usage",
        method: "GET",
        path: "/admin/usage/export",
        filename_hint: "usage.csv",
      }),
    ).toBe("usage.csv");
    expect(filenameForReady({ operation: "export_usage", method: "GET", path: "/admin/usage/export" })).toBe(
      "export_usage.csv",
    );
    expect(filenameForReady({ operation: "export usage", method: "GET", path: "/x" })).toBe("export_usage.csv");
  });
});
