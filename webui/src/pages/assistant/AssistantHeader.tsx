import clsx from "clsx";
import type { ReactNode } from "react";
import { Button, Tag } from "tdesign-react";
import {
  ErrorCircleIcon as AlertIcon,
  HelpCircleIcon as HelpIcon,
  PlusIcon,
  SettingIcon as SettingsIcon,
  ViewListIcon as SessionsIcon,
} from "tdesign-icons-react";

import { useI18n } from "@/i18n";
import type { AssistantConfig, AssistantSession } from "@/lib/assistantApi";

/** ToolbarIconButton 是管理助手顶部工具栏的 36px 图标按钮，统一 hover/焦点/禁用态。 */
function ToolbarIconButton({
  label,
  onClick,
  disabled,
  primary,
  controls,
  expanded,
  className,
  children,
}: {
  label: string;
  onClick: () => void;
  disabled?: boolean;
  primary?: boolean;
  controls?: string;
  expanded?: boolean;
  className?: string;
  children: ReactNode;
}) {
  return (
    <Button
      theme={primary ? "primary" : "default"}
      variant={primary ? "base" : "text"}
      shape="square"
      aria-label={label}
      title={label}
      aria-controls={controls}
      aria-expanded={expanded}
      disabled={disabled}
      tag="button"
      onClick={onClick}
      className={clsx(
        "inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-lg transition-colors duration-150 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500 disabled:cursor-not-allowed disabled:opacity-50",
        primary
          ? "bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-sm hover:bg-blue-700 active:bg-blue-800"
          : "text-slate-500 hover:bg-surface-hover hover:text-slate-900",
        className,
      )}
    >
      {children}
    </Button>
  );
}

export interface AssistantHeaderProps {
  embedded: boolean;
  compact: boolean;
  config: AssistantConfig | undefined;
  modelLabel: string;
  statusText: string;
  statusTone: string;
  statusDotTone: string;
  pendingCount: number;
  creating: boolean;
  selectedSession: AssistantSession | undefined;
  isActiveRun: boolean;
  helpOpen: boolean;
  onToggleHelp: () => void;
  onCreate: () => void;
  onOpenSessions: () => void;
  onOpenSettings: () => void;
}

/** AssistantHeader 渲染管理助手顶部工具栏与紧凑窗口下的会话标题条。 */
export function AssistantHeader({
  embedded,
  compact,
  config,
  modelLabel,
  statusText,
  statusTone,
  statusDotTone,
  pendingCount,
  creating,
  selectedSession,
  isActiveRun,
  helpOpen,
  onToggleHelp,
  onCreate,
  onOpenSessions,
  onOpenSettings,
}: AssistantHeaderProps) {
  const { t } = useI18n();
  return (
    <>
      <header
        className={
          embedded
            ? compact
              ? "flex shrink-0 items-center gap-2 bg-surface px-3 py-1.5"
              : "flex shrink-0 flex-wrap items-center gap-2"
            : "flex flex-wrap items-start justify-between gap-3"
        }
      >
        {!embedded ? (
          <div className="min-w-0">
            <h1 className="text-2xl font-semibold tracking-tight text-slate-900">{t("nav.assistant")}</h1>
            <p className="mt-1 text-sm text-slate-500">{t("assistant.description")}</p>
          </div>
        ) : null}
        <div
          className={
            embedded
              ? compact
                ? "flex min-w-0 flex-1 items-center gap-2"
                : "flex min-w-0 flex-1 flex-wrap items-center gap-2"
              : "flex flex-wrap items-center gap-2"
          }
        >
          <Tag
            theme="default"
            variant="light"
            size="small"
            className="min-w-0 max-w-full gap-1.5 rounded-full"
            title={`${t("assistant.top.model")}: ${modelLabel}`}
          >
            {config ? (
              <span
                aria-hidden="true"
                className={clsx("h-1.5 w-1.5 shrink-0 rounded-full", statusDotTone)}
              />
            ) : null}
            <span className="sr-only">{t("assistant.top.model")}: </span>
            <span className="min-w-0 truncate font-medium text-slate-800">{modelLabel}</span>
            {config ? (
              <>
                <span aria-hidden="true" className="mx-0.5 h-3 w-px shrink-0 bg-line" />
                <span className={clsx("shrink-0 text-[11px] font-medium", statusTone)}>{statusText}</span>
              </>
            ) : null}
          </Tag>
          {pendingCount > 0 ? (
            <span data-testid="pending-badge" className="inline-flex shrink-0 items-center">
              <Tag theme="warning" variant="light" size="small" icon={<AlertIcon className="h-3 w-3 shrink-0" />}>
                {t("assistant.sessions.pending", { count: pendingCount })}
              </Tag>
            </span>
          ) : null}
          <div className="ml-auto flex shrink-0 items-center gap-1">
            {compact ? (
              <ToolbarIconButton
                primary
                label={t("assistant.newSession")}
                onClick={onCreate}
                disabled={creating}
              >
                <PlusIcon className="h-4 w-4 shrink-0" />
              </ToolbarIconButton>
            ) : null}
            <ToolbarIconButton
              label={t("assistant.sessionsOpen")}
              onClick={onOpenSessions}
              className={compact ? undefined : "hidden md:inline-flex"}
            >
              <SessionsIcon className="h-[18px] w-[18px] shrink-0" />
            </ToolbarIconButton>
            <span
              aria-hidden="true"
              className={clsx("mx-0.5 h-5 w-px bg-line", compact ? "" : "hidden md:block")}
            />
            <ToolbarIconButton label={t("assistant.top.settings")} onClick={onOpenSettings}>
              <SettingsIcon className="h-[18px] w-[18px] shrink-0" />
            </ToolbarIconButton>
            <ToolbarIconButton
              label={t("assistant.top.help")}
              controls="assistant-help"
              expanded={helpOpen}
              onClick={onToggleHelp}
            >
              <HelpIcon className="h-[18px] w-[18px] shrink-0" />
            </ToolbarIconButton>
          </div>
        </div>
      </header>

      {compact && selectedSession ? (
        <div className="flex shrink-0 items-center gap-2 border-y border-line bg-surface-muted/40 px-3 py-1.5">
          <h2
            className="min-w-0 flex-1 truncate text-xs font-medium text-slate-700"
            title={selectedSession.title || t("assistant.untitled")}
          >
            {selectedSession.title || t("assistant.untitled")}
          </h2>
          {isActiveRun ? (
            <span className="flex shrink-0 items-center gap-1 text-[11px] font-medium text-blue-700 dark:text-blue-300">
              <span
                aria-hidden="true"
                className="h-1.5 w-1.5 rounded-full bg-blue-500 motion-safe:animate-pulse"
              />
              {t("assistant.sessions.running")}
            </span>
          ) : null}
        </div>
      ) : null}
    </>
  );
}
