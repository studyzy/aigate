import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router-dom";
import { Button, Checkbox, Input, Select, Table, type TableProps } from "tdesign-react";

import type { ServiceModel, User, UserGroup } from "@/api/types";
import { useMe } from "@/components/MeContext";
import { ModelScopeField } from "@/components/ModelScopeField";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

export function UsersPage() {
  const { t } = useI18n();
  const me = useMe();
  const isAdmin = me?.role === "admin";
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<User | null>(null);
  const [deleting, setDeleting] = useState<User | null>(null);

  const list = useQuery({ queryKey: ["users"], queryFn: () => api<{ users: User[] }>("/admin/users") });
  const groups = useQuery({ queryKey: ["groups"], queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups") });
  const serviceModels = useQuery({
    queryKey: ["service-models"],
    queryFn: () => api<{ service_models: ServiceModel[] }>("/admin/service-models"),
  });
  const models = serviceModels.data?.service_models ?? [];
  const groupName = new Map<number, string>();
  (groups.data?.user_groups ?? []).forEach((g) => groupName.set(g.id, g.name));
  const users = list.data?.users ?? [];
  // 后端对「最后一个启用中的管理员」的删除返回 409，前端同步禁用删除按钮。
  const lastEnabledAdminId =
    users.filter((u) => u.role === "admin" && u.enabled).length === 1
      ? users.find((u) => u.role === "admin" && u.enabled)?.id
      : undefined;

  const remove = useApiMutation([["users"]], (id: number) => api("/admin/users/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });

  const columns: TableProps<User>["columns"] = [
    {
      colKey: "username",
      title: t("user.username"),
      cell: ({ row }) => (
        <Link className="font-medium text-blue-600 dark:text-blue-300 hover:underline" to={"/users/" + row.id}>
          {row.username}
        </Link>
      ),
    },
    { colKey: "display_name", title: t("user.displayName"), cell: ({ row }) => row.display_name || "—" },
    { colKey: "email", title: t("user.email"), cell: ({ row }) => row.email || "—" },
    { colKey: "role", title: t("user.role"), cell: ({ row }) => t(("user.role." + row.role) as "user.role.admin") },
    { colKey: "group", title: t("user.group"), cell: ({ row }) => groupName.get(row.group_id) ?? "—" },
    {
      colKey: "password",
      title: t("user.password"),
      cell: ({ row }) =>
        row.has_password ? (
          <Badge tone="green">{t("user.passwordSet")}</Badge>
        ) : (
          <Badge>{t("user.passwordNotSet")}</Badge>
        ),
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
          <Button theme="default" variant="text" size="small" onClick={() => setEditing(row)}>
            {t("common.edit")}
          </Button>
          {isAdmin ? (
            <Button
              theme="danger"
              variant="text"
              size="small"
              onClick={() => setDeleting(row)}
              disabled={row.id === lastEnabledAdminId}
              tag="button"
              title={row.id === lastEnabledAdminId ? t("user.lastAdminHint") : undefined}
            >
              {t("common.delete")}
            </Button>
          ) : null}
        </div>
      ),
    },
  ];

  const emptyNode = (
    <EmptyState
      title={t("user.emptyTitle")}
      action={isAdmin ? <Button theme="primary" onClick={() => setCreating(true)}>{t("user.new")}</Button> : undefined}
    />
  );

  return (
    <section>
      <PageHeader
        title={t("user.title")}
        actions={isAdmin ? <Button theme="primary" onClick={() => setCreating(true)}>{t("user.new")}</Button> : undefined}
      />
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : users.length === 0 ? (
        emptyNode
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={users} rowKey="id" />
        </div>
      )}

      {creating || editing ? (
        <UserDrawer
          user={editing}
          groups={groups.data?.user_groups ?? []}
          models={models}
          isAdmin={isAdmin}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={t("common.deleteConfirm")}
        description={deleting?.username}
        danger
        busy={remove.isPending}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && remove.mutate(deleting.id)}
      />
    </section>
  );
}

function UserDrawer({
  user,
  groups,
  models,
  isAdmin,
  onClose,
}: {
  user: User | null;
  groups: UserGroup[];
  models: ServiceModel[];
  isAdmin: boolean;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [username, setUsername] = useState(user?.username ?? "");
  const [displayName, setDisplayName] = useState(user?.display_name ?? "");
  const [role, setRole] = useState(user?.role ?? "user");
  const [groupId, setGroupId] = useState(user?.group_id ?? 0);
  const [enabled, setEnabled] = useState(user?.enabled ?? true);
  const [email, setEmail] = useState(user?.email ?? "");
  const [password, setPassword] = useState("");
  const [quota, setQuota] = useState(user?.token_quota_rules ?? "");
  const [rpm, setRpm] = useState(user?.rpm_limit ?? 0);
  const [tpm, setTpm] = useState(user?.tpm_limit ?? 0);
  const [maxParallel, setMaxParallel] = useState(user?.max_parallel_requests ?? 0);
  const [allowedModels, setAllowedModels] = useState<number[]>(user?.allowed_model_ids ?? []);
  const trimmedEmail = email.trim();
  const passwordTooShort = password !== "" && password.length < 8;
  const canSave =
    username.trim() !== "" &&
    !passwordTooShort &&
    (user ? password === "" || trimmedEmail !== "" : trimmedEmail !== "" && password !== "");

  const save = useApiMutation([["users"]], () => {
    const payload: Record<string, unknown> = {
      username,
      display_name: displayName,
      enabled,
      token_quota_rules: quota,
      rpm_limit: rpm,
      tpm_limit: tpm,
      max_parallel_requests: maxParallel,
      allowed_model_ids: allowedModels,
    };
    if (isAdmin) {
      payload.role = role;
      payload.group_id = groupId;
    }
    if (trimmedEmail !== "") payload.email = trimmedEmail;
    if (password !== "") payload.password = password;
    return api<User>(user ? "/admin/users/" + user.id : "/admin/users", {
      method: user ? "PUT" : "POST",
      body: JSON.stringify(payload),
    });
  }, {
    onSuccess: () => onClose(),
  });

  return (
    <Drawer
      open
      title={user ? t("user.edit") : t("user.new")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button theme="primary" onClick={() => save.mutate()} disabled={save.isPending || !canSave} tag="button">
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        <Field label={t("user.username")}>
          <Input value={username} onChange={(value) => setUsername(value)} disabled={!!user} />
        </Field>
        <Field label={t("user.displayName")}>
          <Input value={displayName} onChange={(value) => setDisplayName(value)} />
        </Field>
        <Field label={t("user.email")}>
          <Input autocomplete="email" value={email} onChange={(value) => setEmail(value)} />
        </Field>
        <Field label={t("user.password")} hint={user ? t("user.passwordKeepHint") : t("user.passwordHint")}>
          <Input
            type="password"
            autocomplete="new-password"
            value={password}
            onChange={(value) => setPassword(value)}
          />
        </Field>
        {isAdmin ? (
          <Field label={t("user.role")}>
            <Select
              value={role}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: "user", label: t("user.role.user") },
                { value: "group_admin", label: t("user.role.group_admin") },
                { value: "project_admin", label: t("user.role.project_admin") },
                { value: "admin", label: t("user.role.admin") },
              ]}
              onChange={(value) => setRole(String(value))}
            />
          </Field>
        ) : null}
        {isAdmin ? (
          <Field label={t("user.group")}>
            <Select
              value={groupId}
              popupProps={{ destroyOnClose: true }}
              options={[
                { value: 0, label: t("common.select") },
                ...groups.map((g) => ({ value: g.id, label: g.name })),
              ]}
              onChange={(value) => setGroupId(Number(value))}
            />
          </Field>
        ) : null}
        <Checkbox checked={enabled} label={t("common.enabled")} onChange={(checked) => setEnabled(checked)} />
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("user.quotaRules")}</div>
          <QuotaRuleEditor value={quota} onChange={setQuota} />
        </div>
        <div className="flex items-end gap-3">
          <div className="flex-1">
            <Field label={t("user.rpm")}>
              <Input type="number" value={String(rpm)} onChange={(value) => setRpm(Number(value))} />
            </Field>
          </div>
          <div className="flex-1">
            <Field label={t("user.tpm")}>
              <Input type="number" value={String(tpm)} onChange={(value) => setTpm(Number(value))} />
            </Field>
          </div>
          <div className="flex-1">
            <Field label={t("user.maxParallel")}>
              <Input type="number" value={String(maxParallel)} onChange={(value) => setMaxParallel(Number(value))} />
            </Field>
          </div>
        </div>
        <ModelScopeField value={allowedModels} onChange={setAllowedModels} models={models} />
      </div>
    </Drawer>
  );
}
