import clsx from "clsx";
import { useEffect, useRef, useState, type ComponentRef } from "react";
import { Alert, Button } from "tdesign-react";
import { ChatSender } from "@tdesign-react/chat";

import { ConfirmDialog } from "@/components/td/ConfirmDialog";
import { Drawer } from "@/components/td/Drawer";
import { useI18n } from "@/i18n";
import type { MessageKey } from "@/i18n/en";
import { setDocumentTitleBadge } from "@/hooks/useDocumentTitle";
import { downloadFile } from "@/lib/api";
import { classifyAssistantError } from "@/lib/assistantApi";
import { AssistantBanners } from "./AssistantBanners";
import { AssistantComposer } from "./AssistantComposer";
import { AssistantEmptyState } from "./AssistantEmptyState";
import { AssistantHeader } from "./AssistantHeader";
import { TimelineList, type FileCardData } from "./TimelineList";
import { SettingsDrawer } from "./SettingsDrawer";
import { SessionList } from "./SessionList";
import { useAssistantDraft } from "./useAssistantDraft";
import { useAssistantMode } from "./useAssistantMode";
import { useAssistantRun } from "./useAssistantRun";
import { useAssistantSessions } from "./useAssistantSessions";

const SAMPLE_KEYS: MessageKey[] = [
  "assistant.empty.sample1",
  "assistant.empty.sample2",
  "assistant.empty.sample3",
  "assistant.empty.sample4",
];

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
  const composerRef = useRef<ComponentRef<typeof ChatSender>>(null);
  const modeNoticeClearRef = useRef<() => void>(() => {});
  const [pageError, setPageError] = useState("");
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [mobileSessionsOpen, setMobileSessionsOpen] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);

  const sessionsState = useAssistantSessions({ onError: setPageError });
  const {
    config,
    configQuery,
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
    onFocusComposer: () => composerRef.current?.focus(),
  });
  const { composerValue, clearDraft, setDraft, pickSample } = draftState;

  const run = useAssistantRun({
    selectedId,
    detail,
    draft: composerValue,
    clearDraft,
    onError: setPageError,
    onFocusComposer: () => composerRef.current?.focus(),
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
      <AssistantHeader
        embedded={embedded}
        compact={compact}
        config={config}
        modelLabel={modelLabel}
        statusText={statusText}
        statusTone={statusTone}
        statusDotTone={statusDotTone}
        pendingCount={pendingCount}
        creating={creating}
        selectedSession={selectedSession}
        isActiveRun={isActiveRun}
        helpOpen={helpOpen}
        onToggleHelp={() => setHelpOpen((open) => !open)}
        onCreate={() => void createSession()}
        onOpenSessions={() => setMobileSessionsOpen(true)}
        onOpenSettings={() => setSettingsOpen(true)}
      />

      <p className="sr-only" role="status" aria-live="assertive">
        {announcement}
      </p>

      <AssistantBanners
        compact={compact}
        currentMode={currentMode}
        modeNotice={modeNotice}
        helpOpen={helpOpen}
        sessionsError={sessionsQuery.isError}
        onRetrySessions={() => void sessionsQuery.refetch()}
      />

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
            <div className="mx-3 mt-3 shrink-0">
              <Alert
                theme="error"
                className="text-xs"
                message={
                  <>
                    <p role="alert">{t("assistant.settings.loadFailed")}</p>
                    <Button
                      theme="default"
                      variant="text"
                      className="mt-1 inline-flex min-h-9 items-center font-medium underline"
                      onClick={() => void configQuery.refetch()}
                    >
                      {t("assistant.settings.retry")}
                    </Button>
                  </>
                }
              />
            </div>
          ) : null}

          {config && !config.ready ? (
            <div className="mx-3 mt-3 shrink-0">
              <Alert
                theme="warning"
                className="text-xs"
                title={<h2 className="text-sm font-semibold">{t("assistant.guide.title")}</h2>}
                message={
                  <>
                    <p>{t("assistant.guide.intro")}</p>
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
                  </>
                }
              />
            </div>
          ) : null}

          {!selectedId ? (
            <AssistantEmptyState
              compact={compact}
              sessionsCount={sessions.length}
              samples={SAMPLE_KEYS.map((sample) => t(sample))}
              onPickSample={(text) => void pickSample(text)}
            />
          ) : detailQuery.isLoading && !detail ? (
            <p className="flex-1 py-10 text-center text-sm text-slate-500">{t("common.loading")}</p>
          ) : detailQuery.isError && !detail ? (
            <div className="flex-1 p-4">
              <Alert
                theme="error"
                className="text-sm"
                message={
                  <>
                    <p role="alert">{t("assistant.err.notFound")}</p>
                    <Button
                      theme="default"
                      variant="text"
                      className="mt-2 inline-flex min-h-11 items-center font-medium underline"
                      onClick={() => void detailQuery.refetch()}
                    >
                      {t("assistant.settings.retry")}
                    </Button>
                  </>
                }
              />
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
            <div className="mx-3 mb-2 shrink-0" role="alert">
              <Alert theme="error" className="text-xs" message={pageError} />
            </div>
          ) : null}

          <AssistantComposer
            compact={compact}
            selectedId={selectedId}
            enabled={config?.enabled}
            ready={config?.ready}
            composerValue={composerValue}
            onChange={(value) => {
              if (selectedId) setDraft(selectedId, value);
            }}
            onSend={sendMessage}
            onStop={stopRun}
            isActiveRun={isActiveRun}
            sending={sending}
            stopping={stopping}
            currentMode={currentMode}
            updatingMode={updatingMode}
            onModeChange={handleModeChange}
            composerRef={composerRef}
          />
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