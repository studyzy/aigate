import { useState } from "react";

import {
  AGENT_CONTEXT_SYSTEM_MODES,
  agentContextApi,
  agentContextKeys,
  useAgentContextPolicies,
  type AgentContextPolicy,
  type AgentContextPolicyInput,
  type AgentContextPromptConfig,
  type AgentContextSystemMode,
} from "@/api/agentContext";
import { ConfirmDialog, Drawer } from "@/components/ui/Overlay";
import { QueryError } from "@/components/ui/QueryError";
import { Table, type Column } from "@/components/ui/Table";
import { Badge, Button, EmptyState, Field, Input, PageHeader, Select, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

interface Form {
  agent: string;
  enabled: boolean;
  mode: AgentContextSystemMode;
  systemText: string;
  userMessageSuffix: string;
}

function initialForm(policy: AgentContextPolicy | null): Form {
  return {
    agent: policy?.agent ?? "",
    enabled: policy?.enabled ?? true,
    mode: policy?.config?.prompt?.system?.mode ?? "keep",
    systemText: policy?.config?.prompt?.system?.text ?? "",
    userMessageSuffix: policy?.config?.prompt?.user_message_suffix ?? "",
  };
}

/** 入参：空 agent 表示全局默认；keep/clear 不提交 text，append/replace 原样提交正文与后缀，不做 trim。 */
function toInput(form: Form): AgentContextPolicyInput {
  const prompt: AgentContextPromptConfig = { system: { mode: form.mode } };
  if (form.mode === "append" || form.mode === "replace") {
    prompt.system.text = form.systemText;
  }
  if (form.userMessageSuffix !== "") prompt.user_message_suffix = form.userMessageSuffix;
  return { agent: form.agent.trim(), enabled: form.enabled, config: { prompt } };
}

export function AgentContextPage() {
  const { t } = useI18n();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<AgentContextPolicy | null>(null);
  const [deleting, setDeleting] = useState<AgentContextPolicy | null>(null);

  const list = useAgentContextPolicies();
  const remove = useApiMutation([agentContextKeys.all], (id: number) => agentContextApi.remove(id), {
    onSuccess: () => setDeleting(null),
  });

  const modeLabel = (mode: AgentContextSystemMode) => t(("agentContext.mode." + mode) as MessageKey);
  const agentLabel = (policy: AgentContextPolicy) => policy.agent || t("agentContext.globalDefault");

  const columns: Column<AgentContextPolicy>[] = [
    {
      key: "agent",
      header: t("agentContext.agent"),
      render: (p) => <span className="font-medium">{agentLabel(p)}</span>,
    },
    {
      key: "enabled",
      header: t("common.enabled"),
      render: (p) => (p.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>),
    },
    {
      key: "mode",
      header: t("agentContext.systemMode"),
      render: (p) => <Badge>{modeLabel(p.config?.prompt?.system?.mode ?? "keep")}</Badge>,
    },
    {
      key: "systemText",
      header: t("agentContext.systemText"),
      className: "max-w-xs",
      render: (p) => (
        <span className="block truncate" title={p.config?.prompt?.system?.text}>
          {p.config?.prompt?.system?.text || "—"}
        </span>
      ),
    },
    {
      key: "suffix",
      header: t("agentContext.userMessageSuffix"),
      className: "max-w-xs",
      render: (p) => (
        <span className="block truncate" title={p.config?.prompt?.user_message_suffix}>
          {p.config?.prompt?.user_message_suffix || "—"}
        </span>
      ),
    },
    {
      key: "actions",
      header: t("common.actions"),
      render: (p) => (
        <div className="flex gap-1">
          <Button variant="ghost" onClick={() => setEditing(p)}>
            {t("common.edit")}
          </Button>
          <Button variant="ghost" className="text-red-600" onClick={() => setDeleting(p)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  return (
    <section>
      <PageHeader
        title={t("agentContext.title")}
        actions={<Button onClick={() => setCreating(true)}>{t("agentContext.new")}</Button>}
      />
      <p className="mb-3 text-xs text-slate-500">{t("agentContext.hint")}</p>
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : (
        <Table
          columns={columns}
          rows={list.data?.items ?? []}
          rowKey={(p) => p.id}
          empty={<EmptyState title={t("agentContext.emptyTitle")} description={t("agentContext.emptyHint")} />}
        />
      )}

      {creating || editing ? (
        <AgentContextDrawer
          policy={editing}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("agentContext.deleteConfirm")}
        description={deleting ? agentLabel(deleting) : undefined}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}

function AgentContextDrawer({ policy, onClose }: { policy: AgentContextPolicy | null; onClose: () => void }) {
  const { t } = useI18n();
  const [form, setForm] = useState<Form>(() => initialForm(policy));
  const [error, setError] = useState("");

  const save = useApiMutation([agentContextKeys.all], () => {
    const input = toInput(form);
    return policy ? agentContextApi.update(policy.id, input) : agentContextApi.create(input);
  }, { onSuccess: onClose });

  const set = <K extends keyof Form>(key: K, value: Form[K]) => setForm((f) => ({ ...f, [key]: value }));

  function submit() {
    if ((form.mode === "append" || form.mode === "replace") && form.systemText === "") {
      setError(t("agentContext.systemTextRequired"));
      return;
    }
    setError("");
    save.mutate();
  }

  return (
    <Drawer
      open
      title={policy ? t("agentContext.edit") : t("agentContext.new")}
      onClose={onClose}
      footer={
        <>
          <Button variant="secondary" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button disabled={save.isPending} onClick={submit}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("agentContext.agent")} hint={t("agentContext.agentHint")}>
          <Input value={form.agent} onChange={(e) => set("agent", e.target.value)} />
        </Field>
        <Field label={t("agentContext.systemMode")}>
          <Select value={form.mode} onChange={(e) => set("mode", e.target.value as AgentContextSystemMode)}>
            {AGENT_CONTEXT_SYSTEM_MODES.map((mode) => (
              <option key={mode} value={mode}>
                {t(("agentContext.mode." + mode) as MessageKey)}
              </option>
            ))}
          </Select>
        </Field>
        {form.mode === "replace" || form.mode === "clear" ? (
          <p role="note" className="rounded-md bg-amber-50 px-2 py-1 text-xs text-amber-800">
            {t(form.mode === "replace" ? "agentContext.replaceWarning" : "agentContext.clearWarning")}
          </p>
        ) : null}
        <Field label={t("agentContext.systemText")} hint={t("agentContext.systemTextHint")}>
          <Input value={form.systemText} onChange={(e) => set("systemText", e.target.value)} />
        </Field>
        <Field label={t("agentContext.userMessageSuffix")}>
          <Input value={form.userMessageSuffix} onChange={(e) => set("userMessageSuffix", e.target.value)} />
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
          <p className="text-xs text-slate-500">{t("agentContext.enabledHint")}</p>
        </div>
        {error ? <p className="text-sm text-red-600">{error}</p> : null}
      </div>
    </Drawer>
  );
}
