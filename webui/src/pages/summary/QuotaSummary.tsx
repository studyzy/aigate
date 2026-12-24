import type { QuotaRule, QuotaRuleUsage } from "@/api/types";
import type { MessageKey } from "@/i18n/en";
import { useI18n } from "@/i18n";
import { formatQuotaAmount, quotaUsagePercent, type QuotaSource } from "@/lib/quotaRules";

import type { SummaryCopy, SummaryEntity } from "./types";

const SOURCE_KEYS: Record<QuotaSource, MessageKey> = {
  user: "user.summary.source.user",
  group: "user.summary.source.group",
  site: "user.summary.source.site",
  none: "user.summary.source.none",
  unknown: "user.summary.source.unknown",
};

export function QuotaSummary({
  entity,
  rules,
  usages,
  source,
  currency,
  copy,
  onEdit,
}: {
  entity: SummaryEntity;
  rules: QuotaRule[];
  usages: QuotaRuleUsage[];
  source: QuotaSource;
  currency: string;
  copy: Pick<SummaryCopy, "rateLimitsTitle" | "rateHint" | "entityRuleSource">;
  onEdit: () => void;
}) {
  const { t, lang } = useI18n();
  const sourceLabel = source === "user" ? copy.entityRuleSource : t(SOURCE_KEYS[source]);
  const showSource = usages.length > 0 || source === "user" || source === "group" || source === "site";

  return (
    <div className="rounded-xl border border-line bg-surface p-4">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-sm font-medium text-slate-700">{t("user.summary.quotaTitle")}</h2>
          {showSource ? (
            <p className="mt-0.5 text-xs text-slate-500">
              {t("user.summary.quotaSource")}: {sourceLabel}
            </p>
          ) : null}
        </div>
        <button
          type="button"
          className="rounded-md border border-line-strong bg-surface px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-surface-hover"
          onClick={onEdit}
        >
          {t("user.summary.editQuota")}
        </button>
      </div>

      {usages.length === 0 ? (
        <p className="text-sm text-slate-500">
          {source === "unknown"
            ? t("user.summary.source.unknown")
            : source !== "none" && rules.length === 0
              ? t("user.summary.unlimited")
              : t("user.summary.noPeriodicQuota")}
        </p>
      ) : (
        <ul className="space-y-2">
          {usages.map((usage) => {
            const rule = rules[usage.rule_index];
            const percent = usage.active ? quotaUsagePercent(usage.used, usage.limit, usage.unit) : null;
            const usedText = formatQuotaAmount(usage.used, usage.unit, currency);
            const limitText =
              usage.limit < 0
                ? t("user.summary.unlimited")
                : formatQuotaAmount(
                    usage.unit === "cost" ? (BigInt(usage.limit) * 1_000_000_000n).toString() : String(usage.limit),
                    usage.unit,
                    currency,
                  );
            const period = periodLabel(usage, lang);
            return (
              <li key={`${usage.rule_index}-${usage.mode}`} className="rounded-lg border border-line px-3 py-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
                  <span className="font-medium text-slate-700">{t(modeKey(usage.mode))}</span>
                  <span className="tabular-nums text-slate-700">
                    {usedText} / {limitText}
                  </span>
                </div>
                {percent !== null ? (
                  <div className="mt-2 flex items-center gap-2">
                    <div className="h-1.5 flex-1 overflow-hidden rounded bg-surface-muted">
                      <div className="h-1.5 rounded bg-blue-500" style={{ width: `${Math.min(100, percent)}%` }} />
                    </div>
                    <span className="text-xs tabular-nums text-slate-500">{percent}%</span>
                  </div>
                ) : null}
                <div className="mt-1 flex flex-wrap items-center gap-2 text-xs text-slate-500">
                  {!usage.active ? <span>{t("user.summary.notActive")}</span> : null}
                  {period ? <span>{period}</span> : null}
                  {rule?.soft_limit ? (
                    <span>
                      {t("quota.softLimit")}:{" "}
                      {formatQuotaAmount(
                        usage.unit === "cost"
                          ? (BigInt(rule.soft_limit) * 1_000_000_000n).toString()
                          : String(rule.soft_limit),
                        usage.unit,
                        currency,
                      )}
                    </span>
                  ) : null}
                </div>
              </li>
            );
          })}
        </ul>
      )}

      <div className="mt-4 border-t border-line pt-3">
        <div className="text-xs font-semibold uppercase tracking-wide text-slate-500">
          {copy.rateLimitsTitle}
        </div>
        <div className="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-sm text-slate-700">
          <span>{t("user.summary.rpm")}: {rateText(entity.rpmLimit, t)}</span>
          <span>{t("user.summary.tpm")}: {rateText(entity.tpmLimit, t)}</span>
          <span>{t("user.summary.maxParallel")}: {rateText(entity.maxParallelRequests, t)}</span>
        </div>
        <p className="mt-1 text-xs text-slate-500">{copy.rateHint}</p>
      </div>
    </div>
  );
}

function rateText(value: number, t: ReturnType<typeof useI18n>["t"]): string {
  return value === 0 ? t("user.summary.unlimited") : String(value);
}

function modeKey(mode: QuotaRule["mode"]) {
  return `quota.mode.${mode}` as const;
}

function periodLabel(usage: QuotaRuleUsage, lang: ReturnType<typeof useI18n>["lang"]): string {
  if (!usage.period_start && !usage.period_end) return "";
  const formatter = new Intl.DateTimeFormat(lang, { year: "numeric", month: "short", day: "numeric" });
  const start = usage.period_start ? formatter.format(new Date(usage.period_start * 1000)) : "";
  const end = usage.period_end ? formatter.format(new Date(usage.period_end * 1000)) : "";
  return `${start}${start && end ? " – " : ""}${end}`;
}