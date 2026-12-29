import { useLayoutEffect, useRef, useState } from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";
import clsx from "clsx";

import { Badge, Button } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import {
  classifyRunError,
  type ApprovalCardData,
  type ApprovalDecisionInput,
  type ApprovalResolvedEvent,
  type ApprovalView,
  type HistoryMessage,
  type HistoryToolCall,
} from "@/lib/assistantApi";
import { copyText } from "@/lib/clipboard";
import { ApprovalCard } from "./ApprovalCard";
import { ArrowDownIcon } from "./icons";
import { ToolCallCard, type ToolCallView } from "./ToolCallCard";

export interface LiveRunView {
  runId: string;
  text: string;
  toolCalls: ToolCallView[];
  streaming: boolean;
  stopped?: boolean;
  reconnectAttempt?: number;
  error?: RunErrorInfo | null;
  doneStatus?: string;
}

export interface RunErrorInfo {
  code?: string;
  message?: string;
  text?: string;
  retryable?: boolean;
}

export interface ApprovalCardEntry {
  card: ApprovalCardData;
  approval?: ApprovalView;
  resolved?: ApprovalResolvedEvent;
}

export interface FileCardData {
  id: string;
  operation: string;
  path: string;
  query?: string;
  filename: string;
}

export interface SecretCardData {
  sessionId?: string;
  runId: string;
  values: Record<string, string>;
}

function historyToolCallView(call: HistoryToolCall): ToolCallView {
  return {
    tool_call_id: call.tool_call_id,
    tool_name: call.tool_name,
    operation: call.operation,
    arguments: call.arguments,
    result: call.result,
    status: call.status === "completed" ? "completed" : "requested",
  };
}

/** AssistantMarkdown 仅用 react-markdown+remark-gfm；禁用远程图片并限制链接协议。 */
export function AssistantMarkdown({ text }: { text: string }) {
  return (
    <div className="md-body text-sm leading-relaxed">
      <Markdown
        remarkPlugins={[remarkGfm]}
        components={{
          a: ({ href, children }) => {
            if (href && /^https?:\/\//i.test(href)) {
              return (
                <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex min-h-11 items-center">
                  {children}
                </a>
              );
            }
            return <span>{children}</span>;
          },
          img: ({ src, alt }) => {
            const href = typeof src === "string" ? src : "";
            const label = alt || href || "image";
            if (/^https?:\/\//i.test(href)) {
              return (
                <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex min-h-11 items-center">
                  [image: {label}]
                </a>
              );
            }
            return <span>[image: {label}]</span>;
          },
        }}
      >
        {text}
      </Markdown>
    </div>
  );
}

export interface MessageListProps {
  compact?: boolean;
  history: HistoryMessage[];
  threadKey?: string | null;
  optimisticUser?: string | null;
  live?: LiveRunView | null;
  runError?: RunErrorInfo | null;
  stopped?: boolean;
  onRetryLast?: () => void;
  samples?: string[];
  onPickSample?: (text: string) => void;
  approvals: ApprovalCardEntry[];
  onDecision: (id: string, input: ApprovalDecisionInput) => Promise<void>;
  onApprovalExpired?: (id: string) => void;
  files: FileCardData[];
  onDownload: (file: FileCardData) => void;
  secretCard?: SecretCardData | null;
  onCloseSecret?: () => void;
  showSecretLostHint?: boolean;
  streaming: boolean;
}

/** MessageList 渲染消息日志、工具调用、审批卡、下载卡、一次性明文与错误。 */
export function MessageList({
  compact = false,
  history,
  threadKey,
  optimisticUser,
  live,
  runError,
  stopped = false,
  onRetryLast,
  samples,
  onPickSample,
  approvals,
  onDecision,
  onApprovalExpired,
  files,
  onDownload,
  secretCard,
  onCloseSecret,
  showSecretLostHint = false,
  streaming,
}: MessageListProps) {
  const { t } = useI18n();
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [copyErrorKey, setCopyErrorKey] = useState<string | null>(null);
  const [atBottom, setAtBottom] = useState(true);
  const secretValueRefs = useRef<Record<string, HTMLPreElement | null>>({});
  const logRef = useRef<HTMLDivElement>(null);
  const stickToBottomRef = useRef(true);
  const previousOptimisticRef = useRef<string | null | undefined>(undefined);
  const error = live?.error ?? runError ?? null;
  const errorText = error
    ? error.text ?? (error.code ? t(classifyRunError(error.code).key) : t("assistant.error.code.generic"))
    : "";
  const retryable = error
    ? error.retryable ?? (error.code ? classifyRunError(error.code).retryable : false)
    : false;
  const isStopped = Boolean(live?.stopped || stopped);
  const hasContent =
    history.length > 0 ||
    Boolean(optimisticUser) ||
    Boolean(live?.text) ||
    Boolean(live?.toolCalls?.length) ||
    approvals.length > 0 ||
    files.length > 0 ||
    Boolean(secretCard);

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

  // 新消息、工具调用或流式文本变化时跟随底部；用户主动上翻后暂停，回到底部附近再恢复。
  useLayoutEffect(() => {
    const el = logRef.current;
    if (!el || !stickToBottomRef.current) return;
    el.scrollTop = el.scrollHeight;
  }, [threadKey, history, optimisticUser, live, approvals, files, secretCard, error, isStopped, streaming]);

  function scrollToLatest() {
    stickToBottomRef.current = true;
    setAtBottom(true);
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }

  function secretFieldKey(field: string): string {
    return `${secretCard?.sessionId ?? ""}:${secretCard?.runId ?? ""}:${field}`;
  }

  async function copySecret(key: string, value: string) {
    const fieldKey = secretFieldKey(key);
    const copied = await copyText(value, secretValueRefs.current[fieldKey]);
    if (copied) {
      setCopiedKey(fieldKey);
      setCopyErrorKey(null);
    } else {
      setCopiedKey(null);
      setCopyErrorKey(fieldKey);
    }
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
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
        <div className={clsx("flex w-full flex-col gap-3", !compact && "mx-auto max-w-3xl")}>
        {!hasContent && !live?.streaming ? (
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
                      onClick={() => onPickSample(sample)}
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

        {history.map((message, index) => {
          if (message.role === "user") {
            return (
              <div key={"history-" + index} className="flex justify-end">
                <div className="max-w-[85%] whitespace-pre-wrap rounded-2xl rounded-br-md bg-blue-600 px-3.5 py-2.5 text-sm leading-relaxed text-[rgb(var(--c-on-accent))] shadow-sm">
                  {message.content ?? ""}
                </div>
              </div>
            );
          }
          if (message.role !== "assistant") return null;
          return (
            <div key={"history-" + index} className="space-y-2">
              {message.content ? (
                <div className="max-w-[min(100%,46rem)] rounded-2xl rounded-bl-md border border-line bg-surface px-3.5 py-2.5 text-slate-800 shadow-sm">
                  <AssistantMarkdown text={message.content} />
                </div>
              ) : null}
              {(message.tool_calls ?? []).map((call) => (
                <ToolCallCard key={call.tool_call_id} call={historyToolCallView(call)} />
              ))}
            </div>
          );
        })}

        {optimisticUser ? (
          <div className="flex justify-end">
            <div className="max-w-[85%] whitespace-pre-wrap rounded-2xl rounded-br-md bg-blue-600 px-3.5 py-2.5 text-sm leading-relaxed text-[rgb(var(--c-on-accent))] shadow-sm">
              {optimisticUser}
            </div>
          </div>
        ) : null}

        {live ? (
          <div className="space-y-2">
            {live.text ? (
              <div className="max-w-[min(100%,46rem)] rounded-2xl rounded-bl-md border border-line bg-surface px-3.5 py-2.5 text-slate-800 shadow-sm">
                <AssistantMarkdown text={live.text} />
              </div>
            ) : null}
            {live.toolCalls.map((call) => (
              <ToolCallCard key={call.tool_call_id} call={call} />
            ))}
            {live.streaming && live.reconnectAttempt ? (
              <p role="status" className="text-xs text-amber-700">
                {t("assistant.sse.reconnecting", { attempt: live.reconnectAttempt })}
              </p>
            ) : null}
            {live.streaming && !live.reconnectAttempt ? (
              <span className="inline-flex items-center gap-2 text-xs text-slate-500">
                <span aria-hidden="true" className="inline-flex items-center gap-1">
                  <span className="inline-block h-1.5 w-1.5 rounded-full bg-slate-400 motion-safe:animate-bounce" />
                  <span className="inline-block h-1.5 w-1.5 rounded-full bg-slate-400 [animation-delay:120ms] motion-safe:animate-bounce" />
                  <span className="inline-block h-1.5 w-1.5 rounded-full bg-slate-400 [animation-delay:240ms] motion-safe:animate-bounce" />
                </span>
                {t("assistant.sessions.running")}
              </span>
            ) : null}
          </div>
        ) : null}

        {isStopped ? (
          <p role="status" className="text-xs font-medium text-slate-500">
            {t("assistant.composer.stopped")}
          </p>
        ) : null}

        {error ? (
          <div role="alert" className="rounded-xl border border-red-200 bg-red-50 px-3.5 py-3 text-xs text-red-800">
            <div className="flex items-center gap-2 font-semibold">
              <span aria-hidden="true">!</span>
              {t("assistant.error.title")}
            </div>
            <p className="mt-1">{errorText}</p>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              {error.code ? (
                <Badge tone="red">
                  <span className="font-mono">{error.code}</span>
                </Badge>
              ) : null}
              {retryable && onRetryLast ? (
                <Button size="sm" className="min-h-11" onClick={onRetryLast}>
                  {t("assistant.error.retryLast")}
                </Button>
              ) : null}
            </div>
            {error.message ? (
              <details className="mt-1">
                <summary className="flex min-h-11 cursor-pointer items-center font-medium">
                  {t("assistant.error.details")}
                </summary>
                <pre className="mt-1 whitespace-pre-wrap break-all font-mono text-[11px]">{error.message}</pre>
              </details>
            ) : null}
          </div>
        ) : null}

        {approvals.map((entry) => (
          <ApprovalCard
            key={entry.card.approval_id}
            card={entry.card}
            approval={entry.approval}
            resolved={entry.resolved}
            onDecision={onDecision}
            onExpired={onApprovalExpired}
          />
        ))}
        </div>
        </div>
        {!atBottom ? (
          <button
            type="button"
            onClick={scrollToLatest}
            title={t("assistant.chat.jumpToLatest")}
            className="absolute bottom-3 right-2 inline-flex min-h-11 items-center gap-1.5 rounded-full border border-line bg-surface px-3 text-xs font-medium text-slate-700 shadow-card transition-colors hover:bg-surface-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
          >
            <ArrowDownIcon />
            {t("assistant.chat.jumpToLatest")}
          </button>
        ) : null}
      </div>

      {files.length > 0 || secretCard || showSecretLostHint ? (
        <div className={clsx("space-y-3", compact ? "px-3 pb-3" : "px-4 pb-4")}>
        {files.map((file) => (
          <div
            key={file.id}
            data-testid="file-card"
            className="rounded-xl border border-line bg-surface px-3.5 py-3 text-xs shadow-sm"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="min-w-0">
                <div className="font-semibold text-slate-800">{t("assistant.file.title")}</div>
                <div className="mt-1 truncate font-mono text-[11px] text-slate-600">{file.filename}</div>
                <div className="mt-0.5 truncate font-mono text-[11px] text-slate-500">
                  {file.operation} · {file.path}
                  {file.query ? "?" + file.query : ""}
                </div>
              </div>
              <Button className="min-h-11 px-4" onClick={() => onDownload(file)}>
                {t("assistant.file.download")}
              </Button>
            </div>
          </div>
        ))}

        {secretCard ? (
          <section
            data-testid="secret-once-card"
            aria-label={t("assistant.secret.title")}
            className="rounded-xl border border-amber-300 bg-amber-50/60 p-4 shadow-sm"
          >
            <h3 className="text-sm font-semibold text-amber-900">{t("assistant.secret.title")}</h3>
            <p className="mt-1 text-xs text-amber-800">{t("assistant.secret.hint")}</p>
            <div className="mt-2 space-y-2">
              {Object.entries(secretCard.values).map(([key, value]) => {
                const fieldKey = secretFieldKey(key);
                return (
                  <div key={fieldKey} className="rounded-lg border border-line bg-surface p-2">
                    <div className="text-[11px] font-medium text-slate-500">{key}</div>
                    <pre
                      ref={(node) => {
                        secretValueRefs.current[fieldKey] = node;
                      }}
                      className="mt-1 overflow-x-auto whitespace-pre-wrap break-all font-mono text-xs text-slate-800"
                    >
                      {value}
                    </pre>
                    {copyErrorKey === fieldKey ? (
                      <p role="alert" className="mt-1 text-xs text-red-700">
                        {t("assistant.secret.copyFailed")}
                      </p>
                    ) : null}
                    <div className="mt-1 flex justify-end">
                      <Button
                        size="sm"
                        variant="secondary"
                        className="min-h-11"
                        onClick={() => void copySecret(key, value)}
                      >
                        {copiedKey === fieldKey ? t("assistant.secret.copied") : t("assistant.secret.copy")}
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
            <div className="mt-3 flex justify-end">
              <Button className="min-h-11 px-4" onClick={onCloseSecret}>
                {t("assistant.secret.close")}
              </Button>
            </div>
          </section>
        ) : null}

        {showSecretLostHint ? (
          <p role="status" className="rounded-xl border border-amber-200 bg-amber-50 px-3.5 py-2 text-xs text-amber-800">
            {t("assistant.secret.lostHint")}
          </p>
        ) : null}
        </div>
      ) : null}
    </div>
  );
}
