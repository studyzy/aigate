import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";

import type {
  ApiKey,
  BudgetUsageOverview,
  Project,
  QuotaRule,
  QuotaUsageResponse,
  Settings,
  User,
  UserGroup,
} from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { parseQuotaRules, resolveQuotaSource, type QuotaSource } from "@/lib/quotaRules";

import { QuotaDrawer } from "../summary/QuotaDrawer";
import { QuotaSummary } from "../summary/QuotaSummary";
import { RuleUsageList } from "../summary/RuleUsageList";
import type { SummaryEntity } from "../summary/types";

type QueryLike = {
  isLoading: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => unknown;
};

/** QueryBlock 让每个区块按自己依赖的查询单独呈现加载/错误态，互不牵连。 */
function QueryBlock({ queries, children }: { queries: QueryLike[]; children: ReactNode }) {
  const { t } = useI18n();
  const failed = queries.filter((query) => query.isError);
  if (failed.length > 0) {
    return (
      <div className="space-y-2">
        {failed.map((query, index) => (
          <QueryError key={index} error={query.error} onRetry={() => void query.refetch()} />
        ))}
      </div>
    );
  }
  if (queries.some((query) => query.isLoading)) return <Spinner label={t("common.loading")} />;
  return <>{children}</>;
}

export function KeyQuotaSection({ apiKey, ownerName }: { apiKey: ApiKey; ownerName: string }) {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const [quotaOpen, setQuotaOpen] = useState(false);

  const budgetsQuery = useQuery({
    queryKey: ["usage-budgets"],
    queryFn: () => api<BudgetUsageOverview>("/admin/usage/budgets"),
  });
  const ownerQuotaQuery = useQuery({
    queryKey: ["owner-quota", apiKey.user_id],
    queryFn: () => api<QuotaUsageResponse>("/api/user/quota?user_id=" + apiKey.user_id),
  });
  const usersQuery = useQuery({ queryKey: ["users"], queryFn: () => api<{ users: User[] }>("/admin/users") });
  const projectsQuery = useQuery({
    queryKey: ["projects"],
    queryFn: () => api<{ projects: Project[] }>("/admin/projects"),
  });
  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: () => api<{ user_groups: UserGroup[] }>("/admin/user-groups"),
  });
  const settingsQuery = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });

  const keyRules = parseQuotaRules(apiKey.token_quota_rules);
  const hasKeyRules = keyRules !== null && keyRules.length > 0;
  const explicitUnlimited = keyRules !== null && keyRules.length === 0;
  // 预算总览只取本密钥那一项，其他层与别的密钥用量都不展示。
  const keyUsages = budgetsQuery.data?.keys.find((entry) => entry.api_key_id === apiKey.id)?.usages ?? [];
  const ownerUsages = ownerQuotaQuery.data?.usages ?? [];
  const currency = settingsQuery.data?.platform_currency ?? "";

  const ownerRow = usersQuery.isLoading || usersQuery.isError || projectsQuery.isLoading || projectsQuery.isError
    ? undefined
    : usersQuery.data?.users.find((user) => user.id === apiKey.user_id)
      ?? projectsQuery.data?.projects.find((project) => project.id === apiKey.user_id);
  const ownerRaw = ownerRow?.token_quota_rules;
  // /api/user/quota 用所有者当前的 target.GroupID 解析规则链；分组层必须跟随所有者行，
  // 不能用密钥创建时的分组快照 apiKey.group_id（后者只用于身份区徽标）。
  const groupRaw = ownerRow === undefined || ownerRow.group_id === 0
    ? ""
    : groupsQuery.isLoading || groupsQuery.isError
      ? undefined
      : groupsQuery.data?.user_groups.find((group) => group.id === ownerRow.group_id)?.token_quota_rules ?? "";
  const siteRaw = settingsQuery.isLoading || settingsQuery.isError
    ? undefined
    : settingsQuery.data?.default_token_quota_rules ?? "";
  // 所有者行缺失时不臆造来源：沿用 QuotaDrawer 的 unknown 行为并禁止自定义规则。
  const ownerSource: { source: QuotaSource; rules: QuotaRule[] } = ownerRaw === undefined
    ? { source: "unknown", rules: [] }
    : resolveQuotaSource(ownerRaw, groupRaw, siteRaw);

  const entity: SummaryEntity = {
    id: apiKey.id,
    name: apiKey.name,
    enabled: apiKey.enabled,
    groupId: apiKey.group_id,
    createdAt: apiKey.created_at,
    tokenQuotaRules: keyRules === null ? "" : apiKey.token_quota_rules,
    rpmLimit: apiKey.rpm_limit,
    tpmLimit: apiKey.tpm_limit,
    maxParallelRequests: apiKey.max_parallel_requests,
  };

  const sourceQueries: QueryLike[] = [usersQuery, projectsQuery, groupsQuery, settingsQuery];
  const mainQueries: QueryLike[] = hasKeyRules
    ? [budgetsQuery, ...sourceQueries]
    : [ownerQuotaQuery, ...sourceQueries];

  return (
    <section className="space-y-4">
      <QueryBlock queries={mainQueries}>
        <QuotaSummary
          entity={entity}
          rules={hasKeyRules ? keyRules : ownerSource.rules}
          usages={hasKeyRules ? keyUsages : ownerUsages}
          source={hasKeyRules ? "user" : ownerSource.source}
          currency={currency}
          copy={{
            rateLimitsTitle: t("key.summary.keyRateLimits"),
            rateHint: t("key.summary.rateHint"),
            entityRuleSource: hasKeyRules ? t("key.summary.source.key") : t("user.summary.source.user"),
          }}
          onEdit={() => setQuotaOpen(true)}
        />
        {!hasKeyRules ? (
          <p className="text-xs text-slate-500">
            {explicitUnlimited ? t("key.summary.explicitUnlimited") : t("key.summary.noKeyRules")}
          </p>
        ) : null}
        {quotaOpen ? (
          <QuotaDrawer
            entity={entity}
            inheritedRules={ownerSource.rules}
            source={ownerSource.source}
            copy={{ unlimitedPolicyHint: t("key.summary.unlimitedPolicyHint") }}
            saveQuota={(payload) => api("/admin/keys/" + apiKey.id, { method: "PUT", body: JSON.stringify(payload) })}
            onClose={() => setQuotaOpen(false)}
            onSaved={() => {
              setQuotaOpen(false);
              for (const queryKey of [
                ["key", apiKey.id],
                ["keys"],
                ["usage-budgets"],
                ["owner-quota", apiKey.user_id],
              ]) {
                void queryClient.invalidateQueries({ queryKey });
              }
            }}
          />
        ) : null}
      </QueryBlock>

      {hasKeyRules ? (
        <QueryBlock queries={[ownerQuotaQuery, ...sourceQueries]}>
          <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
            <h3 className="text-sm font-medium text-slate-700">{t("key.summary.ownerQuota", { name: ownerName })}</h3>
            {ownerSource.rules.length === 0 ? (
              <p className="mt-2 text-sm text-slate-500">{t("key.summary.ownerNoQuota")}</p>
            ) : (
              <div className="mt-3">
                <RuleUsageList rules={ownerSource.rules} usages={ownerUsages} currency={currency} />
              </div>
            )}
            <p className="mt-3 text-xs text-slate-500">{t("key.summary.ownerUsageHint")}</p>
          </div>
        </QueryBlock>
      ) : null}
    </section>
  );
}
