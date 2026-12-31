import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Button, Checkbox, Input, Select, Table, type TableProps } from "tdesign-react";

import type {
  ApiKey,
  GroupAdmin,
  Project,
  ProjectInput,
  ServiceModel,
  Settings,
  User,
  UserGroup,
} from "@/api/types";
import { ModelScopeField } from "@/components/ModelScopeField";
import { useMe } from "@/components/MeContext";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { useOptionalAuth } from "@/lib/auth";

/** parseNullableNumber 把覆盖输入转成请求值：空串表示继承（null），否则取数值。 */
function parseNullableNumber(value: string): number | null {
  if (value.trim() === "") return null;
  const parsed = Number(value);
  return Number.isFinite(parsed) ? parsed : null;
}

export function ProjectsPage() {
  const { t } = useI18n();
  const me = useMe();
  const auth = useOptionalAuth();
  const isAdmin = me?.role === "admin";
  // 成本告警覆盖仅管理员可改；角色未知（如脱离 Provider 的组件测试）时仍渲染。
  const authRole = auth?.role ?? me?.role;
  const canEditCostOverride = authRole === undefined || authRole === "admin";
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Project | null>(null);
  const [adminsFor, setAdminsFor] = useState<Project | null>(null);
  const [deleting, setDeleting] = useState<Project | null>(null);

  const list = useQuery({ queryKey: ["projects"], queryFn: () => api<{ projects: Project[] }>("/admin/projects") });
  const groups = useQuery({ queryKey: ["groups"], queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups") });
  const keys = useQuery({ queryKey: ["keys"], queryFn: () => api<{ keys: ApiKey[] }>("/admin/keys") });
  const serviceModels = useQuery({
    queryKey: ["service-models"],
    queryFn: () => api<{ service_models: ServiceModel[] }>("/admin/service-models"),
  });
  const users = useQuery({
    queryKey: ["users"],
    queryFn: () => api<{ users: User[] }>("/admin/users"),
    enabled: isAdmin,
  });
  const models = serviceModels.data?.service_models ?? [];
  // 删除项目会级联删除其 Key，故同时失效 ["keys"]。
  const remove = useApiMutation([["projects"], ["keys"]], (id: number) => api("/admin/projects/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });

  const groupName = new Map<number, string>();
  (groups.data?.user_groups ?? []).forEach((g) => groupName.set(g.id, g.name));
  const keyCount = new Map<number, number>();
  (keys.data?.keys ?? []).forEach((k) => keyCount.set(k.user_id, (keyCount.get(k.user_id) ?? 0) + 1));

  const columns: TableProps<Project>["columns"] = [
    {
      colKey: "name",
      title: t("project.name"),
      cell: ({ row }) => (
        <Link className="font-medium text-blue-600 dark:text-blue-300 hover:underline" to={"/projects/" + row.id}>
          {row.name}
        </Link>
      ),
    },
    { colKey: "group", title: t("project.group"), cell: ({ row }) => groupName.get(row.group_id) ?? "—" },
    { colKey: "quota", title: t("key.quota"), cell: ({ row }) => row.token_quota_rules || "—" },
    { colKey: "rpm", title: t("key.rpm"), cell: ({ row }) => row.rpm_limit },
    { colKey: "tpm", title: t("key.tpm"), cell: ({ row }) => row.tpm_limit },
    { colKey: "maxParallel", title: t("project.maxParallel"), cell: ({ row }) => row.max_parallel_requests },
    { colKey: "keys", title: t("project.keys"), cell: ({ row }) => keyCount.get(row.id) ?? 0 },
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
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>
            {t("common.edit")}
          </Button>
          {isAdmin ? (
            <Button theme="default" variant="text" size="small" onClick={() => setAdminsFor(row)}>
              {t("project.adminsButton")}
            </Button>
          ) : null}
          <Button theme="danger" variant="text" size="small" onClick={() => setDeleting(row)}>
            {t("common.delete")}
          </Button>
        </div>
      ),
    },
  ];

  const rows = list.data?.projects ?? [];
  const emptyNode = (
    <EmptyState
      title={t("project.emptyTitle")}
      action={<Button theme="primary" onClick={() => setCreating(true)}>{t("project.new")}</Button>}
    />
  );

  return (
    <section>
      <PageHeader
        title={t("project.title")}
        actions={<Button theme="primary" onClick={() => setCreating(true)}>{t("project.new")}</Button>}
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
        <ProjectDrawer
          project={editing}
          groups={groups.data?.user_groups ?? []}
          models={models}
          canEditCostOverride={canEditCostOverride}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      {adminsFor ? (
        <ProjectAdminsDialog
          project={adminsFor}
          users={users.data?.users ?? []}
          onClose={() => setAdminsFor(null)}
        />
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
    </section>
  );
}

function ProjectAdminsDialog({
  project,
  users,
  onClose,
}: {
  project: Project;
  users: User[];
  onClose: () => void;
}) {
  const { t } = useI18n();
  const admins = useQuery({
    queryKey: ["project-admins", project.id],
    queryFn: () => api<{ admins: GroupAdmin[] }>("/admin/projects/" + project.id + "/admins"),
  });
  const [selection, setSelection] = useState<number[] | null>(null);
  const boundAdmins = admins.data?.admins ?? [];
  // 候选（当前角色为 project_admin）+ 已绑定但角色已变更的账号：
  // 后者仍渲染为可取消勾选的行并显示当前角色，否则其 id 会留在 selected 中却没有复选框可移除，
  // 导致 PUT 始终被后端（要求 role=project_admin）拒绝。
  const candidates: GroupAdmin[] = users
    .filter((u) => u.role === "project_admin")
    .map((u) => ({ id: u.id, username: u.username, role: u.role }));
  const rows = [...candidates, ...boundAdmins.filter((a) => !candidates.some((u) => u.id === a.id))];
  const selected = selection ?? boundAdmins.map((a) => a.id);
  const toggle = (id: number) =>
    setSelection(selected.includes(id) ? selected.filter((value) => value !== id) : [...selected, id]);
  const save = useApiMutation(
    [["project-admins", project.id]],
    () =>
      api("/admin/projects/" + project.id + "/admins", {
        method: "PUT",
        body: JSON.stringify({ user_ids: selected }),
      }),
    { onSuccess: onClose },
  );

  return (
    <Drawer
      open
      title={t("project.adminsTitle") + " · " + project.name}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            onClick={() => save.mutate()}
            disabled={admins.isLoading || admins.isError || save.isPending}
            tag="button"
          >
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <p className="text-xs text-slate-500">{t("project.adminsHint")}</p>
        {admins.isLoading ? (
          <Spinner label={t("common.loading")} />
        ) : admins.isError ? (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {admins.error.message}
          </p>
        ) : rows.length === 0 ? (
          <p className="text-xs text-slate-500">{t("project.adminsEmpty")}</p>
        ) : (
          rows.map((u) => (
            <div key={u.id} className="flex items-center gap-2 text-sm">
              <Checkbox checked={selected.includes(u.id)} onChange={() => toggle(u.id)} label={u.username} />
              {u.role !== "project_admin" ? <Badge>{u.role}</Badge> : null}
            </div>
          ))
        )}
      </div>
    </Drawer>
  );
}

function ProjectDrawer({
  project,
  groups,
  models,
  canEditCostOverride,
  onClose,
}: {
  project: Project | null;
  groups: UserGroup[];
  models: ServiceModel[];
  canEditCostOverride: boolean;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [form, setForm] = useState<ProjectInput>({
    name: project?.name ?? "",
    group_id: project?.group_id ?? 0,
    enabled: project?.enabled ?? true,
    token_quota_rules: project?.token_quota_rules ?? "",
    rpm_limit: project?.rpm_limit ?? 0,
    tpm_limit: project?.tpm_limit ?? 0,
    max_parallel_requests: project?.max_parallel_requests ?? 0,
    allowed_model_ids: project?.allowed_model_ids ?? [],
  });
  const [costMultiplier, setCostMultiplier] = useState(
    project?.cost_spike_multiplier == null ? "" : String(project.cost_spike_multiplier),
  );
  const [costMinAmount, setCostMinAmount] = useState(
    project?.cost_spike_min_amount == null ? "" : String(project.cost_spike_min_amount),
  );
  // 覆盖字段只在编辑且可改时展示，故仅此时读取全站设置供空白继承提示使用。
  const showCostOverride = project !== null && canEditCostOverride;
  const settings = useQuery({
    queryKey: ["settings"],
    queryFn: () => api<Settings>("/admin/settings"),
    enabled: showCostOverride,
  });

  const save = useApiMutation([["projects"]], () => {
    // 请求体不带 id / 时间戳；覆盖字段仅编辑且可改时附带，空输入映射为 null（继承）。
    const payload: ProjectInput = {
      name: form.name,
      group_id: form.group_id,
      enabled: form.enabled,
      token_quota_rules: form.token_quota_rules,
      rpm_limit: form.rpm_limit,
      tpm_limit: form.tpm_limit,
      max_parallel_requests: form.max_parallel_requests,
      allowed_model_ids: form.allowed_model_ids,
    };
    if (project && canEditCostOverride) {
      payload.cost_spike_multiplier = parseNullableNumber(costMultiplier);
      payload.cost_spike_min_amount = parseNullableNumber(costMinAmount);
    }
    return api<Project>(project ? "/admin/projects/" + project.id : "/admin/projects", {
      method: project ? "PUT" : "POST",
      body: JSON.stringify(payload),
    });
  }, { onSuccess: onClose });

  const set = <K extends keyof ProjectInput>(key: K, value: ProjectInput[K]) =>
    setForm((f) => ({ ...f, [key]: value }));

  return (
    <Drawer
      open
      title={project ? t("project.edit") : t("project.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            onClick={() => save.mutate()}
            disabled={save.isPending || form.name.trim() === ""}
            tag="button"
          >
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("project.name")}>
          <Input value={form.name} onChange={(value) => set("name", value)} />
        </Field>
        <Field label={t("project.group")}>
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
        <Checkbox
          checked={form.enabled}
          label={t("common.enabled")}
          onChange={(checked) => set("enabled", checked)}
        />
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("key.quota")}</div>
          <QuotaRuleEditor value={form.token_quota_rules} onChange={(next) => set("token_quota_rules", next)} />
        </div>
        <div className="flex items-end gap-3">
          <div className="flex-1">
            <Field label={t("key.rpm")}>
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
          <div className="flex-1">
            <Field label={t("project.maxParallel")}>
              <Input
                type="number"
                value={String(form.max_parallel_requests)}
                onChange={(value) => set("max_parallel_requests", Number(value))}
              />
            </Field>
          </div>
        </div>
        <ModelScopeField value={form.allowed_model_ids} onChange={(next) => set("allowed_model_ids", next)} models={models} />
        {showCostOverride ? (
          <div>
            <div className="mb-1 text-sm font-medium text-slate-700">{t("settings.costAlert")}</div>
            <p className="mb-2 text-xs text-slate-500">{t("finops.overrideHint")}</p>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field
                label={t("finops.overrideMultiplier")}
                hint={
                  costMultiplier.trim() === "" && settings.data
                    ? t("finops.inheritGlobalMultiplier", { value: settings.data.cost_spike_multiplier })
                    : undefined
                }
              >
                <div data-testid="project-cost-spike-multiplier">
                  <Input type="number" value={costMultiplier} onChange={(value) => setCostMultiplier(value)} />
                </div>
              </Field>
              <Field
                label={t("finops.overrideMinAmount")}
                hint={
                  costMinAmount.trim() === "" && settings.data
                    ? t("finops.inheritGlobalMinAmount", { value: settings.data.cost_spike_min_amount })
                    : undefined
                }
              >
                <div data-testid="project-cost-spike-min-amount">
                  <Input type="number" value={costMinAmount} onChange={(value) => setCostMinAmount(value)} />
                </div>
              </Field>
            </div>
          </div>
        ) : null}
      </div>
    </Drawer>
  );
}
