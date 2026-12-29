import { lazy, Suspense, useEffect, useRef, useState } from "react";

import { NavIcon } from "@/components/NavIcon";
import { useModalA11y } from "@/components/ui/useModalA11y";
import { useI18n } from "@/i18n";

const AssistantPage = lazy(() =>
  import("./index").then((m) => ({ default: m.AssistantPage })),
);

function MinimizeIcon() {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      className="h-5 w-5"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
    >
      <path d="M4.5 10h11" />
    </svg>
  );
}

function FullscreenIcon({ restore }: { restore: boolean }) {
  return (
    <svg
      viewBox="0 0 20 20"
      aria-hidden="true"
      className="h-5 w-5"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {restore ? (
        <>
          <path d="M8 3v5H3M12 3v5h5M8 17v-5H3M12 17v-5h5" />
        </>
      ) : (
        <>
          <path d="M7.5 3H3v4.5M12.5 3H17v4.5M7.5 17H3v-4.5M12.5 17H17v-4.5" />
        </>
      )}
    </svg>
  );
}

/**
 * AssistantWidget 是管理员控制台的右下角悬浮助手入口。
 * 首次展开后助手工作区保持挂载，最小化只隐藏窗口，因此页面切换时对话、草稿与 SSE 状态不丢失；
 * 全屏为窗口内覆盖层，不会离开当前页面。独立整页入口 /assistant 仍然保留。
 */
export function AssistantWidget() {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [fullscreen, setFullscreen] = useState(false);
  const [activated, setActivated] = useState(false);
  const launcherRef = useRef<HTMLButtonElement>(null);
  const wasOpenRef = useRef(false);
  const panelRef = useModalA11y<HTMLDivElement>(fullscreen, () => setFullscreen(false));

  useEffect(() => {
    if (open) panelRef.current?.focus();
  }, [open, panelRef]);

  useEffect(() => {
    if (wasOpenRef.current && !open) launcherRef.current?.focus();
    wasOpenRef.current = open;
  }, [open]);

  function show() {
    setActivated(true);
    setOpen(true);
  }

  function minimize() {
    setFullscreen(false);
    setOpen(false);
  }

  return (
    <div className={fullscreen ? "fixed inset-0 z-50" : "fixed bottom-4 right-4 z-30"}>
      <div
        ref={panelRef}
        role="dialog"
        aria-label={t("nav.assistant")}
        aria-modal={fullscreen ? true : undefined}
        tabIndex={-1}
        hidden={!open}
        className={
          open
            ? fullscreen
              ? "flex h-full w-full flex-col overflow-hidden bg-surface outline-none"
              : "flex h-[calc(100dvh-2rem)] max-h-[720px] w-[calc(100vw-2rem)] max-w-[440px] flex-col overflow-hidden rounded-2xl border border-line bg-surface shadow-pop outline-none"
            : undefined
        }
      >
        <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line bg-surface pl-3 pr-2">
          <div className="flex min-w-0 items-center gap-2 text-slate-900">
            <NavIcon name="assistant" className="text-blue-600 dark:text-blue-300" />
            <span className="truncate text-sm font-semibold">{t("nav.assistant")}</span>
          </div>
          <div className="flex shrink-0 items-center gap-0.5">
            <button
              type="button"
              aria-label={t("assistant.widget.minimize")}
              title={t("assistant.widget.minimize")}
              className="inline-flex h-11 w-11 items-center justify-center rounded-lg text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
              onClick={minimize}
            >
              <MinimizeIcon />
            </button>
            <button
              type="button"
              aria-label={
                fullscreen
                  ? t("assistant.widget.exitFullscreen")
                  : t("assistant.widget.fullscreen")
              }
              title={
                fullscreen
                  ? t("assistant.widget.exitFullscreen")
                  : t("assistant.widget.fullscreen")
              }
              className="inline-flex h-11 w-11 items-center justify-center rounded-lg text-slate-500 transition-colors hover:bg-surface-hover hover:text-slate-900 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
              onClick={() => setFullscreen((value) => !value)}
            >
              <FullscreenIcon restore={fullscreen} />
            </button>
          </div>
        </header>
        <div className="flex min-h-0 flex-1 flex-col">
          {activated ? (
            <Suspense
              fallback={
                <div className="flex flex-1 items-center justify-center p-4 text-sm text-slate-500">
                  {t("common.loading")}
                </div>
              }
            >
              <AssistantPage embedded compact={!fullscreen} />
            </Suspense>
          ) : null}
        </div>
      </div>
      {!open ? (
        <button
          ref={launcherRef}
          type="button"
          aria-label={t("assistant.widget.open")}
          title={t("assistant.widget.open")}
          className="inline-flex h-14 w-14 items-center justify-center rounded-full bg-blue-600 text-[rgb(var(--c-on-accent))] shadow-pop ring-1 ring-black/5 transition-colors hover:bg-blue-700 active:bg-blue-800 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
          onClick={show}
        >
          <NavIcon name="assistant" className="scale-150" />
        </button>
      ) : null}
    </div>
  );
}
