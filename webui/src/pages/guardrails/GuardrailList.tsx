import { useState } from "react";
import { Button, Checkbox, Table, type TableProps } from "tdesign-react";

import { guardrailApi, guardrailKeys, useGuardrails, type Guardrail } from "@/api/guardrails";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";

/** 降级高亮：运行态与存储态不一致、或带降级原因时，用 amber 标出有效模式。 */
export function isDowngraded(guardrail: Guardrail): boolean {
  const runtime = guardrail.runtime;
  if (!runtime) return false;
  return Boolean(runtime.downgrade_reason) ||
    Boolean(runtime.effective_stream_mode && runtime.effective_stream_mode !== guardrail.stream_mode);
}

/** 模板实例化结果的两组渲染，由「从模板创建」页的实例化结果区接入。 */
export interface TemplateResult {
  name: string;
  status: "created" | "skipped";
  reason?: string;
}

export function TemplateResultList({ results }: { results: TemplateResult[] }) {
  const { t } = useI18n();
  return (
    <div className="space-y-3">
      {(["created", "skipped"] as const).map((status) => (
        <div key={status}>
          <div className="mb-1 text-sm font-medium text-slate-700">
            {t(status === "created" ? "guardrail.template.created" : "guardrail.template.skipped")}
          </div>
          <ul className="rounded-md border border-line p-2 text-sm">
            {results.filter((item) => item.status === status).map((item) => (
              <li key={item.status + ":" + item.name}>
                {item.name}
                {item.reason ? " · " + item.reason : ""}
              </li>
            ))}
          </ul>
        </div>
      ))}
    </div>
  );
}

export function GuardrailList({
  onCreate,
  onEdit,
}: {
  onCreate: () => void;
  onEdit: (guardrail: Guardrail) => void;
}) {
  const { t } = useI18n();
  const list = useGuardrails();
  const [deleting, setDeleting] = useState<Guardrail | null>(null);

  const toggle = useApiMutation(
    [guardrailKeys.all],
    (vars: { id: number; enabled: boolean }) => guardrailApi.toggle(vars.id, vars.enabled),
    { successKey: "common.saved" },
  );
  const remove = useApiMutation([guardrailKeys.all], (id: number) => guardrailApi.remove(id), {
    onSuccess: () => setDeleting(null),
  });

  const columns: TableProps<Guardrail>["columns"] = [
    { colKey: "name", title: t("guardrail.name"), cell: ({ row: g }) => <span className="font-medium">{g.name}</span> },
    { colKey: "kind", title: t("guardrail.kind"), cell: ({ row: g }) => g.kind },
    { colKey: "events", title: t("guardrail.events"), cell: ({ row: g }) => (g.event_hooks ?? []).join(", ") },
    { colKey: "action", title: t("guardrail.action"), cell: ({ row: g }) => g.action },
    { colKey: "failure", title: t("guardrail.failureMode"), cell: ({ row: g }) => g.failure_mode },
    {
      colKey: "enabled",
      title: t("common.enabled"),
      cell: ({ row: g }) => (
        <div className="flex items-center gap-2 text-sm" title={t("guardrail.enabledNote")}>
          <Checkbox
            checked={g.enabled}
            disabled={toggle.isPending}
            onChange={(checked) => toggle.mutate({ id: g.id, enabled: checked })}
            label={<span className="sr-only">{t("common.enabled") + " · " + g.name}</span>}
          />
          {g.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>}
        </div>
      ),
    },
    { colKey: "bindings", title: t("guardrail.bindingCount"), cell: ({ row: g }) => String((g.bindings ?? []).length) },
    {
      colKey: "lastError",
      title: t("guardrail.lastError"),
      cell: ({ row: g }) =>
        g.runtime?.last_error ? <span className="text-xs text-red-600 dark:text-red-400">{g.runtime.last_error}</span> : "—",
    },
    {
      colKey: "effectiveStreamMode",
      title: t("guardrail.effectiveStreamMode"),
      cell: ({ row: g }) =>
        isDowngraded(g) ? (
          <span className="rounded-md bg-amber-50 px-2 py-1 text-xs text-amber-700" data-testid="runtime-downgrade">
            <Badge tone="amber">{g.runtime.effective_stream_mode}</Badge>
            <span className="ml-1">{g.runtime.downgrade_reason || t("guardrail.downgrade")}</span>
          </span>
        ) : (
          <span>{g.runtime?.effective_stream_mode || "—"}</span>
        ),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row: g }) => (
        <div className="flex gap-1">
          <Button theme="default" variant="text" size="small" onClick={() => onEdit(g)}>
            {t("common.edit")}
          </Button>
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(g)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.items ?? [];

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-xs text-slate-500">{t("guardrail.enabledNote")}</p>
        <Button onClick={onCreate}>{t("guardrail.new")}</Button>
      </div>
      <p className="text-xs text-slate-500">{t("guardrail.runtimeNote")}</p>
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        <EmptyState title={t("guardrail.emptyTitle")} />
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={rows} rowKey="id" />
        </div>
      )}
      <ConfirmDialog
        open={deleting !== null}
        title={t("common.deleteConfirm")}
        description={deleting?.name}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </div>
  );
}
