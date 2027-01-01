import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useContext, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { Button, DatePicker, Select, Table, type TableProps } from "tdesign-react";

import type {
  ApiKey,
  QuotaUsageResponse,
  UsageSummary,
  UsageSummaryRow,
  UserUsageDashboardResponse,
  UserUsageDashboardRow,
  UserUsageLogRow,
  UserUsageLogsResponse,
} from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { AgentIconsContext } from "@/lib/agentIcons";
import { resolveAgentIcon } from "@/lib/brandIcons";
import { isValidDashboardRange, presetRange, type DateRange, type RangePreset } from "@/lib/dashboardRange";
import { formatDateTime, formatNanosCompact, formatNumber } from "@/lib/format";
import { formatQuotaAmount, pickMonthQuota, quotaUsagePercent } from "@/lib/quotaRules";

import { ActivityHeatmap } from "./ActivityHeatmap";

const PRESET_BUTTONS = [
  { preset: "today", label: "my.dashboard.range.today" },
  { preset: "yesterday", label: "my.dashboard.range.yesterday" },
  { preset: "week", label: "my.dashboard.range.week" },
  { preset: "month", label: "my.dashboard.range.month" },
  { preset: "30d", label: "my.dashboard.range.last30" },
] as const;

const TABS = [
  { key: "agent", label: "my.dashboard.tab.agent" },
  { key: "key", label: "my.dashboard.tab.key" },
  { key: "service_model", label: "my.dashboard.tab.serviceModel" },
  { key: "work_dir", label: "my.dashboard.tab.workDir" },
  { key: "trend", label: "my.dashboard.tab.trend" },
] as const;

type DashboardTab = (typeof TABS)[number]["key"];
type BreakdownGroup = "agent" | "key" | "service_model" | "work_dir";
type SortKey = "requests" | "input" | "output" | "total" | "cost";
type SortDir = "asc" | "desc";
type TrendMetric = "cost" | "tokens";

const PAGE_SIZES = [10, 25, 50, 100];

function sumDailyRows(rows: UsageSummaryRow[]): {
  request_count: number;
  prompt_tokens: number;
  completion_tokens: number;
  cost_platform_nanos: string;
} {
  let requests = 0;
  let promptTokens = 0;
  let completionTokens = 0;
  let cost = 0n;
  for (const row of rows) {
    requests += row.request_count;
    promptTokens += row.prompt_tokens;
    completionTokens += row.completion_tokens;
    const nanos = row.cost_platform_nanos ?? "0";
    if (/^\d+$/.test(nanos)) cost += BigInt(nanos);
  }
  return {
    request_count: requests,
    prompt_tokens: promptTokens,
    completion_tokens: completionTokens,
    cost_platform_nanos: cost.toString(),
  };
}

function sortValue(row: UserUsageDashboardRow, key: SortKey): bigint {
  switch (key) {
    case "requests":
      return BigInt(row.request_count);
    case "input":
      return BigInt(row.prompt_tokens);
    case "output":
      return BigInt(row.completion_tokens);
    case "total":
      return BigInt(row.total_tokens);
    case "cost":
      return BigInt(/^\d+$/.test(row.cost_platform_nanos) ? row.cost_platform_nanos : "0");
  }
}

function sortRows(
  rows: UserUsageDashboardRow[],
  sort: { key: SortKey; dir: SortDir },
): UserUsageDashboardRow[] {
  return [...rows].sort((a, b) => {
    const left = sortValue(a, sort.key);
    const right = sortValue(b, sort.key);
    if (left === right) return 0;
    if (sort.dir === "desc") return left > right ? -1 : 1;
    return left < right ? -1 : 1;
  });
}

/** MyDashboardPage 是登录后的个人首页：额度、活动图、汇总页签与请求明细共用同一时间范围。 */
export function MyDashboardPage() {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const customIcons = useContext(AgentIconsContext);
  const [range, setRange] = useState<DateRange>(() => presetRange("month", new Date()));
  const [preset, setPreset] = useState<RangePreset | "custom">("month");
  const [customStart, setCustomStart] = useState(range.start);
  const [customEnd, setCustomEnd] = useState(range.end);
  const [tab, setTab] = useState<DashboardTab>("agent");
  const [trendMetric, setTrendMetric] = useState<TrendMetric>("cost");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(25);
  const [sort, setSort] = useState<{ key: SortKey; dir: SortDir }>({ key: "cost", dir: "desc" });

  const rangeValid = isValidDashboardRange(range.start, range.end);
  const customValid = isValidDashboardRange(customStart, customEnd);
  const breakdownGroup: BreakdownGroup = tab === "trend" ? "agent" : tab;

  const quota = useQuery({
    queryKey: ["my-dashboard", "quota"],
    queryFn: () => api<QuotaUsageResponse>("/api/user/quota"),
  });
  const keys = useQuery({
    queryKey: ["my-dashboard", "keys"],
    queryFn: () => api<{ keys: ApiKey[] }>("/api/user/keys"),
  });
  const breakdown = useQuery({
    queryKey: ["my-dashboard", "breakdown", range.start, range.end, breakdownGroup],
    queryFn: () =>
      api<UserUsageDashboardResponse>(
        "/api/user/usage/dashboard?group_by=" +
          breakdownGroup +
          "&start=" +
          range.start +
          "&end=" +
          range.end,
      ),
    enabled: tab !== "trend" && rangeValid,
  });
  const daily = useQuery({
    queryKey: ["my-dashboard", "daily", range.start, range.end],
    queryFn: () =>
      api<UsageSummary>(
        "/api/user/usage/summary?group_by=date&start=" + range.start + "&end=" + range.end,
      ),
    enabled: rangeValid,
  });
  const logs = useQuery({
    queryKey: ["my-dashboard", "logs", range.start, range.end, page, pageSize],
    queryFn: () =>
      api<UserUsageLogsResponse>(
        "/api/user/usage/logs?start=" +
          range.start +
          "&end=" +
          range.end +
          "&page=" +
          page +
          "&page_size=" +
          pageSize,
      ),
    enabled: rangeValid,
  });

  const currency =
    breakdown.data?.platform_currency || daily.data?.platform_currency || "";
  const monthRule = pickMonthQuota(quota.data?.usages ?? []);
  // 额度已用金额与看板金额统一走紧凑格式，避免同一页面出现 ¥1.17781546 与 ¥1.1778 两种精度。
  const usedText = monthRule
    ? monthRule.unit === "cost"
      ? formatNanosCompact(monthRule.used, currency)
      : formatQuotaAmount(monthRule.used, monthRule.unit, "")
    : "";
  const limitText = monthRule
    ? monthRule.limit < 0
      ? t("my.dashboard.quotaUnlimited")
      : monthRule.unit === "cost"
        ? formatNanosCompact((BigInt(monthRule.limit) * 1_000_000_000n).toString(), currency)
        : formatQuotaAmount(String(monthRule.limit), monthRule.unit, "")
    : "";
  const percent = monthRule
    ? quotaUsagePercent(monthRule.used, monthRule.limit, monthRule.unit)
    : null;
  // 整数百分比会把 0.08% 显示成 0%；有实际用量时改成 "<1%"，并给进度条留 1% 可见宽度。
  const percentUnderOne =
    percent === 0 && monthRule && /^\d+$/.test(monthRule.used) && BigInt(monthRule.used) > 0n;

  const keyLabel = (id: number | undefined): string => {
    if (id === undefined) return "—";
    return keys.data?.keys.find((item) => item.id === id)?.name ?? "#" + id;
  };
  const dimensionLabel = (row: UserUsageDashboardRow): string => {
    if (tab === "agent") return row.agent || t("my.dashboard.unknownAgent");
    if (tab === "key") return keyLabel(row.api_key_id);
    if (tab === "work_dir") return row.work_dir || t("my.dashboard.unknownWorkDir");
    return row.service_model_name ||
      ((row.service_model_id ?? 0) > 0 ? "#" + row.service_model_id : "—");
  };

  const renderAgentCell = (agent: string | null | undefined) => {
    if (!agent || agent.trim() === "") return t("my.dashboard.unknownAgent");
    return (
      <span className="inline-flex items-center gap-1.5">
        <EntityIcon icon={resolveAgentIcon(agent, customIcons)} />
        {agent}
      </span>
    );
  };
  const toggleSort = (key: SortKey) => {
    setSort((current) =>
      current.key === key
        ? { key, dir: current.dir === "desc" ? "asc" : "desc" }
        : { key, dir: "desc" },
    );
  };
  const sortDir = (key: SortKey): "ascending" | "descending" | "none" =>
    sort.key !== key ? "none" : sort.dir === "asc" ? "ascending" : "descending";
  const sortHeader = (label: string, key: SortKey) => (
    <Button
      theme="default"
      variant="text"
      size="small"
      className={
        "inline-flex items-center gap-1 font-medium px-0 " +
        (sort.key === key ? "text-slate-900" : "text-slate-500")
      }
      onClick={() => toggleSort(key)}
    >
      {label}
      {sort.key === key ? (
        <svg aria-hidden="true" viewBox="0 0 12 12" className="h-3 w-3 text-blue-600" fill="none" stroke="currentColor" strokeWidth="1.6">
          <path
            d={sort.dir === "desc" ? "M2 4l4 4 4-4" : "M2 8l4-4 4 4"}
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      ) : null}
    </Button>
  );
  const dimensionHeader =
    tab === "agent"
      ? t("my.dashboard.col.agent")
      : tab === "key"
        ? t("my.dashboard.col.key")
        : tab === "work_dir"
          ? t("my.dashboard.col.workDir")
          : t("my.dashboard.col.model");

  const groupRows = breakdown.data?.rows ?? [];
  const groupRowKey = (row: UserUsageDashboardRow): string => {
    if (tab === "agent") return "agent:" + (row.agent ?? "");
    if (tab === "key") return "key:" + (row.api_key_id ?? 0);
    if (tab === "work_dir") return "work_dir:" + (row.work_dir ?? "");
    return "model:" + (row.service_model_id ?? 0);
  };
  const sortedGroupRows = useMemo(
    () => sortRows(groupRows, sort).map((row) => ({ ...row, __rowKey: groupRowKey(row) })),
    [groupRows, sort, tab],
  );
  type GroupColumn = NonNullable<TableProps<UserUsageDashboardRow & { __rowKey: string }>["columns"]>[number];
  const sortAttr = (field: SortKey): GroupColumn["attrs"] => (params) => ({
    ...(params.type === "th" ? { "aria-sort": sortDir(field) } : {}),
  });
  const groupColumns: TableProps<UserUsageDashboardRow & { __rowKey: string }>["columns"] = [
    {
      colKey: "dimension",
      title: dimensionHeader,
      cell: ({ row }) => (tab === "agent" ? renderAgentCell(row.agent) : dimensionLabel(row)),
    },
    {
      colKey: "requests",
      title: sortHeader(t("my.dashboard.col.requests"), "requests"),
      cell: ({ row }) => formatNumber(row.request_count),
      className: "tabular-nums",
      attrs: sortAttr("requests"),
    },
    {
      colKey: "input",
      title: sortHeader(t("my.dashboard.col.input"), "input"),
      cell: ({ row }) => formatNumber(row.prompt_tokens),
      className: "tabular-nums",
      attrs: sortAttr("input"),
    },
    {
      colKey: "output",
      title: sortHeader(t("my.dashboard.col.output"), "output"),
      cell: ({ row }) => formatNumber(row.completion_tokens),
      className: "tabular-nums",
      attrs: sortAttr("output"),
    },
    {
      colKey: "total",
      title: sortHeader(t("my.dashboard.col.total"), "total"),
      cell: ({ row }) => formatNumber(row.total_tokens),
      className: "tabular-nums",
      attrs: sortAttr("total"),
    },
    {
      colKey: "cost",
      title: sortHeader(t("my.dashboard.col.cost"), "cost"),
      cell: ({ row }) => formatNanosCompact(row.cost_platform_nanos, currency),
      className: "tabular-nums",
      attrs: sortAttr("cost"),
    },
  ];

  const trends = (daily.data?.rows ?? []).map((row) => ({
    date: row.date?.slice(0, 10) ?? "",
    cost: Number(row.cost_platform_nanos ?? "0") / 1e9,
    tokens: row.total_tokens,
  }));
  const totals =
    tab === "trend"
      ? daily.data
        ? sumDailyRows(daily.data.rows ?? [])
        : null
      : breakdown.data?.totals ?? null;

  const logColumns: TableProps<UserUsageLogRow>["columns"] = [
    {
      colKey: "time",
      title: t("my.dashboard.col.time"),
      cell: ({ row }) => formatDateTime(row.created_at),
    },
    {
      colKey: "agent",
      title: t("my.dashboard.col.agent"),
      cell: ({ row }) => renderAgentCell(row.agent),
    },
    {
      colKey: "model",
      title: t("my.dashboard.col.model"),
      cell: ({ row }) =>
        row.service_model_name ||
        ((row.service_model_id ?? 0) > 0 ? "#" + row.service_model_id : "—"),
    },
    {
      colKey: "key",
      title: t("my.dashboard.col.key"),
      cell: ({ row }) => keyLabel(row.api_key_id),
    },
    {
      colKey: "status",
      title: t("my.dashboard.col.status"),
      cell: ({ row }) => row.status_code,
      className: "tabular-nums",
    },
    {
      colKey: "tokens",
      title: t("my.dashboard.col.total"),
      cell: ({ row }) => formatNumber(row.total_tokens),
      className: "tabular-nums",
    },
    {
      colKey: "cost",
      title: t("my.dashboard.col.cost"),
      cell: ({ row }) =>
        formatNanosCompact(row.cost_platform_nanos ?? "0", row.currency || currency),
      className: "tabular-nums",
    },
  ];

  const applyPreset = (next: RangePreset) => {
    const nextRange = presetRange(next, new Date());
    setPreset(next);
    setRange(nextRange);
    setCustomStart(nextRange.start);
    setCustomEnd(nextRange.end);
    setPage(1);
  };
  const applyCustom = () => {
    if (!customValid) return;
    setRange({ start: customStart, end: customEnd });
    setPage(1);
  };
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["my-dashboard"] });
  };

  return (
    <section className="space-y-5">
      <PageHeader
        title={t("my.dashboard.title")}
        actions={
          <Button theme="default" variant="outline" size="small" onClick={refresh}>
            {t("my.dashboard.refresh")}
          </Button>
        }
      />

      <div className="space-y-2">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
          <span className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
            {t("my.dashboard.rangeLabel")}
          </span>
          <div className="flex flex-wrap items-center gap-1.5">
            {PRESET_BUTTONS.map((item) => (
              <Button
                key={item.preset}
                theme={preset === item.preset ? "primary" : "default"}
                variant={preset === item.preset ? "base" : "outline"}
                size="small"
                onClick={() => applyPreset(item.preset)}
              >
                {t(item.label)}
              </Button>
            ))}
            <Button
              theme={preset === "custom" ? "primary" : "default"}
              variant={preset === "custom" ? "base" : "outline"}
              size="small"
              onClick={() => setPreset("custom")}
            >
              {t("my.dashboard.range.custom")}
            </Button>
          </div>
        </div>
        {preset === "custom" ? (
          <div className="flex flex-wrap items-end gap-2">
            <label className="block">
              <span className="mb-1 block text-xs font-medium text-slate-600">
                {t("my.dashboard.range.start")}
              </span>
              <DatePicker
                mode="date"
                allowInput
                needConfirm={false}
                clearable
                format="YYYY-MM-DD"
                value={toPickerText("date", customStart)}
                onChange={(value) => setCustomStart(fromPickerValue("date", value))}
              />
            </label>
            <label className="block">
              <span className="mb-1 block text-xs font-medium text-slate-600">
                {t("my.dashboard.range.end")}
              </span>
              <DatePicker
                mode="date"
                allowInput
                needConfirm={false}
                clearable
                format="YYYY-MM-DD"
                value={toPickerText("date", customEnd)}
                onChange={(value) => setCustomEnd(fromPickerValue("date", value))}
              />
            </label>
            <Button size="small" disabled={!customValid} tag="button" onClick={() => applyCustom()}>
              {t("my.dashboard.range.apply")}
            </Button>
            {!customValid ? (
              <p role="alert" className="text-xs text-red-600 dark:text-red-400">
                {t("my.dashboard.invalidRange")}
              </p>
            ) : null}
          </div>
        ) : null}
      </div>

      <section
        data-testid="quota-card"
        className="rounded-2xl border border-line bg-surface p-4 shadow-card sm:p-5"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-sm font-semibold text-slate-900">
            {t("my.dashboard.quotaTitle")}
          </h2>
          <Link
            to="/my/quota"
            className="text-xs font-medium text-blue-600 hover:underline dark:text-blue-400"
          >
            {t("my.dashboard.viewAllQuota")}
          </Link>
        </div>
        <div className="mt-3">
          {quota.isError ? (
            <QueryError error={quota.error} onRetry={() => void quota.refetch()} />
          ) : quota.isLoading ? (
            <Spinner label={t("common.loading")} />
          ) : monthRule ? (
            <div className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-sm text-slate-700">
                    {t("my.dashboard.quotaUsed") + " " + usedText + " / " + limitText}
                  </span>
                  <span
                    data-testid="quota-rule-unit"
                    className="rounded bg-slate-100 px-1.5 py-0.5 text-[11px] font-medium text-slate-600"
                  >
                    {t(
                      monthRule.unit === "cost"
                        ? "my.dashboard.quotaUnitCost"
                        : "my.dashboard.quotaUnitToken",
                    )}
                  </span>
                </div>
                {percent !== null ? (
                  <span className="text-sm font-semibold tabular-nums text-slate-900">
                    {percentUnderOne
                      ? t("my.dashboard.quotaUsedPercentUnderOne")
                      : t("my.dashboard.quotaUsedPercent", { percent })}
                  </span>
                ) : null}
              </div>
              {percent !== null ? (
                // 暗色主题下 slate-100 已被换成深色，不能再叠加 dark:bg-slate-800（会把轨道变回亮白）。
                <div className="h-2 w-full overflow-hidden rounded-full bg-slate-100">
                  <div
                    className={
                      "h-full rounded-full " +
                      (percent >= 100 ? "bg-red-600" : "bg-blue-600 dark:bg-blue-400")
                    }
                    style={{ width: Math.min(100, Math.max(percent, percentUnderOne ? 1 : 0)) + "%" }}
                  />
                </div>
              ) : null}
            </div>
          ) : (
            <p className="text-sm text-slate-500">{t("my.dashboard.quotaEmpty")}</p>
          )}
        </div>
      </section>

      <div>
        {daily.isError ? (
          <QueryError error={daily.error} onRetry={() => void daily.refetch()} />
        ) : daily.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : !rangeValid ? (
          <QueryError error={new Error(t("my.dashboard.invalidRange"))} />
        ) : (
          <ActivityHeatmap
            start={range.start}
            end={range.end}
            rows={daily.data?.rows ?? []}
            currency={daily.data?.platform_currency ?? ""}
          />
        )}
      </div>

      <section
        data-testid="summary-card"
        className="space-y-3 rounded-2xl border border-line bg-surface p-4 shadow-card sm:p-5"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-sm font-semibold text-slate-900">
            {t("my.dashboard.summaryTitle")}
          </h2>
          <div className="flex min-w-0 max-w-full gap-1.5 overflow-x-auto pb-1">
            {TABS.map((item) => (
              <Button
                key={item.key}
                theme={tab === item.key ? "primary" : "default"}
                variant={tab === item.key ? "base" : "outline"}
                size="small"
                className="shrink-0"
                onClick={() => setTab(item.key)}
              >
                {t(item.label)}
              </Button>
            ))}
          </div>
        </div>
        {totals ? (
          <dl className="grid grid-cols-2 gap-2 lg:grid-cols-4">
            <div className="min-w-0 rounded-xl border border-line bg-surface-muted/40 px-3 py-2.5">
              <dt className="truncate text-[11px] font-medium text-slate-500">
                {t("my.dashboard.totals.requests")}
              </dt>
              <dd className="mt-1 truncate text-lg font-semibold tabular-nums tracking-tight text-slate-900 sm:text-xl">
                {formatNumber(totals.request_count)}
              </dd>
            </div>
            <div className="min-w-0 rounded-xl border border-line bg-surface-muted/40 px-3 py-2.5">
              <dt className="truncate text-[11px] font-medium text-slate-500">
                {t("my.dashboard.totals.input")}
              </dt>
              <dd className="mt-1 truncate text-lg font-semibold tabular-nums tracking-tight text-slate-900 sm:text-xl">
                {formatNumber(totals.prompt_tokens)}
              </dd>
            </div>
            <div className="min-w-0 rounded-xl border border-line bg-surface-muted/40 px-3 py-2.5">
              <dt className="truncate text-[11px] font-medium text-slate-500">
                {t("my.dashboard.totals.output")}
              </dt>
              <dd className="mt-1 truncate text-lg font-semibold tabular-nums tracking-tight text-slate-900 sm:text-xl">
                {formatNumber(totals.completion_tokens)}
              </dd>
            </div>
            <div className="min-w-0 rounded-xl border border-line bg-surface-muted/40 px-3 py-2.5">
              <dt className="truncate text-[11px] font-medium text-slate-500">
                {t("my.dashboard.totals.cost")}
              </dt>
              <dd className="mt-1 truncate text-lg font-semibold tabular-nums tracking-tight text-slate-900 sm:text-xl">
                {formatNanosCompact(totals.cost_platform_nanos, currency)}
              </dd>
            </div>
          </dl>
        ) : null}
        {tab === "trend" ? (
          daily.isError ? (
            <QueryError error={daily.error} onRetry={() => void daily.refetch()} />
          ) : daily.isLoading ? (
            <Spinner label={t("common.loading")} />
          ) : trends.length === 0 ? (
            <EmptyState title={t("my.dashboard.empty")} />
          ) : (
            <div className="space-y-3">
              <div className="flex justify-end gap-1.5">
                <Button
                  size="small"
                  theme={trendMetric === "cost" ? "primary" : "default"}
                  variant={trendMetric === "cost" ? "base" : "outline"}
                  onClick={() => setTrendMetric("cost")}
                >
                  {t("my.dashboard.metric.cost")}
                </Button>
                <Button
                  size="small"
                  theme={trendMetric === "tokens" ? "primary" : "default"}
                  variant={trendMetric === "tokens" ? "base" : "outline"}
                  onClick={() => setTrendMetric("tokens")}
                >
                  {t("my.dashboard.metric.token")}
                </Button>
              </div>
              <div className="h-64">
                <ResponsiveContainer width="100%" height="100%">
                  <BarChart data={trends}>
                    <CartesianGrid strokeDasharray="3 3" />
                    <XAxis dataKey="date" />
                    <YAxis />
                    <Tooltip />
                    <Bar dataKey={trendMetric} fill="#3b82f6" />
                  </BarChart>
                </ResponsiveContainer>
              </div>
            </div>
          )
        ) : breakdown.isError ? (
          <QueryError error={breakdown.error} onRetry={() => void breakdown.refetch()} />
        ) : breakdown.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : sortedGroupRows.length === 0 ? (
          <EmptyState title={t("my.dashboard.empty")} />
        ) : (
          <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
            <Table columns={groupColumns} data={sortedGroupRows} rowKey="__rowKey" />
          </div>
        )}
      </section>

      <section
        data-testid="logs-card"
        className="space-y-3 rounded-2xl border border-line bg-surface p-4 shadow-card sm:p-5"
      >
        <h2 className="text-sm font-semibold text-slate-900">
          {t("my.dashboard.logsTitle")}
        </h2>
        {logs.isError ? (
          <QueryError error={logs.error} onRetry={() => void logs.refetch()} />
        ) : logs.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : (
          <>
            {(logs.data?.logs ?? []).length === 0 ? (
              <EmptyState title={t("my.dashboard.logsEmpty")} />
            ) : (
              <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
                <Table columns={logColumns} data={logs.data?.logs ?? []} rowKey="id" />
              </div>
            )}
            {logs.data ? (
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-2 text-xs text-slate-500">
                  <span>{t("my.dashboard.totalItems", { total: logs.data.total })}</span>
                  <span aria-hidden="true">·</span>
                  <span>
                    {t("my.dashboard.pageInfo", {
                      page,
                      pages: Math.max(1, Math.ceil(logs.data.total / pageSize)),
                    })}
                  </span>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <label className="flex items-center gap-1.5 text-xs text-slate-500">
                    <span>{t("my.dashboard.perPage")}</span>
                    <div className="w-20" data-testid="my-logs-per-page">
                      <Select
                        value={pageSize}
                        popupProps={{ destroyOnClose: true }}
                        options={PAGE_SIZES.map((size) => ({ value: size, label: String(size) }))}
                        onChange={(value) => {
                          setPageSize(Number(value));
                          setPage(1);
                        }}
                      />
                    </div>
                  </label>
                  <Button
                    theme="default"
                    variant="outline"
                    size="small"
                    disabled={page <= 1}
                    tag="button"
                    onClick={() => setPage((current) => Math.max(1, current - 1))}
                  >
                    {t("my.dashboard.prevPage")}
                  </Button>
                  <Button
                    theme="default"
                    variant="outline"
                    size="small"
                    disabled={page * pageSize >= logs.data.total}
                    tag="button"
                    onClick={() => setPage((current) => current + 1)}
                  >
                    {t("my.dashboard.nextPage")}
                  </Button>
                </div>
              </div>
            ) : null}
          </>
        )}
      </section>
    </section>
  );
}
