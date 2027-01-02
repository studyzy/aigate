import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { NavLink, Outlet, useLocation, useNavigate } from "react-router-dom";
import { LogoutIcon, MenuFoldIcon, MenuIcon, MenuUnfoldIcon } from "tdesign-icons-react";
import { Button, Tooltip } from "tdesign-react";

import type { NotificationList } from "@/api/types";
import logoMark from "@/assets/logo-mark.svg";
import { titleKeyForPath, useDocumentTitle } from "@/hooks/useDocumentTitle";
import { useI18n } from "@/i18n";
import { api, loadGatewayFeatures } from "@/lib/api";
import { useOptionalAuth } from "@/lib/auth";

import { Brand } from "./Brand";
import { BuildInfoBadge } from "./BuildInfoBadge";
import { ErrorBoundary } from "./ErrorBoundary";
import { NavIcon } from "./NavIcon";
import {
  buildPersonalNavGroups,
  buildSidebarGroups,
  DEFAULT_SIDEBAR_FEATURES,
  type SidebarFeatures,
} from "./sidebarNav";
import { Drawer } from "./td/Drawer";
import { LangSwitch } from "./LangSwitch";
import { ThemeSwitch } from "./ThemeSwitch";
import { clearCSRFToken, clearToken } from "@/lib/session";
import { AssistantWidget } from "@/pages/assistant/AssistantWidget";

const SIDEBAR_KEY = "aigate.ui.sidebar";
// 侧栏可滚动区：溢出时显示细滚动条，提示下方还有菜单项。
const SIDEBAR_SCROLL_CLASS =
  "overscroll-contain [scrollbar-width:thin] [scrollbar-color:rgb(var(--slate-300))_transparent] " +
  "[&::-webkit-scrollbar]:w-1.5 [&::-webkit-scrollbar-track]:bg-transparent " +
  "[&::-webkit-scrollbar-thumb]:rounded-full [&::-webkit-scrollbar-thumb]:bg-slate-300/70";
// readCollapsed 读取侧栏折叠偏好，仅 "collapsed" 视为收起。
function readCollapsed(): boolean {
  if (typeof localStorage === "undefined") return false;
  return localStorage.getItem(SIDEBAR_KEY) === "collapsed";
}
type SidebarFeaturesState = {
  /** null 表示 /version 尚未返回，此时不渲染可选入口，避免先展示功能开关错误的菜单。 */
  features: SidebarFeatures | null;
  reload: () => void;
};
const DISABLED_FEATURES: SidebarFeatures = { requestLogs: false };
export const SidebarFeaturesContext = createContext<SidebarFeaturesState>({
  features: DEFAULT_SIDEBAR_FEATURES,
  reload: () => {},
});
/** useSidebarFeatures 读取后端能力开关；无 Provider 的独立渲染默认展示全部入口。 */
export function useSidebarFeatures() {
  return useContext(SidebarFeaturesContext);
}
/** GatewayFeaturesProvider 读取 /version 能力开关并以 React 状态提供给布局与路由。 */
export function GatewayFeaturesProvider({ children }: { children: ReactNode }) {
  const { data, isPending, refetch } = useQuery({
    queryKey: ["gateway-features"],
    queryFn: loadGatewayFeatures,
    staleTime: Number.POSITIVE_INFINITY,
    retry: false,
  });
  const features = data ?? (isPending ? null : DISABLED_FEATURES);
  const value = useMemo(
    () => ({ features, reload: () => void refetch() }),
    [features, refetch],
  );
  return (
    <SidebarFeaturesContext.Provider value={value}>{children}</SidebarFeaturesContext.Provider>
  );
}
export function SidebarNavLinks({
  onNavigate,
  collapsed = false,
  role,
  touch = false,
}: {
  onNavigate?: () => void;
  collapsed?: boolean;
  role?: "admin" | "group_admin" | "project_admin" | "user";
  /** touch 为触屏抽屉放大菜单项点击区（≥44px）。 */
  touch?: boolean;
}) {
  const { t, lang } = useI18n();
  const { features } = useSidebarFeatures();
  const isPersonal = role === "user" || role === "project_admin";
  const groups = isPersonal
    ? buildPersonalNavGroups(role)
    : features
      ? buildSidebarGroups(features, role)
      : null;
  // 分组标题比菜单项左对齐更靠左：中文用 12px 常规字距，英文保留 11px 大写宽字距。
  const groupLabelClass =
    "px-2 pb-1.5 pt-3 font-semibold text-slate-500 first:pt-1 " +
    (lang === "zh-CN" ? "text-xs tracking-normal" : "text-[11px] uppercase tracking-[0.14em]");
  const itemHeightClass = touch ? "min-h-[44px] py-2" : "py-2";

  // 窄栏只保留图标：链接为居中的 36×36 按钮，可访问名称仍为本地化菜单文字。
  if (collapsed) {
    return (
      <nav
        className={"flex min-h-0 flex-1 flex-col overflow-y-auto px-2 py-2 " + SIDEBAR_SCROLL_CLASS}
        aria-label={t("nav.menu")}
        aria-busy={groups === null}
      >
        {groups ? (
          groups.map((group, index) => (
            <div key={group.title} role="group" aria-label={t(group.title)}>
              {index > 0 ? <div className="my-1 h-px bg-line" aria-hidden="true" /> : null}
              <div className="flex flex-col items-center gap-0.5">
                {group.items.map((item) => (
                  <Tooltip key={item.to} content={t(item.key)} placement="right" delay={[150, 0]}>
                    <NavLink
                      to={item.to}
                      end={item.to === "/" || item.to === "/my"}
                      onClick={onNavigate}
                      aria-label={t(item.key)}
                      className={({ isActive }) =>
                        "relative flex h-9 w-9 items-center justify-center rounded-lg " +
                        (isActive
                          ? "bg-blue-50 font-medium text-blue-700 dark:bg-blue-500/10 dark:text-blue-300"
                          : "text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-900")
                      }
                    >
                      <NavIcon name={item.icon} />
                    </NavLink>
                  </Tooltip>
                ))}
              </div>
            </div>
          ))
        ) : (
          <div className="py-2 text-center text-xs text-slate-500">{t("common.loading")}</div>
        )}
      </nav>
    );
  }
  return (
    <nav
      className={"min-h-0 flex-1 overflow-y-auto px-2 py-1.5 " + SIDEBAR_SCROLL_CLASS}
      aria-label={t("nav.menu")}
      aria-busy={groups === null}
    >
      {groups ? (
        groups.map((group) => (
          <div key={group.title} role="group" aria-label={t(group.title)} className="mb-1 last:mb-0">
            <div className={groupLabelClass}>
              {t(group.title)}
            </div>
            {group.items.map((item) => (
              <NavLink
                key={item.to}
                to={item.to}
                end={item.to === "/" || item.to === "/my"}
                onClick={onNavigate}
                className={({ isActive }) =>
                  "relative flex items-center gap-2.5 rounded-lg pl-5 pr-3 text-sm transition-colors " +
                  itemHeightClass + " " +
                  (isActive
                    ? "bg-blue-50 font-medium text-blue-700 dark:bg-blue-500/10 dark:text-blue-300"
                    : "text-slate-600 hover:bg-surface-hover hover:text-slate-900")
                }
              >
                {({ isActive }) => (
                  <>
                    {isActive ? (
                      <span
                        aria-hidden="true"
                        className="absolute inset-y-2 left-0 w-[3px] rounded-r-full bg-blue-600"
                      />
                    ) : null}
                    <NavIcon name={item.icon} className={isActive ? "text-blue-600 dark:text-blue-300" : "text-slate-400"} />
                    <span className="truncate">{t(item.key)}</span>
                  </>
                )}
              </NavLink>
            ))}
          </div>
        ))
      ) : (
        <div className="px-2 py-1 text-xs text-slate-500">{t("common.loading")}</div>
      )}
    </nav>
  );
}
// NotificationBell 轮询未读通知数，作为进入个人通知页的入口。
function NotificationBell() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const { data } = useQuery({
    queryKey: ["notifications-unread"],
    queryFn: () => api<NotificationList>("/api/user/notifications?status=unread&page_size=1"),
    refetchInterval: 60_000,
  });
  const unread = data?.unread_count ?? 0;
  return (
    <Button
      theme="default"
      variant="text"
      aria-label={t("notification.bell")}
      className="aigate-notification-bell relative"
      style={{ width: 32, height: 32, padding: 0 }}
      onClick={() => navigate("/my/notifications")}
    >
      <NavIcon name="notifications" />
      {unread > 0 ? (
        <span
          data-testid="notification-badge"
          className="absolute right-0 top-0 min-w-[16px] rounded-full bg-red-600 px-1 text-center text-[10px] font-semibold leading-4 text-[rgb(var(--c-on-accent))]"
        >
          {unread > 99 ? "99+" : unread}
        </span>
      ) : null}
    </Button>
  );
}
export function AppLayout() {
  const { t } = useI18n();
  const queryClient = useQueryClient();
  const { pathname } = useLocation();
  useDocumentTitle();
  const navigate = useNavigate();
  const role = useOptionalAuth()?.role;
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [mobileOpen, setMobileOpen] = useState(false);
  const titleKey = titleKeyForPath(pathname);
  const pageLabel = titleKey ? t(titleKey) : t("app.name");

  useEffect(() => {
    localStorage.setItem(SIDEBAR_KEY, collapsed ? "collapsed" : "open");
  }, [collapsed]);
  const closeMobile = () => setMobileOpen(false);

  async function signOut() {
    try {
      await api("/api/auth/logout", { method: "POST" });
    } catch {
      // 会话已失效或网络异常时也清理本地登录态，直接回到登录页。
    }
    clearToken();
    clearCSRFToken();
    // 登出后立刻丢弃当前身份的全部查询缓存，避免下一个登录者看到旧数据。
    queryClient.clear();
    navigate("/login", { replace: true });
  }

  return (
    <div className="flex h-full">
      <aside
        className={
          "hidden min-h-0 shrink-0 flex-col border-r border-line bg-surface md:flex " +
          (collapsed ? "w-14" : "w-60")
        }
      >
        {collapsed ? (
          <>
            <div className="flex h-16 shrink-0 items-center justify-center border-b border-line">
              <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-white shadow-sm ring-1 ring-line">
                <img src={logoMark} alt="" aria-hidden="true" className="h-6 w-6" />
              </span>
            </div>
            <SidebarNavLinks collapsed role={role} />
          </>
        ) : (
          <>
            <div className="flex h-16 shrink-0 items-center border-b border-line px-4">
              <Brand name={t("app.name")} subtitle={t("app.subtitle")} />
            </div>
            <SidebarNavLinks role={role} />
            <div className="shrink-0">
              <BuildInfoBadge />
            </div>
          </>
        )}
      </aside>

      <Drawer
        open={mobileOpen}
        title={t("nav.menu")}
        ariaLabel={t("nav.menu")}
        placement="left"
        size="280px"
        padded={false}
        headerVisible={false}
        closeOnOverlayClick={true}
        onClose={closeMobile}
      >
        <div className="flex h-full flex-col bg-surface">
          <div className="flex h-16 shrink-0 items-center border-b border-line px-4">
            <Brand name={t("app.name")} subtitle={t("app.subtitle")} />
          </div>
          <SidebarNavLinks onNavigate={closeMobile} role={role} touch />
          <div className="shrink-0">
            <BuildInfoBadge />
          </div>
        </div>
      </Drawer>

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-16 shrink-0 items-center justify-between gap-2 border-b border-line bg-surface/90 px-2 backdrop-blur sm:gap-4 sm:px-6">
          <div className="flex min-w-0 items-center gap-1">
            <span className="inline-flex md:hidden">
              <Button
                theme="default"
                variant="text"
                aria-label={t("nav.menu")}
                aria-expanded={mobileOpen}
                style={{ width: 36, height: 36, padding: 0 }}
                onClick={() => setMobileOpen(true)}
              >
                <MenuIcon />
              </Button>
            </span>
            <span className="hidden md:inline-flex">
              <Button
                theme="default"
                variant="text"
                aria-label={collapsed ? t("nav.expand") : t("nav.collapse")}
                style={{ width: 36, height: 36, padding: 0 }}
                onClick={() => setCollapsed((v) => !v)}
              >
                {collapsed ? <MenuUnfoldIcon /> : <MenuFoldIcon />}
              </Button>
            </span>
            <div className="ml-2 hidden min-w-0 items-center sm:flex">
              <span className="truncate text-sm font-medium text-slate-700">{pageLabel}</span>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1 sm:gap-3">
            <LangSwitch />
            <span className="hidden h-5 w-px bg-line lg:block" aria-hidden="true" />
            <ThemeSwitch />
            <span className="hidden h-5 w-px bg-line lg:block" aria-hidden="true" />
            <NotificationBell />
            <Button
              theme="default"
              variant="text"
              aria-label={t("nav.logout")}
              onClick={() => void signOut()}
              icon={<LogoutIcon />}
            >
              <span className="hidden sm:inline">{t("nav.logout")}</span>
            </Button>
          </div>
        </header>
        <main className="min-w-0 flex-1 overflow-y-auto">
          <div className="mx-auto w-full max-w-[1680px] p-4 pb-24 sm:p-6 sm:pb-28 lg:p-8 lg:pb-28">
            <ErrorBoundary resetKey={pathname}>
              <Outlet />
            </ErrorBoundary>
          </div>
        </main>
      </div>
      {role === "admin" && pathname !== "/assistant" ? <AssistantWidget /> : null}
    </div>
  );
}
