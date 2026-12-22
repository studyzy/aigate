import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";

import type {
  ApiKey,
  ProviderModel,
  RequestLogDetail,
  RequestLogFilter,
  RequestLogRow,
  RequestLogsResponse,
} from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import type { Column } from "@/components/ui/Table";
import { Badge, Button, EmptyState, Field, Input, PageHeader, Select, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime, formatLatency, formatNanos, formatNumber, toLocalInput } from "@/lib/format";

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

function CopyButton({ text }: { text: string }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  return (
    <Button
      variant="secondary"
      onClick={() => {
        void copyText(text).then((ok) => {
          if (!ok) return;
          setCopied(true);
          window.clearTimeout(timer.current);
          timer.current = window.setTimeout(() => setCopied(false), 1500);
        });
      }}
    >
      {copied ? t("common.copied") : t("common.copy")}
    </Button>
  );
}

function BodyBlock({ title, text }: { title: string; text: string }) {
  return (
    <div className="mb-3">
      <div className="mb-1 flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-slate-500">{title}</span>
        <CopyButton text={text} />
      </div>
      <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-all rounded-md bg-code p-3 text-xs text-[rgb(var(--code-fg))]">
        {pretty(text) || "—"}
      </pre>
    </div>
  );
}

export function RequestLogsPage() {
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const rawPage = Number(params.get("page") ?? "1");
  const page = Number.isFinite(rawPage) && rawPage >= 1 ? Math.floor(rawPage) : 1;
  const [expanded, setExpanded] = useState<string | null>(null);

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

  const rows = logs.data?.logs ?? [];
  const total = logs.data?.total ?? 0;

  const columns: Column<RequestLogRow>[] = [
    { key: "time", header: t("requestLogs.time"), render: (r) => formatDateTime(r.created_at) },
    { key: "model", header: t("requestLogs.model"), render: (r) => r.model || "—" },
    {
      key: "upstreamModel",
      header: t("requestLogs.upstreamModel"),
      render: (r) => {
        if (!r.provider_model_id || r.provider_model_id <= 0) return "—";
        const name = providerModelNames.get(r.provider_model_id);
        return name ? `${name} (#${r.provider_model_id})` : `#${r.provider_model_id}`;
      },
    },
    // provider 非空表示这一行成功关联到用量日志；缺失时各用量派生列统一显示 —。
    { key: "promptTokens", header: t("requestLogs.promptTokens"), render: (r) => (r.provider ? formatNumber(r.prompt_tokens) : "—"), className: "tabular-nums" },
    { key: "completionTokens", header: t("requestLogs.completionTokens"), render: (r) => (r.provider ? formatNumber(r.completion_tokens) : "—"), className: "tabular-nums" },
    { key: "cacheReadTokens", header: t("requestLogs.cacheReadTokens"), render: (r) => (r.provider ? formatNumber(r.prompt_cache_read_tokens) : "—"), className: "tabular-nums" },
    { key: "cost", header: t("requestLogs.cost"), render: (r) => (r.provider ? formatNanos(r.cost_platform_nanos, platformCurrency) : "—"), className: "tabular-nums" },
    { key: "latency", header: t("requestLogs.totalLatency"), render: (r) => formatLatency(r.latency_ms), className: "tabular-nums" },
    { key: "provider", header: t("requestLogs.provider"), render: (r) => r.provider || "—" },
    { key: "ttft", header: t("requestLogs.ttft"), render: (r) => (r.stream && r.ttft_ms > 0 ? formatLatency(r.ttft_ms) : "—"), className: "tabular-nums" },
    { key: "username", header: t("requestLogs.username"), render: (r) => r.username || "—" },
    { key: "keyName", header: t("requestLogs.keyName"), render: (r) => r.key_name || "—" },
    {
      key: "status",
      header: t("requestLogs.status"),
      render: (r) =>
        r.status_code >= 200 && r.status_code < 300 ? (
          <Badge tone="green">{t("requestLogs.success")}</Badge>
        ) : (
          <Badge tone={r.status_code >= 500 ? "red" : "amber"}>{r.error || String(r.status_code)}</Badge>
        ),
    },
  ];

  return (
    <section>
      <PageHeader title={t("nav.requestLogs")} />

      <div className="mb-4 grid grid-cols-2 gap-3 rounded-xl border border-line bg-surface p-4 md:grid-cols-4">
        <Field label={t("requestLogs.start")}>
          <Input type="datetime-local" value={filter.start} onChange={(e) => setFilter("start", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.end")}>
          <Input type="datetime-local" value={filter.end} onChange={(e) => setFilter("end", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.apiKey")}>
          <Select value={filter.api_key_id} onChange={(e) => setFilter("api_key_id", e.target.value)}>
            <option value="">{t("requestLogs.allKeys")}</option>
            {(keys.data?.keys ?? []).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name} (#{k.id})
              </option>
            ))}
          </Select>
        </Field>
        <Field label={t("requestLogs.model")}>
          <Input value={filter.model} onChange={(e) => setFilter("model", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.providerModelId")}>
          <Input
            inputMode="numeric"
            value={filter.provider_model_id}
            onChange={(e) => setFilter("provider_model_id", e.target.value)}
          />
        </Field>
        <Field label={t("requestLogs.path")}>
          <Input value={filter.path} onChange={(e) => setFilter("path", e.target.value)} placeholder="/v1/chat/completions" />
        </Field>
        <Field label={t("requestLogs.statusCode")}>
          <Input inputMode="numeric" value={filter.status_code} onChange={(e) => setFilter("status_code", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.stream")}>
          <Select value={filter.stream} onChange={(e) => setFilter("stream", e.target.value)}>
            <option value="">{t("requestLogs.allStream")}</option>
            <option value="true">{t("requestLogs.streaming")}</option>
            <option value="false">{t("requestLogs.nonStreaming")}</option>
          </Select>
        </Field>
        <Field label={t("requestLogs.minLatency")}>
          <Input type="number" min={0} value={filter.min_latency_ms} onChange={(e) => setFilter("min_latency_ms", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.maxLatency")}>
          <Input type="number" min={0} value={filter.max_latency_ms} onChange={(e) => setFilter("max_latency_ms", e.target.value)} />
        </Field>
        <Field label={t("requestLogs.search")}>
          <Input value={filter.q} onChange={(e) => setFilter("q", e.target.value)} />
        </Field>
      </div>

      {logs.isError ? (
        <QueryError error={logs.error} onRetry={() => void logs.refetch()} />
      ) : logs.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        <EmptyState title={t("requestLogs.emptyTitle")} />
      ) : (
        <>
          <div className="overflow-x-auto rounded-xl border border-line bg-surface">
            <table className="min-w-full divide-y divide-line text-sm">
              <thead className="bg-surface-muted text-left text-xs font-medium uppercase tracking-wide text-slate-500">
                <tr>
                  {columns.map((c) => (
                    <th key={c.key} className={"whitespace-nowrap px-4 py-2 " + (c.className ?? "")}>
                      {c.header}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((row) => (
                  <tr
                    key={row.id}
                    onClick={() => setExpanded(expanded === row.id ? null : row.id)}
                    className={"cursor-pointer " + (expanded === row.id ? "bg-blue-50" : "hover:bg-surface-raised")}
                  >
                    {columns.map((c) => (
                      <td key={c.key} className={"whitespace-nowrap px-4 py-2 align-middle " + (c.className ?? "")}>
                        {c.render(row)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="mt-3 flex items-center justify-between text-sm text-slate-600">
            <span>
              {formatNumber(total)} · {page}/{Math.max(1, Math.ceil(total / PAGE_SIZE))}
            </span>
            <div className="flex gap-2">
              <Button variant="secondary" disabled={page <= 1} onClick={() => patch({ page: String(page - 1) })}>
                {t("requestLogs.prev")}
              </Button>
              <Button variant="secondary" disabled={page * PAGE_SIZE >= total} onClick={() => patch({ page: String(page + 1) })}>
                {t("requestLogs.next")}
              </Button>
            </div>
          </div>
        </>
      )}

      {expanded !== null ? (
        <div className="mt-3 rounded-xl border border-line bg-surface p-4">
          <div className="mb-2 flex items-center gap-2">
            <span className="text-sm font-medium text-slate-700">{t("requestLogs.details")}</span>
            {detail.data?.stream ? (
              <>
                <Badge tone="amber">stream</Badge>
                <span className="text-xs text-slate-500">{t("requestLogs.streamNote")}</span>
              </>
            ) : null}
          </div>
          {detail.isLoading ? (
            <Spinner label={t("common.loading")} />
          ) : detail.isError ? (
            <QueryError error={detail.error} onRetry={() => void detail.refetch()} />
          ) : detail.data ? (
            <>
              <BodyBlock title={t("requestLogs.requestBody")} text={detail.data.request_body} />
              <BodyBlock title={t("requestLogs.responseBody")} text={detail.data.response_body} />
              <BodyBlock title={t("requestLogs.requestHeaders")} text={detail.data.request_headers} />
              <BodyBlock title={t("requestLogs.responseHeaders")} text={detail.data.response_headers} />
            </>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
