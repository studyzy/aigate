import { AutoComplete, Button, Input } from "tdesign-react";

import type { AgentSessionRule } from "@/api/types";
import { Field } from "@/components/td/Field";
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
              <div data-testid="agent-session-agent">
                <AutoComplete
                  value={rule.agent ?? ""}
                  options={suggestedAgents}
                  popupProps={{ destroyOnClose: true }}
                  onChange={(value) => updateRule(index, { ...rule, agent: value })}
                />
              </div>
            </Field>
          </div>
          <div className="min-w-[14rem] flex-1">
            <Field label={t("agentSession.header")}>
              <div className="[&_.t-input]:font-mono" data-testid="agent-session-header">
                <Input
                  value={rule.header ?? ""}
                  onChange={(value) => updateRule(index, { ...rule, header: value })}
                />
              </div>
            </Field>
          </div>
          <div className="min-w-[14rem] flex-1">
            <Field label={t("agentSession.parentHeader")}>
              <div className="[&_.t-input]:font-mono" data-testid="agent-session-parent-header">
                <Input
                  value={rule.parent_header ?? ""}
                  onChange={(value) => updateRule(index, { ...rule, parent_header: value })}
                />
              </div>
            </Field>
          </div>
          <div className="flex items-center gap-1">
            <Button
              theme="default"
              variant="outline"
              size="small"
              onClick={() => move(index, -1)}
              disabled={index === 0}
              tag="button"
              aria-label={t("agentSession.moveUp")}
              data-testid="agent-session-up"
            >
              ▲
            </Button>
            <Button
              theme="default"
              variant="outline"
              size="small"
              onClick={() => move(index, 1)}
              disabled={index === value.length - 1}
              tag="button"
              aria-label={t("agentSession.moveDown")}
              data-testid="agent-session-down"
            >
              ▼
            </Button>
            <Button
              theme="danger"
              variant="text"
              size="small"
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
          theme="default"
          variant="outline"
          onClick={() => onChange([...value, { agent: "", header: "", parent_header: "" }])}
          data-testid="agent-session-add"
        >
          {t("agentSession.addRule")}
        </Button>
        {onSave ? (
          <Button
            theme="primary"
            className="ml-auto"
            onClick={onSave}
            disabled={saving}
            tag="button"
            data-testid="agent-session-save"
          >
            {saving ? t("common.loading") : t("agentSession.saveRules")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
