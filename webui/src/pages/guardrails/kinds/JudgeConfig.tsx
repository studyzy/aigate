import { Button, Input, Select } from "tdesign-react";

import { useModels, type GuardrailConfig } from "@/api/guardrails";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";

// llm_judge 的 config 对齐 internal/guardrail/llmjudge/llmjudge.go；裁判恒 fail_open，
// 因此这里不提供 failure_mode 字段（写了即被服务端拒绝）。
interface Criterion {
  name: string;
  description: string;
  weight: number;
}

function asCriteria(value: unknown): Criterion[] {
  return Array.isArray(value) ? (value as Criterion[]) : [];
}

function numberOrZero(value: unknown): number {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

export function JudgeConfig({
  config,
  onChange,
}: {
  config: GuardrailConfig;
  onChange: (next: GuardrailConfig) => void;
}) {
  const { t } = useI18n();
  const models = useModels();
  const criteria = asCriteria(config.criteria);

  function patchCriterion(index: number, patch: Partial<Criterion>) {
    onChange({ ...config, criteria: criteria.map((c, i) => (i === index ? { ...c, ...patch } : c)) });
  }

  return (
    <div className="space-y-3">
      <Field label={t("judge.model")}>
        <Select
          value={String(config.model_id ?? 0)}
          popupProps={{ destroyOnClose: true }}
          options={[
            { value: "0", label: "—" },
            ...(models.data?.models ?? []).map((model) => ({
              value: String(model.id),
              label: (model.model_name || model.model_id) + " (#" + model.id + ")",
            })),
          ]}
          onChange={(value) => onChange({ ...config, model_id: Number(value) })}
        />
      </Field>
      <Field label={t("judge.threshold")}>
        <Input
          type="number"
          value={config.threshold === undefined || config.threshold === null ? "" : String(config.threshold)}
          onChange={(value) => onChange({ ...config, threshold: value === "" ? undefined : Number(value) })}
        />
      </Field>
      <Field label={t("judge.timeout")} hint={"10s"}>
        <Input value={String(config.timeout ?? "")} onChange={(value) => onChange({ ...config, timeout: value })} />
      </Field>

      <div>
        <div className="mb-1 text-sm font-medium text-slate-700">{t("judge.criteria")}</div>
        {criteria.map((criterion, index) => (
          <div key={index} className="mb-2 rounded-md border border-line p-2">
            <Field label={t("judge.criterionName")}>
              <Input
                value={criterion.name ?? ""}
                onChange={(value) => patchCriterion(index, { name: value })}
              />
            </Field>
            <div className="mt-2">
              <Field label={t("judge.criterionDescription")}>
                <Input
                  value={criterion.description ?? ""}
                  onChange={(value) => patchCriterion(index, { description: value })}
                />
              </Field>
            </div>
            <div className="mt-2">
              <Field label={t("judge.criterionWeight")}>
                <Input
                  type="number"
                  value={String(numberOrZero(criterion.weight))}
                  onChange={(value) => patchCriterion(index, { weight: Number(value) })}
                />
              </Field>
            </div>
            <Button
              theme="danger"
              variant="text"
              size="small"
              className="mt-1"
              onClick={() => onChange({ ...config, criteria: criteria.filter((_, i) => i !== index) })}
            >
              {t("guardrail.binding.remove")}
            </Button>
          </div>
        ))}
        <Button
          theme="default"
          variant="outline"
          onClick={() =>
            onChange({ ...config, criteria: [...criteria, { name: "", description: "", weight: 100 }] })
          }
        >
          {t("judge.addCriterion")}
        </Button>
      </div>
      <p className="text-xs text-slate-500">{t("guardrail.failureModeJudgeHint")}</p>
    </div>
  );
}
