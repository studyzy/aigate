import { useState } from "react";
import { Button, Checkbox, Input, Select, Table, Textarea, type TableProps } from "tdesign-react";

import {
  AGENT_CONTEXT_SYSTEM_MODES,
  agentContextApi,
  agentContextKeys,
  useAgentContextPolicies,
  type AgentContextConfig,
  type AgentContextPolicy,
  type AgentContextPolicyInput,
  type AgentContextPromptConfig,
  type AgentContextSystemMode,
} from "@/api/agentContext";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

interface Form {
  agent: string;
  enabled: boolean;
  mode: AgentContextSystemMode;
  systemText: string;
  userMessageSuffix: string;
  toolsDisabled: string;
  mcpDisabledServers: string;
  skillsDisabled: string;
}

function initialForm(policy: AgentContextPolicy | null): Form {
  return {
    agent: policy?.agent ?? "",
    enabled: policy?.enabled ?? true,
    mode: policy?.config?.prompt?.system?.mode ?? "keep",
    systemText: policy?.config?.prompt?.system?.text ?? "",
    userMessageSuffix: policy?.config?.prompt?.user_message_suffix ?? "",
    toolsDisabled: policy?.config?.tools?.disabled?.join("\n") ?? "",
    mcpDisabledServers: policy?.config?.mcp?.disabled_servers?.join("\n") ?? "",
    skillsDisabled: policy?.config?.skills?.disabled?.join("\n") ?? "",
  };
}

/** 每行一个名称：拆行、去首尾空白并丢弃空行。 */
function splitNames(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map((name) => name.trim())
    .filter((name) => name !== "");
}

/** 入参：空 agent 表示全局默认；keep/clear 不提交 text，append/replace 原样提交正文与后缀，不做 trim；空名单不提交对应字段。 */
function toInput(form: Form): AgentContextPolicyInput {
  const prompt: AgentContextPromptConfig = { system: { mode: form.mode } };
  if (form.mode === "append" || form.mode === "replace") {
    prompt.system.text = form.systemText;
  }
  if (form.userMessageSuffix !== "") prompt.user_message_suffix = form.userMessageSuffix;
  const config: AgentContextConfig = { prompt };
  const tools = splitNames(form.toolsDisabled);
  if (tools.length > 0) config.tools = { disabled: tools };
  const mcp = splitNames(form.mcpDisabledServers);
  if (mcp.length > 0) config.mcp = { disabled_servers: mcp };
  const skills = splitNames(form.skillsDisabled);
  if (skills.length > 0) config.skills = { disabled: skills };
  return { agent: form.agent.trim(), enabled: form.enabled, config };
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

  const columns: TableProps<AgentContextPolicy>["columns"] = [
    {
      colKey: "agent",
      title: t("agentContext.agent"),
      cell: ({ row: p }) => <span className="font-medium">{agentLabel(p)}</span>,
    },
    {
      colKey: "enabled",
      title: t("common.enabled"),
      cell: ({ row: p }) => (p.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>),
    },
    {
      colKey: "mode",
      title: t("agentContext.systemMode"),
      cell: ({ row: p }) => <Badge>{modeLabel(p.config?.prompt?.system?.mode ?? "keep")}</Badge>,
    },
    {
      colKey: "systemText",
      title: t("agentContext.systemText"),
      className: "max-w-xs",
      cell: ({ row: p }) => (
        <span className="block truncate" title={p.config?.prompt?.system?.text}>
          {p.config?.prompt?.system?.text || "—"}
        </span>
      ),
    },
    {
      colKey: "suffix",
      title: t("agentContext.userMessageSuffix"),
      className: "max-w-xs",
      cell: ({ row: p }) => (
        <span className="block truncate" title={p.config?.prompt?.user_message_suffix}>
          {p.config?.prompt?.user_message_suffix || "—"}
        </span>
      ),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row: p }) => (
        <div className="flex gap-1">
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(p)}>
            {t("common.edit")}
          </Button>
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(p)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.items ?? [];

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
      ) : rows.length === 0 ? (
        <EmptyState title={t("agentContext.emptyTitle")} description={t("agentContext.emptyHint")} />
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={rows} rowKey="id" />
        </div>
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
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button disabled={save.isPending} onClick={submit} tag="button">
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("agentContext.agent")} hint={t("agentContext.agentHint")}>
          <Input value={form.agent} onChange={(value) => set("agent", value)} />
        </Field>
        <Field label={t("agentContext.systemMode")}>
          <Select
            value={form.mode}
            popupProps={{ destroyOnClose: true }}
            options={AGENT_CONTEXT_SYSTEM_MODES.map((mode) => ({
              value: mode,
              label: t(("agentContext.mode." + mode) as MessageKey),
            }))}
            onChange={(value) => set("mode", String(value) as AgentContextSystemMode)}
          />
        </Field>
        {form.mode === "replace" || form.mode === "clear" ? (
          <p role="note" className="rounded-md bg-amber-50 px-2 py-1 text-xs text-amber-800">
            {t(form.mode === "replace" ? "agentContext.replaceWarning" : "agentContext.clearWarning")}
          </p>
        ) : null}
        <Field label={t("agentContext.systemText")} hint={t("agentContext.systemTextHint")}>
          <div className="[&_textarea]:h-24 [&_textarea]:w-full [&_textarea]:font-mono [&_textarea]:text-xs">
            <Textarea value={form.systemText} onChange={(value) => set("systemText", String(value))} />
          </div>
        </Field>
        <Field label={t("agentContext.userMessageSuffix")}>
          <Input value={form.userMessageSuffix} onChange={(value) => set("userMessageSuffix", value)} />
        </Field>
        <div className="space-y-1">
          <Checkbox
            checked={form.enabled}
            onChange={(checked) => set("enabled", checked)}
            label={t("common.enabled")}
          />
          <p className="text-xs text-slate-500">{t("agentContext.enabledHint")}</p>
        </div>
        <div className="space-y-3 border-t border-line pt-3">
          <p className="text-xs text-slate-500">{t("agentContext.filterHint")}</p>
          <Field label={t("agentContext.toolsDisabled")}>
            <div className="[&_textarea]:h-24 [&_textarea]:w-full [&_textarea]:font-mono [&_textarea]:text-xs">
              <Textarea value={form.toolsDisabled} onChange={(value) => set("toolsDisabled", String(value))} />
            </div>
          </Field>
          <Field label={t("agentContext.mcpDisabledServers")}>
            <div className="[&_textarea]:h-24 [&_textarea]:w-full [&_textarea]:font-mono [&_textarea]:text-xs">
              <Textarea value={form.mcpDisabledServers} onChange={(value) => set("mcpDisabledServers", String(value))} />
            </div>
          </Field>
          <Field label={t("agentContext.skillsDisabled")}>
            <div className="[&_textarea]:h-24 [&_textarea]:w-full [&_textarea]:font-mono [&_textarea]:text-xs">
              <Textarea value={form.skillsDisabled} onChange={(value) => set("skillsDisabled", String(value))} />
            </div>
          </Field>
        </div>
        {error ? <p className="text-sm text-red-600 dark:text-red-400">{error}</p> : null}
      </div>
    </Drawer>
  );
}
