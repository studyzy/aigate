import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Input, Table, type TableProps } from "tdesign-react";

import type { AgentUASample, AgentUASamplesResponse } from "@/api/types";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime, formatNumber } from "@/lib/format";

import { Badge, EmptyState, ErrorText, Spinner } from "./ui/primitives";

// 三种分类结果与状态徽标一一对应：显式规则命中 / 默认前缀回退 / 未匹配。
const KIND_KEYS = {
  rule: "settings.agentUASampleKindRule",
  prefix: "settings.agentUASampleKindPrefix",
  none: "settings.agentUASampleKindNone",
} as const;

const KIND_TONES = { rule: "green", prefix: "amber", none: "slate" } as const;

function matches(sample: AgentUASample, search: string): boolean {
  const q = search.trim().toLowerCase();
  if (!q) return true;
  return sample.user_agent.toLowerCase().includes(q) || sample.agent.toLowerCase().includes(q);
}

/** AgentUASamplesTable 展示已观察到的原始 User-Agent 及按当前规则的实时分类。 */
export function AgentUASamplesTable() {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const query = useQuery({
    queryKey: ["agent-ua-samples"],
    queryFn: () => api<AgentUASamplesResponse>("/admin/settings/agent-ua-samples"),
  });

  const samples = query.data?.samples ?? [];
  const rows = samples.filter((sample) => matches(sample, search));
  const message = query.error instanceof Error ? query.error.message : String(query.error ?? "");

  const columns: TableProps<AgentUASample>["columns"] = [
    {
      colKey: "user_agent",
      title: t("settings.agentUASamplesColumnUA"),
      cell: ({ row }) => (
        <span
          className="block max-w-[320px] truncate font-mono text-xs"
          title={`${row.user_agent}\n${t("settings.agentUASamplesFirstSeen", { date: formatDateTime(row.first_seen_at) })}`}
          data-testid="agent-ua-samples-ua"
        >
          {row.user_agent}
        </span>
      ),
    },
    {
      colKey: "request_count",
      title: t("settings.agentUASamplesColumnCount"),
      cell: ({ row }) => (
        <span className="tabular-nums" data-testid="agent-ua-samples-count">
          {formatNumber(row.request_count)}
        </span>
      ),
    },
    {
      colKey: "last_seen_at",
      title: t("settings.agentUASamplesColumnLastSeen"),
      cell: ({ row }) => (
        <span className="whitespace-nowrap" data-testid="agent-ua-samples-last-seen">
          {formatDateTime(row.last_seen_at)}
        </span>
      ),
    },
    {
      colKey: "agent",
      title: t("settings.agentUASamplesColumnAgent"),
      cell: ({ row }) => <span data-testid="agent-ua-samples-agent">{row.agent || "—"}</span>,
    },
    {
      colKey: "status",
      title: t("settings.agentUASamplesColumnStatus"),
      cell: ({ row }) => (
        <span data-testid="agent-ua-samples-status">
          <Badge tone={KIND_TONES[row.match_kind]}>{t(KIND_KEYS[row.match_kind])}</Badge>
        </span>
      ),
    },
    {
      colKey: "rule",
      title: t("settings.agentUASamplesColumnRule"),
      cell: ({ row }) => (
        <span className="tabular-nums" data-testid="agent-ua-samples-rule">
          {/* 界面用 1-based 编号，接口的 matched_rule_index 是 0-based。 */}
          {row.match_kind === "rule" ? `#${row.matched_rule_index + 1}` : "—"}
        </span>
      ),
    },
  ];

  return (
    <div className="mt-4 rounded-2xl border border-line bg-surface p-5 shadow-card" data-testid="agent-ua-samples">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="text-sm font-medium text-slate-700">{t("settings.agentUASamples")}</div>
        <Button
          theme="default"
          variant="outline"
          size="small"
          onClick={() => void query.refetch()}
          disabled={query.isFetching}
          tag="button"
          data-testid="agent-ua-samples-refresh"
        >
          {t("settings.agentUASamplesRefresh")}
        </Button>
      </div>
      <p className="mb-3 mt-1 text-xs leading-relaxed text-slate-500">{t("settings.agentUASamplesHint")}</p>
      <div className="mb-3 max-w-sm" data-testid="agent-ua-samples-search">
        <label>
          <span className="sr-only">{t("settings.agentUASamplesSearch")}</span>
          <Input
            type="search"
            value={search}
            placeholder={t("settings.agentUASamplesSearch")}
            onChange={(value) => setSearch(value)}
          />
        </label>
      </div>
      {query.isError ? (
        <div data-testid="agent-ua-samples-error">
          <ErrorText>{message}</ErrorText>
        </div>
      ) : query.isPending ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        <div data-testid="agent-ua-samples-empty">
          <EmptyState title={t(samples.length > 0 ? "settings.agentUASamplesNoMatch" : "settings.agentUASamplesEmpty")} />
        </div>
      ) : (
        <div className="aigate-table overflow-x-auto rounded-xl border border-line">
          <Table
            columns={columns}
            data={rows}
            rowKey="user_agent"
            rowAttributes={() => ({ "data-testid": "agent-ua-samples-row" })}
          />
        </div>
      )}
    </div>
  );
}
