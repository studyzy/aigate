import { AutoComplete, Button, Input } from "tdesign-react";

import type { AgentWorkdirRule } from "@/api/types";
import { Field } from "@/components/td/Field";
import { useI18n } from "@/i18n";

/** AgentWorkdirRulesEditor 按顺序编辑工作目录提取规则（Agent 规范名 + 含唯一捕获组的正则），支持增删行。 */
export function AgentWorkdirRulesEditor({
  value,
  onChange,
  onSave,
  saving = false,
  suggestedAgents = [],
}: {
  value: AgentWorkdirRule[];
  onChange: (next: AgentWorkdirRule[]) => void;
  onSave?: () => void;
  saving?: boolean;
  suggestedAgents?: string[];
}) {
  const { t } = useI18n();

  function updateRule(index: number, nextRule: AgentWorkdirRule) {
    onChange(value.map((rule, i) => (i === index ? nextRule : rule)));
  }

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-slate-700">{t("agentWorkdir.title")}</h3>
        <p className="mt-1 text-xs text-slate-500">{t("agentWorkdir.hint")}</p>
        <p className="mt-0.5 text-xs text-slate-500">{t("agentWorkdir.agentHint")}</p>
      </div>

      {value.length === 0 ? <p className="text-xs text-slate-500">{t("agentWorkdir.emptyRules")}</p> : null}
      {value.map((rule, index) => (
        <div
          key={index}
          className="flex flex-wrap items-end gap-2 rounded-lg border border-line p-3"
          data-testid="agent-workdir-row"
        >
          <span className="pb-2 text-xs font-medium text-slate-500" data-testid="agent-workdir-index">
            {index + 1}
          </span>
          <div className="min-w-[12rem] flex-1">
            <Field label={t("agentWorkdir.agent")}>
              <div data-testid="agent-workdir-agent">
                <AutoComplete
                  value={rule.agent}
                  options={suggestedAgents}
                  popupProps={{ destroyOnClose: true }}
                  onChange={(value) => updateRule(index, { ...rule, agent: value })}
                />
              </div>
            </Field>
          </div>
          <div className="min-w-[18rem] flex-[2]">
            <Field label={t("agentWorkdir.pattern")}>
              <div className="[&_.t-input]:font-mono" data-testid="agent-workdir-pattern">
                <Input
                  value={rule.pattern}
                  onChange={(value) => updateRule(index, { ...rule, pattern: value })}
                />
              </div>
            </Field>
          </div>
          <Button
            theme="danger"
            variant="text"
            size="small"
            onClick={() => onChange(value.filter((_, i) => i !== index))}
            aria-label={t("common.delete")}
            data-testid="agent-workdir-remove"
          >
            {t("common.delete")}
          </Button>
        </div>
      ))}

      <div className="flex flex-wrap items-center gap-2">
        <Button
          theme="default"
          variant="outline"
          onClick={() => onChange([...value, { agent: "", pattern: "" }])}
          data-testid="agent-workdir-add"
        >
          {t("agentWorkdir.addRule")}
        </Button>
        {onSave ? (
          <Button
            theme="primary"
            className="ml-auto"
            onClick={onSave}
            disabled={saving}
            tag="button"
            data-testid="agent-workdir-save"
          >
            {saving ? t("common.loading") : t("agentWorkdir.saveRules")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
