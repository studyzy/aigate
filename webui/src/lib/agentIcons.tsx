import { useQuery } from "@tanstack/react-query";
import { createContext, useMemo, type ReactNode } from "react";

import type { AgentIconsResponse } from "@/api/types";
import { api } from "@/lib/api";

/** AgentIconsContext 提供自定义 Agent 图标映射（小写 Agent 名 → 配置图标串）；无 Provider 时默认空映射。 */
export const AgentIconsContext = createContext<Readonly<Record<string, string>>>({});

/** AgentIconsProvider 拉取当前用户可见的 Agent 图标配置并下发；查询失败时回退空映射，不阻断页面渲染。 */
export function AgentIconsProvider({ children }: { children: ReactNode }) {
  const { data } = useQuery({
    queryKey: ["agent-icons"],
    queryFn: () => api<AgentIconsResponse>("/api/user/agent-icons"),
    staleTime: 60_000,
    retry: false,
  });

  const customIcons = useMemo(() => {
    const map: Record<string, string> = {};
    for (const profile of data?.profiles ?? []) {
      if (profile && profile.name && profile.icon) {
        map[profile.name.toLowerCase()] = profile.icon;
      }
    }
    return map;
  }, [data]);

  return <AgentIconsContext.Provider value={customIcons}>{children}</AgentIconsContext.Provider>;
}
