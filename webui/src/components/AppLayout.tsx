import { useEffect, useState } from "react";
import { NavLink, Outlet, useNavigate } from "react-router-dom";

import logoMark from "@/assets/logo-mark.svg";
import { useI18n } from "@/i18n";

import { Brand } from "./Brand";
import { BuildInfoBadge } from "./BuildInfoBadge";
import { ErrorBoundary } from "./ErrorBoundary";
import { NavIcon } from "./NavIcon";
import { SIDEBAR_GROUPS } from "./sidebarNav";
import { useModalA11y } from "./ui/useModalA11y";
import { LangSwitch } from "./LangSwitch";
import { ThemeSwitch } from "./ThemeSwitch";
import { clearToken } from "@/lib/session";

const SIDEBAR_KEY = "aigate.ui.sidebar";

// readCollapsed 读取侧栏折叠偏好，仅 "collapsed" 视为收起。
function readCollapsed(): boolean {
  if (typeof localStorage === "undefined") return false;
  return localStorage.getItem(SIDEBAR_KEY) === "collapsed";
}

export function SidebarNavLinks({ onNavigate, collapsed = false }: { onNavigate?: () => void; collapsed?: boolean }) {
  const { t } = useI18n();

  // 窄栏只保留图标：链接为居中的 36×36 按钮，可访问名称仍为本地化菜单文字。
  if (collapsed) {
    return (
      <nav className="flex flex-1 flex-col overflow-y-auto px-2 py-3">
        {SIDEBAR_GROUPS.map((group, index) => (
          <div key={group.title}>
            {index > 0 ? <div className="my-2 h-px bg-line" aria-hidden="true" /> : null}
            <div className="flex flex-col items-center gap-1">
              {group.items.map((item) => (
                <NavLink
                  key={item.to}
                  to={item.to}
                  end={item.to === "/"}
                  onClick={onNavigate}
                  title={t(item.key)}
                  aria-label={t(item.key)}
                  className={({ isActive }) =>
                    "relative flex h-9 w-9 items-center justify-center rounded-md " +
                    (isActive
                      ? "bg-blue-50 font-medium text-blue-700"
                      : "text-slate-700 transition-colors hover:bg-surface-hover")
                  }
                >
                  <NavIcon name={item.icon} />
                </NavLink>
              ))}
            </div>
          </div>
        ))}
      </nav>
    );
  }

  return (
    <nav className="flex-1 overflow-y-auto p-3">
      {SIDEBAR_GROUPS.map((group) => (
        <div key={group.title} className="mb-4">
          <div className="px-2 pb-1 text-xs font-medium uppercase tracking-wide text-slate-500">
            {t(group.title)}
          </div>
          {group.items.map((item) => (
            <NavLink
              key={item.to}
              to={item.to}
              end={item.to === "/"}
              onClick={onNavigate}
              className={({ isActive }) =>
                "relative flex items-center gap-2.5 rounded-md px-2.5 py-2 text-sm " +
                (isActive
                  ? "bg-blue-50 font-medium text-blue-700"
                  : "text-slate-700 transition-colors hover:bg-surface-hover")
              }
            >
              {({ isActive }) => (
                <>
                  {isActive ? (
                    <span
                      aria-hidden="true"
                      className="absolute inset-y-1.5 left-0 w-[3px] rounded-r-full bg-blue-600"
                    />
                  ) : null}
                  <NavIcon name={item.icon} />
                  <span className="truncate">{t(item.key)}</span>
                </>
              )}
            </NavLink>
          ))}
        </div>
      ))}
    </nav>
  );
}

function PanelIcon() {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      className="h-4 w-4"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <rect x="2.5" y="3.5" width="15" height="13" rx="2" />
      <path d="M7.5 3.5v13" />
    </svg>
  );
}

function HamburgerIcon() {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      className="h-4 w-4"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
    >
      <path d="M3 5.5h14M3 10h14M3 14.5h14" />
    </svg>
  );
}

export function AppLayout() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [mobileOpen, setMobileOpen] = useState(false);

  useEffect(() => {
    localStorage.setItem(SIDEBAR_KEY, collapsed ? "collapsed" : "open");
  }, [collapsed]);

  const closeMobile = () => setMobileOpen(false);
  const mobileRef = useModalA11y<HTMLDivElement>(mobileOpen, closeMobile);

  return (
    <div className="flex h-full">
      <aside
        className={
          "hidden shrink-0 flex-col border-r border-line bg-surface md:flex " + (collapsed ? "w-14" : "w-60")
        }
      >
        {collapsed ? (
          <>
            <div className="flex h-14 items-center justify-center border-b border-line">
              <img src={logoMark} alt="" aria-hidden="true" className="h-7 w-7" />
            </div>
            <SidebarNavLinks collapsed />
          </>
        ) : (
          <>
            <div className="flex h-14 items-center border-b border-line px-4">
              <Brand name={t("app.name")} />
            </div>
            <SidebarNavLinks />
            <BuildInfoBadge />
          </>
        )}
      </aside>

      {mobileOpen ? (
        <div className="fixed inset-0 z-40 flex md:hidden">
          <aside
            ref={mobileRef}
            role="dialog"
            aria-modal="true"
            aria-label={t("nav.menu")}
            tabIndex={-1}
            className="flex w-60 shrink-0 flex-col border-r border-line bg-surface shadow-xl outline-none"
          >
            <div className="flex h-14 items-center border-b border-line px-4">
              <Brand name={t("app.name")} />
            </div>
            <SidebarNavLinks onNavigate={closeMobile} />
            <BuildInfoBadge />
          </aside>
          <div
            aria-hidden="true"
            className="flex-1 bg-scrim/30"
            onClick={closeMobile}
          />
        </div>
      ) : null}

      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 items-center justify-between gap-4 border-b border-line bg-surface px-4">
          <div className="flex items-center gap-1">
            <button
              type="button"
              aria-label={t("nav.menu")}
              aria-expanded={mobileOpen}
              className="rounded-md p-2 text-slate-600 transition-colors hover:bg-surface-hover md:hidden"
              onClick={() => setMobileOpen(true)}
            >
              <HamburgerIcon />
            </button>
            <button
              type="button"
              aria-label={collapsed ? t("nav.expand") : t("nav.collapse")}
              className="hidden rounded-md p-2 text-slate-600 transition-colors hover:bg-surface-hover md:inline-flex"
              onClick={() => setCollapsed((v) => !v)}
            >
              <PanelIcon />
            </button>
          </div>
          <div className="flex items-center gap-4">
            <LangSwitch />
            <ThemeSwitch />
            <button
              type="button"
              className="rounded-md px-2 py-1 text-sm text-slate-600 transition-colors hover:bg-surface-hover"
              onClick={() => {
                clearToken();
                navigate("/login", { replace: true });
              }}
            >
              {t("nav.logout")}
            </button>
          </div>
        </header>
        <main className="min-w-0 flex-1 overflow-y-auto p-6">
          <ErrorBoundary>
            <Outlet />
          </ErrorBoundary>
        </main>
      </div>
    </div>
  );
}
