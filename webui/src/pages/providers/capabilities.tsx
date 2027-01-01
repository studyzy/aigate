import { Checkbox, Input } from "tdesign-react";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";

// EFFORT_OPTIONS 是 reasoning_effort 的可选等级（升序）；与后端 model.effortLevelLadder 同口径。
export const EFFORT_OPTIONS = ["none", "minimal", "low", "medium", "high", "xhigh", "max"];

// CapabilityValues 是能力字段的草稿表示：两个上限用字符串承接（可填 128K / 1M，且能区分「空」与 0）。
export type CapabilityValues = {
  contextWindow: string;
  maxOutputTokens: string;
  supportsImage: boolean;
  effortLevels: string[];
};

export const EMPTY_CAPABILITIES: CapabilityValues = {
  contextWindow: "",
  maxOutputTokens: "",
  supportsImage: false,
  effortLevels: [],
};

/** CapabilityFields 是模型能力字段块：编辑抽屉与手动添加表单共用，避免两处能力口径漂移。 */
export function CapabilityFields({
  value,
  onChange,
  testIdPrefix = "model",
}: {
  value: CapabilityValues;
  onChange: (next: CapabilityValues) => void;
  testIdPrefix?: string;
}) {
  const { t } = useI18n();
  return (
    <div className="space-y-2 rounded-lg border border-line p-3">
      <div className="text-sm font-medium text-slate-700">{t("model.capabilities")}</div>
      <p className="text-xs text-slate-500">{t("model.capabilitiesHint")}</p>
      <Field label={t("model.contextWindow")} hint={t("model.contextWindowHint")}>
        <div data-testid={testIdPrefix + "-context-window"}>
          <Input
            value={value.contextWindow}
            onChange={(next) => onChange({ ...value, contextWindow: next })}
            placeholder="128000 或 128K"
          />
        </div>
      </Field>
      <Field label={t("model.maxOutputTokens")} hint={t("model.maxOutputTokensHint")}>
        <div data-testid={testIdPrefix + "-max-output-tokens"}>
          <Input
            value={value.maxOutputTokens}
            onChange={(next) => onChange({ ...value, maxOutputTokens: next })}
            placeholder="8192 或 8K"
          />
        </div>
      </Field>
      <div className="flex items-center gap-2 text-sm" data-testid={testIdPrefix + "-supports-image"}>
        <Checkbox
          checked={value.supportsImage}
          onChange={(checked) => onChange({ ...value, supportsImage: checked })}
          label={t("model.supportsImage")}
        />
      </div>
      <p className="text-xs text-slate-500">{t("model.supportsImageHint")}</p>
      <div className="text-sm">{t("model.effortLevels")}</div>
      <div className="flex flex-wrap gap-3 text-sm" data-testid={testIdPrefix + "-effort-levels"}>
        {EFFORT_OPTIONS.map((level) => (
          <Checkbox
            key={level}
            checked={value.effortLevels.includes(level)}
            onChange={(checked) =>
              onChange({
                ...value,
                effortLevels: checked
                  ? [...value.effortLevels, level]
                  : value.effortLevels.filter((item) => item !== level),
              })
            }
            label={level}
          />
        ))}
      </div>
      <p className="text-xs text-slate-500">{t("model.effortLevelsHint")}</p>
    </div>
  );
}
