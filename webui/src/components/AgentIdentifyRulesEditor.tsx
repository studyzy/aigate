import { useId } from "react";

import type { AgentIdentifyRule } from "@/api/types";
import { AgentIconPicker } from "@/components/AgentIconPicker";
import { Button, Field, Input, Select } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { findPromptInsertIndex, HERMES_PROMPT_RULE, OPENCLAW_PROMPT_RULE } from "@/lib/agentTestInput";

const COMMON_HEADERS = ["User-Agent", "X-Agent", "X-Client-Name", "X-OpenClaw-Client"];

/** AgentIdentifyRulesEditor 按优先级顺序编辑 Agent 识别规则，支持 header 与 system_prompt 两种来源。 */
export function AgentIdentifyRulesEditor({
  value,
  onChange,
  icons,
  onIconChange,
  onSave,
  saving = false,
}: {
  value: AgentIdentifyRule[];
  onChange: (next: AgentIdentifyRule[]) => void;
  icons: Record<string, string>;
  onIconChange: (agentName: string, icon: string | null) => void;
  onSave?: () => void;
  saving?: boolean;
}) {
  const { t } = useI18n();
  const headerListId = useId();
  const nameCounts = new Map<string, number>();
  for (const rule of value) {
    const nameKey = (rule.name ?? "").trim().toLowerCase();
    if (nameKey) nameCounts.set(nameKey, (nameCounts.get(nameKey) ?? 0) + 1);
  }

  function updateRule(index: number, nextRule: AgentIdentifyRule) {
    onChange(value.map((rule, i) => (i === index ? nextRule : rule)));
  }

  function setSource(index: number, source: AgentIdentifyRule["source"]) {
    const rule = value[index];
    if (!rule) return;
    if (source === "system_prompt") {
      // system_prompt 规则不允许携带非空 header，切换时直接省略 header 字段。
      const next: AgentIdentifyRule = { source, pattern: rule.pattern };
      if (rule.name) next.name = rule.name;
      updateRule(index, next);
      return;
    }
    updateRule(index, {
      source,
      header: rule.header || "User-Agent",
      pattern: rule.pattern,
      ...(rule.name ? { name: rule.name } : {}),
    });
  }

  function setHeader(index: number, header: string) {
    updateRule(index, { ...value[index], header });
  }

  function setPattern(index: number, pattern: string) {
    updateRule(index, { ...value[index], pattern });
  }

  // 名称留空即省略字段（走唯一捕获组模式），不要写入空串。
  function setName(index: number, name: string) {
    const rule = value[index];
    if (!rule) return;
    const next: AgentIdentifyRule = { source: rule.source, pattern: rule.pattern };
    if (rule.header !== undefined) next.header = rule.header;
    if (name) next.name = name;
    updateRule(index, next);
  }

  function move(index: number, offset: number) {
    const target = index + offset;
    if (target < 0 || target >= value.length) return;
    const next = [...value];
    [next[index], next[target]] = [next[target], next[index]];
    onChange(next);
  }

  function addPreset(preset: AgentIdentifyRule) {
    // 同 name 的系统提示词规则已存在时跳过，避免重复插入。
    const exists = value.some(
      (rule) => (rule.source ?? "header") === "system_prompt" && rule.name === preset.name,
    );
    if (exists) return;
    const next = [...value];
    next.splice(findPromptInsertIndex(value), 0, { ...preset });
    onChange(next);
  }

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-slate-700">{t("agentIdentify.rulesTitle")}</h3>
        <p className="mt-1 text-xs text-slate-500">{t("agentIdentify.rulesHint")}</p>
        <p className="mt-0.5 text-xs text-slate-500">{t("agentIdentify.nameHint")}</p>
      </div>

      <datalist id={headerListId}>
        {COMMON_HEADERS.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>

      {value.length === 0 ? <p className="text-xs text-slate-500">{t("agentIdentify.emptyRules")}</p> : null}
      {value.map((rule, index) => {
        const isHeader = rule.source !== "system_prompt";
        const nameKey = (rule.name ?? "").trim().toLowerCase();
        return (
          <div
            key={index}
            className="flex flex-wrap items-end gap-2 rounded-lg border border-line p-3"
            data-testid="agent-identify-rule-row"
          >
            <span className="pb-2 text-xs font-medium text-slate-500" data-testid="agent-identify-index">
              {index + 1}
            </span>
            <div className="min-w-[9rem]">
              <Field label={t("agentIdentify.source")}>
                <Select
                  value={rule.source}
                  onChange={(e) => setSource(index, e.target.value as AgentIdentifyRule["source"])}
                  data-testid="agent-identify-source"
                >
                  <option value="header">{t("agentIdentify.sourceHeader")}</option>
                  <option value="system_prompt">{t("agentIdentify.sourcePrompt")}</option>
                </Select>
              </Field>
            </div>
            {isHeader ? (
              <div className="min-w-[11rem] flex-1">
                <Field label={t("agentIdentify.headerName")}>
                  <Input
                    value={rule.header ?? ""}
                    list={headerListId}
                    onChange={(e) => setHeader(index, e.target.value)}
                    data-testid="agent-identify-header"
                  />
                </Field>
              </div>
            ) : null}
            <div className="min-w-[16rem] flex-[2]">
              <Field label={t("agentIdentify.pattern")}>
                <Input
                  value={rule.pattern}
                  onChange={(e) => setPattern(index, e.target.value)}
                  className="font-mono"
                  data-testid="agent-identify-pattern"
                />
              </Field>
            </div>
            <div className="min-w-[10rem] flex-1">
              <Field label={t("agentIdentify.name")}>
                <Input
                  value={rule.name ?? ""}
                  onChange={(e) => setName(index, e.target.value)}
                  data-testid="agent-identify-name"
                />
              </Field>
            </div>
            <div className="min-w-[9rem]">
              <Field label={t("agentIdentify.iconLabel")}>
                {nameKey ? (
                  <div className="flex h-9 flex-wrap items-center gap-2">
                    <AgentIconPicker
                      agentName={nameKey}
                      icon={icons[nameKey]}
                      onChange={(icon) => onIconChange(nameKey, icon)}
                    />
                    {(nameCounts.get(nameKey) ?? 0) > 1 ? (
                      <span className="text-xs text-slate-500" data-testid="agent-identify-shared-icon-hint">
                        {t("agentIdentify.sharedIconHint")}
                      </span>
                    ) : null}
                  </div>
                ) : (
                  <span
                    className="inline-flex h-9 items-center text-xs text-slate-400"
                    data-testid="agent-identify-icon-placeholder"
                  >
                    {t("agentIdentify.iconNameRequired")}
                  </span>
                )}
              </Field>
            </div>
            <div className="flex items-center gap-1">
              <Button
                variant="secondary"
                size="sm"
                onClick={() => move(index, -1)}
                disabled={index === 0}
                aria-label={t("agentIdentify.moveUp")}
                data-testid="agent-identify-up"
              >
                ▲
              </Button>
              <Button
                variant="secondary"
                size="sm"
                onClick={() => move(index, 1)}
                disabled={index === value.length - 1}
                aria-label={t("agentIdentify.moveDown")}
                data-testid="agent-identify-down"
              >
                ▼
              </Button>
              <Button
                variant="danger-ghost"
                onClick={() => onChange(value.filter((_, i) => i !== index))}
                aria-label={t("common.delete")}
                data-testid="agent-identify-remove"
              >
                {t("common.delete")}
              </Button>
            </div>
          </div>
        );
      })}

      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          onClick={() => onChange([...value, { source: "header", header: "User-Agent", pattern: "" }])}
          data-testid="agent-identify-add"
        >
          {t("agentIdentify.addRule")}
        </Button>
        <Button variant="secondary" onClick={() => addPreset(OPENCLAW_PROMPT_RULE)} data-testid="agent-identify-add-openclaw">
          {t("agentIdentify.addOpenClawPreset")}
        </Button>
        <Button variant="secondary" onClick={() => addPreset(HERMES_PROMPT_RULE)} data-testid="agent-identify-add-hermes">
          {t("agentIdentify.addHermesPreset")}
        </Button>
        {onSave ? (
          <Button className="ml-auto" onClick={onSave} disabled={saving} data-testid="agent-identify-save">
            {saving ? t("common.loading") : t("agentIdentify.saveRules")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
