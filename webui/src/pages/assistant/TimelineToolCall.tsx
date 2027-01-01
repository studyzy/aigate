import { useRef, useState } from "react";
import clsx from "clsx";

import { Button } from "tdesign-react";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import type { ApprovalDecisionInput, TimelineItem } from "@/lib/assistantApi";
import { filenameForReady } from "@/lib/assistantTimeline";
import { toolResultHidesSecret } from "@/lib/assistantSecrets";
import { copyText } from "@/lib/clipboard";
import { ApprovalCard } from "./ApprovalCard";
import {
  ArrowDownIcon as ChevronDownIcon,
  CheckIcon,
  CloseIcon as XIcon,
  TimeIcon as ClockIcon,
} from "tdesign-icons-react";
import type { FileCardData, SecretCardData } from "./TimelineList";

const STATUS_KEY: Record<string, MessageKey> = {
  requested: "assistant.tool.statusRequested",
  completed: "assistant.tool.statusCompleted",
  error: "assistant.tool.statusError",
};

const STATUS_TONE: Record<string, string> = {
  requested: "bg-slate-100 text-slate-600",
  completed: "bg-emerald-50 text-emerald-700",
  error: "bg-red-50 text-red-700",
};

/** renderValue 把工具参数/结果渲染为纯文本 JSON（不引入 Markdown）。 */
function renderValue(value: unknown): string {
  if (value === undefined || value === null) return "";
  if (typeof value === "string") return value;
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

function toolCallSecretKey(item: TimelineItem): string {
  return `${item.run_id ?? ""}:${item.tool_call_id ?? ""}`;
}

/** FileCardRow 渲染单个导出文件的下载卡；文件卡始终位于工具调用块内，不放进折叠区域。 */
export function FileCardRow({
  file,
  onDownload,
}: {
  file: FileCardData;
  onDownload: (file: FileCardData) => void;
}) {
  const { t } = useI18n();
  return (
    <div data-testid="file-card" className="rounded-xl border border-line bg-surface px-3.5 py-3 text-xs shadow-sm">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="font-semibold text-slate-800">{t("assistant.file.title")}</div>
          <div className="mt-1 truncate font-mono text-[11px] text-slate-600">{file.filename}</div>
          <div className="mt-0.5 truncate font-mono text-[11px] text-slate-500">
            {file.operation} · {file.path}
            {file.query ? "?" + file.query : ""}
          </div>
        </div>
        <Button theme="primary" className="min-h-11 px-4" onClick={() => onDownload(file)}>
          {t("assistant.file.download")}
        </Button>
      </div>
    </div>
  );
}

/** SecretOnceCard 渲染一次性明文与复制/关闭逻辑；明文只保留在组件内存中。 */
export function SecretOnceCard({
  secretCard,
  onCloseSecret,
}: {
  secretCard: SecretCardData;
  onCloseSecret: (key: string) => void;
}) {
  const { t } = useI18n();
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [copyErrorKey, setCopyErrorKey] = useState<string | null>(null);
  const secretValueRefs = useRef<Record<string, HTMLPreElement | null>>({});

  function secretFieldKey(field: string): string {
    return `${secretCard.key}:${field}`;
  }

  async function copySecret(field: string, value: string) {
    const fieldKey = secretFieldKey(field);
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
    <section
      data-testid="secret-once-card"
      aria-label={t("assistant.secret.title")}
      className="rounded-xl border border-amber-300 bg-amber-50/60 p-4 shadow-sm"
    >
      <h3 className="text-sm font-semibold text-amber-900">{t("assistant.secret.title")}</h3>
      <p className="mt-1 text-xs text-amber-800">{t("assistant.secret.hint")}</p>
      <div className="mt-2 space-y-2">
        {Object.entries(secretCard.values).map(([field, value]) => {
          const fieldKey = secretFieldKey(field);
          return (
            <div key={fieldKey} className="rounded-lg border border-line bg-surface p-2">
              <div className="text-[11px] font-medium text-slate-500">{field}</div>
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
                  size="small"
                  theme="default"
                  variant="outline"
                  className="min-h-11"
                  onClick={() => void copySecret(field, value)}
                >
                  {copiedKey === fieldKey
                    ? t("assistant.secret.copied")
                    : t("assistant.secret.copy")}
                </Button>
              </div>
            </div>
          );
        })}
      </div>
      <div className="mt-3 flex justify-end">
        <Button theme="primary" className="min-h-11 px-4" onClick={() => onCloseSecret(secretCard.key)}>
          {t("assistant.secret.close")}
        </Button>
      </div>
    </section>
  );
}

/** TimelineToolCall 渲染一次工具调用块：头部、内嵌审批卡、文件下载行、一次性明文、丢失提示与可折叠参数结果。 */
export function TimelineToolCall({
  item,
  secretCard,
  dismissedSecretKeys,
  onCloseSecret,
  onDecision,
  onApprovalExpired,
  onDownload,
}: {
  item: TimelineItem;
  secretCard?: SecretCardData;
  dismissedSecretKeys: Set<string>;
  onCloseSecret: (key: string) => void;
  onDecision: (id: string, input: ApprovalDecisionInput) => Promise<void>;
  onApprovalExpired?: (id: string) => void;
  onDownload: (file: FileCardData) => void;
}) {
  const { t } = useI18n();
  const status = item.status || (item.result !== undefined ? "completed" : "requested");
  const statusText = t(STATUS_KEY[status] ?? "assistant.tool.statusRequested");
  const title = item.operation || item.tool_name || item.tool_call_id || item.id;
  const args = renderValue(item.arguments);
  const result = renderValue(item.result);
  const itemKey = toolCallSecretKey(item);
  // 卡片 key 可能是不带 toolCallId 的 `${runId}:`；关闭它时记录在 dismissedSecretKeys（卡也可能被移除），
  // 因此卡片与丢失提示都要同时检查条目 key、当前卡片 key 与该 run 的无 toolCallId key。
  const runKey = `${item.run_id ?? ""}:`;
  const secretDismissed = Boolean(
    dismissedSecretKeys.has(itemKey) || (secretCard && dismissedSecretKeys.has(secretCard.key)),
  );
  const showSecret = Boolean(secretCard && !secretDismissed);
  const showLostHint =
    !showSecret &&
    !secretDismissed &&
    !dismissedSecretKeys.has(runKey) &&
    toolResultHidesSecret(item.operation, item.result);
  const approval = item.approval;

  return (
    <section
      data-testid={"tool-call-" + (item.tool_call_id ?? item.id)}
      className="space-y-2 rounded-xl border border-line bg-surface px-3.5 py-3 text-xs shadow-sm"
    >
      <div className="flex items-center gap-2.5">
        <span
          aria-hidden="true"
          className={clsx(
            "flex h-5 w-5 shrink-0 items-center justify-center rounded-full",
            STATUS_TONE[status] ?? STATUS_TONE.requested,
          )}
        >
          {status === "completed" ? (
            <CheckIcon className="h-3 w-3 shrink-0" />
          ) : status === "error" ? (
            <XIcon className="h-3 w-3 shrink-0" />
          ) : (
            <ClockIcon className="h-3 w-3 shrink-0" />
          )}
        </span>
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-slate-800">{title}</span>
        <span className={clsx("shrink-0 text-[11px]", status === "error" ? "text-red-600" : "text-slate-500")}>
          {statusText}
        </span>
      </div>

      {approval?.card ? (
        <ApprovalCard
          card={approval.card}
          approval={approval.approval}
          onDecision={onDecision}
          onExpired={onApprovalExpired}
        />
      ) : null}

      {(item.files ?? []).map((file, index) => {
        const fileCard: FileCardData = {
          id: `${item.tool_call_id ?? item.id}:file:${index}`,
          operation: file.operation,
          path: file.path,
          query: file.query,
          filename: filenameForReady(file),
        };
        return <FileCardRow key={fileCard.id} file={fileCard} onDownload={onDownload} />;
      })}

      {showSecret && secretCard ? (
        <SecretOnceCard key={secretCard.key} secretCard={secretCard} onCloseSecret={onCloseSecret} />
      ) : null}

      {showLostHint ? (
        <p role="status" className="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
          {t("assistant.secret.lostHint")}
        </p>
      ) : null}

      <details className="group rounded-lg border border-line bg-surface">
        <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-3 py-2 text-slate-600 [&::-webkit-details-marker]:hidden">
          <span className="text-[11px] font-semibold uppercase tracking-wide">{t("assistant.tool.args")}</span>
          <ChevronDownIcon className="h-4 w-4 shrink-0 text-slate-400 motion-safe:transition-transform group-open:rotate-180" />
        </summary>
        <div className="border-t border-line px-3 py-2.5">
          {args ? (
            <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-line bg-surface-muted/50 p-2.5 font-mono text-[11px] leading-relaxed text-slate-700">
              {args}
            </pre>
          ) : (
            <p className="text-slate-500">{t("assistant.tool.noArguments")}</p>
          )}
        </div>
      </details>

      <details className="group rounded-lg border border-line bg-surface">
        <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-3 py-2 text-slate-600 [&::-webkit-details-marker]:hidden">
          <span className="text-[11px] font-semibold uppercase tracking-wide">{t("assistant.tool.result")}</span>
          <ChevronDownIcon className="h-4 w-4 shrink-0 text-slate-400 motion-safe:transition-transform group-open:rotate-180" />
        </summary>
        <div className="space-y-1.5 border-t border-line px-3 py-2.5">
          {item.error ? (
            <pre className="whitespace-pre-wrap break-all rounded-lg border border-red-200 bg-red-50 p-2.5 font-mono text-[11px] leading-relaxed text-red-700">
              {item.error}
            </pre>
          ) : null}
          {result ? (
            <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-line bg-surface-muted/50 p-2.5 font-mono text-[11px] leading-relaxed text-slate-700">
              {result}
            </pre>
          ) : !item.error ? (
            <p className="text-slate-500">{t("assistant.tool.noResult")}</p>
          ) : null}
        </div>
      </details>
    </section>
  );
}
