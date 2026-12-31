import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import type { AgentSessionRule, Settings } from "@/api/types";
import { SessionIdentifyRulesEditor } from "@/components/SessionIdentifyRulesEditor";
import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

import { suggestedAgentNames } from "./suggestedAgents";

/** SessionIdentificationTab 编辑会话识别规则（Agent 作用域 + 会话/父会话请求头），只提交 session_identify_rules。 */
export function SessionIdentificationTab() {
  const { t } = useI18n();
  const toast = useToast();
  const query = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });
  const [draftSessionRules, setDraftSessionRules] = useState<AgentSessionRule[] | null>(null);

  useEffect(() => {
    if (query.data && draftSessionRules === null) {
      setDraftSessionRules(query.data.session_identify_rules ?? []);
    }
  }, [query.data, draftSessionRules]);

  const saveSession = useApiMutation<Settings, void>(
    [["settings"]],
    () =>
      api<Settings>("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ session_identify_rules: draftSessionRules ?? [] }),
      }),
    {
      onSuccess: (data) => {
        setDraftSessionRules(data.session_identify_rules ?? []);
        toast(t("common.saved"), "success");
      },
    },
  );

  // 初始 GET 未成功完成前绝不渲染可保存的空规则列表，避免误点全量 PUT [] 清空线上规则。
  if (query.isError) {
    return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  }
  if (draftSessionRules === null) {
    return <Spinner label={t("common.loading")} />;
  }

  return (
    <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
      <SessionIdentifyRulesEditor
        value={draftSessionRules}
        onChange={setDraftSessionRules}
        suggestedAgents={suggestedAgentNames(query.data?.agent_identify_rules ?? [])}
        onSave={() => saveSession.mutate()}
        saving={saveSession.isPending}
      />
    </div>
  );
}
