import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { Table, type TableProps } from "tdesign-react";

import type { ManagedProject } from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

/** MyProjectsPage 列出当前项目管理员绑定的项目；所有请求只访问 /api/user/*。 */
export function MyProjectsPage() {
  const { t } = useI18n();
  const list = useQuery({
    queryKey: ["my-projects"],
    queryFn: () => api<{ projects: ManagedProject[] }>("/api/user/projects"),
  });

  const rows = list.data?.projects ?? [];
  const columns: TableProps<ManagedProject>["columns"] = [
    {
      colKey: "name",
      title: t("project.name"),
      cell: ({ row }) => (
        <Link className="font-medium text-blue-600 dark:text-blue-300 hover:underline" to={"/my/projects/" + row.id}>
          {row.name}
        </Link>
      ),
    },
    { colKey: "group", title: t("project.group"), cell: ({ row }) => row.group_name || "—" },
    { colKey: "quota", title: t("key.quota"), cell: ({ row }) => row.token_quota_rules || "—" },
    { colKey: "rpm", title: t("key.rpm"), cell: ({ row }) => row.rpm_limit },
    { colKey: "tpm", title: t("key.tpm"), cell: ({ row }) => row.tpm_limit },
    {
      colKey: "maxParallel",
      title: t("project.maxParallel"),
      cell: ({ row }) => row.max_parallel_requests,
    },
    {
      colKey: "status",
      title: t("common.enabled"),
      cell: ({ row }) =>
        row.enabled ? (
          <Badge tone="green">{t("common.enabled")}</Badge>
        ) : (
          <Badge>{t("common.disabled")}</Badge>
        ),
    },
  ];

  return (
    <section>
      <PageHeader title={t("nav.myProjects")} />
      {list.isError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : list.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : rows.length === 0 ? (
        <EmptyState title={t("myProjects.emptyTitle")} />
      ) : (
        <div className="aigate-table overflow-hidden rounded-2xl border border-line bg-surface shadow-card">
          <Table columns={columns} data={rows} rowKey="id" />
        </div>
      )}
    </section>
  );
}
