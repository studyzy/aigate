import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Button, Input, Select } from "tdesign-react";

import type { QuotaUnit, Settings } from "@/api/types";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { CheckboxField } from "@/components/td/CheckboxField";
import { Field } from "@/components/td/Field";
import { QueryError } from "@/components/ui/QueryError";
import { useToast } from "@/components/ui/Toast";
import { PageHeader, Spinner } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { useOptionalAuth } from "@/lib/auth";

import { AgentIdentificationTab } from "./AgentIdentificationTab";
import { AgentProxyTab } from "./AgentProxyTab";
import { SessionIdentificationTab } from "./SessionIdentificationTab";

// CURRENCY_OPTIONS 是常见 ISO 4217 结算币种选项。
const CURRENCY_OPTIONS = ["CNY", "USD", "HKD", "EUR", "GBP", "JPY", "SGD", "AUD", "CAD", "KRW"];

type SettingsTab = "general" | "agent-identification" | "session-identification" | "agent-proxy";

const SETTINGS_TABS = [
  { key: "general", labelKey: "settings.tab.general" },
  { key: "agent-identification", labelKey: "settings.tab.agentIdentification" },
  { key: "session-identification", labelKey: "settings.tab.sessionIdentification" },
  { key: "agent-proxy", labelKey: "settings.tab.agentProxy" },
] as const;

// 只挑页面真实提供控件的字段键，避免各 Tab 互相覆盖未保存草稿或服务端其他字段。
const GENERAL_KEYS = [
  "global_quota_scope",
  "quota_unit",
  "default_token_quota_rules",
  "global_token_quota_rules",
  "platform_currency",
  "user_key_limit",
  "cost_alert_enabled",
  "cost_burn_threshold_percent",
  "cost_spike_multiplier",
  "cost_spike_min_amount",
] as const satisfies readonly (keyof Settings)[];

// SettingsUpdatePayload 对齐 PUT /admin/settings：仅提交设置页当前提供的字段子集。
type SettingsUpdatePayload = Partial<Settings>;

// restoreTabFields 只把 general 字段从已保存数据拷回 form（其他 Tab 各自管理草稿状态）。
function restoreTabFields(form: Settings, saved: Settings | undefined): Settings {
  if (!saved) return form;
  const next = { ...form };
  const record = next as Record<string, unknown>;
  for (const key of GENERAL_KEYS) record[key] = saved[key];
  return next;
}

// generalPayload 只提交 general 页控件的字段子集，不覆盖其他 Tab 的字段。
function generalPayload(form: Settings): SettingsUpdatePayload {
  const payload: SettingsUpdatePayload = {};
  const record = payload as Record<string, unknown>;
  for (const key of GENERAL_KEYS) record[key] = form[key];
  return payload;
}

export function SettingsPage() {
  const { t } = useI18n();
  const toast = useToast();
  const me = useOptionalAuth();
  const [searchParams, setSearchParams] = useSearchParams();
  const query = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });
  const [form, setForm] = useState<Settings | null>(null);
  const [testEmailTo, setTestEmailTo] = useState("");
  const [sendingTestEmail, setSendingTestEmail] = useState(false);

  const rawTab = searchParams.get("tab");
  const tab: SettingsTab = SETTINGS_TABS.some((item) => item.key === rawTab)
    ? (rawTab as SettingsTab)
    : "general";

  function selectTab(next: SettingsTab) {
    const merged = new URLSearchParams(searchParams);
    merged.set("tab", next);
    setSearchParams(merged, { replace: false });
  }

  // 只在首次拿到数据时回填表单，切 Tab 不重置 form，保留未保存的编辑。
  useEffect(() => {
    if (query.data && form === null) setForm(query.data);
  }, [query.data, form]);

  // 只把本次保存的 general 字段合并回 form，保留其他 Tab 的未保存草稿。
  const save = useApiMutation<Settings, SettingsUpdatePayload>([["settings"]], (payload) =>
    api<Settings>("/admin/settings", { method: "PUT", body: JSON.stringify(payload) }), {
    onSuccess: (data) => {
      setForm((prev) => {
        if (!prev) return data;
        const next = { ...prev };
        const record = next as Record<string, unknown>;
        for (const key of GENERAL_KEYS) record[key] = data[key];
        return next;
      });
      toast(t("common.saved"), "success");
    },
  });

  async function sendTestEmail() {
    if (sendingTestEmail) return;
    setSendingTestEmail(true);
    try {
      await api("/admin/settings/test-email", {
        method: "POST",
        body: JSON.stringify({ to: testEmailTo }),
      });
      toast(t("settings.testEmailSent"), "success");
    } catch (err) {
      const message = err instanceof Error && err.message ? err.message : "";
      toast(message ? `${t("settings.testEmailFailed")}: ${message}` : t("settings.testEmailFailed"));
    } finally {
      setSendingTestEmail(false);
    }
  }

  // 失败必须先于 loading 判断，否则 form 永远为 null，页面会一直转圈。
  if (query.isError) return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  if (!form) return <Spinner label={t("common.loading")} />;

  const set = <K extends keyof Settings>(key: K, value: Settings[K]) => setForm((f) => (f ? { ...f, [key]: value } : f));

  return (
    <section className="max-w-6xl">
      <PageHeader title={t("settings.title")} />
      <div
        role="tablist"
        aria-label={t("settings.title")}
        className="mb-4 flex w-full gap-1 overflow-x-auto rounded-xl border border-line bg-surface p-1 shadow-sm sm:w-fit"
      >
        {SETTINGS_TABS.map((item) => (
          <button
            key={item.key}
            type="button"
            role="tab"
            id={"settings-tab-" + item.key}
            aria-selected={tab === item.key}
            aria-controls={"settings-panel-" + item.key}
            className={
              "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium transition-colors " +
              (tab === item.key
                ? "bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-sm"
                : "text-slate-600 hover:bg-surface-hover hover:text-slate-900")
            }
            onClick={() => selectTab(item.key)}
          >
            {t(item.labelKey)}
          </button>
        ))}
      </div>

      {tab === "general" ? (
        <div role="tabpanel" id="settings-panel-general" aria-labelledby="settings-tab-general">
          <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
            <Field label={t("settings.scope")}>
              <Select
                value={form.global_quota_scope}
                popupProps={{ destroyOnClose: true }}
                options={[
                  { value: "site", label: t("settings.scope.site") },
                  { value: "group", label: t("settings.scope.group") },
                ]}
                onChange={(value) => set("global_quota_scope", String(value))}
              />
            </Field>
          </div>
          <div className="mt-4 space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <Field label={t("settings.quotaUnit")} hint={t("settings.quotaUnitHint")}>
              <div data-testid="settings-quota-unit">
                <Select
                  value={form.quota_unit}
                  popupProps={{ destroyOnClose: true }}
                  options={[
                    { value: "token", label: t("quota.unit.token") },
                    { value: "cost", label: t("quota.unit.cost") },
                  ]}
                  onChange={(value) => set("quota_unit", value as QuotaUnit)}
                />
              </div>
            </Field>
            <div>
              <div className="mb-1 text-sm font-medium text-slate-700">{t("settings.defaultQuota")}</div>
              <QuotaRuleEditor
                value={form.default_token_quota_rules}
                unit={form.quota_unit}
                onChange={(next) => set("default_token_quota_rules", next)}
              />
            </div>
            <div>
              <div className="mb-1 text-sm font-medium text-slate-700">{t("settings.globalQuota")}</div>
              <QuotaRuleEditor
                value={form.global_token_quota_rules}
                unit={form.quota_unit}
                onChange={(next) => set("global_token_quota_rules", next)}
              />
            </div>
            <Field label={t("settings.platformCurrency")} hint={t("settings.platformCurrencyHint")}>
              <div data-testid="settings-platform-currency">
                <Select
                  value={form.platform_currency}
                  popupProps={{ destroyOnClose: true }}
                  options={[
                    ...CURRENCY_OPTIONS.map((code) => ({ value: code, label: code })),
                    // 已配置但不常见的币种也要能显示并保存回去，否则一改别处就被压成默认值。
                    ...(CURRENCY_OPTIONS.includes(form.platform_currency)
                      ? []
                      : [{ value: form.platform_currency, label: form.platform_currency }]),
                  ]}
                  onChange={(value) => set("platform_currency", String(value))}
                />
              </div>
            </Field>
            <Field label={t("settings.userKeyLimit")}>
              <Input
                type="number"
                value={String(form.user_key_limit)}
                onChange={(value) => set("user_key_limit", Number(value))}
              />
            </Field>
          </div>
          <div className="mt-4 space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div>
              <div className="mb-1 text-sm font-medium text-slate-700">{t("settings.costAlert")}</div>
              <p className="text-xs leading-relaxed text-slate-500">{t("settings.costAlertHint")}</p>
            </div>
            <CheckboxField
              label={t("settings.costAlertEnabled")}
              checked={form.cost_alert_enabled}
              onChange={(checked) => set("cost_alert_enabled", checked)}
              testId="settings-cost-alert-enabled"
            />
            <div className="grid gap-4 sm:grid-cols-3">
              <Field label={t("settings.costBurnThreshold")}>
                <Input
                  type="number"
                  value={String(form.cost_burn_threshold_percent)}
                  onChange={(value) => set("cost_burn_threshold_percent", Number(value))}
                  data-testid="settings-cost-burn-threshold-percent"
                />
              </Field>
              <Field label={t("settings.costSpikeMultiplier")}>
                <Input
                  type="number"
                  value={String(form.cost_spike_multiplier)}
                  onChange={(value) => set("cost_spike_multiplier", Number(value))}
                  data-testid="settings-cost-spike-multiplier"
                />
              </Field>
              <Field label={t("settings.costSpikeMinAmount")}>
                <Input
                  type="number"
                  value={String(form.cost_spike_min_amount)}
                  onChange={(value) => set("cost_spike_min_amount", Number(value))}
                  data-testid="settings-cost-spike-min-amount"
                />
              </Field>
            </div>
          </div>
          <div className="mt-4 space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div className="flex flex-wrap items-end gap-2">
              <div className="min-w-[220px] flex-1">
                <Field label={t("settings.testEmailTo")}>
                  <Input
                    autocomplete="email"
                    value={testEmailTo}
                    placeholder={me?.email ?? ""}
                    onChange={(value) => setTestEmailTo(value)}
                    data-testid="settings-test-email-to"
                  />
                </Field>
              </div>
              <Button
                theme="default"
                variant="outline"
                tag="button"
                onClick={() => void sendTestEmail()}
                disabled={sendingTestEmail}
                data-testid="settings-send-test-email"
              >
                {t("settings.sendTestEmail")}
              </Button>
            </div>
          </div>
        </div>
      ) : null}

      {tab === "agent-identification" ? (
        <div role="tabpanel" id="settings-panel-agent-identification" aria-labelledby="settings-tab-agent-identification">
          <AgentIdentificationTab />
        </div>
      ) : null}

      {tab === "session-identification" ? (
        <div
          role="tabpanel"
          id="settings-panel-session-identification"
          aria-labelledby="settings-tab-session-identification"
        >
          <SessionIdentificationTab />
        </div>
      ) : null}

      {tab === "agent-proxy" ? (
        <div role="tabpanel" id="settings-panel-agent-proxy" aria-labelledby="settings-tab-agent-proxy">
          <AgentProxyTab />
        </div>
      ) : null}

      {tab === "general" ? (
        <div
          className="sticky bottom-0 z-10 mt-6 flex flex-wrap items-center justify-end gap-2 rounded-2xl border border-line bg-surface p-3 shadow-lg"
          data-testid="settings-actions"
        >
          <Button
            theme="default"
            variant="outline"
            tag="button"
            onClick={() => {
              setForm((prev) => (prev ? restoreTabFields(prev, query.data) : prev));
            }}
            disabled={save.isPending}
          >
            {t("common.cancel")}
          </Button>
          <Button
            theme="primary"
            tag="button"
            onClick={() => save.mutate(generalPayload(form))}
            disabled={save.isPending}
          >
            {t("common.save")}
          </Button>
        </div>
      ) : null}
    </section>
  );
}
