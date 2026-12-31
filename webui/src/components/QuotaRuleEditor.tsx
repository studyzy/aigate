import { Button, DatePicker, Input, Select } from "tdesign-react";

import type { QuotaRule, QuotaUnit } from "@/api/types";
import { useMe } from "@/components/MeContext";
import { Field } from "@/components/td/Field";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { useI18n } from "@/i18n";
import { parseQuotaRules } from "@/lib/quotaRules";

function toISO(seconds?: number): string {
  if (!seconds) return "";
  return new Date(seconds * 1000).toISOString().slice(0, 10);
}

function fromISO(value: string): number | undefined {
  if (!value) return undefined;
  return Math.floor(new Date(value + "T00:00:00Z").getTime() / 1000);
}

/** QuotaRuleEditor 用「窗口 + 阈值」行式编辑配额规则，产出 API 需要的 JSON 文本。 */
export function QuotaRuleEditor({
  value,
  onChange,
  detailed = false,
  emptyHint,
  unit: unitProp,
}: {
  value: string;
  onChange: (next: string) => void;
  detailed?: boolean;
  emptyHint?: string;
  unit?: QuotaUnit;
}) {
  const { t } = useI18n();
  const me = useMe();
  const unit: QuotaUnit = unitProp ?? me?.quota_unit ?? "token";
  const rules = parseQuotaRules(value) ?? [];

  function normalize(next: QuotaRule[]): QuotaRule[] {
    return next.map((rule) => {
      const normalized: QuotaRule = { ...rule };
      if (unit === "cost") normalized.unit = "cost";
      else delete normalized.unit;
      if (normalized.soft_limit === undefined) delete normalized.soft_limit;
      return normalized;
    });
  }

  function commit(next: QuotaRule[]) {
    onChange(next.length === 0 ? "" : JSON.stringify(normalize(next)));
  }

  function update(index: number, patch: Partial<QuotaRule>) {
    commit(rules.map((rule, i) => (i === index ? { ...rule, ...patch } : rule)));
  }

  return (
    <div className="space-y-2">
      {rules.length === 0 ? <p className="text-xs text-slate-500">{emptyHint ?? t("quota.empty")}</p> : null}
      {rules.map((rule, index) => (
        <div key={index} className="space-y-2 rounded-lg border border-line p-3">
          <div className="flex gap-2">
            <Field label={t("quota.mode")}>
              <Select
                value={rule.mode}
                popupProps={{ destroyOnClose: true }}
                options={[
                  { value: "day", label: t("quota.mode.day") },
                  { value: "month", label: t("quota.mode.month") },
                  { value: "year", label: t("quota.mode.year") },
                  { value: "custom", label: t("quota.mode.custom") },
                ]}
                onChange={(value) => update(index, { mode: value as QuotaRule["mode"] })}
              />
            </Field>
            <Field label={t("quota.limit")} hint={detailed ? t("quota.limitHint") : undefined}>
              <div className="flex items-center gap-2">
                <Input
                  type="number"
                  value={String(rule.limit)}
                  onChange={(value) => update(index, { limit: Number(value) })}
                />
                <span data-testid="quota-rule-unit" className="shrink-0 text-xs text-slate-500">
                  {t(unit === "cost" ? "quota.unit.cost" : "quota.unit.token")}
                </span>
              </div>
            </Field>
            <div className="flex items-end">
              <Button
                theme="danger"
                variant="text"
                size="small"
                onClick={() => commit(rules.filter((_, i) => i !== index))}
              >
                {t("common.delete")}
              </Button>
            </div>
          </div>
          {detailed ? (
            <Field label={t("quota.softLimit")} hint={t("quota.softLimitHint")}>
              <Input
                type="number"
                value={rule.soft_limit === undefined ? "" : String(rule.soft_limit)}
                onChange={(value) =>
                  update(index, {
                    soft_limit: value === "" ? undefined : Number(value),
                  } as Partial<QuotaRule>)
                }
              />
            </Field>
          ) : null}
          {rule.mode === "custom" ? (
            <div className="flex gap-2">
              <Field label={t("quota.start")}>
                <DatePicker
                  mode="date"
                  allowInput
                  needConfirm={false}
                  clearable
                  format="YYYY-MM-DD"
                  value={toPickerText("date", toISO(rule.start))}
                  onChange={(value) => update(index, { start: fromISO(fromPickerValue("date", value)) })}
                />
              </Field>
              <Field label={t("quota.end")}>
                <DatePicker
                  mode="date"
                  allowInput
                  needConfirm={false}
                  clearable
                  format="YYYY-MM-DD"
                  value={toPickerText("date", toISO(rule.end))}
                  onChange={(value) => update(index, { end: fromISO(fromPickerValue("date", value)) })}
                />
              </Field>
              <Field label={t("quota.refresh")}>
                <Select
                  value={rule.refresh ?? "none"}
                  popupProps={{ destroyOnClose: true }}
                  options={[
                    { value: "daily", label: t("quota.refresh.daily") },
                    { value: "monthly", label: t("quota.refresh.monthly") },
                    { value: "yearly", label: t("quota.refresh.yearly") },
                    { value: "none", label: t("quota.refresh.none") },
                  ]}
                  onChange={(value) => update(index, { refresh: value as QuotaRule["refresh"] })}
                />
              </Field>
            </div>
          ) : null}
        </div>
      ))}
      <Button theme="default" variant="outline" onClick={() => commit([...rules, { mode: "day", limit: -1 }])}>
        {t("quota.add")}
      </Button>
    </div>
  );
}
