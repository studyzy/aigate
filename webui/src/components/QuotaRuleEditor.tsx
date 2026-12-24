import { Button, Field, Input, Select } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import type { QuotaRule } from "@/api/types";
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
}: {
  value: string;
  onChange: (next: string) => void;
  detailed?: boolean;
  emptyHint?: string;
}) {
  const { t } = useI18n();
  const rules = parseQuotaRules(value) ?? [];

  function commit(next: QuotaRule[]) {
    onChange(next.length === 0 ? "" : JSON.stringify(next));
  }

  function update(index: number, patch: Partial<QuotaRule>) {
    commit(
      rules.map((rule, i) => {
        if (i !== index) return rule;
        const merged = { ...rule, ...patch };
        if (!merged.unit || merged.unit === "token") delete merged.unit;
        if (merged.soft_limit === undefined) delete merged.soft_limit;
        return merged;
      }),
    );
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
                onChange={(e) => update(index, { mode: e.target.value as QuotaRule["mode"] })}
              >
                <option value="day">{t("quota.mode.day")}</option>
                <option value="month">{t("quota.mode.month")}</option>
                <option value="year">{t("quota.mode.year")}</option>
                <option value="custom">{t("quota.mode.custom")}</option>
              </Select>
            </Field>
            {detailed ? (
              <Field label={t("quota.unit")}>
                <Select
                  value={rule.unit ?? "token"}
                  onChange={(e) =>
                    update(index, { unit: e.target.value === "cost" ? "cost" : undefined })
                  }
                >
                  <option value="token">{t("quota.unit.token")}</option>
                  <option value="cost">{t("quota.unit.cost")}</option>
                </Select>
              </Field>
            ) : null}
            <Field label={t("quota.limit")} hint={detailed ? t("quota.limitHint") : undefined}>
              <Input
                type="number"
                min={detailed ? -1 : 0}
                value={rule.limit}
                onChange={(e) => update(index, { limit: Number(e.target.value) })}
              />
            </Field>
            <div className="flex items-end">
              <Button variant="ghost" className="text-red-600" onClick={() => commit(rules.filter((_, i) => i !== index))}>
                {t("common.delete")}
              </Button>
            </div>
          </div>
          {detailed ? (
            <Field label={t("quota.softLimit")} hint={t("quota.softLimitHint")}>
              <Input
                type="number"
                min={0}
                value={rule.soft_limit ?? ""}
                onChange={(e) =>
                  update(index, {
                    soft_limit: e.target.value === "" ? undefined : Number(e.target.value),
                  } as Partial<QuotaRule>)
                }
              />
            </Field>
          ) : null}
          {rule.mode === "custom" ? (
            <div className="flex gap-2">
              <Field label={t("quota.start")}>
                <Input
                  type="date"
                  value={toISO(rule.start)}
                  onChange={(e) => update(index, { start: fromISO(e.target.value) })}
                />
              </Field>
              <Field label={t("quota.end")}>
                <Input
                  type="date"
                  value={toISO(rule.end)}
                  onChange={(e) => update(index, { end: fromISO(e.target.value) })}
                />
              </Field>
              <Field label={t("quota.refresh")}>
                <Select
                  value={rule.refresh ?? "none"}
                  onChange={(e) => update(index, { refresh: e.target.value as QuotaRule["refresh"] })}
                >
                  <option value="daily">{t("quota.refresh.daily")}</option>
                  <option value="monthly">{t("quota.refresh.monthly")}</option>
                  <option value="yearly">{t("quota.refresh.yearly")}</option>
                  <option value="none">{t("quota.refresh.none")}</option>
                </Select>
              </Field>
            </div>
          ) : null}
        </div>
      ))}
      <Button variant="secondary" onClick={() => commit([...rules, { mode: "day", limit: -1 }])}>
        {t("quota.add")}
      </Button>
    </div>
  );
}
