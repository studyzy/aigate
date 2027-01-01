import { Button, Checkbox, Select } from "tdesign-react";

import { useKeys, useServiceModels, type GuardrailBindingInput } from "@/api/guardrails";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

export const BINDING_SCOPES = ["site", "model", "key"];

/**
 * validateBindings 与 internal/model/guardrail.go 的 validateGuardrailBindings 同口径：
 * site 的 target_id 必须为 0，model/key 必须选目标，且 (scope,target_id) 不重复。
 */
export function validateBindings(bindings: GuardrailBindingInput[]): MessageKey | null {
  const seen = new Set<string>();
  for (const binding of bindings) {
    const key = binding.scope + ":" + binding.target_id;
    if (seen.has(key)) return "guardrail.binding.duplicate";
    seen.add(key);
    if (binding.scope === "site" && binding.target_id !== 0) {
      return "guardrail.binding.siteTargetZero";
    }
    if (binding.scope !== "site" && binding.target_id === 0) {
      return "guardrail.binding.targetRequired";
    }
  }
  return null;
}

export function BindingsEditor({
  value,
  onChange,
}: {
  value: GuardrailBindingInput[];
  onChange: (next: GuardrailBindingInput[]) => void;
}) {
  const { t } = useI18n();
  // scope=model 的 target_id 指**下游** service model（裁决 37）：
  // 护栏治理的是对下游名的访问，绑定下游名不随路由候选漂移。
  const serviceModels = useServiceModels();
  const keys = useKeys();
  const error = validateBindings(value);

  function patch(index: number, patch: Partial<GuardrailBindingInput>) {
    const next = value.map((binding, i) => (i === index ? { ...binding, ...patch } : binding));
    // 任何作用域切换都清空 target_id：site/model/key 各自一套 ID 空间，
    // 沿用旧数值会在保存时误绑到同号的另一套实体（如 key 与 service model 同 ID）。
    if (patch.scope !== undefined && patch.scope !== value[index].scope) {
      next[index].target_id = 0;
    }
    onChange(next);
  }

  return (
    <div>
      <div className="mb-1 text-sm font-medium text-slate-700">{t("guardrail.bindings")}</div>
      {value.map((binding, index) => (
        <div key={index} className="mb-2 rounded-md border border-line p-2">
          <div className="grid grid-cols-2 gap-2">
            <Field label={t("scope.label")}>
              <div data-testid={"binding-scope-" + index}>
                <Select
                  value={binding.scope}
                  popupProps={{ destroyOnClose: true }}
                  options={BINDING_SCOPES.map((scope) => ({
                    value: scope,
                    label: t(("guardrail.binding." + scope) as MessageKey),
                  }))}
                  onChange={(next) => patch(index, { scope: String(next) })}
                />
              </div>
            </Field>
            <Field label={t("guardrail.binding.target")} hint={binding.scope === "site" ? t("guardrail.binding.siteTargetHint") : undefined}>
              {binding.scope === "site" ? (
                <Select value="0" disabled popupProps={{ destroyOnClose: true }} options={[{ value: "0", label: "0" }]} />
              ) : (
                <div data-testid={"binding-target-" + index}>
                  <Select
                    value={String(binding.target_id)}
                    popupProps={{ destroyOnClose: true }}
                    options={[
                      { value: "0", label: "—" },
                      ...(binding.scope === "model"
                        ? (serviceModels.data?.service_models ?? []).map((model) => ({
                            value: String(model.id),
                            label: model.name + " (#" + model.id + ")",
                          }))
                        : (keys.data?.keys ?? []).map((key) => ({
                            value: String(key.id),
                            label: key.name + " (#" + key.id + ")",
                          }))),
                    ]}
                    onChange={(next) => patch(index, { target_id: Number(next) })}
                  />
                </div>
              )}
            </Field>
          </div>
          <div className="mt-1 flex items-center justify-between">
            <Checkbox
              checked={binding.enabled}
              onChange={(checked) => patch(index, { enabled: checked })}
              label={t("common.enabled")}
            />
            <Button
              theme="danger"
              variant="text"
              size="small"
              onClick={() => onChange(value.filter((_, i) => i !== index))}
            >
              {t("guardrail.binding.remove")}
            </Button>
          </div>
        </div>
      ))}
      {error ? <p className="mb-2 text-xs text-red-600 dark:text-red-400">{t(error)}</p> : null}
      <Button
        theme="default"
        variant="outline"
        onClick={() => onChange([...value, { scope: "site", target_id: 0, enabled: true }])}
      >
        {t("guardrail.binding.add")}
      </Button>
    </div>
  );
}
