import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Input, Select } from "tdesign-react";

import type { QuotaRule } from "@/api/types";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import type { MessageKey } from "@/i18n/en";
import { useI18n } from "@/i18n";
import {
  parseQuotaRules,
  quotaPolicy,
  storedQuotaRules,
  validateQuotaRules,
  type QuotaPolicy,
  type QuotaRuleError,
  type QuotaSource,
} from "@/lib/quotaRules";

import type { SaveSummaryQuota, SummaryCopy, SummaryEntity } from "./types";

const DEFAULT_RULE: QuotaRule = { mode: "day", limit: -1 };

/** parseRate 把限额文本收敛成非负整数：空串与 0 必须区分，避免清空输入静默变成「不限」。 */
function parseRate(raw: string): number | null {
  const text = raw.trim();
  if (!/^\d+$/.test(text)) return null;
  const value = Number(text);
  return Number.isSafeInteger(value) ? value : null;
}

const RULE_ERROR_KEYS: Record<QuotaRuleError, MessageKey> = {
  empty: "user.summary.validation.empty",
  duplicateMode: "user.summary.validation.duplicateMode",
  mode: "user.summary.validation.mode",
  limit: "user.summary.validation.limit",
  softLimit: "user.summary.validation.softLimit",
  dateRange: "user.summary.validation.dateRange",
};

export function QuotaDrawer({
  entity,
  inheritedRules,
  source,
  copy,
  saveQuota,
  onClose,
  onSaved,
}: {
  entity: SummaryEntity;
  inheritedRules: QuotaRule[];
  source: QuotaSource;
  copy: Pick<SummaryCopy, "unlimitedPolicyHint">;
  saveQuota: SaveSummaryQuota;
  onClose: () => void;
  onSaved: () => void;
}) {
  const { t } = useI18n();
  const [policy, setPolicy] = useState<QuotaPolicy>(() => quotaPolicy(entity.tokenQuotaRules));
  // 保留编辑器原始输出：逐字解析会把 "100" → "-" 的中间态当成空规则，静默清空所有已配置规则。
  const [rulesText, setRulesText] = useState(() => {
    const initial = parseQuotaRules(entity.tokenQuotaRules) ?? [];
    return initial.length === 0 ? "" : JSON.stringify(initial);
  });
  const [rpm, setRpm] = useState(String(entity.rpmLimit));
  const [tpm, setTpm] = useState(String(entity.tpmLimit));
  const [maxParallel, setMaxParallel] = useState(String(entity.maxParallelRequests));
  const [validationError, setValidationError] = useState<string | null>(null);

  const save = useMutation({
    mutationFn: (payload: { rules: QuotaRule[]; rpm: number; tpm: number; maxParallel: number }) =>
      saveQuota({
        token_quota_rules: storedQuotaRules(policy, payload.rules),
        rpm_limit: payload.rpm,
        tpm_limit: payload.tpm,
        max_parallel_requests: payload.maxParallel,
      }),
    onSuccess: onSaved,
  });

  function changePolicy(next: QuotaPolicy) {
    if (next === "custom" && policy !== "custom") {
      if (source === "unknown") return;
      if (rulesText.trim() === "" || parseQuotaRules(rulesText)?.length === 0) {
        setRulesText(JSON.stringify(policy === "inherit" && inheritedRules.length > 0 ? inheritedRules : [DEFAULT_RULE]));
      }
    }
    setValidationError(null);
    setPolicy(next);
  }

  function submit() {
    let rules: QuotaRule[] = [];
    if (policy === "custom") {
      const parsed = parseQuotaRules(rulesText);
      if (parsed === null) {
        setValidationError(t(RULE_ERROR_KEYS[rulesText.trim() === "" ? "empty" : "limit"]));
        return;
      }
      const error = validateQuotaRules(parsed);
      if (error) {
        setValidationError(t(RULE_ERROR_KEYS[error]));
        return;
      }
      rules = parsed;
    }
    const rpmValue = parseRate(rpm);
    const tpmValue = parseRate(tpm);
    const maxParallelValue = parseRate(maxParallel);
    if (rpmValue === null || tpmValue === null || maxParallelValue === null) {
      setValidationError(t("user.summary.validation.rate"));
      return;
    }
    setValidationError(null);
    save.mutate({ rules, rpm: rpmValue, tpm: tpmValue, maxParallel: maxParallelValue });
  }

  return (
    <Drawer
      open
      title={t("user.summary.editQuota")}
      onClose={onClose}
      footer={
        <>
          <Button theme="default" variant="outline" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button theme="primary" onClick={submit} disabled={save.isPending} tag="button">
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <Field label={t("user.summary.quotaPolicy")}>
          <Select
            value={policy}
            onChange={(value) => changePolicy(value as QuotaPolicy)}
            options={[
              { value: "inherit", label: t("user.summary.policy.inherit") },
              { value: "custom", label: t("user.summary.policy.custom"), disabled: source === "unknown" },
              { value: "unlimited", label: t("user.summary.policy.unlimited") },
            ]}
            popupProps={{ destroyOnClose: true }}
          />
        </Field>
        {source === "unknown" ? (
          <p role="status" className="text-xs text-amber-700">
            {t("user.summary.inheritedUnavailable")}
          </p>
        ) : null}
        {policy === "inherit" ? (
          <p className="text-xs text-slate-500">{t("user.summary.policy.inheritHint")}</p>
        ) : null}
        {policy === "unlimited" ? (
          <p className="text-xs text-slate-500">{copy.unlimitedPolicyHint}</p>
        ) : null}
        {policy === "custom" ? (
          <div>
            <div className="mb-1 text-sm font-medium text-slate-700">{t("user.summary.rules")}</div>
            <QuotaRuleEditor
              detailed
              emptyHint={t("user.summary.validation.empty")}
              value={rulesText}
              onChange={(next) => {
                setRulesText(next);
                setValidationError(null);
              }}
            />
            <p className="mt-1 text-xs text-slate-500">{t("user.summary.quotaCustomHint")}</p>
          </div>
        ) : null}
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label={t("user.summary.rpm")}>
            <Input type="number" value={rpm} onChange={(value) => setRpm(value)} />
          </Field>
          <Field label={t("user.summary.tpm")}>
            <Input type="number" value={tpm} onChange={(value) => setTpm(value)} />
          </Field>
          <Field label={t("user.summary.maxParallel")}>
            <Input
              type="number"
              value={maxParallel}
              onChange={(value) => setMaxParallel(value)}
            />
          </Field>
        </div>
        {validationError ? (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {validationError}
          </p>
        ) : null}
        {save.error ? (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {save.error.message}
          </p>
        ) : null}
      </div>
    </Drawer>
  );
}
