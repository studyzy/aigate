import { Button, Input, Select } from "tdesign-react";

import { useModels, type GuardrailConfig } from "@/api/guardrails";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";

// decision_model 的 config 对齐 internal/guardrail/decision/decision.go。
interface Check {
  name: string;
  instructions: string;
  threshold?: number | null;
  action: string;
}

function asChecks(value: unknown): Check[] {
  return Array.isArray(value) ? (value as Check[]) : [];
}

export function DecisionConfig({
  config,
  onChange,
  actions,
}: {
  config: GuardrailConfig;
  onChange: (next: GuardrailConfig) => void;
  actions: string[];
}) {
  const { t } = useI18n();
  const models = useModels();
  const checks = asChecks(config.checks);

  function patchCheck(index: number, patch: Partial<Check>) {
    onChange({ ...config, checks: checks.map((c, i) => (i === index ? { ...c, ...patch } : c)) });
  }

  return (
    <div className="space-y-3">
      <Field label={t("decision.model")}>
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
      <div className="grid grid-cols-2 gap-2">
        <Field label={t("decision.maxInputChars")}>
          <Input
            type="number"
            value={String(config.max_input_chars ?? 0)}
            onChange={(value) => onChange({ ...config, max_input_chars: Number(value) })}
          />
        </Field>
        <Field label={t("decision.timeout")} hint={"10s"}>
          <Input value={String(config.timeout ?? "")} onChange={(value) => onChange({ ...config, timeout: value })} />
        </Field>
      </div>

      <div>
        <div className="mb-1 text-sm font-medium text-slate-700">{t("decision.checks")}</div>
        {checks.map((check, index) => (
          <div key={index} className="mb-2 rounded-md border border-line p-2">
            <div className="grid grid-cols-2 gap-2">
              <Field label={t("decision.checkName")}>
                <Input value={check.name ?? ""} onChange={(value) => patchCheck(index, { name: value })} />
              </Field>
              <Field label={t("decision.checkAction")}>
                <div data-testid={"decision-check-action-" + index}>
                  <Select
                    value={check.action ?? ""}
                    popupProps={{ destroyOnClose: true }}
                    options={actions.map((action) => ({ value: action, label: action }))}
                    onChange={(value) => patchCheck(index, { action: String(value) })}
                  />
                </div>
              </Field>
            </div>
            <div className="mt-2">
              <Field label={t("decision.checkInstructions")}>
                <Input
                  value={check.instructions ?? ""}
                  onChange={(value) => patchCheck(index, { instructions: value })}
                />
              </Field>
            </div>
            <div className="mt-2">
              <Field label={t("decision.checkThreshold")}>
                <Input
                  type="number"
                  value={check.threshold === undefined || check.threshold === null ? "" : String(check.threshold)}
                  onChange={(value) =>
                    patchCheck(index, { threshold: value === "" ? undefined : Number(value) })
                  }
                />
              </Field>
            </div>
            <Button
              theme="danger"
              variant="text"
              size="small"
              className="mt-1"
              onClick={() => onChange({ ...config, checks: checks.filter((_, i) => i !== index) })}
            >
              {t("guardrail.binding.remove")}
            </Button>
          </div>
        ))}
        <Button
          theme="default"
          variant="outline"
          onClick={() =>
            onChange({
              ...config,
              checks: [...checks, { name: "", instructions: "", action: "block" }],
            })
          }
        >
          {t("decision.addCheck")}
        </Button>
      </div>
    </div>
  );
}
