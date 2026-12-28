import { useMemoryBindings, useMemoryKeys, type MemoryBinding } from "@/api/memory";
import type { ApiKey } from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { Table, type Column } from "@/components/ui/Table";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { formatDateTime } from "@/lib/format";

export function MemoryPage() {
  const { t } = useI18n();
  const list = useMemoryBindings();
  const keys = useMemoryKeys();

  const keyById = new Map<number, ApiKey>();
  (keys.data?.keys ?? []).forEach((k) => keyById.set(k.id, k));

  const columns: Column<MemoryBinding>[] = [
    {
      key: "apiKey",
      header: t("memory.apiKey"),
      render: (b) => {
        const key = keyById.get(b.api_key_id);
        if (!key) return <span className="font-mono text-xs">#{b.api_key_id}</span>;
        return <span className="font-medium">{key.name}</span>;
      },
    },
    { key: "memoryUserId", header: t("memory.memoryUserId"), render: (b) => b.memory_user_id || "—" },
    { key: "teamId", header: t("memory.teamId"), render: (b) => b.team_id || "—" },
    { key: "agentId", header: t("memory.agentId"), render: (b) => b.agent_id || "—" },
    { key: "taskId", header: t("memory.taskId"), render: (b) => b.task_id || "—" },
    {
      key: "enabled",
      header: t("common.enabled"),
      render: (b) =>
        b.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>,
    },
    {
      key: "updatedAt",
      header: t("memory.updatedAt"),
      render: (b) => formatDateTime(b.updated_at),
    },
  ];

  return (
    <section>
      <PageHeader title={t("memory.title")} />
      <p className="mb-3 text-xs text-slate-500">{t("memory.hint")}</p>
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : (
        <Table
          columns={columns}
          rows={list.data?.items ?? []}
          rowKey={(b) => b.id}
          empty={<EmptyState title={t("memory.emptyTitle")} description={t("memory.emptyHint")} />}
        />
      )}
    </section>
  );
}