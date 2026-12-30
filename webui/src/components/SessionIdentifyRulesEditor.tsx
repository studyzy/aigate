import { useId } from "react";

import type { AgentSessionRule } from "@/api/types";
import { Button, Field, Input } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";

/** SessionIdentifyRulesEditor 按顺序编辑会话识别规则（Agent 作用域 + 会话/父会话请求头），支持增删与移动。 */
export function SessionIdentifyRulesEditor({
  value,
  onChange,
  onSave,
  saving = false,
  suggestedAgents = [],
}: {
  value: AgentSessionRule[];
  onChange: (next: AgentSessionRule[]) => void;
  onSave?: () => void;
  saving?: boolean;
  suggestedAgents?: string[];
}) {
  const { t } = useI18n();
  const agentListId = useId();

  function updateRule(index: number, nextRule: AgentSessionRule) {
    onChange(value.map((rule, i) => (i === index ? nextRule : rule)));
  }

  function move(index: number, offset: number) {
    const target = index + offset;
    if (target < 0 || target >= value.length) return;
    const next = [...value];
    [next[index], next[target]] = [next[target], next[index]];
    onChange(next);
  }

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-slate-700">{t("agentSession.title")}</h3>
        <p className="mt-1 text-xs text-slate-500">{t("agentSession.hint")}</p>
        <p className="mt-0.5 text-xs text-slate-500">{t("agentSession.agentHint")}</p>
      </div>

      <datalist id={agentListId}>
        {suggestedAgents.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>

      {value.length === 0 ? <p className="text-xs text-slate-500">{t("agentSession.emptyRules")}</p> : null}
      {value.map((rule, index) => (
        <div
          key={index}
          className="flex flex-wrap items-end gap-2 rounded-lg border border-line p-3"
          data-testid="agent-session-row"
        >
          <span className="pb-2 text-xs font-medium text-slate-500" data-testid="agent-session-index">
            {index + 1}
          </span>
          <div className="min-w-[10rem] flex-1">
            <Field label={t("agentSession.agent")}>
              <Input
                value={rule.agent ?? ""}
                list={agentListId}
                onChange={(event) => updateRule(index, { ...rule, agent: event.target.value })}
                data-testid="agent-session-agent"
              />
            </Field>
          </div>
          <div className="min-w-[14rem] flex-1">
            <Field label={t("agentSession.header")}>
              <Input
                value={rule.header ?? ""}
                onChange={(event) => updateRule(index, { ...rule, header: event.target.value })}
                className="font-mono"
                data-testid="agent-session-header"
              />
            </Field>
          </div>
          <div className="min-w-[14rem] flex-1">
            <Field label={t("agentSession.parentHeader")}>
              <Input
                value={rule.parent_header ?? ""}
                onChange={(event) => updateRule(index, { ...rule, parent_header: event.target.value })}
                className="font-mono"
                data-testid="agent-session-parent-header"
              />
            </Field>
          </div>
          <div className="flex items-center gap-1">
            <Button
              variant="secondary"
              size="sm"
              onClick={() => move(index, -1)}
              disabled={index === 0}
              aria-label={t("agentSession.moveUp")}
              data-testid="agent-session-up"
            >
              ▲
            </Button>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => move(index, 1)}
              disabled={index === value.length - 1}
              aria-label={t("agentSession.moveDown")}
              data-testid="agent-session-down"
            >
              ▼
            </Button>
            <Button
              variant="danger-ghost"
              onClick={() => onChange(value.filter((_, i) => i !== index))}
              aria-label={t("common.delete")}
              data-testid="agent-session-remove"
            >
              {t("common.delete")}
            </Button>
          </div>
        </div>
      ))}

      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          onClick={() => onChange([...value, { agent: "", header: "", parent_header: "" }])}
          data-testid="agent-session-add"
        >
          {t("agentSession.addRule")}
        </Button>
        {onSave ? (
          <Button className="ml-auto" onClick={onSave} disabled={saving} data-testid="agent-session-save">
            {saving ? t("common.loading") : t("agentSession.saveRules")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
