import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { Button, Table, type TableProps } from "tdesign-react";

import type { DashboardGroupBy, UsageDashboardResponse, UsageDashboardRow } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import type { BrandIcon } from "@/lib/brandIcons";
import { formatLatency, formatNanosCompact, formatNumber } from "@/lib/format";
import { uniqueLabels } from "@/lib/labels";

import { averageLatency, sharePercent, successRate } from "./aggregation";

export type RankingDimension = "model" | "key" | "user" | "group" | "agent" | "endpoint";
export type RankingSort = "cost" | "requests" | "tokens" | "success_rate" | "dimension";
export type RankingOrder = "asc" | "desc";

interface DashboardPathInput {
  groupBy: DashboardGroupBy;
  start: string;
  end: string;
  sort?: RankingSort;
  order?: RankingOrder;
  limit?: number;
  offset?: number;
  filters?: Record<string, string>;
}

/** dashboardPath 组装 /admin/usage/dashboard 查询串，参数顺序固定便于测试与缓存。 */
export function dashboardPath(input: DashboardPathInput): string {
  const params = new URLSearchParams();
  params.set("group_by", input.groupBy);
  if (input.sort) params.set("sort", input.sort);
  if (input.order) params.set("order", input.order);
  if (input.limit !== undefined) params.set("limit", String(input.limit));
  if (input.offset !== undefined) params.set("offset", String(input.offset));
  params.set("start", input.start);
  params.set("end", input.end);
  Object.entries(input.filters ?? {}).forEach(([key, value]) => params.set(key, value));
  return "/admin/usage/dashboard?" + params.toString();
}

function formatRate(value: number | null): string {
  if (value === null) return "—";
  return Number.isInteger(value) ? value.toFixed(0) + "%" : value.toFixed(1) + "%";
}

function SortableHeader({
  field,
  label,
  sort,
  order,
  onSort,
}: {
  field: RankingSort;
  label: string;
  sort: RankingSort;
  order: RankingOrder;
  onSort: (field: RankingSort) => void;
}) {
  const active = sort === field;
  return (
    <Button
      theme="default"
      variant="text"
      size="small"
      className={
        "inline-flex items-center gap-1 font-medium " +
        (active ? "text-slate-800" : "text-slate-500")
      }
      onClick={() => onSort(field)}
    >
      {label}
      <span aria-hidden="true">{active ? (order === "asc" ? "▲" : "▼") : "↕"}</span>
    </Button>
  );
}

function rowKey(dimension: RankingDimension, row: UsageDashboardRow): string {
  switch (dimension) {
    case "model":
      return "model:" + (row.provider_model_id ?? 0) + ":" + (row.service_model_id ?? 0);
    case "key":
      return "key:" + (row.api_key_id ?? 0);
    case "user":
      return "user:" + (row.user_id ?? 0);
    case "group":
      return "group:" + (row.group_id ?? 0);
    case "agent":
      return "agent:" + (row.agent ?? "");
    default:
      return "endpoint:" + (row.endpoint ?? "");
  }
}

function rowFilters(dimension: RankingDimension, row: UsageDashboardRow): Record<string, string> {
  switch (dimension) {
    case "model":
      return {
        provider_model_id: String(row.provider_model_id ?? 0),
        service_model_id: String(row.service_model_id ?? 0),
      };
    case "key":
      return { api_key_id: String(row.api_key_id ?? 0) };
    case "user":
      return { user_id: String(row.user_id ?? 0) };
    case "group":
      return { group_id: String(row.group_id ?? 0) };
    case "agent":
      return { agent: row.agent ?? "" };
    default:
      return { endpoint: row.endpoint ?? "" };
  }
}

function rowObjectID(dimension: RankingDimension, row: UsageDashboardRow): number | null {
  switch (dimension) {
    case "key":
      return row.api_key_id ?? null;
    case "user":
      return row.user_id ?? null;
    case "group":
      return row.group_id ?? null;
    default:
      return null;
  }
}

interface RankingTableProps {
  dimension: RankingDimension;
  rows: UsageDashboardRow[];
  rowCount: number;
  currency: string;
  start: string;
  end: string;
  sort: RankingSort;
  order: RankingOrder;
  page: number;
  pageSize: number;
  onSort: (field: RankingSort) => void;
  onPage: (page: number) => void;
  rowLabel: (row: UsageDashboardRow) => string;
  rowDetail?: (row: UsageDashboardRow) => string;
  rowIdentifier?: (row: UsageDashboardRow) => string;
  rowIcon?: (row: UsageDashboardRow) => BrandIcon | null;
  onViewLogs?: (row: UsageDashboardRow) => void;
}

/** RankingTable 渲染模型/密钥/用户/分组/端点排名，展开行查区间按天趋势与 token 构成。 */
export function RankingTable({
  dimension,
  rows,
  rowCount,
  currency,
  start,
  end,
  sort,
  order,
  page,
  pageSize,
  onSort,
  onPage,
  rowLabel,
  rowDetail,
  rowIdentifier,
  rowIcon,
  onViewLogs,
}: RankingTableProps) {
  const { t } = useI18n();
  const [expandedKey, setExpandedKey] = useState<string | null>(null);

  useEffect(() => {
    setExpandedKey(null);
  }, [dimension, start, end, sort, order, page]);

  const labels = uniqueLabels(rows, rowLabel, rowDetail, rowIdentifier);

  const dimensionHeader = {
    model: t("usage.group.model"),
    key: t("usage.group.key"),
    user: t("usage.group.user"),
    group: t("usage.group.group"),
    agent: t("usage.agent"),
    endpoint: t("usage.endpoint"),
  }[dimension];

  const maxPage = Math.max(1, Math.ceil(rowCount / pageSize));
  type RankingRow = UsageDashboardRow & { __rowKey: string; __label: string };
  const keyedRows = useMemo<RankingRow[]>(
    () =>
      rows.map((row, index) => ({
        ...row,
        __rowKey: rowKey(dimension, row),
        __label: labels[index] ?? "",
      })),
    [rows, dimension, labels],
  );
  // aria-sort 只写在表头 <th> 上（TDesign 列 attrs 同时作用于 th 与 td，须按 type 区分）。
  type RankingColumn = NonNullable<TableProps<RankingRow>["columns"]>[number];
  const sortAttr = (field: RankingSort): RankingColumn["attrs"] => (params) => ({
    ...(params.type === "th"
      ? { "aria-sort": sort === field ? (order === "asc" ? "ascending" : "descending") : "none" }
      : {}),
  });
  const columns: TableProps<RankingRow>["columns"] = [
    {
      colKey: "dimension",
      title: <SortableHeader field="dimension" label={dimensionHeader} sort={sort} order={order} onSort={onSort} />,
      attrs: sortAttr("dimension"),
      className: "whitespace-nowrap",
      cell: ({ row }) => {
        const expanded = expandedKey === row.__rowKey;
        const objectID = rowObjectID(dimension, row);
        const canViewLogs = onViewLogs !== undefined && objectID !== null && objectID > 0;
        const icon = rowIcon?.(row) ?? null;
        return (
          <>
            <button
              type="button"
              aria-expanded={expanded}
              aria-label={expanded ? t("usage.collapse") : t("usage.expand")}
              className="mr-1 rounded px-1 text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-800"
              onClick={() => setExpandedKey(expanded ? null : row.__rowKey)}
            >
              <span aria-hidden="true">{expanded ? "▾" : "▸"}</span>
            </button>
            <span className="inline-flex items-center gap-2">
              {icon ? <EntityIcon icon={icon} /> : null}
              <span>{row.__label}</span>
            </span>
            {canViewLogs ? (
              <Button
                theme="primary"
                variant="text"
                size="small"
                className="ml-2"
                onClick={() => onViewLogs?.(row)}
              >
                {t("usage.viewLogs")}
              </Button>
            ) : null}
          </>
        );
      },
    },
    {
      colKey: "requests",
      title: <SortableHeader field="requests" label={t("usage.requests")} sort={sort} order={order} onSort={onSort} />,
      attrs: sortAttr("requests"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.request_count),
    },
    {
      colKey: "failures",
      title: t("usage.failures"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.failure_count ?? 0),
    },
    {
      colKey: "success_rate",
      title: (
        <SortableHeader
          field="success_rate"
          label={t("usage.metric.successRate")}
          sort={sort}
          order={order}
          onSort={onSort}
        />
      ),
      attrs: sortAttr("success_rate"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => {
        const success = row.success_count ?? 0;
        const failure = row.failure_count ?? 0;
        return formatRate(successRate(success, success + failure));
      },
    },
    {
      colKey: "tokens",
      title: (
        <SortableHeader field="tokens" label={t("usage.metric.totalTokens")} sort={sort} order={order} onSort={onSort} />
      ),
      attrs: sortAttr("tokens"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.total_tokens ?? 0),
    },
    {
      colKey: "cacheRead",
      title: t("usage.cacheRead"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.prompt_cache_read_tokens ?? 0),
    },
    {
      colKey: "avgLatency",
      title: t("usage.metric.avgLatency"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => {
        const latency = averageLatency(row);
        return latency === null ? "—" : formatLatency(latency);
      },
    },
    {
      colKey: "cost",
      title: (
        <SortableHeader field="cost" label={t("usage.costSettlement")} sort={sort} order={order} onSort={onSort} />
      ),
      attrs: sortAttr("cost"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNanosCompact(row.cost_platform_nanos ?? "0", currency),
    },
  ];

  return (
    <div>
      <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
        <Table
          columns={columns}
          data={keyedRows}
          rowKey="__rowKey"
          expandedRowKeys={expandedKey ? [expandedKey] : []}
          expandedRow={({ row }) => (
            <div className="bg-surface-muted px-4 py-3">
              <RankingRowDetail row={row} dimension={dimension} currency={currency} start={start} end={end} />
            </div>
          )}
          expandIcon={false}
        />
      </div>
      {rowCount > 0 ? (
        <div className="mt-3 flex items-center justify-between text-sm text-slate-600">
          <span>
            {formatNumber(rowCount)} · {page}/{maxPage}
          </span>
          <div className="flex gap-2">
            <Button
              theme="default"
              variant="outline"
              disabled={page <= 1}
              tag="button"
              onClick={() => onPage(page - 1)}
            >
              {t("usage.prev")}
            </Button>
            <Button
              theme="default"
              variant="outline"
              disabled={page * pageSize >= rowCount}
              tag="button"
              onClick={() => onPage(page + 1)}
            >
              {t("usage.next")}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function RankingRowDetail({
  row,
  dimension,
  currency,
  start,
  end,
}: {
  row: UsageDashboardRow;
  dimension: RankingDimension;
  currency: string;
  start: string;
  end: string;
}) {
  const { t } = useI18n();
  const filters = rowFilters(dimension, row);
  const detail = useQuery({
    queryKey: ["usage-dashboard", "detail-date", dimension, start, end, JSON.stringify(filters)],
    queryFn: () => api<UsageDashboardResponse>(dashboardPath({ groupBy: "date", start, end, limit: 500, filters })),
  });
  const status = useQuery({
    queryKey: ["usage-dashboard", "detail-status", start, end, row.endpoint ?? ""],
    queryFn: () =>
      api<UsageDashboardResponse>(
        dashboardPath({ groupBy: "status_code", start, end, limit: 500, filters: { endpoint: row.endpoint ?? "" } }),
      ),
    enabled: dimension === "endpoint",
  });

  const promptTokens = row.prompt_tokens ?? 0;
  const cacheReadTokens = row.prompt_cache_read_tokens ?? 0;
  const cacheWriteTokens = row.prompt_cache_write_tokens ?? 0;
  const completionTokens = row.completion_tokens ?? 0;
  const tokenTotal = row.total_tokens ?? promptTokens + completionTokens;
  const inputTokens = Math.max(0, promptTokens - cacheReadTokens - cacheWriteTokens);
  const tokenParts = [
    { key: "input", label: t("usage.prompt"), tokens: inputTokens },
    { key: "output", label: t("usage.completion"), tokens: completionTokens },
    { key: "cache_read", label: t("usage.cacheRead"), tokens: cacheReadTokens },
    { key: "cache_write", label: t("usage.cacheWrite"), tokens: cacheWriteTokens },
  ];

  const detailRows = detail.data?.rows ?? [];
  // status_code 分组返回 (date, endpoint, status_code) 行；展示前按状态码合并请求数。
  const statusTotals = useMemo(() => {
    const totals = new Map<number, number>();
    (status.data?.rows ?? []).forEach((row) => {
      const code = row.status_code ?? 0;
      totals.set(code, (totals.get(code) ?? 0) + row.request_count);
    });
    return Array.from(totals.entries())
      .sort(([left], [right]) => left - right)
      .map(([status_code, request_count]) => ({ status_code, request_count }));
  }, [status.data]);

  return (
    <div className="grid gap-4 md:grid-cols-2">
      <div>
        <h3 className="mb-2 text-xs font-medium text-slate-500">{t("usage.dailyTrend")}</h3>
        {detail.isError ? (
          <QueryError error={detail.error} onRetry={() => void detail.refetch()} />
        ) : detail.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : detailRows.length === 0 ? (
          <p className="text-sm text-slate-500">{t("usage.emptyTitle")}</p>
        ) : (
          <div className="aigate-table overflow-x-auto">
            <Table
              columns={[
                {
                  colKey: "date",
                  title: t("usage.group.date"),
                  className: "whitespace-nowrap",
                  cell: ({ row: day }) => day.date ?? "—",
                },
                {
                  colKey: "requests",
                  title: t("usage.requests"),
                  className: "whitespace-nowrap tabular-nums",
                  cell: ({ row: day }) => formatNumber(day.request_count),
                },
                {
                  colKey: "cost",
                  title: t("usage.costSettlement"),
                  className: "whitespace-nowrap tabular-nums",
                  cell: ({ row: day }) => formatNanosCompact(day.cost_platform_nanos ?? "0", currency),
                },
              ]}
              data={detailRows.map((day) => ({ ...day, __rowKey: day.date ?? "" }))}
              rowKey="__rowKey"
            />
          </div>
        )}
      </div>
      <div>
        <h3 className="mb-2 text-xs font-medium text-slate-500">{t("usage.tokenComposition")}</h3>
        <ul className="space-y-1 text-sm">
          {tokenParts.map((part) => (
            <li key={part.key} className="flex items-center justify-between gap-2">
              <span>{part.label}</span>
              <span className="tabular-nums">
                {formatNumber(part.tokens)} · {tokenTotal > 0 ? sharePercent(String(part.tokens), String(tokenTotal)) : 0}%
              </span>
            </li>
          ))}
        </ul>
        {dimension === "endpoint" ? (
          <div className="mt-4">
            <h3 className="mb-2 text-xs font-medium text-slate-500">
              {t("usage.statusComposition")}
            </h3>
            {status.isError ? (
              <QueryError error={status.error} onRetry={() => void status.refetch()} />
            ) : status.isLoading ? (
              <Spinner label={t("common.loading")} />
            ) : statusTotals.length === 0 ? (
              <p className="text-sm text-slate-500">{t("usage.emptyTitle")}</p>
            ) : (
              <ul aria-label={t("usage.statusComposition")} className="space-y-1 text-sm">
                {statusTotals.map((statusRow) => (
                  <li key={statusRow.status_code} className="flex items-center justify-between gap-2">
                    <span>{statusRow.status_code}</span>
                    <span className="tabular-nums">{formatNumber(statusRow.request_count)}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        ) : null}
      </div>
    </div>
  );
}
