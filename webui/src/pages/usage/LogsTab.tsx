import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import type { UsageLogRow } from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { EntityIcon } from "@/components/EntityIcon";
import { Badge, Button, Spinner } from "@/components/ui/primitives";
import type { Column } from "@/components/ui/Table";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { resolveAgentIcon, resolveModelIcon } from "@/lib/brandIcons";
import { formatDateTime, formatLatency, formatNanos, formatNumber } from "@/lib/format";

const PAGE_SIZE = 20;

interface LogsTabProps {
  start: string;
  end: string;
  page: number;
  onPage: (next: number) => void;
  filters: Record<string, string>;
  onClearFilters: () => void;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}

/** LogsTab 是请求明细标签：保持 /admin/usage/logs 语义，日期区间外可带正数 ID 过滤。 */
export function LogsTab({
  start,
  end,
  page,
  onPage,
  filters,
  onClearFilters,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: LogsTabProps) {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState<number | null>(null);
  const filterEntries = Object.entries(filters).filter(([, value]) => value !== "");
  const params = new URLSearchParams();
  params.set("start", start);
  params.set("end", end);
  params.set("page", String(page));
  params.set("page_size", String(PAGE_SIZE));
  filterEntries.forEach(([key, value]) => params.set(key, value));

  const query = useQuery({
    queryKey: ["usage-logs", start, end, page, JSON.stringify(filterEntries)],
    queryFn: () =>
      api<{ logs: UsageLogRow[]; total: number; page: number; page_size: number }>(
        "/admin/usage/logs?" + params.toString(),
      ),
  });

  const columns: Column<UsageLogRow>[] = [
    { key: "time", header: t("usage.time"), render: (r) => formatDateTime(r.created_at) },
    {
      key: "model",
      header: t("usage.model"),
      render: (r) =>
        r.model ? (
          <span className="inline-flex items-center gap-2">
            <EntityIcon icon={resolveModelIcon({ provider: r.provider, modelId: r.model, modelName: r.model })} />
            <span>{r.model}</span>
          </span>
        ) : (
          "—"
        ),
    },
    { key: "provider", header: t("usage.provider"), render: (r) => r.provider || "—" },
    {
      key: "agent",
      header: t("usage.agent"),
      render: (r) =>
        r.agent ? (
          <span className="inline-flex items-center gap-2">
            <EntityIcon icon={resolveAgentIcon(r.agent)} />
            <span>{r.agent}</span>
          </span>
        ) : (
          "—"
        ),
    },
    {
      key: "status",
      header: t("usage.status"),
      render: (r) => (
        <Badge tone={r.status_code >= 200 && r.status_code < 300 ? "green" : "red"}>{r.status_code}</Badge>
      ),
    },
    { key: "latency", header: t("usage.latency"), render: (r) => formatLatency(r.latency), className: "tabular-nums" },
    { key: "prompt", header: t("usage.prompt"), render: (r) => formatNumber(r.prompt_tokens), className: "tabular-nums" },
    {
      key: "completion",
      header: t("usage.completion"),
      render: (r) => formatNumber(r.completion_tokens),
      className: "tabular-nums",
    },
    { key: "total", header: t("usage.total"), render: (r) => formatNumber(r.total_tokens), className: "tabular-nums" },
    {
      key: "cost_vendor",
      header: t("usage.costVendor"),
      // 模型币种金额按模型各自的币种展示，不能被行内 currency（结算币种）误标。
      render: (r) => formatNanos(r.cost_vendor_nanos, modelCurrencies.get(r.provider_model_id) ?? r.currency),
      className: "tabular-nums",
    },
    {
      key: "cost_settlement",
      header: t("usage.costSettlement"),
      render: (r) => formatNanos(r.cost_platform_nanos, r.currency),
      className: "tabular-nums",
    },
  ];

  const rows = query.data?.logs ?? [];
  const total = query.data?.total ?? 0;

  return (
    <div>
      <p className="mb-3 text-xs text-slate-500">{t("usage.logsNote")}</p>
      {filterEntries.length > 0 ? (
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-surface-raised px-3 py-2 text-xs text-slate-600">
          <span>{t("usage.logsFiltered")}</span>
          <Button type="button" variant="secondary" onClick={onClearFilters}>
            {t("usage.clearFilters")}
          </Button>
        </div>
      ) : null}
      {query.isError ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : (
        <>
          {rows.length === 0 ? (
            <EmptyLogs />
          ) : (
            <div className="overflow-x-auto rounded-2xl border border-line bg-surface shadow-card">
              {/* 列多时横向滚动是预期行为；单元格不换行，数据行固定为单行高度。 */}
              <table className="min-w-full divide-y divide-line text-sm">
                <thead className="bg-surface-muted text-left text-xs font-medium text-slate-500">
                  <tr>
                    {columns.map((c) => (
                      <th key={c.key} scope="col" className={"whitespace-nowrap px-4 py-2.5 " + (c.className ?? "")}>
                        {c.header}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {rows.map((row) => {
                    const isExpanded = expanded === row.id;
                    return (
                      <FragmentLogRow
                        key={row.id}
                        row={row}
                        columns={columns}
                        expanded={isExpanded}
                        onToggle={() => setExpanded(isExpanded ? null : row.id)}
                        keyNames={keyNames}
                        userNames={userNames}
                        groupNames={groupNames}
                        modelCurrencies={modelCurrencies}
                      />
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {rows.length > 0 ? (
            <div className="mt-3 flex items-center justify-between text-sm text-slate-600">
              <span>
                {formatNumber(total)} · {page}/{Math.max(1, Math.ceil(total / PAGE_SIZE))}
              </span>
              <div className="flex gap-2">
                <Button type="button" variant="secondary" disabled={page <= 1} onClick={() => onPage(page - 1)}>
                  {t("usage.prev")}
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  disabled={page * PAGE_SIZE >= total}
                  onClick={() => onPage(page + 1)}
                >
                  {t("usage.next")}
                </Button>
              </div>
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}

function EmptyLogs() {
  const { t } = useI18n();
  return (
    <div className="rounded-xl border border-dashed border-line-strong bg-surface px-6 py-10 text-center">
      <p className="text-sm font-medium text-slate-700">{t("usage.emptyTitle")}</p>
    </div>
  );
}

function FragmentLogRow({
  row,
  columns,
  expanded,
  onToggle,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: {
  row: UsageLogRow;
  columns: Column<UsageLogRow>[];
  expanded: boolean;
  onToggle: () => void;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}) {
  const { t } = useI18n();
  return (
    <>
      <tr onClick={onToggle}>
        {columns.map((c, index) => (
          <td key={c.key} className={"h-10 whitespace-nowrap px-4 py-2.5 align-middle " + (c.className ?? "")}>
            {index === 0 ? (
              <button
                type="button"
                aria-expanded={expanded}
                aria-label={expanded ? t("usage.collapse") : t("usage.expand")}
                className="mr-2 rounded px-1 text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-800"
                onClick={(event) => {
                  event.stopPropagation();
                  onToggle();
                }}
              >
                <span aria-hidden="true">{expanded ? "▾" : "▸"}</span>
              </button>
            ) : null}
            {c.render(row)}
          </td>
        ))}
      </tr>
      {expanded ? (
        <tr>
          <td colSpan={columns.length} className="bg-surface-muted px-4 py-3">
            <LogDetail
              row={row}
              keyNames={keyNames}
              userNames={userNames}
              groupNames={groupNames}
              modelCurrencies={modelCurrencies}
            />
          </td>
        </tr>
      ) : null}
    </>
  );
}

function idText(id: number, name: string | undefined): string {
  return name ? name + " (#" + id + ")" : "#" + id;
}

function LogDetail({
  row,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: {
  row: UsageLogRow;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}) {
  const { t } = useI18n();
  return (
    <div className="text-sm">
      <div className="mb-2 font-medium text-slate-700">{t("usage.details")}</div>
      <div className="grid grid-cols-2 gap-2 md:grid-cols-5">
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.key")}</div>
          {idText(row.api_key_id, keyNames.get(row.api_key_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.user")}</div>
          {idText(row.user_id, userNames.get(row.user_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.group")}</div>
          {idText(row.group_id, groupNames.get(row.group_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.cacheRead")}</div>
          {formatNumber(row.prompt_cache_read_tokens)}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.cacheWrite")}</div>
          {formatNumber(row.prompt_cache_write_tokens)}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.costVendor")}</div>
          {formatNanos(row.cost_vendor_nanos, modelCurrencies.get(row.provider_model_id) ?? row.currency)}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.costSettlement")}</div>
          {formatNanos(row.cost_platform_nanos, row.currency)}
        </div>
      </div>
    </div>
  );
}
