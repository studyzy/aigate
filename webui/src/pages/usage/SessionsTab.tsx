import { useQuery } from "@tanstack/react-query";

import type { UsageSession, UsageSessionsResponse } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { Badge, Button, EmptyState } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { resolveAgentIcon, resolveModelIcon } from "@/lib/brandIcons";
import { formatDateTime, formatNanos, formatNumber } from "@/lib/format";

import { UsageListFrame } from "./UsageListFrame";

const PAGE_SIZE = 20;

interface SessionsTabProps {
  start: string;
  end: string;
  page: number;
  onPage: (next: number) => void;
  filters: Record<string, string>;
  onClearFilters: () => void;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  onViewTurns: () => void;
}

/** SessionsTab 是会话标签：一行一个会话摘要，筛选与分页参数沿用用量页规则。 */
export function SessionsTab({
  start,
  end,
  page,
  onPage,
  filters,
  onClearFilters,
  onViewTurns,
}: SessionsTabProps) {
  const { t } = useI18n();
  const filterEntries = Object.entries(filters).filter(([, value]) => value !== "");
  const params = new URLSearchParams();
  params.set("start", start);
  params.set("end", end);
  params.set("page", String(page));
  params.set("page_size", String(PAGE_SIZE));
  filterEntries.forEach(([key, value]) => params.set(key, value));

  const query = useQuery({
    queryKey: ["usage-sessions", start, end, page, JSON.stringify(filterEntries)],
    queryFn: () => api<UsageSessionsResponse>("/admin/usage/sessions?" + params.toString()),
  });

  const rows = query.data?.sessions ?? [];
  const total = query.data?.total ?? 0;
  // 会话费用合计按响应给的结算币种展示。
  const currency = query.data?.currency ?? "";

  return (
    <UsageListFrame
      note={t("usage.sessionsNote")}
      filtered={filterEntries.length > 0}
      filteredText={t("usage.sessionsFiltered")}
      onClearFilters={onClearFilters}
      error={query.isError ? query.error : null}
      onRetry={() => void query.refetch()}
      loading={query.isLoading}
      empty={<EmptySessions onViewTurns={onViewTurns} />}
      isEmpty={rows.length === 0}
      total={total}
      page={page}
      pageSize={PAGE_SIZE}
      onPage={onPage}
    >
      <SessionTable rows={rows} currency={currency} />
    </UsageListFrame>
  );
}

function EmptySessions({ onViewTurns }: { onViewTurns: () => void }) {
  const { t } = useI18n();
  return (
    <EmptyState
      title={t("usage.sessionsEmpty")}
      description={t("usage.sessionsEmptyHint")}
      action={
        <Button type="button" variant="secondary" onClick={onViewTurns}>
          {t("usage.viewTurns")}
        </Button>
      }
    />
  );
}

function SessionTable({ rows, currency }: { rows: UsageSession[]; currency: string }) {
  const { t } = useI18n();
  return (
    <div className="overflow-x-auto rounded-2xl border border-line bg-surface shadow-card">
      <table className="min-w-full divide-y divide-line text-sm">
        <thead className="bg-surface-muted text-left text-xs text-slate-500">
          <tr>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.session.recent")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.session.id")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.agent")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.session.turnCount")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.turn.calls")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.model")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.status")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.prompt")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.completion")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.total")}</th>
            <th scope="col" className="whitespace-nowrap px-4 py-2.5">{t("usage.costSettlement")}</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-line">
          {rows.map((row) => (
            <tr key={row.key}>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">{formatDateTime(row.ended_at)}</td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">
                {row.session_id ? (
                  <span className="block max-w-64 truncate" title={row.session_id}>
                    {row.session_id}
                  </span>
                ) : (
                  "—"
                )}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">
                {row.agents.length ? (
                  <span className="inline-flex items-center gap-2">
                    {row.agents.map((agent) => (
                      <span key={agent} className="inline-flex items-center gap-1">
                        <EntityIcon icon={resolveAgentIcon(agent)} />
                        <span>{agent}</span>
                      </span>
                    ))}
                  </span>
                ) : (
                  "—"
                )}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNumber(row.turn_count)}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNumber(row.call_count)}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">
                {row.models.length === 0 ? (
                  "—"
                ) : row.models.length > 1 ? (
                  t("usage.turn.models", { count: row.models.length })
                ) : (
                  <span className="inline-flex items-center gap-2">
                    <EntityIcon
                      icon={resolveModelIcon({
                        provider: row.models[0].provider,
                        modelId: row.models[0].model,
                        modelName: row.models[0].model,
                      })}
                    />
                    <span>{row.models[0].model}</span>
                  </span>
                )}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">
                {row.failure_count === 0 ? (
                  <Badge tone="green">{t("usage.turn.allSucceeded", { count: row.success_count })}</Badge>
                ) : (
                  <Badge tone="red">
                    {t("usage.turn.partialFailed", { success: row.success_count, failure: row.failure_count })}
                  </Badge>
                )}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNumber(row.prompt_tokens)}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNumber(row.completion_tokens)}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNumber(row.total_tokens)}
              </td>
              <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle tabular-nums">
                {formatNanos(row.cost_platform_nanos, currency)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
