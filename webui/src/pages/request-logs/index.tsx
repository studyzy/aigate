import { useQuery } from "@tanstack/react-query";
import { useContext, useEffect, useMemo, useRef, useState } from "react";
import type { KeyboardEvent as ReactKeyboardEvent, ReactNode } from "react";
import Markdown from "react-markdown";
import { useSearchParams } from "react-router-dom";
import { Button, DatePicker, Input, Select, Table, type TableProps } from "tdesign-react";
import remarkGfm from "remark-gfm";

import type {
  ApiKey,
  ProviderModel,
  RequestLogDetail,
  RequestLogFilter,
  RequestLogRow,
  RequestLogsResponse,
} from "@/api/types";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { EntityIcon } from "@/components/EntityIcon";
import { CopyIconButton, JsonViewer } from "@/components/ui/JsonViewer";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { AgentIconsContext } from "@/lib/agentIcons";
import { resolveAgentIcon } from "@/lib/brandIcons";
import {
  formatLatency,
  formatNanos,
  formatNumber,
  formatShortDate,
  formatShortTime,
  toLocalInput,
} from "@/lib/format";
import { extractResponseText, formatResponseJson } from "@/lib/responseText";

const PAGE_SIZE = 20;
const POLL_INTERVAL_MS = 5000;

type FilterKey = keyof RequestLogFilter;
type UrlFilterKey = Exclude<FilterKey, "page" | "page_size">;

// 14 个查询参数里除分页外的 12 个：全部取自 URL，queryKey 也全部带上。
const FILTER_KEYS: UrlFilterKey[] = [
  "start",
  "end",
  "api_key_id",
  "api_key_hash",
  "model",
  "provider_model_id",
  "path",
  "status_code",
  "stream",
  "min_latency_ms",
  "max_latency_ms",
  "q",
];

const ADVANCED_FILTER_KEYS: UrlFilterKey[] = [
  "provider_model_id",
  "api_key_hash",
  "path",
  "status_code",
  "min_latency_ms",
  "max_latency_ms",
];

// 列表接口的时间边界只认 YYYY-MM-DD 或 RFC3339；datetime-local 的值是本地墙上时间，
// 按现有页面约定（见 billing/rates.tsx）转成 UTC ISO 字符串，纯日期原样透传。
function timeBound(value: string): string {
  if (!value || !value.includes("T")) return value;
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? value : d.toISOString();
}

// 正文与白名单头都可能是 JSON；能解析就缩进美化，失败则原样展示。
function pretty(text: string): string {
  if (!text) return "";
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}

// 头名里带凭据语义的一律脱敏：白名单头集之外也可能由 ES/CLS 等外部日志源带入。
const SENSITIVE_HEADER = /authorization|api[-_]?key|auth|cookie|token|secret|credential|password/i;
const REDACTED = "***";

/** redactHeaders 把请求/响应头里的敏感值替换为 ***；展示与复制共用同一份文本。 */
export function redactHeaders(text: string): string {
  if (!text) return text;
  try {
    const parsed: unknown = JSON.parse(text);
    if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
      const out: Record<string, unknown> = {};
      for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
        out[key] = SENSITIVE_HEADER.test(key)
          ? Array.isArray(value) ? value.map(() => REDACTED) : REDACTED
          : value;
      }
      return JSON.stringify(out, null, 2);
    }
  } catch {
    // 非 JSON 头文本按 "Name: value" 逐行处理。
  }
  return text
    .split("\n")
    .map((line) => {
      const colon = line.indexOf(":");
      return colon > 0 && SENSITIVE_HEADER.test(line.slice(0, colon))
        ? line.slice(0, colon) + ": " + REDACTED
        : line;
    })
    .join("\n");
}

// copyText 优先走 Clipboard API；纯 HTTP 部署下 navigator.clipboard 不存在（非安全上下文），
// 或权限被拒时退回隐藏 textarea + execCommand("copy")，并以 execCommand 的返回值作为成功判定。
async function copyText(text: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 落到下面的兼容路径。
    }
  }
  const el = document.createElement("textarea");
  el.value = text;
  el.setAttribute("readonly", "");
  el.style.position = "fixed";
  el.style.opacity = "0";
  document.body.appendChild(el);
  el.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  }
  document.body.removeChild(el);
  return ok;
}

function CopyButton({
  text,
  label,
  className,
}: {
  text: string;
  label?: string;
  className?: string;
}) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  return (
    <Button
      theme="default"
      variant="outline"
      className={className}
      onClick={() => {
        void copyText(text).then((ok) => {
          if (!ok) return;
          setCopied(true);
          window.clearTimeout(timer.current);
          timer.current = window.setTimeout(() => setCopied(false), 1500);
        });
      }}
    >
      {copied ? t("common.copied") : (label ?? t("common.copy"))}
    </Button>
  );
}

function FilterField({
  label,
  children,
  className = "",
}: {
  label: string;
  children: ReactNode;
  className?: string;
}) {
  return (
    <label className={"flex min-w-0 flex-col gap-1 " + className}>
      <span className="text-[11px] font-medium text-slate-500">{label}</span>
      {children}
    </label>
  );
}

function SearchIcon() {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      className="h-3.5 w-3.5 text-slate-400"
    >
      <circle cx="7" cy="7" r="4.5" />
      <path d="M10.5 10.5L14 14" />
    </svg>
  );
}

function PaneTab({
  active,
  onClick,
  children,
  tabRole = false,
}: {
  active: boolean;
  onClick: () => void;
  children: ReactNode;
  tabRole?: boolean;
}) {
  return (
    <button
      type="button"
      role={tabRole ? "tab" : undefined}
      aria-selected={tabRole ? active : undefined}
      aria-pressed={tabRole ? undefined : active}
      onClick={onClick}
      className={
        "rounded px-2 py-0.5 text-[11px] font-medium transition-colors " +
        (active ? "bg-blue-50 text-blue-700" : "text-slate-500 hover:text-slate-700")
      }
    >
      {children}
    </button>
  );
}

function PreBlock({ text }: { text: string }) {
  return (
    <div className="relative h-[420px] overflow-hidden rounded-md border border-line bg-surface-muted">
      <div className="absolute right-2 top-2 z-10 flex items-center gap-0.5 rounded border border-line bg-surface/95 p-0.5 shadow-sm">
        <CopyIconButton text={text} />
      </div>
      <pre className="h-full overflow-auto whitespace-pre-wrap break-all p-3 pr-10 font-mono text-xs text-slate-800">
        {pretty(text) || "—"}
      </pre>
    </div>
  );
}

function MarkdownBlock({ text }: { text: string }) {
  return (
    <div className="relative h-[420px] overflow-hidden rounded-md border border-line bg-surface-muted">
      <div className="absolute right-2 top-2 z-10 flex items-center gap-0.5 rounded border border-line bg-surface/95 p-0.5 shadow-sm">
        <CopyIconButton text={text} />
      </div>
      <div className="md-body h-full overflow-auto p-3 pr-10">
        <Markdown remarkPlugins={[remarkGfm]}>{text}</Markdown>
      </div>
    </div>
  );
}

function RequestPane({ body, headers }: { body: string; headers: string }) {
  const { t } = useI18n();
  const [tab, setTab] = useState<"body" | "headers">("body");
  return (
    <div className="flex min-w-0 flex-col">
      <div className="flex h-10 shrink-0 items-center gap-2 overflow-x-auto border-b border-line px-3">
        <span className="text-sm font-semibold text-slate-700">{t("requestLogs.request")}</span>
        <div className="flex items-center rounded-md border border-line p-0.5">
          <PaneTab active={tab === "body"} onClick={() => setTab("body")}>
            {t("requestLogs.body")}
          </PaneTab>
          <PaneTab active={tab === "headers"} onClick={() => setTab("headers")}>
            {t("requestLogs.headers")}
          </PaneTab>
        </div>
      </div>
      <div className="p-3">
        {tab === "body" ? (
          <JsonViewer text={pretty(body) || "—"} className="h-[420px]" />
        ) : (
          <PreBlock text={redactHeaders(headers)} />
        )}
      </div>
    </div>
  );
}

// 响应正文支持在「JSON」「Markdown」与「原文」间切换：JSON 展示完整响应，
// Markdown 只渲染 Output/Content 文本，原文保留原始响应。
function ResponsePane({ body, headers }: { body: string; headers: string }) {
  const { t } = useI18n();
  const [paneTab, setPaneTab] = useState<"body" | "headers">("body");
  const [bodyTab, setBodyTab] = useState<"json" | "markdown" | "raw">("json");
  // 正文可能是数百 KB 的 SSE/JSON，且详情每 5 秒重取；只在 body 变化时解析一次。
  const rawText = useMemo(() => pretty(body) || "—", [body]);
  const jsonText = useMemo(() => formatResponseJson(body) || "—", [body]);
  const markdownText = useMemo(() => extractResponseText(body) ?? rawText, [body, rawText]);
  const tabs: { key: "json" | "markdown" | "raw"; label: string }[] = [
    { key: "json", label: t("requestLogs.responseBodyJson") },
    { key: "markdown", label: t("requestLogs.responseBodyMarkdown") },
    { key: "raw", label: t("requestLogs.responseBodyRaw") },
  ];
  return (
    <div className="flex min-w-0 flex-col border-t border-line lg:border-l lg:border-t-0">
      <div className="flex h-10 shrink-0 items-center gap-2 overflow-x-auto border-b border-line px-3">
        <span className="text-sm font-semibold text-slate-700">{t("requestLogs.response")}</span>
        <div className="flex items-center rounded-md border border-line p-0.5">
          <PaneTab active={paneTab === "body"} onClick={() => setPaneTab("body")}>
            {t("requestLogs.body")}
          </PaneTab>
          <PaneTab active={paneTab === "headers"} onClick={() => setPaneTab("headers")}>
            {t("requestLogs.headers")}
          </PaneTab>
        </div>
        {paneTab === "body" ? (
          <div role="tablist" aria-label={t("requestLogs.responseBody")} className="ml-auto flex items-center rounded-md border border-line p-0.5">
            {tabs.map((item) => (
              <PaneTab
                key={item.key}
                tabRole
                active={bodyTab === item.key}
                onClick={() => setBodyTab(item.key)}
              >
                {item.label}
              </PaneTab>
            ))}
          </div>
        ) : null}
      </div>
      <div className="p-3">
        {paneTab === "headers" ? (
          <PreBlock text={redactHeaders(headers)} />
        ) : bodyTab === "markdown" ? (
          <MarkdownBlock text={markdownText} />
        ) : bodyTab === "raw" ? (
          <PreBlock text={body} />
        ) : (
          <JsonViewer text={jsonText} className="h-[420px]" />
        )}
      </div>
    </div>
  );
}

function MetaCell({
  label,
  value,
  className = "",
}: {
  label: string;
  value: ReactNode;
  className?: string;
}) {
  return (
    <div className={"min-w-0 " + className}>
      <div className="text-[11px] font-medium text-slate-500">{label}</div>
      <div
        className="mt-0.5 truncate font-mono text-xs font-medium text-slate-700"
        title={typeof value === "string" ? value : undefined}
      >
        {value}
      </div>
    </div>
  );
}

function LogDetail({
  row,
  detail,
  providerModelLabel,
  currency,
  isLoading,
  isError,
  error,
  onRetry,
  onClose,
}: {
  row?: RequestLogRow;
  detail?: RequestLogDetail;
  providerModelLabel: string;
  currency: string;
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  onRetry: () => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const info = detail ?? row;
  const ok = info ? info.status_code >= 200 && info.status_code < 300 : false;
  return (
    <div className="bg-surface">
      <div className="flex flex-wrap items-center gap-2 border-b border-line bg-surface-muted px-3 py-2.5">
        <span className="text-sm font-semibold text-slate-700">{t("requestLogs.details")}</span>
        {info ? (
          <>
            <Badge tone={ok ? "green" : info.status_code >= 500 ? "red" : "amber"}>
              {ok ? t("requestLogs.success") : (info.error || String(info.status_code))}
            </Badge>
            <span className="font-mono text-xs text-slate-600">
              {info.method} {info.path}
            </span>
            <Badge tone={info.stream ? "amber" : "slate"}>
              {info.stream ? t("requestLogs.streaming") : t("requestLogs.nonStreaming")}
            </Badge>
            {info.stream ? (
              <span className="text-[11px] text-slate-500">{t("requestLogs.streamNote")}</span>
            ) : null}
          </>
        ) : null}
        <div className="ml-auto flex items-center gap-1">
          {detail ? (
            <CopyButton
              className="px-2 py-1 text-xs"
              label={t("requestLogs.copyLink")}
              text={typeof window !== "undefined" ? window.location.href : ""}
            />
          ) : null}
          <Button theme="default" variant="text" size="small" onClick={onClose}>
            {t("common.close")}
          </Button>
        </div>
      </div>
      {info ? (
        <div className="grid grid-cols-2 gap-3 border-b border-line px-3 py-3 sm:grid-cols-3 xl:grid-cols-6">
          <MetaCell
            label={t("requestLogs.time")}
            value={formatShortDate(info.created_at) + " " + formatShortTime(info.created_at)}
          />
          <MetaCell label={t("requestLogs.latency")} value={formatLatency(info.latency_ms)} />
          <MetaCell
            label={t("requestLogs.ttft")}
            value={info.stream && info.ttft_ms > 0 ? formatLatency(info.ttft_ms) : "—"}
          />
          <MetaCell label={t("requestLogs.model")} value={info.model || "—"} />
          <MetaCell label={t("requestLogs.upstreamModel")} value={providerModelLabel} />
          <MetaCell label={t("requestLogs.username")} value={info.username || row?.username || "—"} />
          <MetaCell label={t("requestLogs.keyName")} value={info.key_name || row?.key_name || "—"} />
          <MetaCell
            label={t("requestLogs.tokens")}
            className="col-span-2"
            value={
              info.provider
                ? `↑ ${formatNumber(info.prompt_tokens)}  ↓ ${formatNumber(info.completion_tokens)}  ↺ ${formatNumber(info.prompt_cache_read_tokens)}`
                : "—"
            }
          />
          <MetaCell
            label={t("requestLogs.cost")}
            value={info.provider ? formatNanos(info.cost_platform_nanos, currency) : "—"}
          />
        </div>
      ) : null}
      {isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : isError ? (
        <QueryError error={error} onRetry={onRetry} />
      ) : detail ? (
        <div className="grid grid-cols-1 divide-y divide-line lg:grid-cols-2 lg:divide-x lg:divide-y-0">
          <RequestPane body={detail.request_body} headers={detail.request_headers} />
          <ResponsePane body={detail.response_body} headers={detail.response_headers} />
        </div>
      ) : null}
    </div>
  );
}

export function RequestLogsPage() {
  const { t } = useI18n();
  const customIcons = useContext(AgentIconsContext);
  const [params, setParams] = useSearchParams();
  const rawPage = Number(params.get("page") ?? "1");
  const page = Number.isFinite(rawPage) && rawPage >= 1 ? Math.floor(rawPage) : 1;
  const expanded = params.get("request_log_id") || null;
  const [showAdvanced, setShowAdvanced] = useState(() =>
    ADVANCED_FILTER_KEYS.some((key) => params.get(key) !== null),
  );

  // 规格 §7.8：URL 未带时间边界时默认「最近 7 天」。起点随挂载固定；终点取当前时间，
  // 并在每次轮询时刷新，保证新日志落在窗口内，且不改变 queryKey（避免额外重查）。
  // 值与 datetime-local 控件同格式，提交时经 timeBound 转换。
  const [defaultStart] = useState(() => toLocalInput(new Date(Date.now() - 7 * 86400000)));
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(new Date()), POLL_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, []);
  const defaultRange = { start: defaultStart, end: toLocalInput(now) };

  // 筛选值与页码都以 URL search params 为唯一来源；URL 未给 start/end 时回退到默认区间。
  const filter: RequestLogFilter = {
    start: params.get("start") || defaultRange.start,
    end: params.get("end") || defaultRange.end,
    api_key_id: params.get("api_key_id") ?? "",
    api_key_hash: params.get("api_key_hash") ?? "",
    model: params.get("model") ?? "",
    provider_model_id: params.get("provider_model_id") ?? "",
    path: params.get("path") ?? "",
    status_code: params.get("status_code") ?? "",
    stream: params.get("stream") ?? "",
    min_latency_ms: params.get("min_latency_ms") ?? "",
    max_latency_ms: params.get("max_latency_ms") ?? "",
    q: params.get("q") ?? "",
    page: String(page),
    page_size: String(PAGE_SIZE),
  };

  const search = new URLSearchParams();
  FILTER_KEYS.forEach((key) => {
    const raw = filter[key];
    if (!raw) return;
    search.set(key, key === "start" || key === "end" ? timeBound(raw) : raw);
  });
  search.set("page", String(page));
  search.set("page_size", String(PAGE_SIZE));
  const queryString = search.toString();

  // queryKey 只带稳定筛选值：默认终点随 now 滚动，但不能让 queryKey 变化丢切主动刷新。
  const queryKeyFilter = { ...filter, start: params.get("start") ?? "", end: params.get("end") ?? "" };
  // 列表与当前详情每 5 秒自动刷新。
  const logs = useQuery({
    queryKey: ["request-logs", queryKeyFilter],
    queryFn: () => api<RequestLogsResponse>("/admin/request-logs?" + queryString),
    refetchInterval: POLL_INTERVAL_MS,
  });
  const keys = useQuery({
    queryKey: ["keys"],
    queryFn: () => api<{ keys: ApiKey[] }>("/admin/keys"),
  });
  const providerModels = useQuery({
    queryKey: ["provider-models"],
    queryFn: () => api<{ models: ProviderModel[] }>("/admin/provider-models"),
  });
  const providerModelNames = new Map<number, string>();
  (providerModels.data?.models ?? []).forEach((m) =>
    providerModelNames.set(m.id, m.model_name || m.model_id),
  );
  const providerModelProviders = new Map<number, string>();
  (providerModels.data?.models ?? []).forEach((m) =>
    providerModelProviders.set(m.id, m.provider || ""),
  );
  const settings = useQuery({
    queryKey: ["settings"],
    queryFn: () => api<{ platform_currency: string }>("/admin/settings"),
  });
  const platformCurrency = settings.data?.platform_currency || "CNY";
  const detail = useQuery({
    queryKey: ["request-log-detail", expanded],
    queryFn: () => api<RequestLogDetail>("/admin/request-logs/" + encodeURIComponent(expanded ?? "")),
    enabled: expanded !== null,
    refetchInterval: expanded === null ? false : POLL_INTERVAL_MS,
  });

  function patch(next: Record<string, string>) {
    const merged = new URLSearchParams(params);
    Object.entries(next).forEach(([k, v]) => (v === "" ? merged.delete(k) : merged.set(k, v)));
    setParams(merged, { replace: true });
  }

  // 改任一筛选都把页码重置回第一页。
  function setFilter(key: UrlFilterKey, value: string) {
    patch({ [key]: value, page: "1" });
  }

  function resetFilters() {
    const next = new URLSearchParams(params);
    FILTER_KEYS.forEach((key) => next.delete(key));
    next.set("page", "1");
    setParams(next, { replace: true });
  }

  function toggleLog(id: string) {
    patch({ request_log_id: expanded === id ? "" : id });
  }

  // 行级 Enter/Space 展开契约：TDesign Table 行通过 rowAttributes 带 aria-expanded，
  // 键盘事件统一在表格容器上捕获，避免给每个 tr 单独挂监听。
  function onTableKeyDown(e: ReactKeyboardEvent<HTMLDivElement>) {
    if (e.key !== "Enter" && e.key !== " ") return;
    const tr = (e.target as HTMLElement).closest<HTMLElement>("tr[aria-expanded]");
    if (!tr) return;
    e.preventDefault();
    const id = tr.getAttribute("data-row-id");
    if (id !== null) toggleLog(id);
  }

  const rows = logs.data?.logs ?? [];
  const total = logs.data?.total ?? 0;
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const upstreamModelLabel = (r: RequestLogRow) => {
    if (!r.provider_model_id || r.provider_model_id <= 0) return "—";
    const name = providerModelNames.get(r.provider_model_id);
    return name ? `${name} (#${r.provider_model_id})` : `#${r.provider_model_id}`;
  };
  const upstreamProviderLabel = (r: RequestLogRow) =>
    providerModelProviders.get(r.provider_model_id) || r.provider || "";
  // 缓存利用率 = 缓存命中 token / 输入 token；与用量页 cacheReadRatio 同口径。
  const cacheHitRatioText = (r: RequestLogRow): string | null => {
    if (r.prompt_tokens <= 0) return null;
    const ratio = (r.prompt_cache_read_tokens * 100) / r.prompt_tokens;
    return `${Number.isInteger(ratio) ? ratio.toFixed(0) : ratio.toFixed(1)}%`;
  };

  const columns: TableProps<RequestLogRow>["columns"] = [
    {
      colKey: "time",
      title: t("requestLogs.time"),
      width: 128,
      className: "whitespace-nowrap",
      cell: ({ row }) => (
        <span
          className="flex items-start gap-1 font-mono text-xs leading-4 text-slate-600"
          title={formatShortDate(row.created_at) + " " + formatShortTime(row.created_at)}
        >
          <span className="w-2 shrink-0 text-slate-500">{expanded === row.id ? "▾" : "▸"}</span>
          <span className="flex flex-col">
            <span>{formatShortDate(row.created_at)}</span>
            <span className="text-slate-500">{formatShortTime(row.created_at)}</span>
          </span>
        </span>
      ),
    },
    {
      colKey: "agent",
      title: t("requestLogs.agent"),
      width: 56,
      className: "whitespace-nowrap",
      cell: ({ row }) =>
        row.agent ? (
          <span title={row.agent} className="inline-flex items-center">
            <EntityIcon icon={resolveAgentIcon(row.agent, customIcons)} />
          </span>
        ) : (
          "—"
        ),
    },
    {
      // 不设 width：吃掉其余定宽列分配后的剩余空间，长模型名靠 truncate + title 展示。
      colKey: "model",
      title: t("requestLogs.model"),
      className: "whitespace-nowrap",
      cell: ({ row }) => (
        <span className="block truncate font-medium" title={row.model || undefined}>
          {row.model || "—"}
        </span>
      ),
    },
    {
      colKey: "upstreamModel",
      title: t("requestLogs.upstreamModel"),
      width: 180,
      className: "whitespace-nowrap",
      cell: ({ row }) => (
        <div className="flex min-w-0 flex-col">
          <span className="truncate" title={upstreamProviderLabel(row) || undefined}>
            {upstreamProviderLabel(row) || "—"}
          </span>
          <span className="truncate text-xs text-slate-500" title={upstreamModelLabel(row)}>
            {upstreamModelLabel(row)}
          </span>
        </div>
      ),
    },
    {
      colKey: "username",
      title: t("requestLogs.username"),
      width: 96,
      className: "whitespace-nowrap",
      cell: ({ row }) => (
        <div className="flex min-w-0 flex-col">
          <span className="truncate" title={row.username || undefined}>
            {row.username || "—"}
          </span>
          {row.key_name ? (
            <span className="truncate text-xs text-slate-500" title={row.key_name}>
              {row.key_name}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      colKey: "tokens",
      title: t("requestLogs.tokens"),
      width: 150,
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) =>
        row.provider ? (
          <div className="flex min-w-0 flex-col text-xs leading-4">
            <div className="flex items-center gap-2">
              <span title={t("requestLogs.promptTokens")}>↑{formatNumber(row.prompt_tokens)}</span>
              <span title={t("requestLogs.completionTokens")}>↓{formatNumber(row.completion_tokens)}</span>
            </div>
            <span className="truncate text-slate-500" title={t("requestLogs.cacheReadTokens")}>
              ↺{formatNumber(row.prompt_cache_read_tokens)}
              {cacheHitRatioText(row) ? ` (${cacheHitRatioText(row)})` : null}
            </span>
          </div>
        ) : (
          "—"
        ),
    },
    {
      colKey: "latency",
      title: t("requestLogs.totalLatency"),
      width: 112,
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => (
        <div className="flex flex-col text-xs">
          <span>{formatLatency(row.latency_ms)}</span>
          {row.stream && row.ttft_ms > 0 ? (
            <span className="text-slate-500">TTFT {formatLatency(row.ttft_ms)}</span>
          ) : null}
        </div>
      ),
    },
    {
      colKey: "cost",
      title: t("requestLogs.cost"),
      width: 120,
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => (row.provider ? formatNanos(row.cost_platform_nanos, platformCurrency) : "—"),
    },
    {
      colKey: "status",
      title: t("requestLogs.status"),
      width: 110,
      className: "whitespace-nowrap",
      cell: ({ row }) => {
        const ok = row.status_code >= 200 && row.status_code < 300;
        return (
          <div className="flex flex-col items-start gap-1">
            <Badge tone={ok ? "green" : row.status_code >= 500 ? "red" : "amber"}>
              {ok ? t("requestLogs.success") : (row.error || String(row.status_code))}
            </Badge>
            <Badge tone={row.stream ? "amber" : "slate"}>
              {row.stream ? t("requestLogs.streaming") : t("requestLogs.nonStreaming")}
            </Badge>
          </div>
        );
      },
    },
  ];

  const selectedRow = rows.find((row) => row.id === expanded);
  const hasFilters = FILTER_KEYS.some((key) => params.get(key) !== null);
  const advancedFilterCount = ADVANCED_FILTER_KEYS.filter((key) => params.get(key)).length;

  return (
    <section>
      <PageHeader title={t("nav.requestLogs")} />

      <div className="mb-4 rounded-2xl border border-line bg-surface-muted/40 p-3 sm:p-4">
        <div className="flex flex-wrap items-end gap-2.5">
          <FilterField label={t("requestLogs.search")} className="min-w-[220px] flex-1">
            <Input
              value={filter.q}
              onChange={(value) => setFilter("q", value)}
              placeholder={t("requestLogs.searchPlaceholder")}
              prefixIcon={<SearchIcon />}
            />
          </FilterField>
          <div className="flex items-center gap-1.5 pb-0.5">
            <Button
              theme="default"
              variant="text"
              size="small"
              className="h-9"
              aria-expanded={showAdvanced}
              onClick={() => setShowAdvanced((v) => !v)}
            >
              {showAdvanced ? t("requestLogs.lessFilters") : t("requestLogs.moreFilters")}
              {advancedFilterCount > 0 ? ` (${advancedFilterCount})` : ""}
            </Button>
            {hasFilters ? (
              <Button theme="default" variant="text" size="small" className="h-9" onClick={resetFilters}>
                {t("requestLogs.resetFilters")}
              </Button>
            ) : null}
          </div>
        </div>
        <div className="mt-3 grid grid-cols-2 gap-2.5 md:grid-cols-3 xl:grid-cols-5">
          <FilterField label={t("requestLogs.start")} className="col-span-2 sm:col-span-1">
            <DatePicker
              enableTimePicker
              allowInput
              needConfirm={false}
              clearable
              format="YYYY-MM-DD HH:mm"
              value={toPickerText("datetime-local", filter.start)}
              onChange={(value) => setFilter("start", fromPickerValue("datetime-local", value))}
            />
          </FilterField>
          <FilterField label={t("requestLogs.end")} className="col-span-2 sm:col-span-1">
            <DatePicker
              enableTimePicker
              allowInput
              needConfirm={false}
              clearable
              format="YYYY-MM-DD HH:mm"
              value={toPickerText("datetime-local", filter.end)}
              onChange={(value) => setFilter("end", fromPickerValue("datetime-local", value))}
            />
          </FilterField>
          <FilterField label={t("requestLogs.apiKey")}>
            <Select
              value={filter.api_key_id}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: "", label: t("requestLogs.allKeys") },
                ...(keys.data?.keys ?? []).map((k) => ({ value: String(k.id), label: `${k.name} (#${k.id})` })),
              ]}
              onChange={(value) => setFilter("api_key_id", String(value))}
            />
          </FilterField>
          <FilterField label={t("requestLogs.model")}>
            <Input value={filter.model} onChange={(value) => setFilter("model", value)} />
          </FilterField>
          <FilterField label={t("requestLogs.stream")}>
            <Select
              value={filter.stream}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: "", label: t("requestLogs.allStream") },
                { value: "true", label: t("requestLogs.streaming") },
                { value: "false", label: t("requestLogs.nonStreaming") },
              ]}
              onChange={(value) => setFilter("stream", String(value))}
            />
          </FilterField>
        </div>
        {showAdvanced ? (
          <div className="mt-2.5 grid grid-cols-2 gap-2.5 border-t border-line pt-2.5 md:grid-cols-3 xl:grid-cols-5">
            <FilterField label={t("requestLogs.providerModelId")}>
              <Input
                value={filter.provider_model_id}
                onChange={(value) => setFilter("provider_model_id", value)}
              />
            </FilterField>
            <FilterField label={t("requestLogs.path")}>
              <Input
                value={filter.path}
                onChange={(value) => setFilter("path", value)}
                placeholder="/v1/chat/completions"
              />
            </FilterField>
            <FilterField label={t("requestLogs.statusCode")}>
              <Input value={filter.status_code} onChange={(value) => setFilter("status_code", value)} />
            </FilterField>
            <FilterField label={t("requestLogs.minLatency")}>
              <Input
                type="number"
                value={filter.min_latency_ms}
                onChange={(value) => setFilter("min_latency_ms", value)}
              />
            </FilterField>
            <FilterField label={t("requestLogs.maxLatency")}>
              <Input
                type="number"
                value={filter.max_latency_ms}
                onChange={(value) => setFilter("max_latency_ms", value)}
              />
            </FilterField>
          </div>
        ) : null}
      </div>

      {logs.isError ? (
        <QueryError error={logs.error} onRetry={() => void logs.refetch()} />
      ) : logs.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        <EmptyState title={t("requestLogs.emptyTitle")} />
      ) : (
        <div className="overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-surface-muted px-4 py-2">
            <div className="flex items-center gap-2 text-xs text-slate-500">
              <span className="font-medium text-slate-700">{t("requestLogs.listTitle")}</span>
              <Badge>{formatNumber(total)}</Badge>
            </div>
            <div className="flex items-center gap-1.5 text-xs text-slate-500">
              <Button
                theme="default"
                variant="outline"
                size="small"
                disabled={page <= 1}
                tag="button"
                onClick={() => patch({ page: String(page - 1) })}
              >
                {t("requestLogs.prev")}
              </Button>
              <span className="px-1 tabular-nums">
                {page}/{totalPages}
              </span>
              <Button
                theme="default"
                variant="outline"
                size="small"
                disabled={page * PAGE_SIZE >= total}
                tag="button"
                onClick={() => patch({ page: String(page + 1) })}
              >
                {t("requestLogs.next")}
              </Button>
            </div>
          </div>
          <div className="aigate-table overflow-x-auto" onKeyDown={onTableKeyDown}>
            <Table
              columns={columns}
              data={rows}
              rowKey="id"
              expandedRowKeys={rows.filter((row) => row.id === expanded).map((row) => row.id)}
              expandedRow={({ row }) => (
                <LogDetail
                  row={row}
                  detail={detail.data}
                  providerModelLabel={upstreamModelLabel(detail.data ?? row)}
                  currency={platformCurrency}
                  isLoading={detail.isLoading}
                  isError={detail.isError}
                  error={detail.error}
                  onRetry={() => void detail.refetch()}
                  onClose={() => toggleLog(row.id)}
                />
              )}
              expandIcon={false}
              rowAttributes={(params) => ({
                "aria-expanded": String(expanded === params.row.id),
                tabIndex: "0",
                "data-row-id": params.row.id,
              })}
              rowClassName={(params) =>
                "cursor-pointer transition-colors focus-visible:outline focus-visible:outline-2 focus-visible:outline-blue-500 " +
                (expanded === params.row.id ? "bg-blue-50" : "hover:bg-surface-hover")
              }
              onRowClick={({ row }) => toggleLog(row.id)}
            />
          </div>
        </div>
      )}

      {expanded && !selectedRow ? (
        <div className="mt-3 overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <LogDetail
            detail={detail.data}
            providerModelLabel={detail.data ? upstreamModelLabel(detail.data) : "—"}
            currency={platformCurrency}
            isLoading={detail.isLoading}
            isError={detail.isError}
            error={detail.error}
            onRetry={() => void detail.refetch()}
            onClose={() => patch({ request_log_id: "" })}
          />
        </div>
      ) : null}
    </section>
  );
}
