import { Fragment, memo, useCallback, useLayoutEffect, useRef, useState } from "react";
import clsx from "clsx";

import { Alert, Button, Tag } from "tdesign-react";
import { ChatMessage } from "@tdesign-react/chat";
import { ArrowDownIcon, LoadingIcon } from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import {
  classifyRunError,
  type ApprovalDecisionInput,
  type TimelineItem,
} from "@/lib/assistantApi";
import { filenameForReady } from "@/lib/assistantTimeline";
import { AssistantMarkdown } from "./AssistantMarkdown";
import { ApprovalCard } from "./ApprovalCard";
import { FileCardRow, SecretOnceCard, TimelineToolCall } from "./TimelineToolCall";
import { ToolCallCard, type ToolCallView } from "./ToolCallCard";

/** FileCardData 是兜底文件条目与工具调用内嵌文件条目的统一下载视图。 */
export interface FileCardData {
  id: string;
  operation: string;
  path: string;
  query?: string;
  filename: string;
}

/** SecretCardData 是一次性明文卡片的会话内内存视图；key 形如 `${runId}:${toolCallId ?? ""}`。 */
export interface SecretCardData {
  key: string;
  runId: string;
  toolCallId?: string;
  values: Record<string, string>;
}

/** TimelineListProps 是管理助手唯一消息时间线渲染入口的输入。 */
export interface TimelineListProps {
  compact?: boolean;
  threadKey?: string | null;
  items: TimelineItem[];
  optimisticUser?: string | null;
  optimisticRunId?: string | null;
  secrets: SecretCardData[];
  dismissedSecretKeys: Set<string>;
  onCloseSecret: (key: string) => void;
  onDecision: (id: string, input: ApprovalDecisionInput) => Promise<void>;
  onApprovalExpired?: (id: string) => void;
  onDownload: (file: FileCardData) => void;
  onRetryLast?: () => void;
  samples?: string[];
  onPickSample?: (text: string) => void;
  running: boolean;
  reconnectAttempt?: number;
  streaming: boolean;
  stopped?: boolean;
}

function secretKeyFor(runId: string | undefined, toolCallId: string | undefined): string {
  return `${runId ?? ""}:${toolCallId ?? ""}`;
}

/** UserBubble 以 memo 隔离普通用户气泡，流式更新时历史消息不重复渲染。 */
const UserBubble = memo(function UserBubble({ id, content }: { id: string; content: string }) {
  return (
    <div className="assistant-msg-user">
      <ChatMessage
        placement="right"
        variant="base"
        actions={false}
        message={{ id, role: "user", content: [{ type: "text", data: content }] }}
      />
    </div>
  );
});

/** AssistantBubble 以 memo 隔离助手 Markdown 气泡，历史条目内容不变时不重建 Markdown。 */
const AssistantBubble = memo(function AssistantBubble({ id, content }: { id: string; content: string }) {
  return (
    <div className="assistant-msg-assistant">
      <ChatMessage
        variant="base"
        actions={false}
        message={{
          id,
          role: "assistant",
          content: [{ type: "custom", data: { name: "assistant-markdown", value: content } }],
        }}
      >
        {/* custom 类型在 ChatMessage 中渲染无 fallback 的插槽，避免启用 CherryStream 的 markdown 渲染。 */}
        <div slot="custom-0">
          <AssistantMarkdown text={content} />
        </div>
      </ChatMessage>
    </div>
  );
});

// 条目级 memo：历史条目对象、明文卡与稳定回调不变时跳过整块重渲染（含内嵌 Markdown 与详情状态）。
const ToolCallEntry = memo(TimelineToolCall);
const ToolResultEntry = memo(ToolCallCard);
const ApprovalEntry = memo(ApprovalCard);
const FileEntry = memo(FileCardRow);
const SecretEntry = memo(SecretOnceCard);

/** TimelineList 是管理助手消息时间线的唯一滚动容器：按条目顺序渲染并自动贴底。 */
export function TimelineList({
  compact = false,
  threadKey,
  items,
  optimisticUser = null,
  optimisticRunId = null,
  secrets,
  dismissedSecretKeys,
  onCloseSecret,
  onDecision,
  onApprovalExpired,
  onDownload,
  onRetryLast,
  samples,
  onPickSample,
  running,
  reconnectAttempt,
  streaming,
  stopped = false,
}: TimelineListProps) {
  const { t } = useI18n();
  const [atBottom, setAtBottom] = useState(true);
  const logRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const stickToBottomRef = useRef(true);
  const previousOptimisticRef = useRef<string | null | undefined>(undefined);

  // 回调经 ref 转发，保持稳定引用以便 memo 子项不会因父级重渲染而失效。
  const handlersRef = useRef({
    onCloseSecret,
    onDecision,
    onApprovalExpired,
    onDownload,
    onRetryLast,
    onPickSample,
  });
  handlersRef.current = { onCloseSecret, onDecision, onApprovalExpired, onDownload, onRetryLast, onPickSample };
  const closeSecret = useCallback((key: string) => handlersRef.current.onCloseSecret(key), []);
  const decide = useCallback(
    (id: string, input: ApprovalDecisionInput) => handlersRef.current.onDecision(id, input),
    [],
  );
  const approvalExpired = useCallback((id: string) => handlersRef.current.onApprovalExpired?.(id), []);
  const download = useCallback((file: FileCardData) => handlersRef.current.onDownload(file), []);
  const retryLast = useCallback(() => handlersRef.current.onRetryLast?.(), []);
  const pickSample = useCallback((text: string) => handlersRef.current.onPickSample?.(text), []);

  // 先按精确 key 把明文卡挂到对应工具调用，无 toolCallId 的旧卡回退到该 run 最后一个工具调用。
  const toolCallItems = items.filter((item) => item.kind === "tool_call");
  const secretByKey = new Map<string, SecretCardData>();
  for (const secret of secrets) {
    secretByKey.set(secret.key, secret);
    secretByKey.set(secretKeyFor(secret.runId, secret.toolCallId), secret);
  }
  const secretByItemId = new Map<string, SecretCardData>();
  const usedSecretKeys = new Set<string>();
  for (const item of toolCallItems) {
    const secret = secretByKey.get(secretKeyFor(item.run_id, item.tool_call_id));
    if (!secret || usedSecretKeys.has(secret.key)) continue;
    secretByItemId.set(item.id, secret);
    usedSecretKeys.add(secret.key);
  }
  for (const secret of secrets) {
    if (usedSecretKeys.has(secret.key) || secret.toolCallId) continue;
    const fallback = toolCallItems.filter(
      (item) => (item.run_id ?? "") === (secret.runId ?? "") && !secretByItemId.has(item.id),
    );
    const target = fallback[fallback.length - 1];
    if (!target) continue;
    secretByItemId.set(target.id, secret);
    usedSecretKeys.add(secret.key);
  }
  const unattachedSecrets = secrets.filter(
    (secret) => !usedSecretKeys.has(secret.key) && !dismissedSecretKeys.has(secret.key),
  );

  const firstOptimisticRunIndex =
    optimisticUser && optimisticRunId ? items.findIndex((item) => item.run_id === optimisticRunId) : -1;
  const optimisticIndex = optimisticUser
    ? firstOptimisticRunIndex >= 0
      ? firstOptimisticRunIndex
      : items.length
    : -1;
  const hasContent = items.length > 0 || Boolean(optimisticUser) || unattachedSecrets.length > 0;
  const hasStoppedItem = items.some((item) => item.kind === "stopped");

  useLayoutEffect(() => {
    stickToBottomRef.current = true;
    setAtBottom(true);
  }, [threadKey]);

  useLayoutEffect(() => {
    if (optimisticUser && optimisticUser !== previousOptimisticRef.current) {
      stickToBottomRef.current = true;
      setAtBottom(true);
    }
    previousOptimisticRef.current = optimisticUser;
  }, [optimisticUser]);

  // 新条目、流式文本或状态变化时跟随底部；用户主动上翻后暂停，回到底部附近再恢复。
  useLayoutEffect(() => {
    const el = logRef.current;
    if (!el || !stickToBottomRef.current) return;
    el.scrollTop = el.scrollHeight;
  }, [
    threadKey,
    items,
    optimisticUser,
    optimisticRunId,
    secrets,
    dismissedSecretKeys,
    running,
    reconnectAttempt,
    streaming,
    stopped,
  ]);

  useLayoutEffect(() => {
    const el = logRef.current;
    if (!el || typeof globalThis.ResizeObserver === "undefined") return;
    const observer = new globalThis.ResizeObserver(() => {
      if (!stickToBottomRef.current) return;
      el.scrollTop = el.scrollHeight;
    });
    observer.observe(el);
    if (contentRef.current) observer.observe(contentRef.current);
    return () => observer.disconnect();
  }, []);

  function scrollToLatest() {
    stickToBottomRef.current = true;
    setAtBottom(true);
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }

  function renderItem(item: TimelineItem) {
    switch (item.kind) {
      case "user_message":
        return <UserBubble key={item.id} id={item.id} content={item.content ?? ""} />;
      case "assistant_text":
        return <AssistantBubble key={item.id} id={item.id} content={item.content ?? ""} />;
      case "tool_call":
        return (
          <ToolCallEntry
            key={item.id}
            item={item}
            secretCard={secretByItemId.get(item.id)}
            dismissedSecretKeys={dismissedSecretKeys}
            onCloseSecret={closeSecret}
            onDecision={decide}
            onApprovalExpired={approvalExpired}
            onDownload={download}
          />
        );
      case "tool_result": {
        const view: ToolCallView = {
          tool_call_id: item.tool_call_id ?? item.id,
          tool_name: item.tool_name,
          operation: item.operation,
          arguments: item.arguments,
          result: item.result,
          status: item.status ?? (item.result !== undefined ? "completed" : "requested"),
          error: item.error,
        };
        return <ToolResultEntry key={item.id} call={view} />;
      }
      case "approval": {
        const approval = item.approval;
        if (!approval?.card) return null;
        return (
          <ApprovalEntry
            key={item.id}
            card={approval.card}
            approval={approval.approval}
            onDecision={decide}
            onExpired={approvalExpired}
          />
        );
      }
      case "file": {
        const file = item.file;
        if (!file) return null;
        return (
          <FileEntry
            key={item.id}
            file={{
              id: item.id,
              operation: file.operation,
              path: file.path,
              query: file.query,
              filename: filenameForReady(file),
            }}
            onDownload={download}
          />
        );
      }
      case "error": {
        const info = classifyRunError(item.code ?? "");
        const errorText = item.message || t(info.key);
        return (
          <div key={item.id} role="alert">
            <Alert
              theme="error"
              title={t("assistant.error.title")}
              message={
                <>
                  <p>{errorText}</p>
                  <div className="mt-1 flex flex-wrap items-center gap-2">
                    {item.code ? (
                      <Tag theme="danger" variant="light" size="small" className="font-mono">
                        {item.code}
                      </Tag>
                    ) : null}
                    {info.retryable && onRetryLast ? (
                      <Button size="small" theme="primary" className="min-h-11" onClick={retryLast}>
                        {t("assistant.error.retryLast")}
                      </Button>
                    ) : null}
                  </div>
                </>
              }
              className="text-xs"
            />
          </div>
        );
      }
      case "stopped":
        return (
          <div key={item.id} role="status" className="self-start">
            <Tag theme="default" variant="light" size="small" className="text-xs font-medium text-slate-500">
              {t("assistant.composer.stopped")}
            </Tag>
          </div>
        );
      default:
        return null;
    }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          ref={logRef}
          role="log"
          aria-live="polite"
          aria-busy={streaming}
          className={clsx(
            "flex min-h-0 flex-1 flex-col overflow-y-auto",
            compact ? "px-3 py-3" : "px-4 py-4",
          )}
          onScroll={(event) => {
            const el = event.currentTarget;
            const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight <= 32;
            stickToBottomRef.current = nearBottom;
            setAtBottom(nearBottom);
          }}
        >
          <div ref={contentRef} className={clsx("flex w-full flex-col gap-3", !compact && "mx-auto max-w-3xl")}>
            {!hasContent && !running ? (
              <div className="py-10 text-center text-sm text-slate-500">
                <p className="font-medium text-slate-700">{t("assistant.chat.emptyTitle")}</p>
                <p className="mt-1">{t("assistant.chat.emptyHint")}</p>
                {samples && samples.length > 0 && onPickSample ? (
                  <div className="mx-auto mt-4 max-w-xl text-left">
                    <p className="text-xs font-semibold text-slate-600">{t("assistant.empty.samplesTitle")}</p>
                    <div className={clsx("mt-2 grid gap-2", !compact && "sm:grid-cols-2")}>
                      {samples.slice(0, 4).map((sample) => (
                        <button
                          key={sample}
                          type="button"
                          onClick={() => pickSample(sample)}
                          className="min-h-11 rounded-xl border border-line bg-surface px-3 py-2 text-left text-sm text-slate-700 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
                        >
                          {sample}
                        </button>
                      ))}
                    </div>
                  </div>
                ) : null}
              </div>
            ) : null}

            {items.map((item, index) => (
              <Fragment key={item.id}>
                {index === optimisticIndex ? (
                  <UserBubble id={`optimistic:${threadKey ?? "current"}`} content={optimisticUser ?? ""} />
                ) : null}
                {renderItem(item)}
              </Fragment>
            ))}

            {optimisticIndex === items.length && optimisticUser ? (
              <UserBubble id={`optimistic:${threadKey ?? "current"}`} content={optimisticUser} />
            ) : null}

            {unattachedSecrets.map((secret) => (
              <SecretEntry key={secret.key} secretCard={secret} onCloseSecret={closeSecret} />
            ))}

            {running && reconnectAttempt ? (
              <div role="status" className="self-start">
                <Tag theme="warning" variant="light" size="small" className="text-xs">
                  {t("assistant.sse.reconnecting", { attempt: reconnectAttempt })}
                </Tag>
              </div>
            ) : null}
            {running && !reconnectAttempt ? (
              <Tag
                theme="primary"
                variant="light"
                size="small"
                className="self-start text-xs"
                icon={<LoadingIcon className="h-3 w-3 shrink-0 motion-safe:animate-spin" />}
              >
                {t("assistant.sessions.running")}
              </Tag>
            ) : null}

            {stopped && !hasStoppedItem ? (
              <div role="status" className="self-start">
                <Tag theme="default" variant="light" size="small" className="text-xs font-medium text-slate-500">
                  {t("assistant.composer.stopped")}
                </Tag>
              </div>
            ) : null}
          </div>
        </div>
        {!atBottom ? (
          <button
            type="button"
            onClick={scrollToLatest}
            title={t("assistant.chat.jumpToLatest")}
            className="absolute bottom-3 right-2 inline-flex min-h-11 items-center gap-1.5 rounded-full border border-line bg-surface px-3 text-xs font-medium text-slate-700 shadow-card transition-colors hover:bg-surface-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
          >
            <ArrowDownIcon className="h-4 w-4 shrink-0" />
            {t("assistant.chat.jumpToLatest")}
          </button>
        ) : null}
      </div>
    </div>
  );
}
