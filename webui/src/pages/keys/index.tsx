import { useQueries, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Button, Checkbox, DatePicker, Input, Select, Table, type TableProps } from "tdesign-react";

import type {
  AgentResponse,
  ApiKey,
  KeyAgentGrant,
  KeyInput,
  KeyMCPServerGrant,
  KeyServiceModelBinding,
  MCPServer,
  MCPTool,
  Project,
  ServiceModel,
  User,
  UserGroup,
} from "@/api/types";
import { useMe } from "@/components/MeContext";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { TokenDialog } from "@/components/TokenDialog";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

export function KeysPage() {
  const { t } = useI18n();
  const me = useMe();
  const isAdmin = me?.role === "admin";
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<ApiKey | null>(null);
  const [deleting, setDeleting] = useState<ApiKey | null>(null);
  const [rotating, setRotating] = useState<ApiKey | null>(null);
  const [viewingBindings, setViewingBindings] = useState<ApiKey | null>(null);
  const [plainToken, setPlainToken] = useState("");

  const list = useQuery({ queryKey: ["keys"], queryFn: () => api<{ keys: ApiKey[] }>("/admin/keys") });
  const users = useQuery({ queryKey: ["users"], queryFn: () => api<{ users: User[] }>("/admin/users") });
  const projects = useQuery({ queryKey: ["projects"], queryFn: () => api<{ projects: Project[] }>("/admin/projects") });
  const groups = useQuery({ queryKey: ["groups"], queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups") });

  const remove = useApiMutation([["keys"]], (id: number) => api("/admin/keys/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });
  const rotate = useApiMutation([["keys"]], (id: number) =>
    api<ApiKey>("/admin/keys/" + id + "/rotate", { method: "POST" }), {
    onSuccess: (data) => {
      setRotating(null);
      if (data.token) setPlainToken(data.token);
    },
  });

  const userName = new Map<number, string>();
  (users.data?.users ?? []).forEach((u) => userName.set(u.id, u.username));
  (projects.data?.projects ?? []).forEach((p) => userName.set(p.id, `${p.name} (${t("project.tag")})`));
  const groupName = new Map<number, string>();
  (groups.data?.user_groups ?? []).forEach((g) => groupName.set(g.id, g.name));

  const columns: TableProps<ApiKey>["columns"] = [
    {
      colKey: "name",
      title: t("key.name"),
      cell: ({ row }) => (
        <Link className="font-medium text-blue-600 dark:text-blue-300 hover:underline" to={"/keys/" + row.id}>
          {row.name}
        </Link>
      ),
    },
    {
      colKey: "prefix",
      title: t("key.prefix"),
      cell: ({ row }) => <span className="font-mono text-xs">{row.proxy_token_prefix}…</span>,
    },
    { colKey: "user", title: t("key.user"), cell: ({ row }) => userName.get(row.user_id) ?? "#" + row.user_id },
    { colKey: "group", title: t("key.group"), cell: ({ row }) => groupName.get(row.group_id) ?? "—" },
    {
      colKey: "models",
      title: t("key.bindings"),
      cell: ({ row }) => <KeyBindingsCell bindings={row.bindings} onOpen={() => setViewingBindings(row)} />,
    },
    {
      colKey: "status",
      title: t("common.enabled"),
      cell: ({ row }) =>
        row.enabled ? <Badge tone="green">{t("common.enabled")}</Badge> : <Badge>{t("common.disabled")}</Badge>,
    },
    {
      colKey: "expires",
      title: t("key.expiresAt"),
      cell: ({ row }) => (row.expires_at ? formatDateTime(row.expires_at) : t("common.never")),
    },
    {
      colKey: "actions",
      title: t("common.actions"),
      cell: ({ row }) => (
        <div className="flex gap-1">
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>
            {t("common.edit")}
          </Button>
          <Button theme="default" variant="text" size="small" onClick={() => setRotating(row)}>
            {t("key.rotate")}
          </Button>
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(row)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.keys ?? [];
  const emptyNode = (
    <EmptyState
      title={t("key.emptyTitle")}
      description={t("key.emptyHint")}
      action={<Button theme="primary" onClick={() => setCreating(true)}>{t("key.new")}</Button>}
    />
  );

  return (
    <section>
      <PageHeader
        title={t("key.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("key.new")}</Button>}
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
        <KeyDrawer
          apiKey={editing}
          users={users.data?.users ?? []}
          projects={projects.data?.projects ?? []}
          groups={groups.data?.user_groups ?? []}
          isAdmin={isAdmin}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
          onCreated={setPlainToken}
        />
      ) : null}

      {plainToken ? <TokenDialog token={plainToken} onClose={() => setPlainToken("")} /> : null}

      {viewingBindings ? (
        <Drawer open title={t("key.bindings")} onClose={() => setViewingBindings(null)}>
          <p className="mb-2 text-sm text-slate-600">
            <span className="font-medium text-slate-800">{viewingBindings.name}</span>
            {" · "}
            {t("key.bindingsCount", { count: viewingBindings.bindings.length })}
          </p>
          <ul className="space-y-1 text-sm">
            {viewingBindings.bindings.map((binding) => (
              <li key={binding.service_model_id}>{bindingName(binding, t)}</li>
            ))}
          </ul>
        </Drawer>
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("common.deleteConfirm")}
        description={deleting?.name}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
      <ConfirmDialog
        open={rotating !== null}
        title={t("key.rotateConfirm")}
        description={rotating?.name}
        confirmLabel={t("key.rotate")}
        busy={rotate.isPending}
        onCancel={() => setRotating(null)}
        onConfirm={() => rotating && rotate.mutate(rotating.id)}
      />
    </section>
  );
}

type Translate = ReturnType<typeof useI18n>["t"];

function bindingName(binding: KeyServiceModelBinding, t: Translate): string {
  return binding.service_model_id === 0 ? t("key.allModels") : binding.name;
}

/** KeyBindingsCell 把多个绑定折叠成数量，点击后在抽屉中展示全部名称。 */
function KeyBindingsCell({
  bindings,
  onOpen,
}: {
  bindings: KeyServiceModelBinding[];
  onOpen: () => void;
}) {
  const { t } = useI18n();
  if (bindings.length === 0) return <>—</>;
  if (bindings.length === 1) return <>{bindingName(bindings[0], t)}</>;
  return (
    <Button theme="default" variant="text" size="small" aria-haspopup="dialog" onClick={onOpen}>
      {t("key.bindingsCount", { count: bindings.length })}
    </Button>
  );
}

// 按模型限流的编辑行：name 是下游模型名，两个上限用数字承接，保存时合并成完整 map。
type ModelLimitRow = { name: string; rpm: number; tpm: number };

/** rowsFromLimits 把回显的两张 map 合成行：任一指标非零的模型都要出现，避免编辑时丢配置。 */
function rowsFromLimits(rpm: Record<string, number>, tpm: Record<string, number>): ModelLimitRow[] {
  return [...new Set([...Object.keys(rpm), ...Object.keys(tpm)])].map((name) => ({
    name,
    rpm: rpm[name] ?? 0,
    tpm: tpm[name] ?? 0,
  }));
}

/** toLimit 把输入收敛成非负整数：服务端拒绝负值与小数。 */
function toLimit(value: number): number {
  return Number.isFinite(value) ? Math.max(0, Math.trunc(value)) : 0;
}

/** limitsFromRows 把行还原成两张完整 map：空模型名与两值皆 0 的行不提交。 */
function limitsFromRows(rows: ModelLimitRow[]) {
  const model_rpm_limit: Record<string, number> = {};
  const model_tpm_limit: Record<string, number> = {};
  for (const row of rows) {
    if (!row.name) continue;
    const rpm = toLimit(row.rpm);
    const tpm = toLimit(row.tpm);
    if (rpm > 0) model_rpm_limit[row.name] = rpm;
    if (tpm > 0) model_tpm_limit[row.name] = tpm;
  }
  return { model_rpm_limit, model_tpm_limit };
}

function KeyDrawer({
  apiKey,
  users,
  projects,
  groups,
  isAdmin,
  onClose,
  onCreated,
}: {
  apiKey: ApiKey | null;
  users: User[];
  projects: Project[];
  groups: UserGroup[];
  isAdmin: boolean;
  onClose: () => void;
  onCreated: (token: string) => void;
}) {
  const { t } = useI18n();
  // 密钥只绑定下游模型（可见性），与上游无关。
  const serviceModels = useQuery({
    queryKey: ["service-models"],
    queryFn: () => api<{ service_models: ServiceModel[] }>("/admin/service-models"),
  });
  const [form, setForm] = useState<KeyInput>({
    name: apiKey?.name ?? "",
    user_id: apiKey?.user_id ?? 0,
    group_id: apiKey?.group_id ?? 0,
    max_tokens: apiKey?.max_tokens ?? 0,
    token_quota_rules: apiKey?.token_quota_rules ?? "",
    rpm_limit: apiKey?.rpm_limit ?? 0,
    tpm_limit: apiKey?.tpm_limit ?? 0,
    model_rpm_limit: { ...(apiKey?.model_rpm_limit ?? {}) },
    model_tpm_limit: { ...(apiKey?.model_tpm_limit ?? {}) },
    expires_at: apiKey?.expires_at ?? null,
    bindings: (apiKey?.bindings ?? []).map((b: KeyServiceModelBinding) => ({ service_model_id: b.service_model_id })),
    mcp_servers: (apiKey?.mcp_servers ?? []).map((g) => ({ server_id: g.server_id, allowed_tools: [...g.allowed_tools] })),
    agents: (apiKey?.agents ?? []).map((g) => ({ agent_id: g.agent_id })),
  });
  // 编辑行从回显值初始化；保存时按行重建完整 map（PUT 语义为按指标整体替换）。
  const [modelRows, setModelRows] = useState<ModelLimitRow[]>(() =>
    rowsFromLimits(form.model_rpm_limit ?? {}, form.model_tpm_limit ?? {}));

  const save = useApiMutation([["keys"], ["usage-summary"]], () => {
    const payload = {
      ...form,
      expires_at: form.expires_at ? new Date(form.expires_at).toISOString() : null,
      bindings: form.bindings,
      rpm_limit: toLimit(form.rpm_limit),
      tpm_limit: toLimit(form.tpm_limit),
      ...limitsFromRows(modelRows),
    };
    // mcp_servers 是全量替换且只在编辑态接受：只提交 server_id 与 allowed_tools。
    if (apiKey && isAdmin) {
      payload.mcp_servers = (form.mcp_servers ?? []).map((g) => ({
        server_id: g.server_id,
        allowed_tools: g.allowed_tools,
      }));
      payload.agents = (form.agents ?? []).map((g) => ({ agent_id: g.agent_id }));
    } else {
      delete payload.mcp_servers;
      delete payload.agents;
    }
    return api<ApiKey>(apiKey ? "/admin/keys/" + apiKey.id : "/admin/keys", {
      method: apiKey ? "PUT" : "POST",
      body: JSON.stringify(payload),
    });
  }, {
    onSuccess: (data: ApiKey) => {
      onClose();
      if (!apiKey && data.token) onCreated(data.token);
    },
  });

  const set = <K extends keyof KeyInput>(key: K, value: KeyInput[K]) => setForm((f) => ({ ...f, [key]: value }));
  const selectOwner = (value: number) => {
    const project = projects.find((p) => p.id === value);
    setForm((f) => ({ ...f, user_id: value, group_id: project ? project.group_id : f.group_id }));
  };
  // service_model_id=0 是通配项，与正 ID 互斥：勾选它清空其余，勾选其余时移除它。
  const toggleBinding = (id: number) =>
    setForm((f) => {
      if (id === 0) {
        const all = f.bindings.some((b) => b.service_model_id === 0);
        return { ...f, bindings: all ? [] : [{ service_model_id: 0 }] };
      }
      const bindings = f.bindings.filter((b) => b.service_model_id > 0);
      return {
        ...f,
        bindings: bindings.some((b) => b.service_model_id === id)
          ? bindings.filter((b) => b.service_model_id !== id)
          : [...bindings, { service_model_id: id }],
      };
    });
  const setModelRow = (index: number, patch: Partial<ModelLimitRow>) =>
    setModelRows((rows) => rows.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  const allModels = form.bindings.some((b) => b.service_model_id === 0);

  return (
    <Drawer
      open
      title={apiKey ? t("key.edit") : t("key.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            tag="button"
            onClick={() => save.mutate()}
            disabled={save.isPending || form.name.trim() === ""}
          >
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("key.name")}>
          <Input value={form.name} onChange={(value) => set("name", value)} />
        </Field>
        <Field label={t("key.user")}>
          <Select
            value={form.user_id}
            popupProps={{ destroyOnClose: true }}
            options={[
              { value: 0, label: t("common.select") },
              ...(isAdmin ? users.map((u) => ({ value: u.id, label: u.username })) : []),
              ...projects.map((p) => ({ value: p.id, label: p.name + " (" + t("project.tag") + ")" })),
            ]}
            onChange={(value) => selectOwner(Number(value))}
          />
        </Field>
        {isAdmin ? (
          <Field label={t("key.group")}>
            <Select
              value={form.group_id}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: 0, label: t("common.select") },
                ...groups.map((g) => ({ value: g.id, label: g.name })),
              ]}
              onChange={(value) => set("group_id", Number(value))}
            />
          </Field>
        ) : null}
        <Field label={t("key.maxTokens")}>
          <Input
            type="number"
            value={String(form.max_tokens)}
            onChange={(value) => set("max_tokens", Number(value))}
          />
        </Field>
        <div className="flex items-end gap-3">
          <div className="flex-1">
            <Field label={t("key.rpm")} hint={t("model.rpmHint")}>
              <Input
                type="number"
                value={String(form.rpm_limit)}
                onChange={(value) => set("rpm_limit", Number(value))}
              />
            </Field>
          </div>
          <div className="flex-1">
            <Field label={t("key.tpm")}>
              <Input
                type="number"
                value={String(form.tpm_limit)}
                onChange={(value) => set("tpm_limit", Number(value))}
              />
            </Field>
          </div>
        </div>
        <Field label={t("key.expiresAt")} hint={t("common.never")}>
          <DatePicker
            mode="date"
            allowInput
            needConfirm={false}
            clearable
            format="YYYY-MM-DD"
            value={toPickerText("date", form.expires_at)}
            onChange={(value) => {
              const date = fromPickerValue("date", value);
              set("expires_at", date ? date + "T00:00:00Z" : null);
            }}
          />
        </Field>
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("key.quota")}</div>
          <QuotaRuleEditor value={form.token_quota_rules ?? ""} onChange={(next) => set("token_quota_rules", next)} />
        </div>
        <div className="space-y-2">
          <div className="text-sm font-medium text-slate-700">{t("key.bindings")}</div>
          <div data-testid="binding-all-models" className="flex items-center gap-2 text-sm">
            <Checkbox
              checked={allModels}
              onChange={() => toggleBinding(0)}
              label={t("key.allModels")}
            />
            <span className="text-xs text-slate-500">{t("key.allModelsHint")}</span>
          </div>
          <div className="space-y-1">
            {(serviceModels.data?.service_models ?? []).map((m) => (
              <div
                key={m.id}
                data-testid={"binding-model-" + m.id}
                className="flex items-center gap-2 text-sm"
              >
                <Checkbox
                  checked={form.bindings.some((b) => b.service_model_id === m.id)}
                  disabled={allModels}
                  onChange={() => toggleBinding(m.id)}
                  label={m.name}
                />
                {m.enabled === false ? <span className="text-xs text-slate-500">{t("common.disabled")}</span> : null}
              </div>
            ))}
          </div>
        </div>
        <div className="space-y-2">
          <div className="text-sm font-medium text-slate-700">{t("key.modelRateLimits")}</div>
          {modelRows.map((row, index) => (
            <div key={index} className="grid grid-cols-[1.6fr_1fr_1fr_auto] gap-2">
              <div data-testid={"model-limit-name-" + index}>
                <Select
                  value={row.name}
                  popupProps={{ destroyOnClose: true }}
                  options={[
                    { value: "", label: t("key.selectModel") },
                    ...(serviceModels.data?.service_models ?? []).map((m) => ({ value: m.name, label: m.name })),
                  ]}
                  onChange={(value) => setModelRow(index, { name: String(value ?? "") })}
                />
              </div>
              <div data-testid={"model-limit-rpm-" + index}>
                <Input
                  type="number"
                  value={String(row.rpm)}
                  placeholder={t("key.rpm")}
                  onChange={(value) => setModelRow(index, { rpm: Number(value) })}
                />
              </div>
              <div data-testid={"model-limit-tpm-" + index}>
                <Input
                  type="number"
                  value={String(row.tpm)}
                  placeholder={t("key.tpm")}
                  onChange={(value) => setModelRow(index, { tpm: Number(value) })}
                />
              </div>
              <Button
                theme="danger"
                variant="text"
                size="small"
                onClick={() => setModelRows((rows) => rows.filter((_, i) => i !== index))}
              >
                ×
              </Button>
            </div>
          ))}
          <Button
            theme="default"
            variant="outline"
            onClick={() => setModelRows((rows) => [...rows, { name: "", rpm: 0, tpm: 0 }])}
          >
            {t("key.addModelLimit")}
          </Button>
        </div>
        {apiKey && isAdmin ? (
          <>
            <MCPGrantEditor
              value={form.mcp_servers ?? []}
              onChange={(next) => set("mcp_servers", next)}
            />
            <AgentGrantEditor
              value={form.agents ?? []}
              onChange={(next) => set("agents", next)}
            />
          </>
        ) : null}
      </div>
    </Drawer>
  );
}

// 与服务端目录缓存 TTL 一致，避免展开授权时反复触发上游 tools/list。
const TOOL_CATALOG_STALE_MS = 60_000;

/** MCPGrantEditor 选服务器并逐台勾选工具；空 allowed_tools 表示该服务器全部工具。 */
function MCPGrantEditor({ value, onChange }: { value: KeyMCPServerGrant[]; onChange: (next: KeyMCPServerGrant[]) => void }) {
  const { t } = useI18n();
  const servers = useQuery({
    queryKey: ["mcp-servers"],
    queryFn: () => api<{ mcp_servers: MCPServer[] }>("/admin/mcp/servers"),
  });
  const catalogs = useQueries({
    queries: value.map((grant) => ({
      queryKey: ["mcp-tools", grant.server_id],
      queryFn: () => api<{ tools: MCPTool[] }>("/admin/mcp/servers/" + grant.server_id + "/tools"),
      staleTime: TOOL_CATALOG_STALE_MS,
      retry: false,
    })),
  });

  const toggleServer = (id: number) =>
    onChange(
      value.some((g) => g.server_id === id)
        ? value.filter((g) => g.server_id !== id)
        : [...value, { server_id: id, allowed_tools: [] }],
    );
  const toggleTool = (id: number, name: string) => {
    const grant = value.find((g) => g.server_id === id);
    if (!grant) return;
    const allowed = grant.allowed_tools.includes(name)
      ? grant.allowed_tools.filter((v) => v !== name)
      : [...grant.allowed_tools, name];
    // 空 allowed_tools 表示「该服务器全部工具」：取消最后一个工具时整台授权一起取消，
    // 否则此处静默把「不允许任何工具」升级成通配授权。
    if (allowed.length === 0) {
      onChange(value.filter((g) => g.server_id !== id));
      return;
    }
    onChange(value.map((g) => (g.server_id === id ? { ...g, allowed_tools: allowed } : g)));
  };

  /** 显式切换通配状态：关闭时把当前目录的全部工具写成名单，权限不变但状态可区分。 */
  const toggleAllowAll = (id: number, names: string[]) =>
    onChange(
      value.map((g) =>
        g.server_id === id
          ? { ...g, allowed_tools: g.allowed_tools.length === 0 ? names : [] }
          : g,
      ),
    );

  return (
    <div className="space-y-2">
      <div className="text-sm font-medium text-slate-700">{t("key.mcpServers")}</div>
      {servers.isError ? <p className="text-xs text-red-600 dark:text-red-400">{t("key.mcpToolsFailed")}</p> : null}
      {servers.isSuccess && (servers.data?.mcp_servers ?? []).length === 0 ? (
        <p className="text-xs text-slate-500">{t("key.mcpNoServers")}</p>
      ) : null}
      {(servers.data?.mcp_servers ?? []).map((srv) => {
        const index = value.findIndex((g) => g.server_id === srv.id);
        const grant = value[index];
        const catalog = catalogs[index];
        const tools = (catalog?.data?.tools ?? []).filter((tool) => tool.allowed);
        return (
          <div key={srv.id} className="rounded-md border border-line p-2">
            <div className="flex items-center gap-2 text-sm">
              <Checkbox
                checked={grant !== undefined}
                onChange={() => toggleServer(srv.id)}
                label={srv.name}
              />
              <span className="font-mono text-xs text-slate-500">{srv.prefix}</span>
            </div>
            {grant ? (
              <div className="mt-2 pl-6">
                <div
                  data-testid={"mcp-allow-all-" + srv.id}
                  className="mb-1 flex items-center gap-2 text-xs text-slate-500"
                >
                  <Checkbox
                    checked={grant.allowed_tools.length === 0}
                    disabled={tools.length === 0}
                    onChange={() => toggleAllowAll(srv.id, tools.map((tool) => tool.name))}
                    label={t("key.mcpToolsHint")}
                  />
                </div>
                {catalog?.isError ? <p className="text-xs text-red-600 dark:text-red-400">{t("key.mcpToolsFailed")}</p> : null}
                {catalog?.isLoading ? <p className="text-xs text-slate-500">{t("key.mcpToolsLoading")}</p> : null}
                {catalog?.isSuccess && tools.length === 0 ? (
                  <p className="text-xs text-slate-500">{t("mcp.noTools")}</p>
                ) : null}
                <div className="space-y-1">
                  {tools.map((tool) => (
                    <div key={tool.name} className="flex items-center gap-2 text-sm" title={tool.description}>
                      <Checkbox
                        checked={grant.allowed_tools.includes(tool.name)}
                        onChange={() => toggleTool(srv.id, tool.name)}
                        label={tool.name}
                      />
                    </div>
                  ))}
                </div>
              </div>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}

/** AgentGrantEditor 勾选密钥可见的 Agent；PUT 时整体替换授权。 */
function AgentGrantEditor({ value, onChange }: { value: KeyAgentGrant[]; onChange: (next: KeyAgentGrant[]) => void }) {
  const { t } = useI18n();
  const agents = useQuery({
    queryKey: ["agents"],
    queryFn: () => api<{ agents: AgentResponse[] }>("/admin/agents"),
  });

  const toggle = (id: number) =>
    onChange(
      value.some((g) => g.agent_id === id)
        ? value.filter((g) => g.agent_id !== id)
        : [...value, { agent_id: id }],
    );

  return (
    <div className="space-y-2">
      <div className="text-sm font-medium text-slate-700">{t("key.agents")}</div>
      {agents.isError ? <p className="text-xs text-red-600 dark:text-red-400">{t("key.agentGrantsFailed")}</p> : null}
      {agents.isSuccess && (agents.data?.agents ?? []).length === 0 ? (
        <p className="text-xs text-slate-500">{t("key.noAgents")}</p>
      ) : null}
      {(agents.data?.agents ?? []).map((agent) => (
        <div key={agent.id} className="flex items-center gap-2 text-sm">
          <Checkbox
            checked={value.some((g) => g.agent_id === agent.id)}
            onChange={() => toggle(agent.id)}
            label={agent.name}
          />
          {agent.enabled === false ? <span className="text-xs text-slate-500">{t("common.disabled")}</span> : null}
        </div>
      ))}
    </div>
  );
}
