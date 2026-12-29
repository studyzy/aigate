import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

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

const STATUS_ICON: Record<string, string> = {
  requested: "…",
  completed: "✓",
  error: "✕",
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
      className="rounded-xl border border-line bg-surface-muted/30 px-3 py-2 text-xs"
    >
      <summary className="flex min-h-11 cursor-pointer list-none items-center gap-2 font-medium text-slate-700">
        <span aria-hidden="true" className={status === "error" ? "text-red-600" : "text-slate-500"}>
          {STATUS_ICON[status] ?? "•"}
        </span>
        <span className="min-w-0 flex-1 truncate font-mono">{title}</span>
        <span className={status === "error" ? "text-red-600" : "text-slate-500"}>{statusText}</span>
      </summary>
      <div className="mt-2 space-y-2">
        <div>
          <div className="font-medium text-slate-500">{t("assistant.tool.args")}</div>
          {args ? (
            <pre className="mt-1 max-h-56 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-surface p-2 font-mono text-[11px] text-slate-700">
              {args}
            </pre>
          ) : (
            <p className="mt-1 text-slate-500">{t("assistant.tool.noArguments")}</p>
          )}
        </div>
        <div>
          <div className="font-medium text-slate-500">{t("assistant.tool.result")}</div>
          {call.error ? (
            <pre className="mt-1 whitespace-pre-wrap break-all rounded-lg border border-red-200 bg-red-50 p-2 font-mono text-[11px] text-red-700">
              {call.error}
            </pre>
          ) : null}
          {result ? (
            <pre className="mt-1 max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-surface p-2 font-mono text-[11px] text-slate-700">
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
