import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import type { ApiKey, ServiceModel } from "@/api/types";
import { QuotaRuleEditor } from "@/components/QuotaRuleEditor";
import { ConfirmDialog, Drawer } from "@/components/ui/Overlay";
import { Badge, Button, Field, Input, Select, Switch } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { api } from "@/lib/api";
import {
  classifyAssistantError,
  getAssistantConfig,
  getAssistantKey,
  saveAssistantConfig,
  updateAssistantKey,
  type AssistantConfig,
  type AssistantConfigInput,
  type AssistantKeyUpdateInput,
} from "@/lib/assistantApi";
import { formatDateTime } from "@/lib/format";
import {
  AlertIcon,
  BanIcon,
  CheckIcon,
  ExternalLinkIcon,
  InfoIcon,
  PencilIcon,
  RefreshIcon,
} from "./icons";

export interface SettingsDrawerProps {
  open: boolean;
  onClose: () => void;
  onConfigChanged?: (config: AssistantConfig) => void;
}

interface FormState {
  enabled: boolean;
  service_model_id: number;
  reviewer_service_model_id: number;
  risk_threshold: number;
  approval_timeout_seconds: number;
}

interface FieldErrorState {
  assistantModel?: string;
  risk?: string;
  timeout?: string;
}

const FIELD_IDS = {
  assistantModel: "assistant-settings-model",
  risk: "assistant-settings-risk",
  timeout: "assistant-settings-timeout",
} as const;

function configInputFrom(config: AssistantConfig, rebuild: boolean): AssistantConfigInput {
  return {
    enabled: config.enabled,
    service_model_id: config.service_model_id,
    reviewer_service_model_id: config.reviewer_service_model_id,
    risk_threshold: config.risk_threshold,
    approval_timeout_seconds: config.approval_timeout_seconds,
    rebuild_internal_key: rebuild,
  };
}

function keyStatusKey(status: string): MessageKey {
  switch (status) {
    case "ready":
      return "assistant.settings.keyStatusReady";
    case "missing":
      return "assistant.settings.keyStatusMissing";
    case "disabled":
      return "assistant.settings.keyStatusDisabled";
    case "expired":
      return "assistant.settings.keyStatusExpired";
    case "owner_disabled":
      return "assistant.settings.keyStatusOwnerDisabled";
    default:
      return "assistant.settings.keyStatusNotReady";
  }
}

function modelLabel(model: ServiceModel): string {
  return `${model.name} (#${model.id})`;
}

/** SettingsDrawer 包含对话模型、助手专用 API Key 与启用/审批设置三块配置。 */
export function SettingsDrawer({ open, onClose, onConfigChanged }: SettingsDrawerProps) {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const configQuery = useQuery({
    queryKey: ["assistant-config"],
    queryFn: getAssistantConfig,
    enabled: open,
  });
  const modelsQuery = useQuery({
    queryKey: ["service-models"],
    queryFn: () => api<{ service_models: ServiceModel[] }>("/admin/service-models"),
    enabled: open,
  });
  const config = configQuery.data;
  const keyId = config?.internal_key?.id ?? 0;
  const keyQuery = useQuery({
    queryKey: ["assistant-key", keyId],
    queryFn: () => getAssistantKey(keyId),
    enabled: open && keyId > 0,
  });

  const [form, setForm] = useState<FormState | null>(null);
  const [fieldErrors, setFieldErrors] = useState<FieldErrorState>({});
  const [notice, setNotice] = useState("");
  const [errorText, setErrorText] = useState("");
  const [regenerateOpen, setRegenerateOpen] = useState(false);
  const [keyEditOpen, setKeyEditOpen] = useState(false);

  useEffect(() => {
    if (!open) return;
    setNotice("");
    setErrorText("");
    setFieldErrors({});
  }, [open]);

  useEffect(() => {
    if (!config) return;
    setForm({
      enabled: config.enabled,
      service_model_id: config.service_model_id,
      reviewer_service_model_id: config.reviewer_service_model_id,
      risk_threshold: config.risk_threshold,
      approval_timeout_seconds: config.approval_timeout_seconds,
    });
    setFieldErrors({});
  }, [open, config?.version, config?.updated_at]);

  useEffect(() => {
    const targetId = fieldErrors.assistantModel
      ? FIELD_IDS.assistantModel
      : fieldErrors.risk
        ? FIELD_IDS.risk
        : fieldErrors.timeout
          ? FIELD_IDS.timeout
          : "";
    if (targetId) document.getElementById(targetId)?.focus();
  }, [fieldErrors]);

  function updateForm(patch: Partial<FormState>, field?: keyof FieldErrorState) {
    setForm((current) => (current ? { ...current, ...patch } : current));
    if (!field) return;
    setFieldErrors((current) => {
      if (!current[field]) return current;
      const next = { ...current };
      delete next[field];
      return next;
    });
  }

  const configMutation = useMutation({
    mutationFn: (vars: { input: AssistantConfigInput; notice: MessageKey }) => saveAssistantConfig(vars.input),
    onSuccess: (data, vars) => {
      queryClient.setQueryData(["assistant-config"], data);
      void queryClient.invalidateQueries({ queryKey: ["assistant-key"] });
      setNotice(t(vars.notice));
      setErrorText("");
      setFieldErrors({});
      onConfigChanged?.(data);
    },
    onError: (err) => {
      const info = classifyAssistantError(err);
      setErrorText(t(info.key, info.detail ? { detail: info.detail } : undefined));
    },
  });

  const models = modelsQuery.data?.service_models ?? [];
  const chatModels = models.filter((model) => model.mode === "chat" && model.enabled);
  const reviewerModels = chatModels.filter((model) => model.reviewer_compatible === true);
  const decisionModels = models.filter((model) => model.mode === "decisions" && model.enabled);
  const reviewerCandidates = [...reviewerModels, ...decisionModels];
  const selectedAssistantModel = models.find((model) => model.id === form?.service_model_id);
  const assistantReviewerIncompatible = Boolean(
    selectedAssistantModel && selectedAssistantModel.reviewer_compatible !== true,
  );
  const serviceName = config?.service_model_name || (config?.service_model_id ? `#${config.service_model_id}` : "");
  const statusModelLabel = config?.service_model_name
    ? config.service_model_id
      ? `${config.service_model_name} (#${config.service_model_id})`
      : config.service_model_name
    : serviceName || t("assistant.top.notConfigured");
  const reviewerName =
    config?.reviewer_service_model_name ||
    (config?.reviewer_service_model_id ? `#${config.reviewer_service_model_id}` : "");

  function saveForm() {
    if (!config || !form) return;
    const nextErrors: FieldErrorState = {};
    if (!form.service_model_id) nextErrors.assistantModel = t("assistant.settings.validationModel");
    if (!Number.isInteger(form.risk_threshold) || form.risk_threshold < 0 || form.risk_threshold > 100) {
      nextErrors.risk = t("assistant.settings.validationRisk");
    }
    if (
      !Number.isInteger(form.approval_timeout_seconds) ||
      form.approval_timeout_seconds < 30 ||
      form.approval_timeout_seconds > 1800
    ) {
      nextErrors.timeout = t("assistant.settings.validationTimeout");
    }
    setFieldErrors(nextErrors);
    if (Object.keys(nextErrors).length > 0) {
      setNotice("");
      setErrorText(t("assistant.settings.validationSummary"));
      return;
    }
    setErrorText("");
    setNotice("");
    configMutation.mutate({
      input: {
        enabled: form.enabled,
        service_model_id: form.service_model_id,
        reviewer_service_model_id: form.reviewer_service_model_id,
        risk_threshold: form.risk_threshold,
        approval_timeout_seconds: form.approval_timeout_seconds,
        rebuild_internal_key: false,
      },
      notice: "assistant.settings.savedQuota",
    });
  }

  const key = config?.internal_key;
  const ownerLabel = key?.owner_username || (key?.owner_id ? `#${key.owner_id}` : t("assistant.settings.keyOwnerUnknown"));
  const updatedBy = config?.updated_by_username || (config?.updated_by ? `#${config.updated_by}` : "");
  const lastSaved =
    config && config.updated_by && config.updated_at
      ? t("assistant.settings.lastSaved", { user: updatedBy, time: formatDateTime(config.updated_at) })
      : t("assistant.settings.lastSavedUnknown");

  const keyBindings = keyQuery.data?.bindings ?? [];
  const bindingIssue = Boolean(
    key && key.id > 0 && !key.ready && (key.ready_reason ?? "").toLowerCase().includes("binding"),
  );

  return (
    <Drawer
      open={open}
      title={t("assistant.settings.title")}
      onClose={onClose}
      footer={
        config && form ? (
          <div className="flex w-full flex-wrap items-center justify-between gap-2">
            <div className="min-w-0 flex-1 space-y-1">
              {notice ? (
                <p role="status" className="text-xs font-medium text-emerald-700">
                  {notice}
                </p>
              ) : null}
              {errorText ? (
                <p role="alert" className="text-xs font-medium text-red-600">
                  {errorText}
                </p>
              ) : null}
            </div>
            <Button className="min-h-11 px-4" onClick={() => saveForm()} disabled={configMutation.isPending}>
              {t("assistant.settings.save")}
            </Button>
          </div>
        ) : undefined
      }
    >
      {configQuery.isLoading ? (
        <div className="space-y-3" aria-busy="true">
          <p className="text-sm text-slate-500">{t("assistant.settings.loading")}</p>
          <div className="h-20 rounded-xl bg-surface-muted motion-safe:animate-pulse" />
          <div className="h-32 rounded-xl bg-surface-muted motion-safe:animate-pulse" />
        </div>
      ) : configQuery.isError ? (
        <div className="space-y-2">
          <p role="alert" className="text-sm text-red-600">
            {t("assistant.settings.loadFailed")}
          </p>
          <Button variant="secondary" className="min-h-11" onClick={() => void configQuery.refetch()}>
            {t("assistant.settings.retry")}
          </Button>
        </div>
      ) : !config || !form ? null : (
        <div className="space-y-4">
          <section className="rounded-xl border border-line bg-surface-muted/40 p-4">
            <div className="flex flex-wrap items-start justify-between gap-2">
              <div className="min-w-0">
                <h3 className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                  {t("assistant.settings.statusTitle")}
                </h3>
                <p className="mt-1 break-words text-sm font-semibold text-slate-900">
                  {statusModelLabel}
                </p>
              </div>
              {config.enabled ? (
                config.ready ? (
                  <Badge tone="green">
                    <CheckIcon className="h-3 w-3 shrink-0" />
                    {t("assistant.top.ready")}
                  </Badge>
                ) : (
                  <Badge tone="amber">
                    <AlertIcon className="h-3 w-3 shrink-0" />
                    {t("assistant.top.notReady")}
                  </Badge>
                )
              ) : (
                <Badge tone="red">
                  <BanIcon className="h-3 w-3 shrink-0" />
                  {t("assistant.top.disabled")}
                </Badge>
              )}
            </div>
            <p className="mt-2 text-xs leading-relaxed text-slate-600">{t("assistant.settings.globalNote")}</p>
            <p className="mt-1 text-xs text-slate-500">{lastSaved}</p>
            {!config.ready ? (
              <p className="mt-2 rounded-lg border border-amber-200 bg-amber-50/60 px-2.5 py-1.5 text-xs font-medium text-amber-800">
                {t("assistant.settings.readyReason", { reason: config.ready_reason || config.service_model_problem || "" })}
              </p>
            ) : null}
          </section>

          {!config.ready ? (
            <section
              aria-label={t("assistant.settings.configGuideTitle")}
              className="rounded-xl border border-amber-200 bg-amber-50/50 p-4 text-xs text-amber-900"
            >
              <h3 className="flex items-center gap-1.5 font-semibold">
                <InfoIcon className="h-3.5 w-3.5 shrink-0" />
                {t("assistant.settings.configGuideTitle")}
              </h3>
              <ol className="mt-2 list-decimal space-y-1 pl-4">
                <li>{t("assistant.settings.configGuideStep1")}</li>
                <li>{t("assistant.settings.configGuideStep2")}</li>
                <li>{t("assistant.settings.configGuideStep3")}</li>
                <li>{t("assistant.settings.configGuideStep4")}</li>
              </ol>
              <p className="mt-2">
                <a href="/ui/service-models" className="inline-flex min-h-9 items-center underline">
                  {t("assistant.settings.guideLinks")}
                </a>
              </p>
            </section>
          ) : null}

          <section className="space-y-3 rounded-xl border border-line bg-surface p-4 shadow-sm">
            <h3 className="text-sm font-semibold text-slate-900">{t("assistant.settings.chatSection")}</h3>
            {modelsQuery.isError ? (
              <div className="space-y-1.5 text-xs text-red-700">
                <p role="alert">{t("assistant.settings.modelsLoadFailed")}</p>
                <Button variant="secondary" className="min-h-11" onClick={() => void modelsQuery.refetch()}>
                  {t("assistant.settings.retry")}
                </Button>
              </div>
            ) : null}
            <Field
              label={t("assistant.settings.assistantModel")}
              hint={t("assistant.settings.assistantModelHint")}
              error={fieldErrors.assistantModel}
            >
              <Select
                id={FIELD_IDS.assistantModel}
                className="h-11"
                aria-label={t("assistant.settings.assistantModel")}
                aria-invalid={Boolean(fieldErrors.assistantModel)}
                value={form.service_model_id}
                onChange={(event) => updateForm({ service_model_id: Number(event.target.value) }, "assistantModel")}
              >
                <option value={0}>{t("common.select")}</option>
                {form.service_model_id > 0 && !chatModels.some((model) => model.id === form.service_model_id) ? (
                  <option value={form.service_model_id} disabled>
                    {serviceName} ({t("assistant.top.notReady")})
                  </option>
                ) : null}
                {chatModels.map((model) => (
                  <option key={model.id} value={model.id}>
                    {modelLabel(model)}
                  </option>
                ))}
              </Select>
            </Field>
            {!config.service_model_valid && (config.service_model_name || config.service_model_id) ? (
              <p className="text-xs font-medium text-red-600">
                {t("assistant.settings.assistantModelProblem", { problem: config.service_model_problem || "invalid" })}
              </p>
            ) : null}

            <Field label={t("assistant.settings.reviewerModel")} hint={t("assistant.settings.reviewerProtocolNote")}>
              <Select
                className="h-11"
                aria-label={t("assistant.settings.reviewerModel")}
                value={form.reviewer_service_model_id}
                onChange={(event) => updateForm({ reviewer_service_model_id: Number(event.target.value) })}
              >
                <option value={0}>{t("assistant.settings.reviewerSame")}</option>
                {form.reviewer_service_model_id > 0 &&
                !reviewerCandidates.some((model) => model.id === form.reviewer_service_model_id) ? (
                  <option value={form.reviewer_service_model_id} disabled>
                    {reviewerName} ({t("assistant.top.notReady")})
                  </option>
                ) : null}
                <optgroup label={t("assistant.settings.reviewerGroupLLM")}>
                  {reviewerModels.map((model) => (
                    <option key={model.id} value={model.id}>
                      {modelLabel(model)}
                    </option>
                  ))}
                </optgroup>
                <optgroup label={t("assistant.settings.reviewerGroupDecision")}>
                  {decisionModels.map((model) => (
                    <option key={model.id} value={model.id}>
                      {modelLabel(model)}
                    </option>
                  ))}
                </optgroup>
              </Select>
            </Field>
            {form.reviewer_service_model_id === 0 ? (
              <>
                <p className="text-xs font-medium text-amber-700">{t("assistant.settings.reviewerSameWarning")}</p>
                {assistantReviewerIncompatible ? (
                  <p className="text-xs font-medium text-red-600">{t("assistant.settings.reviewerSameIncompatible")}</p>
                ) : null}
              </>
            ) : null}
            {config.reviewer_service_model_valid ? null : (
              <p className="text-xs text-red-600">
                {t("assistant.settings.reviewerModelProblem", {
                  problem: config.reviewer_service_model_problem || "invalid",
                })}
              </p>
            )}
          </section>

          <section className="space-y-3 rounded-xl border border-line bg-surface p-4 shadow-sm">
            <h3 className="text-sm font-semibold text-slate-900">{t("assistant.settings.safetySection")}</h3>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field
                label={t("assistant.settings.riskThreshold")}
                hint={t("assistant.settings.riskThresholdHint")}
                error={fieldErrors.risk}
              >
                <Input
                  id={FIELD_IDS.risk}
                  className="h-11"
                  type="number"
                  min={0}
                  max={100}
                  aria-label={t("assistant.settings.riskThreshold")}
                  aria-invalid={Boolean(fieldErrors.risk)}
                  value={form.risk_threshold}
                  onChange={(event) => updateForm({ risk_threshold: Number(event.target.value) }, "risk")}
                />
              </Field>
              <Field
                label={t("assistant.settings.approvalTimeout")}
                hint={t("assistant.settings.approvalTimeoutHint")}
                error={fieldErrors.timeout}
              >
                <Input
                  id={FIELD_IDS.timeout}
                  className="h-11"
                  type="number"
                  min={30}
                  max={1800}
                  aria-label={t("assistant.settings.approvalTimeout")}
                  aria-invalid={Boolean(fieldErrors.timeout)}
                  value={form.approval_timeout_seconds}
                  onChange={(event) => updateForm({ approval_timeout_seconds: Number(event.target.value) }, "timeout")}
                />
              </Field>
            </div>

            <label className="flex min-h-11 items-start gap-3 rounded-xl border border-line bg-surface-muted/40 p-3 text-sm">
              <Switch
                className="mt-0.5 h-5 w-5 shrink-0"
                aria-label={t("assistant.settings.enabled")}
                checked={form.enabled}
                onChange={(event) =>
                  setForm((current) => (current ? { ...current, enabled: event.target.checked } : current))
                }
              />
              <span className="min-w-0">
                <span className="block font-medium leading-6 text-slate-800">{t("assistant.settings.enabled")}</span>
                <span className="mt-0.5 block text-xs leading-relaxed text-slate-500">
                  {t("assistant.settings.enabledHint")}
                </span>
              </span>
            </label>
          </section>

          <section className="space-y-3 rounded-xl border border-line bg-surface p-4 shadow-sm">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-sm font-semibold text-slate-900">{t("assistant.settings.keySection")}</h3>
              {key && key.id > 0 ? (
                <Badge tone={key.ready ? "green" : "amber"}>
                  {t(keyStatusKey(key.status))}
                </Badge>
              ) : null}
            </div>
            {key && key.id > 0 && keyQuery.isError ? (
              <div className="space-y-1.5 text-xs text-red-700">
                <p role="alert">{t("assistant.settings.keyLoadFailed")}</p>
                <Button variant="secondary" className="min-h-11" onClick={() => void keyQuery.refetch()}>
                  {t("assistant.settings.retry")}
                </Button>
              </div>
            ) : null}
            {!key || !key.id ? (
              <p className="text-xs text-slate-600">{t("assistant.settings.keyNoKey")}</p>
            ) : (
              <div className="space-y-3 text-xs">
                <dl className="grid gap-x-4 gap-y-3 rounded-xl border border-line bg-surface-muted/40 p-3 sm:grid-cols-2">
                  <div className="min-w-0">
                    <dt className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {t("assistant.settings.keyName")}
                    </dt>
                    <dd className="mt-0.5 break-words font-medium text-slate-800">{key.name}</dd>
                  </div>
                  <div className="min-w-0">
                    <dt className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {t("assistant.settings.keyPrefix")}
                    </dt>
                    <dd className="mt-0.5 break-all font-mono font-medium text-slate-800">{key.prefix}</dd>
                  </div>
                  <div className="min-w-0">
                    <dt className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {t("assistant.settings.keyOwner")}
                    </dt>
                    <dd className="mt-0.5 break-words text-slate-800">
                      {ownerLabel}
                      {key.owner_enabled ? null : (
                        <span className="ml-1 text-red-600">
                          ({t("assistant.settings.keyStatusOwnerDisabled")})
                        </span>
                      )}
                    </dd>
                  </div>
                  <div className="min-w-0">
                    <dt className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {t("assistant.settings.keyEnabled")}
                    </dt>
                    <dd className="mt-0.5 text-slate-800">
                      {key.enabled ? t("common.enabled") : t("common.disabled")}
                    </dd>
                  </div>
                  <div className="min-w-0">
                    <dt className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {t("assistant.settings.keyExpires")}
                    </dt>
                    <dd className="mt-0.5 text-slate-800">
                      {key.expires_at ? formatDateTime(key.expires_at) : t("common.never")}
                    </dd>
                  </div>
                </dl>
                {key.ready_reason ? (
                  <p className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50/60 px-3 py-2 text-amber-900">
                    <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                    <span>
                      <span className="block font-medium">{t("assistant.settings.keyNotReady")}</span>
                      <span className="mt-0.5 block">
                        {t("assistant.settings.keyReason", { reason: key.ready_reason })}
                      </span>
                    </span>
                  </p>
                ) : null}
                {keyQuery.data ? (
                  <div className="space-y-2 rounded-xl border border-line bg-surface-muted/40 p-3">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="mr-1 text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                        {t("assistant.settings.keyRateLimits")}
                      </span>
                      {(
                        [
                          [t("key.rpm"), keyQuery.data.rpm_limit ?? 0],
                          [t("key.tpm"), keyQuery.data.tpm_limit ?? 0],
                          [t("assistant.settings.keyMaxParallel"), keyQuery.data.max_parallel_requests ?? 0],
                          [t("assistant.settings.keyMaxTokens"), keyQuery.data.max_tokens ?? 0],
                        ] as Array<[string, number]>
                      ).map(([label, value]) => (
                        <span
                          key={label}
                          className="rounded-md border border-line bg-surface px-1.5 py-0.5 text-[11px] text-slate-700"
                        >
                          {label} {value}
                        </span>
                      ))}
                    </div>
                    <p className="break-all">
                      <span className="text-slate-500">{t("assistant.settings.keyQuota")}:</span>{" "}
                      <span className="font-mono">{keyQuery.data.token_quota_rules || "—"}</span>
                    </p>
                    <p>
                      <span className="text-slate-500">{t("assistant.settings.keyBindings")}:</span>{" "}
                      {keyBindings.length === 0
                        ? "—"
                        : keyBindings
                            .map((binding) =>
                              binding.service_model_id === 0
                                ? t("assistant.settings.keyAllModels")
                                : binding.name,
                            )
                            .join(", ")}
                    </p>
                  </div>
                ) : null}
                <p className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50/60 px-3 py-2 text-amber-900">
                  <InfoIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                  <span>
                    {t("assistant.settings.keyPictureNote")} {t("assistant.settings.keyQuotaNote")}
                  </span>
                </p>
                <div className="flex flex-wrap gap-2">
                  <Button variant="secondary" size="sm" className="min-h-11" onClick={() => setKeyEditOpen(true)}>
                    <PencilIcon className="h-4 w-4 shrink-0" />
                    {t("assistant.settings.keyEdit")}
                  </Button>
                  <Button
                    variant="secondary"
                    size="sm"
                    className="min-h-11"
                    onClick={() => setRegenerateOpen(true)}
                    disabled={configMutation.isPending}
                  >
                    <RefreshIcon className="h-4 w-4 shrink-0" />
                    {t("assistant.settings.keyRegenerate")}
                  </Button>
                  {bindingIssue ? (
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11"
                      onClick={() =>
                        configMutation.mutate({
                          input: configInputFrom(config, false),
                          notice: "assistant.settings.keyFixBindingDone",
                        })
                      }
                      disabled={configMutation.isPending}
                    >
                      {t("assistant.settings.keyFixBinding")}
                    </Button>
                  ) : null}
                  <a
                    href="/ui/keys"
                    className="inline-flex min-h-11 items-center gap-1.5 rounded-lg border border-line bg-surface px-2.5 text-xs font-medium text-slate-700 hover:bg-surface-hover"
                  >
                    <ExternalLinkIcon className="h-4 w-4 shrink-0" />
                    {t("assistant.settings.keyViewInKeys")}
                  </a>
                </div>
              </div>
            )}
            <p className="text-xs leading-relaxed text-slate-500">
              {t("assistant.settings.keyBindingsRequiredNote")}
            </p>
          </section>

          <ConfirmDialog
            open={regenerateOpen}
            title={t("assistant.settings.keyRegenerateConfirmTitle")}
            description={t("assistant.settings.keyRegenerateConfirmText")}
            confirmLabel={t("assistant.settings.keyRegenerateConfirm")}
            busy={configMutation.isPending}
            onCancel={() => setRegenerateOpen(false)}
            onConfirm={() => {
              setRegenerateOpen(false);
              configMutation.mutate({
                input: configInputFrom(config, true),
                notice: "assistant.settings.keyRegenerateDone",
              });
            }}
          />

          {keyEditOpen && keyQuery.data ? (
            <KeyEditDrawer
              apiKey={keyQuery.data}
              models={models}
              onClose={() => setKeyEditOpen(false)}
              onSaved={() => {
                setKeyEditOpen(false);
                setNotice(t("assistant.settings.keySaved"));
                setErrorText("");
                void queryClient.invalidateQueries({ queryKey: ["assistant-key", keyQuery.data?.id] });
                void queryClient.invalidateQueries({ queryKey: ["assistant-config"] });
                void queryClient.invalidateQueries({ queryKey: ["keys"] });
              }}
            />
          ) : null}
        </div>
      )}
    </Drawer>
  );
}

function KeyEditDrawer({
  apiKey,
  models,
  onClose,
  onSaved,
}: {
  apiKey: ApiKey;
  models: ServiceModel[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const { t } = useI18n();
  const [name, setName] = useState(apiKey.name);
  const [enabled, setEnabled] = useState(apiKey.enabled);
  const [expiresAt, setExpiresAt] = useState<string | null>(apiKey.expires_at ?? null);
  const [rpm, setRpm] = useState(apiKey.rpm_limit ?? 0);
  const [tpm, setTpm] = useState(apiKey.tpm_limit ?? 0);
  const [maxParallel, setMaxParallel] = useState(apiKey.max_parallel_requests ?? 0);
  const [maxTokens, setMaxTokens] = useState(apiKey.max_tokens ?? 0);
  const [quotaRules, setQuotaRules] = useState(apiKey.token_quota_rules ?? "");
  const [bindingIds, setBindingIds] = useState<number[]>((apiKey.bindings ?? []).map((b) => b.service_model_id));
  const [errorText, setErrorText] = useState("");
  const allModels = bindingIds.includes(0);

  const save = useMutation({
    mutationFn: (input: AssistantKeyUpdateInput) => updateAssistantKey(apiKey.id, input),
    onSuccess: () => onSaved(),
    onError: (err) => {
      const info = classifyAssistantError(err);
      setErrorText(t(info.key, info.key === "assistant.err.validation" ? { detail: info.detail || "" } : undefined));
    },
  });

  function toggleBinding(id: number) {
    if (id === 0) {
      setBindingIds(allModels ? [] : [0]);
      return;
    }
    setBindingIds((current) => {
      const positive = current.filter((value) => value > 0);
      return positive.includes(id) ? positive.filter((value) => value !== id) : [...positive, id];
    });
  }

  function submit() {
    if (name.trim() === "") {
      setErrorText(t("assistant.settings.keyEditorNameRequired"));
      return;
    }
    const numbers = [rpm, tpm, maxParallel, maxTokens];
    if (numbers.some((value) => !Number.isFinite(value) || !Number.isInteger(value) || value < 0)) {
      setErrorText(t("assistant.settings.keyEditorNumber"));
      return;
    }
    setErrorText("");
    save.mutate({
      name: name.trim(),
      enabled,
      expires_at: expiresAt,
      rpm_limit: rpm,
      tpm_limit: tpm,
      max_parallel_requests: maxParallel,
      max_tokens: maxTokens,
      token_quota_rules: quotaRules,
      bindings: bindingIds.map((service_model_id) => ({ service_model_id })),
      model_rpm_limit: { ...(apiKey.model_rpm_limit ?? {}) },
      model_tpm_limit: { ...(apiKey.model_tpm_limit ?? {}) },
    });
  }

  return (
    <Drawer
      open
      title={t("assistant.settings.keyEditorTitle")}
      onClose={onClose}
      footer={
        <>
          <Button variant="secondary" className="min-h-11" onClick={onClose}>
            {t("assistant.cancel")}
          </Button>
          <Button className="min-h-11" onClick={submit} disabled={save.isPending}>
            {t("assistant.settings.keyEditorSave")}
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <Field label={t("key.name")}>
          <Input
            className="h-11"
            aria-label={t("key.name")}
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </Field>
        <label className="flex min-h-11 items-center gap-3 rounded-xl border border-line bg-surface-muted/40 p-3 text-sm">
          <Switch
            className="h-5 w-5 shrink-0"
            aria-label={t("assistant.settings.keyEnabled")}
            checked={enabled}
            onChange={(event) => setEnabled(event.target.checked)}
          />
          <span className="font-medium text-slate-800">{t("assistant.settings.keyEnabled")}</span>
        </label>
        <Field label={t("key.expiresAt")}>
          <Input
            className="h-11"
            type="date"
            aria-label={t("key.expiresAt")}
            value={expiresAt ? expiresAt.slice(0, 10) : ""}
            onChange={(event) => setExpiresAt(event.target.value ? event.target.value + "T00:00:00Z" : null)}
          />
        </Field>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("key.rpm")}>
            <Input
              className="h-11"
              type="number"
              min={0}
              aria-label={t("key.rpm")}
              value={rpm}
              onChange={(event) => setRpm(Number(event.target.value))}
            />
          </Field>
          <Field label={t("key.tpm")}>
            <Input
              className="h-11"
              type="number"
              min={0}
              aria-label={t("key.tpm")}
              value={tpm}
              onChange={(event) => setTpm(Number(event.target.value))}
            />
          </Field>
          <Field label={t("assistant.settings.keyMaxParallel")}>
            <Input
              className="h-11"
              type="number"
              min={0}
              aria-label={t("assistant.settings.keyMaxParallel")}
              value={maxParallel}
              onChange={(event) => setMaxParallel(Number(event.target.value))}
            />
          </Field>
          <Field label={t("assistant.settings.keyMaxTokens")}>
            <Input
              className="h-11"
              type="number"
              min={0}
              aria-label={t("assistant.settings.keyMaxTokens")}
              value={maxTokens}
              onChange={(event) => setMaxTokens(Number(event.target.value))}
            />
          </Field>
        </div>
        <div className="space-y-2 rounded-xl border border-line bg-surface-muted/30 p-3.5">
          <div className="text-sm font-medium text-slate-800">{t("assistant.settings.keyQuota")}</div>
          <QuotaRuleEditor value={quotaRules} onChange={setQuotaRules} />
        </div>
        <div className="space-y-2 rounded-xl border border-line bg-surface-muted/30 p-3.5">
          <div className="text-sm font-medium text-slate-800">{t("assistant.settings.keyBindings")}</div>
          <p className="text-xs leading-relaxed text-slate-500">{t("assistant.settings.keyBindingsRequiredNote")}</p>
          <label className="flex min-h-11 items-center gap-2.5 text-sm">
            <input
              className="h-5 w-5 shrink-0 accent-blue-600"
              type="checkbox"
              aria-label={t("assistant.settings.keyAllModels")}
              checked={allModels}
              onChange={() => toggleBinding(0)}
            />
            <span>{t("assistant.settings.keyAllModels")}</span>
          </label>
          {(apiKey.bindings ?? []).length === 0 && (bindingIds.length === 0) ? (
            <p className="text-xs text-slate-500">{t("key.noModels")}</p>
          ) : null}
          <div className="max-h-64 space-y-1 overflow-y-auto rounded-lg border border-line bg-surface p-2">
            {models.map((model) => (
              <label key={model.id} className="flex min-h-11 items-center gap-2.5 text-sm">
                <input
                  className="h-5 w-5 shrink-0 accent-blue-600"
                  type="checkbox"
                  aria-label={model.name}
                  checked={bindingIds.includes(model.id)}
                  disabled={allModels}
                  onChange={() => toggleBinding(model.id)}
                />
                <span>{model.name}</span>
                {model.enabled === false ? (
                  <span className="text-xs text-slate-500">{t("common.disabled")}</span>
                ) : null}
              </label>
            ))}
          </div>
        </div>
        {errorText ? (
          <p role="alert" className="text-xs font-medium text-red-700">
            {errorText}
          </p>
        ) : null}
      </div>
    </Drawer>
  );
}
