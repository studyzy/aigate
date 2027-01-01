import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";

import { useI18n } from "@/i18n";
import {
  cancelAssistantRun,
  classifyAssistantError,
  decideAssistantApproval,
  startAssistantMessage,
  type AssistantEvent,
  type AssistantSessionDetail,
  type ApprovalDecisionInput,
  type ApprovalResolvedEvent,
  type SecretOncePayload,
  type TimelineItem,
} from "@/lib/assistantApi";
import { subscribeRun } from "@/lib/assistantSse";
import {
  applyAssistantEvents,
  applyStoppedOverlay,
  buildStoppedSnapshot,
  shouldApplyTimelineEvent,
  timelineEventSeq,
} from "@/lib/assistantTimeline";
import type { SecretCardData } from "./TimelineList";

type OptimisticUserMessage = { content: string; baselineUserMessages: number | null };
type StoppedSnapshot = { runId: string; items: TimelineItem[] };

const NO_EVENTS: AssistantEvent[] = [];
const NO_SECRETS: SecretCardData[] = [];
const NO_DISMISSED: Set<string> = new Set();
const NO_TIMELINE: TimelineItem[] = [];

/** approvalRunIdFromItems 查找审批条目所属 run，用于给合成 approval_resolved 事件补 run_id。 */
function approvalRunIdFromItems(items: TimelineItem[], approvalId: string): string | undefined {
  for (const item of items) {
    if (!item.approval) continue;
    const cardId = item.approval.card?.approval_id;
    const viewId = item.approval.approval?.id;
    if (item.approval_id === approvalId || cardId === approvalId || viewId === approvalId) {
      return item.run_id;
    }
  }
  return undefined;
}

export interface AssistantRunState {
  currentRunId: string | null;
  isActiveRun: boolean;
  streaming: boolean;
  reconnectAttempt: number;
  sending: boolean;
  stopping: boolean;
  displayItems: TimelineItem[];
  pendingCount: number;
  pendingBySession: Record<string, number>;
  currentSecrets: SecretCardData[];
  currentDismissed: Set<string>;
  lastUserMessage: string;
  runningIds: string[];
  optimisticUser: string | null;
  stopped: boolean;
  announcement: string;
  sendMessage: (contentOverride?: string) => Promise<void>;
  stopRun: () => Promise<void>;
  handleDecision: (id: string, input: ApprovalDecisionInput) => Promise<void>;
  closeSecret: (key: string) => void;
  handleApprovalExpired: (id: string) => void;
  resetSessionState: (id: string) => void;
}

/** useAssistantRun 管理助手的运行态：SSE 订阅、叠加事件、乐观消息、停止快照、审批与一次性明文。 */
export function useAssistantRun({
  selectedId,
  detail,
  draft,
  clearDraft,
  onError,
  onFocusComposer,
  onMessageSent,
}: {
  selectedId: string | null;
  detail: AssistantSessionDetail | undefined;
  draft: string;
  clearDraft: (sessionId: string) => void;
  onError: (message: string) => void;
  onFocusComposer: () => void;
  onMessageSent?: () => void;
}): AssistantRunState {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const tRef = useRef(t);
  tRef.current = t;
  const sendingRef = useRef(false);
  const cursorRef = useRef(0);
  const lastAppliedSeqRef = useRef(0);
  const subscribedRunRef = useRef<{ sessionId: string; runId: string } | null>(null);
  const overlayBySessionRef = useRef<Record<string, AssistantEvent[]>>({});
  const lastActiveRunBySessionRef = useRef<Record<string, string | null>>({});
  const lastAppliedScopeRef = useRef<{ sessionId: string; runId: string | null } | null>(null);
  const submittedRunRef = useRef<{ sessionId: string; runId: string } | null>(null);
  const itemsForSessionRef = useRef<{ sessionId: string | null; items: TimelineItem[] }>({
    sessionId: null,
    items: NO_TIMELINE,
  });

  const [optimisticBySession, setOptimisticBySession] = useState<Record<string, OptimisticUserMessage>>({});
  const [submittedRun, setSubmittedRun] = useState<{ sessionId: string; runId: string } | null>(null);
  const [overlayBySession, setOverlayBySession] = useState<Record<string, AssistantEvent[]>>({});
  const [secretsBySession, setSecretsBySession] = useState<Record<string, SecretCardData[]>>({});
  const [dismissedBySession, setDismissedBySession] = useState<Record<string, Set<string>>>({});
  const [stoppedBySession, setStoppedBySession] = useState<Record<string, boolean>>({});
  const [stoppedSnapshotBySession, setStoppedSnapshotBySession] = useState<Record<string, StoppedSnapshot>>({});
  const [expiredLocally, setExpiredLocally] = useState<Set<string>>(new Set());
  const [streaming, setStreaming] = useState(false);
  const [reconnectAttempt, setReconnectAttempt] = useState(0);
  const [pendingBySession, setPendingBySession] = useState<Record<string, number>>({});
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [announcement, setAnnouncement] = useState("");

  overlayBySessionRef.current = overlayBySession;
  submittedRunRef.current = submittedRun;

  const submittedRunId = submittedRun?.sessionId === selectedId ? submittedRun.runId : null;
  const detailActiveRunId = detail?.active_run?.id ?? null;
  const currentRunId = submittedRunId ?? detailActiveRunId;
  const subscribeTargetRunId =
    detailActiveRunId && (!submittedRunId || submittedRunId === detailActiveRunId)
      ? detailActiveRunId
      : null;
  const activeRunCursor = detail?.active_run?.last_event_seq ?? 0;
  const isActiveRun = Boolean(currentRunId) || streaming;

  function errorTextFor(err: unknown): string {
    const info = classifyAssistantError(err);
    return t(info.key, info.detail ? { detail: info.detail } : undefined);
  }

  // 详情刷新时推进游标并裁剪已应用或属于已消失 run 的叠加事件；无 seq 的合成事件保留。
  useEffect(() => {
    if (!selectedId || !detail) return;
    const run = detail.active_run;
    const newRunId = run?.id ?? null;
    const cursor = run?.last_event_seq ?? 0;
    cursorRef.current = cursor;
    const prevRunId = lastActiveRunBySessionRef.current[selectedId] ?? null;
    lastActiveRunBySessionRef.current[selectedId] = newRunId;
    const currentEvents = overlayBySessionRef.current[selectedId] ?? NO_EVENTS;
    let kept: AssistantEvent[];
    if (newRunId !== prevRunId) {
      kept = newRunId ? NO_EVENTS : currentEvents.filter((event) => event.run_id !== prevRunId);
    } else {
      kept = currentEvents.filter((event) => shouldApplyTimelineEvent(event, cursor, 0));
    }
    if (kept.length !== currentEvents.length) {
      setOverlayBySession((prev) => {
        if (!(selectedId in prev)) return prev;
        if (kept.length === 0) {
          const next = { ...prev };
          delete next[selectedId];
          return next;
        }
        return { ...prev, [selectedId]: kept };
      });
    }
    let maxApplied = 0;
    for (const event of kept) {
      const seq = timelineEventSeq(event);
      if (seq !== undefined && seq > maxApplied) maxApplied = seq;
    }
    const scope = lastAppliedScopeRef.current;
    const scopeChanged = scope?.sessionId !== selectedId || scope?.runId !== newRunId;
    lastAppliedScopeRef.current = { sessionId: selectedId, runId: newRunId };
    lastAppliedSeqRef.current = scopeChanged
      ? Math.max(cursor, maxApplied)
      : Math.max(cursor, maxApplied, lastAppliedSeqRef.current);
    const submitted = submittedRunRef.current;
    if (!run && submitted && submitted.sessionId === selectedId) {
      setSubmittedRun((prev) => (prev && prev.sessionId === selectedId ? null : prev));
    }
  }, [selectedId, detail]);

  // 每个活动 run 在详情出现后只以详情游标订阅一次；详情刷新不重订阅。
  useEffect(() => {
    if (!selectedId || !subscribeTargetRunId) {
      setStreaming(false);
      setReconnectAttempt(0);
      return;
    }
    if (
      subscribedRunRef.current?.sessionId === selectedId &&
      subscribedRunRef.current.runId === subscribeTargetRunId
    ) {
      return;
    }
    const sessionId = selectedId;
    const runId = subscribeTargetRunId;
    const controller = new AbortController();
    subscribedRunRef.current = { sessionId, runId };
    setStreaming(true);
    setReconnectAttempt(0);
    const appendOverlay = (event: AssistantEvent) => {
      setOverlayBySession((prev) => ({ ...prev, [sessionId]: [...(prev[sessionId] ?? NO_EVENTS), event] }));
    };
    const appendSyntheticError = (message: string) => {
      appendOverlay({ run_id: runId, type: "error", payload: { message } });
    };
    const handleEvent = (rawEvent: AssistantEvent) => {
      setReconnectAttempt(0);
      const event: AssistantEvent = rawEvent.run_id ? rawEvent : { ...rawEvent, run_id: runId };
      if (event.type === "secret_once") {
        const payload = event.payload as unknown as Partial<SecretOncePayload>;
        const values = payload.values;
        if (!values || typeof values !== "object" || Object.keys(values).length === 0) return;
        const toolCallId =
          typeof payload.tool_call_id === "string" && payload.tool_call_id !== ""
            ? payload.tool_call_id
            : undefined;
        const eventRunId = event.run_id ?? runId;
        const key = eventRunId + ":" + (toolCallId ?? "");
        const card: SecretCardData = {
          key,
          runId: eventRunId,
          ...(toolCallId ? { toolCallId } : {}),
          values: values as Record<string, string>,
        };
        setSecretsBySession((prev) => {
          const existing = prev[sessionId] ?? NO_SECRETS;
          const index = existing.findIndex((item) => item.key === key);
          if (index === -1) return { ...prev, [sessionId]: [...existing, card] };
          const next = [...existing];
          next[index] = card;
          return { ...prev, [sessionId]: next };
        });
        setDismissedBySession((prev) => {
          const current = prev[sessionId];
          if (!current || !current.has(key)) return prev;
          const nextSet = new Set(current);
          nextSet.delete(key);
          if (nextSet.size === 0) {
            const next = { ...prev };
            delete next[sessionId];
            return next;
          }
          return { ...prev, [sessionId]: nextSet };
        });
        return;
      }
      if (!shouldApplyTimelineEvent(event, cursorRef.current, lastAppliedSeqRef.current)) return;
      const seq = timelineEventSeq(event);
      if (seq !== undefined) lastAppliedSeqRef.current = seq;
      if (event.type === "approval_required") {
        setAnnouncement(tRef.current("assistant.approval.statusPending"));
      }
      appendOverlay(event);
      if (event.type === "done") {
        setStreaming(false);
        setReconnectAttempt(0);
        setSubmittedRun((prev) => (prev && prev.sessionId === sessionId ? null : prev));
        void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
        void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      }
    };
    subscribeRun(sessionId, {
      after: cursorRef.current,
      signal: controller.signal,
      reconnectDelayMs: 600,
      onEvent: handleEvent,
      onReconnect: (attempt) => {
        setReconnectAttempt(attempt);
      },
      onError: (err) => {
        if (controller.signal.aborted) return;
        const info = classifyAssistantError(err);
        if (info.status === 404 || info.status === 409) {
          setStreaming(false);
          setReconnectAttempt(0);
          setSubmittedRun((prev) => (prev && prev.sessionId === sessionId ? null : prev));
          void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
          void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
          return;
        }
        const text = tRef.current(info.key, info.detail ? { detail: info.detail } : undefined);
        setStreaming(false);
        setReconnectAttempt(0);
        appendSyntheticError(text);
      },
    }).catch((err: unknown) => {
      if (controller.signal.aborted) return;
      const text = tRef.current(classifyAssistantError(err).key);
      setStreaming(false);
      setReconnectAttempt(0);
      appendSyntheticError(text);
    });
    return () => {
      controller.abort();
      if (
        subscribedRunRef.current?.sessionId === sessionId &&
        subscribedRunRef.current.runId === runId
      ) {
        subscribedRunRef.current = null;
      }
    };
  }, [selectedId, subscribeTargetRunId, queryClient]);

  // 运行结束后（detail 中已无 active_run）清理临时流状态与乐观用户消息。
  useEffect(() => {
    if (!selectedId || currentRunId || !detail || detail.active_run) return;
    setOptimisticBySession((prev) => {
      if (!(selectedId in prev)) return prev;
      const next = { ...prev };
      delete next[selectedId];
      return next;
    });
  }, [selectedId, currentRunId, detail]);

  // 后端会在运行开始时把用户消息写入时间线；一旦重取的时间线出现新的用户消息，就移除乐观消息。
  useEffect(() => {
    if (!selectedId || !detail) return;
    const persistedUserMessages = detail.timeline.filter((item) => item.kind === "user_message").length;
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

  const overlayEvents = useMemo(() => {
    if (!selectedId) return NO_EVENTS;
    const events = overlayBySession[selectedId];
    if (!events || events.length === 0) return NO_EVENTS;
    return events.filter((event) => {
      const seq = timelineEventSeq(event);
      return seq === undefined || (Boolean(detailActiveRunId) && seq > activeRunCursor);
    });
  }, [selectedId, overlayBySession, detailActiveRunId, activeRunCursor]);

  const stoppedSnapshot = selectedId ? stoppedSnapshotBySession[selectedId] : undefined;

  const displayItems = useMemo(() => {
    const base = applyAssistantEvents(detail?.timeline ?? NO_TIMELINE, overlayEvents);
    return stoppedSnapshot ? applyStoppedOverlay(base, stoppedSnapshot.runId, stoppedSnapshot.items) : base;
  }, [detail?.timeline, overlayEvents, stoppedSnapshot]);

  itemsForSessionRef.current = { sessionId: selectedId, items: displayItems };

  const pendingCount = useMemo(() => {
    if (!selectedId) return 0;
    const nowMs = Date.now();
    const ids = new Set<string>();
    for (const item of displayItems) {
      const approval = item.approval;
      if (!approval?.card) continue;
      const card = approval.card;
      const approvalId = approval.approval?.id ?? item.approval_id ?? card.approval_id;
      if (!approvalId) continue;
      const status =
        (approval.approval?.status && approval.approval.status !== "pending"
          ? approval.approval.status
          : undefined) ??
        card.status ??
        approval.approval?.status ??
        "pending";
      if (
        status === "pending" &&
        !expiredLocally.has(approvalId) &&
        !(Date.parse(card.expires_at) <= nowMs)
      ) {
        ids.add(approvalId);
      }
    }
    return ids.size;
  }, [selectedId, displayItems, expiredLocally]);

  useEffect(() => {
    if (!selectedId || !detail) return;
    setPendingBySession((prev) => (prev[selectedId] === pendingCount ? prev : { ...prev, [selectedId]: pendingCount }));
  }, [selectedId, pendingCount, detail]);

  const currentSecrets = selectedId ? secretsBySession[selectedId] ?? NO_SECRETS : NO_SECRETS;
  const currentDismissed = selectedId ? dismissedBySession[selectedId] ?? NO_DISMISSED : NO_DISMISSED;
  const lastUserMessage = (() => {
    for (let i = displayItems.length - 1; i >= 0; i--) {
      const item = displayItems[i];
      if (item.kind === "user_message" && item.content) return item.content;
    }
    return "";
  })();
  const runningIds = selectedId && isActiveRun ? [selectedId] : [];
  const optimisticUser = selectedId ? optimisticBySession[selectedId]?.content ?? null : null;
  const stopped = Boolean(
    selectedId && stoppedBySession[selectedId] && !displayItems.some((item) => item.kind === "stopped"),
  );

  async function sendMessage(contentOverride?: string) {
    if (!selectedId) return;
    if (sendingRef.current) return;
    const content = contentOverride ?? draft;
    if (!content.trim()) return;
    const baselineUserMessages = detail
      ? detail.timeline.filter((item) => item.kind === "user_message").length
      : null;
    sendingRef.current = true;
    setSending(true);
    onError("");
    try {
      const started = await startAssistantMessage(selectedId, content);
      clearDraft(selectedId);
      setOptimisticBySession((prev) => ({
        ...prev,
        [selectedId]: { content, baselineUserMessages },
      }));
      setSubmittedRun({ sessionId: selectedId, runId: started.run_id });
      setStoppedBySession((prev) => ({ ...prev, [selectedId]: false }));
      setStoppedSnapshotBySession((prev) => {
        if (!(selectedId in prev)) return prev;
        const next = { ...prev };
        delete next[selectedId];
        return next;
      });
      setOverlayBySession((prev) => {
        if (!(selectedId in prev)) return prev;
        const next = { ...prev };
        delete next[selectedId];
        return next;
      });
      cursorRef.current = 0;
      lastAppliedSeqRef.current = 0;
      onMessageSent?.();
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
    } catch (err) {
      onError(errorTextFor(err));
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", selectedId] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } finally {
      sendingRef.current = false;
      setSending(false);
    }
  }

  async function stopRun() {
    if (!selectedId) return;
    const sessionId = selectedId;
    const runId = currentRunId ?? detail?.active_run?.id ?? null;
    setStopping(true);
    onError("");
    try {
      await cancelAssistantRun(sessionId);
      const latestItems =
        itemsForSessionRef.current.sessionId === sessionId ? itemsForSessionRef.current.items : displayItems;
      if (runId) {
        const snapshot = buildStoppedSnapshot(latestItems, runId);
        setStoppedSnapshotBySession((prev) => ({
          ...prev,
          [sessionId]: { runId, items: snapshot },
        }));
      }
      setStoppedBySession((prev) => ({ ...prev, [sessionId]: true }));
    } catch (err) {
      onError(errorTextFor(err));
    } finally {
      setStopping(false);
    }
  }

  async function handleDecision(id: string, input: ApprovalDecisionInput) {
    if (!selectedId) return;
    const sessionId = selectedId;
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
      const items =
        itemsForSessionRef.current.sessionId === sessionId ? itemsForSessionRef.current.items : displayItems;
      const runId = approvalRunIdFromItems(items, id) ?? detail?.active_run?.id ?? currentRunId ?? "";
      const synthetic: AssistantEvent = {
        ...(runId ? { run_id: runId } : {}),
        type: "approval_resolved",
        payload: { ...resolved } as unknown as Record<string, unknown>,
      };
      setOverlayBySession((prev) => ({ ...prev, [sessionId]: [...(prev[sessionId] ?? NO_EVENTS), synthetic] }));
      setExpiredLocally((prev) => {
        if (!prev.has(id)) return prev;
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
      void queryClient.invalidateQueries({ queryKey: ["assistant-sessions"] });
    } catch (err) {
      void queryClient.invalidateQueries({ queryKey: ["assistant-session", sessionId] });
      throw err;
    } finally {
      onFocusComposer();
    }
  }

  function closeSecret(key: string) {
    if (!selectedId) return;
    const sessionId = selectedId;
    setSecretsBySession((prev) => {
      const existing = prev[sessionId];
      if (!existing || !existing.some((item) => item.key === key)) return prev;
      const rest = existing.filter((item) => item.key !== key);
      if (rest.length === 0) {
        const next = { ...prev };
        delete next[sessionId];
        return next;
      }
      return { ...prev, [sessionId]: rest };
    });
    setDismissedBySession((prev) => {
      const current = prev[sessionId];
      if (current?.has(key)) return prev;
      const nextSet = new Set(current ?? NO_DISMISSED);
      nextSet.add(key);
      return { ...prev, [sessionId]: nextSet };
    });
  }

  function handleApprovalExpired(id: string) {
    setExpiredLocally((prev) => {
      if (prev.has(id)) return prev;
      const next = new Set(prev);
      next.add(id);
      return next;
    });
  }

  function resetSessionState(id: string) {
    setSubmittedRun((prev) => (prev?.sessionId === id ? null : prev));
    setOverlayBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setSecretsBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setDismissedBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setStoppedBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setStoppedSnapshotBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setPendingBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setOptimisticBySession((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    delete lastActiveRunBySessionRef.current[id];
  }

  return {
    currentRunId,
    isActiveRun,
    streaming,
    reconnectAttempt,
    sending,
    stopping,
    displayItems,
    pendingCount,
    pendingBySession,
    currentSecrets,
    currentDismissed,
    lastUserMessage,
    runningIds,
    optimisticUser,
    stopped,
    announcement,
    sendMessage,
    stopRun,
    handleDecision,
    closeSecret,
    handleApprovalExpired,
    resetSessionState,
  };
}
