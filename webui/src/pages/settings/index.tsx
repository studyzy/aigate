import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";

import type { QuotaUnit, Settings } from "@/api/types";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { QueryError } from "@/components/ui/QueryError";
import { useToast } from "@/components/ui/Toast";
import { Button, Field, Input, PageHeader, Select, Spinner, Switch } from "@/components/ui/primitives";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { useOptionalAuth } from "@/lib/auth";

import { AgentIdentificationTab } from "./AgentIdentificationTab";
import { AgentProxyTab } from "./AgentProxyTab";
import { SessionIdentificationTab } from "./SessionIdentificationTab";

// CURRENCY_OPTIONS 是常见 ISO 4217 结算币种选项。
const CURRENCY_OPTIONS = ["CNY", "USD", "HKD", "EUR", "GBP", "JPY", "SGD", "AUD", "CAD", "KRW"];

type SettingsTab = "general" | "agent-identification" | "session-identification" | "agent-proxy" | "email" | "oidc";

const SETTINGS_TABS = [
  { key: "general", labelKey: "settings.tab.general" },
  { key: "agent-identification", labelKey: "settings.tab.agentIdentification" },
  { key: "session-identification", labelKey: "settings.tab.sessionIdentification" },
  { key: "agent-proxy", labelKey: "settings.tab.agentProxy" },
  { key: "email", labelKey: "settings.tab.email" },
  { key: "oidc", labelKey: "settings.tab.oidc" },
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

const EMAIL_KEYS = [
  "smtp_host",
  "smtp_port",
  "smtp_username",
  "smtp_security",
  "smtp_from",
  "public_base_url",
] as const satisfies readonly (keyof Settings)[];

const OIDC_KEYS = [
  "oidc_enabled",
  "oidc_display_name",
  "oidc_issuer_url",
  "oidc_client_id",
] as const satisfies readonly (keyof Settings)[];

type FormTab = "general" | "email" | "oidc";
// SettingsUpdatePayload 对齐 PUT /admin/settings：不回传只读的 *_set 标记。
type SettingsUpdatePayload = Partial<Omit<Settings, "smtp_password_set" | "oidc_client_secret_set">> & {
  smtp_password?: string;
  oidc_client_secret?: string;
};
type SaveVariables = { tab: FormTab; payload: SettingsUpdatePayload };

function tabKeys(tab: FormTab): readonly (keyof Settings)[] {
  if (tab === "general") return GENERAL_KEYS;
  if (tab === "email") return EMAIL_KEYS;
  return OIDC_KEYS;
}

// tabPayload 只构造当前 Tab 的字段子集；密码/密钥仅在对应 Tab 且输入非空时附带。
function tabPayload(
  tab: FormTab,
  form: Settings,
  smtpPassword: string,
  oidcClientSecret: string,
): SettingsUpdatePayload {
  const payload: SettingsUpdatePayload = {};
  const record = payload as Record<string, unknown>;
  for (const key of tabKeys(tab)) record[key] = form[key];
  if (tab === "email" && smtpPassword !== "") payload.smtp_password = smtpPassword;
  if (tab === "oidc" && oidcClientSecret !== "") payload.oidc_client_secret = oidcClientSecret;
  return payload;
}

// restoreTabFields 只把当前 Tab 的字段从已保存数据拷回 form，保留其他 Tab 的草稿。
function restoreTabFields(tab: FormTab, form: Settings, saved: Settings | undefined): Settings {
  if (!saved) return form;
  const next = { ...form };
  const record = next as Record<string, unknown>;
  for (const key of tabKeys(tab)) record[key] = saved[key];
  return next;
}

export function SettingsPage() {
  const { t } = useI18n();
  const toast = useToast();
  const me = useOptionalAuth();
  const [searchParams, setSearchParams] = useSearchParams();
  const query = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });
  const [form, setForm] = useState<Settings | null>(null);
  const [smtpPassword, setSmtpPassword] = useState("");
  const [oidcClientSecret, setOidcClientSecret] = useState("");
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

  // 只把本次保存 Tab 的字段合并回 form，其他 Tab 的未保存草稿保持不动。
  // 通过 vars.tab 记录保存发起时的 Tab，避免飞行中切 Tab 误清密码或合并错字段。
  const save = useApiMutation<Settings, SaveVariables>([["settings"]], ({ payload }) =>
    api<Settings>("/admin/settings", { method: "PUT", body: JSON.stringify(payload) }), {
    onSuccess: (data, vars) => {
      const keys: readonly (keyof Settings)[] =
        vars.tab === "general"
          ? GENERAL_KEYS
          : vars.tab === "email"
            ? [...EMAIL_KEYS, "smtp_password_set"]
            : [...OIDC_KEYS, "oidc_client_secret_set"];
      setForm((prev) => {
        if (!prev) return data;
        const next = { ...prev };
        const record = next as Record<string, unknown>;
        for (const key of keys) record[key] = data[key];
        return next;
      });
      if (vars.tab === "email") setSmtpPassword("");
      if (vars.tab === "oidc") setOidcClientSecret("");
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
  const formTab: FormTab = tab === "email" ? "email" : tab === "oidc" ? "oidc" : "general";

  // 回调地址跟随 public_base_url；未配置公开地址时不展示以 / 开头的相对路径。
  const oidcCallbackUrl = form.public_base_url
    ? `${form.public_base_url.replace(/\/+$/, "")}/api/auth/oidc/callback`
    : "";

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
            <div className="mb-2 text-sm font-medium text-slate-700">{t("settings.scope")}</div>
            <Select value={form.global_quota_scope} onChange={(e) => set("global_quota_scope", e.target.value)}>
              <option value="site">{t("settings.scope.site")}</option>
              <option value="group">{t("settings.scope.group")}</option>
            </Select>
          </div>
          <div className="mt-4 space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <Field label={t("settings.quotaUnit")} hint={t("settings.quotaUnitHint")}>
              <Select
                value={form.quota_unit}
                onChange={(e) => set("quota_unit", e.target.value as QuotaUnit)}
                data-testid="settings-quota-unit"
              >
                <option value="token">{t("quota.unit.token")}</option>
                <option value="cost">{t("quota.unit.cost")}</option>
              </Select>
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
              <Select
                value={form.platform_currency}
                onChange={(e) => set("platform_currency", e.target.value)}
                data-testid="settings-platform-currency"
              >
                {CURRENCY_OPTIONS.map((code) => (
                  <option key={code} value={code}>
                    {code}
                  </option>
                ))}
                {/* 已配置但不常见的币种也要能显示并保存回去，否则一改别处就被压成默认值。 */}
                {CURRENCY_OPTIONS.includes(form.platform_currency) ? null : (
                  <option value={form.platform_currency}>{form.platform_currency}</option>
                )}
              </Select>
            </Field>
            <Field label={t("settings.userKeyLimit")}>
              <Input
                type="number"
                min={0}
                value={form.user_key_limit}
                onChange={(e) => set("user_key_limit", Number(e.target.value))}
              />
            </Field>
          </div>
          <div className="mt-4 space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div>
              <div className="mb-1 text-sm font-medium text-slate-700">{t("settings.costAlert")}</div>
              <p className="text-xs leading-relaxed text-slate-500">{t("settings.costAlertHint")}</p>
            </div>
            <Field label={t("settings.costAlertEnabled")}>
              <Switch
                checked={form.cost_alert_enabled}
                onChange={(e) => set("cost_alert_enabled", e.target.checked)}
                data-testid="settings-cost-alert-enabled"
              />
            </Field>
            <div className="grid gap-4 sm:grid-cols-3">
              <Field label={t("settings.costBurnThreshold")}>
                <Input
                  type="number"
                  min={1}
                  max={100}
                  step={1}
                  value={form.cost_burn_threshold_percent}
                  onChange={(e) => set("cost_burn_threshold_percent", Number(e.target.value))}
                  data-testid="settings-cost-burn-threshold-percent"
                />
              </Field>
              <Field label={t("settings.costSpikeMultiplier")}>
                <Input
                  type="number"
                  min={1}
                  max={1000}
                  step="any"
                  value={form.cost_spike_multiplier}
                  onChange={(e) => set("cost_spike_multiplier", Number(e.target.value))}
                  data-testid="settings-cost-spike-multiplier"
                />
              </Field>
              <Field label={t("settings.costSpikeMinAmount")}>
                <Input
                  type="number"
                  min={0}
                  step={1}
                  value={form.cost_spike_min_amount}
                  onChange={(e) => set("cost_spike_min_amount", Number(e.target.value))}
                  data-testid="settings-cost-spike-min-amount"
                />
              </Field>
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

      {tab === "email" ? (
        <div role="tabpanel" id="settings-panel-email" aria-labelledby="settings-tab-email">
          <div className="space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div className="text-sm font-medium text-slate-700">{t("settings.emailSection")}</div>
            <Field label={t("settings.smtpHost")}>
              <Input
                value={form.smtp_host}
                onChange={(e) => set("smtp_host", e.target.value)}
                data-testid="settings-smtp-host"
              />
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label={t("settings.smtpPort")}>
                <Input
                  type="number"
                  min={0}
                  value={form.smtp_port}
                  onChange={(e) => set("smtp_port", Number(e.target.value))}
                  data-testid="settings-smtp-port"
                />
              </Field>
              <Field label={t("settings.smtpSecurity")}>
                <Select
                  value={form.smtp_security}
                  onChange={(e) => set("smtp_security", e.target.value)}
                  data-testid="settings-smtp-security"
                >
                  <option value="starttls">starttls</option>
                  <option value="tls">tls</option>
                  <option value="none">none</option>
                </Select>
              </Field>
            </div>
            <Field label={t("settings.smtpUsername")}>
              <Input
                value={form.smtp_username}
                onChange={(e) => set("smtp_username", e.target.value)}
                data-testid="settings-smtp-username"
              />
            </Field>
            <Field
              label={t("settings.smtpPassword")}
              hint={form.smtp_password_set ? t("settings.smtpPasswordHint") : undefined}
            >
              <Input
                type="password"
                value={smtpPassword}
                placeholder={t("settings.smtpPasswordHint")}
                onChange={(e) => setSmtpPassword(e.target.value)}
                data-testid="settings-smtp-password"
              />
            </Field>
            <Field label={t("settings.smtpFrom")}>
              <Input
                type="email"
                value={form.smtp_from}
                onChange={(e) => set("smtp_from", e.target.value)}
                data-testid="settings-smtp-from"
              />
            </Field>
            <Field label={t("settings.publicBaseUrl")} hint={t("settings.publicBaseUrlHint")}>
              <Input
                value={form.public_base_url}
                onChange={(e) => set("public_base_url", e.target.value)}
                data-testid="settings-public-base-url"
              />
            </Field>
            <div className="flex flex-wrap items-end gap-2">
              <div className="min-w-[220px] flex-1">
                <Field label={t("settings.testEmailTo")}>
                  <Input
                    type="email"
                    value={testEmailTo}
                    placeholder={me?.email ?? ""}
                    onChange={(e) => setTestEmailTo(e.target.value)}
                    data-testid="settings-test-email-to"
                  />
                </Field>
              </div>
              <Button
                variant="secondary"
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

      {tab === "oidc" ? (
        <div role="tabpanel" id="settings-panel-oidc" aria-labelledby="settings-tab-oidc">
          <div className="space-y-4 rounded-2xl border border-line bg-surface p-5 shadow-card">
            <div className="text-sm font-medium text-slate-700">{t("settings.oidcSection")}</div>
            <Field label={t("settings.oidcEnabled")}>
              <Switch
                checked={form.oidc_enabled}
                onChange={(e) => set("oidc_enabled", e.target.checked)}
                data-testid="settings-oidc-enabled"
              />
            </Field>
            <Field label={t("settings.oidcDisplayName")}>
              <Input
                value={form.oidc_display_name}
                onChange={(e) => set("oidc_display_name", e.target.value)}
                data-testid="settings-oidc-display-name"
              />
            </Field>
            <Field label={t("settings.oidcIssuerUrl")}>
              <Input
                value={form.oidc_issuer_url}
                onChange={(e) => set("oidc_issuer_url", e.target.value)}
                data-testid="settings-oidc-issuer-url"
              />
            </Field>
            <Field label={t("settings.oidcClientId")}>
              <Input
                value={form.oidc_client_id}
                onChange={(e) => set("oidc_client_id", e.target.value)}
                data-testid="settings-oidc-client-id"
              />
            </Field>
            <Field
              label={t("settings.oidcClientSecret")}
              hint={form.oidc_client_secret_set ? t("settings.oidcClientSecretHint") : undefined}
            >
              <Input
                type="password"
                autoComplete="off"
                value={oidcClientSecret}
                onChange={(e) => setOidcClientSecret(e.target.value)}
                data-testid="settings-oidc-client-secret"
              />
            </Field>
            <Field label={t("settings.oidcCallbackUrl")} hint={t("settings.oidcCallbackHint")}>
              <Input readOnly value={oidcCallbackUrl} data-testid="settings-oidc-callback-url" />
            </Field>
          </div>
        </div>
      ) : null}

      {tab !== "agent-identification" && tab !== "session-identification" && tab !== "agent-proxy" ? (
        <div
          className="sticky bottom-0 z-10 mt-6 flex flex-wrap items-center justify-end gap-2 rounded-2xl border border-line bg-surface p-3 shadow-lg"
          data-testid="settings-actions"
        >
          <Button
            variant="secondary"
            onClick={() => {
              setForm((prev) => (prev ? restoreTabFields(formTab, prev, query.data) : prev));
              if (formTab === "email") setSmtpPassword("");
              if (formTab === "oidc") setOidcClientSecret("");
            }}
            disabled={save.isPending}
          >
            {t("common.cancel")}
          </Button>
          <Button
            onClick={() =>
              save.mutate({
                tab: formTab,
                payload: tabPayload(formTab, form, smtpPassword, oidcClientSecret),
              })
            }
            disabled={save.isPending}
          >
            {t("common.save")}
          </Button>
        </div>
      ) : null}
    </section>
  );
}
