import type { PriceBase } from "@/api/types";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { nanosToInput } from "@/lib/nanos";

import { PRICE_COMPONENTS, previewTiers, type PriceComponent, type TierDraft } from "./priceTiers";

const COMPONENT_LABELS: Record<PriceComponent, MessageKey> = {
  input: "price.component.input",
  output: "price.component.output",
  cache_read: "price.component.cache_read",
  cache_write: "price.component.cache_write",
};

function Values({
  values,
  t,
  testId,
}: {
  values: Record<PriceComponent, string | null>;
  t: (key: MessageKey) => string;
  testId?: string;
}) {
  return (
    <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-600" data-testid={testId}>
      {PRICE_COMPONENTS.map((component) => {
        const value = values[component];
        if (value === null) return null;
        return (
          <span key={component}>
            {t(COMPONENT_LABELS[component])} {nanosToInput(value)}
          </span>
        );
      })}
    </div>
  );
}

/**
 * PriceTierSummary 展示价目快照解析出的档位生效价；tiers 由调用方用
 * draftFromPrice 解析，showPeak 只控制是否展示峰值价行；labels 可选，用于只读预览标注平时价/峰值价。
 */
const AUDIO_FIELDS: ReadonlyArray<{ key: keyof PriceBase; label: MessageKey }> = [
  { key: "input_character_nanos", label: "price.audio.summary.inputCharacter" },
  { key: "input_audio_nanos", label: "price.audio.summary.inputAudio" },
  { key: "output_audio_nanos", label: "price.audio.summary.outputAudio" },
  { key: "input_second_nanos", label: "price.audio.summary.inputSecond" },
  { key: "output_second_nanos", label: "price.audio.summary.outputSecond" },
];

/** isNonZeroNanos 判断十进制纳元串是否非零；缺省或非法值不展示。 */
function isNonZeroNanos(value: string | undefined): boolean {
  if (value === undefined || !/^\d+$/.test(value.trim())) return false;
  return BigInt(value.trim()) !== 0n;
}

/** AudioValues 仅展示非零的音频基础价，避免零值占位。 */
function AudioValues({ base, t }: { base?: PriceBase; t: (key: MessageKey) => string }) {
  if (!base) return null;
  const items = AUDIO_FIELDS.filter(({ key }) => isNonZeroNanos(base[key]));
  if (items.length === 0) return null;
  return (
    <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-slate-600" data-testid="price-row-audio">
      {items.map(({ key, label }) => (
        <span key={key}>
          {t(label)} {nanosToInput(base[key] ?? "0")}
        </span>
      ))}
    </div>
  );
}

export function PriceTierSummary({
  tiers,
  showPeak,
  labels,
  base,
}: {
  tiers: TierDraft[];
  showPeak: boolean;
  labels?: { base: string; peak: string };
  base?: PriceBase;
}) {
  const { t } = useI18n();
  if (tiers.length === 0) return null;
  const preview = previewTiers(tiers);
  return (
    <div className="space-y-2">
      <div className="space-y-1">
        {labels ? <div className="text-xs font-medium text-slate-500">{labels.base}</div> : null}
        <Values values={preview[0].base} t={t} testId="price-row-base" />
        {showPeak ? (
          <>
            {labels ? <div className="text-xs font-medium text-slate-500">{labels.peak}</div> : null}
            <Values values={preview[0].peak} t={t} testId="price-row-peak" />
          </>
        ) : null}
      </div>
      <AudioValues base={base} t={t} />
      {tiers.slice(1).map((tier, offset) => {
        const resolved = preview[offset + 1];
        return (
          <div key={offset} className="space-y-1 rounded-md border border-line p-2" data-testid="price-row-tier">
            <div className="text-xs font-medium text-slate-500">
              {t("price.tier.atLeast", { tokens: tier.threshold })}
            </div>
            {labels ? <div className="text-xs font-medium text-slate-500">{labels.base}</div> : null}
            <Values values={resolved.base} t={t} />
            {showPeak ? (
              <>
                {labels ? <div className="text-xs font-medium text-slate-500">{labels.peak}</div> : null}
                <Values values={resolved.peak} t={t} />
              </>
            ) : null}
          </div>
        );
      })}
    </div>
  );
}
