import { useEffect, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { useI18n, translate } from "@/i18n";
import type { MessageKey } from "@/i18n/en";

let titleBadgeCount = 0;
const titleBadgeListeners = new Set<() => void>();

function subscribeTitleBadge(listener: () => void) {
  titleBadgeListeners.add(listener);
  return () => titleBadgeListeners.delete(listener);
}

function getTitleBadgeCount() {
  return titleBadgeCount;
}

/** setDocumentTitleBadge 设置浏览器标题前缀的未读/待确认计数；各页面负责设置与清理。 */
export function setDocumentTitleBadge(count: number) {
  const next = Number.isFinite(count) ? Math.max(0, Math.trunc(count)) : 0;
  if (next === titleBadgeCount) return;
  titleBadgeCount = next;
  for (const listener of titleBadgeListeners) listener();
}

// 一级路径到侧栏菜单文案 key；详情页沿用所属列表页标题。
const TITLE_KEYS: Record<string, MessageKey> = {
  usage: "nav.usage",
  "request-logs": "nav.requestLogs",
  "audit-logs": "nav.auditLogs",
  providers: "nav.providers",
  credentials: "nav.credentials",
  "service-models": "nav.serviceModels",
  mcp: "nav.mcp",
  agents: "nav.agents",
  assistant: "nav.assistant",
  "agent-context": "nav.agentContext",
  memory: "nav.memory",
  keys: "nav.keys",
  users: "nav.users",
  projects: "nav.projects",
  groups: "nav.groups",
  "quota-requests": "nav.quotaRequests",
  guardrails: "nav.guardrails",
  "billing-calendar": "nav.billingCalendar",
  "currency-rates": "nav.currencyRates",
  "budget-usage": "nav.budgetUsage",
  finops: "nav.finops",
  settings: "nav.settings",
  webhooks: "nav.webhooks",
  import: "nav.import",
};

// 个人工作区子路径到菜单文案 key；未匹配的子路径回落到分组标题。
const MY_TITLE_KEYS: Record<string, MessageKey> = {
  keys: "nav.myKeys",
  usage: "nav.myUsage",
  quota: "nav.myQuota",
  notifications: "nav.myNotifications",
  projects: "nav.myProjects",
  profile: "nav.myProfile",
};

/** titleKeyForPath 将当前路径映射为页面标题的 i18n key；未知路径返回 null。 */
export function titleKeyForPath(pathname: string): MessageKey | null {
  const segments = pathname.replace(/^\/+|\/+$/g, "").split("/");
  const segment = segments[0];
  if (!segment) return "nav.dashboard";
  if (segment === "my") {
    const sub = segments[1];
    if (!sub) return "nav.myDashboard";
    return sub && Object.hasOwn(MY_TITLE_KEYS, sub) ? MY_TITLE_KEYS[sub] : "nav.myGroup";
  }
  return Object.hasOwn(TITLE_KEYS, segment) ? TITLE_KEYS[segment] : null;
}

/** useDocumentTitle 按当前页面与语言同步浏览器标签页标题。 */
export function useDocumentTitle() {
  const { pathname } = useLocation();
  const { lang } = useI18n();
  const badge = useSyncExternalStore(subscribeTitleBadge, getTitleBadgeCount, getTitleBadgeCount);

  useEffect(() => {
    const appName = translate(lang, "app.name");
    const key = titleKeyForPath(pathname);
    const prefix = badge > 0 ? `(${badge}) ` : "";
    document.title = key ? `${prefix}${translate(lang, key)} · ${appName}` : appName;
    return () => {
      document.title = appName;
    };
  }, [pathname, lang, badge]);
}
