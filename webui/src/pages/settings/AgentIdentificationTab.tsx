import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import type {
  AgentIdentifyRule,
  AgentIconsResponse,
  AgentProfile,
  AgentSessionRule,
  AgentWorkdirRule,
  Settings,
} from "@/api/types";
import { AgentIdentifyRulesEditor } from "@/components/AgentIdentifyRulesEditor";
import { AgentIdentifyTester } from "@/components/AgentIdentifyTester";
import { AgentUASamplesTable } from "@/components/AgentUASamplesTable";
import { AgentWorkdirRulesEditor } from "@/components/AgentWorkdirRulesEditor";
import { SessionIdentifyRulesEditor } from "@/components/SessionIdentifyRulesEditor";
import { QueryError } from "@/components/ui/QueryError";
import { Spinner } from "@/components/ui/primitives";
import { useToast } from "@/components/ui/Toast";
import { useApiMutation } from "@/hooks/useApiMutation";
import { useI18n } from "@/i18n";
import { api } from "@/lib/api";

function profilesToIconMap(profiles: AgentProfile[] | undefined): Record<string, string> {
  const map: Record<string, string> = {};
  for (const profile of profiles ?? []) {
    if (profile.name && profile.icon) map[profile.name.toLowerCase()] = profile.icon;
  }
  return map;
}

function profilesFromRules(rules: AgentIdentifyRule[], icons: Record<string, string>): AgentProfile[] {
  const names = new Set<string>();
  for (const rule of rules) {
    const name = (rule.name ?? "").trim().toLowerCase();
    if (name && icons[name]) names.add(name);
  }
  return Array.from(names)
    .sort()
    .map((name) => ({ name, icon: icons[name] }));
}

function suggestedAgentNames(rules: AgentIdentifyRule[]): string[] {
  const names = new Set<string>();
  for (const rule of rules) {
    const name = (rule.name ?? "").trim().toLowerCase();
    if (name) names.add(name);
  }
  return Array.from(names).sort();
}

/** AgentIdentificationTab 聚合识别规则、规则行内图标配置、工作目录规则、会话规则、规则测试器与 UA 样本预览。 */
export function AgentIdentificationTab() {
  const { t } = useI18n();
  const toast = useToast();
  const query = useQuery({ queryKey: ["settings"], queryFn: () => api<Settings>("/admin/settings") });
  const iconsQuery = useQuery({
    queryKey: ["agent-icons"],
    queryFn: () => api<AgentIconsResponse>("/api/user/agent-icons"),
  });
  const [draftRules, setDraftRules] = useState<AgentIdentifyRule[] | null>(null);
  const [draftIcons, setDraftIcons] = useState<Record<string, string> | null>(null);
  const [draftWorkdirRules, setDraftWorkdirRules] = useState<AgentWorkdirRule[] | null>(null);
  const [draftSessionRules, setDraftSessionRules] = useState<AgentSessionRule[] | null>(null);

  useEffect(() => {
    if (query.data && draftRules === null) {
      setDraftRules(query.data.agent_identify_rules ?? []);
    }
  }, [query.data, draftRules]);

  useEffect(() => {
    if (query.data && draftWorkdirRules === null) {
      setDraftWorkdirRules(query.data.agent_workdir_rules ?? []);
    }
  }, [query.data, draftWorkdirRules]);

  useEffect(() => {
    if (query.data && draftSessionRules === null) {
      setDraftSessionRules(query.data.session_identify_rules ?? []);
    }
  }, [query.data, draftSessionRules]);

  useEffect(() => {
    if (iconsQuery.data && draftIcons === null) {
      setDraftIcons(profilesToIconMap(iconsQuery.data.profiles));
    }
  }, [iconsQuery.data, draftIcons]);

  function handleIconChange(name: string, icon: string | null) {
    setDraftIcons((prev) => {
      const next = { ...(prev ?? {}) };
      if (icon) next[name] = icon;
      else delete next[name];
      return next;
    });
  }

  const saveAll = useApiMutation<{ settings: Settings; profiles: AgentProfile[] }, void>(
    [["settings"], ["agent-ua-samples"], ["agent-icons"]],
    async () => {
      const settings = await api<Settings>("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ agent_identify_rules: draftRules ?? [] }),
      });
      const saved = await api<AgentIconsResponse>("/admin/settings/agent-profiles", {
        method: "PUT",
        body: JSON.stringify({ profiles: profilesFromRules(draftRules ?? [], draftIcons ?? {}) }),
      });
      return { settings, profiles: saved.profiles ?? [] };
    },
    {
      onSuccess: (data) => {
        setDraftRules(data.settings.agent_identify_rules ?? []);
        setDraftIcons(profilesToIconMap(data.profiles));
        toast(t("common.saved"), "success");
      },
    },
  );

  const saveWorkdir = useApiMutation<Settings, void>(
    [["settings"]],
    () =>
      api<Settings>("/admin/settings", {
        method: "PUT",
        body: JSON.stringify({ agent_workdir_rules: draftWorkdirRules ?? [] }),
      }),
    {
      onSuccess: (data) => {
        setDraftWorkdirRules(data.agent_workdir_rules ?? []);
        toast(t("common.saved"), "success");
      },
    },
  );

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

  // 初始 GET 未成功完成前绝不渲染可保存的空规则列表，避免误点全量 PUT [] 清空线上规则或图标。
  if (query.isError) {
    return <QueryError error={query.error} onRetry={() => void query.refetch()} />;
  }
  if (iconsQuery.isError) {
    return <QueryError error={iconsQuery.error} onRetry={() => void iconsQuery.refetch()} />;
  }
  if (draftRules === null || draftIcons === null || draftWorkdirRules === null || draftSessionRules === null) {
    return <Spinner label={t("common.loading")} />;
  }

  const rules = draftRules;

  return (
    <div className="space-y-4">
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <AgentIdentifyRulesEditor
          value={rules}
          onChange={setDraftRules}
          icons={draftIcons}
          onIconChange={handleIconChange}
          onSave={() => saveAll.mutate()}
          saving={saveAll.isPending}
        />
      </div>
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <AgentWorkdirRulesEditor
          value={draftWorkdirRules}
          onChange={setDraftWorkdirRules}
          suggestedAgents={suggestedAgentNames(rules)}
          onSave={() => saveWorkdir.mutate()}
          saving={saveWorkdir.isPending}
        />
      </div>
      <div className="rounded-2xl border border-line bg-surface p-5 shadow-card">
        <SessionIdentifyRulesEditor
          value={draftSessionRules}
          onChange={setDraftSessionRules}
          suggestedAgents={suggestedAgentNames(rules)}
          onSave={() => saveSession.mutate()}
          saving={saveSession.isPending}
        />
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
