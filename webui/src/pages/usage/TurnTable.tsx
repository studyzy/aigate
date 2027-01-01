import { useContext, useMemo } from "react";
import { Link } from "react-router-dom";
import { Table, type TableProps } from "tdesign-react";

import type { UsageTurn, UsageTurnCall } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { Badge } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { AgentIconsContext } from "@/lib/agentIcons";
import { resolveAgentIcon, resolveModelIcon } from "@/lib/brandIcons";
import { formatDateTime, formatLatency, formatNanos, formatNumber } from "@/lib/format";

type TurnRow = UsageTurn & { __rowKey: string };
type TurnColumn = TableProps<TurnRow>["columns"];

interface TurnTableProps {
  rows: UsageTurn[];
  expandedKey: string | null;
  onToggle: (key: string) => void;
  keyPrefix?: string;
  currency: string;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}

/** TurnTable 渲染轮次表：一行一轮，展开看轮内调用；keyPrefix 供会话展开区作用域化行 key。 */
export function TurnTable({
  rows,
  expandedKey,
  onToggle,
  keyPrefix = "",
  currency,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: TurnTableProps): JSX.Element {
  const { t } = useI18n();
  const customIcons = useContext(AgentIconsContext);
  const keyedRows = useMemo<TurnRow[]>(
    () => rows.map((row) => ({ ...row, __rowKey: keyPrefix + row.key })),
    [rows, keyPrefix],
  );
  const columns: TurnColumn = [
    {
      colKey: "time",
      title: t("usage.time"),
      className: "h-10 whitespace-nowrap",
      cell: ({ row }) => (
        <>
          <button
            type="button"
            aria-expanded={expandedKey === row.__rowKey}
            aria-label={expandedKey === row.__rowKey ? t("usage.collapse") : t("usage.expand")}
            className="mr-2 rounded px-1 text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-800"
            onClick={(event) => {
              event.stopPropagation();
              onToggle(row.__rowKey);
            }}
          >
            <span aria-hidden="true">{expandedKey === row.__rowKey ? "▾" : "▸"}</span>
          </button>
          {formatDateTime(row.started_at)}
        </>
      ),
    },
    {
      colKey: "source",
      title: t("usage.turn.source"),
      className: "h-10 whitespace-nowrap",
      cell: ({ row }) => (
        <Badge tone={row.source === "header" ? "green" : "slate"}>
          {row.source === "header"
            ? t("usage.turn.sourceHeader")
            : row.source === "inferred"
              ? t("usage.turn.sourceInferred")
              : t("usage.turn.sourceSingle")}
        </Badge>
      ),
    },
    {
      colKey: "agent",
      title: t("usage.agent"),
      className: "h-10 whitespace-nowrap",
      cell: ({ row }) => {
        const agents = uniqueCallValues(row.calls, (call) => call.agent);
        return agents.length ? (
          <span className="inline-flex items-center gap-2">
            {agents.map((agent) => (
              <span key={agent} className="inline-flex items-center gap-1">
                <EntityIcon icon={resolveAgentIcon(agent, customIcons)} />
                <span>{agent}</span>
              </span>
            ))}
          </span>
        ) : (
          "—"
        );
      },
    },
    {
      colKey: "calls",
      title: t("usage.turn.calls"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.call_count),
    },
    {
      colKey: "model",
      title: t("usage.model"),
      className: "h-10 whitespace-nowrap",
      cell: ({ row }) => {
        const calls = uniqueCallsByModel(row.calls);
        if (calls.length === 0) return "—";
        if (calls.length > 1) return t("usage.turn.models", { count: calls.length });
        const call = calls[0];
        return (
          <span className="inline-flex items-center gap-2">
            <EntityIcon
              icon={resolveModelIcon({ provider: call.provider, modelId: call.model, modelName: call.model })}
            />
            <span>{call.model}</span>
          </span>
        );
      },
    },
    {
      colKey: "status",
      title: t("usage.status"),
      className: "h-10 whitespace-nowrap",
      cell: ({ row }) =>
        row.failure_count === 0 ? (
          <Badge tone="green">{t("usage.turn.allSucceeded", { count: row.success_count })}</Badge>
        ) : (
          <Badge tone="red">{t("usage.turn.partialFailed", { success: row.success_count, failure: row.failure_count })}</Badge>
        ),
    },
    {
      colKey: "duration",
      title: t("usage.turn.duration"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatLatency(row.duration_ms),
    },
    {
      colKey: "prompt",
      title: t("usage.prompt"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.prompt_tokens),
    },
    {
      colKey: "completion",
      title: t("usage.completion"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.completion_tokens),
    },
    {
      colKey: "total",
      title: t("usage.total"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNumber(row.total_tokens),
    },
    {
      colKey: "cost_settlement",
      title: t("usage.costSettlement"),
      className: "h-10 whitespace-nowrap tabular-nums",
      cell: ({ row }) => formatNanos(row.cost_platform_nanos, currency),
    },
  ];

  return (
    <div className="aigate-table overflow-x-auto rounded-2xl border border-line bg-surface shadow-card">
      {/* 列多时横向滚动是预期行为；单元格不换行，数据行固定为单行高度。 */}
      <Table
        columns={columns}
        data={keyedRows}
        rowKey="__rowKey"
        expandedRowKeys={expandedKey ? [expandedKey] : []}
        expandedRow={({ row }) => (
          <div className="bg-surface-muted px-4 py-3">
            <TurnDetail
              row={row}
              currency={currency}
              keyNames={keyNames}
              userNames={userNames}
              groupNames={groupNames}
              modelCurrencies={modelCurrencies}
            />
          </div>
        )}
        expandIcon={false}
        onRowClick={({ row }) => onToggle(row.__rowKey)}
      />
    </div>
  );
}

// 轮内调用按出现顺序去重取非空值（内部路由调用的 agent 为空，忽略）。
function uniqueCallValues(calls: UsageTurnCall[], pick: (call: UsageTurnCall) => string | undefined): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  calls.forEach((call) => {
    const value = pick(call);
    if (!value || seen.has(value)) return;
    seen.add(value);
    result.push(value);
  });
  return result;
}

// 模型列只关心去重后的模型名；保留首次出现的调用以取厂商供图标解析。
function uniqueCallsByModel(calls: UsageTurnCall[]): UsageTurnCall[] {
  const seen = new Set<string>();
  const result: UsageTurnCall[] = [];
  calls.forEach((call) => {
    if (!call.model || seen.has(call.model)) return;
    seen.add(call.model);
    result.push(call);
  });
  return result;
}

export function idText(id: number, name: string | undefined): string {
  return name ? name + " (#" + id + ")" : "#" + id;
}

export function TurnDetail({
  row,
  currency,
  keyNames,
  userNames,
  groupNames,
  modelCurrencies,
}: {
  row: UsageTurn;
  currency: string;
  keyNames: Map<number, string>;
  userNames: Map<number, string>;
  groupNames: Map<number, string>;
  modelCurrencies: Map<number, string>;
}): JSX.Element {
  const { t } = useI18n();
  const callRows = useMemo(
    () => row.calls.map((call) => ({ ...call, __rowKey: String(call.id) })),
    [row.calls],
  );
  const callColumns: TableProps<(UsageTurnCall & { __rowKey: string })>["columns"] = [
    {
      colKey: "time",
      title: t("usage.time"),
      className: "whitespace-nowrap",
      cell: ({ row: call }) => formatDateTime(call.created_at),
    },
    {
      colKey: "model",
      title: t("usage.model"),
      className: "whitespace-nowrap",
      cell: ({ row: call }) => (
        <span className="inline-flex items-center gap-2">
          <EntityIcon
            icon={resolveModelIcon({ provider: call.provider, modelId: call.model, modelName: call.model })}
          />
          <span>
            <span className="block">{call.model || "—"}</span>
            {call.provider ? <span className="block text-xs text-slate-500">{call.provider}</span> : null}
          </span>
        </span>
      ),
    },
    {
      colKey: "status",
      title: t("usage.status"),
      className: "whitespace-nowrap",
      cell: ({ row: call }) => (
        <span className="inline-flex items-center gap-1">
          <Badge tone={call.status_code >= 200 && call.status_code < 300 ? "green" : "red"}>
            {call.status_code}
          </Badge>
          {call.count_toward_quota === false ? <Badge>{t("usage.turn.internal")}</Badge> : null}
        </span>
      ),
    },
    {
      colKey: "latency",
      title: t("usage.latency"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatLatency(call.latency),
    },
    {
      colKey: "prompt",
      title: t("usage.prompt"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatNumber(call.prompt_tokens),
    },
    {
      colKey: "completion",
      title: t("usage.completion"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatNumber(call.completion_tokens),
    },
    {
      colKey: "cacheRead",
      title: t("usage.cacheRead"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatNumber(call.prompt_cache_read_tokens),
    },
    {
      colKey: "usageQuantity",
      title: t("usage.usageQuantity"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatNumber(call.usage_quantity ?? 0),
    },
    {
      colKey: "costVendor",
      title: t("usage.costVendor"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) =>
        formatNanos(call.cost_vendor_nanos, modelCurrencies.get(call.provider_model_id) ?? currency),
    },
    {
      colKey: "costSettlement",
      title: t("usage.costSettlement"),
      className: "whitespace-nowrap tabular-nums",
      cell: ({ row: call }) => formatNanos(call.cost_platform_nanos, currency),
    },
    {
      colKey: "requestId",
      title: t("usage.turn.request"),
      className: "whitespace-nowrap",
      cell: ({ row: call }) =>
        call.request_id ? (
          <Link
            to={`/request-logs?request_log_id=${encodeURIComponent(call.request_id)}`}
            target="_blank"
            rel="noreferrer"
            className="text-blue-600 hover:underline dark:text-blue-400"
          >
            {t("usage.turn.viewRequest")}
          </Link>
        ) : (
          "—"
        ),
    },
  ];

  return (
    <div className="text-sm">
      <div className="mb-2 font-medium text-slate-700">{t("usage.details")}</div>
      <div className="grid grid-cols-2 gap-2 md:grid-cols-4">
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
        {row.source === "header" && row.turn_id ? (
          <div>
            <div className="text-xs text-slate-500">{t("usage.turn.roundId")}</div>
            {row.turn_id}
          </div>
        ) : null}
      </div>
      <div className="aigate-table mt-3 overflow-x-auto">
        <Table columns={callColumns} data={callRows} rowKey="__rowKey" />
      </div>
    </div>
  );
}
