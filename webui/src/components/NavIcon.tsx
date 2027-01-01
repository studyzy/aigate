import {
  ApiIcon,
  BookOpenIcon,
  CalendarIcon,
  ChartBarIcon,
  ChartLineIcon,
  ChatIcon,
  DashboardIcon,
  DataBaseIcon,
  FileSearchIcon,
  FolderIcon,
  HistoryIcon,
  KeyIcon,
  LayersIcon,
  LinkIcon,
  LockOnIcon,
  MoneyIcon,
  NotificationIcon,
  RobotIcon,
  SecuredIcon,
  ServerIcon,
  SettingIcon,
  TaskCheckedIcon,
  UploadIcon,
  UserIcon,
  UsergroupIcon,
  WalletIcon,
} from "tdesign-icons-react";
import type { ComponentType } from "react";

export type NavIconName =
  | "dashboard"
  | "usage"
  | "requestLogs"
  | "auditLogs"
  | "providers"
  | "credentials"
  | "serviceModels"
  | "mcp"
  | "agents"
  | "assistant"
  | "context"
  | "memory"
  | "keys"
  | "users"
  | "projects"
  | "groups"
  | "guardrails"
  | "billingCalendar"
  | "currencyRates"
  | "budgetUsage"
  | "quotaRequests"
  | "finops"
  | "notifications"
  | "settings"
  | "webhooks"
  | "import";

const NAV_ICONS: Record<NavIconName, ComponentType<{ size?: string | number; className?: string }>> = {
  dashboard: DashboardIcon,
  usage: ChartLineIcon,
  requestLogs: FileSearchIcon,
  auditLogs: HistoryIcon,
  providers: ServerIcon,
  credentials: LockOnIcon,
  serviceModels: LayersIcon,
  mcp: ApiIcon,
  agents: RobotIcon,
  assistant: ChatIcon,
  context: BookOpenIcon,
  memory: DataBaseIcon,
  keys: KeyIcon,
  users: UserIcon,
  projects: FolderIcon,
  groups: UsergroupIcon,
  guardrails: SecuredIcon,
  billingCalendar: CalendarIcon,
  currencyRates: MoneyIcon,
  budgetUsage: WalletIcon,
  quotaRequests: TaskCheckedIcon,
  finops: ChartBarIcon,
  notifications: NotificationIcon,
  settings: SettingIcon,
  webhooks: LinkIcon,
  import: UploadIcon,
};

/** NavIcon 渲染 TDesign 通用图标，保留 data-nav-icon 与装饰语义；尺寸由外层 span 与 CSS 控制。 */
export function NavIcon({
  name,
  className = "",
  sizeClass = "h-[18px] w-[18px]",
}: {
  name: NavIconName;
  className?: string;
  sizeClass?: string;
}) {
  const IconComponent = NAV_ICONS[name];
  return (
    <span
      aria-hidden="true"
      data-nav-icon={name}
      className={"aigate-nav-icon inline-flex shrink-0 items-center justify-center " + sizeClass + " " + className}
    >
      <IconComponent size={18} />
    </span>
  );
}
