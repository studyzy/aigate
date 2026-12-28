import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { Link, useParams } from "react-router-dom";

import type { ApiKey, Project, Settings, User, UserGroup } from "@/api/types";
import { useMe } from "@/components/MeContext";
import { QueryError } from "@/components/ui/QueryError";
import { Badge, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { ApiError } from "@/lib/errors";
import { formatDate, formatDateTime, formatNumber } from "@/lib/format";

import { SummaryNotFound } from "../summary/EntitySummary";
import type { SummaryCopy } from "../summary/types";
import { UsageSection } from "../summary/UsageSection";
import { KeyQuotaSection } from "./KeyQuotaSection";

type NotFoundCopy = Pick<SummaryCopy, "notFoundTitle" | "notFoundHint" | "backLabel">;

export function KeySummaryPage(): JSX.Element {
  const { t } = useI18n();
  const { keyId } = useParams<{ keyId: string }>();
  const parsedId = keyId && /^\d+$/.test(keyId) ? Number(keyId) : NaN;
  const id = Number.isSafeInteger(parsedId) && parsedId > 0 ? parsedId : null;
  const notFound: NotFoundCopy = {
    notFoundTitle: t("key.summary.notFound"),
    notFoundHint: t("key.summary.notFoundHint"),
    backLabel: t("key.summary.back"),
  };
  if (!id) return <SummaryNotFound copy={notFound} backTo="/keys" />;
  return <KeyDetail id={id} notFound={notFound} />;
}

/** KeyDetail 只按 URL ID 取详情；成功后才挂载身份区、配额区与消费区。 */
function KeyDetail({ id, notFound }: { id: number; notFound: NotFoundCopy }): JSX.Element {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const keyQuery = useQuery({
    queryKey: ["key", id],
    queryFn: () => api<ApiKey>("/admin/keys/" + id),
    retry: false,
  });

  // 越权/不存在的 ID 不能留下上一身份缓存的密钥数据；404 后从缓存中移除该条。
  useEffect(() => {
    if (keyQuery.error instanceof ApiError && keyQuery.error.status === 404) {
      queryClient.removeQueries({ queryKey: ["key", id], exact: true });
    }
  }, [id, keyQuery.error, queryClient]);

  // 缓存数据只可能是上一次请求（甚至上一身份）留下的：后台重取未成功前一律不渲染。
  if (keyQuery.isLoading || (keyQuery.isFetching && keyQuery.isStale)) {
    return <Spinner label={t("common.loading")} />;
  }
  if (keyQuery.error instanceof ApiError && keyQuery.error.status === 404) {
    return <SummaryNotFound copy={notFound} backTo="/keys" />;
  }
  if (keyQuery.isError || !keyQuery.data) {
    return <QueryError error={keyQuery.error} onRetry={() => void keyQuery.refetch()} />;
  }
  return <KeySummaryBody apiKey={keyQuery.data} />;
}

function KeySummaryBody({ apiKey }: { apiKey: ApiKey }): JSX.Element {
  const { t } = useI18n();
  const me = useMe();
  const isAdmin = me?.role === "admin";

  // 名称映射是部门作用域路由，按密钥详情成功后再发；与配额区共用查询键去重。
  const usersQuery = useQuery({ queryKey: ["users"], queryFn: () => api<{ users: User[] }>("/admin/users") });
  const projectsQuery = useQuery({
    queryKey: ["projects"],
    queryFn: () => api<{ projects: Project[] }>("/admin/projects"),
  });
  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups"),
  });
  const settingsQuery = useQuery({
    queryKey: ["settings"],
    queryFn: () => api<Settings>("/admin/settings"),
    enabled: isAdmin,
  });

  const project = projectsQuery.data?.projects.find((item) => item.id === apiKey.user_id);
  const ownerName = usersQuery.data?.users.find((item) => item.id === apiKey.user_id)?.username
    ?? (project ? `${project.name} (${t("project.tag")})` : "#" + apiKey.user_id);
  const groupName = groupsQuery.data?.user_groups.find((item) => item.id === apiKey.group_id)?.name
    ?? "#" + apiKey.group_id;

  return (
    <section className="space-y-4">
      <PageHeader
        title={apiKey.name}
        actions={
          <Link className="text-sm font-medium text-blue-600 dark:text-blue-300 hover:underline" to="/keys">
            ← {t("key.summary.back")}
          </Link>
        }
      />
      <div className="flex flex-wrap items-center gap-2 text-sm text-slate-600">
        <Badge tone={apiKey.enabled ? "green" : undefined}>
          {apiKey.enabled ? t("common.enabled") : t("common.disabled")}
        </Badge>
        <span>{t("key.prefix")}: <span className="font-mono text-xs">{apiKey.proxy_token_prefix}…</span></span>
        <span>{t("key.user")}: {ownerName}</span>
        <span>{t("key.group")}: {groupName}</span>
        <span>{t("user.summary.created")}: {formatDate(apiKey.created_at)}</span>
        <span>{t("key.expiresAt")}: {apiKey.expires_at ? formatDateTime(apiKey.expires_at) : t("common.never")}</span>
        {apiKey.expired_at ? (
          <span>{t("quotaRequest.statusExpired")}: {formatDateTime(apiKey.expired_at)}</span>
        ) : null}
      </div>
      <div data-testid="key-identity-stats" className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <div className="text-xs font-medium text-slate-500">{t("key.summary.keyRateLimits")}</div>
        <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-sm text-slate-700">
          <span>{t("key.rpm")}: {formatNumber(apiKey.rpm_limit)}</span>
          <span>{t("key.tpm")}: {formatNumber(apiKey.tpm_limit)}</span>
          <span>{t("user.summary.maxParallel")}: {formatNumber(apiKey.max_parallel_requests)}</span>
          <span>{t("key.bindings")}: {formatNumber(apiKey.bindings.length)}</span>
          <span>{t("key.mcpServers")}: {formatNumber(apiKey.mcp_servers?.length ?? 0)}</span>
          <span>{t("key.agents")}: {formatNumber(apiKey.agents?.length ?? 0)}</span>
        </div>
        <p className="mt-1 text-xs text-slate-500">{t("key.summary.rateHint")}</p>
      </div>

      {isAdmin ? (
        <KeyQuotaSection apiKey={apiKey} ownerName={ownerName} />
      ) : (
        <p className="text-sm text-slate-500">{t("key.summary.adminOnly")}</p>
      )}

      {isAdmin ? (
        <UsageSection
          queryKey={["key-summary-usage", apiKey.id]}
          buildPath={(tab, start, end) =>
            "/admin/usage/summary?" +
            new URLSearchParams({ api_key_id: String(apiKey.id), group_by: tab, start, end }).toString()
          }
          fallbackCurrency={settingsQuery.data?.platform_currency ?? ""}
          tabs={["model", "date"]}
        />
      ) : null}
    </section>
  );
}
