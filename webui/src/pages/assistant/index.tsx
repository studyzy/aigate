import clsx from "clsx";
import { useEffect, useRef, useState, type ComponentRef, type ReactNode } from "react";
import { Button, Select, Textarea } from "tdesign-react";

import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { Badge } from "@/components/ui/primitives";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { setDocumentTitleBadge } from "@/hooks/useDocumentTitle";
import { downloadFile } from "@/lib/api";
import { ASSISTANT_MODES, classifyAssistantError, type AssistantMode } from "@/lib/assistantApi";
import { TimelineList, type FileCardData } from "./TimelineList";
import {
  AlertIcon,
  HelpIcon,
  InfoIcon,
  PlusIcon,
  SendIcon,
  SessionsIcon,
  SettingsIcon,
  StopIcon,
} from "./icons";
import { SettingsDrawer } from "./SettingsDrawer";
import { SessionList } from "./SessionList";
import { useAssistantDraft } from "./useAssistantDraft";
import { useAssistantMode } from "./useAssistantMode";
import { useAssistantRun } from "./useAssistantRun";
import { useAssistantSessions } from "./useAssistantSessions";

const MODE_KEYS: Record<AssistantMode, MessageKey> = {
  manual: "assistant.mode.manual",
  auto_review: "assistant.mode.auto_review",
  full_auto: "assistant.mode.full_auto",
};

const SAMPLE_KEYS: MessageKey[] = [
  "assistant.empty.sample1",
  "assistant.empty.sample2",
  "assistant.empty.sample3",
  "assistant.empty.sample4",
];

/** ToolbarIconButton 是管理助手顶部工具栏的 36px 图标按钮，统一浮层/焦点/禁用态。 */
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

/**
 * AssistantPage 是管理助手主工作区：会话、对话、SSE、审批、一次性明文、下载与设置。
 * embedded 用于右下角悬浮入口内嵌（窗口边框与标题栏由 AssistantWidget 提供）；
 * compact 表示窄窗口布局，隐藏会话侧栏并始终显示会话入口。
 */
export function AssistantPage({
  embedded = false,
  compact = false,
}: {
  embedded?: boolean;
  compact?: boolean;
} = {}) {
  const { t, lang } = useI18n();
  const composerRef = useRef<ComponentRef<typeof Textarea>>(null);
  const modeNoticeClearRef = useRef<() => void>(() => {});
  const [pageError, setPageError] = useState("");
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [mobileSessionsOpen, setMobileSessionsOpen] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);

  const sessionsState = useAssistantSessions({ onError: setPageError });
  const {
    config,
    configQuery,
    ready,
    sessions,
    sessionsQuery,
    selectedId,
    setSelectedId,
    detail,
    detailQuery,
    creating,
    previewBySession,
    createSession,
    renameSession,
  } = sessionsState;

  const draftState = useAssistantDraft({
    selectedId,
    createSession,
    onFocusComposer: () => composerRef.current?.textareaElement?.focus(),
  });
  const { composerValue, clearDraft, setDraft, pickSample } = draftState;

  const run = useAssistantRun({
    selectedId,
    detail,
    draft: composerValue,
    clearDraft,
    onError: setPageError,
    onFocusComposer: () => composerRef.current?.textareaElement?.focus(),
    onMessageSent: () => modeNoticeClearRef.current(),
  });
  const {
    currentRunId,
    isActiveRun,
    streaming,
    reconnectAttempt,
    sending,
    stopping,
    displayItems,
    pendingCount,
    pendingBySession,
    currentSecrets,
    currentDismissed,
    lastUserMessage,
    runningIds,
    optimisticUser,
    stopped,
    announcement,
    sendMessage,
    stopRun,
    handleDecision,
    closeSecret,
    handleApprovalExpired,
    resetSessionState,
  } = run;

  const mode = useAssistantMode({
    selectedId,
    detail,
    isActiveRun,
    onError: setPageError,
  });
  const {
    currentMode,
    pendingMode,
    setPendingMode,
    updatingMode,
    modeNotice,
    setModeNotice,
    applyMode,
    handleModeChange,
  } = mode;
  modeNoticeClearRef.current = () => setModeNotice("");

  const selectedSession = sessions.find((session) => session.id === selectedId);

  function errorTextFor(err: unknown): string {
    const info = classifyAssistantError(err);
    return t(info.key, info.detail ? { detail: info.detail } : undefined);
  }

  // 切换会话只重置当前页面的提示状态，不取消后台运行；切回时由详情游标与事件回放恢复。
  useEffect(() => {
    setPageError("");
    setHelpOpen(false);
  }, [selectedId]);

  useEffect(() => {
    setDocumentTitleBadge(pendingCount);
    return () => setDocumentTitleBadge(0);
  }, [pendingCount]);

  useEffect(() => {
    if (embedded) return;
    const appName = t("app.name");
    const label = t("nav.assistant");
    document.title = pendingCount > 0 ? `(${pendingCount}) ${label} · ${appName}` : `${label} · ${appName}`;
    return () => {
      document.title = appName;
    };
    // t 随 lang 变化，用 lang 触发标题刷新。
  }, [embedded, pendingCount, lang]);

  async function removeSession(id: string) {
    try {
      await sessionsState.removeSession(id);
    } catch {
      return;
    }
    resetSessionState(id);
  }

  function download(file: FileCardData) {
    const url = file.path + (file.query ? (file.path.includes("?") ? "&" : "?") + file.query : "");
    void downloadFile(url, file.filename).catch((err) => setPageError(errorTextFor(err)));
  }

  const modelLabel = config?.service_model_id
    ? config.service_model_name
      ? `${config.service_model_name} (#${config.service_model_id})`
      : `#${config.service_model_id}`
    : t("assistant.top.notConfigured");

  const sessionListProps = {
    sessions,
    selectedId,
    pendingBySession,
    previewBySession,
    runningIds,
    creating,
    hasMore: Boolean(sessionsQuery.hasNextPage),
    loadingMore: sessionsQuery.isFetchingNextPage,
    onSelect: setSelectedId,
    onCreate: () => createSession(),
    onLoadMore: () => sessionsQuery.fetchNextPage(),
    onRename: renameSession,
    onDelete: removeSession,
  };

  const statusText = config
    ? config.enabled
      ? config.ready
        ? t("assistant.top.ready")
        : t("assistant.top.notReady")
      : t("assistant.top.disabled")
    : "";
  const statusTone =
    config && config.enabled
      ? config.ready
        ? "text-emerald-700 dark:text-emerald-400"
        : "text-amber-700 dark:text-amber-400"
      : "text-red-600 dark:text-red-400";
  const statusDotTone =
    config && config.enabled ? (config.ready ? "bg-emerald-500" : "bg-amber-500") : "bg-red-500";
  return (
    <section
      className={
        embedded
          ? compact
            ? "flex h-full min-h-0 flex-col"
            : "flex h-full min-h-0 flex-col gap-3 px-4 pb-4 pt-3 sm:px-6"
          : "flex h-[calc(100vh-7rem)] min-h-[560px] flex-col gap-3"
      }
    >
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
          <div
            className="flex min-w-0 items-center gap-1.5 rounded-full border border-line bg-surface-muted/60 py-1 pl-2.5 pr-2.5 text-xs"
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
          </div>
          {pendingCount > 0 ? (
            <span data-testid="pending-badge" className="inline-flex shrink-0 items-center">
              <Badge tone="amber">
                <AlertIcon className="h-3 w-3 shrink-0" />
                {t("assistant.sessions.pending", { count: pendingCount })}
              </Badge>
            </span>
          ) : null}
          <div className="ml-auto flex shrink-0 items-center gap-1">
            {compact ? (
              <ToolbarIconButton
                primary
                label={t("assistant.newSession")}
                onClick={() => void createSession()}
                disabled={creating}
              >
                <PlusIcon className="h-4 w-4 shrink-0" />
              </ToolbarIconButton>
            ) : null}
            <ToolbarIconButton
              label={t("assistant.sessionsOpen")}
              onClick={() => setMobileSessionsOpen(true)}
              className={compact ? undefined : "hidden md:inline-flex"}
            >
              <SessionsIcon />
            </ToolbarIconButton>
            <span
              aria-hidden="true"
              className={clsx("mx-0.5 h-5 w-px bg-line", compact ? "" : "hidden md:block")}
            />
            <ToolbarIconButton label={t("assistant.top.settings")} onClick={() => setSettingsOpen(true)}>
              <SettingsIcon />
            </ToolbarIconButton>
            <ToolbarIconButton
              label={t("assistant.top.help")}
              controls="assistant-help"
              expanded={helpOpen}
              onClick={() => setHelpOpen((open) => !open)}
            >
              <HelpIcon />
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

      <p className="sr-only" role="status" aria-live="assertive">
        {announcement}
      </p>

      {currentMode === "full_auto" ||
      currentMode === "auto_review" ||
      modeNotice ||
      helpOpen ||
      sessionsQuery.isError ? (
        <div className={compact ? "shrink-0 space-y-2 px-3 pt-2" : "shrink-0 space-y-2"}>
          {currentMode === "full_auto" ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs font-medium text-red-800"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{t("assistant.mode.fullAutoBanner")}</span>
            </p>
          ) : null}
          {currentMode === "auto_review" ? (
            <p
              role="status"
              className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{t("assistant.mode.autoReviewBanner")}</span>
            </p>
          ) : null}
          {modeNotice ? (
            <p
              role="status"
              className="flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
            >
              <InfoIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{modeNotice}</span>
            </p>
          ) : null}
          {helpOpen ? (
            <div
              id="assistant-help"
              role="region"
              aria-label={t("assistant.top.helpTitle")}
              className="rounded-xl border border-line bg-surface-muted/60 p-3 text-xs leading-relaxed text-slate-600 shadow-sm"
            >
              <h2 className="flex items-center gap-1.5 font-semibold text-slate-800">
                <InfoIcon className="h-3.5 w-3.5 shrink-0 text-blue-600 dark:text-blue-300" />
                {t("assistant.top.helpTitle")}
              </h2>
              <p className="mt-1.5">{t("assistant.top.helpText")}</p>
              <p className="mt-1 text-slate-500">{t("assistant.mode.manualHint")}</p>
            </div>
          ) : null}
          {sessionsQuery.isError ? (
            <p
              role="alert"
              className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
            >
              <AlertIcon className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>
                {t("assistant.err.network")}{" "}
                <Button
                  theme="default"
                  variant="text"
                  className="inline-flex min-h-9 items-center font-medium underline"
                  onClick={() => void sessionsQuery.refetch()}
                >
                  {t("assistant.settings.retry")}
                </Button>
              </span>
            </p>
          ) : null}
        </div>
      ) : null}

      <div className={compact ? "flex min-h-0 flex-1" : "flex min-h-0 flex-1 gap-4"}>
        {compact ? null : (
          <aside className="hidden w-[260px] flex-col overflow-hidden rounded-2xl border border-line bg-surface md:flex">
            <SessionList {...sessionListProps} />
          </aside>
        )}

        <div
          className={clsx(
            "flex min-h-0 min-w-0 flex-1 flex-col bg-surface",
            !compact && "overflow-hidden rounded-2xl border border-line",
          )}
        >
          {configQuery.isError ? (
            <div className="mx-3 mt-3 shrink-0 rounded-xl border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700">
              <p role="alert">{t("assistant.settings.loadFailed")}</p>
              <Button
                theme="default"
                variant="text"
                className="mt-1 inline-flex min-h-9 items-center font-medium underline"
                onClick={() => void configQuery.refetch()}
              >
                {t("assistant.settings.retry")}
              </Button>
            </div>
          ) : null}

          {config && !config.ready ? (
            <div className="mx-3 mt-3 shrink-0 rounded-xl border border-amber-200 bg-amber-50/50 p-3 text-xs text-amber-900">
              <h2 className="font-semibold">{t("assistant.guide.title")}</h2>
              <p className="mt-1">{t("assistant.guide.intro")}</p>
              <ol className="mt-1 list-decimal space-y-0.5 pl-4">
                <li>{t("assistant.guide.step1")}</li>
                <li>{t("assistant.guide.step2")}</li>
                <li>{t("assistant.guide.step3")}</li>
                <li>{t("assistant.guide.step4")}</li>
              </ol>
              <div className="mt-2 flex flex-wrap gap-2">
                <Button size="small" theme="primary" className="min-h-11" onClick={() => setSettingsOpen(true)}>
                  {t("assistant.guide.openSettings")}
                </Button>
                <a
                  href="/ui/service-models"
                  className="inline-flex min-h-11 items-center rounded-lg border border-line bg-surface px-2.5 text-xs font-medium text-slate-700 hover:bg-surface-hover"
                >
                  {t("assistant.guide.createModel")}
                </a>
              </div>
            </div>
          ) : null}

          {!selectedId ? (
            <div className="min-h-0 flex-1 overflow-y-auto p-4">
              <div className="mx-auto max-w-2xl space-y-4">
                <div className="rounded-2xl border border-line bg-surface-muted/40 p-4">
                  <h2 className="text-base font-semibold text-slate-900">
                    {sessions.length === 0
                      ? t("assistant.empty.noSessionsTitle")
                      : t("assistant.composer.newSessionHint")}
                  </h2>
                  {sessions.length === 0 ? (
                    <p className="mt-1 text-sm text-slate-500">{t("assistant.empty.noSessionsHint")}</p>
                  ) : null}
                </div>
                <div>
                  <h3 className="text-sm font-semibold text-slate-800">{t("assistant.empty.samplesTitle")}</h3>
                  <div className={clsx("mt-2 grid gap-2", !compact && "sm:grid-cols-2")}>
                    {SAMPLE_KEYS.map((key) => (
                      <button
                        key={key}
                        type="button"
                        onClick={() => void pickSample(t(key))}
                        className="min-h-11 rounded-xl border border-line bg-surface px-3 py-2 text-left text-sm text-slate-700 shadow-sm transition-colors hover:border-line-strong hover:bg-surface-hover"
                      >
                        {t(key)}
                      </button>
                    ))}
                  </div>
                </div>
                <details
                  open={!compact}
                  className="group rounded-2xl border border-line bg-surface-muted/30"
                >
                  <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 px-4 py-2 text-sm font-semibold text-slate-800 [&::-webkit-details-marker]:hidden">
                    {t("assistant.empty.aboutTitle")}
                    <svg
                      viewBox="0 0 20 20"
                      aria-hidden="true"
                      className="h-4 w-4 shrink-0 text-slate-500 motion-safe:transition-transform group-open:rotate-180"
                      fill="none"
                      stroke="currentColor"
                      strokeWidth="1.6"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    >
                      <path d="M5.5 8l4.5 4.5L14.5 8" />
                    </svg>
                  </summary>
                  <div
                    className={clsx(
                      "grid gap-3 px-4 pb-4 text-xs text-slate-600",
                      !compact && "sm:grid-cols-3",
                    )}
                  >
                    <div>
                      <h3 className="font-semibold text-emerald-700">{t("assistant.empty.canTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.can1")}</li>
                        <li>{t("assistant.empty.can2")}</li>
                        <li>{t("assistant.empty.can3")}</li>
                        <li>{t("assistant.empty.can4")}</li>
                      </ul>
                    </div>
                    <div>
                      <h3 className="font-semibold text-red-700">{t("assistant.empty.limitsTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.limit1")}</li>
                        <li>{t("assistant.empty.limit2")}</li>
                        <li>{t("assistant.empty.limit3")}</li>
                        <li>{t("assistant.empty.limit4")}</li>
                      </ul>
                    </div>
                    <div>
                      <h3 className="font-semibold text-slate-700">{t("assistant.empty.dataTitle")}</h3>
                      <ul className="mt-1 list-disc space-y-1 pl-4">
                        <li>{t("assistant.empty.data1")}</li>
                        <li>{t("assistant.empty.data2")}</li>
                        <li>{t("assistant.empty.data3")}</li>
                      </ul>
                    </div>
                  </div>
                </details>
              </div>
            </div>
          ) : detailQuery.isLoading && !detail ? (
            <p className="flex-1 py-10 text-center text-sm text-slate-500">{t("common.loading")}</p>
          ) : detailQuery.isError && !detail ? (
            <div className="flex-1 p-4 text-sm text-red-700">
              <p role="alert">{t("assistant.err.notFound")}</p>
              <Button
                theme="default"
                variant="text"
                className="mt-2 inline-flex min-h-11 items-center font-medium underline"
                onClick={() => void detailQuery.refetch()}
              >
                {t("assistant.settings.retry")}
              </Button>
            </div>
          ) : (
            <TimelineList
              compact={compact}
              threadKey={selectedId}
              items={displayItems}
              optimisticUser={optimisticUser}
              optimisticRunId={currentRunId ?? null}
              secrets={currentSecrets}
              dismissedSecretKeys={currentDismissed}
              onCloseSecret={closeSecret}
              onDecision={handleDecision}
              onApprovalExpired={handleApprovalExpired}
              onDownload={download}
              onRetryLast={lastUserMessage ? () => void sendMessage(lastUserMessage) : undefined}
              samples={SAMPLE_KEYS.map((sample) => t(sample))}
              onPickSample={(text) => void pickSample(text)}
              running={isActiveRun}
              reconnectAttempt={reconnectAttempt}
              streaming={streaming}
              stopped={stopped}
            />
          )}

          {pageError ? (
            <p
              role="alert"
              className="mx-3 mb-2 shrink-0 rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
            >
              {pageError}
            </p>
          ) : null}

          <div
            className={clsx(
              "shrink-0 border-t border-line bg-surface",
              compact ? "px-3 py-2.5" : "px-4 py-3",
            )}
          >
            <div className={compact ? undefined : "mx-auto w-full max-w-3xl"}>
              {!selectedId ? (
                <p className="mb-2 text-xs text-slate-500">{t("assistant.composer.newSessionHint")}</p>
              ) : !config?.enabled ? (
                <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.disabled")}</p>
              ) : !config?.ready ? (
                <p className="mb-2 text-xs text-amber-700">{t("assistant.composer.notReady")}</p>
              ) : null}
              <div className="rounded-xl border border-line bg-surface shadow-sm transition-colors focus-within:border-blue-500 focus-within:ring-2 focus-within:ring-blue-500/20">
                <Textarea
                  ref={composerRef}
                  aria-label={t("assistant.composer.placeholder")}
                  placeholder={t("assistant.composer.placeholder")}
                  value={composerValue}
                  rows={2}
                  disabled={!selectedId}
                  onChange={(value) => {
                    if (!selectedId) return;
                    setDraft(selectedId, String(value));
                  }}
                  onKeydown={(_value, context) => {
                    const event = context.e;
                    if (event.key !== "Enter" || event.shiftKey) return;
                    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
                    event.preventDefault();
                    if (!isActiveRun && ready && !sending && composerValue.trim()) void sendMessage();
                  }}
                  className="[&_textarea]:min-h-[56px] [&_textarea]:w-full [&_textarea]:resize-none [&_textarea]:rounded-none [&_textarea]:border-0 [&_textarea]:bg-transparent [&_textarea]:px-3 [&_textarea]:py-2.5 [&_textarea]:text-sm [&_textarea]:text-slate-900 [&_textarea]:placeholder:text-slate-400 [&_textarea]:outline-none [&_textarea]:shadow-none [&_textarea]:ring-0 disabled:cursor-not-allowed disabled:opacity-60"
                />
                <div className="flex items-center gap-2 border-t border-line/70 px-2 py-1.5">
                  <label className="flex shrink-0 items-center gap-1.5 text-xs text-slate-500">
                    <span className="sr-only shrink-0 min-[420px]:not-sr-only min-[420px]:inline">{t("assistant.mode.label")}</span>
                    <div
                      className="h-9 w-auto max-w-[8.5rem] rounded-lg border-line bg-surface-muted/40 px-2 py-0 text-xs [&_input]:text-xs"
                      data-testid="assistant-mode-select"
                      title={
                        currentMode === "manual"
                          ? t("assistant.mode.manualHint")
                          : t(MODE_KEYS[currentMode])
                      }
                    >
                      <Select
                        popupProps={{ destroyOnClose: true }}
                        value={currentMode}
                        disabled={!selectedId || updatingMode}
                        onChange={(value) => handleModeChange(value as AssistantMode)}
                        options={ASSISTANT_MODES.map((model) => ({ value: model, label: t(MODE_KEYS[model]) }))}
                      />
                    </div>
                  </label>
                  <span
                    className="min-w-0 flex-1 truncate text-[11px] text-slate-500"
                    title={t("assistant.composer.hint")}
                  >
                    {t("assistant.composer.hint")}
                  </span>
                  <div className="flex shrink-0 items-center gap-1.5">
                    {isActiveRun ? (
                      <Button
                        theme="default"
                        variant="outline"
                        size="small"
                        className="inline-flex min-h-9 items-center gap-1.5 rounded-lg font-medium"
                        onClick={() => void stopRun()}
                        disabled={stopping}
                        tag="button"
                      >
                        <StopIcon className="h-4 w-4 shrink-0" />
                        <span>{t("assistant.composer.stop")}</span>
                      </Button>
                    ) : null}
                    <Button
                      theme="primary"
                      size="small"
                      className="inline-flex min-h-9 items-center gap-1.5 rounded-lg font-medium"
                      onClick={() => void sendMessage()}
                      disabled={!selectedId || isActiveRun || sending || !ready || composerValue.trim() === ""}
                      tag="button"
                    >
                      <SendIcon className="h-4 w-4 shrink-0" />
                      <span>{t("assistant.composer.send")}</span>
                    </Button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <Drawer open={mobileSessionsOpen} title={t("assistant.sessionsOpen")} onClose={() => setMobileSessionsOpen(false)}>
        <SessionList
          {...sessionListProps}
          hideTitle
          onCreate={async () => {
            const id = await createSession();
            if (id) setMobileSessionsOpen(false);
          }}
          onSelect={(id) => {
            setSelectedId(id);
            setMobileSessionsOpen(false);
          }}
        />
      </Drawer>

      <SettingsDrawer open={settingsOpen} onClose={() => setSettingsOpen(false)} />

      <ConfirmDialog
        open={pendingMode !== null}
        title={t("assistant.mode.fullAutoConfirmTitle")}
        description={t("assistant.mode.fullAutoConfirmText")}
        confirmLabel={t("assistant.mode.fullAutoConfirm")}
        danger
        busy={updatingMode}
        onCancel={() => setPendingMode(null)}
        onConfirm={() => {
          const next = pendingMode;
          setPendingMode(null);
          if (next) void applyMode(next);
        }}
      />
    </section>
  );
}
