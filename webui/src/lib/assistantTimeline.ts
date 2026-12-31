import type {
  ApprovalCardData,
  ApprovalResolvedEvent,
  ApprovalView,
  AssistantEvent,
  FileReadyPayload,
  RunErrorPayload,
  TimelineApproval,
  TimelineItem,
  ToolCallPayload,
  ToolResultPayload,
} from "./assistantApi";

// 与既有页面合并逻辑保持同一组审批状态单调序：终态不回退，pending→approved→executing→终态。
const APPROVAL_STATUS_RANK: Record<string, number> = {
  pending: 0,
  approved: 1,
  executing: 2,
  denied: 3,
  expired: 3,
  cancelled: 3,
  executed: 4,
  failed: 4,
  aborted: 4,
};

function approvalRank(status: string | undefined): number {
  return status ? APPROVAL_STATUS_RANK[status] ?? 3 : 0;
}

function firstNonEmpty(...values: (string | undefined)[]): string | undefined {
  for (const value of values) {
    if (value !== undefined && value !== "") return value;
  }
  return undefined;
}

function replaceItem(items: TimelineItem[], index: number, item: TimelineItem): TimelineItem[] {
  const next = [...items];
  next[index] = item;
  return next;
}

/** timelineEventSeq 返回事件的正数持久化 seq；无 id 或非正 id（广播/临时事件）返回 undefined。 */
export function timelineEventSeq(event: AssistantEvent): number | undefined {
  return typeof event.id === "number" && Number.isFinite(event.id) && event.id > 0 ? event.id : undefined;
}

function numericSeq(event: AssistantEvent): number | undefined {
  return timelineEventSeq(event);
}

// 无数字 seq 的事件用本地递增键兜底，保证 ID 不碰撞。
function nextLocalSeq(items: TimelineItem[], idPrefix: string): number {
  let seq = items.length + 1;
  while (items.some((item) => item.id === idPrefix + seq)) seq += 1;
  return seq;
}

/** shouldApplyTimelineEvent 判断事件是否在详情游标与已应用 seq 之后：无数字 id 始终应用。 */
export function shouldApplyTimelineEvent(event: AssistantEvent, cursor: number, lastAppliedSeq: number): boolean {
  const seq = timelineEventSeq(event);
  if (seq === undefined) return true;
  return seq > Math.max(cursor, lastAppliedSeq);
}

function applyMessageDelta(items: TimelineItem[], event: AssistantEvent, runId: string): TimelineItem[] {
  const content = typeof event.payload?.content === "string" ? event.payload.content : "";
  if (!content) return items;
  // 文本段编号必须与后端一致：n = 1 + 本 run 已创建的 tool_call 条目数。
  const toolCallCount = items.filter((item) => item.kind === "tool_call" && item.run_id === runId).length;
  const id = `run:${runId}:text:${1 + toolCallCount}`;
  const index = items.findIndex((item) => item.id === id);
  if (index !== -1) {
    const existing = items[index];
    return replaceItem(items, index, { ...existing, content: (existing.content ?? "") + content });
  }
  return [...items, { id, kind: "assistant_text", run_id: runId, content }];
}

function applyToolCall(items: TimelineItem[], event: AssistantEvent, runId: string): TimelineItem[] {
  const payload = (event.payload ?? {}) as unknown as Partial<ToolCallPayload>;
  const toolCallId = typeof payload.tool_call_id === "string" ? payload.tool_call_id : "";
  const seq = numericSeq(event);
  if (!toolCallId && seq === undefined) return items;
  const id = toolCallId ? `tc:${runId}:${toolCallId}` : `tc-ev:${runId}:${seq}`;
  const index = items.findIndex((item) => item.id === id);
  if (index !== -1) {
    // 重复投递的 tool_call 只更新请求字段，不重置已有状态/结果/审批/文件。
    const existing = items[index];
    return replaceItem(items, index, {
      ...existing,
      ...(toolCallId ? { tool_call_id: existing.tool_call_id ?? toolCallId } : {}),
      ...(payload.tool_name !== undefined ? { tool_name: payload.tool_name } : {}),
      ...(payload.operation !== undefined ? { operation: payload.operation } : {}),
      ...(payload.arguments !== undefined ? { arguments: payload.arguments } : {}),
      status: existing.status ?? "requested",
    });
  }
  return [
    ...items,
    {
      id,
      kind: "tool_call",
      ...(runId ? { run_id: runId } : {}),
      ...(toolCallId ? { tool_call_id: toolCallId } : {}),
      ...(payload.tool_name !== undefined ? { tool_name: payload.tool_name } : {}),
      ...(payload.operation !== undefined ? { operation: payload.operation } : {}),
      ...(payload.arguments !== undefined ? { arguments: payload.arguments } : {}),
      status: "requested",
    },
  ];
}

function applyToolResult(items: TimelineItem[], event: AssistantEvent, runId: string): TimelineItem[] {
  const payload = (event.payload ?? {}) as unknown as Partial<ToolResultPayload>;
  const toolCallId = typeof payload.tool_call_id === "string" ? payload.tool_call_id : "";
  if (toolCallId) {
    const index = items.findIndex(
      (item) => item.kind === "tool_call" && item.run_id === runId && item.tool_call_id === toolCallId,
    );
    if (index !== -1) {
      const existing = items[index];
      const next: TimelineItem = {
        ...existing,
        ...(payload.tool_name !== undefined ? { tool_name: payload.tool_name } : {}),
        ...(payload.result !== undefined ? { result: payload.result } : {}),
        // 同一工具调用多条结果以最后一条覆盖状态与错误文本。
        status: payload.status || existing.status || "completed",
      };
      if (payload.error !== undefined) next.error = payload.error;
      else delete next.error;
      return replaceItem(items, index, next);
    }
  }
  const seq = numericSeq(event);
  if (!toolCallId && seq === undefined) return items;
  const id = `tr:${runId}:${seq ?? nextLocalSeq(items, `tr:${runId}:`)}`;
  const existingIndex = items.findIndex((item) => item.id === id);
  const base: TimelineItem =
    existingIndex !== -1 ? items[existingIndex] : { id, kind: "tool_result", run_id: runId };
  const next: TimelineItem = {
    ...base,
    ...(toolCallId ? { tool_call_id: toolCallId } : {}),
    ...(payload.tool_name !== undefined ? { tool_name: payload.tool_name } : {}),
    ...(payload.result !== undefined ? { result: payload.result } : {}),
    status: payload.status || base.status || "completed",
  };
  if (payload.error !== undefined) next.error = payload.error;
  else delete next.error;
  return existingIndex !== -1 ? replaceItem(items, existingIndex, next) : [...items, next];
}

function effectiveApprovalStatus(approval: TimelineApproval | undefined): string | undefined {
  if (!approval) return undefined;
  const viewStatus = approval.approval?.status;
  const cardStatus = approval.card.status;
  if (!viewStatus) return cardStatus;
  if (!cardStatus) return viewStatus;
  return approvalRank(cardStatus) > approvalRank(viewStatus) ? cardStatus : viewStatus;
}

// mergeApprovalCard 合并卡片字段，且绝不让较旧的审批状态回退已有更高状态。
function mergeApprovalCard(existing: TimelineApproval, next: ApprovalCardData): ApprovalCardData {
  const prevStatus = effectiveApprovalStatus(existing);
  const merged: ApprovalCardData = { ...existing.card, ...next };
  if (approvalRank(prevStatus) > approvalRank(next.status)) {
    return { ...merged, status: prevStatus };
  }
  return merged;
}

function resolvedStateFromApproval(approval: TimelineApproval, approvalId: string): ApprovalResolvedEvent {
  const card = approval.card;
  const view = approval.approval;
  const httpStatus = view?.http_status || card.http_status || undefined;
  return {
    approval_id: approvalId,
    status: effectiveApprovalStatus(approval) ?? "pending",
    decided_by: firstNonEmpty(view?.decided_by, card.decided_by),
    risk_score: view?.risk_score ?? card.risk_score ?? 0,
    risk_level: firstNonEmpty(view?.risk_level, card.risk_level),
    risk_threshold: card.risk_threshold,
    reason: firstNonEmpty(view?.reason, card.reason),
    expires_at: view?.expires_at ?? card.expires_at,
    decided_at: view?.decided_at ?? card.decided_at,
    executed_at: view?.executed_at ?? card.executed_at,
    executed: card.executed,
    http_status: httpStatus,
  };
}

function synthesizeApprovalView(card: ApprovalCardData, state: ApprovalResolvedEvent): ApprovalView {
  const view: ApprovalView = {
    id: card.approval_id,
    session_id: card.session_id ?? "",
    run_id: card.run_id ?? "",
    tool_call_id: card.tool_call_id ?? "",
    tool_name: card.tool_name ?? "",
    operation: card.operation.label || `${card.operation.method} ${card.operation.path}`.trim(),
    status: state.status,
    mode_snapshot: card.mode,
    risk_score: state.risk_score ?? card.risk_score ?? 0,
    risk_level: state.risk_level ?? card.risk_level ?? "",
    reason: state.reason ?? card.reason ?? "",
    decided_by: state.decided_by ?? card.decided_by ?? "",
    http_status: state.http_status ?? card.http_status ?? 0,
    created_at: "",
    expires_at: state.expires_at ?? card.expires_at,
  };
  if (state.decided_at !== undefined) view.decided_at = state.decided_at;
  if (state.executed_at !== undefined) view.executed_at = state.executed_at;
  return view;
}

// applyResolvedToApproval 按单调状态序合并 approval_resolved：终态不回退，已到达的执行信息不丢失。
function applyResolvedToApproval(prev: TimelineApproval, resolved: ApprovalResolvedEvent): TimelineApproval {
  const previous = resolvedStateFromApproval(prev, resolved.approval_id);
  if (approvalRank(resolved.status) < approvalRank(previous.status)) return prev;
  const state: ApprovalResolvedEvent = {
    approval_id: resolved.approval_id,
    status: resolved.status,
    outcome: resolved.outcome ?? previous.outcome,
    decided_by: resolved.decided_by ?? previous.decided_by,
    risk_score: resolved.risk_score ?? previous.risk_score,
    risk_level: resolved.risk_level ?? previous.risk_level,
    risk_threshold: resolved.risk_threshold ?? previous.risk_threshold,
    reason: resolved.reason ?? previous.reason,
    expires_at: resolved.expires_at ?? previous.expires_at,
    decided_at: resolved.decided_at ?? previous.decided_at,
    executed_at: resolved.executed_at ?? previous.executed_at,
    executed: resolved.executed ?? previous.executed,
    http_status: resolved.http_status ?? previous.http_status,
    card: resolved.card ?? previous.card,
  };
  const baseCard: ApprovalCardData = { ...prev.card, ...(resolved.card ?? {}) };
  const card: ApprovalCardData = {
    ...baseCard,
    status: state.status,
    risk_score: state.risk_score,
    ...(state.decided_by !== undefined ? { decided_by: state.decided_by } : {}),
    ...(state.reason !== undefined ? { reason: state.reason } : {}),
    ...(state.risk_level !== undefined ? { risk_level: state.risk_level } : {}),
    ...(state.risk_threshold !== undefined ? { risk_threshold: state.risk_threshold } : {}),
    ...(state.decided_at !== undefined ? { decided_at: state.decided_at } : {}),
    ...(state.executed_at !== undefined ? { executed_at: state.executed_at } : {}),
    ...(state.executed !== undefined ? { executed: state.executed } : {}),
    ...(state.http_status !== undefined ? { http_status: state.http_status } : {}),
    ...(state.expires_at !== undefined ? { expires_at: state.expires_at } : {}),
  };
  const approval: ApprovalView = prev.approval
    ? {
        ...prev.approval,
        status: state.status,
        risk_score: state.risk_score,
        ...(state.decided_by !== undefined ? { decided_by: state.decided_by } : {}),
        ...(state.decided_at !== undefined ? { decided_at: state.decided_at } : {}),
        ...(state.executed_at !== undefined ? { executed_at: state.executed_at } : {}),
        ...(state.reason !== undefined ? { reason: state.reason } : {}),
        ...(state.risk_level !== undefined ? { risk_level: state.risk_level } : {}),
        ...(state.http_status !== undefined ? { http_status: state.http_status } : {}),
      }
    : synthesizeApprovalView(card, state);
  return { card, approval };
}

function applyApprovalRequired(items: TimelineItem[], card: ApprovalCardData, runId: string): TimelineItem[] {
  const toolCallId = card.tool_call_id;
  if (toolCallId) {
    // 审批只挂本 run 的同 tool_call_id 条目，避免跨 run 串位。
    const index = items.findIndex(
      (item) => item.kind === "tool_call" && item.tool_call_id === toolCallId && (item.run_id ?? "") === runId,
    );
    if (index !== -1) {
      const existing = items[index].approval;
      if (!existing) {
        return replaceItem(items, index, { ...items[index], approval: { card } });
      }
      // 重复事件只更新卡片并保留已有状态；同一工具调用的第二条不同审批走兜底条目。
      if (existing.card.approval_id === card.approval_id) {
        return replaceItem(items, index, {
          ...items[index],
          approval: { ...existing, card: mergeApprovalCard(existing, card) },
        });
      }
    }
  }
  const fallbackId = `approval:${card.approval_id}`;
  const fallbackIndex = items.findIndex((item) => item.id === fallbackId);
  if (fallbackIndex !== -1) {
    const item = items[fallbackIndex];
    const existing = item.approval;
    const approval: TimelineApproval = existing
      ? { ...existing, card: mergeApprovalCard(existing, card) }
      : { card };
    return replaceItem(items, fallbackIndex, { ...item, approval_id: card.approval_id, approval });
  }
  return [
    ...items,
    {
      id: fallbackId,
      kind: "approval",
      ...(runId ? { run_id: runId } : {}),
      approval_id: card.approval_id,
      approval: { card },
    },
  ];
}

function itemHasApprovalId(item: TimelineItem, approvalId: string): boolean {
  if (item.approval_id === approvalId) return true;
  if (!item.approval) return false;
  return item.approval.card.approval_id === approvalId || item.approval.approval?.id === approvalId;
}

function applyApprovalResolutionForRun(
  items: TimelineItem[],
  resolved: ApprovalResolvedEvent | undefined,
  runIdHint: string | undefined,
): TimelineItem[] {
  if (!resolved?.approval_id) return items;
  // 先按 approval_id 找已有审批条目（工具调用内嵌审批或兜底 approval 条目）。
  const index = items.findIndex((item) => itemHasApprovalId(item, resolved.approval_id));
  if (index !== -1) {
    const item = items[index];
    if (!item.approval) return items;
    const next = applyResolvedToApproval(item.approval, resolved);
    if (next === item.approval) return items;
    return replaceItem(items, index, { ...item, approval: next });
  }
  // 已有条目也没有锚点时，没有带完整 card 的载荷无法创建半成品卡片：等详情刷新挂载。
  if (!resolved.card) return items;
  const card = resolved.card;
  const runId = card.run_id ?? runIdHint;
  const toolCallId = card.tool_call_id;
  if (toolCallId) {
    const toolCallIndex = items.findIndex(
      (item) =>
        item.kind === "tool_call" &&
        item.tool_call_id === toolCallId &&
        (runId === undefined || item.run_id === runId),
    );
    if (toolCallIndex !== -1 && !items[toolCallIndex].approval) {
      const item = items[toolCallIndex];
      return replaceItem(items, toolCallIndex, { ...item, approval: applyResolvedToApproval({ card }, resolved) });
    }
  }
  const fallbackId = `approval:${resolved.approval_id}`;
  const fallbackIndex = items.findIndex((item) => item.id === fallbackId);
  if (fallbackIndex !== -1) {
    const item = items[fallbackIndex];
    const prev = item.approval ?? { card };
    const next = applyResolvedToApproval(prev, resolved);
    if (next === prev) return items;
    return replaceItem(items, fallbackIndex, { ...item, approval_id: resolved.approval_id, approval: next });
  }
  return [
    ...items,
    {
      id: fallbackId,
      kind: "approval",
      ...(runId ? { run_id: runId } : {}),
      approval_id: resolved.approval_id,
      approval: applyResolvedToApproval({ card }, resolved),
    },
  ];
}

/** applyApprovalResolution 把审批决策/执行结果按审批 ID 单调合并进当前时间线条目。 */
export function applyApprovalResolution(items: TimelineItem[], resolved: ApprovalResolvedEvent): TimelineItem[] {
  return applyApprovalResolutionForRun(items, resolved, undefined);
}

function sameFile(a: FileReadyPayload, b: FileReadyPayload): boolean {
  return (
    a.operation === b.operation &&
    a.method === b.method &&
    a.path === b.path &&
    (a.query ?? "") === (b.query ?? "")
  );
}

function applyFileReady(items: TimelineItem[], event: AssistantEvent, runId: string): TimelineItem[] {
  const payload = (event.payload ?? {}) as unknown as Partial<FileReadyPayload>;
  if (!payload.path || !payload.operation || !payload.method) return items;
  const ready = payload as FileReadyPayload;
  const toolCallId = ready.tool_call_id;
  if (toolCallId) {
    const index = items.findIndex(
      (item) => item.kind === "tool_call" && item.run_id === runId && item.tool_call_id === toolCallId,
    );
    if (index !== -1) {
      const existing = items[index];
      const files = existing.files ?? [];
      if (files.some((file) => sameFile(file, ready))) return items;
      return replaceItem(items, index, { ...existing, files: [...files, ready] });
    }
  }
  const seq = numericSeq(event);
  const id = `file:${runId}:${seq ?? nextLocalSeq(items, `file:${runId}:`)}`;
  if (items.some((item) => item.id === id)) return items;
  return [
    ...items,
    { id, kind: "file", ...(runId ? { run_id: runId } : {}), file: ready },
  ];
}

function applyErrorEvent(items: TimelineItem[], event: AssistantEvent, runId: string): TimelineItem[] {
  const payload = (event.payload ?? {}) as unknown as Partial<RunErrorPayload>;
  const code = typeof payload.code === "string" && payload.code ? payload.code : "error";
  const message = typeof payload.message === "string" ? payload.message : "";
  const id = `run:${runId}:error`;
  const index = items.findIndex((item) => item.id === id);
  if (index !== -1) {
    return replaceItem(items, index, { ...items[index], kind: "error", code, message });
  }
  const entry: TimelineItem = { id, kind: "error", run_id: runId, code, message };
  // 排在本 run 已有条目之后；本 run 尚无条目时追加到列表末尾。
  let insertAt = items.length;
  for (let i = items.length - 1; i >= 0; i -= 1) {
    if (items[i].run_id === runId) {
      insertAt = i + 1;
      break;
    }
  }
  return [...items.slice(0, insertAt), entry, ...items.slice(insertAt)];
}

/** applyAssistantEvent 把一条 SSE/叠加事件按稳定 ID 合并进时间线条目（纯函数，不修改入参）。 */
export function applyAssistantEvent(items: TimelineItem[], event: AssistantEvent): TimelineItem[] {
  const runId = event.run_id ?? "";
  switch (event.type) {
    case "message_delta":
      return runId ? applyMessageDelta(items, event, runId) : items;
    case "tool_call":
      return runId ? applyToolCall(items, event, runId) : items;
    case "tool_result":
      return runId ? applyToolResult(items, event, runId) : items;
    case "approval_required": {
      const card = event.payload as unknown as ApprovalCardData | undefined;
      if (!card?.approval_id) return items;
      return applyApprovalRequired(items, card, runId || card.run_id || "");
    }
    case "approval_resolved": {
      const resolved = event.payload as unknown as ApprovalResolvedEvent | undefined;
      return applyApprovalResolutionForRun(items, resolved, runId || undefined);
    }
    case "file_ready":
      return runId ? applyFileReady(items, event, runId) : items;
    case "error":
      return runId ? applyErrorEvent(items, event, runId) : items;
    // secret_once 由页面级一次性明文状态管理；done 只更新流状态；二者都不产生条目。
    case "secret_once":
    case "done":
    default:
      return items;
  }
}

/** applyAssistantEvents 按顺序应用多条事件，得到当前应展示的时间线。 */
export function applyAssistantEvents(items: TimelineItem[], events: AssistantEvent[]): TimelineItem[] {
  return events.reduce((acc, event) => applyAssistantEvent(acc, event), items);
}

/** buildStoppedSnapshot 保存当前展示中该 run 的实时文本与工具调用条目，用于停止后的尾部补全。 */
export function buildStoppedSnapshot(items: TimelineItem[], runId: string): TimelineItem[] {
  return items.filter(
    (item) => item.run_id === runId && (item.kind === "assistant_text" || item.kind === "tool_call"),
  );
}

/**
 * applyStoppedOverlay 把停止快照中权威 timeline 尚未落库的尾部条目插在该 run 的 stopped 标记之前：
 * tool_call 按 (run_id, tool_call_id) 去重；assistant_text 按该 run 内出现顺序对齐已落库段数，只保留超出部分。
 */
export function applyStoppedOverlay(items: TimelineItem[], runId: string, snapshot: TimelineItem[]): TimelineItem[] {
  if (!runId || snapshot.length === 0) return items;
  const canonicalToolCallKeys = new Set<string>();
  let canonicalTextCount = 0;
  for (const item of items) {
    if (item.run_id !== runId) continue;
    if (item.kind === "assistant_text") canonicalTextCount += 1;
    else if (item.kind === "tool_call") canonicalToolCallKeys.add(item.tool_call_id ?? "");
  }
  const tail: TimelineItem[] = [];
  let snapshotTextCount = 0;
  for (const entry of snapshot) {
    if (entry.run_id !== runId) continue;
    if (entry.kind === "assistant_text") {
      snapshotTextCount += 1;
      if (snapshotTextCount <= canonicalTextCount) continue;
      tail.push(entry);
    } else if (entry.kind === "tool_call") {
      if (canonicalToolCallKeys.has(entry.tool_call_id ?? "")) continue;
      tail.push(entry);
    }
  }
  if (tail.length === 0) return items;
  const stoppedIndex = items.findIndex((item) => item.kind === "stopped" && item.run_id === runId);
  if (stoppedIndex !== -1) {
    return [...items.slice(0, stoppedIndex), ...tail, ...items.slice(stoppedIndex)];
  }
  let insertAt = -1;
  for (let i = items.length - 1; i >= 0; i -= 1) {
    if (items[i].run_id === runId) {
      insertAt = i + 1;
      break;
    }
  }
  if (insertAt === -1) insertAt = items.length;
  return [...items.slice(0, insertAt), ...tail, ...items.slice(insertAt)];
}

/** filenameForReady 沿用既有文件下载命名规则：filename_hint 优先，否则 operation slug + .csv。 */
export function filenameForReady(ready: FileReadyPayload): string {
  if (ready.filename_hint) return ready.filename_hint;
  const slug = ready.operation.replace(/[^A-Za-z0-9_-]+/g, "_") || "export";
  return slug + ".csv";
}
