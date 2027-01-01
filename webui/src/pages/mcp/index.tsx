import { useQueries, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Button, Table, type TableProps } from "tdesign-react";

import type { MCPConnectionTest, MCPServer, MCPToolCatalog, MCPToolOperation } from "@/api/types";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { useToast } from "@/components/ui/Toast";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

import { MCPServerDrawer } from "./drawer";

// 与服务端 catalogTTL 保持一致，避免列表渲染反复触发上游 tools/list。
const TOOL_CATALOG_STALE_MS = 60_000;

export function MCPPage() {
  const { t } = useI18n();
  const toast = useToast();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<MCPServer | null>(null);
  const [deleting, setDeleting] = useState<MCPServer | null>(null);
  const mcpClientURL = window.location.origin + "/mcp";

  const list = useQuery({
    queryKey: ["mcp-servers"],
    queryFn: () => api<{ mcp_servers: MCPServer[] }>("/admin/mcp/servers"),
  });
  // 列表响应没有 tool_count 字段：按服务器懒拉完整工具目录取数量，不拿白名单长度冒充。
  const catalogs = useQueries({
    queries: (list.data?.mcp_servers ?? []).map((srv) => ({
      queryKey: ["mcp-tools", srv.id],
      queryFn: () => api<MCPToolCatalog>("/admin/mcp/servers/" + srv.id + "/tools"),
      staleTime: TOOL_CATALOG_STALE_MS,
      retry: false,
    })),
  });
  const toolCount = new Map<number, number>();
  (list.data?.mcp_servers ?? []).forEach((srv, index) => {
    const count = catalogs[index]?.data?.tools.length;
    if (count !== undefined) toolCount.set(srv.id, count);
  });
  // openapi 型的 /tools 返回按组工具与 operation 清单；首期只在页面上只读展示。
  const groupedTools = catalogs.flatMap((query, index) => {
    const srv = (list.data?.mcp_servers ?? [])[index];
    if (!srv) return [];
    return (query.data?.tools ?? [])
      .filter((tool) => tool.operations?.length)
      .map((tool) => ({ key: srv.id + "-" + tool.name, server: srv.name, tool }));
  });
  // skipped_operations 是单台服务器目录的解析期统计；按服务器标注，避免跨服务器求和后看不出归属。
  const skippedByServer = catalogs.flatMap((query, index) => {
    const srv = (list.data?.mcp_servers ?? [])[index];
    const count = query.data?.skipped_operations ?? 0;
    if (!srv || count <= 0) return [];
    return [{ key: srv.id, server: srv.name, count }];
  });

  const remove = useApiMutation([["mcp-servers"]], (id: number) => api("/admin/mcp/servers/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });
  const toggle = useApiMutation([["mcp-servers"]], (srv: MCPServer) =>
    api("/admin/mcp/servers/" + srv.id, { method: "PUT", body: JSON.stringify({ enabled: !srv.enabled }) }));
  const test = useApiMutation([], (id: number) =>
    api<MCPConnectionTest>("/admin/mcp/servers/" + id + "/test", { method: "POST" }), {
    onSuccess: (res) => {
      toast(
        res.ok ? t("mcp.testOk", { ms: res.latency_ms, count: res.tool_count }) : [t("mcp.testFailed"), res.message || res.error_kind].filter(Boolean).join(": "),
        res.ok ? "success" : "error",
      );
    },
  });

  const columns: TableProps<MCPServer>["columns"] = [
    {
      colKey: "name",
      title: t("mcp.name"),
      cell: ({ row: s }) => (
        <Link className="font-medium text-blue-600 hover:underline dark:text-blue-300" to={`/mcp/${s.id}`}>
          {s.name}
        </Link>
      ),
    },
    { colKey: "alias", title: t("mcp.alias"), cell: ({ row: s }) => s.alias || "—" },
    { colKey: "transport", title: t("mcp.transport"), cell: ({ row: s }) => <Badge>{s.transport}</Badge> },
    { colKey: "url", title: t("mcp.url"), cell: ({ row: s }) => <span className="font-mono text-xs">{s.url}</span> },
    {
      colKey: "spec_path",
      title: t("mcp.specPath"),
      cell: ({ row: s }) => <span className="break-all font-mono text-xs">{s.spec_path || "—"}</span>,
    },
    {
      colKey: "base_url",
      title: t("mcp.baseUrl"),
      cell: ({ row: s }) => <span className="break-all font-mono text-xs">{s.base_url || "—"}</span>,
    },
    {
      colKey: "source",
      title: t("mcp.source"),
      cell: ({ row: s }) => <Badge>{s.source === "builtin" ? t("mcp.sourceBuiltin") : s.source || "—"}</Badge>,
    },
    {
      colKey: "tools",
      title: t("mcp.tools"),
      cell: ({ row: s }) => <span data-testid={"mcp-tools-" + s.id}>{toolCount.get(s.id) ?? "—"}</span>,
    },
    {
      colKey: "status",
      title: t("mcp.status"),
      cell: ({ row: s }) => (
        <div className="flex items-center gap-2">
          {s.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>}
          <Button
            theme="default"
            variant="text"
            size="small"
            onClick={() => toggle.mutate(s)}
            disabled={toggle.isPending}
            tag="button"
          >
            {s.enabled ? t("mcp.disable") : t("mcp.enable")}
          </Button>
        </div>
      ),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row: s }) => {
        const builtin = s.source === "builtin";
        return (
          <div className="flex gap-1">
            {builtin ? null : (
              <Button
                theme="default"
                variant="text"
                size="small"
                onClick={() => test.mutate(s.id)}
                disabled={test.isPending}
                tag="button"
              >
                {t("mcp.test")}
              </Button>
            )}
            <Button theme="default" variant="text" size="small" onClick={() => setEditing(s)}>
              {t("common.edit")}
            </Button>
            <Button
              theme="danger"
              variant="text"
              size="small"
              disabled={builtin}
              tag="button"
              title={builtin ? t("mcp.builtinDeleteDisabled") : undefined}
              onClick={() => {
                if (builtin) return;
                setDeleting(s);
              }}
            >
              {t("common.delete")}
            </Button>
          </div>
        );
      },
    },
  ];

  const operations = (items: MCPToolOperation[]) => (
    <span className="flex flex-wrap gap-1">
      {items.map((op) => (
        <Badge key={op.name} tone={op.allowed ? "green" : undefined}>
          {op.name}
        </Badge>
      ))}
    </span>
  );

  return (
    <section>
      <PageHeader
        title={t("mcp.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("mcp.new")}</Button>}
      />
      <div className="mb-4 flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-line bg-surface-muted/40 px-3 py-2 text-xs text-slate-600">
        <span className="font-medium text-slate-700">{t("mcp.clientEndpoint")}</span>
        <code data-testid="mcp-client-url" className="rounded bg-surface px-1.5 py-0.5 font-mono text-slate-900">
          {mcpClientURL}
        </code>
        <span>{t("mcp.clientEndpointHint")}</span>
      </div>
      {(list.data?.mcp_servers ?? []).some((s) => s.source === "builtin") ? (
        <p className="mb-4 text-xs text-slate-600">{t("mcp.builtinHint")}</p>
      ) : (list.data?.mcp_servers ?? []).some((s) => s.transport === "openapi") ? (
        <p className="mb-4 text-xs text-slate-600">{t("mcp.openapiReadOnlyHint")}</p>
      ) : null}
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : (list.data?.mcp_servers ?? []).length === 0 ? (
        <EmptyState title={t("mcp.emptyTitle")} description={t("mcp.emptyHint")} />
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={list.data?.mcp_servers ?? []} rowKey="id" />
        </div>
      )}

      {groupedTools.length > 0 ? (
        <div data-testid="mcp-group-tools-preview" className="mt-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
          <h2 className="text-sm font-medium text-slate-700">{t("mcp.groupToolsTitle")}</h2>
          <p className="mt-1 text-xs text-slate-500">{t("mcp.groupOperations")}</p>
          <dl className="mt-3 space-y-2">
            {groupedTools.map(({ key, server, tool }) => (
              <div key={key} className="min-w-0">
                <dt className="text-xs text-slate-500">{server + " / " + tool.name}</dt>
                <dd className="mt-0.5">{operations(tool.operations ?? [])}</dd>
              </div>
            ))}
          </dl>
          {skippedByServer.length > 0 ? (
            <dl className="mt-3 space-y-1">
              {skippedByServer.map(({ key, server, count }) => (
                <div key={key} data-testid={"mcp-skipped-" + key} className="flex items-center gap-2 text-xs text-slate-600">
                  <dt className="font-medium text-slate-700">{server}</dt>
                  <dd>{t("mcp.skippedOperations", { count })}</dd>
                </div>
              ))}
            </dl>
          ) : null}
        </div>
      ) : null}

      {creating || editing ? (
        <MCPServerDrawer
          server={editing}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("mcp.deleteConfirm")}
        description={deleting?.name}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}
