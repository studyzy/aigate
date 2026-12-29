import { useQuery } from "@tanstack/react-query";
import { Fragment, useContext, useEffect, useState, type ReactNode } from "react";

import type { UsageSession, UsageSessionsResponse, UsageTurn, UsageTurnsResponse } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, Button, EmptyState, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { AgentIconsContext } from "@/lib/agentIcons";
import { api } from "@/lib/api";
import { resolveAgentIcon, resolveModelIcon } from "@/lib/brandIcons";
import { formatDateTime, formatNanos, formatNumber } from "@/lib/format";

import { TurnTable, idText } from "./TurnTable";
import { UsageListFrame } from "./UsageListFrame";

const PAGE_SIZE = 20;
const SESSION_COLUMN_COUNT = 11;
// 展开会话只透传调用级模型筛选；会话归属已在会话列表命中。
const CALL_FILTER_KEYS: readonly string[] = ["provider_model_id", "service_model_id"];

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
  modelCurrencies: Map<number, string>;
  onViewTurns: () => void;
}

/** SessionsTab 是会话标签：一行一个会话摘要，展开后按需分页加载该会话的轮次明细。 */
export function SessionsTab({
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
  onViewTurns,
}: SessionsTabProps) {
  const { t } = useI18n();
  const [expandedKey, setExpandedKey] = useState<string | null>(null);
  const [turnPage, setTurnPage] = useState(1);
  const [expandedTurnKey, setExpandedTurnKey] = useState<string | null>(null);

  const filterEntries = Object.entries(filters).filter(([, value]) => value !== "");
  const filterKey = JSON.stringify(filterEntries);
  const callFilterEntries = filterEntries.filter(([key]) => CALL_FILTER_KEYS.includes(key));
  const params = new URLSearchParams();
  params.set("start", start);
  params.set("end", end);
  params.set("page", String(page));
  params.set("page_size", String(PAGE_SIZE));
  filterEntries.forEach(([key, value]) => params.set(key, value));

  const query = useQuery({
    queryKey: ["usage-sessions", start, end, page, filterKey],
    queryFn: () => api<UsageSessionsResponse>("/admin/usage/sessions?" + params.toString()),
  });

  // 筛选、日期或会话页变化时收起展开并重置展开区的局部状态。
  useEffect(() => {
    setExpandedKey(null);
    setTurnPage(1);
    setExpandedTurnKey(null);
  }, [start, end, page, filterKey]);

  const turnsPath =
    expandedKey === null
      ? ""
      : sessionTurnsPath(expandedKey, start, end, turnPage, callFilterEntries);
  const turnsQuery = useQuery({
    queryKey: [
      "usage-session-turns",
      expandedKey,
      start,
      end,
      turnPage,
      JSON.stringify(callFilterEntries),
    ],
    queryFn: () => api<UsageTurnsResponse>(turnsPath),
    enabled: expandedKey !== null,
  });

  const rows = query.data?.sessions ?? [];
  const total = query.data?.total ?? 0;
  // 会话费用合计按响应给的结算币种展示。
  const currency = query.data?.currency ?? "";

  const toggleSession = (key: string) => {
    setExpandedKey((previous) => (previous === key ? null : key));
    setTurnPage(1);
    setExpandedTurnKey(null);
  };

  const changeTurnPage = (next: number) => {
    setTurnPage(next);
    setExpandedTurnKey(null);
  };

  const toggleTurn = (key: string) => {
    setExpandedTurnKey((previous) => (previous === key ? null : key));
  };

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
      <SessionTable
        rows={rows}
        currency={currency}
        expandedKey={expandedKey}
        onToggle={toggleSession}
        renderExpanded={(session) => (
          <SessionExpanded
            session={session}
            turns={turnsQuery.data?.turns ?? []}
            total={turnsQuery.data?.total ?? 0}
            currency={turnsQuery.data?.currency ?? currency}
            loading={turnsQuery.isLoading}
            error={turnsQuery.isError ? turnsQuery.error : null}
            onRetry={() => void turnsQuery.refetch()}
            page={turnPage}
            pageSize={PAGE_SIZE}
            onPage={changeTurnPage}
            expandedTurnKey={expandedTurnKey}
            onToggleTurn={toggleTurn}
            keyNames={keyNames}
            userNames={userNames}
            groupNames={groupNames}
            modelCurrencies={modelCurrencies}
          />
        )}
      />
    </UsageListFrame>
  );
}

// sessionTurnsPath 构造展开区的轮次请求：带 session_key，省略会话级归属筛选。
function sessionTurnsPath(
  sessionKey: string,
  start: string,
  end: string,
  page: number,
  callFilters: [string, string][],
): string {
  const params = new URLSearchParams();
  params.set("session_key", sessionKey);
  params.set("start", start);
  params.set("end", end);
  params.set("page", String(page));
  params.set("page_size", String(PAGE_SIZE));
  callFilters.forEach(([key, value]) => params.set(key, value));
  return "/admin/usage/turns?" + params.toString();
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

function SessionTable({
  rows,
  currency,
  expandedKey,
  onToggle,
  renderExpanded,
}: {
  rows: UsageSession[];
  currency: string;
  expandedKey: string | null;
  onToggle: (key: string) => void;
  renderExpanded: (session: UsageSession) => ReactNode;
}) {
  const { t } = useI18n();
  const customIcons = useContext(AgentIconsContext);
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
          {rows.map((row) => {
            const expanded = expandedKey === row.key;
            return (
              <Fragment key={row.key}>
                <tr onClick={() => onToggle(row.key)}>
                  <td className="h-10 whitespace-nowrap px-4 py-2.5 align-middle">
                    <button
                      type="button"
                      aria-expanded={expanded}
                      aria-label={expanded ? t("usage.collapse") : t("usage.expand")}
                      className="mr-2 rounded px-1 text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-800"
                      onClick={(event) => {
                        event.stopPropagation();
                        onToggle(row.key);
                      }}
                    >
                      <span aria-hidden="true">{expanded ? "▾" : "▸"}</span>
                    </button>
                    {formatDateTime(row.ended_at)}
                  </td>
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
                            <EntityIcon icon={resolveAgentIcon(agent, customIcons)} />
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
                {expanded ? (
                  <tr>
                    <td
                      colSpan={SESSION_COLUMN_COUNT}
                      data-testid="session-expanded"
                      className="bg-surface-muted px-4 py-3"
                    >
                      {renderExpanded(row)}
                    </td>
                  </tr>
                ) : null}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function SessionExpanded({
  session,
  turns,
  total,
  currency,
  loading,
  error,
  onRetry,
  page,
  pageSize,
  onPage,
  expandedTurnKey,
  onToggleTurn,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: {
  session: UsageSession;
  turns: UsageTurn[];
  total: number;
  currency: string;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  page: number;
  pageSize: number;
  onPage: (next: number) => void;
  expandedTurnKey: string | null;
  onToggleTurn: (key: string) => void;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}): JSX.Element {
  const { t } = useI18n();
  return (
    <div>
      {/* 归属信息块：完整会话 ID、归属与起止时间；会话摘要行只截断展示会话 ID。 */}
      <div className="grid grid-cols-2 gap-2 text-sm md:grid-cols-4">
        <div>
          <div className="text-xs text-slate-500">{t("usage.session.id")}</div>
          <span className="break-all font-mono">{session.session_id || "—"}</span>
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.key")}</div>
          {idText(session.api_key_id, keyNames.get(session.api_key_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.user")}</div>
          {idText(session.user_id, userNames.get(session.user_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.group.group")}</div>
          {idText(session.group_id, groupNames.get(session.group_id))}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.start")}</div>
          {formatDateTime(session.started_at)}
        </div>
        <div>
          <div className="text-xs text-slate-500">{t("usage.session.recent")}</div>
          {formatDateTime(session.ended_at)}
        </div>
      </div>

      <div className="mt-3">
        {error ? (
          <QueryError error={error} onRetry={onRetry} />
        ) : loading ? (
          <Spinner label={t("common.loading")} />
        ) : turns.length === 0 ? (
          <p className="rounded-lg border border-dashed border-line-strong bg-surface px-4 py-6 text-center text-sm text-slate-500">
            {t("usage.emptyTitle")}
          </p>
        ) : (
          <>
            <TurnTable
              rows={turns}
              expandedKey={expandedTurnKey}
              onToggle={onToggleTurn}
              keyPrefix={session.key + ":"}
              currency={currency}
              keyNames={keyNames}
              userNames={userNames}
              groupNames={groupNames}
              modelCurrencies={modelCurrencies}
            />
            <div className="mt-2 flex items-center justify-between text-sm text-slate-600">
              <span>
                {formatNumber(total)} · {page}/{Math.max(1, Math.ceil(total / pageSize))}
              </span>
              <div className="flex gap-2">
                <Button type="button" variant="secondary" disabled={page <= 1} onClick={() => onPage(page - 1)}>
                  {t("usage.prev")}
                </Button>
                <Button
                  type="button"
                  variant="secondary"
                  disabled={page * pageSize >= total}
                  onClick={() => onPage(page + 1)}
                >
                  {t("usage.next")}
                </Button>
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  );
}