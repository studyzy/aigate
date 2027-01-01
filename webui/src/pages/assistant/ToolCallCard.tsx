import clsx from "clsx";

import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

import {
  ArrowDownIcon as ChevronDownIcon,
  CheckIcon,
  CloseIcon as XIcon,
  TimeIcon as ClockIcon,
} from "tdesign-icons-react";

export interface ToolCallView {
  tool_call_id: string;
  tool_name?: string;
  operation?: string;
  arguments?: unknown;
  result?: unknown;
  status: string;
  error?: string;
}

function renderValue(value: unknown): string {
  if (value === undefined || value === null) return "";
  if (typeof value === "string") return value;
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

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

/** ToolCallCard 折叠展示一次工具调用及其脱敏结果；参数/结果一律纯文本 JSON。 */
export function ToolCallCard({ call }: { call: ToolCallView }) {
  const { t } = useI18n();
  const status = call.status || (call.result !== undefined ? "completed" : "requested");
  const statusText = t(STATUS_KEY[status] ?? "assistant.tool.statusRequested");
  const title = call.operation || call.tool_name || call.tool_call_id;
  const args = renderValue(call.arguments);
  const result = renderValue(call.result);

  return (
    <details
      data-testid={"tool-call-" + call.tool_call_id}
      className="group overflow-hidden rounded-xl border border-line bg-surface text-xs shadow-sm"
    >
      <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2.5 px-3 py-2 font-medium text-slate-700 [&::-webkit-details-marker]:hidden">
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
        <ChevronDownIcon className="h-4 w-4 shrink-0 text-slate-400 motion-safe:transition-transform group-open:rotate-180" />
      </summary>
      <div className="space-y-3 border-t border-line px-3 py-2.5">
        <div>
          <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
            {t("assistant.tool.args")}
          </div>
          {args ? (
            <pre className="mt-1.5 max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-line bg-surface-muted/50 p-2.5 font-mono text-[11px] leading-relaxed text-slate-700">
              {args}
            </pre>
          ) : (
            <p className="mt-1 text-slate-500">{t("assistant.tool.noArguments")}</p>
          )}
        </div>
        <div>
          <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
            {t("assistant.tool.result")}
          </div>
          {call.error ? (
            <pre className="mt-1.5 whitespace-pre-wrap break-all rounded-lg border border-red-200 bg-red-50 p-2.5 font-mono text-[11px] leading-relaxed text-red-700">
              {call.error}
            </pre>
          ) : null}
          {result ? (
            <pre className="mt-1.5 max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-line bg-surface-muted/50 p-2.5 font-mono text-[11px] leading-relaxed text-slate-700">
              {result}
            </pre>
          ) : !call.error ? (
            <p className="mt-1 text-slate-500">{t("assistant.tool.noResult")}</p>
          ) : null}
        </div>
      </div>
    </details>
  );
}
