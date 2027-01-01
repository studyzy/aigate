import { useQuery } from "@tanstack/react-query";
import { useContext, useMemo } from "react";
import { Table, type TableProps } from "tdesign-react";

import type {
  UsageSummary,
  UsageSummaryRow,
  UserUsageLogRow,
  UserUsageLogsResponse,
} from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { QueryError } from "@/components/ui/QueryError";
import { EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { AgentIconsContext } from "@/lib/agentIcons";
import { resolveAgentIcon } from "@/lib/brandIcons";
import { formatDateTime, formatNanosCompact, formatNumber } from "@/lib/format";

/** MyUsagePage 是普通用户的自助用量页：只访问 /api/user/*；项目管理员传 projectId 查看项目用量。 */
export function MyUsagePage({ projectId }: { projectId?: number }) {
  const { t } = useI18n();
  const customIcons = useContext(AgentIconsContext);
  const projectQuery = projectId === undefined ? "" : "&project_id=" + projectId;
  const summary = useQuery({
    queryKey: projectId === undefined ? ["my-usage", "summary"] : ["my-usage", "summary", projectId],
    queryFn: () => api<UsageSummary>("/api/user/usage/summary?group_by=date" + projectQuery),
  });
  const logs = useQuery({
    queryKey: projectId === undefined ? ["my-usage", "logs"] : ["my-usage", "logs", projectId],
    queryFn: () => api<UserUsageLogsResponse>("/api/user/usage/logs?page=1&page_size=20" + projectQuery),
  });

  const currency = summary.data?.platform_currency ?? "";
  const summaryRows = useMemo(
    () =>
      (summary.data?.rows ?? []).map((row) => ({
        ...row,
        __rowKey: row.date ?? `${row.user_id ?? ""}-${row.service_model_id ?? ""}`,
      })),
    [summary.data],
  );
  const summaryColumns: TableProps<UsageSummaryRow>["columns"] = [
    {
      colKey: "date",
      title: t("user.summary.col.date"),
      cell: ({ row }) => row.date?.slice(0, 10) ?? "—",
    },
    {
      colKey: "requests",
      title: t("user.summary.requests"),
      cell: ({ row }) => formatNumber(row.request_count),
      className: "tabular-nums",
    },
    {
      colKey: "tokens",
      title: t("user.summary.tokens"),
      cell: ({ row }) => formatNumber(row.total_tokens),
      className: "tabular-nums",
    },
    {
      colKey: "cost",
      title: t("user.summary.spend"),
      cell: ({ row }) => formatNanosCompact(row.cost_platform_nanos ?? "0", currency),
      className: "tabular-nums",
    },
  ];
  const renderAgentCell = (agent: string | null | undefined) => {
    if (!agent || agent.trim() === "") return t("my.dashboard.unknownAgent");
    return (
      <span className="inline-flex items-center gap-1.5">
        <EntityIcon icon={resolveAgentIcon(agent, customIcons)} />
        {agent}
      </span>
    );
  };
  const logRows = logs.data?.logs ?? [];
  const logColumns: TableProps<UserUsageLogRow>["columns"] = [
    { colKey: "time", title: t("usage.time"), cell: ({ row }) => formatDateTime(row.created_at) },
    {
      colKey: "agent",
      title: t("usage.agent"),
      cell: ({ row }) => renderAgentCell(row.agent),
    },
    {
      colKey: "model",
      title: t("my.dashboard.col.model"),
      cell: ({ row }) =>
        row.service_model_name || (row.service_model_id > 0 ? "#" + row.service_model_id : "—"),
    },
    {
      colKey: "status",
      title: t("usage.status"),
      cell: ({ row }) => row.status_code,
      className: "tabular-nums",
    },
    {
      colKey: "tokens",
      title: t("usage.total"),
      cell: ({ row }) => formatNumber(row.total_tokens),
      className: "tabular-nums",
    },
    {
      colKey: "cost",
      title: t("usage.costSettlement"),
      cell: ({ row }) => formatNanosCompact(row.cost_platform_nanos ?? "0", row.currency || currency),
      className: "tabular-nums",
    },
  ];

  return (
    <section className="space-y-6">
      <PageHeader title={t("nav.myUsage")} />

      <div>
        <h2 className="mb-3 text-sm font-medium text-slate-700">{t("my.usage.daily")}</h2>
        {summary.isError ? (
          <QueryError error={summary.error} onRetry={() => void summary.refetch()} />
        ) : summary.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : summaryRows.length === 0 ? (
          <EmptyState title={t("my.usage.empty")} />
        ) : (
          <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
            <Table columns={summaryColumns} data={summaryRows} rowKey="__rowKey" />
          </div>
        )}
      </div>

      <div>
        <h2 className="mb-3 text-sm font-medium text-slate-700">{t("my.usage.logs")}</h2>
        {logs.isError ? (
          <QueryError error={logs.error} onRetry={() => void logs.refetch()} />
        ) : logs.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : logRows.length === 0 ? (
          <EmptyState title={t("my.usage.logsEmpty")} />
        ) : (
          <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
            <Table columns={logColumns} data={logRows} rowKey="id" />
          </div>
        )}
      </div>
    </section>
  );
}
