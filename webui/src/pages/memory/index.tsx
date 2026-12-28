import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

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
import { ConfirmDialog, Drawer } from "@/components/ui/Overlay";
import { QueryError } from "@/components/ui/QueryError";
import { Table, type Column } from "@/components/ui/Table";
import { Badge, Button, EmptyState, Field, Input, PageHeader, Select, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { formatDateTime } from "@/lib/format";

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

  const remove = useApiMutation([memoryKeys.all], (id: number) => memoryApi.remove(id), {
    onSuccess: () => setDeleting(null),
    onError: () => {
      setDeleting(null);
      void queryClient.invalidateQueries({ queryKey: memoryKeys.all });
    },
  });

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
    {
      key: "actions",
      header: t("common.actions"),
      render: (b) => (
        <div className="flex gap-1">
          <Button variant="ghost" onClick={() => setEditing(b)}>
            {t("common.edit")}
          </Button>
          <Button variant="danger-ghost" onClick={() => setDeleting(b)}>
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
        actions={<Button onClick={() => setCreating(true)}>{t("memory.new")}</Button>}
      />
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
            onChange={(e) => {
              set("api_key_id", Number(e.target.value));
              setError("");
            }}
          >
            {binding ? null : <option value="0">{t("memory.apiKeyPlaceholder")}</option>}
            {options.map((o) => (
              <option key={o.id} value={String(o.id)}>
                {o.label}
              </option>
            ))}
          </Select>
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
          <Button variant="secondary" onClick={close} disabled={save.isPending}>
            {t("common.cancel")}
          </Button>
          <Button disabled={saveDisabled} onClick={submit}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {apiKeyField}
        <Field label={t("memory.memoryUserId")} hint={t("memory.memoryUserIdHint")}>
          <Input value={form.memory_user_id} onChange={(e) => set("memory_user_id", e.target.value)} />
        </Field>
        <Field label={t("memory.teamId")} hint={t("memory.teamIdHint")}>
          <Input value={form.team_id} onChange={(e) => set("team_id", e.target.value)} />
        </Field>
        <Field label={t("memory.agentId")} hint={t("memory.agentIdHint")}>
          <Input value={form.agent_id} onChange={(e) => set("agent_id", e.target.value)} />
        </Field>
        <Field label={t("memory.taskId")} hint={t("memory.taskIdHint")}>
          <Input value={form.task_id} onChange={(e) => set("task_id", e.target.value)} />
        </Field>
        <div className="space-y-1">
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={form.enabled}
              onChange={(e) => set("enabled", e.target.checked)}
            />
            {t("common.enabled")}
          </label>
          <p className="text-xs text-slate-500">{t("memory.enabledHint")}</p>
        </div>
      </div>
    </Drawer>
  );
}