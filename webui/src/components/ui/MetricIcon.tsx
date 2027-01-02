import {
  AppIcon,
  ChartLineIcon,
  CheckCircleIcon,
  DataBaseIcon,
  FolderIcon,
  KeyIcon,
  LayersIcon,
  UserIcon,
  WalletIcon,
} from "tdesign-icons-react";

/** MetricIconName 是概览/用量指标卡使用的图标集合。 */
export type MetricIconName =
  | "requests"
  | "tokens"
  | "models"
  | "keys"
  | "projects"
  | "users"
  | "spend"
  | "success"
  | "cache";

const ICONS: Record<MetricIconName, typeof ChartLineIcon> = {
  requests: ChartLineIcon,
  tokens: LayersIcon,
  models: AppIcon,
  keys: KeyIcon,
  projects: FolderIcon,
  users: UserIcon,
  spend: WalletIcon,
  success: CheckCircleIcon,
  cache: DataBaseIcon,
};

/** MetricIcon 使用 tdesign-icons-react 渲染指标图标，颜色随 currentColor 变化。 */
export function MetricIcon({
  name,
  className = "h-[18px] w-[18px]",
}: {
  name: MetricIconName;
  className?: string;
}) {
  const Icon = ICONS[name];
  return <Icon className={className} aria-hidden={true} data-metric-icon={name} />;
}
