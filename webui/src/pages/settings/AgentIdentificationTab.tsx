import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import type { AgentIdentifyRule, Settings } from "@/api/types";
import { AgentIdentifyRulesEditor } from "@/components/AgentIdentifyRulesEditor";
import { AgentIdentifyTester } from "@/components/AgentIdentifyTester";
import { AgentProfilesEditor } from "@/components/AgentProfilesEditor";
import { AgentUASamplesTable } from "@/components/AgentUASamplesTable";
import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

/** AgentIdentificationTab 聚合识别规则、Agent 图标、规则测试器与 UA 样本预览。 */
export function AgentIdentificationTab() {
  const { t } = useI18n();
  const toast = useToast();
  const query = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });
  const [draftRules, setDraftRules] = useState<AgentIdentifyRule[] | null>(null);

  useEffect(() => {
    if (query.data && draftRules === null) {
      setDraftRules(query.data.agent_identify_rules ?? []);
    }
  }, [query.data, draftRules]);

  const saveRules = useApiMutation<Settings, void>(
    [["settings"], ["agent-ua-samples"]],
    () =>
      api<Settings>("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ agent_identify_rules: draftRules ?? [] }),
      }),
    {
      onSuccess: (data) => {
        setDraftRules(data.agent_identify_rules ?? []);
        toast(t("common.saved"), "success");
      },
    },
  );

  // 初始 GET 未成功完成前绝不渲染可保存的空规则列表，避免误点全量 PUT [] 清空线上规则。
  if (query.isError) {
    return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  }
  if (draftRules === null) {
    return <Spinner label={t("common.loading")} />;
  }

  const rules = draftRules;
  const suggestedNames = Array.from(
    new Set(rules.map((rule) => rule.name).filter((name): name is string => Boolean(name))),
  );

  return (
    <div className="space-y-4">
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <AgentIdentifyRulesEditor
          value={rules}
          onChange={setDraftRules}
          onSave={() => saveRules.mutate()}
          saving={saveRules.isPending}
        />
      </div>
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <AgentProfilesEditor suggestedNames={suggestedNames} />
      </div>
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <AgentIdentifyTester draftRules={rules} />
      </div>
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <p className="mb-3 text-xs leading-relaxed text-slate-500">{t("agentIdentify.samplesPreviewHint")}</p>
        <AgentUASamplesTable />
      </div>
    </div>
  );
}
