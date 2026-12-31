import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Input, Select, Table, type TableProps } from "tdesign-react";

import {
  memoryApi,
  memoryKeys,
  useMemoryBindings,
  useMemoryKeys,
  type MemoryBinding,
  type MemoryBindingInput,
  type MemoryBindingUpdateInput,
} from "@/api/memory";
import type { ApiKey } from "@/api/types";
import { CheckboxField } from "@/components/td/CheckboxField";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { formatDateTime } from "@/lib/format";

import { MemorySetupGuide } from "./setupGuide";

interface Form {
  api_key_id: number;
  memory_user_id: string;
  team_id: string;
  agent_id: string;
  task_id: string;
  enabled: boolean;
}

function initialForm(binding: MemoryBinding | null): Form {
  return {
    api_key_id: binding?.api_key_id ?? 0,
    memory_user_id: binding?.memory_user_id ?? "",
    team_id: binding?.team_id ?? "",
    agent_id: binding?.agent_id ?? "",
    task_id: binding?.task_id ?? "",
    enabled: binding?.enabled ?? true,
  };
}

export function MemoryPage() {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<MemoryBinding | null>(null);
  const [deleting, setDeleting] = useState<MemoryBinding | null>(null);

  const list = useMemoryBindings();
  const keys = useMemoryKeys();
  const items = list.data?.items ?? [];

  const remove = useApiMutation([memoryKeys.all], (id: number) => memoryApi.remove(id), {
    onSuccess: () => setDeleting(null),
    onError: () => {
      setDeleting(null);
      void queryClient.invalidateQueries({ queryKey: memoryKeys.all });
    },
  });

  const keyById = new Map<number, ApiKey>();
  (keys.data?.keys ?? []).forEach((k) => keyById.set(k.id, k));

  const columns: TableProps<MemoryBinding>["columns"] = [
    {
      colKey: "apiKey",
      title: t("memory.apiKey"),
      cell: ({ row }) => {
        const key = keyById.get(row.api_key_id);
        if (!key) return <span className="font-mono text-xs">#{row.api_key_id}</span>;
        return <span className="font-medium">{key.name}</span>;
      },
    },
    { colKey: "memoryUserId", title: t("memory.memoryUserId"), cell: ({ row }) => row.memory_user_id || "—" },
    { colKey: "teamId", title: t("memory.teamId"), cell: ({ row }) => row.team_id || "—" },
    { colKey: "agentId", title: t("memory.agentId"), cell: ({ row }) => row.agent_id || "—" },
    { colKey: "taskId", title: t("memory.taskId"), cell: ({ row }) => row.task_id || "—" },
    {
      colKey: "enabled",
      title: t("common.enabled"),
      cell: ({ row }) =>
        row.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>,
    },
    {
      colKey: "updatedAt",
      title: t("memory.updatedAt"),
      cell: ({ row }) => formatDateTime(row.updated_at),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row }) => (
        <div className="flex gap-1">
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

  return (
    <section>
      <PageHeader
        title={t("memory.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("memory.new")}</Button>}
      />
      <p className="mb-3 text-xs text-slate-500">{t("memory.hint")}</p>
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : items.length === 0 ? (
        <MemorySetupGuide />
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={items} rowKey="id" />
        </div>
      )}

      {creating || editing ? (
        <MemoryDrawer
          key={editing ? `edit-${editing.id}` : "create"}
          binding={editing}
          keysQuery={keys}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("memory.deleteConfirm")}
        confirmLabel={t("common.delete")}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}

function MemoryDrawer({
  binding,
  keysQuery,
  onClose,
}: {
  binding: MemoryBinding | null;
  keysQuery: ReturnType<typeof useMemoryKeys>;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [form, setForm] = useState<Form>(() => initialForm(binding));
  const [error, setError] = useState("");

  const save = useApiMutation(
    [memoryKeys.all],
    () => {
      if (binding) {
        const input: MemoryBindingUpdateInput = {
          memory_user_id: form.memory_user_id,
          team_id: form.team_id,
          agent_id: form.agent_id,
          task_id: form.task_id,
          enabled: form.enabled,
        };
        if (form.api_key_id !== binding.api_key_id) input.api_key_id = form.api_key_id;
        return memoryApi.update(binding.id, input);
      }
      const input: MemoryBindingInput = {
        api_key_id: form.api_key_id,
        memory_user_id: form.memory_user_id,
        team_id: form.team_id,
        agent_id: form.agent_id,
        task_id: form.task_id,
        enabled: form.enabled,
      };
      return memoryApi.create(input);
    },
    { onSuccess: onClose },
  );

  const set = <K extends keyof Form>(key: K, value: Form[K]) => setForm((f) => ({ ...f, [key]: value }));

  const keysData = keysQuery.data;
  const keysReady = keysData !== undefined;
  const noKeys = !binding && keysData !== undefined && keysData.keys.length === 0;
  const saveDisabled = save.isPending || !keysReady || noKeys;

  function submit() {
    if (!keysReady || noKeys) return;
    if (!binding && !(form.api_key_id > 0)) {
      setError(t("memory.apiKeyRequired"));
      return;
    }
    setError("");
    save.mutate();
  }

  // 保存请求进行中不允许关闭抽屉：取消、右上角关闭按钮、Esc 与遮罩都走这里。
  const close = () => {
    if (!save.isPending) onClose();
  };

  let apiKeyField;
  if (keysData === undefined) {
    if (keysQuery.isLoading) {
      apiKeyField = <Spinner label={t("common.loading")} />;
    } else if (keysQuery.error) {
      apiKeyField = <QueryError error={keysQuery.error} onRetry={() => void keysQuery.refetch()} />;
    } else {
      apiKeyField = <Spinner label={t("common.loading")} />;
    }
  } else {
    const options = keysData.keys.map((k) => ({ id: k.id, label: `${k.name} (#${k.id})` }));
    if (binding && !options.some((o) => o.id === binding.api_key_id)) {
      options.push({ id: binding.api_key_id, label: `#${binding.api_key_id}` });
    }
    apiKeyField = (
      <Field label={t("memory.apiKey")} hint={t("memory.apiKeyHint")} error={error || undefined}>
        {noKeys ? (
          <p className="text-sm text-slate-500">{t("memory.noKeys")}</p>
        ) : (
          <Select
            value={String(form.api_key_id)}
            popupProps={{ destroyOnClose: true }}
            options={[
              ...(binding ? [] : [{ value: "0", label: t("memory.apiKeyPlaceholder") }]),
              ...options.map((o) => ({ value: String(o.id), label: o.label })),
            ]}
            onChange={(value) => {
              set("api_key_id", Number(value));
              setError("");
            }}
          />
        )}
      </Field>
    );
  }

  return (
    <Drawer
      open
      title={binding ? t("memory.edit") : t("memory.new")}
      onClose={close}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={close} disabled={save.isPending} tag="button">
            {t("common.cancel")}
          </Button>
          <Button theme="primary" disabled={saveDisabled} onClick={submit} tag="button">
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {apiKeyField}
        <Field label={t("memory.memoryUserId")} hint={t("memory.memoryUserIdHint")}>
          <Input value={form.memory_user_id} onChange={(value) => set("memory_user_id", value)} />
        </Field>
        <Field label={t("memory.teamId")} hint={t("memory.teamIdHint")}>
          <Input value={form.team_id} onChange={(value) => set("team_id", value)} />
        </Field>
        <Field label={t("memory.agentId")} hint={t("memory.agentIdHint")}>
          <Input value={form.agent_id} onChange={(value) => set("agent_id", value)} />
        </Field>
        <Field label={t("memory.taskId")} hint={t("memory.taskIdHint")}>
          <Input value={form.task_id} onChange={(value) => set("task_id", value)} />
        </Field>
        <CheckboxField
          label={t("common.enabled")}
          hint={t("memory.enabledHint")}
          checked={form.enabled}
          onChange={(checked) => set("enabled", checked)}
        />
      </div>
    </Drawer>
  );
}
