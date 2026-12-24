import { useQuery } from "@tanstack/react-query";
import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";

import type { GroupTreeResponse, GroupUsageMetrics, Project, User, UserGroup } from "@/api/types";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { ConfirmDialog, Drawer } from "@/components/ui/Overlay";
import { QueryError } from "@/components/ui/QueryError";
import { Button, EmptyState, Field, Input, PageHeader, Select, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { formatNanosCompact, formatNumber, todayISO } from "@/lib/format";

type GroupNode = {
  group: UserGroup;
  depth: number;
  children: GroupNode[];
};

/** buildGroupTree 按 parent_group_id 建树；悬空父分组兜底为根，纯环路每节点只渲染一次。 */
function buildGroupTree(groups: UserGroup[]): GroupNode[] {
  const byId = new Map<number, UserGroup>();
  for (const g of groups) {
    if (!byId.has(g.id)) byId.set(g.id, g);
  }
  const childrenOf = new Map<number, UserGroup[]>();
  const roots: UserGroup[] = [];
  for (const g of byId.values()) {
    const parentId = g.parent_group_id;
    if (parentId && parentId !== g.id && byId.has(parentId)) {
      const siblings = childrenOf.get(parentId) ?? [];
      siblings.push(g);
      childrenOf.set(parentId, siblings);
    } else {
      roots.push(g);
    }
  }
  const emitted = new Set<number>();
  const walk = (g: UserGroup, depth: number): GroupNode => {
    emitted.add(g.id);
    const children: GroupNode[] = [];
    for (const child of childrenOf.get(g.id) ?? []) {
      if (!emitted.has(child.id)) children.push(walk(child, depth + 1));
    }
    return { group: g, depth, children };
  };
  const result: GroupNode[] = [];
  for (const root of roots) {
    if (!emitted.has(root.id)) result.push(walk(root, 0));
  }
  for (const g of byId.values()) {
    if (!emitted.has(g.id)) result.push(walk(g, 0));
  }
  return result;
}

/** excludedGroupIds 返回自身及其全部后代，用作编辑时的父分组禁选项。 */
function excludedGroupIds(groups: UserGroup[], selfId: number): Set<number> {
  const blocked = new Set<number>([selfId]);
  let grew = true;
  while (grew) {
    grew = false;
    for (const g of groups) {
      if (!blocked.has(g.id) && blocked.has(g.parent_group_id)) {
        blocked.add(g.id);
        grew = true;
      }
    }
  }
  return blocked;
}

export function GroupsPage() {
  const { t } = useI18n();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<UserGroup | null>(null);
  const [deleting, setDeleting] = useState<UserGroup | null>(null);
  const [expanded, setExpanded] = useState<Set<number>>(new Set());

  const start = todayISO(-6);
  const end = todayISO();
  const list = useQuery({ queryKey: ["groups"], queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups") });
  const usage = useQuery({
    queryKey: ["group-tree", start, end],
    queryFn: () => api<GroupTreeResponse>("/admin/usage/group-tree?start=" + start + "&end=" + end),
  });
  const users = useQuery({ queryKey: ["users"], queryFn: () => api<{ users: User[] }>("/admin/users") });
  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api<{ projects: Project[] }>("/admin/projects"),
  });
  const remove = useApiMutation([["groups"], ["group-tree"]], (id: number) => api("/admin/user-groups/" + id, { method: "DELETE" }), {
    onSuccess: () => setDeleting(null),
  });

  const groups = list.data?.user_groups ?? [];
  const tree = useMemo(() => buildGroupTree(groups), [groups]);

  const subtreeById = new Map<number, GroupUsageMetrics>();
  (usage.data?.groups ?? []).forEach((g) => subtreeById.set(g.id, g.subtree));
  const currency = usage.data?.platform_currency ?? "";

  const membersByGroup = new Map<number, string[]>();
  const addMember = (groupId: number, name: string) => {
    const names = membersByGroup.get(groupId) ?? [];
    names.push(name);
    membersByGroup.set(groupId, names);
  };
  (users.data?.users ?? []).forEach((u) => addMember(u.group_id, u.username));
  (projects.data?.projects ?? []).forEach((p) => addMember(p.group_id, p.name));

  const toggle = (id: number) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  const renderRows = (nodes: GroupNode[]): ReactNode[] =>
    nodes.flatMap((node) => {
      const g = node.group;
      const open = expanded.has(g.id);
      const subtree = subtreeById.get(g.id);
      const names = membersByGroup.get(g.id) ?? [];
      const expandable = node.children.length > 0 || names.length > 0;
      const limits = [
        g.rpm_limit > 0 ? t("key.rpm") + " " + formatNumber(g.rpm_limit) : null,
        g.tpm_limit > 0 ? t("key.tpm") + " " + formatNumber(g.tpm_limit) : null,
        g.max_parallel_requests > 0 ? t("group.parallel") + " " + formatNumber(g.max_parallel_requests) : null,
      ]
        .filter((part): part is string => part !== null)
        .join(" · ");
      const rows: ReactNode[] = [
        <tr key={"group-" + g.id} className="transition-colors hover:bg-surface-hover">
          <td className="px-4 py-2.5 align-middle">
            <div className="flex items-center gap-1" style={{ paddingLeft: node.depth * 16 }}>
              {expandable ? (
                <button
                  type="button"
                  aria-label={open ? t("common.collapse") : t("common.expand")}
                  aria-expanded={open}
                  onClick={() => toggle(g.id)}
                  className="inline-flex h-5 w-5 items-center justify-center rounded text-slate-500 hover:bg-surface-hover"
                >
                  {open ? "▾" : "▸"}
                </button>
              ) : (
                <span className="inline-block h-5 w-5" aria-hidden="true" />
              )}
              <Link className="text-sm font-medium text-blue-600 hover:underline" to={`/groups/${g.id}`}>
                {g.name}
              </Link>
            </div>
          </td>
          <td className="px-4 py-2.5 align-middle">{g.token_quota_rules || "—"}</td>
          <td className="px-4 py-2.5 align-middle">{g.global_token_quota_rules || "—"}</td>
          <td className="px-4 py-2.5 align-middle tabular-nums">
            {subtree ? formatNumber(subtree.total_tokens) : "—"}
          </td>
          <td className="px-4 py-2.5 align-middle tabular-nums">
            {subtree ? formatNanosCompact(subtree.cost_platform_nanos, currency) : "—"}
          </td>
          <td className="px-4 py-2.5 align-middle tabular-nums">{limits || "—"}</td>
          <td className="px-4 py-2.5 align-middle">
            <div className="flex gap-1">
              <Button variant="ghost" onClick={() => setEditing(g)}>
                {t("common.edit")}
              </Button>
              <Button variant="ghost" className="text-red-600" onClick={() => setDeleting(g)}>
                {t("common.delete")}
              </Button>
            </div>
          </td>
        </tr>,
      ];
      if (open) {
        rows.push(...renderRows(node.children));
        if (names.length > 0) {
          rows.push(
            <tr key={"members-" + g.id} className="bg-surface-muted/40">
              <td colSpan={7} className="px-4 py-2 align-middle text-xs">
                <div className="flex flex-wrap items-center gap-2" style={{ paddingLeft: (node.depth + 1) * 16 }}>
                  <span className="font-medium text-slate-500">{t("group.members")}</span>
                  {names.map((name, index) => (
                    <span key={name + "-" + index} className="rounded-full bg-surface px-2 py-0.5 text-slate-700">
                      {name}
                    </span>
                  ))}
                </div>
              </td>
            </tr>,
          );
        }
      }
      return rows;
    });

  return (
    <section>
      <PageHeader title={t("group.title")} actions={<Button onClick={() => setCreating(true)}>{t("group.new")}</Button>} />
      {usage.isError ? (
        <div className="mb-3">
          <QueryError error={usage.error} onRetry={() => void usage.refetch()} />
        </div>
      ) : null}
      {remove.error ? (
        <p role="alert" data-testid="group-delete-error" className="mb-3 text-sm text-red-600">
          {remove.error.message}
        </p>
      ) : null}
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : groups.length === 0 ? (
        <EmptyState title={t("group.emptyTitle")} />
      ) : (
        <div className="overflow-x-auto rounded-2xl border border-line bg-surface shadow-card">
          <table className="min-w-full divide-y divide-line text-sm">
            <thead className="bg-surface-muted text-left text-[11px] font-semibold uppercase tracking-wide text-slate-500">
              <tr>
                <th className="px-4 py-2.5">{t("group.name")}</th>
                <th className="px-4 py-2.5">{t("group.quota")}</th>
                <th className="px-4 py-2.5">{t("group.globalQuota")}</th>
                <th className="px-4 py-2.5">{t("group.subtreeTokens")}</th>
                <th className="px-4 py-2.5">{t("group.subtreeCost")}</th>
                <th className="px-4 py-2.5">{t("group.limits")}</th>
                <th className="px-4 py-2.5">{t("common.actions")}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line">{renderRows(tree)}</tbody>
          </table>
        </div>
      )}

      {creating || editing ? (
        <GroupDrawer
          group={editing}
          groups={groups}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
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

function GroupDrawer({
  group,
  groups,
  onClose,
}: {
  group: UserGroup | null;
  groups: UserGroup[];
  onClose: () => void;
}) {
  const { t } = useI18n();
  const [name, setName] = useState(group?.name ?? "");
  const [parentId, setParentId] = useState(group?.parent_group_id ?? 0);
  const [quota, setQuota] = useState(group?.token_quota_rules ?? "");
  const [globalQuota, setGlobalQuota] = useState(group?.global_token_quota_rules ?? "");
  const [rpm, setRpm] = useState(group?.rpm_limit ?? 0);
  const [tpm, setTpm] = useState(group?.tpm_limit ?? 0);
  const [maxParallel, setMaxParallel] = useState(group?.max_parallel_requests ?? 0);

  const parentOptions = useMemo(() => {
    const blocked = group ? excludedGroupIds(groups, group.id) : new Set<number>();
    const options: { id: number; name: string }[] = [];
    const walk = (nodes: GroupNode[]) => {
      for (const node of nodes) {
        if (!blocked.has(node.group.id)) options.push({ id: node.group.id, name: node.group.name });
        walk(node.children);
      }
    };
    walk(buildGroupTree(groups));
    return options;
  }, [groups, group]);

  const save = useApiMutation([["groups"], ["group-tree"]], () =>
    api(group ? "/admin/user-groups/" + group.id : "/admin/user-groups", {
      method: group ? "PUT" : "POST",
      body: JSON.stringify({
        name,
        parent_group_id: parentId,
        token_quota_rules: quota,
        global_token_quota_rules: globalQuota,
        rpm_limit: rpm,
        tpm_limit: tpm,
        max_parallel_requests: maxParallel,
      }),
    }), { onSuccess: onClose });

  return (
    <Drawer
      open
      title={group ? t("group.edit") : t("group.new")}
      onClose={onClose}
      footer={
        <>
          <Button variant="secondary" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button onClick={() => save.mutate()} disabled={save.isPending || name.trim() === ""}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <Field label={t("group.name")}>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label={t("group.parent")}>
          <Select value={parentId} onChange={(e) => setParentId(Number(e.target.value))}>
            <option value={0}>{t("group.parentNone")}</option>
            {parentOptions.map((option) => (
              <option key={option.id} value={option.id}>
                {option.name}
              </option>
            ))}
          </Select>
        </Field>
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("group.limits")}</div>
          <div className="grid gap-3 sm:grid-cols-3">
            <Field label={t("key.rpm")}>
              <Input type="number" min={0} step={1} value={rpm} onChange={(e) => setRpm(Number(e.target.value))} />
            </Field>
            <Field label={t("key.tpm")}>
              <Input type="number" min={0} step={1} value={tpm} onChange={(e) => setTpm(Number(e.target.value))} />
            </Field>
            <Field label={t("project.maxParallel")}>
              <Input
                type="number"
                min={0}
                step={1}
                value={maxParallel}
                onChange={(e) => setMaxParallel(Number(e.target.value))}
              />
            </Field>
          </div>
          <p className="mt-1 text-xs text-slate-500">{t("group.rateHint")}</p>
        </div>
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("group.quota")}</div>
          <QuotaRuleEditor value={quota} onChange={setQuota} />
        </div>
        <div>
          <div className="mb-1 text-sm font-medium text-slate-700">{t("group.globalQuota")}</div>
          <QuotaRuleEditor value={globalQuota} onChange={setGlobalQuota} />
        </div>
      </div>
    </Drawer>
  );
}
