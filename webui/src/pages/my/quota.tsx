import { useQuery } from "@tanstack/react-query";

import type { QuotaUsageResponse } from "@/api/types";
import { QueryError } from "@/components/ui/QueryError";
import { EmptyState, PageHeader, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

import { RuleUsageList } from "../summary/RuleUsageList";

/** MyQuotaPage 是普通用户的自助配额页：只访问 /api/user/quota。 */
export function MyQuotaPage() {
  const { t } = useI18n();
  const quota = useQuery({
    queryKey: ["my-quota"],
    queryFn: () => api<QuotaUsageResponse>("/api/user/quota"),
  });
  const usages = quota.data?.usages ?? [];

  return (
    <section>
      <PageHeader title={t("nav.myQuota")} />
      {quota.isError ? (
        <QueryError error={quota.error} onRetry={() => void quota.refetch()} />
      ) : quota.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : usages.length === 0 ? (
        <EmptyState title={t("my.quota.empty")} />
      ) : (
        <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
          <h2 className="mb-3 text-sm font-medium text-slate-700">{t("my.quota.title")}</h2>
          <RuleUsageList rules={[]} usages={usages} currency="" />
        </div>
      )}
    </section>
  );
}
