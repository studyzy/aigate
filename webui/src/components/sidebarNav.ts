import type { MessageKey } from "@/i18n/en";

import type { NavIconName } from "./NavIcon";

/** SidebarItem 描述侧栏单个导航项：菜单文字键、路由与图标名。 */
export type SidebarItem = { key: MessageKey; to: string; icon: NavIconName };

/** SidebarGroup 描述侧栏一个分组：分组标题键与导航项列表。 */
export type SidebarGroup = { title: MessageKey; items: SidebarItem[] };

/** SIDEBAR_GROUPS 是侧栏的唯一菜单配置源：6 组 18 项，图标必填。 */
export const SIDEBAR_GROUPS: SidebarGroup[] = [
  {
    title: "nav.monitor",
    items: [
      { key: "nav.dashboard", to: "/", icon: "dashboard" },
      { key: "nav.usage", to: "/usage", icon: "usage" },
      { key: "nav.requestLogs", to: "/request-logs", icon: "requestLogs" },
    ],
  },
  {
    title: "nav.resources",
    items: [
      { key: "nav.providers", to: "/providers", icon: "providers" },
      { key: "nav.credentials", to: "/credentials", icon: "credentials" },
      { key: "nav.serviceModels", to: "/service-models", icon: "serviceModels" },
      { key: "nav.mcp", to: "/mcp", icon: "mcp" },
      { key: "nav.agents", to: "/agents", icon: "agents" },
    ],
  },
  {
    title: "nav.access",
    items: [
      { key: "nav.keys", to: "/keys", icon: "keys" },
      { key: "nav.users", to: "/users", icon: "users" },
      { key: "nav.projects", to: "/projects", icon: "projects" },
      { key: "nav.groups", to: "/groups", icon: "groups" },
    ],
  },
  {
    title: "nav.security",
    items: [{ key: "nav.guardrails", to: "/guardrails", icon: "guardrails" }],
  },
  {
    title: "nav.billing",
    items: [
      { key: "nav.billingCalendar", to: "/billing-calendar", icon: "billingCalendar" },
      { key: "nav.currencyRates", to: "/currency-rates", icon: "currencyRates" },
    ],
  },
  {
    title: "nav.system",
    items: [
      { key: "nav.settings", to: "/settings", icon: "settings" },
      { key: "nav.webhooks", to: "/webhooks", icon: "webhooks" },
      { key: "nav.import", to: "/import", icon: "import" },
    ],
  },
];
