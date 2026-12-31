import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Checkbox, Input, Table, type TableProps } from "tdesign-react";

import type { Webhook, WebhookDelivery } from "@/api/types";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

// 与后端 internal/event/event.go 定义的事件类型保持一致，供管理端按需订阅。
const EVENT_TYPES = [
  "request.completed",
  "quota.exceeded",
  "quota.soft_exceeded",
  "key.disabled",
  "key.expired",
  "guardrail.blocked",
  "guardrail.flagged",
  "guardrail.error",
  "alert.triggered",
  "alert.resolved",
];

export function WebhooksPage() {
  const { t } = useI18n();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Webhook | null>(null);
  const [deleting, setDeleting] = useState<Webhook | null>(null);
  const [deliveries, setDeliveries] = useState<Webhook | null>(null);

  const list = useQuery({ queryKey: ["webhooks"], queryFn: () => api<{ webhooks: Webhook[] }>("/admin/webhooks") });
  const remove = useApiMutation([["webhooks"]], (id: number) => api("/admin/webhooks/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });

  const columns: TableProps<Webhook>["columns"] = [
    { colKey: "name", title: t("webhook.name"), cell: ({ row }) => <span className="font-medium">{row.name}</span> },
    { colKey: "url", title: t("webhook.url"), cell: ({ row }) => <span className="font-mono text-xs">{row.url}</span> },
    {
      colKey: "events",
      title: t("webhook.events"),
      cell: ({ row }) => (row.event_types.length ? row.event_types.join(", ") : "all"),
    },
    {
      colKey: "status",
      title: t("common.enabled"),
      cell: ({ row }) =>
        row.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>,
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row }) => (
        <div className="flex gap-1">
          <Button theme="default" variant="text" size="small" onClick={() => setDeliveries(row)}>
            {t("webhook.deliveries")}
          </Button>
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>
            {t("common.edit")}
          </Button>
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(row)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.webhooks ?? [];
  const emptyNode = <EmptyState title={t("webhook.emptyTitle")} />;

  return (
    <section>
      <PageHeader
        title={t("webhook.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("webhook.new")}</Button>}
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
        <WebhookDrawer
          webhook={editing}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      {deliveries ? <DeliveriesDrawer webhook={deliveries} onClose={() => setDeliveries(null)} /> : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("common.deleteConfirm")}
        description={deleting?.name}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}

function WebhookDrawer({ webhook, onClose }: { webhook: Webhook | null; onClose: () => void }) {
  const { t } = useI18n();
  const [name, setName] = useState(webhook?.name ?? "");
  const [url, setUrl] = useState(webhook?.url ?? "");
  // secret 只写不读回：GET 返回的是掩码，不能回填进输入框，否则保存时会覆盖真实密钥。
  const [secret, setSecret] = useState("");
  const [events, setEvents] = useState<string[]>(webhook?.event_types ?? []);
  const [enabled, setEnabled] = useState(webhook?.enabled ?? true);

  const save = useApiMutation(
    [["webhooks"]],
    () => {
      const body: Record<string, unknown> = { name, url, event_types: events, enabled };
      // 留空表示保持原密钥（后端把空串/缺省视为保留），仅在显式输入时提交新值。
      if (secret !== "") body.secret = secret;
      return api(webhook ? "/admin/webhooks/" + webhook.id : "/admin/webhooks", {
        method: webhook ? "PUT" : "POST",
        body: JSON.stringify(body),
      });
    },
    { onSuccess: onClose },
  );

  return (
    <Drawer
      open
      title={webhook ? t("webhook.edit") : t("webhook.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            onClick={() => save.mutate()}
            disabled={save.isPending || name.trim() === "" || url.trim() === ""}
            tag="button"
          >
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("webhook.name")}>
          <Input value={name} onChange={(value) => setName(value)} />
        </Field>
        <Field label={t("webhook.url")}>
          <Input value={url} onChange={(value) => setUrl(value)} />
        </Field>
        <Field
          label={t("webhook.secret")}
          hint={webhook ? t("webhook.secretEditHint") : undefined}
          hintId={webhook ? "webhook-secret-hint" : undefined}
        >
          <div data-testid="webhook-secret">
            <Input type="password" value={secret} onChange={(value) => setSecret(value)} />
          </div>
        </Field>
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("webhook.events")}</div>
          {EVENT_TYPES.map((type) => (
            <Checkbox
              key={type}
              checked={events.includes(type)}
              label={type}
              onChange={(checked) =>
                setEvents(checked ? [...events, type] : events.filter((item) => item !== type))
              }
            />
          ))}
        </div>
        <Checkbox checked={enabled} label={t("common.enabled")} onChange={(checked) => setEnabled(checked)} />
      </div>
    </Drawer>
  );
}

function DeliveriesDrawer({ webhook, onClose }: { webhook: Webhook; onClose: () => void }) {
  const { t } = useI18n();
  const query = useQuery({
    queryKey: ["webhook-deliveries", webhook.id],
    queryFn: () =>
      api<{ deliveries: WebhookDelivery[]; total: number }>("/admin/webhooks/" + webhook.id + "/deliveries?page=1&page_size=50"),
  });

  const columns: TableProps<WebhookDelivery>["columns"] = [
    { colKey: "time", title: t("usage.time"), cell: ({ row }) => formatDateTime(row.created_at) },
    { colKey: "event", title: t("webhook.events"), cell: ({ row }) => row.event_type },
    { colKey: "status", title: t("webhook.deliveryStatus"), cell: ({ row }) => row.status },
    { colKey: "attempts", title: t("webhook.deliveryAttempts"), cell: ({ row }) => String(row.attempts) },
    { colKey: "http", title: t("webhook.deliveryHttp"), cell: ({ row }) => String(row.last_status) },
    { colKey: "error", title: t("webhook.deliveryError"), cell: ({ row }) => row.last_error || "—" },
  ];
  const rows = query.data?.deliveries ?? [];
  const emptyNode = <EmptyState title={t("common.empty")} />;

  return (
    <Drawer open title={t("webhook.deliveries") + " · " + webhook.name} onClose={onClose}>
      {query.isError ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        emptyNode
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={rows} rowKey="id" />
        </div>
      )}
    </Drawer>
  );
}
