import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import clsx from "clsx";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import { ConfirmDialog, Drawer } from "@/components/ui/Overlay";
import { Badge, Button, Select } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { setDocumentTitleBadge } from "@/hooks/useDocumentTitle";
import { downloadFile } from "@/lib/api";
import {
  ASSISTANT_MODES,
  classifyAssistantError,
  createAssistantSession,
  decideAssistantApproval,
  deleteAssistantSession,
  getAssistantConfig,
  getAssistantSession,
  listAssistantSessions,
  startAssistantMessage,
  cancelAssistantRun,
  updateAssistantSession,
  type AssistantEvent,
  type AssistantMode,
  type AssistantSession,
  type AssistantSessionDetail,
  type ApprovalCardData,
  type ApprovalDecisionInput,
  type ApprovalResolvedEvent,
  type FileReadyPayload,
  type ToolCallPayload,
  type ToolResultPayload,
} from "@/lib/assistantApi";
import { subscribeRun } from "@/lib/assistantSse";
import { MessageList, type ApprovalCardEntry, type FileCardData, type LiveRunView, type RunErrorInfo } from "./MessageList";
import type { ToolCallView } from "./ToolCallCard";
import {
  AlertIcon,
  HelpIcon,
  InfoIcon,
  PlusIcon,
  SendIcon,
  SessionsIcon,
  SettingsIcon,
  StopIcon,
} from "./icons";
import { SettingsDrawer } from "./SettingsDrawer";
import { SessionList } from "./SessionList";

const MODE_KEYS: Record<AssistantMode, MessageKey> = {
  manual: "assistant.mode.manual",
  auto_review: "assistant.mode.auto_review",
  full_auto: "assistant.mode.full_auto",
};

const SAMPLE_KEYS: MessageKey[] = [
  "assistant.empty.sample1",
  "assistant.empty.sample2",
  "assistant.empty.sample3",
  "assistant.empty.sample4",
];

/** ToolbarIconButton 是管理助手顶部工具栏的 36px 图标按钮，统一 hover/焦点/禁用态。 */
function ToolbarIconButton({
  label,
  onClick,
  disabled,
  primary,
  controls,
  expanded,
  className,
  children,
}: {
  label: string;
  onClick: () => void;
  disabled?: boolean;
  primary?: boolean;
  controls?: string;
  expanded?: boolean;
  className?: string;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      aria-controls={controls}
      aria-expanded={expanded}
      disabled={disabled}
      onClick={onClick}
      className={clsx(
        "inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-lg transition-colors duration-150 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500 disabled:cursor-not-allowed disabled:opacity-50",
        primary
          ? "bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-sm hover:bg-blue-700 active:bg-blue-800"
          : "text-slate-500 hover:bg-surface-hover hover:text-slate-900",
        className,
      )}
    >
      {children}
    </button>
  );
}

type LiveState = LiveRunView & { sessionId: string; runId: string };
type OptimisticUserMessage = { content: string; baselineUserMessages: number | null };

function previewFor(detail: AssistantSessionDetail | undefined): string | undefined {
  if (!detail) return undefined;
  for (let i = detail.messages.length - 1; i >= 0; i--) {
    const content = detail.messages[i].content;
    if (content && content.trim()) return content.trim().slice(0, 80);
  }
  return undefined;
}

// 与后端脱敏器保持同一组敏感字段名；纯读取回包里的 [REDACTED] 不应触发「明文已丢失」。
const SECRET_ALWAYS_KEYS = new Set([
  "token",
  "new_token",
  "secret",
  "api_key",
  "api_key_secret",
  "client_secret",
  "access_token",
  "refresh_token",
  "csrf_token",
  "private_key",
]);
const SECRET_MUTATION_KEYS = new Set([
  "password",
  "smtp_password",
  "new_password",
  "current_password",
  "authorization",
  "cookie",
  "set-cookie",
  "headers",
  "custom_headers",
  "custom_http_headers",
  "upstream_headers",
]);
const MUTATION_OPERATION_RE =
  /(?:^|[^a-z])(create|update|delete|put|post|patch|rotate|reset|set|add|remove|grant|revoke|import|enable|disable|modify|edit|save|replace|regenerate|rebuild)(?:$|[^a-z])/i;

function isMutationOperation(operation: string | undefined): boolean {
  return Boolean(operation && MUTATION_OPERATION_RE.test(operation));
}

function hasRedactedSecret(value: unknown, key: string, mutation: boolean, inSecrets: boolean): boolean {
  if (typeof value === "string") {
    if (value.trim() === "[REDACTED]") {
      if (inSecrets && key === "value") return true;
      if (SECRET_ALWAYS_KEYS.has(key)) return true;
      return mutation && SECRET_MUTATION_KEYS.has(key);
    }
    const trimmed = value.trim();
    if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
      try {
        return hasRedactedSecret(JSON.parse(trimmed), key, mutation, inSecrets);
      } catch {
        return false;
      }
    }
    return false;
  }
  if (Array.isArray(value)) {
    return value.some((item) => hasRedactedSecret(item, key, mutation, inSecrets));
  }
  if (value && typeof value === "object") {
    return Object.entries(value as Record<string, unknown>).some(([childKey, childValue]) => {
      const lower = childKey.toLowerCase();
      return hasRedactedSecret(childValue, lower, mutation, inSecrets || lower === "secrets");
    });
  }
  return false;
}

function filenameFor(payload: FileReadyPayload): string {
  if (payload.filename_hint) return payload.filename_hint;
  const slug = payload.operation.replace(/[^A-Za-z0-9_-]+/g, "_") || "export";
  return slug + ".csv";
}

function sessionHasHiddenSecret(detail: AssistantSessionDetail | undefined): boolean {
  if (!detail) return false;
  for (const message of detail.messages) {
    for (const call of message.tool_calls ?? []) {
      if (call.result === undefined || call.result === null) continue;
      if (hasRedactedSecret(call.result, "", isMutationOperation(call.operation), false)) {
        return true;
      }
    }
  }
  return false;
}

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

/** mergeResolvedEvent 按单调状态合并审批结果：终态绝不被较晚到达的批准/待决响应回退，
 * 同一终态下保留已到达的执行信息（executed/http_status/executed_at 等）。 */
function mergeResolvedEvent(
  prev: ApprovalResolvedEvent | undefined,
  next: ApprovalResolvedEvent,
): ApprovalResolvedEvent {
  if (!prev) return next;
  const prevRank = approvalRank(prev.status);
  const nextRank = approvalRank(next.status);
  if (nextRank < prevRank) return prev;
  if (nextRank > prevRank) return next;
  return {
    ...prev,
    ...next,
    executed: next.executed ?? prev.executed,
    http_status: next.http_status ?? prev.http_status,
    executed_at: next.executed_at ?? prev.executed_at,
    reason: next.reason ?? prev.reason,
    decided_by: next.decided_by ?? prev.decided_by,
    decided_at: next.decided_at ?? prev.decided_at,
    risk_score: next.risk_score ?? prev.risk_score,
    risk_level: next.risk_level ?? prev.risk_level,
    risk_threshold: next.risk_threshold ?? prev.risk_threshold,
    expires_at: next.expires_at ?? prev.expires_at,
    card: next.card ?? prev.card,
  };
}

/**
 * AssistantPage 是管理助手主工作区：会话、对话、SSE、审批、一次性明文、下载与设置。
 * embedded 用于右下角悬浮入口内嵌（窗口边框与标题栏由 AssistantWidget 提供）；
 * compact 表示窄窗口布局，隐藏会话侧栏并始终显示会话入口。
 */
export function AssistantPage({
  embedded = false,
  compact = false,
}: {
  embedded?: boolean;
  compact?: boolean;
} = {}) {
  const { t, lang } = useI18n();
  const queryClient = useQueryClient();
  const tRef = useRef(t);
  tRef.current = t;
  const composerRef = useRef<HTMLTextAreaElement>(null);
  const composingRef = useRef(false);
  const autoSelectedRef = useRef(false);
  const sendingRef = useRef(false);
  const liveRef = useRef<LiveState | null>(null);

  const configQuery = useQuery({
    queryKey: ["assistant-config"],
    queryFn: getAssistantConfig,
  });
  const sessionsQuery = useInfiniteQuery({
    queryKey: ["assistant-sessions"],
    queryFn: ({ pageParam }) => listAssistantSessions(pageParam, 50),
    initialPageParam: 1,
    getNextPageParam: (lastPage) =>
      lastPage.page * lastPage.page_size < lastPage.total ? lastPage.page + 1 : undefined,
  });
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const detailQuery = useQuery({
    queryKey: ["assistant-session", selectedId],
    queryFn: () => getAssistantSession(selectedId as string),
    enabled: Boolean(selectedId),
  });

  const [draftBySession, setDraftBySession] = useState<Record<string, string>>({});
  const [optimisticBySession, setOptimisticBySession] = useState<Record<string, OptimisticUserMessage>>({});
  const [submittedRun, setSubmittedRun] = useState<{ sessionId: string; runId: string } | null>(null);
  const [live, setLive] = useState<LiveState | null>(null);
  const [cardsById, setCardsById] = useState<Record<string, { sessionId: string; card: ApprovalCardData }>>({});
  const [resolvedEvents, setResolvedEvents] = useState<Record<string, ApprovalResolvedEvent>>({});
  const [expiredLocally, setExpiredLocally] = useState<Set<string>>(new Set());
  const [filesBySession, setFilesBySession] = useState<Record<string, FileCardData[]>>({});
  const [secretCards, setSecretCards] = useState<Array<{ sessionId: string; runId: string; values: Record<string, string> }>>([]);
  const [secretDismissed, setSecretDismissed] = useState<Record<string, boolean>>({});
  const [runErrors, setRunErrors] = useState<Record<string, RunErrorInfo>>({});
  const [stoppedBySession, setStoppedBySession] = useState<Record<string, boolean>>({});
  const [stoppedTranscripts, setStoppedTranscripts] = useState<
    Record<string, { text: string; toolCalls: ToolCallView[] }>
  >({});
  const [pendingBySession, setPendingBySession] = useState<Record<string, number>>({});
  const [lastMessageBySession, setLastMessageBySession] = useState<Record<string, string>>({});
  const [pageError, setPageError] = useState("");
  const [modeNotice, setModeNotice] = useState("");
  const [announcement, setAnnouncement] = useState("");
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [mobileSessionsOpen, setMobileSessionsOpen] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [pendingMode, setPendingMode] = useState<AssistantMode | null>(null);
  const [updatingMode, setUpdatingMode] = useState(false);

  const config = configQuery.data;
  const sessions = useMemo(() => {
    const seen = new Set<string>();
    const rows: AssistantSession[] = [];
    for (const page of sessionsQuery.data?.pages ?? []) {
      for (const session of page.sessions) {
        if (seen.has(session.id)) continue;
        seen.add(session.id);
        rows.push(session);
      }
    }
    return rows;
  }, [sessionsQuery.data]);
  const detail = detailQuery.data;
  const ready = Boolean(config?.enabled && config?.ready);
  const currentRunId = submittedRun?.sessionId === selectedId ? submittedRun.runId : detail?.active_run?.id ?? null;
  const liveState = live && live.sessionId === selectedId ? live : null;
  const isRunning = Boolean(liveState?.streaming) || Boolean(currentRunId);
  const currentMode: AssistantMode = detail?.session.mode ?? "manual";
  const composerValue = selectedId ? draftBySession[selectedId] ?? "" : "";
  const selectedSession = sessions.find((session) => session.id === selectedId);

  function errorTextFor(err: unknown): string {
    const info = classifyAssistantError(err);
    return t(info.key, info.detail ? { detail: info.detail } : undefined);
  }

  useEffect(() => {
    if (autoSelectedRef.current || selectedId) return;
    if (sessions.length > 0) {
      autoSelectedRef.current = true;
      setSelectedId(sessions[0].id);
    }
  }, [sessions, selectedId]);

  // 切换会话只重置当前页面的流状态，不取消后台运行；切回时从事件回放恢复。
  useEffect(() => {
    liveRef.current = null;
    setLive(null);
    setModeNotice("");
    setPageError("");
    setHelpOpen(false);
  }, [selectedId]);

  // 运行结束后（detail 中已无 active_run）清理临时流状态与乐观用户消息。
  useEffect(() => {
    if (!selectedId || currentRunId || !detail || detail.active_run) return;
    setOptimisticBySession((prev) => {
      if (!(selectedId in prev)) return prev;
      const next = { ...prev };
      delete next[selectedId];
      return next;
    });
    const current = liveRef.current;
    if (current && current.sessionId === selectedId && !current.streaming) {
      liveRef.current = null;
      setLive(null);
    }
  }, [selectedId, currentRunId, detail]);

  // 后端会在运行开始时把用户消息写入会话历史；一旦重取的历史里出现了新的用户消息，
  // 就移除乐观消息，避免与已持久化的同一条消息同时显示。
  useEffect(() => {
    if (!selectedId || !detail) return;
    const persistedUserMessages = detail.messages.filter((message) => message.role === "user").length;
    setOptimisticBySession((prev) => {
      const optimistic = prev[selectedId];
      if (
        !optimistic ||
        optimistic.baselineUserMessages === null ||
        persistedUserMessages <= optimistic.baselineUserMessages
      ) {
        return prev;
      }
      const next = { ...prev };
      delete next[selectedId];
      return next;
    });
  }, [selectedId, detail]);

  useEffect(() => {
    if (!selectedId || !currentRunId) return;
    const sessionId = selectedId;
    const runId = currentRunId;
    const controller = new AbortController();
    const initialLive: LiveState = {
      sessionId,
      runId,
      text: "",
      toolCalls: [],
      streaming: true,
      stopped: false,
      reconnectAttempt: 0,
      error: null,
    };
    liveRef.current = initialLive;
    setLive(initialLive);
    const matches = (prev: LiveState | null): prev is LiveState =>
      Boolean(prev && prev.sessionId === sessionId && prev.runId === runId);
    const patchLive = (fn: (prev: LiveState) => LiveState) => {
      const prev = liveRef.current;
      if (!matches(prev)) return;
      const next = fn(prev);
      liveRef.current = next;
      setLive(next);
    };
    const mergeCall = (existing: ToolCallView, patch: ToolCallView): ToolCallView => ({
      tool_call_id: patch.tool_call_id,
      tool_name: patch.tool_name ?? existing.tool_name,
      operation: patch.operation ?? existing.operation,
      arguments: patch.arguments !== undefined ? patch.arguments : existing.arguments,
      result: patch.result !== undefined ? patch.result : existing.result,
      error: patch.error !== undefined ? patch.error : existing.error,
      status: patch.status || existing.status,
    });
    const upsertCall = (call: ToolCallView) => {
      patchLive((prev) => {
        const index = prev.toolCalls.findIndex((item) => item.tool_call_id === call.tool_call_id);
        if (index === -1) return { ...prev, toolCalls: [...prev.toolCalls, call] };
        const next = [...prev.toolCalls];
        next[index] = mergeCall(next[index], call);
        return { ...prev, toolCalls: next };
      });
    };
    const handleEvent = (event: AssistantEvent) => {
      // 收到事件说明连接已恢复。
      patchLive((prev) => (prev.reconnectAttempt ? { ...prev, reconnectAttempt: 0 } : prev));
      switch (event.type) {
        case "message_delta": {
          const content = typeof event.payload.content === "string" ? event.payload.content : "";
          if (content) patchLive((prev) => ({ ...prev, text: prev.text + content }));
          break;
        }
        case "tool_call": {
          const payload = event.payload as unknown as ToolCallPayload;
          if (!payload?.tool_call_id) break;
          upsertCall({
            tool_call_id: payload.tool_call_id,
            tool_name: payload.tool_name,
            operation: payload.operation,
            arguments: payload.arguments,
            status: "requested",
          });
          break;
        }
        case "tool_result": {
          const payload = event.payload as unknown as ToolResultPayload;
          if (!payload?.tool_call_id) break;
          upsertCall({
            tool_call_id: payload.tool_call_id,
            tool_name: payload.tool_name,
            result: payload.result,
            error: payload.error,
            status: payload.status === "error" ? "error" : "completed",
          });
          break;
        }
        case "approval_required": {
          const card = event.payload as unknown as ApprovalCardData;
          if (!card?.approval_id) break;
          setCardsById((prev) => ({ ...prev, [card.approval_id]: { sessionId, card } }));
          setAnnouncement(tRef.current("assistant.approval.statusPending"));
          break;
        }
        case "approval_resolved": {
          const resolved = event.payload as unknown as ApprovalResolvedEvent;
          if (!resolved?.approval_id) break;
          setResolvedEvents((prev) => ({
            ...prev,
            [resolved.approval_id]: mergeResolvedEvent(prev[resolved.approval_id], resolved),
          }));
          if (resolved.card?.approval_id) {
            setCardsById((prev) => ({
              ...prev,
              [resolved.card!.approval_id]: { sessionId, card: resolved.card! },
            }));
          }
          break;
        }
        case "file_ready": {
          const payload = event.payload as unknown as FileReadyPayload;
          if (!payload?.path) break;
          const id = `${runId}:${payload.operation}:${payload.path}:${payload.query ?? ""}`;
          setFilesBySession((prev) => {
            const existing = prev[sessionId] ?? [];
            if (existing.some((file) => file.id === id)) return prev;
            const file: FileCardData = {
              id,
              operation: payload.operation,
              path: payload.path,
              query: payload.query,
              filename: filenameFor(payload),
            };
            return { ...prev, [sessionId]: [...existing, file] };
          });
          break;
        }
        case "secret_once": {
          const values = (event.payload.values ?? {}) as Record<string, string>;
          if (!values || Object.keys(values).length === 0) break;
          setSecretCards((prev) => {
            const rest = prev.filter((card) => !(card.sessionId === sessionId && card.runId === runId));
            return [...rest, { sessionId, runId, values }];
          });
          setSecretDismissed((prev) => {
            if (!prev[sessionId]) return prev;
            const next = { ...prev };
            delete next[sessionId];
            return next;
          });
          break;
        }
        case "error": {
          const code = typeof event.payload.code === "string" ? event.payload.code : "error";
          const message = typeof event.payload.message === "string" ? event.payload.message : "";
          setRunErrors((prev) => ({ ...prev, [sessionId]: { code, message } }));
          patchLive((prev) => ({ ...prev, error: { code, message } }));
          break;
        }
        case "done": {
          const status = typeof event.payload.status === "string" ? event.payload.status : "";
          patchLive((prev) => ({ ...prev, streaming: false, doneStatus: status }));
          setSubmittedRun((prev) => (prev && prev.sessionId === sessionId ? null : prev));
          if (status === "failed") {
            setRunErrors((prev) => (prev[sessionId] ? prev : { ...prev, [sessionId]: { code: "runner_error", message: "" } }));
          }
          void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
          void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
          break;
        }
        default:
          break;
      }
    };
    subscribeRun(sessionId, {
      after: 0,
      signal: controller.signal,
      reconnectDelayMs: 600,
      onEvent: handleEvent,
      onReconnect: (attempt) => {
        patchLive((prev) => ({ ...prev, reconnectAttempt: attempt }));
      },
      onError: (err) => {
        if (controller.signal.aborted) return;
        const info = classifyAssistantError(err);
        if (info.status === 404 || info.status === 409) {
          patchLive((prev) => ({ ...prev, streaming: false }));
          setSubmittedRun((prev) => (prev && prev.sessionId === sessionId ? null : prev));
          void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
          void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
          return;
        }
        const text = tRef.current(info.key, info.detail ? { detail: info.detail } : undefined);
        const runError = { text, retryable: false };
        setRunErrors((prev) => ({ ...prev, [sessionId]: runError }));
        patchLive((prev) => ({ ...prev, streaming: false, error: runError }));
      },
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      const text = tRef.current(
        classifyAssistantError(err).key,
      );
      setRunErrors((prev) => ({ ...prev, [sessionId]: { text, retryable: false } }));
      patchLive((prev) => ({ ...prev, streaming: false, error: { text, retryable: false } }));
    });
    return () => controller.abort();
  }, [selectedId, currentRunId, queryClient]);

  const approvalEntries = useMemo<ApprovalCardEntry[]>(() => {
    const merged = new Map<string, ApprovalCardData>();
    for (const card of detail?.cards ?? []) merged.set(card.approval_id, card);
    for (const entry of Object.values(cardsById)) {
      if (entry.sessionId === selectedId) merged.set(entry.card.approval_id, entry.card);
    }
    const approvalsById = new Map((detail?.approvals ?? []).map((approval) => [approval.id, approval]));
    return Array.from(merged.values()).map((card) => ({
      card,
      approval: approvalsById.get(card.approval_id),
      resolved: resolvedEvents[card.approval_id],
    }));
  }, [detail, cardsById, resolvedEvents, selectedId]);

  const pendingCount = useMemo(() => {
    if (!selectedId) return 0;
    const nowMs = Date.now();
    const ids = new Set<string>();
    for (const entry of approvalEntries) {
      const status =
        entry.resolved?.status ??
        (entry.approval && entry.approval.status !== "pending" ? entry.approval.status : undefined) ??
        entry.card.status ??
        entry.approval?.status ??
        "pending";
      if (
        status === "pending" &&
        !expiredLocally.has(entry.card.approval_id) &&
        !(Date.parse(entry.card.expires_at) <= nowMs)
      ) {
        ids.add(entry.card.approval_id);
      }
    }
    for (const approval of detail?.approvals ?? []) {
      if (
        approval.status === "pending" &&
        !expiredLocally.has(approval.id) &&
        !(Date.parse(approval.expires_at) <= nowMs)
      ) {
        ids.add(approval.id);
      }
    }
    return ids.size;
  }, [selectedId, approvalEntries, detail?.approvals, expiredLocally]);

  useEffect(() => {
    if (!selectedId || !detail) return;
    setPendingBySession((prev) => (prev[selectedId] === pendingCount ? prev : { ...prev, [selectedId]: pendingCount }));
  }, [selectedId, pendingCount, detail]);

  useEffect(() => {
    setDocumentTitleBadge(pendingCount);
    return () => setDocumentTitleBadge(0);
  }, [pendingCount]);

  useEffect(() => {
    if (embedded) return;
    const appName = t("app.name");
    const label = t("nav.assistant");
    document.title = pendingCount > 0 ? `(${pendingCount}) ${label} · ${appName}` : `${label} · ${appName}`;
    return () => {
      document.title = appName;
    };
    // t 随 lang 变化，用 lang 触发标题刷新。
  }, [embedded, pendingCount, lang]);

  const previewBySession = useMemo(() => {
    if (!selectedId) return {};
    const preview = previewFor(detail);
    return preview ? { [selectedId]: preview } : {};
  }, [selectedId, detail]);

  const fileCards = selectedId ? filesBySession[selectedId] ?? [] : [];
  const secretCardForSelected = selectedId
    ? secretCards.filter((card) => card.sessionId === selectedId).at(-1) ?? null
    : null;
  const showSecretLostHint = Boolean(
    selectedId &&
      !secretCardForSelected &&
      !secretDismissed[selectedId] &&
      detail &&
      sessionHasHiddenSecret(detail),
  );
  const currentError = liveState?.error ?? (selectedId ? runErrors[selectedId] ?? null : null);
  const lastMessage = selectedId ? lastMessageBySession[selectedId] ?? "" : "";
  const runningIds = selectedId && isRunning ? [selectedId] : [];

  async function createSession(): Promise<string | null> {
    setCreating(true);
    setPageError("");
    try {
      const created = await createAssistantSession({ mode: "manual" });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", created.id], {
        session: created,
        messages: [],
        approvals: [],
        cards: [],
      });
      setSelectedId(created.id);
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      return created.id;
    } catch (err) {
      setPageError(errorTextFor(err));
      return null;
    } finally {
      setCreating(false);
    }
  }

  async function renameSession(id: string, title: string) {
    setPageError("");
    try {
      const updated = await updateAssistantSession(id, { title });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", id], (old) =>
        old ? { ...old, session: { ...old.session, title: updated.title, updated_at: updated.updated_at } } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      setPageError(errorTextFor(err));
    }
  }

  async function removeSession(id: string) {
    setPageError("");
    try {
      await deleteAssistantSession(id);
      setSubmittedRun((prev) => (prev?.sessionId === id ? null : prev));
      if (liveRef.current?.sessionId === id) {
        liveRef.current = null;
        setLive(null);
      }
      if (selectedId === id) {
        const next = sessions.find((session) => session.id !== id)?.id ?? null;
        setSelectedId(next);
      }
      queryClient.removeQueries({ queryKey: ["assistant-session", id] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      setPageError(errorTextFor(err));
    }
  }

  async function sendMessage(contentOverride?: string) {
    if (!selectedId) return;
    if (sendingRef.current) return;
    const content = contentOverride ?? draftBySession[selectedId] ?? "";
    if (!content.trim()) return;
    const baselineUserMessages = detail
      ? detail.messages.filter((message) => message.role === "user").length
      : null;
    sendingRef.current = true;
    setSending(true);
    setPageError("");
    try {
      const started = await startAssistantMessage(selectedId, content);
      setDraftBySession((prev) => ({ ...prev, [selectedId]: "" }));
      setOptimisticBySession((prev) => ({
        ...prev,
        [selectedId]: { content, baselineUserMessages },
      }));
      setLastMessageBySession((prev) => ({ ...prev, [selectedId]: content }));
      setSubmittedRun({ sessionId: selectedId, runId: started.run_id });
      setStoppedBySession((prev) => ({ ...prev, [selectedId]: false }));
      setStoppedTranscripts((prev) => {
        if (!(selectedId in prev)) return prev;
        const next = { ...prev };
        delete next[selectedId];
        return next;
      });
      setModeNotice("");
      setRunErrors((prev) => {
        if (!(selectedId in prev)) return prev;
        const next = { ...prev };
        delete next[selectedId];
        return next;
      });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
    } catch (err) {
      setPageError(errorTextFor(err));
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } finally {
      sendingRef.current = false;
      setSending(false);
    }
  }

  async function stopRun() {
    if (!selectedId) return;
    setStopping(true);
    setPageError("");
    try {
      await cancelAssistantRun(selectedId);
      const currentLive =
        liveRef.current && liveRef.current.sessionId === selectedId ? liveRef.current : null;
      if (currentLive) {
        setStoppedTranscripts((prev) => ({
          ...prev,
          [selectedId]: { text: currentLive.text, toolCalls: currentLive.toolCalls },
        }));
      }
      setStoppedBySession((prev) => ({ ...prev, [selectedId]: true }));
      const latest = liveRef.current;
      if (latest && latest.sessionId === selectedId) {
        const stopped = { ...latest, stopped: true };
        liveRef.current = stopped;
        setLive(stopped);
      }
    } catch (err) {
      setPageError(errorTextFor(err));
    } finally {
      setStopping(false);
    }
  }

  async function handleDecision(id: string, input: ApprovalDecisionInput) {
    try {
      const dto = await decideAssistantApproval(id, input);
      const resolved: ApprovalResolvedEvent = {
        approval_id: id,
        status: dto.status,
        decided_by: dto.decided_by,
        risk_score: dto.risk_score,
        risk_level: dto.risk_level,
        reason: dto.reason,
        expires_at: dto.expires_at,
        decided_at: dto.decided_at,
        executed_at: dto.executed_at,
        http_status: dto.http_status,
      };
      setResolvedEvents((prev) => ({ ...prev, [id]: mergeResolvedEvent(prev[id], resolved) }));
      setExpiredLocally((prev) => {
        if (!prev.has(id)) return prev;
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      throw err;
    } finally {
      composerRef.current?.focus();
    }
  }

  async function applyMode(next: AssistantMode) {
    if (!selectedId) return;
    const previousMode = detail?.session.mode ?? "manual";
    const wasRunning = isRunning;
    setUpdatingMode(true);
    setPageError("");
    try {
      const updated = await updateAssistantSession(selectedId, { mode: next });
      queryClient.setQueryData<AssistantSessionDetail>(["assistant-session", selectedId], (old) =>
        old ? { ...old, session: { ...old.session, ...updated } } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      setModeNotice(
        wasRunning && previousMode !== next
          ? t("assistant.mode.changeDuringRun", { mode: t(MODE_KEYS[previousMode]) })
          : "",
      );
    } catch (err) {
      setPageError(errorTextFor(err));
    } finally {
      setUpdatingMode(false);
    }
  }

  function handleModeChange(next: AssistantMode) {
    if (!selectedId || next === currentMode) return;
    if (next === "full_auto") {
      setPendingMode(next);
      return;
    }
    void applyMode(next);
  }

  async function pickSample(sample: string) {
    let sessionId = selectedId;
    if (!sessionId) sessionId = await createSession();
    if (!sessionId) return;
    setDraftBySession((prev) => ({ ...prev, [sessionId as string]: sample }));
    composerRef.current?.focus();
  }

  function download(file: FileCardData) {
    const url = file.path + (file.query ? (file.path.includes("?") ? "&" : "?") + file.query : "");
    void downloadFile(url, file.filename).catch((err) => setPageError(errorTextFor(err)));
  }

  const stoppedTranscript = selectedId ? stoppedTranscripts[selectedId] : undefined;
  let displayLive: LiveRunView | null = liveState;
  if (!displayLive && stoppedTranscript && selectedId && stoppedBySession[selectedId]) {
    const retainedInHistory =
      stoppedTranscript.text !== "" &&
      (detail?.messages ?? []).some(
        (message) => message.role === "assistant" && (message.content ?? "").includes(stoppedTranscript.text),
      );
    if (!retainedInHistory && (stoppedTranscript.text || stoppedTranscript.toolCalls.length > 0)) {
      displayLive = {
        runId: "stopped",
        text: stoppedTranscript.text,
        toolCalls: stoppedTranscript.toolCalls,
        streaming: false,
        stopped: true,
      };
    }
  }

  const modelLabel = config?.service_model_id
    ? config.service_model_name
      ? `${config.service_model_name} (#${config.service_model_id})`
      : `#${config.service_model_id}`
    : t("assistant.top.notConfigured");

  const sessionListProps = {
    sessions,
    selectedId,
    pendingBySession,
    previewBySession,
    runningIds,
    creating,
    hasMore: Boolean(sessionsQuery.hasNextPage),
    loadingMore: sessionsQuery.isFetchingNextPage,
    onSelect: setSelectedId,
    onCreate: () => createSession(),
    onLoadMore: () => sessionsQuery.fetchNextPage(),
    onRename: renameSession,
    onDelete: removeSession,
  };

  const statusText = config
    ? config.enabled
      ? config.ready
        ? t("assistant.top.ready")
        : t("assistant.top.notReady")
      : t("assistant.top.disabled")
    : "";
  const statusTone =
    config && config.enabled
      ? config.ready
        ? "text-emerald-700 dark:text-emerald-400"
        : "text-amber-700 dark:text-amber-400"
      : "text-red-600 dark:text-red-400";
  const statusDotTone =
    config && config.enabled ? (config.ready ? "bg-emerald-500" : "bg-amber-500") : "bg-red-500";

  return (
    <section
      className={
        embedded
          ? compact
            ? "flex h-full min-h-0 flex-col"
            : "flex h-full min-h-0 flex-col gap-3 px-4 pb-4 pt-3 sm:px-6"
          : "flex h-[calc(100vh-7rem)] min-h-[560px] flex-col gap-3"
      }
    >
      <header
        className={
          embedded
            ? compact
              ? "flex shrink-0 items-center gap-2 bg-surface px-3 py-1.5"
              : "flex shrink-0 flex-wrap items-center gap-2"
            : "flex flex-wrap items-start justify-between gap-3"
        }
      >
        {!embedded ? (
          <div className="min-w-0">
            <h1 className="text-2xl font-semibold tracking-tight text-slate-900">{t("nav.assistant")}</h1>
            <p className="mt-1 text-sm text-slate-500">{t("assistant.description")}</p>
          </div>
        ) : null}
        <div
          className={
            embedded
              ? compact
                ? "flex min-w-0 flex-1 items-center gap-2"
                : "flex min-w-0 flex-1 flex-wrap items-center gap-2"
              : "flex flex-wrap items-center gap-2"
          }
        >
          <div
            className="flex min-w-0 items-center gap-1.5 rounded-full border border-line bg-surface-muted/60 py-1 pl-2.5 pr-2.5 text-xs"
            title={`${t("assistant.top.model")}: ${modelLabel}`}
          >
            {config ? (
              <span
                aria-hidden="true"
                className={clsx("h-1.5 w-1.5 shrink-0 rounded-full", statusDotTone)}
              />
            ) : null}
            <span className="sr-only">{t("assistant.top.model")}: </span>
            <span className="min-w-0 truncate font-medium text-slate-800">{modelLabel}</span>
            {config ? (
              <>
                <span aria-hidden="true" className="mx-0.5 h-3 w-px shrink-0 bg-line" />
                <span className={clsx("shrink-0 text-[11px] font-medium", statusTone)}>{statusText}</span>
              </>
            ) : null}
          </div>
          {pendingCount > 0 ? (
            <span data-testid="pending-badge" className="inline-flex shrink-0 items-center">
              <Badge tone="amber">
                <AlertIcon className="h-3 w-3 shrink-0" />
                {t("assistant.sessions.pending", { count: pendingCount })}
              </Badge>
            </span>
          ) : null}
          <div className="ml-auto flex shrink-0 items-center gap-1">
            {compact ? (
              <ToolbarIconButton
                primary
                label={t("assistant.newSession")}
                onClick={() => void createSession()}
                disabled={creating}
              >
                <PlusIcon className="h-4 w-4 shrink-0" />
              </ToolbarIconButton>
            ) : null}
            <ToolbarIconButton
              label={t("assistant.sessionsOpen")}
              onClick={() => setMobileSessionsOpen(true)}
              className={compact ? undefined : "hidden md:inline-flex"}
            >
              <SessionsIcon />
            </ToolbarIconButton>
            <span
              aria-hidden="true"
              className={clsx("mx-0.5 h-5 w-px bg-line", compact ? "" : "hidden md:block")}
            />
            <ToolbarIconButton label={t("assistant.top.settings")} onClick={() => setSettingsOpen(true)}>
              <SettingsIcon />
            </ToolbarIconButton>
            <ToolbarIconButton
              label={t("assistant.top.help")}
              controls="assistant-help"
              expanded={helpOpen}
              onClick={() => setHelpOpen((open) => !open)}
            >
              <HelpIcon />
            </ToolbarIconButton>
          </div>
        </div>
      </header>

      {compact && selectedSession ? (
        <div className="flex shrink-0 items-center gap-2 border-y border-line bg-surface-muted/40 px-3 py-1.5">
          <h2
            className="min-w-0 flex-1 truncate text-xs font-medium text-slate-700"
            title={selectedSession.title || t("assistant.untitled")}
          >
            {selectedSession.title || t("assistant.untitled")}
          </h2>
          {isRunning ? (
            <span className="flex shrink-0 items-center gap-1 text-[11px] font-medium text-blue-700 dark:text-blue-300">
              <span
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-blue-500 motion-safe:animate-pulse"
              />
              {t("assistant.sessions.running")}
            </span>
          ) : null}
        </div>
      ) : null}

      <p className="sr-only" role="status" aria-live="assertive">
        {announcement}
      </p>

      {currentMode === "full_auto" ||
      currentMode === "auto_review" ||
      modeNotice ||
      helpOpen ||
      sessionsQuery.isError ? (
        <div className={compact ? "shrink-0 space-y-2 px-3 pt-2" : "shrink-0 space-y-2"}>
          {currentMode === "full_auto" ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs font-medium text-red-800"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{t("assistant.mode.fullAutoBanner")}</span>
            </p>
          ) : null}
          {currentMode === "auto_review" ? (
            <p
              role="status"
              className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{t("assistant.mode.autoReviewBanner")}</span>
            </p>
          ) : null}
          {modeNotice ? (
            <p
              role="status"
              className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
            >
              <InfoIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{modeNotice}</span>
            </p>
          ) : null}
          {helpOpen ? (
            <div
              id="assistant-help"
              role="region"
              aria-label={t("assistant.top.helpTitle")}
              className="rounded-xl border border-line bg-surface-muted/60 p-3 text-xs leading-relaxed text-slate-600 shadow-sm"
            >
              <h2 className="flex items-center gap-1.5 font-semibold text-slate-800">
                <InfoIcon className="h-3.5 w-3.5 shrink-0 text-blue-600 dark:text-blue-300" />
                {t("assistant.top.helpTitle")}
              </h2>
              <p className="mt-1.5">{t("assistant.top.helpText")}</p>
              <p className="mt-1 text-slate-500">{t("assistant.mode.manualHint")}</p>
            </div>
          ) : null}
          {sessionsQuery.isError ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>
                {t("assistant.err.network")}{" "}
                <button
                  type="button"
                  className="inline-flex min-h-9 items-center font-medium underline"
                  onClick={() => void sessionsQuery.refetch()}
                >
                  {t("assistant.settings.retry")}
                </button>
              </span>
            </p>
          ) : null}
        </div>
      ) : null}

      <div className={compact ? "flex min-h-0 flex-1" : "flex min-h-0 flex-1 gap-4"}>
        {compact ? null : (
          <aside className="hidden w-[260px] flex-col overflow-hidden rounded-2xl border border-line bg-surface md:flex">
            <SessionList {...sessionListProps} />
          </aside>
        )}

        <div
          className={clsx(
            "flex min-h-0 min-w-0 flex-1 flex-col bg-surface",
            !compact && "overflow-hidden rounded-2xl border border-line",
          )}
        >
          {configQuery.isError ? (
            <div className="mx-3 mt-3 shrink-0 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700">
              <p role="alert">{t("assistant.settings.loadFailed")}</p>
              <button
                type="button"
                className="mt-1 inline-flex min-h-9 items-center font-medium underline"
                onClick={() => void configQuery.refetch()}
              >
                {t("assistant.settings.retry")}
              </button>
            </div>
          ) : null}

          {config && !config.ready ? (
            <div className="mx-3 mt-3 shrink-0 rounded-xl border border-amber-200 bg-amber-50/50 p-3 text-xs text-amber-900">
              <h2 className="font-semibold">{t("assistant.guide.title")}</h2>
              <p className="mt-1">{t("assistant.guide.intro")}</p>
              <ol className="mt-1 list-decimal space-y-0.5 pl-4">
                <li>{t("assistant.guide.step1")}</li>
                <li>{t("assistant.guide.step2")}</li>
                <li>{t("assistant.guide.step3")}</li>
                <li>{t("assistant.guide.step4")}</li>
              </ol>
              <div className="mt-2 flex flex-wrap gap-2">
                <Button size="sm" className="min-h-11" onClick={() => setSettingsOpen(true)}>
                  {t("assistant.guide.openSettings")}
                </Button>
                <a
                  href="/ui/service-models"
                  className="inline-flex min-h-11 items-center rounded-lg border border-line bg-surface px-2.5 text-xs font-medium text-slate-700 hover:bg-surface-hover"
                >
                  {t("assistant.guide.createModel")}
                </a>
              </div>
            </div>
          ) : null}

          {!selectedId ? (
            <div className="min-h-0 flex-1 overflow-y-auto p-4">
              <div className="mx-auto max-w-2xl space-y-4">
                <div className="rounded-2xl border border-line bg-surface-muted/40 p-4">
                  <h2 className="text-base font-semibold text-slate-900">
                    {sessions.length === 0
                      ? t("assistant.empty.noSessionsTitle")
                      : t("assistant.composer.newSessionHint")}
                  </h2>
                  {sessions.length === 0 ? (
                    <p className="mt-1 text-sm text-slate-500">{t("assistant.empty.noSessionsHint")}</p>
                  ) : null}
                </div>
                <div>
                  <h3 className="text-sm font-semibold text-slate-800">{t("assistant.empty.samplesTitle")}</h3>
                  <div className={clsx("mt-2 grid gap-2", !compact && "sm:grid-cols-2")}>
                    {SAMPLE_KEYS.map((key) => (
                      <button
                        key={key}
                        type="button"
                        onClick={() => void pickSample(t(key))}
                        className="min-h-11 rounded-xl border border-line bg-surface px-3 py-2 text-left text-sm text-slate-700 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover"
                      >
                        {t(key)}
                      </button>
                    ))}
                  </div>
                </div>
                <details
                  open={!compact}
                  className="group rounded-2xl border border-line bg-surface-muted/30"
                >
                  <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-4 py-2 text-sm font-semibold text-slate-800 [&::-webkit-details-marker]:hidden">
                    {t("assistant.empty.aboutTitle")}
                    <svg
                      viewBox="0 0 20 20"
                      aria-hidden="true"
                      className="h-4 w-4 shrink-0 text-slate-500 motion-safe:transition-transform group-open:rotate-180"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="1.6"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    >
                      <path d="M5.5 8l4.5 4.5L14.5 8" />
                    </svg>
                  </summary>
                  <div
                    className={clsx(
                      "grid gap-3 px-4 pb-4 text-xs text-slate-600",
                      !compact && "sm:grid-cols-3",
                    )}
                  >
                    <div>
                      <h3 className="font-semibold text-emerald-700">{t("assistant.empty.canTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.can1")}</li>
                        <li>{t("assistant.empty.can2")}</li>
                        <li>{t("assistant.empty.can3")}</li>
                        <li>{t("assistant.empty.can4")}</li>
                      </ul>
                    </div>
                    <div>
                      <h3 className="font-semibold text-red-700">{t("assistant.empty.limitsTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.limit1")}</li>
                        <li>{t("assistant.empty.limit2")}</li>
                        <li>{t("assistant.empty.limit3")}</li>
                        <li>{t("assistant.empty.limit4")}</li>
                      </ul>
                    </div>
                    <div>
                      <h3 className="font-semibold text-slate-700">{t("assistant.empty.dataTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.data1")}</li>
                        <li>{t("assistant.empty.data2")}</li>
                        <li>{t("assistant.empty.data3")}</li>
                      </ul>
                    </div>
                  </div>
                </details>
              </div>
            </div>
          ) : detailQuery.isLoading && !detail ? (
            <p className="flex-1 py-10 text-center text-sm text-slate-500">{t("common.loading")}</p>
          ) : detailQuery.isError && !detail ? (
            <div className="flex-1 p-4 text-sm text-red-700">
              <p role="alert">{t("assistant.err.notFound")}</p>
              <button
                type="button"
                className="mt-2 inline-flex min-h-11 items-center font-medium underline"
                onClick={() => void detailQuery.refetch()}
              >
                {t("assistant.settings.retry")}
              </button>
            </div>
          ) : (
            <MessageList
              compact={compact}
              history={detail?.messages ?? []}
              threadKey={selectedId}
              optimisticUser={selectedId ? optimisticBySession[selectedId]?.content ?? null : null}
              live={displayLive}
              runError={currentError}
              stopped={Boolean(selectedId && stoppedBySession[selectedId])}
              onRetryLast={lastMessage ? () => void sendMessage(lastMessage) : undefined}
              samples={SAMPLE_KEYS.map((sample) => t(sample))}
              onPickSample={(text) => void pickSample(text)}
              approvals={approvalEntries}
              onDecision={handleDecision}
              onApprovalExpired={(id) =>
                setExpiredLocally((prev) => {
                  if (prev.has(id)) return prev;
                  const next = new Set(prev);
                  next.add(id);
                  return next;
                })
              }
              files={fileCards}
              onDownload={download}
              secretCard={secretCardForSelected}
              onCloseSecret={() => {
                if (!selectedId) return;
                setSecretDismissed((prev) => ({ ...prev, [selectedId]: true }));
                setSecretCards((prev) => prev.filter((card) => card.sessionId !== selectedId));
              }}
              showSecretLostHint={showSecretLostHint}
              streaming={Boolean(liveState?.streaming)}
            />
          )}

          {pageError ? (
            <p
              role="alert"
              className="mx-3 mb-2 shrink-0 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
            >
              {pageError}
            </p>
          ) : null}

          <div
            className={clsx(
              "shrink-0 border-t border-line bg-surface",
              compact ? "px-3 py-2.5" : "px-4 py-3",
            )}
          >
            <div className={compact ? undefined : "mx-auto w-full max-w-3xl"}>
              {!selectedId ? (
                <p className="mb-2 text-xs text-slate-500">{t("assistant.composer.newSessionHint")}</p>
              ) : !config?.enabled ? (
                <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.disabled")}</p>
              ) : !config?.ready ? (
                <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.notReady")}</p>
              ) : null}
              <div className="rounded-xl border border-line bg-surface shadow-sm transition-colors focus-within:border-blue-500 focus-within:ring-2 focus-within:ring-blue-500/20">
                <textarea
                  ref={composerRef}
                  aria-label={t("assistant.composer.placeholder")}
                  placeholder={t("assistant.composer.placeholder")}
                  value={composerValue}
                  rows={2}
                  disabled={!selectedId}
                  onChange={(event) => {
                    if (!selectedId) return;
                    const value = event.target.value;
                    setDraftBySession((prev) => ({ ...prev, [selectedId]: value }));
                  }}
                  onCompositionStart={() => {
                    composingRef.current = true;
                  }}
                  onCompositionEnd={() => {
                    composingRef.current = false;
                  }}
                  onKeyDown={(event) => {
                    if (event.key !== "Enter" || event.shiftKey) return;
                    if (composingRef.current || event.nativeEvent.isComposing || event.keyCode === 229) return;
                    event.preventDefault();
                    if (!isRunning && ready && !sending && composerValue.trim()) void sendMessage();
                  }}
                  className="block min-h-[56px] w-full resize-none rounded-t-xl bg-transparent px-3 py-2.5 text-sm text-slate-900 placeholder:text-slate-400 outline-none disabled:cursor-not-allowed disabled:opacity-60"
                />
                <div className="flex items-center gap-2 border-t border-line/70 px-2 py-1.5">
                  <label className="flex shrink-0 items-center gap-1.5 text-xs text-slate-500">
                    <span className="hidden shrink-0 min-[420px]:inline">{t("assistant.mode.label")}</span>
                    <Select
                      aria-label={t("assistant.mode.label")}
                      title={
                        currentMode === "manual"
                          ? t("assistant.mode.manualHint")
                          : t(MODE_KEYS[currentMode])
                      }
                      className="h-9 w-auto max-w-[8.5rem] rounded-lg border-line bg-surface-muted/40 px-2 py-0 text-xs"
                      value={currentMode}
                      disabled={!selectedId || updatingMode}
                      onChange={(event) => handleModeChange(event.target.value as AssistantMode)}
                    >
                      {ASSISTANT_MODES.map((mode) => (
                        <option key={mode} value={mode}>
                          {t(MODE_KEYS[mode])}
                        </option>
                      ))}
                    </Select>
                  </label>
                  <span
                    className="min-w-0 flex-1 truncate text-[11px] text-slate-500"
                    title={t("assistant.composer.hint")}
                  >
                    {t("assistant.composer.hint")}
                  </span>
                  <div className="flex shrink-0 items-center gap-1.5">
                    {isRunning ? (
                      <Button
                        variant="secondary"
                        size="none"
                        className="inline-flex h-9 items-center gap-1.5 rounded-lg px-3 text-xs font-medium"
                        onClick={() => void stopRun()}
                        disabled={stopping}
                      >
                        <StopIcon className="h-4 w-4 shrink-0" />
                        <span>{t("assistant.composer.stop")}</span>
                      </Button>
                    ) : null}
                    <Button
                      size="none"
                      className="inline-flex h-9 items-center gap-1.5 rounded-lg px-3 text-xs font-medium"
                      onClick={() => void sendMessage()}
                      disabled={!selectedId || isRunning || sending || !ready || composerValue.trim() === ""}
                    >
                      <SendIcon className="h-4 w-4 shrink-0" />
                      <span>{t("assistant.composer.send")}</span>
                    </Button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <Drawer open={mobileSessionsOpen} title={t("assistant.sessionsOpen")} onClose={() => setMobileSessionsOpen(false)}>
        <SessionList
          {...sessionListProps}
          hideTitle
          onCreate={async () => {
            const id = await createSession();
            if (id) setMobileSessionsOpen(false);
          }}
          onSelect={(id) => {
            setSelectedId(id);
            setMobileSessionsOpen(false);
          }}
        />
      </Drawer>

      <SettingsDrawer open={settingsOpen} onClose={() => setSettingsOpen(false)} />

      <ConfirmDialog
        open={pendingMode !== null}
        title={t("assistant.mode.fullAutoConfirmTitle")}
        description={t("assistant.mode.fullAutoConfirmText")}
        confirmLabel={t("assistant.mode.fullAutoConfirm")}
        danger
        busy={updatingMode}
        onCancel={() => setPendingMode(null)}
        onConfirm={() => {
          const next = pendingMode;
          setPendingMode(null);
          if (next) void applyMode(next);
        }}
      />
    </section>
  );
}
