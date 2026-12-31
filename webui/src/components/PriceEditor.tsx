import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Button, Checkbox, DatePicker, Input, Select } from "tdesign-react";

import type {
  CustomPriceInput,
  PriceBase,
  PriceCorrectionInput,
  PriceCorrectionResp,
  PriceInput,
  ProviderModel,
  ProviderModelPrice,
} from "@/api/types";
import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Field } from "@/components/td/Field";
import { fromPickerValue, toPickerText } from "@/components/td/dateValue";
import { QueryError } from "@/components/ui/QueryError";
import { useToast } from "@/components/ui/Toast";
import { Badge, EmptyState, ErrorText, Spinner } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { api } from "@/lib/api";
import { formatDateTime, toLocalInput } from "@/lib/format";

import { PeakHoursEditor, parsePeakHours } from "./PeakHoursEditor";
import { PriceTierEditor } from "./PriceTierEditor";
import { PriceTierSummary } from "./PriceTierSummary";
import { compileDraft, draftFromPrice, type PriceComponent, type TierDraft } from "./priceTiers";

// CURRENCY_OPTIONS 是计价币种下拉的常见选项；下拉只是便利，服务端只校验三位大写。
const CURRENCY_OPTIONS = ["CNY", "USD", "HKD", "EUR", "GBP", "JPY", "SGD", "AUD", "CAD", "KRW"];

/** CURRENCY_CUSTOM 是币种下拉里「手输」的哨兵值，不是合法币种。 */
const CURRENCY_CUSTOM = "__custom";

/** timestampOf 把 datetime-local 文本解析成毫秒；空文本或非法值返回 NaN。 */
function timestampOf(local: string): number {
  return local ? new Date(local).getTime() : Number.NaN;
}

/** MAX_CUSTOM_UNIT_PRICE_NANOS 是纳元单价的 int64 上限；自定义单价为十进制整数字符串。 */
const MAX_CUSTOM_UNIT_PRICE_NANOS = 9223372036854775807n;

/** parseCustomUnitPrice 校验自定义纳元单价（非负十进制整数且不超 int64），非法返回 null。 */
function parseCustomUnitPrice(raw: string): string | null {
  const text = raw.trim();
  if (!/^\d+$/.test(text)) return null;
  return BigInt(text) > MAX_CUSTOM_UNIT_PRICE_NANOS ? null : text;
}

/** AUDIO_BASE_FIELDS 是 5 个可选音频基础价输入；单位均为纳元，输入为空表示不向后端发送该键。 */
const AUDIO_BASE_FIELDS: ReadonlyArray<{
  key: "input_character_nanos" | "input_audio_nanos" | "output_audio_nanos" | "input_second_nanos" | "output_second_nanos";
  hint: MessageKey;
}> = [
  { key: "input_character_nanos", hint: "price.audio.unit.inputCharacter" },
  { key: "input_audio_nanos", hint: "price.audio.unit.inputAudio" },
  { key: "output_audio_nanos", hint: "price.audio.unit.outputAudio" },
  { key: "input_second_nanos", hint: "price.audio.unit.inputSecond" },
  { key: "output_second_nanos", hint: "price.audio.unit.outputSecond" },
];

type AudioBaseKey = (typeof AUDIO_BASE_FIELDS)[number]["key"];
type AudioBaseValues = Record<AudioBaseKey, string>;

function emptyAudioBase(): AudioBaseValues {
  return {
    input_character_nanos: "",
    input_audio_nanos: "",
    output_audio_nanos: "",
    input_second_nanos: "",
    output_second_nanos: "",
  };
}

function audioBaseFromPrice(base: PriceBase | null | undefined): AudioBaseValues {
  const values = emptyAudioBase();
  if (!base) return values;
  for (const { key } of AUDIO_BASE_FIELDS) {
    const value = base[key] ?? "";
    // 后端响应总会回显全部 9 个 base 键（未配置音频价回显 "0"）；零值按空输入处理，
    // 追加/纠错请求省略未配置的音频键，由后端默认值/继承语义补齐。
    values[key] = value === "0" ? "" : value;
  }
  return values;
}

/** isCustomPassthrough 判断模型是否使用 custom-passthrough 协议（自定义计价走独立表单）。 */
function isCustomPassthrough(model: ProviderModel): boolean {
  return (model.protocol_types ?? []).includes("custom-passthrough");
}

/** isCustomPrice 判断价目快照是否自定义计价；token 价目的 pricing_mode 为空串。 */
function isCustomPrice(price: ProviderModelPrice): boolean {
  return price.pricing_mode === "per_call" || price.pricing_mode === "field";
}

/** CustomPriceSummary 在版本列表展示自定义计价方式、纳元单价与字段路径/聚合方式。 */
function CustomPriceSummary({ price }: { price: ProviderModelPrice }) {
  const { t } = useI18n();
  const fieldMode = price.pricing_mode === "field";
  return (
    <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-600" data-testid="price-row-custom">
      <span>{t(fieldMode ? "price.custom.pricingMode.field" : "price.custom.pricingMode.perCall")}</span>
      <span>{t("price.custom.unitPriceSummary", { price: price.unit_price_nanos })}</span>
      {fieldMode ? (
        <span>
          {t("price.custom.fieldSummary", {
            field: price.usage_field || "—",
            aggregate: t(price.usage_aggregate === "sum" ? "price.custom.aggregate.sum" : "price.custom.aggregate.last"),
          })}
        </span>
      ) : null}
    </div>
  );
}

type PendingSubmit =
  | { mode: "append"; body: PriceInput | CustomPriceInput }
  | { mode: "correct"; priceID: number; body: PriceCorrectionInput };

const COMPONENT_LABELS: Record<PriceComponent, MessageKey> = {
  input: "price.component.input",
  output: "price.component.output",
  cache_read: "price.component.cache_read",
  cache_write: "price.component.cache_write",
};

const COLUMN_LABELS: Record<"base" | "peak", MessageKey> = {
  base: "price.basePrice",
  peak: "price.peakPrice",
};

/**
 * PriceEditor 是一个模型的价目快照抽屉：上方按生效时刻倒序列出版本，
 * 下方新增快照（调价，不回溯）或修正已有快照并重算历史（纠错）。
 * 单价以币种单位录入（如 1.5 元/百万 token），提交前换算为纳元十进制字符串；回显时反向换算。
 */
export function PriceEditor({ model, onClose }: { model: ProviderModel; onClose: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const client = useQueryClient();
  const query = useQuery({
    queryKey: ["model-prices", model.id],
    queryFn: () => api<{ prices: ProviderModelPrice[] }>("/admin/provider-models/" + model.id + "/prices"),
  });

  const prices = query.data?.prices ?? [];
  const latest = prices[0] ?? null;
  const custom = isCustomPassthrough(model);
  const [draft, setDraft] = useState<TierDraft[]>(() => draftFromPrice(null, model.enable_peak_pricing));
  const [audioBase, setAudioBase] = useState<AudioBaseValues>(emptyAudioBase);
  const [currency, setCurrency] = useState(model.currency);
  const [customMode, setCustomMode] = useState<"per_call" | "field">("per_call");
  const [unitPrice, setUnitPrice] = useState("0");
  const [usageField, setUsageField] = useState("");
  const [usageAggregate, setUsageAggregate] = useState<"last" | "sum">("last");
  // 已有币种不在常见选项里时，下拉切到「手输」并保留原值。
  const [customCurrency, setCustomCurrency] = useState(
    model.currency !== "" && !CURRENCY_OPTIONS.includes(model.currency),
  );
  // 两个开关是上游模型级配置（provider_models 列），随本抽屉的「保存设置」提交，不随价目快照变化。
  const [peakPricing, setPeakPricing] = useState(model.enable_peak_pricing);
  const [upstreamCost, setUpstreamCost] = useState(model.use_upstream_cost);
  const [savingSettings, setSavingSettings] = useState(false);
  const [settingsError, setSettingsError] = useState("");
  // 币种与两个开关是模型级设置，追加快照前必须先落库，否则价格口径与后端开关不一致；
  // 追加动作会自动完成这一步，不要求管理员额外点一次「保存设置」。
  const [settingsDirty, setSettingsDirty] = useState(false);
  const [effectiveAt, setEffectiveAt] = useState(() => toLocalInput(new Date()));
  const [peakHours, setPeakHours] = useState("{}");
  const [editingPrice, setEditingPrice] = useState<ProviderModelPrice | null>(null);
  const [pending, setPending] = useState<PendingSubmit | null>(null);
  const [confirmStep, setConfirmStep] = useState<"cache" | "correct" | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [deleting, setDeleting] = useState<ProviderModelPrice | null>(null);

  const peakEnabled = peakPricing;
  // 用最新版本预填表单，管理员改一个数就能生成新快照；只在首次取到数据后一次性回填。
  const [hydrated, setHydrated] = useState(false);
  if (!hydrated && query.isSuccess) {
    if (latest) {
      setDraft(draftFromPrice(latest, peakEnabled));
      setPeakHours(latest.peak_hours || "{}");
      setAudioBase(audioBaseFromPrice(latest.base));
      if (!model.currency) setCurrency(latest.currency);
      if (custom) {
        setCustomMode(latest.pricing_mode === "field" ? "field" : "per_call");
        setUnitPrice(latest.unit_price_nanos || "0");
        setUsageField(latest.usage_field ?? "");
        setUsageAggregate(latest.usage_aggregate === "sum" ? "sum" : "last");
      }
    }
    setHydrated(true);
  }

  // 纠错模式下始终展示峰谷编辑器（即使模型关闭峰谷定价），避免把原快照的 peak_hours 静默抹掉。
  const peakEditorVisible = peakEnabled || editingPrice !== null;
  const activeCurrency = editingPrice ? editingPrice.currency : currency.trim().toUpperCase() || "—";
  const now = Date.now();
  let activePrice: ProviderModelPrice | null = null;
  let activePriceTime = Number.NEGATIVE_INFINITY;
  for (const price of prices) {
    const at = Date.parse(price.effective_at);
    if (!Number.isNaN(at) && at <= now && at > activePriceTime) {
      activePriceTime = at;
      activePrice = price;
    }
  }

  // persistSettings 把币种与两个开关一起写回模型：币种决定价目单位，必须在追加价目之前落地。
  // 返回空串表示成功，否则返回错误文案（同时写入计价设置区的内联错误）。
  async function persistSettings(): Promise<string> {
    setSettingsError("");
    setSavingSettings(true);
    try {
      await api("/admin/provider-model-groups/" + model.id, {
        method: "PUT",
        body: JSON.stringify({
          currency: currency.trim().toUpperCase(),
          enable_peak_pricing: peakPricing,
          use_upstream_cost: upstreamCost,
        }),
      });
      await client.invalidateQueries({ queryKey: ["provider-models"] });
      await client.invalidateQueries({ queryKey: ["model-prices", model.id] });
      setSettingsDirty(false);
      return "";
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      setSettingsError(message);
      return message;
    } finally {
      setSavingSettings(false);
    }
  }

  async function saveSettings() {
    if ((await persistSettings()) === "") toast(t("common.saved"), "success");
  }

  function startCorrect(price: ProviderModelPrice) {
    setError("");
    setPending(null);
    setConfirmStep(null);
    setEditingPrice(price);
    setDraft(draftFromPrice(price, peakEnabled));
    setPeakHours(price.peak_hours || "{}");
    setAudioBase(audioBaseFromPrice(price.base));
  }

  function cancelCorrect() {
    setError("");
    setPending(null);
    setConfirmStep(null);
    setEditingPrice(null);
    setDraft(draftFromPrice(latest, peakEnabled));
    setPeakHours(latest?.peak_hours || "{}");
    setAudioBase(audioBaseFromPrice(latest?.base));
  }

  function submitCustom() {
    const currencyCode = currency.trim().toUpperCase();
    if (currencyCode === "") {
      setError(t("price.currencyRequired"));
      return;
    }
    const when = timestampOf(effectiveAt);
    if (Number.isNaN(when)) {
      setError(t("price.effectiveRequired"));
      return;
    }
    if (latest && when === timestampOf(toLocalInput(new Date(latest.effective_at)))) {
      setError(t("price.duplicateEffective"));
      return;
    }
    const unit = parseCustomUnitPrice(unitPrice);
    if (unit === null) {
      setError(t("price.custom.unitInvalid"));
      return;
    }
    const body: CustomPriceInput = {
      currency: currencyCode,
      effective_at: new Date(when).toISOString(),
      pricing_mode: customMode,
      unit_price_nanos: unit,
    };
    if (customMode === "field") {
      const field = usageField.trim();
      if (field === "") {
        setError(t("price.custom.fieldRequired"));
        return;
      }
      body.usage_field = field;
      body.usage_aggregate = usageAggregate;
    }
    void execute({ mode: "append", body });
  }

  function submit() {
    setError("");
    if (custom) {
      submitCustom();
      return;
    }
    // 峰谷关闭时新增快照不写高峰费率：草稿里可能残留上次水合出来的 peak 值，
    // 但此时 peak_hours 恒为 "{}"，留下费率会形成没有峰谷窗口的高峰价。
    const compiled = compileDraft(
      peakEditorVisible
        ? draft
        : draft.map((tier) => ({
            ...tier,
            peak: { input: "", output: "", cache_read: "", cache_write: "" },
          })),
    );
    if (!compiled.ok) {
      const first = compiled.errors[0];
      if (first.kind === "threshold") {
        setError(t("price.tier.invalid"));
      } else {
        const column = t(COLUMN_LABELS[first.field.column]);
        setError(t("price.invalidAmount", { field: t(COMPONENT_LABELS[first.field.component]) + " " + column }));
      }
      return;
    }
    const base: PriceBase = { ...compiled.base };
    for (const { key } of AUDIO_BASE_FIELDS) {
      const raw = audioBase[key].trim();
      if (raw === "") continue;
      const parsed = parseCustomUnitPrice(raw);
      if (parsed === null) {
        setError(t("price.audio.invalid"));
        return;
      }
      base[key] = parsed;
    }
    const rates = compiled.rates;
    const schedule = parsePeakHours(peakHours);
    if (peakEditorVisible && schedule.windows.length > 0 && schedule.timezone === "") {
      setError(t("peak.timezoneRequired"));
      return;
    }
    const snapshotPeakHours = peakEditorVisible ? peakHours : "{}";

    let payload: PendingSubmit;
    if (editingPrice) {
      payload = {
        mode: "correct",
        priceID: editingPrice.id,
        body: { peak_hours: snapshotPeakHours, base, rates },
      };
    } else {
      const currencyCode = currency.trim().toUpperCase();
      if (currencyCode === "") {
        setError(t("price.currencyRequired"));
        return;
      }
      const when = timestampOf(effectiveAt);
      if (Number.isNaN(when)) {
        setError(t("price.effectiveRequired"));
        return;
      }
      if (latest && when === timestampOf(toLocalInput(new Date(latest.effective_at)))) {
        // 服务端对同一模型同一 effective_at 返回 409；这里先拦下来，省一次往返。
        setError(t("price.duplicateEffective"));
        return;
      }
      payload = {
        mode: "append",
        body: {
          currency: currencyCode,
          effective_at: new Date(when).toISOString(),
          peak_hours: snapshotPeakHours,
          base,
          rates,
        },
      };
    }

    // 缓存写入价为 0 表示免费，不再回退输入价；输入价大于 0 时要求二次确认。
    const cacheWriteFree = BigInt(base.cache_write_nanos) === 0n && BigInt(base.input_nanos) > 0n;
    if (payload.mode === "correct") {
      // 纠错始终需要确认；缓存写入免费提示合并进同一个确认框的说明里。
      setPending(payload);
      setConfirmStep("correct");
      return;
    }
    if (cacheWriteFree) {
      setPending(payload);
      setConfirmStep("cache");
      return;
    }
    void execute(payload);
  }

  function confirmPending() {
    const payload = pending;
    if (!payload) {
      setConfirmStep(null);
      return;
    }
    setConfirmStep(null);
    setPending(null);
    void execute(payload);
  }

  function cancelConfirm() {
    setConfirmStep(null);
    setPending(null);
  }

  async function execute(payload: PendingSubmit) {
    setBusy(true);
    try {
      if (payload.mode === "append") {
        // 模型级开关未落库时先自动保存，否则服务端仍按旧开关计价，刚填的峰值价会被静默忽略。
        if (settingsDirty) {
          const failure = await persistSettings();
          if (failure) {
            setError(failure);
            return;
          }
        }
        await api("/admin/provider-model-groups/" + model.id + "/prices", {
          method: "POST",
          body: JSON.stringify(payload.body),
        });
        await client.invalidateQueries({ queryKey: ["model-prices", model.id] });
        await client.invalidateQueries({ queryKey: ["provider-models"] });
        toast(t("common.saved"), "success");
      } else {
        const resp = await api<PriceCorrectionResp>(
          "/admin/provider-model-groups/" + model.id + "/prices/" + payload.priceID + "/correct",
          {
            method: "POST",
            body: JSON.stringify(payload.body),
          },
        );
        await client.invalidateQueries({ queryKey: ["model-prices", model.id] });
        await client.invalidateQueries({ queryKey: ["provider-models"] });
        if (editingPrice) {
          const corrected = {
            ...editingPrice,
            peak_hours: payload.body.peak_hours,
            base: payload.body.base,
            rates: payload.body.rates,
          };
          setDraft(draftFromPrice(corrected, peakEnabled));
          setPeakHours(corrected.peak_hours || "{}");
          setAudioBase(audioBaseFromPrice(corrected.base));
        }
        setEditingPrice(null);
        setHydrated(true);
        toast(
          t("price.correctDone", {
            affected: resp?.affected_usage_count ?? 0,
            skipped: resp?.skipped_upstream_count ?? 0,
          }),
          "success",
        );
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function remove(price: ProviderModelPrice) {
    if (price.usage_count > 0) return;
    setBusy(true);
    try {
      await api("/admin/provider-model-groups/" + model.id + "/prices/" + price.id, { method: "DELETE" });
      await client.invalidateQueries({ queryKey: ["model-prices", model.id] });
      await client.invalidateQueries({ queryKey: ["provider-models"] });
      if (editingPrice?.id === price.id) {
        const remaining = prices.find((p) => p.id !== price.id) ?? null;
        setEditingPrice(null);
        setDraft(draftFromPrice(remaining, peakEnabled));
        setPeakHours(remaining?.peak_hours || "{}");
        setAudioBase(audioBaseFromPrice(remaining?.base));
        setPending(null);
        setConfirmStep(null);
      }
      toast(t("common.saved"), "success");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
      setDeleting(null);
    }
  }

  return (
    <Drawer
      open
      title={t("price.title", { model: model.model_name })}
      onClose={onClose}
      footer={<Button theme="default" variant="outline" onClick={onClose}>{t("common.close")}</Button>}
    >
      {query.isError ? (
        <QueryError error={query.error} onRetry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Spinner label={t("common.loading")} />
      ) : (
        <div className="space-y-4">
          <section className="space-y-3 rounded-lg border border-line bg-surface-muted/60 p-3">
            <div className="text-sm font-medium text-slate-700">{t("price.settings")}</div>
            <Field label={t("price.currency")} hint={t("price.currencyHint")}>
              <div data-testid="price-currency-select">
                <Select
                  value={customCurrency ? CURRENCY_CUSTOM : currency}
                  popupProps={{ destroyOnClose: true }}
                  options={[
                    { value: "", label: t("price.currency.none") },
                    ...CURRENCY_OPTIONS.map((code) => ({ value: code, label: code })),
                    { value: CURRENCY_CUSTOM, label: t("price.currency.custom") },
                  ]}
                  onChange={(value) => {
                    if (value === CURRENCY_CUSTOM) {
                      setCustomCurrency(true);
                      setSettingsDirty(true);
                      return;
                    }
                    setCustomCurrency(false);
                    setCurrency(String(value ?? ""));
                    setSettingsDirty(true);
                  }}
                />
              </div>
            </Field>
            {customCurrency ? (
              <Field label={t("price.currencyCode")}>
                <Input
                  value={currency}
                  onChange={(value) => {
                    setCurrency(value);
                    setSettingsDirty(true);
                  }}
                  placeholder="CNY"
                  maxlength={3}
                  data-testid="price-currency-input"
                />
              </Field>
            ) : null}
            {custom ? (
              <p className="text-xs text-slate-500">{t("price.custom.hint")}</p>
            ) : (
              <>
                <Checkbox
                  checked={peakPricing}
                  onChange={(checked) => {
                    setPeakPricing(checked);
                    setSettingsDirty(true);
                  }}
                  label={t("price.enablePeakPricing")}
                  data-testid="price-peak-pricing"
                />
                <p className="text-xs text-slate-500">{t("price.enablePeakPricingHint")}</p>
                {peakEnabled ? null : (
                  <p className="text-xs text-amber-700" data-testid="price-peak-disabled-hint">
                    {t("price.peakDisabledRatesHint")}
                  </p>
                )}
                <Checkbox
                  checked={upstreamCost}
                  onChange={(checked) => {
                    setUpstreamCost(checked);
                    setSettingsDirty(true);
                  }}
                  label={t("price.useUpstreamCost")}
                  data-testid="price-upstream-cost"
                />
                <p className="text-xs text-slate-500">{t("price.useUpstreamCostHint")}</p>
                <p className="text-xs text-slate-500">{t("price.settingsHint")}</p>
              </>
            )}
            {settingsError ? <ErrorText>{settingsError}</ErrorText> : null}
            <Button
              theme="default"
              variant="outline"
              onClick={() => void saveSettings()}
              disabled={savingSettings}
              tag="button"
            >
              {t("price.saveSettings")}
            </Button>
          </section>

          <section>
            <div className="mb-2 text-sm font-medium text-slate-700">{t("price.versions")}</div>
            {prices.length === 0 ? (
              <EmptyState title={t("price.empty")} description={t("price.emptyHint")} />
            ) : (
              <div className="space-y-2" data-testid="price-versions">
                {prices.map((price) => {
                  const blocked = price.usage_count > 0;
                  const blockedID = "price-delete-blocked-" + price.id;
                  return (
                    <div
                      key={price.id}
                      className="rounded-lg border border-line p-3 text-sm"
                      data-testid="price-version"
                      data-price-id={price.id}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-2">
                          {activePrice?.id === price.id ? (
                            <Badge tone="green">{t("price.current")}</Badge>
                          ) : null}
                          <span className="font-medium">{formatDateTime(price.effective_at)}</span>
                          <Badge>{price.currency}</Badge>
                        </div>
                        <div className="flex items-center gap-1">
                          {custom ? null : (
                            <Button
                              theme="default"
                              variant="text"
                              size="small"
                              onClick={() => startCorrect(price)}
                              disabled={busy}
                              tag="button"
                              data-testid={"price-row-correct-" + price.id}
                            >
                              {t("price.correct")}
                            </Button>
                          )}
                          <Button
                            theme="danger"
                            variant="text"
                            size="small"
                            onClick={() => setDeleting(price)}
                            disabled={busy || blocked || editingPrice !== null}
                            tag="button"
                            title={blocked ? t("price.deleteBlocked") : undefined}
                            aria-describedby={blocked ? blockedID : undefined}
                            data-testid={"price-row-delete-" + price.id}
                          >
                            {t("common.delete")}
                          </Button>
                          {blocked ? (
                            <span id={blockedID} className="sr-only">
                              {t("price.deleteBlocked")}
                            </span>
                          ) : null}
                        </div>
                      </div>
                      <div className="mt-2 grid gap-1">
                        {isCustomPrice(price) ? (
                          <CustomPriceSummary price={price} />
                        ) : (
                          <PriceTierSummary
                            tiers={draftFromPrice(price, peakEnabled)}
                            showPeak={peakEnabled}
                            base={price.base}
                          />
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </section>

          <section className="space-y-3 rounded-lg border border-line p-3">
            <div className="flex items-center justify-between gap-2">
              <div className="text-sm font-medium text-slate-700">
                {editingPrice ? t("price.correctTitle") : t("price.appendTitle")}
              </div>
              {editingPrice ? (
                <Button
                  theme="default"
                  variant="text"
                  size="small"
                  onClick={cancelCorrect}
                  disabled={busy}
                  tag="button"
                >
                  {t("common.cancel")}
                </Button>
              ) : null}
            </div>
            {editingPrice ? null : <p className="text-xs text-slate-500">{t("price.appendHint")}</p>}

            {editingPrice ? (
              <div className="grid grid-cols-2 gap-2">
                <Field label={t("price.effectiveAt")}>
                  <Input
                    value={formatDateTime(editingPrice.effective_at)}
                    readOnly
                    data-testid="price-effective-at"
                  />
                </Field>
                <Field label={t("price.currency")}>
                  <Input value={editingPrice.currency} readOnly data-testid="price-currency-readonly" />
                </Field>
              </div>
            ) : (
              <>
                <div className="flex items-center gap-2 text-xs text-slate-600" data-testid="price-currency-unit">
                  <Badge>{currency.trim().toUpperCase() || "—"}</Badge>
                  <span>{t("price.currencyFromSettings")}</span>
                </div>
                <Field label={t("price.effectiveAt")}>
                  <DatePicker
                    enableTimePicker
                    allowInput
                    needConfirm={false}
                    clearable
                    format="YYYY-MM-DD HH:mm"
                    value={toPickerText("datetime-local", effectiveAt)}
                    onChange={(value) => setEffectiveAt(fromPickerValue("datetime-local", value))}
                  />
                </Field>
              </>
            )}

            {custom ? (
              <>
                <Field label={t("price.custom.pricingMode")}>
                  <div data-testid="price-pricing-mode">
                    <Select
                      value={customMode}
                      popupProps={{ destroyOnClose: true }}
                      options={[
                        { value: "per_call", label: t("price.custom.pricingMode.perCall") },
                        { value: "field", label: t("price.custom.pricingMode.field") },
                      ]}
                      onChange={(value) => setCustomMode(value === "field" ? "field" : "per_call")}
                    />
                  </div>
                </Field>
                <Field label={t("price.custom.unitPrice")} hint={t("price.custom.unitPriceHint")}>
                  <Input
                    type="text"
                    value={unitPrice}
                    onChange={(value) => setUnitPrice(value)}
                    data-testid="price-unit-price"
                  />
                </Field>
                {customMode === "field" ? (
                  <>
                    <Field label={t("price.custom.usageField")} hint={t("price.custom.usageFieldHint")}>
                      <Input
                        value={usageField}
                        onChange={(value) => setUsageField(value)}
                        placeholder="usage.total_tokens"
                        data-testid="price-usage-field"
                      />
                    </Field>
                    <Field label={t("price.custom.usageAggregate")}>
                      <div data-testid="price-usage-aggregate">
                        <Select
                          value={usageAggregate}
                          popupProps={{ destroyOnClose: true }}
                          options={[
                            { value: "last", label: t("price.custom.aggregate.last") },
                            { value: "sum", label: t("price.custom.aggregate.sum") },
                          ]}
                          onChange={(value) => setUsageAggregate(value === "sum" ? "sum" : "last")}
                        />
                      </div>
                    </Field>
                  </>
                ) : null}
              </>
            ) : (
              <>
                <PriceTierEditor tiers={draft} onChange={setDraft} peakEnabled={peakEnabled} currency={activeCurrency} />
                <div className="space-y-3 rounded-lg border border-line p-3" data-testid="price-audio-base">
                  <div>
                    <div className="mb-1 text-sm font-medium text-slate-700">{t("price.audio.section")}</div>
                    <p className="text-xs text-slate-500">{t("price.audio.hint")}</p>
                  </div>
                  {AUDIO_BASE_FIELDS.map(({ key, hint }) => (
                    <Field key={key} label={key} hint={t(hint)}>
                      <Input
                        type="text"
                        value={audioBase[key]}
                        onChange={(value) => setAudioBase((prev) => ({ ...prev, [key]: value }))}
                        data-testid={"price-base-" + key}
                      />
                    </Field>
                  ))}
                </div>
              </>
            )}

            {!custom && peakEditorVisible ? (
              <div>
                <div className="mb-1 text-sm font-medium text-slate-700">{t("price.peakHours")}</div>
                <PeakHoursEditor value={peakHours} onChange={setPeakHours} />
              </div>
            ) : null}

            {error ? <ErrorText>{error}</ErrorText> : null}
            {editingPrice ? (
              <Button
                theme="primary"
                onClick={() => void submit()}
                disabled={busy}
                tag="button"
                data-testid="price-submit-correct"
              >
                {t("price.correct")}
              </Button>
            ) : (
              <Button
                theme="primary"
                onClick={() => void submit()}
                disabled={busy}
                tag="button"
                data-testid="price-submit-append"
              >
                {t("price.add")}
              </Button>
            )}
          </section>
        </div>
      )}

      <ConfirmDialog
        open={deleting !== null}
        title={t("common.delete")}
        description={deleting ? formatDateTime(deleting.effective_at) : undefined}
        danger
        busy={busy}
        onCancel={() => setDeleting(null)}
        onConfirm={() => deleting && void remove(deleting)}
      />

      <ConfirmDialog
        open={confirmStep === "cache"}
        title={t("price.cacheWriteFreeWarning")}
        busy={busy}
        onCancel={cancelConfirm}
        onConfirm={confirmPending}
      />

      <ConfirmDialog
        open={confirmStep === "correct"}
        title={t("price.correctTitle")}
        description={
          pending?.mode === "correct" &&
          BigInt(pending.body.base.cache_write_nanos) === 0n &&
          BigInt(pending.body.base.input_nanos) > 0n
            ? t("price.cacheWriteFreeWarning") + " " + t("price.correctConfirm")
            : t("price.correctConfirm")
        }
        danger
        busy={busy}
        onCancel={cancelConfirm}
        onConfirm={confirmPending}
      />
    </Drawer>
  );
}
