import { useId } from "react";

import type { AgentWorkdirRule } from "@/api/types";
import { Button, Field, Input } from "@/components/ui/primitives";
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
  const agentListId = useId();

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

      <datalist id={agentListId}>
        {suggestedAgents.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>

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
              <Input
                value={rule.agent}
                list={agentListId}
                onChange={(event) => updateRule(index, { ...rule, agent: event.target.value })}
                data-testid="agent-workdir-agent"
              />
            </Field>
          </div>
          <div className="min-w-[18rem] flex-[2]">
            <Field label={t("agentWorkdir.pattern")}>
              <Input
                value={rule.pattern}
                onChange={(event) => updateRule(index, { ...rule, pattern: event.target.value })}
                className="font-mono"
                data-testid="agent-workdir-pattern"
              />
            </Field>
          </div>
          <Button
            variant="danger-ghost"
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
          variant="secondary"
          onClick={() => onChange([...value, { agent: "", pattern: "" }])}
          data-testid="agent-workdir-add"
        >
          {t("agentWorkdir.addRule")}
        </Button>
        {onSave ? (
          <Button className="ml-auto" onClick={onSave} disabled={saving} data-testid="agent-workdir-save">
            {saving ? t("common.loading") : t("agentWorkdir.saveRules")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
