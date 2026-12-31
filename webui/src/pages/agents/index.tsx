import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Button, Table, type TableProps } from "tdesign-react";

import type { AgentResponse } from "@/api/types";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

import { AgentDrawer } from "./drawer";

export function AgentsPage() {
  const { t } = useI18n();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<AgentResponse | null>(null);
  const [deleting, setDeleting] = useState<AgentResponse | null>(null);

  const list = useQuery({
    queryKey: ["agents"],
    queryFn: () => api<{ agents: AgentResponse[] }>("/admin/agents"),
  });

  const remove = useApiMutation([["agents"]], (id: number) => api("/admin/agents/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });
  const toggle = useApiMutation([["agents"]], (agent: AgentResponse) =>
    api("/admin/agents/" + agent.id, { method: "PUT", body: JSON.stringify({ enabled: !agent.enabled }) }));
  const refresh = useApiMutation([["agents"]], (id: number) =>
    api("/admin/agents/" + id + "/refresh", { method: "POST" }));

  const columns: TableProps<AgentResponse>["columns"] = [
    {
      colKey: "name",
      title: t("agent.name"),
      cell: ({ row }) => (
        <Link to={"/agents/" + row.id} className="font-medium text-blue-600 hover:underline dark:text-blue-300">
          {row.name}
        </Link>
      ),
    },
    { colKey: "description", title: t("agent.description"), cell: ({ row }) => row.description || "—" },
    {
      colKey: "cardUrl",
      title: t("agent.cardUrl"),
      cell: ({ row }) => <span className="font-mono text-xs">{row.card_url}</span>,
    },
    {
      colKey: "protocol",
      title: t("agent.protocolVersion"),
      cell: ({ row }) => <Badge>{row.protocol_version || "—"}</Badge>,
    },
    { colKey: "updated", title: t("agent.updatedAt"), cell: ({ row }) => formatDateTime(row.updated_at) },
    {
      colKey: "status",
      title: t("agent.status"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          {row.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>}
          <Button
            theme="default"
            variant="text"
            size="small"
            onClick={() => toggle.mutate(row)}
            disabled={toggle.isPending}
            tag="button"
          >
            {row.enabled ? t("agent.disable") : t("agent.enable")}
          </Button>
        </div>
      ),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row }) => (
        <div className="flex gap-1">
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>
            {t("common.edit")}
          </Button>
          <Button
            theme="default"
            variant="text"
            size="small"
            onClick={() => refresh.mutate(row.id)}
            disabled={refresh.isPending}
            tag="button"
          >
            {t("agent.refreshCard")}
          </Button>
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(row)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.agents ?? [];
  const emptyNode = <EmptyState title={t("agent.emptyTitle")} description={t("agent.emptyHint")} />;

  return (
    <section>
      <PageHeader
        title={t("agent.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("agent.new")}</Button>}
      />
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        emptyNode
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={rows} rowKey="id" />
        </div>
      )}

      {creating || editing ? (
        <AgentDrawer
          agent={editing}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("agent.deleteConfirm")}
        description={deleting?.name}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}
