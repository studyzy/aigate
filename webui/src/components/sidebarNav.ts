import type { MessageKey } from "@/i18n/en";

import type { NavIconName } from "./NavIcon";

/** SidebarItem 描述侧栏单个导航项：菜单文字键、路由与图标名。 */
export type SidebarItem = { key: MessageKey; to: string; icon: NavIconName };

/** SidebarGroup 描述侧栏一个分组：分组标题键与导航项列表。 */
export type SidebarGroup = { title: MessageKey; items: SidebarItem[] };

/** SidebarFeatures 是控制可选功能入口是否显示的后端能力开关。 */
export type SidebarFeatures = { requestLogs: boolean };

// 未读取到 /version 时保持原有菜单；路由 loader 会在页面渲染前按后端能力覆盖。
const DEFAULT_FEATURES: SidebarFeatures = { requestLogs: true };

/** buildSidebarGroups 按能力开关生成菜单配置：可选功能未开启时不暴露入口。 */
export function buildSidebarGroups({ requestLogs }: SidebarFeatures): SidebarGroup[] {
  const monitorItems: SidebarItem[] = [
    { key: "nav.dashboard", to: "/", icon: "dashboard" },
    { key: "nav.usage", to: "/usage", icon: "usage" },
  ];
  if (requestLogs) {
    monitorItems.push({ key: "nav.requestLogs", to: "/request-logs", icon: "requestLogs" });
  }
  return [
    {
      title: "nav.monitor",
      items: monitorItems,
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
}

/** SIDEBAR_GROUPS 是侧栏的唯一菜单配置源：6 组，请求日志关闭时 17 项、开启时 18 项，图标必填。 */
export let SIDEBAR_GROUPS: SidebarGroup[] = buildSidebarGroups(DEFAULT_FEATURES);

/** setSidebarFeatures 在路由读取 /version 后同步能力开关并重建侧栏菜单。 */
export function setSidebarFeatures(features: SidebarFeatures) {
  SIDEBAR_GROUPS = buildSidebarGroups(features);
}
