import { useState } from "react";

import type { AgentIdentifyRule, AgentIdentifyTestRequest, AgentIdentifyTestResponse } from "@/api/types";
import { EntityIcon } from "@/components/EntityIcon";
import { Button, Field, Switch } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";
import { parseHeaderLines } from "@/lib/agentTestInput";
import { resolveAgentIcon, resolveConfiguredIcon } from "@/lib/brandIcons";

const textareaClass =
  "w-full rounded-lg border border-line bg-surface px-3 py-2 font-mono text-xs text-slate-900 shadow-sm outline-none placeholder:text-slate-500 focus-visible:border-blue-500 focus-visible:ring-2 focus-visible:ring-blue-500/20";

/** AgentIdentifyTester 用请求头与系统提示词片段试算识别规则（不写线上配置、不写审计）。 */
export function AgentIdentifyTester({ draftRules }: { draftRules: AgentIdentifyRule[] }) {
  const { t } = useI18n();
  const [headersText, setHeadersText] = useState("");
  const [promptText, setPromptText] = useState("");
  const [useDraft, setUseDraft] = useState(true);
  const [loading, setLoading] = useState(false);
  const [result, setResult] = useState<AgentIdentifyTestResponse | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  async function runTest() {
    const parsed = parseHeaderLines(headersText);
    if (parsed.errorLine !== undefined) {
      setResult(null);
      setErrorMsg(t("agentIdentify.testHeaderLineError", { line: parsed.errorLine }));
      return;
    }

    const headers = parsed.headers ?? {};
    const body: AgentIdentifyTestRequest = { headers, system_prompt: promptText };
    if (useDraft) body.rules = draftRules;

    setLoading(true);
    try {
      const data = await api<AgentIdentifyTestResponse>("/admin/settings/agent-identify-test", {
        method: "POST",
        body: JSON.stringify(body),
      });
      setResult(data);
      setErrorMsg(null);
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
      setResult(null);
    } finally {
      setLoading(false);
    }
  }

  return (
    <div className="space-y-3">
      <div>
        <h3 className="text-sm font-medium text-slate-700">{t("agentIdentify.testTitle")}</h3>
        <p className="mt-1 text-xs text-slate-500">{t("agentIdentify.testHint")}</p>
      </div>

      <Field label={t("agentIdentify.testHeaders")}>
        <textarea
          rows={4}
          className={textareaClass}
          value={headersText}
          onChange={(e) => setHeadersText(e.target.value)}
          placeholder={"User-Agent: OpenClaw/1.0"}
          data-testid="agent-identify-test-headers"
        />
      </Field>

      <Field label={t("agentIdentify.testPrompt")}>
        <textarea
          rows={3}
          className={textareaClass}
          value={promptText}
          onChange={(e) => setPromptText(e.target.value)}
          data-testid="agent-identify-test-prompt"
        />
      </Field>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <label className="flex cursor-pointer items-center gap-2 text-sm text-slate-700">
          <Switch
            checked={useDraft}
            onChange={(e) => setUseDraft(e.target.checked)}
            data-testid="agent-identify-test-use-draft"
          />
          <span>{t("agentIdentify.useDraftRules")}</span>
        </label>
        <Button onClick={() => void runTest()} disabled={loading} data-testid="agent-identify-test-run">
          {loading ? t("common.loading") : t("agentIdentify.runTest")}
        </Button>
      </div>

      {errorMsg ? (
        <div
          role="alert"
          className="rounded-lg border border-red-300 bg-red-50 p-3 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300"
          data-testid="agent-identify-test-error"
        >
          {errorMsg}
        </div>
      ) : null}

      {!errorMsg && result?.matched ? (
        <div
          className="space-y-1.5 rounded-lg border border-emerald-200 bg-emerald-50 p-3 text-sm text-emerald-800 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-200"
          data-testid="agent-identify-test-result"
        >
          <div className="flex items-center gap-2 font-medium">
            <span>{t("agentIdentify.matched")}</span>
            <EntityIcon icon={resolveConfiguredIcon(result.icon) ?? resolveAgentIcon(result.agent)} />
            <span data-testid="agent-identify-test-agent">{result.agent}</span>
          </div>
          <p className="text-xs" data-testid="agent-identify-test-rule-info">
            {t("agentIdentify.matchedRuleInfo", { index: result.matched_rule_index + 1, total: result.rule_count })}
            {" · "}
            {result.source === "system_prompt"
              ? t("agentIdentify.promptSourceLabel")
              : t("agentIdentify.headerSourceLabel")}
          </p>
          {result.pattern ? <p className="break-all font-mono text-xs">{result.pattern}</p> : null}
        </div>
      ) : null}

      {!errorMsg && result && !result.matched ? (
        <div
          className="rounded-lg border border-line bg-surface-muted/40 p-3 text-sm text-slate-600"
          data-testid="agent-identify-test-not-matched"
        >
          {t("agentIdentify.notMatched")}
        </div>
      ) : null}
    </div>
  );
}
