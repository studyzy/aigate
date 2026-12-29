import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import type { UsageTurnsResponse } from "@/api/types";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

import { TurnTable } from "./TurnTable";
import { UsageListFrame } from "./UsageListFrame";

const PAGE_SIZE = 20;

interface TurnsTabProps {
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

/** TurnsTab 是轮次标签：一行一轮，筛选与分页参数沿用用量页规则，展开看轮内调用。 */
export function TurnsTab({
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
}: TurnsTabProps) {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState<string | null>(null);
  const filterEntries = Object.entries(filters).filter(([, value]) => value !== "");
  const params = new URLSearchParams();
  params.set("start", start);
  params.set("end", end);
  params.set("page", String(page));
  params.set("page_size", String(PAGE_SIZE));
  filterEntries.forEach(([key, value]) => params.set(key, value));

  const query = useQuery({
    queryKey: ["usage-turns", start, end, page, JSON.stringify(filterEntries)],
    queryFn: () => api<UsageTurnsResponse>("/admin/usage/turns?" + params.toString()),
  });

  // 轮次金额合计与调用行结算费用都按响应给的结算币种展示。
  const currency = query.data?.currency ?? "";
  const rows = query.data?.turns ?? [];
  const total = query.data?.total ?? 0;

  return (
    <UsageListFrame
      note={t("usage.logsNote")}
      filtered={filterEntries.length > 0}
      filteredText={t("usage.logsFiltered")}
      onClearFilters={onClearFilters}
      error={query.isError ? query.error : null}
      onRetry={() => void query.refetch()}
      loading={query.isLoading}
      empty={<EmptyTurns />}
      isEmpty={rows.length === 0}
      total={total}
      page={page}
      pageSize={PAGE_SIZE}
      onPage={onPage}
    >
      <TurnTable
        rows={rows}
        expandedKey={expanded}
        onToggle={(key) => setExpanded((previous) => (previous === key ? null : key))}
        currency={currency}
        keyNames={keyNames}
        userNames={userNames}
        groupNames={groupNames}
        modelCurrencies={modelCurrencies}
      />
    </UsageListFrame>
  );
}

function EmptyTurns() {
  const { t } = useI18n();
  return (
    <div className="rounded-xl border border-dashed border-line-strong bg-surface px-6 py-10 text-center">
      <p className="text-sm font-medium text-slate-700">{t("usage.emptyTitle")}</p>
    </div>
  );
}